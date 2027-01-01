import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type Dispatch, type SetStateAction } from "react";
import { useTranslation } from "react-i18next";
import { Pencil, Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useDialogDraft } from "@/hooks/use-dialog-draft";
import { useDiscardGuard } from "@/hooks/use-discard-guard";
import { ApiError, getAuthSessionGeneration, subscribeAuthSessionGeneration } from "@/lib/api/core";
import { apiClient } from "@/lib/api/client";
import { isSavedScheduleSyncUnavailableError } from "@/lib/api/tasks-api";
import type {
  AppCredential,
  BackupSourcesConfig,
  NewTaskInput,
  NodeRecord,
  PolicyRecord,
  TaskRecord,
  UpdateTaskInput,
} from "@/types/domain";
import { CredentialEditorDialog } from "@/components/credential-editor-dialog";
import { NodeConnectDialog } from "@/components/node-connect-dialog";
import { RouteLeaveBlocker } from "@/components/route-leave-blocker";
import { TaskAdvanced } from "@/components/task-create-dialog.advanced";
import { TaskNameField, TaskNodeField } from "@/components/task-create-dialog.basics";
import { TaskComposedSources, type ComposedCredentialsState } from "@/components/task-create-dialog.composed";
import {
  composedCreateCredentialId,
  composedFieldId,
  composedSetupPhase,
  draftsToConfig,
  hasComposedErrors,
  hasValidPauseTargets,
  POSTGRES_CREDENTIAL_TYPES,
  sameComposedDrafts,
  validateComposedSources,
  type ComposedSourceDraft,
  type ComposedValidation,
} from "@/components/task-create-dialog.composed.utils";
import { TaskContent } from "@/components/task-create-dialog.content";
import {
  buildCreateInput,
  buildUpdateInput,
  defaultTaskDraft,
  draftExecutor,
  draftFromInitialBackup,
  draftSchedule,
  draftScheduleMode,
  draftSources,
  isManagedRclone,
  mergeTaskDraftThreeWay,
  policyManagedSource,
  taskRecordToDraft,
  toNumberOrNull,
  type InitialBackup,
  type TaskDraft,
  type TaskDraftErrors,
} from "@/components/task-create-dialog.draft";
import { TaskObject, type TaskObjectChoice } from "@/components/task-create-dialog.object";
import { TaskSchedule } from "@/components/task-create-dialog.schedule";
import { TaskVersions } from "@/components/task-create-dialog.versions";

type TaskEditorDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  nodes: NodeRecord[];
  policies: PolicyRecord[];
  tasks?: TaskRecord[];
  onCreate?: (input: NewTaskInput) => Promise<void>;
  onUpdate?: (input: UpdateTaskInput) => Promise<void>;
  onReloadTask?: (taskId: number) => Promise<TaskRecord | null>;
  /** Refresh the visible node, policy and task collections. */
  onRefreshOptions?: () => Promise<void>;
  optionsUnavailable?: boolean;
  editingTask?: TaskRecord | null;
  onCloseAutoFocus?: DialogCloseAutoFocus;
  /** Session token for composed preflight and credential options. */
  authToken?: string | null;
  /** Composed sources are admin-written; other roles cannot create or change them. */
  canEditComposedSources?: boolean;
  /** Admins can enable versioning after creation; operators see contact-admin guidance. */
  canManageVersioning?: boolean;
  /** Prefill for a new task. An unseen node stays pending instead of being replaced by another one. */
  initialBackup?: InitialBackup;
  /** Opens version setup for the saved task; the host closes this editor. Runs only once the draft may be left. */
  onManageVersions?: () => void;
  /** Opens a new policy, which backs up a whole database service. Runs only once the draft may be left. */
  onCreatePolicy?: () => void;
};

export function TaskEditorDialog({
  open,
  onOpenChange,
  nodes,
  policies,
  tasks,
  onCreate,
  onUpdate,
  onReloadTask,
  onRefreshOptions,
  optionsUnavailable = false,
  editingTask,
  onCloseAutoFocus,
  authToken = null,
  canEditComposedSources = false,
  canManageVersioning = canEditComposedSources,
  initialBackup,
  onManageVersions,
  onCreatePolicy,
}: TaskEditorDialogProps) {
  const { t } = useTranslation();
  const authGeneration = useSyncExternalStore(subscribeAuthSessionGeneration, getAuthSessionGeneration);
  const [reloadedTask, setReloadedTask] = useState<TaskRecord | null>(null);
  const [previousIdentity, setPreviousIdentity] = useState({ authToken, authGeneration });
  const [createRecovery, setCreateRecovery] = useState<{
    name: string;
    nodeId: number;
    phase: "checking" | "ready" | "failed";
    matches: Array<Pick<TaskRecord, "id" | "name" | "nodeId" | "nodeName">>;
  } | null>(null);
  const [refreshingOptions, setRefreshingOptions] = useState(false);
  const [optionsRefreshFailed, setOptionsRefreshFailed] = useState(false);
  const [refreshedOptions, setRefreshedOptions] = useState(false);
  const returnToDraft = useRef(false);
  const createRecoveryRef = useRef<HTMLDivElement>(null);
  const hasCreateRecovery = Boolean(createRecovery);
  useLayoutEffect(() => {
    if (hasCreateRecovery) {
      createRecoveryRef.current?.focus({ preventScroll: true });
      createRecoveryRef.current?.scrollIntoView?.({ block: "nearest" });
      return;
    }
    if (returnToDraft.current) {
      returnToDraft.current = false;
      document.getElementById("task-editor-name")?.focus();
    }
  }, [hasCreateRecovery]);
  const refreshInFlightRef = useRef<symbol | null>(null);
  const inventoryAbortRef = useRef<AbortController | null>(null);
  const [previousOpen, setPreviousOpen] = useState(open);
  const [previousEditingTask, setPreviousEditingTask] = useState(editingTask);
  const [saving, setSaving] = useState(false);
  const [reloading, setReloading] = useState(false);
  const [reloadFailed, setReloadFailed] = useState(false);
  const [needsReload, setNeedsReload] = useState(false);
  const [archived, setArchived] = useState(false);
  const savedBaselineRef = useRef<TaskDraft | null>(null);
  const saveInFlightRef = useRef<symbol | null>(null);
  const [cronBuilderValid, setCronBuilderValid] = useState(true);
  const [errors, setErrors] = useState<TaskDraftErrors>({});
  // Bumped by a refused save; the effect below then focuses the first invalid field.
  const [invalidAttempt, setInvalidAttempt] = useState(0);
  const formRef = useRef<HTMLDivElement>(null);
  const initialNodeId = editingTask ? null : initialBackup?.nodeId ?? null;
  const makeInitialDockerPrefill = (isOpen: boolean) => (
    isOpen && !editingTask && initialBackup?.origin === "docker" && initialBackup.sourcePath?.trim()
      ? { nodeId: initialBackup.nodeId, path: initialBackup.sourcePath, switched: false, active: true }
      : null
  );
  const [dockerPrefill, setDockerPrefill] = useState<{
    nodeId: number;
    path: string;
    switched: boolean;
    active: boolean;
  } | null>(() => makeInitialDockerPrefill(open));
  const [pendingNodeId, setPendingNodeId] = useState<number | null>(open ? initialNodeId : null);
  const [connectingNode, setConnectingNode] = useState(false);
  const [readingNode, setReadingNode] = useState(false);
  const [credentialSourceId, setCredentialSourceId] = useState<string | null>(null);
  // Created from this form and confirmed by the server, whether or not the list was read again.
  const [createdCredentials, setCreatedCredentials] = useState<AppCredential[]>([]);
  const credentialCreatedRef = useRef(false);
  const leavingRef = useRef(false);
  const [conflict, setConflict] = useState(false);
  const [scheduleConflictNotice, setScheduleConflictNotice] = useState(false);
  const [scheduleSyncNotice, setScheduleSyncNotice] = useState(false);
  const [composedValidation, setComposedValidation] = useState<ComposedValidation | null>(null);
  const [pauseReprobePending, setPauseReprobePending] = useState(false);
  const [credentialReload, setCredentialReload] = useState(0);
  const [credentialLoad, setCredentialLoad] = useState<{ key: string; list: AppCredential[] | null } | null>(null);
  const dialogSessionRef = useRef<{ open: boolean; taskId: number | null; seq: number }>({
    open,
    taskId: editingTask?.id ?? null,
    seq: 0,
  });

  useLayoutEffect(() => {
    dialogSessionRef.current = {
      open,
      taskId: editingTask?.id ?? null,
      seq: dialogSessionRef.current.seq + 1,
    };
    savedBaselineRef.current = null;
    saveInFlightRef.current = null;
    refreshInFlightRef.current = null;
    return () => {
      dialogSessionRef.current.seq += 1;
      inventoryAbortRef.current?.abort();
      inventoryAbortRef.current = null;
    };
  }, [open, editingTask, authToken, authGeneration]);

  if (previousOpen !== open || previousEditingTask !== editingTask || previousIdentity.authToken !== authToken || previousIdentity.authGeneration !== authGeneration) {
    setPreviousIdentity({ authToken, authGeneration });
    setCreateRecovery(null);
    setRefreshingOptions(false);
    setOptionsRefreshFailed(false);
    setRefreshedOptions(false);
    setPreviousOpen(open);
    setPreviousEditingTask(editingTask);
    setReloadedTask(null);
    setSaving(false);
    setReloading(false);
    setConflict(false);
    setScheduleConflictNotice(false);
    setReloadFailed(false);
    setNeedsReload(false);
    setArchived(false);
    setScheduleSyncNotice(false);
    setCronBuilderValid(true);
    setErrors({});
    setComposedValidation(null);
    setPauseReprobePending(false);
    // A prefill belongs to the identity it was issued to; only a fresh opening may use it.
    setPendingNodeId(previousOpen !== open && open ? initialNodeId : null);
    setDockerPrefill(previousOpen !== open && open ? makeInitialDockerPrefill(open) : null);
    setConnectingNode(false);
    setReadingNode(false);
    setCredentialSourceId(null);
    setCreatedCredentials([]);
  }

  const effectiveEditingTask = reloadedTask ?? editingTask ?? null;
  const isEditing = Boolean(effectiveEditingTask);
  const managedRclone = isManagedRclone(effectiveEditingTask);
  const editingComposed = effectiveEditingTask?.executorType === "composed";
  // An unreadable saved config is never rebuilt from partial rows; sources stay as saved.
  const composedUnreadable = editingComposed && !effectiveEditingTask?.backupSources;
  const composedSourcesEditable = canEditComposedSources && !composedUnreadable;
  const initialSource = initialBackup?.source;
  const initialPath = initialBackup?.sourcePath;
  const emptyDraft = useMemo(() => draftFromInitialBackup(initialSource, initialPath), [initialSource, initialPath]);
  const [draft, setDraft] = useDialogDraft<TaskDraft, TaskRecord>(
    open,
    emptyDraft,
    editingTask ?? null,
    taskRecordToDraft,
  );
  const draftRef = useRef(draft);
  const draftIdentityRef = useRef({ authToken, authGeneration });
  useLayoutEffect(() => {
    if (draftIdentityRef.current.authToken !== authToken || draftIdentityRef.current.authGeneration !== authGeneration) {
      draftIdentityRef.current = { authToken, authGeneration };
      const fresh = editingTask ? taskRecordToDraft(editingTask) : defaultTaskDraft;
      draftRef.current = fresh;
      setDraft(fresh);
    } else {
      draftRef.current = draft;
    }
  }, [draft, editingTask, authToken, authGeneration, setDraft]);

  const updateDraft = useCallback<Dispatch<SetStateAction<TaskDraft>>>((action) => {
    setDraft((prev) => {
      const next = typeof action === "function" ? action(prev) : action;
      draftRef.current = next;
      return next;
    });
  }, [setDraft]);

  const executor = draftExecutor(draft);
  const wholeService = draft.backupObject === "database" && draft.databaseKind === "service";
  const selectedPolicy = policies.find((policy) => String(policy.id) === draft.policyId);
  const sourceOptional = !isEditing && Boolean(selectedPolicy?.sourcePath?.trim());
  const managedSource = policyManagedSource(effectiveEditingTask, draft, policies);
  const boundPolicyId = effectiveEditingTask?.policyId ? String(effectiveEditingTask.policyId) : "";
  // Relinking turns a generated task into a manual one, which never exports the database.
  const losesDatabaseExport = effectiveEditingTask?.source === "policy"
    && draft.policyId !== boundPolicyId
    && Boolean(policies.find((policy) => String(policy.id) === boundPolicyId)?.appProfile);

  const savedDraft = useMemo(
    () => (effectiveEditingTask ? taskRecordToDraft(effectiveEditingTask) : null),
    [effectiveEditingTask],
  );
  const effectiveComposedValidation = useMemo<ComposedValidation | null>(() => {
    if (!composedValidation) return null;
    if (draft.backupObject === "database" || draft.composedSourcesVersion !== 2) {
      return composedValidation;
    }
    const sourceById = new Map(draft.composedSources.map((source) => [source.id, source]));
    let changed = false;
    const nextSourceErrors: ComposedValidation["sourceErrors"] = { ...composedValidation.sourceErrors };
    for (const [id, rowErrors] of Object.entries(nextSourceErrors)) {
      if (!rowErrors.pauseTargets) continue;
      const source = sourceById.get(id);
      if (!source || source.kind !== "files" || !source.pauseWriters || hasValidPauseTargets(source)) {
        changed = true;
        const rest = { ...rowErrors };
        delete rest.pauseTargets;
        if (Object.keys(rest).length === 0) {
          delete nextSourceErrors[id];
        } else {
          nextSourceErrors[id] = rest;
        }
      }
    }
    if (!changed) return composedValidation;
    return composedValidation.listError === null && Object.keys(nextSourceErrors).length === 0
      ? null
      : { listError: composedValidation.listError, sourceErrors: nextSourceErrors };
  }, [composedValidation, draft.backupObject, draft.composedSources, draft.composedSourcesVersion]);
  if (effectiveComposedValidation !== composedValidation) {
    setComposedValidation(effectiveComposedValidation);
  }
  const currentComposedVersion = draft.backupObject === "database" ? 1 : draft.composedSourcesVersion;
  const savedComposedVersion = savedDraft
    ? (savedDraft.backupObject === "database" ? 1 : savedDraft.composedSourcesVersion)
    : null;
  const composedSourcesChanged = savedDraft === null
    || currentComposedVersion !== savedComposedVersion
    || !sameComposedDrafts(draft.composedSources, savedDraft.composedSources, currentComposedVersion);
  const hasMissingPauseTargets = executor === "composed"
    && currentComposedVersion === 2
    && composedSourcesEditable
    && draft.composedSources.some(
      (source) => source.kind === "files" && source.pauseWriters && !hasValidPauseTargets(source),
    );
  const pauseConfirmationPending = executor === "composed"
    && currentComposedVersion === 2
    && composedSourcesEditable
    && (pauseReprobePending || (hasMissingPauseTargets && composedSourcesChanged));
  const dirty = useMemo(() => {
    if (!open) return false;
    const unchanged = savedDraft ?? emptyDraft;
    const current = JSON.stringify(draft);
    const same = (nodeId: string) => JSON.stringify({ ...unchanged, nodeId }) === current;
    // The prefilled node is not something the user typed.
    return !same(unchanged.nodeId) && !(initialNodeId !== null && same(String(initialNodeId)));
  }, [draft, emptyDraft, initialNodeId, open, savedDraft]);
  const { requestLeave, dialog: discardDialog, cancelPending: cancelDiscard } = useDiscardGuard(dirty);
  useEffect(() => {
    leavingRef.current = false;
    if (!open) cancelDiscard();
  }, [open, cancelDiscard]);

  const applyNodeChange = useCallback((nextNodeId: string) => {
    if (
      dockerPrefill?.active
      && nextNodeId !== ""
      && nextNodeId !== String(dockerPrefill.nodeId)
    ) {
      if (draftRef.current.rsyncSource === dockerPrefill.path) {
        updateDraft((prev) => ({ ...prev, nodeId: nextNodeId, rsyncSource: "" }));
        setDockerPrefill((current) => (current ? { ...current, switched: true, active: false } : null));
        return;
      }
      setDockerPrefill((current) => (current ? { ...current, active: false } : null));
    }
    updateDraft((prev) => ({ ...prev, nodeId: nextNodeId }));
  }, [dockerPrefill, updateDraft]);

  // Select exactly the requested node, and only when the list really contains it.
  const pendingNodeVisible = pendingNodeId !== null && nodes.some((node) => node.id === pendingNodeId);
  useEffect(() => {
    if (!open || !pendingNodeVisible) return;
    applyNodeChange(String(pendingNodeId));
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setPendingNodeId(null);
    setErrors((prev) => ({ ...prev, nodeId: null }));
  }, [applyNodeChange, open, pendingNodeId, pendingNodeVisible]);

  useEffect(() => {
    if (invalidAttempt === 0) return;
    const target = formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]:not(:disabled)')
      ?? document.getElementById("task-editor-cron");
    target?.focus();
  }, [invalidAttempt]);

  // Load app credentials only while editable composed sources are shown (reading them needs
  // app_credentials:read, which read-only roles lack); the request key also tracks retries.
  const credentialKey = open && executor === "composed" && !wholeService && composedSourcesEditable && authToken
    ? `${authToken}:${credentialReload}`
    : null;
  useEffect(() => {
    if (!credentialKey || !authToken) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const isCurrent = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    apiClient.getCredentials(authToken, controller.signal)
      .then((list) => {
        if (isCurrent()) setCredentialLoad({ key: credentialKey, list });
      })
      .catch(() => {
        if (isCurrent()) setCredentialLoad({ key: credentialKey, list: null });
      });
    return () => controller.abort();
  }, [credentialKey, authToken]);
  const credentialsState: ComposedCredentialsState = credentialKey === null
    ? "idle"
    : credentialLoad?.key !== credentialKey
      ? "loading"
      : credentialLoad.list ? "ready" : "error";
  const loadedCredentials = credentialsState === "ready" ? credentialLoad?.list ?? null : null;
  const selectableCredentials = useMemo(() => {
    const loaded = loadedCredentials ?? [];
    return [...loaded, ...createdCredentials.filter((item) => !loaded.some((other) => other.id === item.id))];
  }, [createdCredentials, loadedCredentials]);

  const setComposedSources = useCallback((update: (prev: ComposedSourceDraft[]) => ComposedSourceDraft[]) => {
    updateDraft((prev) => {
      if (prev.backupObject !== "database") return { ...prev, composedSources: update(prev.composedSources) };
      const [source] = update(draftSources(prev));
      if (!source) return prev;
      return prev.databaseKind === "sqlite" ? { ...prev, sqliteSource: source } : { ...prev, postgresSource: source };
    });
  }, [updateDraft]);

  const handleComposedVersionChange = useCallback((nextVersion: 1 | 2) => {
    setComposedValidation(null);
    setPauseReprobePending(false);
    updateDraft((prev) => ({
      ...prev,
      composedSourcesVersion: nextVersion,
      composedSources: nextVersion === 2
        ? prev.composedSources.map((source) => (source.nodeId === "" ? { ...source, nodeId: prev.nodeId } : source))
        : prev.composedSources,
    }));
  }, [updateDraft]);

  const handleSelectObject = useCallback((choice: TaskObjectChoice) => {
    setComposedValidation(null);
    setPauseReprobePending(false);
    if (choice === "application") {
      updateDraft((prev) => ({
        ...prev,
        backupObject: "composed",
        composedSourcesVersion: 2,
        composedSources: prev.composedSources.map((source) => (source.nodeId === "" ? { ...source, nodeId: prev.nodeId } : source)),
      }));
      return;
    }
    if (choice === "composed") {
      updateDraft((prev) => ({ ...prev, backupObject: "composed", composedSourcesVersion: 1 }));
      return;
    }
    updateDraft((prev) => ({ ...prev, backupObject: choice }));
  }, [updateDraft]);

  const validateComposedDraft = (sourcesOverride?: ComposedSourceDraft[]): BackupSourcesConfig | null => {
    const current = draftRef.current;
    const sources = sourcesOverride ?? draftSources(current);
    const version = current.backupObject === "database" ? 1 : current.composedSourcesVersion;
    // Without the full list, a saved credential cannot be called unsupported.
    const validation = validateComposedSources(sources, loadedCredentials && selectableCredentials, version);
    setComposedValidation(validation);
    return hasComposedErrors(validation) ? null : draftsToConfig(sources, version);
  };

  const handleBuilderValidityChange = useCallback((isValid: boolean) => {
    setCronBuilderValid(isValid);
    if (isValid) {
      setErrors((prev) => (prev.cronSpec ? { ...prev, cronSpec: null } : prev));
    }
  }, []);

  const isDialogSessionCurrent = (capturedSeq: number, targetTaskId: number) =>
    dialogSessionRef.current.seq === capturedSeq
    && dialogSessionRef.current.open
    && dialogSessionRef.current.taskId === targetTaskId;

  const handleReloadLatest = async () => {
    if (!onReloadTask || !effectiveEditingTask || reloading || saving) return;
    const targetTaskId = effectiveEditingTask.id;
    const capturedSeq = dialogSessionRef.current.seq;
    const previousBaseline = savedBaselineRef.current ?? taskRecordToDraft(effectiveEditingTask);
    setReloading(true);
    setReloadFailed(false);
    try {
      const latest = await onReloadTask(targetTaskId);
      if (!isDialogSessionCurrent(capturedSeq, targetTaskId)) {
        return;
      }
      if (!latest) {
        setReloadFailed(true);
        return;
      }
      if (latest.archived) {
        setArchived(true);
        onOpenChange(false);
        return;
      }
      const latestDraft = taskRecordToDraft(latest);
      const { mergedDraft, scheduleConflict } = mergeTaskDraftThreeWay(draftRef.current, previousBaseline, latestDraft);
      updateDraft(mergedDraft);
      setReloadedTask(latest);
      savedBaselineRef.current = null;
      setNeedsReload(false);
      setConflict(false);
      setScheduleConflictNotice(scheduleConflict);
      setScheduleSyncNotice(false);
      setErrors({});
      setComposedValidation(null);
    } catch {
      if (isDialogSessionCurrent(capturedSeq, targetTaskId)) {
        setReloadFailed(true);
      }
    } finally {
      if (isDialogSessionCurrent(capturedSeq, targetTaskId)) {
        setReloading(false);
      }
    }
  };

  const refreshOptions = async (forRecovery: boolean, capturedSeq = dialogSessionRef.current.seq) => {
    if (refreshInFlightRef.current) return;
    if (!forRecovery && !onRefreshOptions) return;
    const generation = getAuthSessionGeneration();
    const isCurrent = () => dialogSessionRef.current.seq === capturedSeq
      && dialogSessionRef.current.open && generation === getAuthSessionGeneration();
    const request = Symbol();
    refreshInFlightRef.current = request;
    setRefreshingOptions(true);
    setOptionsRefreshFailed(false);
    if (forRecovery) setCreateRecovery((current) => current && { ...current, phase: "checking" });
    try {
      if (forRecovery) {
        if (!authToken) throw new Error("Missing authentication");
        const controller = new AbortController();
        inventoryAbortRef.current = controller;
        // Collection refresh is useful to the page, but only this direct read proves the inventory was retrieved.
        void onRefreshOptions?.().catch(() => {});
        const inventory = await apiClient.getTasks(authToken, { signal: controller.signal });
        if (isCurrent()) {
          setCreateRecovery((current) => current && {
            ...current,
            phase: "ready",
            matches: inventory.filter((task) => task.nodeId === current.nodeId && task.name?.trim() === current.name)
              .map(({ id, name, nodeId, nodeName }) => ({ id, name, nodeId, nodeName })),
          });
        }
      } else {
        await onRefreshOptions?.();
        if (isCurrent()) setRefreshedOptions(true);
      }
    } catch {
      if (isCurrent()) {
        if (forRecovery) setCreateRecovery((current) => current && { ...current, phase: "failed" });
        else setOptionsRefreshFailed(true);
      }
    } finally {
      if (refreshInFlightRef.current === request) {
        refreshInFlightRef.current = null;
        inventoryAbortRef.current = null;
      }
      if (isCurrent()) setRefreshingOptions(false);
    }
  };

  const handleSave = async () => {
    if (saveInFlightRef.current || saving || reloading || refreshingOptions || createRecovery || wholeService || pauseConfirmationPending || (!isEditing && optionsUnavailable) || needsReload || conflict || archived || effectiveEditingTask?.archived) return;
    const sourceManaged = policyManagedSource(effectiveEditingTask, draftRef.current, policies) !== null;
    // A source typed while another method was selected must not override the policy's.
    const currentDraft = sourceManaged
      ? { ...draftRef.current, rsyncSource: effectiveEditingTask?.rsyncSource ?? "" }
      : draftRef.current;
    const saved = effectiveEditingTask ? taskRecordToDraft(effectiveEditingTask) : null;
    const method = draftExecutor(currentDraft);
    // Older tasks may lack a value the server now requires; that must not block an unrelated edit.
    const required = (value: string, savedValue: string | undefined) =>
      !value.trim() && (saved === null || method !== draftExecutor(saved) || Boolean(savedValue?.trim()));
    const nextErrors: TaskDraftErrors = {};
    const nodeId = toNumberOrNull(currentDraft.nodeId);
    if (!nodeId) nextErrors.nodeId = t("taskCreate.errorNodeRequired");
    if (!currentDraft.name.trim()) nextErrors.name = t("taskCreate.errorNameRequired");
    if (currentDraft.backupObject === "files" && !sourceOptional && !sourceManaged
      && (method === "rsync" ? !currentDraft.rsyncSource.trim() : required(currentDraft.rsyncSource, saved?.rsyncSource))) {
      nextErrors.source = t("taskCreate.errorSourceRequired");
    }
    if (method === "rclone" && !managedRclone && required(currentDraft.rcloneTarget, saved?.rcloneTarget)) {
      nextErrors.target = t("taskCreate.errorTargetRequired");
    }
    if (method === "command" && required(currentDraft.command, saved?.command)) {
      nextErrors.command = t("taskCreate.errorCommandRequired");
    }
    if (method === "restic" && !currentDraft.resticPassword.trim() && (saved === null || draftExecutor(saved) !== "restic")) {
      nextErrors.password = t("taskCreate.errorPasswordRequired");
    }
    const mode = draftScheduleMode(currentDraft);
    const schedule = draftSchedule(currentDraft);
    if (mode === "after" && schedule.dependsOnTaskId === null) nextErrors.dependsOn = t("taskCreate.errorDependencyRequired");
    if (mode === "scheduled" && cronBuilderValid && !schedule.cronSpec) nextErrors.cronSpec = t("taskCreate.errorScheduleRequired");
    // The schedule control already explains its own incomplete fields.
    const scheduleInvalid = mode === "scheduled" && !cronBuilderValid;
    let composedInvalid = false;
    if (method === "composed") {
      const currentVersion = currentDraft.backupObject === "database" ? 1 : currentDraft.composedSourcesVersion;
      const savedVersion = saved ? (saved.backupObject === "database" ? 1 : saved.composedSourcesVersion) : null;
      const sourcesChanged = saved === null
        || currentVersion !== savedVersion
        || !sameComposedDrafts(currentDraft.composedSources, saved.composedSources, currentVersion);
      if (!sourcesChanged) {
        setComposedValidation(null);
      } else if (!composedSourcesEditable) {
        composedInvalid = true;
        setComposedValidation({ listError: "composedSources.errors.adminRequired", sourceErrors: {} });
      } else {
        composedInvalid = validateComposedDraft() === null;
      }
    }
    setErrors(nextErrors);
    if (!nodeId || Object.keys(nextErrors).length > 0 || composedInvalid || scheduleInvalid) {
      setInvalidAttempt((attempt) => attempt + 1);
      return;
    }

    const targetTaskId = effectiveEditingTask?.id ?? null;
    const submittedDraft = { ...currentDraft };
    const capturedSeq = dialogSessionRef.current.seq;
    const capturedGeneration = getAuthSessionGeneration();
    const request = Symbol();
    saveInFlightRef.current = request;
    setSaving(true);
    setScheduleSyncNotice(false);
    setReloadFailed(false);
    try {
      if (effectiveEditingTask) {
        const input = buildUpdateInput(effectiveEditingTask, currentDraft, nodeId, composedSourcesEditable);
        if (!input.expectedRevision) {
          setConflict(true);
          return;
        }
        await onUpdate?.(input);
      } else {
        await onCreate?.(buildCreateInput(currentDraft, nodeId));
      }
      if (dialogSessionRef.current.seq === capturedSeq) {
        setConflict(false);
        setScheduleConflictNotice(false);
      }
    } catch (error) {
      if (dialogSessionRef.current.seq !== capturedSeq || capturedGeneration !== getAuthSessionGeneration()) {
        return;
      }
      if (!effectiveEditingTask) {
        const status = error instanceof ApiError ? (error.httpStatus ?? error.status) : 0;
        if (status < 400 || status === 408 || status >= 500) {
          setCreateRecovery({ name: currentDraft.name.trim(), nodeId, phase: "checking", matches: [] });
          await refreshOptions(true, capturedSeq);
        }
        return;
      }
      if (error instanceof ApiError && error.status === 409) {
        setConflict(true);
        return;
      }
      if (effectiveEditingTask && targetTaskId !== null && isSavedScheduleSyncUnavailableError(error)) {
        const savedBaseline = { ...submittedDraft, resticPassword: "" };
        savedBaselineRef.current = savedBaseline;
        const current = draftRef.current;
        const clearedDraft = {
          ...current,
          resticPassword: current.resticPassword === submittedDraft.resticPassword ? "" : current.resticPassword,
        };
        draftRef.current = clearedDraft;
        updateDraft(clearedDraft);
        setNeedsReload(true);
        setConflict(false);
        setScheduleSyncNotice(true);
        setSaving(false);
        setReloading(true);
        if (onReloadTask) {
          const latest = await onReloadTask(targetTaskId).catch(() => null);
          if (!isDialogSessionCurrent(capturedSeq, targetTaskId)) return;
          if (latest?.archived) {
            setArchived(true);
            setReloading(false);
            onOpenChange(false);
            return;
          }
          if (latest) {
            const { mergedDraft, scheduleConflict } = mergeTaskDraftThreeWay(draftRef.current, savedBaseline, taskRecordToDraft(latest));
            updateDraft(mergedDraft);
            setScheduleConflictNotice(scheduleConflict);
            setReloadedTask(latest);
            savedBaselineRef.current = null;
            setNeedsReload(false);
            setConflict(false);
          } else {
            setReloadFailed(true);
          }
        }
        setReloading(false);
        return;
      }
      throw error;
    } finally {
      if (saveInFlightRef.current === request) saveInFlightRef.current = null;
      if (dialogSessionRef.current.seq === capturedSeq) {
        setSaving(false);
      }
    }
  };

  const formBusy = saving || reloading || refreshingOptions;
  const taskArchived = archived || Boolean(effectiveEditingTask?.archived);
  const fieldsDisabled = formBusy || taskArchived || Boolean(createRecovery);
  const possibleMatches = createRecovery?.matches ?? [];
  const isAdmin = canEditComposedSources;
  // An activated composed task's recovery points are bound to its node; the backend rejects a node change.
  const nodeLockedReason = effectiveEditingTask && composedSetupPhase(effectiveEditingTask) === "activated"
    ? t("composedSources.nodeLocked")
    : managedSource === "database_only" ? t("taskCreate.policyLocked") : null;

  const close = () => {
    setConflict(false);
    setScheduleConflictNotice(false);
    setReloadFailed(false);
    setScheduleSyncNotice(false);
    setCronBuilderValid(true);
    setReloadedTask(null);
    onOpenChange(false);
  };
  const leaveFor = (go: () => void) => {
    void requestLeave(() => {
      leavingRef.current = true;
      go();
    });
  };
  const onlyWholeServiceSelected = !isEditing && wholeService && (() => {
    const unchanged = emptyDraft;
    const normalized = JSON.stringify({
      ...draft,
      backupObject: unchanged.backupObject,
      databaseKind: unchanged.databaseKind,
    });
    const same = (nodeId: string) => JSON.stringify({ ...unchanged, nodeId }) === normalized;
    return same(unchanged.nodeId) || (initialNodeId !== null && same(String(initialNodeId)));
  })();

  const focusAfterDialog = (id: string) => {
    // The closing dialog returns focus on its own timer first.
    setTimeout(() => document.getElementById(id)?.focus(), 0);
  };
  const handleNodeConnected = async (nodeId: number) => {
    const capturedSeq = dialogSessionRef.current.seq;
    setConnectingNode(false);
    setPendingNodeId(nodeId);
    focusAfterDialog("task-editor-node");
    if (!onRefreshOptions) return;
    // The form stays usable meanwhile; choosing another node by hand drops the pending one.
    setReadingNode(true);
    await onRefreshOptions().catch(() => undefined);
    if (dialogSessionRef.current.seq === capturedSeq) setReadingNode(false);
  };
  const handleCredentialCreated = (credential: AppCredential) => {
    setCreatedCredentials((prev) => [...prev, credential]);
    const target = draftSources(draftRef.current).find((source) => source.id === credentialSourceId);
    if (target?.kind !== "postgres" || !POSTGRES_CREDENTIAL_TYPES.includes(credential.type)) return;
    credentialCreatedRef.current = true;
    setComposedSources((prev) => prev.map((source) => (
      source.id === target.id ? { ...source, credentialId: String(credential.id) } : source
    )));
  };

  return (
    <>
      <FormDialog
        open={open}
        onOpenChange={(nextOpen) => {
          if (nextOpen) onOpenChange(true);
          else void requestLeave(close);
        }}
        onCloseAutoFocus={onCloseAutoFocus}
        icon={
          isEditing ? (
            <Pencil className="size-5 text-primary" />
          ) : (
            <Plus className="size-5 text-primary" />
          )
        }
        title={isEditing ? t("taskCreate.titleEdit") : t("taskCreate.titleCreate")}
        description={isEditing ? t("taskCreate.descEdit") : t("taskCreate.descCreate")}
        saving={formBusy}
        lockWhileSaving
        submitDisabled={wholeService || needsReload || conflict || taskArchived || Boolean(createRecovery) || pauseConfirmationPending || (!isEditing && optionsUnavailable)}
        onSubmit={handleSave}
        submitLabel={isEditing ? t("taskCreate.submitEdit") : t("taskCreate.submitCreate")}
        savingLabel={isEditing ? t("taskCreate.savingEdit") : t("taskCreate.savingCreate")}
        extraFooter={pauseConfirmationPending ? (
          <p
            id="task-editor-pause-submit-hint"
            role="status"
            className="order-first basis-full text-xs leading-relaxed text-[hsl(var(--warning-text))] [overflow-wrap:anywhere] sm:text-right"
          >
            {t("composedSources.v2.pauseSubmitBlockedHint")}
          </p>
        ) : undefined}
      >
        <div ref={formRef} className="space-y-5">
          {createRecovery ? (
            <div
              ref={createRecoveryRef}
              tabIndex={-1}
              className="rounded-md outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <InlineAlert tone="warning" title={t("tasks.createRecovery.title")}>
                <p>{t("tasks.createRecovery.unknown")}</p>
                {createRecovery.phase === "checking" ? <p>{t("tasks.createRecovery.checking")}</p> : null}
                {createRecovery.phase === "failed" ? <p>{t("tasks.createRecovery.refreshFailed")}</p> : null}
                {createRecovery.phase === "ready" ? (
                  <>
                    <p>{possibleMatches.length ? t("tasks.createRecovery.matches") : t("tasks.createRecovery.noMatches")}</p>
                    {possibleMatches.length ? (
                      <ul className="list-disc pl-5">
                        {possibleMatches.map((task) => <li key={task.id}>{task.name} (#{task.id}, {task.nodeName || task.nodeId})</li>)}
                      </ul>
                    ) : null}
                  </>
                ) : null}
                {createRecovery.phase !== "checking" ? (
                  <div className="mt-2 flex flex-wrap gap-2">
                    {createRecovery.phase === "ready" ? (
                      <Button type="button" size="sm" variant="outline" className="h-auto min-h-8 max-w-full whitespace-normal" disabled={formBusy}
                        onClick={() => { returnToDraft.current = true; setCreateRecovery(null); }}>
                        {t("tasks.createRecovery.continue")}
                      </Button>
                    ) : null}
                    <Button type="button" size="sm" variant="outline" className="h-auto min-h-8 max-w-full whitespace-normal" disabled={formBusy} onClick={() => void refreshOptions(true)}>
                      {t("tasks.createRecovery.refresh")}
                    </Button>
                  </div>
                ) : null}
              </InlineAlert>
            </div>
          ) : null}
          {!isEditing && !createRecovery && (optionsUnavailable || nodes.length === 0) ? (
            <InlineAlert tone={optionsUnavailable ? "warning" : "info"} title={t("tasks.createRecovery.prerequisiteTitle")}>
              <p>{t(optionsUnavailable
                ? "tasks.createRecovery.optionsUnavailable"
                : isAdmin ? "tasks.createRecovery.prerequisite" : "tasks.createRecovery.prerequisiteAdmin")}</p>
              {onRefreshOptions ? (
                <div className="mt-2">
                  <Button type="button" size="sm" variant="outline" disabled={formBusy} onClick={() => void refreshOptions(false)}>
                    {refreshingOptions ? t("tasks.createRecovery.checking") : t("tasks.createRecovery.refresh")}
                  </Button>
                  {!refreshingOptions && (optionsRefreshFailed || (refreshedOptions && optionsUnavailable)) ? <p role="alert">{t("tasks.createRecovery.refreshFailed")}</p> : null}
                </div>
              ) : null}
            </InlineAlert>
          ) : null}
          {conflict || needsReload ? (
            <InlineAlert tone="warning" title={t(needsReload ? "taskCreate.scheduleSyncUnavailableTitle" : "taskCreate.conflictStaleRevisionTitle")}>
              <p>{needsReload ? t("taskCreate.scheduleSyncUnavailable") : onReloadTask ? t("taskCreate.conflictStaleRevisionReloadHint") : t("taskCreate.conflictStaleRevision")}</p>
              {onReloadTask && effectiveEditingTask ? (
                <div className="mt-2 flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={formBusy}
                    onClick={() => void handleReloadLatest()}
                  >
                    {reloading ? t("taskCreate.reloadingLatest") : t("taskCreate.reloadLatest")}
                  </Button>
                  {reloadFailed ? (
                    <span className="text-xs text-destructive">{t("taskCreate.reloadLatestFailed")}</span>
                  ) : null}
                </div>
              ) : null}
            </InlineAlert>
          ) : null}

          {scheduleSyncNotice && !needsReload ? (
            <InlineAlert tone="info" title={t("taskCreate.scheduleSyncUnavailableTitle")}>
              {t("taskCreate.scheduleSyncUnavailable")}
            </InlineAlert>
          ) : null}

          {scheduleConflictNotice ? (
            <InlineAlert tone="warning" title={t("taskCreate.scheduleConflictNoticeTitle")}>
              {t("taskCreate.scheduleConflictNotice")}
            </InlineAlert>
          ) : null}

          <TaskObject
            draft={draft}
            setDraft={updateDraft}
            editingTask={effectiveEditingTask}
            isAdmin={isAdmin}
            saving={fieldsDisabled}
            onSelectObject={handleSelectObject}
            onCreatePolicy={onCreatePolicy && isAdmin
              ? () => {
                if (onlyWholeServiceSelected) {
                  leavingRef.current = true;
                  onCreatePolicy();
                } else {
                  leaveFor(onCreatePolicy);
                }
              }
              : undefined}
          />

          {!wholeService ? (
            <>
              <TaskNodeField
                draft={draft}
                setDraft={updateDraft}
                nodes={nodes}
                lockedReason={nodeLockedReason}
                pendingNodeId={pendingNodeId}
                onSelect={() => setPendingNodeId(null)}
                onNodeChange={applyNodeChange}
                onRefresh={onRefreshOptions ? () => void refreshOptions(false) : undefined}
                refreshing={readingNode || refreshingOptions || optionsUnavailable}
                onConnectNode={isAdmin ? () => setConnectingNode(true) : undefined}
                saving={fieldsDisabled}
                error={errors.nodeId}
              />

              {executor === "composed" ? (
                <TaskComposedSources
                  key={draft.backupObject === "database" ? draft.databaseKind : draft.backupObject}
                  single={draft.backupObject === "database"}
                  version={draft.backupObject === "database" ? 1 : draft.composedSourcesVersion}
                  versionLocked={effectiveEditingTask?.backupSources?.version === 2}
                  onVersionChange={isEditing ? handleComposedVersionChange : undefined}
                  nodes={nodes}
                  sources={draftSources(draft)}
                  setSources={setComposedSources}
                  disabled={fieldsDisabled}
                  readOnly={!canEditComposedSources}
                  unreadable={composedUnreadable}
                  validation={effectiveComposedValidation}
                  onValidate={validateComposedDraft}
                  nodeId={toNumberOrNull(draft.nodeId)}
                  token={authToken}
                  credentials={selectableCredentials}
                  credentialsState={credentialsState}
                  onRetryCredentials={() => setCredentialReload((value) => value + 1)}
                  onCreateCredential={isAdmin ? (sourceId) => {
                    credentialCreatedRef.current = false;
                    setCredentialSourceId(sourceId);
                  } : undefined}
                  onPauseConfirmationPendingChange={setPauseReprobePending}
                />
              ) : (
                <TaskContent
                  draft={draft}
                  setDraft={updateDraft}
                  isEditing={isEditing}
                  saving={fieldsDisabled}
                  managedRclone={managedRclone}
                  sourceOptional={sourceOptional}
                  managedSource={managedSource}
                  savedSource={effectiveEditingTask?.rsyncSource}
                  savedTarget={effectiveEditingTask?.rsyncTarget}
                  clearedDockerPath={dockerPrefill?.switched ? dockerPrefill.path : null}
                  onReuseDockerPath={dockerPrefill?.switched ? () => {
                    const reusedPath = dockerPrefill.path;
                    setDockerPrefill(null);
                    setErrors((prev) => ({ ...prev, source: null }));
                    updateDraft((prev) => ({ ...prev, rsyncSource: reusedPath }));
                  } : undefined}
                  onManualSourceEdit={dockerPrefill ? () => setDockerPrefill(null) : undefined}
                  errors={errors}
                />
              )}

              <TaskSchedule
                draft={draft}
                setDraft={updateDraft}
                tasks={tasks ?? []}
                editingTask={effectiveEditingTask}
                savedDraft={savedDraft}
                selectedPolicy={selectedPolicy}
                awaitingSetup={executor === "composed"
                  && (!effectiveEditingTask || composedSetupPhase(effectiveEditingTask) === "pending")}
                saving={fieldsDisabled}
                errors={errors}
                onBuilderValidityChange={handleBuilderValidityChange}
              />

              <TaskVersions
                draft={draft}
                editingTask={effectiveEditingTask}
                databaseOnly={managedSource === "database_only"}
                isAdmin={canManageVersioning}
                authToken={authToken}
                open={open}
                onManageVersions={onManageVersions ? () => leaveFor(onManageVersions) : undefined}
                saving={fieldsDisabled}
              />

              <TaskNameField draft={draft} setDraft={updateDraft} saving={fieldsDisabled} error={errors.name} />

              <TaskAdvanced
                draft={draft}
                setDraft={updateDraft}
                policies={policies}
                editingTask={effectiveEditingTask}
                managedRclone={managedRclone}
                lockedByPolicy={managedSource === "database_only"}
                losesDatabaseExport={losesDatabaseExport}
                saving={fieldsDisabled}
              />
            </>
          ) : null}
        </div>
      </FormDialog>

      {/* Siblings of the task form: a nested form would bubble its submit event through the portal. */}
      {open && connectingNode ? (
        <NodeConnectDialog
          open
          onCancel={() => {
            setConnectingNode(false);
            focusAfterDialog("task-editor-connect-node");
          }}
          onConnected={(nodeId) => void handleNodeConnected(nodeId)}
        />
      ) : null}
      {open && credentialSourceId !== null ? (
        <CredentialEditorDialog
          open
          onOpenChange={(next) => {
            if (next) return;
            setCredentialSourceId(null);
            focusAfterDialog(credentialCreatedRef.current
              ? composedFieldId(credentialSourceId, "credentialId")
              : composedCreateCredentialId(credentialSourceId));
          }}
          initialType="postgres"
          allowedTypes={POSTGRES_CREDENTIAL_TYPES}
          requirePostgresUser
          onCreated={handleCredentialCreated}
          onSaved={() => undefined}
        />
      ) : null}
      {discardDialog}
      {dirty ? <RouteLeaveBlocker leavingRef={leavingRef} /> : null}
    </>
  );
}

export { TaskEditorDialog as TaskCreateDialog };
