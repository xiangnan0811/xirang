import { request } from "./core";
import { mapTaskFailureSummary } from "./task-response-mappers";
import type { TaskFailureSummary } from "./tasks-api";

export async function getTaskFailureSummary(
  token: string,
  options?: { signal?: AbortSignal },
): Promise<TaskFailureSummary> {
  const raw = await request<unknown>("/tasks/failure-summary", {
    token,
    signal: options?.signal,
  });
  return mapTaskFailureSummary(raw);
}
