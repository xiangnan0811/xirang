import type { TaskRecord } from "@/types/domain";
import type { DatabaseRepairLookup } from "@/hooks/use-database-repair-previews";
import { composedSetupPhase } from "@/components/task-create-dialog.composed.utils";
import { isTaskActivelyRunning, taskPreviewConnectEligibility } from "@/pages/tasks-page.utils";

export type TaskPrimaryActionKind =
  | "stop"
  | "composed_setup"
  | "repair_checking"
  | "repair"
  | "repair_reason"
  | "resume"
  | "retry"
  | "waiting_upstream"
  | "trigger";

/**
 * True when the server is known to refuse every run of this task until its backup target is fixed.
 * `manual_review` is excluded: a policy with its own hooks can still back up, so its actions stay.
 */
export function databaseRepairBlocksRun(repair: DatabaseRepairLookup | undefined): boolean {
  if (typeof repair !== "object") return false;
  return repair.state === "available"
    || repair.state === "preparing"
    || (repair.state === "blocked" && repair.reason !== "manual_review");
}

export function resolveTaskPrimaryAction(task: TaskRecord, repair?: DatabaseRepairLookup): TaskPrimaryActionKind {
  if (isTaskActivelyRunning(task)) return "stop";
  // Before activation neither resume nor trigger can run a composed task; the next step is setup.
  if (needsComposedSetup(task)) return "composed_setup";
  // Running, retrying or resuming cannot fix a target the server says must be prepared first.
  if (databaseRepairBlocksRun(repair)) {
    return typeof repair === "object" && repair.state === "blocked" ? "repair_reason" : "repair";
  }
  if (task.enabled !== false && task.status === "failed") {
    if (repair === "loading") return "repair_checking";
    if (typeof repair === "object" && repair.state === "blocked") return "repair_reason";
    // Protected backups stopped this write. Retrying repeats it, so the recorded reason comes first.
    // A prepared target replaces the one that failed, so the old failure no longer decides.
    const prepared = typeof repair === "object" && repair.state === "ready";
    if (!prepared && task.lastError?.includes("legacy_fallback_blocked")) return "repair_reason";
  }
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
  // Both capabilities require a local target. Only the server can qualify the registered SSH source.
  return task.isRemoteNode
    ? task.rsyncPublication.remoteVersioningSupported === true
    : task.rsyncPublication.localVersioningSupported === true;
}

export function canManageTaskRcloneVersioning(
  task: TaskRecord,
  canManageRcloneVersioning: boolean,
): boolean {
  return canManageRcloneVersioning && task.executorType === "rclone" && Boolean(task.rclonePublication);
}

/** A composed task needs setup until it is bound to its managed repository, whether or not it is paused. */
export function needsComposedSetup(task: TaskRecord): boolean {
  return task.archived !== true && composedSetupPhase(task) === "pending";
}

export function canSetupComposedSources(task: TaskRecord, canManageComposedSetup: boolean): boolean {
  return canManageComposedSetup && needsComposedSetup(task) && !isTaskActivelyRunning(task);
}

export function hasBrowsableRsyncPreview(task: TaskRecord): boolean {
  return Boolean(
    task.rsyncPublication?.previewRecoveryPointId
    && task.rsyncPublication?.previewBrowseState === "browsable"
    && !isTaskActivelyRunning(task),
  );
}

/**
 * Latest committed managed point of an activated composed task. Browsing it is
 * a read of Backup Assets, independent of the legacy Rsync preview connection,
 * so it is offered only to roles that can open backup data.
 */
export function composedBrowseRecoveryPointId(task: TaskRecord, canBrowseBackupData: boolean): string | null {
  if (!canBrowseBackupData || task.archived === true || composedSetupPhase(task) !== "activated") return null;
  const summary = task.rsyncPublication;
  if (summary?.previewBrowseState !== "browsable" || !summary.previewRecoveryPointId) return null;
  return summary.previewRecoveryPointId;
}

export function hasTaskOverflowActions(params: {
  task: TaskRecord;
  canWriteTasks: boolean;
  canConnectTaskPreview: boolean;
  canBrowseBackupData: boolean;
  canManageRsyncVersioning: boolean;
  canManageRcloneVersioning: boolean;
}): boolean {
  const {
    task,
    canWriteTasks,
    canConnectTaskPreview,
    canBrowseBackupData,
    canManageRsyncVersioning,
    canManageRcloneVersioning,
  } = params;
  const preview = taskPreviewConnectEligibility(task, canConnectTaskPreview);
  return (
    canWriteTasks
    || preview.visible
    || composedBrowseRecoveryPointId(task, canBrowseBackupData) !== null
    || canManageTaskRsyncVersioning(task, canManageRsyncVersioning)
    || canManageTaskRcloneVersioning(task, canManageRcloneVersioning)
  );
}
