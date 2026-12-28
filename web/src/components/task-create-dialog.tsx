import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type Dispatch, type SetStateAction } from "react";
import { useTranslation } from "react-i18next";
import { Pencil, Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useDialogDraft } from "@/hooks/use-dialog-draft";
import { ApiError, getAuthSessionGeneration, subscribeAuthSessionGeneration } from "@/lib/api/core";
import { apiClient } from "@/lib/api/client";
import { isSavedScheduleSyncUnavailableError } from "@/lib/api/tasks-api";
import type {
  AppCredential,
  BackupSourcesConfig,
  NewTaskInput,
  NodeRecord,
  PolicyRecord,
  ResticRepositoryVersion,
  TaskExecutorType,
  TaskRecord,
  UpdateTaskInput,
} from "@/types/domain";
import { TaskBasics } from "@/components/task-create-dialog.basics";
import { TaskSchedule } from "@/components/task-create-dialog.schedule";
import { TaskAdvanced } from "@/components/task-create-dialog.advanced";
import { TaskComposedSources, type ComposedCredentialsState } from "@/components/task-create-dialog.composed";
import {
  draftsToConfig,
  hasComposedErrors,
  sameComposedDrafts,
  sourcesToDrafts,
  validateComposedSources,
  type ComposedSourceDraft,
  type ComposedValidation,
} from "@/components/task-create-dialog.composed.utils";

export type TaskDraft = {
  name: string;
  nodeId: string;
  policyId: string;
  dependsOnTaskId: string;
  executorType: TaskExecutorType;
  rsyncSource: string;
  rsyncTarget: string;
  cronSpec: string;
  command: string;
  resticPassword: string;
  resticPasswordConfigured: boolean;
  resticExcludePatterns: string;
  resticRepositoryVersion: "" | "1" | "2";
  rcloneBandwidthLimit: string;
  rcloneTransfers: string;
  composedSources: ComposedSourceDraft[];
};

const defaultDraft: TaskDraft = {
  name: "",
  nodeId: "",
  policyId: "",
  dependsOnTaskId: "",
  executorType: "rsync",
  rsyncSource: "",
  rsyncTarget: "",
  cronSpec: "",
  command: "",
  resticPassword: "",
  resticPasswordConfigured: false,
  resticExcludePatterns: "",
  resticRepositoryVersion: "",
  rcloneBandwidthLimit: "",
  rcloneTransfers: "",
  composedSources: [],
};

function parseExcludePatterns(raw: string): string[] {
  return raw.split("\n").map((pattern) => pattern.trim()).filter(Boolean);
}

function sameStringList(left: string[], right: string[]): boolean {
  return left.length === right.length && left.every((item, index) => item === right[index]);
}

function mergeTaskDraftThreeWay(
  currentDraft: TaskDraft,
  previousBaseline: TaskDraft,
  latestDraft: TaskDraft,
): { mergedDraft: TaskDraft; scheduleConflict: boolean } {
  const merged: TaskDraft = { ...latestDraft };
  const copyIfEdited = <K extends keyof TaskDraft>(key: K) => {
    if (key === "dependsOnTaskId" || key === "cronSpec") {
      return;
    }
    if (key === "composedSources") {
      if (!sameComposedDrafts(currentDraft.composedSources, previousBaseline.composedSources)) {
        merged.composedSources = currentDraft.composedSources;
      }
      return;
    }
    if (currentDraft[key] !== previousBaseline[key]) {
      merged[key] = currentDraft[key];
    }
  };
  (Object.keys(latestDraft) as Array<keyof TaskDraft>).forEach(copyIfEdited);

  const localEditedSchedule =
    currentDraft.dependsOnTaskId !== previousBaseline.dependsOnTaskId
    || currentDraft.cronSpec !== previousBaseline.cronSpec;
  const remoteEditedSchedule =
    latestDraft.dependsOnTaskId !== previousBaseline.dependsOnTaskId
    || latestDraft.cronSpec !== previousBaseline.cronSpec;

  if (localEditedSchedule) {
    merged.dependsOnTaskId = currentDraft.dependsOnTaskId;
    merged.cronSpec = currentDraft.dependsOnTaskId ? "" : currentDraft.cronSpec;
  } else {
    merged.dependsOnTaskId = latestDraft.dependsOnTaskId;
    merged.cronSpec = latestDraft.dependsOnTaskId ? "" : latestDraft.cronSpec;
  }

  const scheduleConflict =
    localEditedSchedule
    && remoteEditedSchedule
    && (merged.dependsOnTaskId !== latestDraft.dependsOnTaskId || merged.cronSpec !== latestDraft.cronSpec);

  return { mergedDraft: merged, scheduleConflict };
}

function resticSettingsFromTask(task: TaskRecord): { excludePatterns: string; repositoryVersion: TaskDraft["resticRepositoryVersion"] } {
  const settings = task.executorType === "restic" ? task.executorSettings : undefined;
  if (!settings || !("excludePatterns" in settings)) {
    return { excludePatterns: "", repositoryVersion: "" };
  }
  const version = settings.repositoryVersion;
  return {
    excludePatterns: settings.excludePatterns.join("\n"),
    repositoryVersion: version === 1 ? "1" : version === 2 ? "2" : "",
  };
}

function rcloneSettingsFromTask(task: TaskRecord): { bandwidthLimit: string; transfers: string } {
  const settings = task.executorType === "rclone" ? task.executorSettings : undefined;
  if (!settings || !("bandwidthLimit" in settings)) {
    return { bandwidthLimit: "", transfers: "" };
  }
  return {
    bandwidthLimit: settings.bandwidthLimit,
    transfers: settings.transfers > 0 ? String(settings.transfers) : "",
  };
}

function taskRecordToDraft(task: TaskRecord): TaskDraft {
  const restic = resticSettingsFromTask(task);
  const rclone = rcloneSettingsFromTask(task);
  return {
    name: task.name ?? task.policyName ?? "",
    nodeId: task.nodeId ? String(task.nodeId) : "",
    policyId: task.policyId ? String(task.policyId) : "",
    dependsOnTaskId: task.dependsOnTaskId ? String(task.dependsOnTaskId) : "",
    executorType: task.executorType ?? "rsync",
    rsyncSource: task.rsyncSource ?? "",
    rsyncTarget: task.rsyncTarget ?? "",
    cronSpec: task.cronSpec ?? "",
    command: task.command ?? "",
    resticPassword: "",
    resticPasswordConfigured: task.executorSecretsConfigured?.repositoryPassword === true,
    resticExcludePatterns: restic.excludePatterns,
    resticRepositoryVersion: restic.repositoryVersion,
    rcloneBandwidthLimit: rclone.bandwidthLimit,
    rcloneTransfers: rclone.transfers,
    composedSources: task.executorType === "composed" ? sourcesToDrafts(task.backupSources) : [],
  };
}

function toNumberOrNull(value: string): number | null {
  const parsed = Number(value);
  if (!Number.isFinite(parsed) || parsed <= 0) {
    return null;
  }
  return parsed;
}

export type PolicyManagedSource = "database_only" | "directory";

/** The bound policy owns the source of a task it generated; a manual or relinked task owns its own. */
function policyManagedSource(
  task: TaskRecord | null,
  draft: TaskDraft,
  policies: PolicyRecord[],
): PolicyManagedSource | null {
  if (
    task?.source !== "policy"
    || !task.policyId
    || draft.policyId !== String(task.policyId)
    || draft.executorType !== "rsync"
  ) {
    return null;
  }
  const policy = policies.find((item) => item.id === task.policyId);
  // Only a database-only policy generates an Rsync task without a source, even while policies are unavailable.
  if (policy ? policy.backupScope === "database_only" : !task.rsyncSource?.trim()) return "database_only";
  return policy?.backupScope === "database_and_files" || policy?.legacyExportSource ? "directory" : null;
}

function parseTransfersField(value: string): number {
  const trimmed = value.trim();
  if (trimmed === "") {
    return 0;
  }
  const parsed = Number(trimmed);
  return Number.isInteger(parsed) && parsed >= 0 ? parsed : 0;
}

function parseRepositoryVersion(value: TaskDraft["resticRepositoryVersion"]): ResticRepositoryVersion | null {
  if (value === "1") return 1;
  if (value === "2") return 2;
  return null;
}
function isManagedRclone(task: TaskRecord | null | undefined): boolean {
  return task?.executorType === "rclone"
    && task.rclonePublication?.mode !== undefined
    && task.rclonePublication.mode !== "legacy_mutable";
}

function buildCreateInput(draft: TaskDraft, nodeId: number, dependsOnTaskId: number | null, managedRclone: boolean): NewTaskInput {
  let executorConfig: string | undefined;
  if (draft.executorType === "restic") {
    const config: Record<string, unknown> = {
      repository_password: draft.resticPassword,
      exclude_patterns: parseExcludePatterns(draft.resticExcludePatterns),
    };
    const version = parseRepositoryVersion(draft.resticRepositoryVersion);
    if (version !== null) {
      config.repository_version = version;
    }
    executorConfig = JSON.stringify(config);
  } else if (draft.executorType === "rclone" && !managedRclone) {
    const transfers = toNumberOrNull(draft.rcloneTransfers);
    const config: Record<string, unknown> = {};
    const bandwidth = draft.rcloneBandwidthLimit.trim();
    if (bandwidth) {
      config.bandwidth_limit = bandwidth;
    }
    if (transfers !== null) {
      config.transfers = transfers;
    }
    executorConfig = JSON.stringify(config);
  }

  return {
    name: draft.name.trim(),
    nodeId,
    policyId: toNumberOrNull(draft.policyId),
    dependsOnTaskId,
    executorType: draft.executorType,
    command: draft.executorType === "command" ? draft.command.trim() || undefined : undefined,
    rsyncSource: draft.executorType !== "command" && draft.executorType !== "composed" ? draft.rsyncSource.trim() || undefined : undefined,
    rsyncTarget: draft.executorType === "rclone" && !managedRclone ? draft.rsyncTarget.trim() || undefined : undefined,
    executorConfig,
    backupSources: draft.executorType === "composed" ? draftsToConfig(draft.composedSources) : undefined,
    cronSpec: dependsOnTaskId ? "" : draft.cronSpec.trim(),
  };
}

function buildUpdateInput(
  task: TaskRecord,
  draft: TaskDraft,
  nodeId: number,
  dependsOnTaskId: number | null,
  managedRclone: boolean,
  composedSourcesEditable: boolean,
): UpdateTaskInput {
  const baseline = taskRecordToDraft(task);
  const input: UpdateTaskInput = {
    expectedRevision: task.revision ?? "",
  };

  const name = draft.name.trim();
  if (name !== baseline.name.trim()) {
    input.name = name;
  }
  const baselineNodeId = toNumberOrNull(baseline.nodeId);
  if (nodeId !== baselineNodeId) {
    input.nodeId = nodeId;
  }
  const policyId = toNumberOrNull(draft.policyId);
  const baselinePolicyId = toNumberOrNull(baseline.policyId);
  if (policyId !== baselinePolicyId) {
    input.policyId = policyId;
  }
  const baselineDependsOn = toNumberOrNull(baseline.dependsOnTaskId);
  if (dependsOnTaskId !== baselineDependsOn) {
    input.dependsOnTaskId = dependsOnTaskId;
  }
  if (draft.executorType !== baseline.executorType) {
    input.executorType = draft.executorType;
  }
  if (draft.executorType === "command" && draft.command.trim() !== baseline.command.trim()) {
    input.command = draft.command.trim();
  }
  if (draft.executorType !== "command" && draft.executorType !== "composed" && draft.rsyncSource.trim() !== baseline.rsyncSource.trim()) {
    input.rsyncSource = draft.rsyncSource.trim();
  }
  if (draft.executorType === "rclone" && !managedRclone && draft.rsyncTarget.trim() !== baseline.rsyncTarget.trim()) {
    input.rsyncTarget = draft.rsyncTarget.trim();
  }

  const effectiveCronSpec = dependsOnTaskId !== null ? "" : draft.cronSpec.trim();
  if (effectiveCronSpec !== baseline.cronSpec.trim() || (dependsOnTaskId !== null && dependsOnTaskId !== baselineDependsOn)) {
    input.cronSpec = effectiveCronSpec;
  }

  if (draft.executorType === "restic") {
    const excludePatterns = parseExcludePatterns(draft.resticExcludePatterns);
    const baselineExcludes = parseExcludePatterns(baseline.resticExcludePatterns);
    const repositoryVersion = parseRepositoryVersion(draft.resticRepositoryVersion);
    const baselineVersion = parseRepositoryVersion(baseline.resticRepositoryVersion);
    const settings: NonNullable<UpdateTaskInput["executorSettings"]> = {};
    if (!sameStringList(excludePatterns, baselineExcludes)) {
      settings.excludePatterns = excludePatterns;
    }
    if (repositoryVersion !== baselineVersion) {
      settings.repositoryVersion = repositoryVersion;
    }
    if (Object.keys(settings).length > 0) {
      input.executorSettings = settings;
    }
    const password = draft.resticPassword;
    if (password.trim() !== "") {
      input.executorSecrets = { repositoryPassword: password };
    }
  } else if (draft.executorType === "rclone" && !managedRclone) {
    const bandwidth = draft.rcloneBandwidthLimit.trim();
    const baselineBandwidth = baseline.rcloneBandwidthLimit.trim();
    const transfers = parseTransfersField(draft.rcloneTransfers);
    const baselineTransfers = parseTransfersField(baseline.rcloneTransfers);
    const settings: NonNullable<UpdateTaskInput["executorSettings"]> = {};
    if (bandwidth !== baselineBandwidth) {
      settings.bandwidthLimit = bandwidth;
    }
    if (transfers !== baselineTransfers) {
      settings.transfers = transfers;
    }
    if (Object.keys(settings).length > 0) {
      input.executorSettings = settings;
    }
  }

  if (
    draft.executorType === "composed"
    && composedSourcesEditable
    && (baseline.executorType !== "composed" || !sameComposedDrafts(draft.composedSources, baseline.composedSources))
  ) {
    input.backupSources = draftsToConfig(draft.composedSources);
  }

  return input;
}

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
  useLayoutEffect(() => {
    if (!createRecovery && returnToDraft.current) {
      returnToDraft.current = false;
      document.getElementById("task-editor-name")?.focus();
    }
  }, [createRecovery]);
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
  const [errors, setErrors] = useState<{
    name?: string | null;
    nodeId?: string | null;
    rsyncSource?: string | null;
    cronSpec?: string | null;
  }>({});
  const [conflict, setConflict] = useState(false);
  const [scheduleConflictNotice, setScheduleConflictNotice] = useState(false);
  const [scheduleSyncNotice, setScheduleSyncNotice] = useState(false);
  const [composedValidation, setComposedValidation] = useState<ComposedValidation | null>(null);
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
  }

  const effectiveEditingTask = reloadedTask ?? editingTask ?? null;
  const isEditing = Boolean(effectiveEditingTask);
  const managedRclone = isManagedRclone(effectiveEditingTask);
  const editingComposed = effectiveEditingTask?.executorType === "composed";
  // An unreadable saved config is never rebuilt from partial rows; sources stay as saved.
  const composedUnreadable = editingComposed && !effectiveEditingTask?.backupSources;
  const composedSourcesEditable = canEditComposedSources && !composedUnreadable;
  const [draft, setDraft] = useDialogDraft<TaskDraft, TaskRecord>(
    open,
    defaultDraft,
    editingTask ?? null,
    taskRecordToDraft,
  );
  const draftRef = useRef(draft);
  const draftIdentityRef = useRef({ authToken, authGeneration });
  useLayoutEffect(() => {
    if (draftIdentityRef.current.authToken !== authToken || draftIdentityRef.current.authGeneration !== authGeneration) {
      draftIdentityRef.current = { authToken, authGeneration };
      const fresh = editingTask ? taskRecordToDraft(editingTask) : defaultDraft;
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

  const selectedPolicy = policies.find((policy) => String(policy.id) === draft.policyId);
  const rsyncSourceOptional = !isEditing && Boolean(selectedPolicy?.sourcePath?.trim());
  const managedSource = policyManagedSource(effectiveEditingTask, draft, policies);
  const boundPolicyId = effectiveEditingTask?.policyId ? String(effectiveEditingTask.policyId) : "";
  // Relinking turns a generated task into a manual one, which never exports the database.
  const losesDatabaseExport = effectiveEditingTask?.source === "policy"
    && draft.policyId !== boundPolicyId
    && Boolean(policies.find((policy) => String(policy.id) === boundPolicyId)?.appProfile);

  // Load app credentials only while editable composed sources are shown (reading them needs
  // app_credentials:read, which read-only roles lack); the request key also tracks retries.
  const credentialKey = open && draft.executorType === "composed" && composedSourcesEditable && authToken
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
  const credentials = credentialsState === "ready" ? credentialLoad?.list ?? null : null;

  const setComposedSources = useCallback((update: (prev: ComposedSourceDraft[]) => ComposedSourceDraft[]) => {
    updateDraft((prev) => ({ ...prev, composedSources: update(prev.composedSources) }));
  }, [updateDraft]);

  const validateComposedDraft = (): BackupSourcesConfig | null => {
    const validation = validateComposedSources(draftRef.current.composedSources, credentials);
    setComposedValidation(validation);
    return hasComposedErrors(validation) ? null : draftsToConfig(draftRef.current.composedSources);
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
    if (saveInFlightRef.current || saving || reloading || refreshingOptions || createRecovery || (!isEditing && optionsUnavailable) || needsReload || conflict || archived || effectiveEditingTask?.archived) return;
    const sourceManaged = policyManagedSource(effectiveEditingTask, draftRef.current, policies) !== null;
    // A source typed while another executor was selected must not override the policy's.
    const currentDraft = sourceManaged
      ? { ...draftRef.current, rsyncSource: effectiveEditingTask?.rsyncSource ?? "" }
      : draftRef.current;
    const dependsOnTaskId = toNumberOrNull(currentDraft.dependsOnTaskId);
    const nextErrors: {
      name?: string | null;
      nodeId?: string | null;
      rsyncSource?: string | null;
      cronSpec?: string | null;
    } = {};
    const nodeId = toNumberOrNull(currentDraft.nodeId);
    if (!nodeId) {
      nextErrors.nodeId = t("taskCreate.errorNodeRequired");
    }
    if (!currentDraft.name.trim()) {
      nextErrors.name = t("taskCreate.errorNameRequired");
    }
    if (currentDraft.executorType === "rsync" && !rsyncSourceOptional && !sourceManaged && !currentDraft.rsyncSource.trim()) {
      nextErrors.rsyncSource = t("taskCreate.errorRsyncSourceRequired");
    }
    if (!dependsOnTaskId && !cronBuilderValid) {
      nextErrors.cronSpec = t("cron.builderInvalidHint");
    }
    let composedInvalid = false;
    if (currentDraft.executorType === "composed") {
      const sourcesChanged = !effectiveEditingTask
        || effectiveEditingTask.executorType !== "composed"
        || !sameComposedDrafts(currentDraft.composedSources, taskRecordToDraft(effectiveEditingTask).composedSources);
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
    if (!nodeId || Object.keys(nextErrors).length > 0 || composedInvalid) {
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
        const input = buildUpdateInput(effectiveEditingTask, currentDraft, nodeId, dependsOnTaskId, managedRclone, composedSourcesEditable);
        if (!input.expectedRevision) {
          setConflict(true);
          return;
        }
        await onUpdate?.(input);
      } else {
        await onCreate?.(buildCreateInput(currentDraft, nodeId, dependsOnTaskId, managedRclone));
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

  return (
    <FormDialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) {
          setConflict(false);
          setScheduleConflictNotice(false);
          setReloadFailed(false);
          setScheduleSyncNotice(false);
          setCronBuilderValid(true);
          setReloadedTask(null);
        }
        onOpenChange(nextOpen);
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
      submitDisabled={needsReload || conflict || taskArchived || Boolean(createRecovery) || (!isEditing && optionsUnavailable)}
      onSubmit={handleSave}
      submitLabel={isEditing ? t("taskCreate.submitEdit") : t("taskCreate.submitCreate")}
      savingLabel={isEditing ? t("taskCreate.savingEdit") : t("taskCreate.savingCreate")}
    >
      {createRecovery ? (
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
      ) : null}
      {!isEditing && !createRecovery && (optionsUnavailable || nodes.length === 0 || policies.length === 0) ? (
        <InlineAlert tone={optionsUnavailable ? "warning" : "info"} title={t("tasks.createRecovery.prerequisiteTitle")}>
          {optionsUnavailable ? <p>{t("tasks.createRecovery.optionsUnavailable")}</p> : null}
          {!optionsUnavailable && nodes.length === 0 ? (
            <p>{t("tasks.createRecovery.prerequisite")} <a className="underline" href="/app/nodes" target="_blank" rel="noreferrer">{t("tasks.createRecovery.openNodes")}</a></p>
          ) : null}
          {!optionsUnavailable && policies.length === 0 ? (
            <p>{t("tasks.createRecovery.policyPrerequisite")} <a className="underline" href="/app/policies" target="_blank" rel="noreferrer">{t("tasks.createRecovery.openPolicies")}</a></p>
          ) : null}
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

      <TaskBasics
        draft={draft}
        setDraft={updateDraft}
        nodes={nodes}
        policies={policies}
        tasks={tasks}
        editingTask={effectiveEditingTask}
        allowComposedExecutor={isEditing ? editingComposed : canEditComposedSources}
        lockedByPolicy={managedSource === "database_only"}
        saving={fieldsDisabled}
        errors={errors}
      />

      {losesDatabaseExport ? (
        <InlineAlert tone="warning">{t("taskCreate.policyDetachWarning")}</InlineAlert>
      ) : null}

      <TaskSchedule
        draft={draft}
        setDraft={updateDraft}
        saving={fieldsDisabled}
        error={errors.cronSpec}
        onBuilderValidityChange={handleBuilderValidityChange}
      />

      <TaskAdvanced
        draft={draft}
        setDraft={updateDraft}
        isEditing={isEditing}
        saving={fieldsDisabled}
        savedTarget={effectiveEditingTask?.rsyncTarget}
        managedRclone={managedRclone}
        rsyncSourceOptional={rsyncSourceOptional}
        managedSource={managedSource}
        savedSource={effectiveEditingTask?.rsyncSource}
        errors={errors}
      />

      {draft.executorType === "composed" ? (
        <TaskComposedSources
          sources={draft.composedSources}
          setSources={setComposedSources}
          disabled={fieldsDisabled}
          readOnly={!canEditComposedSources}
          unreadable={composedUnreadable}
          validation={composedValidation}
          onValidate={validateComposedDraft}
          nodeId={toNumberOrNull(draft.nodeId)}
          token={authToken}
          credentials={credentials}
          credentialsState={credentialsState}
          onRetryCredentials={() => setCredentialReload((value) => value + 1)}
        />
      ) : null}
    </FormDialog>
  );
}

export { TaskEditorDialog as TaskCreateDialog };
