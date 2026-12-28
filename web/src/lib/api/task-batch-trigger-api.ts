import { request } from "./core";

export type BatchTriggerRevision = {
  taskId: number;
  expectedRevision: string;
  expectedPolicyRevision?: string;
};

export type BatchTriggerTaskResult = {
  taskId: number;
  runId?: number;
  error?: string;
};

export type BatchTriggerResult = {
  total: number;
  successCount: number;
  triggered: number;
  failed: number;
  unconfirmed?: number;
  succeededTaskIds: number[];
  results: BatchTriggerTaskResult[];
};

function positiveSafeInteger(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? value : undefined;
}

export function createTaskBatchTriggerApi() {
  return {
    async batchTriggerTasks(token: string, taskIds: number[], stepUpProof?: string, revisions?: BatchTriggerRevision[]): Promise<BatchTriggerResult> {
      const payload = await request<{
        total?: unknown;
        success_count?: unknown;
        results?: unknown;
      }>("/tasks/batch-trigger", {
        method: "POST",
        token,
        stepUpProof,
        body: {
          task_ids: taskIds,
          ...(revisions !== undefined ? { revisions: revisions.map((revision) => ({
            task_id: revision.taskId,
            expected_revision: revision.expectedRevision,
            ...(revision.expectedPolicyRevision !== undefined ? { expected_policy_revision: revision.expectedPolicyRevision } : {}),
          })) } : {}),
        }
      });
      const submittedIds = [...new Set(taskIds)];
      const submittedIdSet = new Set(submittedIds);
      const seenTaskIds = new Set<number>();
      const rawResults = Array.isArray(payload.results) ? payload.results : [];
      const results: BatchTriggerTaskResult[] = [];
      for (const item of rawResults) {
        if (!item || typeof item !== "object") continue;
        const row = item as { task_id?: unknown; run_id?: unknown; error?: unknown };
        const taskId = positiveSafeInteger(row.task_id);
        if (taskId === undefined || !submittedIdSet.has(taskId) || seenTaskIds.has(taskId)) {
          continue;
        }
        seenTaskIds.add(taskId);
        const runId = positiveSafeInteger(row.run_id);
        const error = typeof row.error === "string" && row.error.trim() !== "" ? row.error : undefined;
        results.push({
          taskId,
          ...(runId !== undefined ? { runId } : {}),
          ...(error !== undefined ? { error } : {}),
        });
      }
      const succeededTaskIds = results
        .filter((entry) => entry.error === undefined && entry.runId !== undefined)
        .map((entry) => entry.taskId);
      const total = submittedIds.length;
      const triggered = succeededTaskIds.length;
      const failed = results.filter((entry) => entry.error !== undefined).length;
      const unconfirmed = total - triggered - failed;
      return {
        total,
        successCount: triggered,
        triggered,
        failed,
        unconfirmed,
        succeededTaskIds,
        results,
      };
    },
  };
}
