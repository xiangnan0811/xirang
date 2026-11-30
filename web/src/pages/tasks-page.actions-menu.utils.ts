import type { TaskRecord } from "@/types/domain";
import { isTaskActivelyRunning, taskPreviewConnectEligibility } from "@/pages/tasks-page.utils";

export type TaskPrimaryActionKind = "stop" | "resume" | "retry" | "waiting_upstream" | "trigger";

export function resolveTaskPrimaryAction(task: TaskRecord): TaskPrimaryActionKind {
  if (isTaskActivelyRunning(task)) return "stop";
  if (task.enabled === false) return "resume";
  if (task.dependsOnTaskId) return "waiting_upstream";
  if (task.status === "failed") return "retry";
  return "trigger";
}

export function canManageTaskRsyncVersioning(
  task: TaskRecord,
  canManageRsyncVersioning: boolean,
): boolean {
  if (!canManageRsyncVersioning || task.executorType !== "rsync" || !task.rsyncPublication) {
    return false;
  }
  if (task.rsyncPublication.mode !== "legacy_mutable") {
    return true;
  }
  return task.rsyncPublication.localVersioningSupported === true && !task.isRemoteNode;
}

export function canManageTaskRcloneVersioning(
  task: TaskRecord,
  canManageRcloneVersioning: boolean,
): boolean {
  return canManageRcloneVersioning && task.executorType === "rclone" && Boolean(task.rclonePublication);
}

export function hasBrowsableRsyncPreview(task: TaskRecord): boolean {
  return Boolean(
    task.rsyncPublication?.previewRecoveryPointId
    && task.rsyncPublication?.previewBrowseState === "browsable"
    && !isTaskActivelyRunning(task),
  );
}

export function hasTaskOverflowActions(params: {
  task: TaskRecord;
  canWriteTasks: boolean;
  canConnectTaskPreview: boolean;
  canManageRsyncVersioning: boolean;
  canManageRcloneVersioning: boolean;
}): boolean {
  const {
    task,
    canWriteTasks,
    canConnectTaskPreview,
    canManageRsyncVersioning,
    canManageRcloneVersioning,
  } = params;
  const preview = taskPreviewConnectEligibility(task, canConnectTaskPreview);
  return (
    canWriteTasks
    || preview.visible
    || canManageTaskRsyncVersioning(task, canManageRsyncVersioning)
    || canManageTaskRcloneVersioning(task, canManageRcloneVersioning)
  );
}
