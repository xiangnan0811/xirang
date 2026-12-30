import type { TaskRecord } from "@/types/domain";
import type { DatabaseRepairLookup } from "@/hooks/use-database-repair-previews";
import { composedSetupPhase } from "@/components/task-create-dialog.composed.utils";
import { awaitingBackupAfterRepair } from "@/lib/task-repair-state";
import {
  currentTaskStatus,
  isDatabaseRepairIncomplete,
  isTaskActivelyRunning,
  taskActivity,
  taskPreviewConnectEligibility,
  type TaskActivity,
} from "@/pages/tasks-page.utils";

export type TaskPrimaryActionKind =
  | "stop"
  | "composed_setup"
  | "repair_checking"
  | "repair"
  | "repair_reason"
  | "view_policy"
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

export type TaskRunBlock = "active" | "archived" | "setup" | "repair" | "policy_disabled" | "paused" | "upstream";

/**
 * Why a new run cannot be requested for this task, most decisive reason first, or null when it can.
 * Shared by the single-task actions and the batch trigger. A loaded preview is newer than the list
 * summary, so it decides whether the backup target is ready.
 */
export function taskRunBlock(task: TaskRecord, repair?: DatabaseRepairLookup): TaskRunBlock | null {
  if (isTaskActivelyRunning(task)) return "active";
  if (task.archived === true) return "archived";
  // Before activation neither resume nor trigger can run a composed task; the next step is setup.
  if (needsComposedSetup(task)) return "setup";
  // Running, retrying or resuming cannot fix a target the server says must be prepared first.
  if (typeof repair === "object" ? databaseRepairBlocksRun(repair) : isDatabaseRepairIncomplete(task)) return "repair";
  // Enabling the task cannot help while its policy is off.
  if (task.policyEnabled === false) return "policy_disabled";
  if (task.enabled === false) return "paused";
  if (task.dependsOnTaskId) return "upstream";
  return null;
}

/** The one prominent next step, or null when the task has none. */
export function resolveTaskPrimaryAction(task: TaskRecord, repair?: DatabaseRepairLookup): TaskPrimaryActionKind | null {
  const block = taskRunBlock(task, repair);
  if (block === "active") return "stop";
  if (block === "archived") return null;
  if (block === "setup") return "composed_setup";
  if (block === "repair") return typeof repair === "object" && repair.state === "blocked" ? "repair_reason" : "repair";
  if (block === "policy_disabled") return "view_policy";
  if (block === "paused") return "resume";
  const failed = currentTaskStatus(task) === "failed";
  if (failed) {
    if (repair === "loading") return "repair_checking";
    if (typeof repair === "object" && repair.state === "blocked") return "repair_reason";
  }
  if (block === "upstream") return "waiting_upstream";
  return failed ? "retry" : "trigger";
}

/** A failed task keeps its protected retry prominent; an ordinary new run stays reachable from the menu. */
export function offersSecondaryRun(task: TaskRecord, repair?: DatabaseRepairLookup): boolean {
  if (taskRunBlock(task, repair) !== null) return false;
  const primary = resolveTaskPrimaryAction(task, repair);
  return primary === "retry" || primary === "repair_reason";
}

export type TaskDisplayState =
  | TaskActivity
  | "setup_required"
  | "repair_required"
  | "repair_incomplete"
  | "repair_blocked"
  | "policy_disabled"
  | "paused"
  | "awaiting_backup"
  | "result";

/** The single leading status of a card or row. It follows the same order as the primary action. */
export function resolveTaskDisplayState(task: TaskRecord, repair?: DatabaseRepairLookup): TaskDisplayState {
  switch (taskRunBlock(task, repair)) {
    case "active":
      return taskActivity(task) ?? "running";
    case "setup":
      return "setup_required";
    case "repair":
      if (typeof repair !== "object" || repair.state === "preparing") return "repair_incomplete";
      return repair.state === "blocked" ? "repair_blocked" : "repair_required";
    case "policy_disabled":
      return "policy_disabled";
    case "archived":
    case "paused":
      return "paused";
    default:
      return awaitingBackupAfterRepair(task) ? "awaiting_backup" : "result";
  }
}

export function taskRunLabelKey(task: TaskRecord): "tasks.triggerBackup" | "tasks.trigger" {
  switch (task.executorType) {
    case "rsync":
    case "restic":
    case "rclone":
    case "composed":
      return "tasks.triggerBackup";
    default:
      return "tasks.trigger";
  }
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

/** Why the version setup is not offered for a file backup that could otherwise have it; null when it is, or never applies. */
export function versioningUnavailableReason(
  task: TaskRecord,
  access: { canWriteTasks: boolean; canManageVersioning: boolean },
): "admin" | "database" | "unsupported" | null {
  const publication = task.executorType === "rsync"
    ? task.rsyncPublication
    : task.executorType === "rclone" ? task.rclonePublication : undefined;
  // Without a publication summary nothing is known about this task, so nothing is claimed.
  if (!access.canWriteTasks || task.archived === true || !publication) return null;
  // Only a database-only policy generates an Rsync task without a source.
  const database = task.executorType === "rsync" && task.source === "policy" && !task.rsyncSource?.trim();
  if (!access.canManageVersioning) return database ? "database" : "admin";
  if (canManageTaskRsyncVersioning(task, true) || canManageTaskRcloneVersioning(task, true)) return null;
  return database ? "database" : "unsupported";
}

/** How many copies the task keeps as configured now; null when Xirang does not manage them or cannot tell. */
export function taskCopies(task: TaskRecord): "latest" | "versions" | null {
  switch (task.executorType) {
    case "restic":
      return "versions";
    case "composed":
      return composedSetupPhase(task) === "activated" ? "versions" : null;
    case "rsync":
    case "rclone": {
      const publication = task.executorType === "rsync" ? task.rsyncPublication : task.rclonePublication;
      if (!publication) return null;
      return publication.mode === "legacy_mutable" ? "latest" : "versions";
    }
    default:
      return null;
  }
}

/** A composed task needs setup until it is bound to its managed repository, whether or not it is paused. */
export function needsComposedSetup(task: TaskRecord): boolean {
  return task.archived !== true && composedSetupPhase(task) === "pending";
}

export function canSetupComposedSources(task: TaskRecord, canManageComposedSetup: boolean): boolean {
  return canManageComposedSetup && needsComposedSetup(task) && !isTaskActivelyRunning(task);
}

/**
 * Latest committed managed point of an activated composed task. Browsing it is
 * a read of Backup Assets, independent of the legacy Rsync preview connection,
 * so it is offered only to roles that can open backup data.
 */
function composedBrowseRecoveryPointId(task: TaskRecord, canBrowseBackupData: boolean): string | null {
  if (!canBrowseBackupData || task.archived === true || composedSetupPhase(task) !== "activated") return null;
  const summary = task.rsyncPublication;
  if (summary?.previewBrowseState !== "browsable" || !summary.previewRecoveryPointId) return null;
  return summary.previewRecoveryPointId;
}

/**
 * How this user reaches the task's backup files: open a listed copy, or link and index it first. Null when neither
 * applies. The task menu and the execution history share it.
 */
export type TaskFilesEntry =
  | { kind: "open"; recoveryPointId: string; canReconnect: boolean }
  | { kind: "connect"; disabled: boolean };

export function taskFilesEntry(
  task: TaskRecord,
  access: { canConnectTaskPreview: boolean; canBrowseBackupData: boolean },
): TaskFilesEntry | null {
  const composedPointId = composedBrowseRecoveryPointId(task, access.canBrowseBackupData);
  if (composedPointId) return { kind: "open", recoveryPointId: composedPointId, canReconnect: false };
  if (task.archived === true || task.executorType !== "rsync" || !task.rsyncPublication) return null;
  const { mode, previewBrowseState, previewRecoveryPointId } = task.rsyncPublication;
  const connect = taskPreviewConnectEligibility(task, access.canConnectTaskPreview);
  // A run rewrites the legacy copy in place; a committed version stays readable while the next one is written.
  const readable = connect.visible ? !connect.disabled : mode !== "legacy_mutable";
  if (previewRecoveryPointId && previewBrowseState === "browsable" && access.canBrowseBackupData && readable) {
    return { kind: "open", recoveryPointId: previewRecoveryPointId, canReconnect: connect.visible };
  }
  return connect.visible ? { kind: "connect", disabled: connect.disabled } : null;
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
  return (
    canWriteTasks
    || taskFilesEntry(task, { canConnectTaskPreview, canBrowseBackupData }) !== null
    || canManageTaskRsyncVersioning(task, canManageRsyncVersioning)
    || canManageTaskRcloneVersioning(task, canManageRcloneVersioning)
  );
}
