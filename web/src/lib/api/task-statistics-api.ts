import { request } from "./core";
import { mapTaskStatisticResult } from "./task-response-mappers";
import type {
  TaskStatisticAggregation,
  TaskStatisticMetric,
  TaskStatisticQuery,
  TaskStatisticResult,
} from "./tasks-api";
function statisticTaskIds(taskIds: number[] | undefined): number[] {
  if (!taskIds || taskIds.length === 0) return [];
  const unique: number[] = [];
  for (const id of taskIds) {
    if (!Number.isInteger(id) || id <= 0 || unique.includes(id)) continue;
    unique.push(id);
  }
  return unique;
}

export async function queryTaskStatistics(
  token: string,
  query: TaskStatisticQuery,
  options?: { signal?: AbortSignal },
): Promise<TaskStatisticResult> {
  const taskIds = statisticTaskIds(query.taskIds);
  const body: {
    metric: TaskStatisticMetric;
    aggregation: TaskStatisticAggregation;
    start: string;
    end: string;
    filters?: { task_ids: number[] };
  } = {
    metric: query.metric,
    aggregation: query.aggregation,
    start: query.start,
    end: query.end,
  };
  if (taskIds.length > 0) {
    body.filters = { task_ids: taskIds };
  }
  const raw = await request<unknown>("/tasks/statistics/query", {
    method: "POST",
    token,
    body,
    signal: options?.signal,
  });
  return mapTaskStatisticResult(raw);
}
