import type { TaskRunRecord } from "@/types/domain";

/** Display mappers render a missing time as "-". */
export function hasRunTime(value: string | undefined): value is string {
  return Boolean(value) && value !== "-";
}

export function canceledBeforeStart(run: TaskRunRecord): boolean {
  return run.status === "canceled" && hasRunTime(run.finishedAt) && !hasRunTime(run.startedAt);
}

/** Restores, drills, migrations and unrecognised sources never stand for a backup of the task. */
const IS_BACKUP_TRIGGER: Record<TaskRunRecord["triggerType"], boolean> = {
  manual: true,
  cron: true,
  retry: true,
  chain: true,
  auto: true,
  restore: false,
  drill: false,
  migration: false,
  unknown: false,
};

export function isBackupRun(run: TaskRunRecord): boolean {
  return IS_BACKUP_TRIGGER[run.triggerType];
}

/** The backup version the server linked to this exact run. Conflicting links identify nothing. */
export function runRecoveryPointId(run: TaskRunRecord): string | undefined {
  const { composedRecoveryPointId: composed, rsyncRecoveryPointId: rsync } = run;
  if (!isBackupRun(run) || (composed && rsync && composed !== rsync)) return undefined;
  return composed ?? rsync;
}
