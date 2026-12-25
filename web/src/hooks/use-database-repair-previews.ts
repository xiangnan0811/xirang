import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { createDatabaseRepairApi } from "@/lib/api/database-repair";
import type { DatabaseRepairPreview, TaskRecord } from "@/types/domain";

const databaseRepairApi = createDatabaseRepairApi();

export type DatabaseRepairLookup = DatabaseRepairPreview | "loading" | "error";
export type DatabaseRepairTarget = {
  taskId: number;
  /** Changes whenever the server's answer may have changed; an unchanged version is not requested again. */
  version: string;
};

/** Only the server decides whether a repair applies; this narrows which tasks are worth asking about. */
export function databaseRepairTargets(tasks: readonly TaskRecord[]): DatabaseRepairTarget[] {
  return tasks
    .filter((task) => task.executorType === "rsync" && typeof task.policyId === "number" && task.archived !== true)
    .map((task) => ({
      taskId: task.id,
      version: [task.revision, task.status, task.enabled, task.lastFinishedAtIso].join("/"),
    }));
}

/**
 * Reads the repair preview of each target once per version. Lookups never start a repair or a backup.
 * A task without a target has no entry.
 */
export function useDatabaseRepairPreviews(token: string | null, targets: readonly DatabaseRepairTarget[]) {
  const [results, setResults] = useState<ReadonlyMap<string, DatabaseRepairPreview | "error">>(() => new Map());
  const [reloadNonce, setReloadNonce] = useState(0);
  const settledRef = useRef(new Set<string>());
  // Polling recreates equal targets, so requests follow their serialized value.
  const requestKey = token && targets.length > 0
    ? JSON.stringify(targets.map(({ taskId, version }) => [taskId, `${token}/${taskId}/${version}`]))
    : "";
  const requests = useMemo(
    () => (requestKey === "" ? [] : (JSON.parse(requestKey) as [taskId: number, key: string][])),
    [requestKey],
  );
  // A repair can finish after polling has replaced the requests it started from.
  const requestsRef = useRef(requests);

  useEffect(() => {
    requestsRef.current = requests;
    if (!token) return;
    const controller = new AbortController();
    const settled = settledRef.current;
    const settle = (key: string, result: DatabaseRepairPreview | "error") => {
      if (controller.signal.aborted) return;
      // A failed lookup stays retryable the next time the targets change.
      if (result !== "error") settled.add(key);
      setResults((current) => new Map(current).set(key, result));
    };
    for (const [taskId, key] of requests) {
      if (settled.has(key)) continue;
      databaseRepairApi.getDatabaseRepair(token, taskId, { signal: controller.signal }).then(
        (preview) => settle(key, preview),
        () => settle(key, "error"),
      );
    }
    return () => controller.abort();
  }, [reloadNonce, requests, token]);

  const previews = useMemo(() => {
    const byTaskId = new Map<number, DatabaseRepairLookup>();
    for (const [taskId, key] of requests) byTaskId.set(taskId, results.get(key) ?? "loading");
    return byTaskId;
  }, [requests, results]);

  /**
   * Applies a preview returned by the repair dialog without waiting for the next request. A repair changes
   * every task of its policy, so the related tasks are asked again; their last answer stays until then.
   */
  const applyPreview = useCallback((preview: DatabaseRepairPreview, relatedTaskIds: readonly number[] = []) => {
    const request = requestsRef.current.find(([taskId]) => taskId === preview.taskId);
    if (request) setResults((current) => new Map(current).set(request[1], preview));
    const related = requestsRef.current.filter(([taskId]) => taskId !== preview.taskId && relatedTaskIds.includes(taskId));
    if (related.length === 0) return;
    for (const [, key] of related) settledRef.current.delete(key);
    setReloadNonce((nonce) => nonce + 1);
  }, []);

  return { previews, applyPreview };
}
