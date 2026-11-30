import { useCallback, useLayoutEffect, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { isMultiPageTaskSnapshot } from "@/lib/api/tasks-api";
import i18n from "@/i18n";
import { getErrorMessage } from "@/lib/utils";
import { idleInventoryRequestState, isAbortError, type InventoryRequestState } from "@/hooks/inventory-request-state";
import {
  createTaskCausalOrderState,
  useTaskOperations,
  type TaskCausalOrderState,
} from "@/hooks/use-console-task-operations";
import type {
  AlertRecord,
  NodeRecord,
  PolicyRecord,
  TaskRecord,
} from "@/types/domain";

export type UseTasksDomainParams = {
  token: string | null;
  demoModeEnabled: boolean;
  nodes: NodeRecord[];
  policies: PolicyRecord[];
  tasks: TaskRecord[];
  setTasks: Dispatch<SetStateAction<TaskRecord[]>>;
  setAlerts: Dispatch<SetStateAction<AlertRecord[]>>;
  taskVersionRef: { current: number };
  markTasksMutated: () => void;
  ensureDemoWriteAllowed: (action: string) => void;
  handleWriteApiError: (action: string, error: unknown) => void;
};

// 任务域：自持 refreshTasks 与 abort/版本戳控制，接线 useTaskOperations。
export function useTasksDomain({
  token,
  demoModeEnabled,
  nodes,
  policies,
  tasks,
  setTasks,
  setAlerts,
  taskVersionRef,
  markTasksMutated,
  ensureDemoWriteAllowed,
  handleWriteApiError,
}: UseTasksDomainParams) {
  const refreshTasksAbortRef = useRef<AbortController | null>(null);
  const inFlightRefreshRef = useRef<Promise<void> | null>(null);
  const [tasksRequest, setTasksRequest] = useState<InventoryRequestState>(idleInventoryRequestState);
  const [inventoryAuthority, setInventoryAuthority] = useState<{ token: string | null; session: number; complete: boolean } | null>(null);
  const tasksRequestGenRef = useRef(0);
  const causalOrderRef = useRef<TaskCausalOrderState>(null!);
  if (!causalOrderRef.current) causalOrderRef.current = createTaskCausalOrderState(tasks);
  const lifetimeRef = useRef(0);
  const mountedRef = useRef(false);

  useLayoutEffect(() => {
    const lifetimeState = lifetimeRef;
    const requestGeneration = tasksRequestGenRef;
    const lifetime = ++lifetimeState.current;
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (lifetimeState.current === lifetime) lifetimeState.current++;
      requestGeneration.current++;
      refreshTasksAbortRef.current?.abort();
      refreshTasksAbortRef.current = null;
      inFlightRefreshRef.current = null;
    };
  }, [token]);

  const refreshTasks = useCallback(async (_options?: { limit?: number; offset?: number; force?: boolean }) => {
    if (!mountedRef.current || isAuthTransitionActive()) return;
    const lifetime = lifetimeRef.current;
    const session = getAuthSessionGeneration();
    const current = () => mountedRef.current && lifetimeRef.current === lifetime && !isAuthTransitionActive() && getAuthSessionGeneration() === session;
    if (!token) {
      setTasksRequest({ loading: false, error: null, loaded: true });
      return;
    }
    if (inFlightRefreshRef.current && !_options?.force) {
      return inFlightRefreshRef.current;
    }
    refreshTasksAbortRef.current?.abort();
    const controller = new AbortController();
    refreshTasksAbortRef.current = controller;
    const requestGen = ++tasksRequestGenRef.current;
    const taskVersionAtStart = taskVersionRef.current;
    const listReadStart = ++causalOrderRef.current.clock;
    setTasksRequest((prev) => ({ ...prev, loading: true }));
    const pending = (async () => {
      try {
        const result = await apiClient.getTasks(token, { signal: controller.signal });
        if (!current() || requestGen !== tasksRequestGenRef.current || controller.signal.aborted) {
          return;
        }
        if (taskVersionAtStart === taskVersionRef.current) {
          const state = causalOrderRef.current;
          const singlePageAuthoritative = !isMultiPageTaskSnapshot(result) && !_options?.limit && !_options?.offset;
          if (singlePageAuthoritative) {
            state.lastListReadStart = Math.max(state.lastListReadStart, listReadStart);
          }
          const liveById = new Map(state.liveTasks.map((item) => [item.id, item]));
          const resultIds = new Set(result.map((row) => row.id));
          const mergedRows: TaskRecord[] = [];
          for (const row of result) {
            if (row.archived === true) {
              if ((state.appliedTaskPoint.get(row.id) ?? 0) <= listReadStart) {
                state.appliedTaskPoint.set(row.id, listReadStart);
                state.omittedTaskPoint.set(row.id, listReadStart);
                state.lastConfirmedById.delete(row.id);
              } else {
                const live = liveById.get(row.id);
                if (live) mergedRows.push(live);
              }
              continue;
            }
            if ((state.omittedTaskPoint.get(row.id) ?? 0) > listReadStart) {
              continue;
            }
            if ((state.appliedTaskPoint.get(row.id) ?? 0) > listReadStart) {
              const live = liveById.get(row.id) ?? state.lastConfirmedById.get(row.id);
              if (live) {
                state.lastConfirmedById.set(row.id, live);
                mergedRows.push(live);
              }
            } else {
              state.appliedTaskPoint.set(row.id, listReadStart);
              state.omittedTaskPoint.delete(row.id);
              state.lastConfirmedById.set(row.id, row);
              mergedRows.push(row);
            }
          }
          const missingIds = new Set<number>();
          if (singlePageAuthoritative) {
            for (const id of state.lastConfirmedById.keys()) {
              if (!resultIds.has(id)) {
                missingIds.add(id);
              }
            }
          }
          for (const prev of state.liveTasks) {
            if (!resultIds.has(prev.id)) {
              missingIds.add(prev.id);
            }
          }
          for (const id of missingIds) {
            const prevApplied = state.appliedTaskPoint.get(id) ?? 0;
            const prevOmitted = state.omittedTaskPoint.get(id) ?? 0;
            const livePrev = liveById.get(id);
            if (prevApplied > listReadStart && prevOmitted < prevApplied) {
              if (livePrev) {
                state.lastConfirmedById.set(id, livePrev);
                mergedRows.push(livePrev);
              }
            } else if (singlePageAuthoritative) {
              state.appliedTaskPoint.set(id, Math.max(prevApplied, listReadStart));
              state.omittedTaskPoint.set(id, Math.max(prevOmitted, listReadStart));
              state.lastConfirmedById.delete(id);
            }
          }
          state.liveTasks = mergedRows;
          setTasks(mergedRows);
          setInventoryAuthority({ token, session, complete: singlePageAuthoritative });
        }
        setTasksRequest({ loading: false, error: null, loaded: true });
      } catch (error) {
        if (!current() || requestGen !== tasksRequestGenRef.current || controller.signal.aborted || isAbortError(error)) {
          return;
        }
        setTasksRequest((prev) => ({
          loading: false,
          error: getErrorMessage(error, i18n.t("tasks.loadFailed")),
          loaded: prev.loaded,
        }));
      } finally {
        if (refreshTasksAbortRef.current === controller) {
          inFlightRefreshRef.current = null;
        }
      }
    })();
    inFlightRefreshRef.current = pending;
    return pending;
  }, [token, taskVersionRef, setTasks]);

  const setTasksFromSibling = useCallback<Dispatch<SetStateAction<TaskRecord[]>>>((update) => {
    const state = causalOrderRef.current;
    const next = typeof update === "function" ? update(state.liveTasks) : update;
    const retained = new Set(next.map((task) => task.id));
    const point = ++state.clock;
    for (const task of state.liveTasks) {
      if (!retained.has(task.id)) {
        state.appliedTaskPoint.set(task.id, point);
        state.omittedTaskPoint.set(task.id, point);
        state.lastConfirmedById.delete(task.id);
      }
    }
    state.liveTasks = next;
    setTasks(next);
  }, [setTasks]);

  const {
    createTask,
    updateTask,
    deleteTask,
    triggerTask,
    cancelTask,
    retryTask,
    pauseTask,
    resumeTask,
    skipNextTask,
    refreshTask,
    reloadTaskById,
    fetchTaskLogs,
  } = useTaskOperations({
    token,
    demoModeEnabled,
    nodes,
    policies,
    tasks,
    setTasks,
    setAlerts,
    markTasksMutated,
    ensureDemoWriteAllowed,
    handleWriteApiError,
    refreshTasks,
    causalOrderRef,
  });

  return {
    tasks,
    tasksLoading: tasksRequest.loading,
    tasksError: tasksRequest.error,
    tasksLoaded: tasksRequest.loaded,
    tasksInventoryComplete: !isAuthTransitionActive() && inventoryAuthority !== null
      && inventoryAuthority.token === token && inventoryAuthority.session === getAuthSessionGeneration() && inventoryAuthority.complete,
    refreshTasks,
    setTasksFromSibling,
    createTask,
    updateTask,
    deleteTask,
    triggerTask,
    cancelTask,
    retryTask,
    pauseTask,
    resumeTask,
    skipNextTask,
    refreshTask,
    reloadTaskById,
    fetchTaskLogs,
  };
}
