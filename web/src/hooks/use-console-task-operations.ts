import { useCallback, useLayoutEffect, useRef, type Dispatch, type SetStateAction } from "react";
import { useAuth } from "@/context/auth-context.hooks";
import i18n from "@/i18n";
import { assertSensitiveStepUpReady } from "@/lib/sensitive-step-up";
import { StepUpPrerequisiteError } from "@/lib/step-up-prerequisite";
import { apiClient } from "@/lib/api/client";
import { ApiError, formatTime, getAuthSessionGeneration, isAuthTransitionActive, isStepUpRequiredError } from "@/lib/api/core";
import { isSavedScheduleSyncUnavailableError } from "@/lib/api/tasks-api";
import { useApiAction } from "@/hooks/use-api-action";
import { useStepUpAction } from "@/hooks/use-step-up-action";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import type {
  AlertRecord,
  LogEvent,
  NewTaskInput,
  UpdateTaskInput,
  NodeRecord,
  PolicyRecord,
  TaskRecord
} from "@/types/domain";

function attemptIsCurrent(isCurrent?: () => boolean) {
  return isCurrent?.() !== false;
}

function createSessionCurrentGuard() {
  const sessionGeneration = getAuthSessionGeneration();
  return () => !isAuthTransitionActive() && getAuthSessionGeneration() === sessionGeneration;
}

const ONE_SHOT_STEP_UP = { persist: false, reuseCached: false } as const;

function latestActivityMs(...values: Array<number | undefined>): number | undefined {
  let best = 0;
  for (const value of values) {
    if (typeof value === "number" && Number.isFinite(value) && value > best) {
      best = value;
    }
  }
  return best > 0 ? best : undefined;
}

// The task PUT response omits the latest-terminal projection. Keep the loaded
// pair for the same node until the next read; a node change starts from what the
// server returned, and a returned pair always replaces the old one whole.
function retainLoadedCompletion(previous: TaskRecord, updated: TaskRecord): TaskRecord {
  if (updated.nodeId !== previous.nodeId) return updated;
  const keepCompletion = updated.lastFinishedAt === undefined && previous.lastFinishedAt !== undefined;
  const keepActive = updated.hasActiveRun === undefined
    && (previous.hasActiveRun !== undefined || previous.activeProgress !== undefined);
  const keepQueued = updated.hasQueuedExecution === undefined && previous.hasQueuedExecution !== undefined;
  if (!keepCompletion && !keepActive && !keepQueued) return updated;
  return {
    ...updated,
    ...(keepCompletion ? {
      lastFinishedAt: previous.lastFinishedAt,
      lastFinishedAtIso: previous.lastFinishedAtIso,
      lastFinishedRunId: previous.lastFinishedRunId,
      lastFinishedStatus: previous.lastFinishedStatus,
      databaseRepair: updated.databaseRepair ?? previous.databaseRepair,
      lastDurationMs: previous.lastDurationMs,
      lastActivityMs: latestActivityMs(previous.lastActivityMs, updated.lastActivityMs),
    } : {}),
    ...(keepActive ? {
      hasActiveRun: previous.hasActiveRun, activeProgress: previous.activeProgress, activeRunStatus: previous.activeRunStatus,
      activeStartedAt: previous.activeStartedAt, activeStartedAtIso: previous.activeStartedAtIso,
    } : {}),
    ...(keepQueued ? {
      hasQueuedExecution: previous.hasQueuedExecution,
    } : {}),
  };
}

// Canonical task revisions are positive UnixNano decimals (see safeTaskRevision);
// anything else is unknown and never orders two rows.
const CANONICAL_TASK_REVISION = /^[1-9]\d*$/;

function isOlderRevision(candidate: string | undefined, loaded: string | undefined): boolean {
  if (
    candidate === undefined
    || loaded === undefined
    || !CANONICAL_TASK_REVISION.test(candidate)
    || !CANONICAL_TASK_REVISION.test(loaded)
  ) {
    return false;
  }
  return BigInt(candidate) < BigInt(loaded);
}


function isStaleSave(candidate: string | undefined, loaded: string | undefined, expected: string): boolean {
  // The successful compare-and-set supersedes its exact predecessor even if
  // the server's wall clock moved backward when it stamped the new revision.
  if (loaded === expected) {
    return false;
  }
  return isOlderRevision(candidate, loaded);
}

export type TaskCausalOrderState = {
  clock: number;
  lastListReadStart: number;
  appliedTaskPoint: Map<number, number>;
  omittedTaskPoint: Map<number, number>;
  lastConfirmedById: Map<number, TaskRecord>;
  liveTasks: TaskRecord[];
};

export function createTaskCausalOrderState(initialTasks: TaskRecord[] = []): TaskCausalOrderState {
  return {
    clock: 0,
    lastListReadStart: 0,
    appliedTaskPoint: new Map(),
    omittedTaskPoint: new Map(),
    lastConfirmedById: new Map(initialTasks.map((task) => [task.id, task])),
    liveTasks: initialTasks,
  };
}

type UseTaskOperationsParams = {
  token: string | null;
  demoModeEnabled: boolean;
  nodes: NodeRecord[];
  policies: PolicyRecord[];
  tasks: TaskRecord[];
  setTasks: Dispatch<SetStateAction<TaskRecord[]>>;
  setAlerts: Dispatch<SetStateAction<AlertRecord[]>>;
  markTasksMutated: () => void;
  ensureDemoWriteAllowed: (action: string) => void;
  handleWriteApiError: (action: string, error: unknown) => void;
  refreshTasks?: (options?: { force?: boolean }) => Promise<void>;
  causalOrderRef?: { current: TaskCausalOrderState };
};

export function useTaskOperations({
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
}: UseTaskOperationsParams) {
  const { totpEnabled, ensureStepUpProof, clearStepUpProof } = useAuth();
  const exec = useApiAction({ token, ensureDemoWriteAllowed, handleWriteApiError });
  // Latest rendered rows; read only after an await, never during render.
  const tasksRef = useRef(tasks);
  const defaultCausalOrderRef = useRef<TaskCausalOrderState>(null!);
  const lifetimeRef = useRef(0);
  const mountedRef = useRef(false);
  useLayoutEffect(() => {
    const lifetimeState = lifetimeRef;
    const lifetime = ++lifetimeState.current;
    mountedRef.current = true;
    return () => { mountedRef.current = false; if (lifetimeState.current === lifetime) lifetimeState.current++; };
  }, [token]);
  const sessionGuard = useCallback(() => {
    const currentSession = createSessionCurrentGuard();
    const lifetime = lifetimeRef.current;
    return () => mountedRef.current && lifetimeRef.current === lifetime && currentSession();
  }, []);
  useLayoutEffect(() => {
    if (!causalOrderRef && !defaultCausalOrderRef.current) {
      defaultCausalOrderRef.current = createTaskCausalOrderState(tasks);
    }
    tasksRef.current = tasks;
    const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
    state.liveTasks = tasks;
  }, [causalOrderRef, tasks]);
  const withStepUp = useStepUpAction(STEP_UP_ACTIONS.taskManualTrigger, ONE_SHOT_STEP_UP);

  const commitTasksUpdate = useCallback((
    taskID: number,
    updater: (prev: TaskRecord[]) => TaskRecord[],
    recordPoint = true,
    options?: { deleted?: boolean },
  ) => {
    const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
    if (recordPoint) {
      const point = ++state.clock;
      state.appliedTaskPoint.set(taskID, point);
      if (options?.deleted) {
        state.omittedTaskPoint.set(taskID, point);
      } else {
        state.omittedTaskPoint.delete(taskID);
      }
    }
    const nextLive = updater(state.liveTasks);
    state.liveTasks = nextLive;
    if (options?.deleted) {
      state.lastConfirmedById.delete(taskID);
    } else {
      const nextRow = nextLive.find((task) => task.id === taskID);
      if (nextRow) {
        state.lastConfirmedById.set(taskID, nextRow);
      }
    }
    setTasks(updater);
  }, [causalOrderRef, setTasks]);


  const applyAuthoritativeTaskRead = useCallback((
    taskID: number,
    latest: TaskRecord,
    detailReadStart: number,
    options?: { markMutated?: boolean; preserveNewerRevision?: boolean },
  ): TaskRecord | null => {
    const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
    const confirmedRow = state.liveTasks.find((task) => task.id === taskID)
      ?? state.lastConfirmedById.get(taskID);
    const explicitOmitted = state.omittedTaskPoint.get(taskID) ?? 0;
    const omittedAt = Math.max(explicitOmitted, confirmedRow !== undefined ? 0 : state.lastListReadStart);
    const prevApplied = state.appliedTaskPoint.get(taskID) ?? 0;
    const appliedPoint = Math.max(prevApplied, omittedAt);
    if (detailReadStart < appliedPoint) {
      return confirmedRow ?? null;
    }
    state.appliedTaskPoint.set(taskID, detailReadStart);
    if (latest.archived === true) {
      state.omittedTaskPoint.set(taskID, detailReadStart);
      state.lastConfirmedById.delete(taskID);
      state.liveTasks = state.liveTasks.filter((task) => task.id !== taskID);
      setTasks((prev) => prev.filter((task) => task.id !== taskID));
    } else {
      state.omittedTaskPoint.delete(taskID);
      const updater = (prev: TaskRecord[]) => prev.map((task) => (
        task.id === taskID && !(options?.preserveNewerRevision && isOlderRevision(latest.revision, task.revision))
          ? latest
          : task
      ));
      state.liveTasks = updater(state.liveTasks);
      const applied = state.liveTasks.find((task) => task.id === taskID)
        ?? (options?.preserveNewerRevision && confirmedRow && isOlderRevision(latest.revision, confirmedRow.revision)
          ? confirmedRow
          : latest);
      state.lastConfirmedById.set(taskID, applied);
      setTasks(updater);
    }
    if (options?.markMutated) markTasksMutated();
    return latest;
  }, [causalOrderRef, markTasksMutated, setTasks]);

  const createTask = useCallback(async (input: NewTaskInput): Promise<number> => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return -1;
    const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
    const createStart = ++state.clock;
    const result = await exec(i18n.t("tasks.actions.createTask"), (t) => apiClient.createTask(t, input), sessionCurrent);
    if (!sessionCurrent()) return -1;
    if (result) {
      if (result.ok) {
        if (!state.liveTasks.some((task) => task.id === result.data.id)
          && (state.appliedTaskPoint.get(result.data.id) ?? 0) <= createStart
          && (state.omittedTaskPoint.get(result.data.id) ?? 0) <= createStart) {
          markTasksMutated();
          commitTasksUpdate(result.data.id, (prev) => prev.some((task) => task.id === result.data.id)
            ? prev
            : [result.data, ...prev]);
        }
        return result.data.id;
      }
      return -1;
    }
    // Demo builders must not enter the production startup chunk (same as mock.ts).
    const { buildDemoTask } = await import("@/hooks/use-console-data.demo");
    if (!sessionCurrent()) return -1;
    const nextTask = buildDemoTask(input, nodes, policies, tasks);
    markTasksMutated();
    commitTasksUpdate(nextTask.id, (prev) => [nextTask, ...prev]);
    return nextTask.id;
  }, [causalOrderRef, commitTasksUpdate, exec, markTasksMutated, nodes, policies, sessionGuard, tasks]);

  const updateTask = useCallback(async (taskID: number, input: UpdateTaskInput): Promise<void> => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return;
    const result = await exec(
      i18n.t("tasks.actions.updateTask"),
      async (t) => {
        try {
          return { kind: "task" as const, task: await apiClient.updateTask(t, taskID, input) };
        } catch (error) {
          if (isSavedScheduleSyncUnavailableError(error)) return { kind: "savedError" as const, error };
          throw error;
        }
      },
      sessionCurrent,
    );
    if (!sessionCurrent()) return;
    if (result) {
      if (result.ok) {
        if (result.data.kind === "savedError") {
          markTasksMutated();
          throw result.data.error;
        }
        // A save that lands after its session retired belongs to no current view.
        if (!sessionCurrent()) return;
        const updated = result.data.task;
        const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
        const loaded = state.liveTasks.find((task) => task.id === taskID)
          ?? tasksRef.current.find((task) => task.id === taskID);
        // The rendered row only decides whether to invalidate an in-flight list
        // read and whether to read completion; the row itself is resolved against
        // the live state by revision.
        const loadedIsNewer = loaded !== undefined && isStaleSave(updated.revision, loaded.revision, input.expectedRevision);
        if (!loadedIsNewer) {
          markTasksMutated();
        }
        // A save response older than the row now loaded (a later save, refresh or
        // list read already landed) must not roll that row back, node and
        // completion included.
        const savedRows = new WeakSet<TaskRecord>();
        commitTasksUpdate(
          taskID,
          (prev) => prev.map((task) => {
            if (task.id !== taskID) return task;
            if (isStaleSave(updated.revision, task.revision, input.expectedRevision)) return task;
            const saved = retainLoadedCompletion(task, updated);
            savedRows.add(saved);
            return saved;
          }),
          !loadedIsNewer,
        );
        const needsCompletionRead = updated.lastFinishedAt === undefined
          && (loaded?.lastFinishedAt === undefined || loaded.nodeId !== updated.nodeId);
        const needsQueuedRead = loaded?.hasQueuedExecution === true
          && updated.hasQueuedExecution === undefined;
        if (
          token
          && loaded
          && !loadedIsNewer
          && (needsCompletionRead || needsQueuedRead)
        ) {
          // The PUT row either carries no completion with none to keep, or omits
          // queued execution on a task previously queued (schedule edits can clear
          // it). Read the task and hydrate only the row this save produced, so any
          // later edit, list load, refresh, delete or session change wins.
          const savedPoint = state.appliedTaskPoint.get(taskID);
          const detailReadStart = ++state.clock;
          void apiClient.getTask(token, taskID).then((latest) => {
            if (!sessionCurrent() || latest.id !== taskID) return;
            if (latest.archived === true) {
              applyAuthoritativeTaskRead(taskID, latest, detailReadStart);
              return;
            }
            if (latest.nodeId !== updated.nodeId) return;
            const eligible = state.appliedTaskPoint.get(taskID) === savedPoint;
            if (eligible) state.appliedTaskPoint.set(taskID, detailReadStart);
            commitTasksUpdate(
              taskID,
              (prev) => prev.map((task) => (savedRows.has(task) && eligible
                ? {
                    ...task,
                    hasActiveRun: latest.hasActiveRun,
                    hasQueuedExecution: latest.hasQueuedExecution,
                    activeProgress: latest.activeProgress,
                    activeRunStatus: latest.activeRunStatus,
                    activeStartedAt: latest.activeStartedAt,
                    activeStartedAtIso: latest.activeStartedAtIso,
                    databaseRepair: latest.databaseRepair,
                    ...(latest.lastFinishedAt !== undefined ? {
                      lastFinishedAt: latest.lastFinishedAt,
                      lastFinishedAtIso: latest.lastFinishedAtIso,
                      lastFinishedRunId: latest.lastFinishedRunId,
                      lastFinishedStatus: latest.lastFinishedStatus,
                      lastDurationMs: latest.lastDurationMs,
                      lastActivityMs: latestActivityMs(task.lastActivityMs, latest.lastActivityMs),
                    } : {}),
                  }
                : task)),
              false,
            );
          }, () => undefined);
        }
        return;
      }
      throw new Error(i18n.t("tasks.actions.updateTaskFailed"));
    }
    markTasksMutated();
    commitTasksUpdate(taskID, (prev) =>
      prev.map((task) => {
        if (task.id !== taskID) {
          return task;
        }
        const next: TaskRecord = { ...task };
        if (input.name !== undefined) {
          next.name = input.name;
        }
        if (input.nodeId !== undefined) {
          const node = nodes.find((item) => item.id === input.nodeId);
          if (input.nodeId !== task.nodeId) {
            next.lastFinishedAt = undefined;
            next.lastFinishedAtIso = undefined;
            next.lastFinishedRunId = undefined;
            next.lastFinishedStatus = undefined;
            next.databaseRepair = undefined;
            next.lastDurationMs = undefined;
          }
          next.nodeId = input.nodeId;
          next.nodeName = node?.name ?? i18n.t("common.nodeDefault", { id: input.nodeId });
        }
        if (input.policyId !== undefined) {
          next.policyId = input.policyId;
          const policy = input.policyId ? policies.find((item) => item.id === input.policyId) : undefined;
          next.policyName = policy?.name ?? next.name ?? task.policyName;
        }
        if (input.dependsOnTaskId !== undefined) {
          next.dependsOnTaskId = input.dependsOnTaskId;
        }
        if (input.command !== undefined) {
          next.command = input.command;
        }
        if (input.rsyncSource !== undefined) {
          next.rsyncSource = input.rsyncSource;
        }
        if (input.rsyncTarget !== undefined) {
          next.rsyncTarget = input.rsyncTarget;
        }
        if (input.executorType !== undefined) {
          next.executorType = input.executorType;
        }
        if (input.cronSpec !== undefined) {
          next.cronSpec = input.cronSpec;
        }
        if (input.executorSettings !== undefined) {
          if (next.executorType === "restic") {
            const previous = next.executorSettings && "excludePatterns" in next.executorSettings
              ? next.executorSettings
              : { excludePatterns: [], repositoryVersion: null };
            next.executorSettings = {
              excludePatterns: input.executorSettings.excludePatterns ?? previous.excludePatterns,
              repositoryVersion: input.executorSettings.repositoryVersion !== undefined
                ? input.executorSettings.repositoryVersion
                : previous.repositoryVersion,
            };
          } else if (next.executorType === "rclone") {
            const previous = next.executorSettings && "bandwidthLimit" in next.executorSettings
              ? next.executorSettings
              : { bandwidthLimit: "", transfers: 0 };
            next.executorSettings = {
              bandwidthLimit: input.executorSettings.bandwidthLimit ?? previous.bandwidthLimit,
              transfers: input.executorSettings.transfers ?? previous.transfers,
            };
          }
        }
        if (input.executorSecrets?.repositoryPassword && input.executorSecrets.repositoryPassword.trim() !== "") {
          next.executorSecretsConfigured = { repositoryPassword: true };
        }
        return next;
      })
    );
  }, [applyAuthoritativeTaskRead, causalOrderRef, commitTasksUpdate, exec, markTasksMutated, nodes, policies, sessionGuard, token]);

  const deleteTask = useCallback(async (taskID: number): Promise<boolean> => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return false;
    const result = await exec(i18n.t("tasks.actions.deleteTask"), (t) => apiClient.deleteTask(t, taskID), sessionCurrent);
    if (!sessionCurrent() || (result && !result.ok)) return false;
    markTasksMutated();
    commitTasksUpdate(taskID, (prev) => prev.filter((task) => task.id !== taskID), true, { deleted: true });
    setAlerts((prev) => prev.filter((alert) => alert.taskId !== taskID));
    return true;
  }, [commitTasksUpdate, exec, markTasksMutated, sessionGuard, setAlerts]);

  // A lost POST response cannot prove whether a run was reserved. Reconcile
  // the task, but never infer a run ID from a concurrently updated task.
  const reconcileWrite = useCallback(async (t: string, id: number, current: () => boolean) => {
    if (!current()) return null;
    markTasksMutated();
    const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
    const readStart = ++state.clock;
    state.appliedTaskPoint.set(id, readStart);
    const latest = await apiClient.getTask(t, id).catch(() => null);
    if (!current()) return null;
    if (latest) return applyAuthoritativeTaskRead(id, latest, readStart);
    void refreshTasks?.({ force: true });
    return null;
  }, [applyAuthoritativeTaskRead, causalOrderRef, markTasksMutated, refreshTasks]);

  // One manual-trigger workflow. Retry (failed task, alert) is protected first: the Task-ID grant,
  // then the default-mode trigger. The Tasks-page Trigger is an ordinary backup with the session
  // alone; only a real protected challenge continues, once, with a fresh unpersisted proof, the
  // Task-ID grant and the default-mode trigger.
  const runTrigger = useCallback(async (
    taskID: number,
    isCurrent: (() => boolean) | undefined,
    protectedFirst: boolean,
    expected?: { revision?: string; policyRevision?: string },
  ) => {
    if (!attemptIsCurrent(isCurrent)) return;
    if (!mountedRef.current) return;
    const sessionGeneration = token && protectedFirst
      ? assertSensitiveStepUpReady({ token, totpEnabled })
      : getAuthSessionGeneration();
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return;
    const producerCurrent = () => attemptIsCurrent(isCurrent)
      && sessionCurrent()
      && getAuthSessionGeneration() === sessionGeneration;
    let prerequisite = false;
    let admittedRunId: number | undefined;
    const result = await exec(i18n.t("tasks.actions.triggerTask"), async (t) => {
      const submit = async (protectedRoute: boolean, proof?: string) => {
        try {
          const receipt = protectedRoute
            ? expected && (expected.revision !== undefined || expected.policyRevision !== undefined)
              ? await apiClient.triggerTask(t, taskID, proof, expected.revision, expected.policyRevision)
              : await apiClient.triggerTask(t, taskID, proof)
            : await apiClient.triggerTaskBackup(t, taskID);
          admittedRunId = receipt?.runId;
        } catch (error) {
          const status = error instanceof ApiError ? error.httpStatus ?? error.status : 0;
          if (status >= 400 && status < 500 && status !== 408) throw error;
          await reconcileWrite(t, taskID, producerCurrent);
          throw new Error(i18n.t("tasks.unconfirmedRun"), { cause: error });
        }
      };
      // A failure after the attempt went stale belongs to no current view.
      const admitProtected = async (proof?: string) => {
        try {
          await apiClient.requestTaskManualTriggerCredentialGrant(t, {
            taskId: taskID,
            reason: i18n.t("tasks.manualTriggerGrantReason", { id: taskID }),
            requestedTtlSeconds: 600,
          }, proof);
          if (!producerCurrent()) return;
          if (expected && (expected.revision !== undefined || expected.policyRevision !== undefined)) {
            const latest = await apiClient.getTask(t, taskID);
            if (!producerCurrent()) return;
            if (
              (expected.revision !== undefined && latest.revision !== expected.revision)
              || (expected.policyRevision !== undefined && latest.policyRevision !== expected.policyRevision)
            ) {
              throw new Error(i18n.t("tasks.actionChanged"));
            }
          }
          if (producerCurrent()) await submit(true, proof);
        } catch (error) {
          if (producerCurrent()) throw error;
        }
      };
      if (!producerCurrent()) return null;
      if (protectedFirst) {
        await withStepUp(async (proof) => {
          if (producerCurrent()) await admitProtected(proof);
        });
      } else {
        try {
          await submit(false);
        } catch (error) {
          if (!producerCurrent()) return null;
          // Only a real HTTP 403 refusal sends this Trigger to the protected route;
          // a 2xx failure envelope carrying the same code is an ordinary failure.
          if (!isStepUpRequiredError(error) || error.httpStatus !== 403) throw error;
          if (!totpEnabled) {
            prerequisite = true;
            return null;
          }
          try {
            const proof = await ensureStepUpProof(STEP_UP_ACTIONS.taskManualTrigger, ONE_SHOT_STEP_UP);
            if (!producerCurrent()) return null;
            await admitProtected(proof);
          } catch (protectedError) {
            if (!producerCurrent()) return null;
            if (isStepUpRequiredError(protectedError)) clearStepUpProof(STEP_UP_ACTIONS.taskManualTrigger);
            throw protectedError;
          }
        }
      }
      if (!producerCurrent()) return null;
      markTasksMutated();
      const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
      const readStart = ++state.clock;
      state.appliedTaskPoint.set(taskID, readStart);
      const latest = await apiClient.getTask(t, taskID).catch(() => null);
      return producerCurrent() ? { latest, readStart } : null;
    }, producerCurrent);
    if (!producerCurrent() || (result && !result.ok)) return;
    // Reported after the attempt settles, so no shared warning is written for a missing enrollment.
    if (prerequisite) throw new StepUpPrerequisiteError();
    const readback = result?.ok ? result.data : null;
    if (token) {
      if (readback?.latest) applyAuthoritativeTaskRead(taskID, readback.latest, readback.readStart);
      else void refreshTasks?.({ force: true });
      return admittedRunId;
    }
    // In demo mode no server task exists to read back.
    markTasksMutated();
    commitTasksUpdate(taskID, (prev) =>
      prev.map((task) =>
        task.id === taskID
          ? {
              ...task,
              status: "running",
              progress: 0,
              errorCode: undefined,
              lastError: undefined,
              startedAt: formatTime(new Date().toISOString())
            }
          : task
      ),
      !readback,
    );
  }, [applyAuthoritativeTaskRead, causalOrderRef, clearStepUpProof, commitTasksUpdate, ensureStepUpProof, exec, markTasksMutated, reconcileWrite, refreshTasks, sessionGuard, token, totpEnabled, withStepUp]);

  const triggerTask = useCallback(
    (taskID: number, isCurrent?: () => boolean, expected?: { revision?: string; policyRevision?: string }) =>
      runTrigger(taskID, isCurrent, false, expected),
    [runTrigger],
  );

  const cancelTask = useCallback(async (taskID: number) => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return;
    const result = await exec(i18n.t("tasks.actions.cancelTask"), async (t) => {
      await apiClient.cancelTask(t, taskID);
      if (!sessionCurrent()) return null;
      markTasksMutated();
      const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
      const readStart = ++state.clock;
      state.appliedTaskPoint.set(taskID, readStart);
      return { latest: await apiClient.getTask(t, taskID).catch(() => null), readStart };
    }, sessionCurrent);
    if (!sessionCurrent() || (result && !result.ok)) return;

    const readback = result?.ok ? result.data : null;
    if (readback?.latest) {
      applyAuthoritativeTaskRead(taskID, readback.latest, readback.readStart);
      return;
    }
    if (readback) {
      void refreshTasks?.({ force: true });
      return;
    }
    markTasksMutated();
    commitTasksUpdate(taskID, (prev) =>
      prev.map((task) =>
        task.id === taskID
          ? { ...task, status: "canceled", progress: 0, speedMbps: 0 }
          : task
      ),
      !readback,
    );
  }, [applyAuthoritativeTaskRead, causalOrderRef, commitTasksUpdate, exec, markTasksMutated, refreshTasks, sessionGuard]);

  const retryTask = useCallback(async (
    taskID: number,
    isCurrent?: () => boolean,
    expected?: { revision?: string; policyRevision?: string },
  ) => {
    const sessionCurrent = sessionGuard();
    const runId = await runTrigger(taskID, isCurrent, true, expected);
    if (!sessionCurrent() || !token || !attemptIsCurrent(isCurrent)) {
      return;
    }
    try {
      const alerts = await apiClient.getAlerts(token);
      if (!sessionCurrent() || !attemptIsCurrent(isCurrent)) return;
      setAlerts(alerts);
    } catch {
      // Keep last known open/acked alerts. Retry must not invent resolved.
    }
    if (sessionCurrent() && attemptIsCurrent(isCurrent)) return runId;
  }, [runTrigger, sessionGuard, setAlerts, token]);

  const pauseTask = useCallback(async (taskID: number, cancelRunning?: boolean) => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return;
    const result = await exec(i18n.t("tasks.actions.pauseTask"), async (t) => {
      try {
        await apiClient.pauseTask(t, taskID, cancelRunning);
      } catch (error) {
        if (sessionCurrent()) {
          const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
          const detailReadStart = ++state.clock;
          void apiClient.getTask(t, taskID)
            .then((latest) => {
              if (latest && sessionCurrent()) {
                applyAuthoritativeTaskRead(taskID, latest, detailReadStart, { markMutated: true });
              }
            })
            .catch(() => {});
        }
        throw error;
      }
      if (!sessionCurrent()) return null;
      markTasksMutated();
      const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
      const readStart = ++state.clock;
      state.appliedTaskPoint.set(taskID, readStart);
      return { latest: await apiClient.getTask(t, taskID).catch(() => null), readStart };
    }, sessionCurrent);
    if (!sessionCurrent() || (result && !result.ok)) return;

    const readback = result?.ok ? result.data : null;
    if (readback?.latest) {
      applyAuthoritativeTaskRead(taskID, readback.latest, readback.readStart);
    } else {
      if (readback && (causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current).appliedTaskPoint.get(taskID) !== readback.readStart) return;
      if (!readback) markTasksMutated();
      commitTasksUpdate(taskID, (prev) =>
        prev.map((task) =>
          task.id === taskID
            ? { ...task, enabled: false, skipNext: false, nextRunAt: undefined }
            : task
        ),
        !readback,
      );
    }
  }, [applyAuthoritativeTaskRead, causalOrderRef, commitTasksUpdate, exec, markTasksMutated, sessionGuard]);

  const resumeTask = useCallback(async (taskID: number) => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return;
    const result = await exec(i18n.t("tasks.actions.resumeTask"), async (t) => {
      try {
        await apiClient.resumeTask(t, taskID);
      } catch (error) {
        // Enabling can commit before synchronizing the scheduler fails.
        const latest = await reconcileWrite(t, taskID, sessionCurrent);
        if (latest?.enabled) throw new Error(i18n.t(latest.cronSpec ? "tasks.enableScheduleUnknown" : "tasks.enabledAfterError"), { cause: error });
        if (!latest) throw new Error(i18n.t("tasks.enableUnconfirmed"), { cause: error });
        throw error;
      }
      if (!sessionCurrent()) return null;
      markTasksMutated();
      const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
      const readStart = ++state.clock;
      state.appliedTaskPoint.set(taskID, readStart);
      return { latest: await apiClient.getTask(t, taskID).catch(() => null), readStart };
    }, sessionCurrent);
    if (!sessionCurrent() || (result && !result.ok)) return;

    const readback = result?.ok ? result.data : null;
    if (readback?.latest) {
      applyAuthoritativeTaskRead(taskID, readback.latest, readback.readStart);
      if (!readback.latest.enabled) throw new Error(i18n.t("tasks.enableUnconfirmed"));
    } else if (token) {
      void refreshTasks?.({ force: true });
      throw new Error(i18n.t("tasks.enableUnconfirmed"));
    } else {
      markTasksMutated();
      commitTasksUpdate(taskID, (prev) =>
        prev.map((task) =>
          task.id === taskID
            ? { ...task, enabled: true }
            : task
        ),
        !readback,
      );
    }
  }, [applyAuthoritativeTaskRead, causalOrderRef, commitTasksUpdate, exec, markTasksMutated, reconcileWrite, refreshTasks, sessionGuard, token]);

  const skipNextTask = useCallback(async (taskID: number) => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return;
    const result = await exec(i18n.t("tasks.actions.skipNextTask"), async (t) => {
      await apiClient.skipNextTask(t, taskID);
      if (!sessionCurrent()) return null;
      markTasksMutated();
      const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
      const readStart = ++state.clock;
      state.appliedTaskPoint.set(taskID, readStart);
      return { latest: await apiClient.getTask(t, taskID).catch(() => null), readStart };
    }, sessionCurrent);
    if (!sessionCurrent() || (result && !result.ok)) return;

    const readback = result?.ok ? result.data : null;
    if (readback?.latest) {
      applyAuthoritativeTaskRead(taskID, readback.latest, readback.readStart);
    } else {
      if (readback && (causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current).appliedTaskPoint.get(taskID) !== readback.readStart) return;
      if (!readback) markTasksMutated();
      commitTasksUpdate(taskID, (prev) =>
        prev.map((task) =>
          task.id === taskID
            ? { ...task, skipNext: true }
            : task
        ),
        !readback,
      );
    }
  }, [applyAuthoritativeTaskRead, causalOrderRef, commitTasksUpdate, exec, markTasksMutated, sessionGuard]);

  const refreshTask = useCallback(async (taskID: number) => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return;
    const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
    const detailReadStart = ++state.clock;
    const result = await exec(i18n.t("tasks.actions.refreshTask"), (t) => apiClient.getTask(t, taskID), sessionCurrent);
    if (sessionCurrent() && result?.ok) {
      applyAuthoritativeTaskRead(taskID, result.data, detailReadStart, { preserveNewerRevision: true });
    }
  }, [applyAuthoritativeTaskRead, causalOrderRef, exec, sessionGuard]);

  const reloadTaskById = useCallback(async (taskID: number): Promise<TaskRecord | null> => {
    const sessionCurrent = sessionGuard();
    if (!sessionCurrent()) return null;
    const state = causalOrderRef ? causalOrderRef.current : defaultCausalOrderRef.current;
    if (!token) {
      return state.liveTasks.find((task) => task.id === taskID)
        ?? tasksRef.current.find((task) => task.id === taskID)
        ?? null;
    }
    const detailReadStart = ++state.clock;
    try {
      let timeout = 0;
      const latest = await Promise.race([
        apiClient.getTask(token, taskID),
        new Promise<null>((resolve) => { timeout = window.setTimeout(() => resolve(null), 10_000); }),
      ]).finally(() => clearTimeout(timeout));
      if (!latest) return null;
      if (!sessionCurrent()) return null;
      return applyAuthoritativeTaskRead(taskID, latest, detailReadStart, { markMutated: false });
    } catch {
      return null;
    }
  }, [applyAuthoritativeTaskRead, causalOrderRef, sessionGuard, token]);

  const fetchTaskLogs = useCallback(async (taskID: number, options?: { beforeId?: number; limit?: number }): Promise<LogEvent[]> => {
    if (token) {
      return apiClient.getTaskLogs(token, taskID, options);
    }
    if (demoModeEnabled) {
      const mocks = await import("@/data/mock");
      const rows = mocks.mockSeedLogs
        .filter((log) => log.taskId === taskID)
        .sort((first, second) => Number(second.logId ?? 0) - Number(first.logId ?? 0));
      return rows.slice(0, options?.limit ?? rows.length);
    }
    return [];
  }, [demoModeEnabled, token]);

  return {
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
    fetchTaskLogs
  };
}
