import { sortRecentTasks } from "@/pages/overview-page.recent-tasks.utils";
import { currentTaskStatus, linkedWriteRefusal } from "@/pages/tasks-page.utils";
import type { TaskRecord } from "@/types/domain";

/**
 * Logs of a currently failed task: the exact failed run when the task's last finished run is the one that failed.
 * A refusal leaves no run and an older server names none, so those open the task's logs instead.
 */
export function currentFailureLogsHref(task: TaskRecord): string {
  const { id, status, lastFinishedStatus, lastFinishedRunId } = task;
  return status === "failed" && lastFinishedStatus === "failed" && lastFinishedRunId
    ? `/app/logs?task=${id}&run=${lastFinishedRunId}`
    : `/app/logs?task=${id}`;
}

/**
 * Current actionable failures across all visible tasks.
 * Archived tasks, active runs, repaired-target histories, and linked write refusals are excluded.
 */
export function selectCurrentFailedTasks(tasks: readonly TaskRecord[]): TaskRecord[] {
  const failed = tasks.filter(
    (task) =>
      task.archived !== true
      && currentTaskStatus(task) === "failed"
      && !linkedWriteRefusal(task),
  );
  return sortRecentTasks(failed, failed.length);
}
