import { useCallback, useEffect, useState } from "react";

import { useAuth } from "@/context/auth-context.hooks";
import { createBackupRepositoriesApi } from "@/lib/api/backup-repositories-api";
import { getAuthSessionGeneration } from "@/lib/api/core";
import { createRecoveryPointsApi } from "@/lib/api/recovery-points-api";
import { createTasksApi } from "@/lib/api/tasks-api";
import type { BackupRepository, TaskRecord } from "@/types/domain";
import { toBatchPointOption, type RecoveryBatchPointOption } from "./recovery-batch-model";
import { isRepositoryRestoreCapable } from "./recovery-point-admission";

export type RecoveryBatchInventoryStatus = "idle" | "loading" | "ready" | "error";

export interface RecoveryBatchInventory {
  status: RecoveryBatchInventoryStatus;
  tasks: TaskRecord[];
  pointsByTask: ReadonlyMap<number, RecoveryBatchPointOption[]>;
  /** True when at least one repository or page failed to load its recovery points. */
  partialPointsError: boolean;
  retry: () => void;
}

const REPO_PAGE_LIMIT = 100;
const POINT_PAGE_LIMIT = 50;
const MAX_PAGES_PER_LIST = 50;

interface SettledInventory {
  key: string;
  status: "ready" | "error";
  tasks: TaskRecord[];
  pointsByTask: Map<number, RecoveryBatchPointOption[]>;
  partialPointsError: boolean;
}

async function listAllRepositories(
  reposApi: ReturnType<typeof createBackupRepositoriesApi>,
  token: string,
  signal: AbortSignal,
): Promise<{ repos: BackupRepository[]; partial: boolean }> {
  const repos: BackupRepository[] = [];
  const seenCursors = new Set<string>();
  let cursor: string | undefined;
  let partial = false;

  for (let page = 0; page < MAX_PAGES_PER_LIST; page += 1) {
    const result = await reposApi.listBackupRepositories(token, {
      limit: REPO_PAGE_LIMIT,
      cursor,
      signal,
    });
    for (const item of result.items) {
      if (item.status === "available") repos.push(item.value);
      else partial = true;
    }
    const next = result.nextCursor;
    if (!next || seenCursors.has(next)) {
      if (next && seenCursors.has(next)) partial = true;
      break;
    }
    if (page === MAX_PAGES_PER_LIST - 1) {
      partial = true;
      break;
    }
    seenCursors.add(next);
    cursor = next;
  }

  return { repos, partial };
}

async function listAllRepoPoints(
  pointsApi: ReturnType<typeof createRecoveryPointsApi>,
  token: string,
  repository: BackupRepository,
  signal: AbortSignal,
): Promise<{ options: Array<{ taskId: number; option: RecoveryBatchPointOption }>; partial: boolean }> {
  const options: Array<{ taskId: number; option: RecoveryBatchPointOption }> = [];
  const seenPoints = new Set<string>();
  const seenCursors = new Set<string>();
  let cursor: string | undefined;
  let partial = false;

  for (let page = 0; page < MAX_PAGES_PER_LIST; page += 1) {
    const result = await pointsApi.listRecoveryPoints(token, repository.id, {
      limit: POINT_PAGE_LIMIT,
      sort: "captured_desc",
      cursor,
      signal,
    });
    for (const projected of result.items) {
      if (projected.status !== "available") continue;
      const point = projected.value;
      const taskId = point.lineage.producingTaskId;
      if (!taskId || seenPoints.has(point.id)) continue;
      const option = toBatchPointOption(point, repository);
      if (option === null) continue;
      seenPoints.add(point.id);
      options.push({ taskId, option });
    }
    const next = result.nextCursor;
    if (!next || seenCursors.has(next)) {
      if (next && seenCursors.has(next)) partial = true;
      break;
    }
    if (page === MAX_PAGES_PER_LIST - 1) {
      partial = true;
      break;
    }
    seenCursors.add(next);
    cursor = next;
  }

  return { options, partial };
}

/**
 * Loads tasks and all quick-restore-eligible recovery points across the signed-in admin's
 * online Rsync backup repositories by following `nextCursor` pagination on existing list endpoints.
 */
export function useRecoveryBatchPoints(enabled: boolean): RecoveryBatchInventory {
  const { token, role, authTransitioning } = useAuth();
  const [attempt, setAttempt] = useState(0);
  const generation = getAuthSessionGeneration();
  const active = enabled && token !== null && role === "admin" && !authTransitioning;
  const key = active ? JSON.stringify([generation, token, attempt]) : null;
  const [settled, setSettled] = useState<SettledInventory | null>(null);

  useEffect(() => {
    if (key === null || token === null) return;
    const controller = new AbortController();
    const live = () => !controller.signal.aborted && generation === getAuthSessionGeneration();

    const load = async () => {
      const tasksApi = createTasksApi();
      const reposApi = createBackupRepositoriesApi();
      const pointsApi = createRecoveryPointsApi();

      const [tasks, repoListing] = await Promise.all([
        tasksApi.getTasks(token, { signal: controller.signal }),
        listAllRepositories(reposApi, token, controller.signal),
      ]);
      if (!live()) return;

      const pointsByTask = new Map<number, RecoveryBatchPointOption[]>();
      const seenPoints = new Set<string>();
      let partialPointsError = repoListing.partial;

      const eligibleRepos = repoListing.repos.filter(isRepositoryRestoreCapable);
      const results = await Promise.allSettled(
        eligibleRepos.map((repo) => listAllRepoPoints(pointsApi, token, repo, controller.signal)),
      );
      if (!live()) return;

      for (const result of results) {
        if (result.status !== "fulfilled") {
          partialPointsError = true;
          continue;
        }
        if (result.value.partial) partialPointsError = true;
        for (const { taskId, option } of result.value.options) {
          if (seenPoints.has(option.recoveryPointId)) continue;
          seenPoints.add(option.recoveryPointId);
          const list = pointsByTask.get(taskId) ?? [];
          list.push(option);
          pointsByTask.set(taskId, list);
        }
      }

      for (const list of pointsByTask.values()) {
        list.sort((left, right) => {
          const l = left.capturedAt ? Date.parse(left.capturedAt) : 0;
          const r = right.capturedAt ? Date.parse(right.capturedAt) : 0;
          return r - l || left.recoveryPointId.localeCompare(right.recoveryPointId);
        });
      }

      setSettled({
        key,
        status: "ready",
        tasks: tasks.filter((task) => task.archived !== true),
        pointsByTask,
        partialPointsError,
      });
    };

    void load().catch(() => {
      if (live()) {
        setSettled({
          key,
          status: "error",
          tasks: [],
          pointsByTask: new Map(),
          partialPointsError: false,
        });
      }
    });

    return () => controller.abort();
    // `token` and `generation` are encoded in `key`.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  const retry = useCallback(() => setAttempt((value) => value + 1), []);

  if (key === null) {
    return {
      status: "idle",
      tasks: [],
      pointsByTask: new Map(),
      partialPointsError: false,
      retry,
    };
  }
  if (settled?.key !== key) {
    return {
      status: "loading",
      tasks: [],
      pointsByTask: new Map(),
      partialPointsError: false,
      retry,
    };
  }
  return {
    status: settled.status,
    tasks: settled.tasks,
    pointsByTask: settled.pointsByTask,
    partialPointsError: settled.partialPointsError,
    retry,
  };
}
