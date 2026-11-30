import { useCallback, useLayoutEffect, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { useTranslation } from "react-i18next";
import { Pencil, Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useDialogDraft } from "@/hooks/use-dialog-draft";
import { ApiError } from "@/lib/api/core";
import { isSavedScheduleSyncUnavailableError } from "@/lib/api/tasks-api";
import type {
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
  };
}

function toNumberOrNull(value: string): number | null {
  const parsed = Number(value);
  if (!Number.isFinite(parsed) || parsed <= 0) {
    return null;
  }
  return parsed;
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
    rsyncSource: draft.executorType !== "command" ? draft.rsyncSource.trim() || undefined : undefined,
    rsyncTarget: draft.executorType === "rclone" && !managedRclone ? draft.rsyncTarget.trim() || undefined : undefined,
    executorConfig,
    cronSpec: dependsOnTaskId ? "" : draft.cronSpec.trim(),
  };
}

function buildUpdateInput(task: TaskRecord, draft: TaskDraft, nodeId: number, dependsOnTaskId: number | null, managedRclone: boolean): UpdateTaskInput {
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
  if (draft.executorType !== "command" && draft.rsyncSource.trim() !== baseline.rsyncSource.trim()) {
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
  editingTask?: TaskRecord | null;
  onCloseAutoFocus?: DialogCloseAutoFocus;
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
  editingTask,
  onCloseAutoFocus,
}: TaskEditorDialogProps) {
  const { t } = useTranslation();
  const [reloadedTask, setReloadedTask] = useState<TaskRecord | null>(null);
  const [previousOpen, setPreviousOpen] = useState(open);
  const [previousEditingTask, setPreviousEditingTask] = useState(editingTask);
  const [saving, setSaving] = useState(false);
  const [reloading, setReloading] = useState(false);
  const [reloadFailed, setReloadFailed] = useState(false);
  const [needsReload, setNeedsReload] = useState(false);
  const [archived, setArchived] = useState(false);
  const savedBaselineRef = useRef<TaskDraft | null>(null);
  const saveInFlightRef = useRef(false);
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
  }, [open, editingTask]);

  if (previousOpen !== open || previousEditingTask !== editingTask) {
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
  }

  const effectiveEditingTask = reloadedTask ?? editingTask ?? null;
  const isEditing = Boolean(effectiveEditingTask);
  const managedRclone = isManagedRclone(effectiveEditingTask);
  const [draft, setDraft] = useDialogDraft<TaskDraft, TaskRecord>(
    open,
    defaultDraft,
    editingTask ?? null,
    taskRecordToDraft,
  );
  const draftRef = useRef(draft);
  useLayoutEffect(() => {
    draftRef.current = draft;
  }, [draft]);

  const updateDraft = useCallback<Dispatch<SetStateAction<TaskDraft>>>((action) => {
    setDraft((prev) => {
      const next = typeof action === "function" ? action(prev) : action;
      draftRef.current = next;
      return next;
    });
  }, [setDraft]);

  const selectedPolicy = policies.find((policy) => String(policy.id) === draft.policyId);
  const rsyncSourceOptional = !isEditing && Boolean(selectedPolicy?.sourcePath?.trim());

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

  const handleSave = async () => {
    if (saveInFlightRef.current || saving || reloading || needsReload || conflict || archived || effectiveEditingTask?.archived) return;
    const currentDraft = draftRef.current;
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
    if (currentDraft.executorType === "rsync" && !rsyncSourceOptional && !currentDraft.rsyncSource.trim()) {
      nextErrors.rsyncSource = t("taskCreate.errorRsyncSourceRequired");
    }
    if (!dependsOnTaskId && !cronBuilderValid) {
      nextErrors.cronSpec = t("cron.builderInvalidHint");
    }
    setErrors(nextErrors);
    if (!nodeId || Object.keys(nextErrors).length > 0) {
      return;
    }

    const targetTaskId = effectiveEditingTask?.id ?? null;
    const submittedDraft = { ...currentDraft };
    const capturedSeq = dialogSessionRef.current.seq;
    saveInFlightRef.current = true;
    setSaving(true);
    setScheduleSyncNotice(false);
    setReloadFailed(false);
    try {
      if (effectiveEditingTask) {
        const input = buildUpdateInput(effectiveEditingTask, currentDraft, nodeId, dependsOnTaskId, managedRclone);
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
      if (dialogSessionRef.current.seq !== capturedSeq) {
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
      saveInFlightRef.current = false;
      if (dialogSessionRef.current.seq === capturedSeq) {
        setSaving(false);
      }
    }
  };

  const formBusy = saving || reloading;
  const taskArchived = archived || Boolean(effectiveEditingTask?.archived);
  const fieldsDisabled = formBusy || taskArchived;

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
      submitDisabled={needsReload || conflict || taskArchived}
      onSubmit={handleSave}
      submitLabel={isEditing ? t("taskCreate.submitEdit") : t("taskCreate.submitCreate")}
      savingLabel={isEditing ? t("taskCreate.savingEdit") : t("taskCreate.savingCreate")}
    >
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
        saving={fieldsDisabled}
        errors={errors}
      />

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
        errors={errors}
      />
    </FormDialog>
  );
}

export { TaskEditorDialog as TaskCreateDialog };
