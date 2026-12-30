import { StrictMode, useState, type PropsWithChildren } from "react";
import i18n from "@/i18n";
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import { AuthContext, type AuthContextValue } from "@/context/auth-context.shared";
import { ApiError, beginAuthTransitionBarrier, bumpAuthSessionGeneration, clearAuthTransitionBarrier } from "@/lib/api/core";
import { StepUpPausedError } from "@/lib/sensitive-step-up";
import { StepUpPrerequisiteError } from "@/lib/step-up-prerequisite";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import type { AlertRecord, TaskRecord } from "@/types/domain";
import { createTasksApi } from "@/lib/api/tasks-api";
import { useTaskOperations } from "./use-console-task-operations";
import { useTasksDomain } from "./use-console-tasks-domain";

const { apiClientMock } = vi.hoisted(() => ({
  apiClientMock: {
    requestTaskManualTriggerCredentialGrant: vi.fn(),
    triggerTask: vi.fn(),
    triggerTaskBackup: vi.fn(),
    createTask: vi.fn(),
    deleteTask: vi.fn(),
    cancelTask: vi.fn(),
    pauseTask: vi.fn(),
    resumeTask: vi.fn(),
    skipNextTask: vi.fn(),
    getTask: vi.fn(),
    getTasks: vi.fn(),
    getAlerts: vi.fn(),
    getTaskLogs: vi.fn(),
    updateTask: vi.fn(),
  },
}));

vi.mock("@/lib/api/client", () => ({ apiClient: apiClientMock }));

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function stepUpRequired(httpStatus?: number) {
  const error = new ApiError(403, "需要二次验证", {
    code: 403,
    message: "需要二次验证",
    data: { error_code: "STEP_UP_REQUIRED", proof_ttl_seconds: 300 },
  });
  if (httpStatus !== undefined) error.httpStatus = httpStatus;
  return error;
}

const oneShotStepUp = { persist: false, reuseCached: false };

function createTask(id: number): TaskRecord {
  return {
    id,
    name: `task-${id}`,
    policyName: "每日备份",
    policyId: 1,
    nodeName: "node-1",
    nodeId: 1,
    status: "failed",
    progress: 0,
    startedAt: "2026-03-06 10:00:00",
    speedMbps: 0,
    enabled: true,
    executorType: "rsync",
  };
}

function renderOperations(options?: { token?: string | null; demo?: boolean; strict?: boolean; totpEnabled?: boolean; authTransitioning?: boolean; tasks?: TaskRecord[] }) {
  const token = options && "token" in options ? options.token ?? null : "token-1";
  const demo = options?.demo ?? false;
  const totpEnabled = options?.totpEnabled ?? true;
  const authTransitioning = options?.authTransitioning ?? false;
  const tasks = options?.tasks ?? [createTask(7)];
  const setTasks = vi.fn();
  const setAlerts = vi.fn();
  const markTasksMutated = vi.fn();
  const ensureDemoWriteAllowed = vi.fn();
  const handleWriteApiError = vi.fn((_action: string, error: unknown) => {
    throw error instanceof Error ? error : new Error("write failed");
  });
  const ensureStepUpProof = vi.fn();
  const clearStepUpProof = vi.fn();
  const value: AuthContextValue = {
    token,
    username: "operator",
    role: "operator",
    userId: 2,
    totpEnabled,
    isAuthenticated: Boolean(token),
    authTransitioning,
    beginTOTPActivation: vi.fn(() => 1),
    abortTOTPActivation: vi.fn(),
    completeTOTPActivation: vi.fn(() => false),
    login: vi.fn(),
    logout: vi.fn(),
    setTotpEnabled: vi.fn(),
    ensureStepUpProof,
    clearStepUpProof,
  };
  const hook = renderHook(({ currentTasks }: { currentTasks: TaskRecord[] }) => useTaskOperations({
    token,
    demoModeEnabled: demo,
    nodes: [],
    policies: [],
    tasks: currentTasks,
    setTasks,
    setAlerts,
    markTasksMutated,
    ensureDemoWriteAllowed,
    handleWriteApiError,
  }), {
    initialProps: { currentTasks: tasks },
    wrapper: ({ children }: PropsWithChildren) => {
      const provider = <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
      return options?.strict ? <StrictMode>{provider}</StrictMode> : provider;
    },
  });
  return {
    ...hook,
    tasks,
    setTasks,
    setAlerts,
    markTasksMutated,
    ensureDemoWriteAllowed,
    ensureStepUpProof,
    clearStepUpProof,
    handleWriteApiError,
  };
}

describe("useTaskOperations trigger lifetime", () => {
  beforeEach(() => {
    clearAuthTransitionBarrier();
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockReset();
    apiClientMock.triggerTask.mockReset();
    apiClientMock.triggerTaskBackup.mockReset();
    apiClientMock.resumeTask.mockReset();
    apiClientMock.getTask.mockReset();
    apiClientMock.getAlerts.mockReset();
    apiClientMock.getTaskLogs.mockReset();
    apiClientMock.getTaskLogs.mockResolvedValue([]);
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockResolvedValue({ id: 1, status: "active" });
    apiClientMock.triggerTask.mockResolvedValue(undefined);
    apiClientMock.triggerTaskBackup.mockResolvedValue({ runId: 9 });
    apiClientMock.getTask.mockResolvedValue({ ...createTask(7), status: "running", progress: 40 });
    apiClientMock.getAlerts.mockResolvedValue([]);
  });

  afterEach(() => {
    clearAuthTransitionBarrier();
  });

  it("triggers an ordinary backup and reads back while the captured predicate stays current", async () => {
    const { result, setTasks, tasks, markTasksMutated, ensureStepUpProof } = renderOperations();
    await act(async () => {
      await result.current.triggerTask(7, () => true);
    });

    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledTimes(1);
    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledWith("token-1", 7);
    expect(apiClientMock.triggerTaskBackup.mock.invocationCallOrder[0])
      .toBeLessThan(apiClientMock.getTask.mock.invocationCallOrder[0]);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(markTasksMutated).toHaveBeenCalledTimes(1);
    const updated = setTasks.mock.calls[0]?.[0](tasks);
    expect(updated[0]).toMatchObject({ id: 7, status: "running", progress: 40 });
  });

  it("keeps the admitted run ID on refresh failure without synthesizing progress or resubmitting", async () => {
    const { result, setTasks } = renderOperations();
    apiClientMock.getTask.mockRejectedValueOnce(new Error("read down"));
    await act(async () => { expect(await result.current.triggerTask(7)).toBe(9); });
    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledTimes(1);
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("does not report an unconfirmed enable or launch a backup after enabling", async () => {
    const { result, setTasks } = renderOperations();
    apiClientMock.getTask.mockRejectedValueOnce(new Error("read down"));
    await act(async () => { await expect(result.current.resumeTask(7)).rejects.toThrow(); });
    expect(setTasks).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTaskBackup).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
  });

  it("triggers an ordinary backup without two-factor authentication", async () => {
    const { result, setTasks, ensureStepUpProof, handleWriteApiError } = renderOperations({ totpEnabled: false });
    await act(async () => {
      await result.current.triggerTask(7, () => true);
    });

    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledWith("token-1", 7);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(handleWriteApiError).not.toHaveBeenCalled();
    expect(setTasks).toHaveBeenCalledTimes(1);
  });

  it("falls back once to proof, Task-ID grant and default-mode trigger on a real HTTP 403 challenge", async () => {
    apiClientMock.triggerTaskBackup.mockRejectedValueOnce(stepUpRequired(403));
    const { result, ensureStepUpProof, setTasks } = renderOperations({ strict: true });
    ensureStepUpProof.mockResolvedValue("proof-1");

    await act(async () => {
      await result.current.triggerTask(7, () => true);
    });

    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledTimes(1);
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(ensureStepUpProof).toHaveBeenCalledWith(STEP_UP_ACTIONS.taskManualTrigger, oneShotStepUp);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).toHaveBeenCalledTimes(1);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).toHaveBeenCalledWith("token-1", {
      taskId: 7,
      reason: "手动触发任务 #7",
      requestedTtlSeconds: 600,
    }, "proof-1");
    expect(apiClientMock.triggerTask).toHaveBeenCalledTimes(1);
    expect(apiClientMock.triggerTask).toHaveBeenCalledWith("token-1", 7, "proof-1");
    expect(apiClientMock.triggerTaskBackup.mock.invocationCallOrder[0])
      .toBeLessThan(ensureStepUpProof.mock.invocationCallOrder[0]);
    expect(ensureStepUpProof.mock.invocationCallOrder[0])
      .toBeLessThan(apiClientMock.requestTaskManualTriggerCredentialGrant.mock.invocationCallOrder[0]);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant.mock.invocationCallOrder[0])
      .toBeLessThan(apiClientMock.triggerTask.mock.invocationCallOrder[0]);
    expect(setTasks).toHaveBeenCalledTimes(1);
  });

  it("does not retry a protected trigger that is challenged again", async () => {
    apiClientMock.triggerTaskBackup.mockRejectedValueOnce(stepUpRequired(403));
    const second = stepUpRequired(403);
    apiClientMock.triggerTask.mockRejectedValueOnce(second);
    const { result, ensureStepUpProof, clearStepUpProof, setTasks } = renderOperations();
    ensureStepUpProof.mockResolvedValue("proof-1");

    await expect(act(async () => {
      await result.current.triggerTask(7, () => true);
    })).rejects.toBe(second);

    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(apiClientMock.triggerTask).toHaveBeenCalledTimes(1);
    expect(clearStepUpProof).toHaveBeenCalledWith(STEP_UP_ACTIONS.taskManualTrigger);
    expect(setTasks).not.toHaveBeenCalled();
  });

  it.each(["triggerTask", "retryTask"] as const)("reconciles an ambiguous 2xx challenge without replaying %s", async (operation) => {
    const mimic = stepUpRequired(200);
    const submit = operation === "retryTask" ? apiClientMock.triggerTask : apiClientMock.triggerTaskBackup;
    submit.mockRejectedValueOnce(mimic);
    const { result, ensureStepUpProof } = renderOperations();
    await expect(result.current[operation](7, () => true)).rejects.toThrow(i18n.t("tasks.unconfirmedRun"));
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(submit).toHaveBeenCalledTimes(1);
    expect(apiClientMock.getTask).toHaveBeenCalledWith("token-1", 7);
  });

  it("re-reads the task after a lost trigger response, with no second POST", async () => {
    apiClientMock.triggerTaskBackup.mockRejectedValueOnce(new Error("network down"));
    const { result, setTasks, tasks } = renderOperations();
    await expect(result.current.triggerTask(7)).rejects.toThrow(i18n.t("tasks.unconfirmedRun"));
    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledTimes(1);
    expect(apiClientMock.getTask).toHaveBeenCalledWith("token-1", 7);
    expect(setTasks.mock.calls[0][0](tasks)[0]).toMatchObject({ status: "running", progress: 40 });
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
  });

  it("keeps the server's enabled state when scheduler sync fails, without triggering", async () => {
    apiClientMock.resumeTask.mockRejectedValueOnce(new ApiError(400, "scheduler unavailable"));
    apiClientMock.getTask.mockResolvedValueOnce({ ...createTask(7), enabled: true, cronSpec: "0 2 * * *" });
    const { result, setTasks, tasks } = renderOperations({ tasks: [{ ...createTask(7), enabled: false }] });
    await expect(result.current.resumeTask(7)).rejects.toThrow(i18n.t("tasks.enableScheduleUnknown"));
    expect(setTasks.mock.calls[0][0](tasks)[0].enabled).toBe(true);
    expect(apiClientMock.resumeTask).toHaveBeenCalledTimes(1);
    expect(apiClientMock.triggerTaskBackup).not.toHaveBeenCalled();
  });

  it("stops on an ordinary HTTP 403 without proof or grant", async () => {
    const failure = Object.assign(new ApiError(403, "forbidden"), { httpStatus: 403 });
    apiClientMock.triggerTaskBackup.mockRejectedValueOnce(failure);
    const { result, ensureStepUpProof, setTasks } = renderOperations();

    await expect(act(async () => {
      await result.current.triggerTask(7, () => true);
    })).rejects.toBe(failure);

    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledTimes(1);
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("reports the enrollment prerequisite on a protected challenge without two-factor authentication", async () => {
    apiClientMock.triggerTaskBackup.mockRejectedValueOnce(stepUpRequired(403));
    const { result, ensureStepUpProof, setTasks, handleWriteApiError } = renderOperations({ totpEnabled: false });

    await expect(act(async () => {
      await result.current.triggerTask(7, () => true);
    })).rejects.toBeInstanceOf(StepUpPrerequisiteError);

    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(handleWriteApiError).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("ignores a protected challenge that lands after the identity went stale", async () => {
    const backup = createDeferred<unknown>();
    apiClientMock.triggerTaskBackup.mockReturnValueOnce(backup.promise);
    let current = true;
    const { result, ensureStepUpProof, clearStepUpProof, setTasks, handleWriteApiError } = renderOperations();
    let pending!: Promise<number | undefined>;
    act(() => {
      pending = result.current.triggerTask(7, () => current);
    });
    await waitFor(() => expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledTimes(1));
    current = false;
    await act(async () => {
      backup.reject(stepUpRequired(403));
      await pending;
    });

    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(clearStepUpProof).not.toHaveBeenCalled();
    expect(handleWriteApiError).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("does not grant with a proof that arrives after the session generation changed", async () => {
    apiClientMock.triggerTaskBackup.mockRejectedValueOnce(stepUpRequired(403));
    const { result, ensureStepUpProof, setTasks } = renderOperations();
    ensureStepUpProof.mockImplementation(async () => {
      bumpAuthSessionGeneration();
      return "proof-1";
    });

    await act(async () => {
      await result.current.triggerTask(7, () => true);
    });

    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("does not send the backup trigger while authentication is transitioning", async () => {
    beginAuthTransitionBarrier();
    const { result, setTasks } = renderOperations({ totpEnabled: false });
    await act(async () => {
      await result.current.triggerTask(7, () => true);
    });
    expect(apiClientMock.triggerTaskBackup).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("keeps failed-task retry on the protected grant path", async () => {
    const { result, ensureStepUpProof } = renderOperations();
    await act(async () => {
      await result.current.retryTask(7, () => true);
    });

    expect(apiClientMock.triggerTaskBackup).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant.mock.invocationCallOrder[0])
      .toBeLessThan(apiClientMock.triggerTask.mock.invocationCallOrder[0]);
    expect(apiClientMock.triggerTask).toHaveBeenCalledWith("token-1", 7, undefined);
    expect(ensureStepUpProof).not.toHaveBeenCalled();
  });

  it("retries step-up for an operator retry when the grant is still current", async () => {
    const { result, ensureStepUpProof, setTasks } = renderOperations({ strict: true });
    ensureStepUpProof.mockResolvedValue("proof-1");
    apiClientMock.requestTaskManualTriggerCredentialGrant
      .mockRejectedValueOnce(stepUpRequired())
      .mockResolvedValueOnce({ id: 1, status: "active" });

    await act(async () => {
      await result.current.retryTask(7, () => true);
    });

    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(ensureStepUpProof).toHaveBeenCalledWith(STEP_UP_ACTIONS.taskManualTrigger, oneShotStepUp);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).toHaveBeenNthCalledWith(2, "token-1", {
      taskId: 7,
      reason: "手动触发任务 #7",
      requestedTtlSeconds: 600,
    }, "proof-1");
    expect(apiClientMock.triggerTask).toHaveBeenCalledTimes(1);
    expect(apiClientMock.triggerTask).toHaveBeenCalledWith("token-1", 7, "proof-1");
    expect(setTasks).toHaveBeenCalledTimes(1);
  });

  it("does not enter step-up when the predicate is already false", async () => {
    const { result, ensureStepUpProof, setTasks, markTasksMutated } = renderOperations();
    await act(async () => {
      await result.current.triggerTask(7, () => false);
      await result.current.retryTask(7, () => false);
    });
    expect(apiClientMock.triggerTaskBackup).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
    expect(markTasksMutated).not.toHaveBeenCalled();
  });

  it("stops a retry after the grant and before trigger when the attempt goes stale", async () => {
    let current = true;
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockImplementation(async () => {
      current = false;
      return { id: 1, status: "active" };
    });
    const { result, setTasks, ensureStepUpProof } = renderOperations();
    await act(async () => {
      await result.current.retryTask(7, () => current);
    });
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
    expect(ensureStepUpProof).not.toHaveBeenCalled();
  });

  it("passes expected task and policy revisions and refuses to trigger if either changed during step-up", async () => {
    apiClientMock.getTask.mockResolvedValueOnce({ ...createTask(7), revision: "2", policyRevision: "10" });
    const { result } = renderOperations();
    await act(async () => {
      await expect(
        result.current.retryTask(7, () => true, { revision: "1", policyRevision: "10" }),
      ).rejects.toThrow(/已变化/);
    });
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();

    apiClientMock.getTask.mockResolvedValueOnce({ ...createTask(7), revision: "1", policyRevision: "10" });
    await act(async () => {
      await result.current.retryTask(7, () => true, { revision: "1", policyRevision: "10" });
    });
    expect(apiClientMock.triggerTask).toHaveBeenCalledWith("token-1", 7, undefined, "1", "10");
  });

  it("swallows a stale retry step-up rejection inside the grant callback", async () => {
    const grant = createDeferred<unknown>();
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockReturnValueOnce(grant.promise);
    let current = true;
    const { result, ensureStepUpProof, setTasks, clearStepUpProof } = renderOperations();
    let pending!: Promise<number | undefined>;
    act(() => {
      pending = result.current.retryTask(7, () => current);
    });
    await waitFor(() => expect(apiClientMock.requestTaskManualTriggerCredentialGrant).toHaveBeenCalledTimes(1));
    current = false;
    await act(async () => {
      grant.reject(stepUpRequired());
      await pending;
    });
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(clearStepUpProof).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("skips readback and local state after the trigger when the attempt goes stale", async () => {
    let current = true;
    apiClientMock.triggerTaskBackup.mockImplementation(async () => {
      current = false;
      return { runId: 9 };
    });
    const { result, setTasks, markTasksMutated } = renderOperations();
    await act(async () => {
      await result.current.triggerTask(7, () => current);
    });
    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledTimes(1);
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
    expect(markTasksMutated).not.toHaveBeenCalled();
  });

  it("does not apply readback state when the attempt goes stale during getTask", async () => {
    let current = true;
    apiClientMock.getTask.mockImplementation(async () => {
      current = false;
      return { ...createTask(7), status: "running", progress: 40 };
    });
    const { result, setTasks } = renderOperations();
    await act(async () => {
      await result.current.triggerTask(7, () => current);
    });
    expect(apiClientMock.getTask).toHaveBeenCalledTimes(1);
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("keeps the demo trigger path when no predicate is supplied and skips it when stale", async () => {
    const currentDemo = renderOperations({ token: null, demo: true });
    await act(async () => {
      await currentDemo.result.current.triggerTask(7);
    });
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTaskBackup).not.toHaveBeenCalled();
    expect(currentDemo.ensureDemoWriteAllowed).toHaveBeenCalled();
    expect(currentDemo.markTasksMutated).toHaveBeenCalledTimes(1);
    expect(currentDemo.setTasks).toHaveBeenCalledTimes(1);

    const staleDemo = renderOperations({ token: null, demo: true });
    await act(async () => {
      await staleDemo.result.current.triggerTask(7, () => false);
    });
    expect(staleDemo.ensureDemoWriteAllowed).not.toHaveBeenCalled();
    expect(staleDemo.setTasks).not.toHaveBeenCalled();
  });

  it("refreshes alerts on retry only while the predicate stays current", async () => {
    const current = renderOperations();
    apiClientMock.getAlerts.mockResolvedValue([{ id: "alert-1" }]);
    await act(async () => {
      await current.result.current.retryTask(7, () => true);
    });
    expect(apiClientMock.getAlerts).toHaveBeenCalledWith("token-1");
    expect(current.setAlerts).toHaveBeenCalledWith([{ id: "alert-1" }]);

    let fresh = true;
    apiClientMock.triggerTask.mockImplementation(async () => {
      fresh = false;
    });
    const stale = renderOperations();
    await act(async () => {
      await stale.result.current.retryTask(7, () => fresh);
    });
    expect(apiClientMock.getAlerts).toHaveBeenCalledTimes(1);
    expect(stale.setAlerts).not.toHaveBeenCalled();
  });

  it("does not store alerts fetched after retry becomes stale", async () => {
    let current = true;
    apiClientMock.getAlerts.mockImplementation(async () => {
      current = false;
      return [{ id: "alert-2" }];
    });
    const { result, setAlerts } = renderOperations();
    await act(async () => {
      await result.current.retryTask(7, () => current);
    });
    expect(apiClientMock.getAlerts).toHaveBeenCalledTimes(1);
    expect(setAlerts).not.toHaveBeenCalled();
  });

  it("propagates a current non-step-up retry failure", async () => {
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockRejectedValue(new Error("grant down"));
    const { result, setTasks, ensureStepUpProof } = renderOperations();
    await expect(act(async () => {
      await result.current.retryTask(7, () => true);
    })).rejects.toThrow("grant down");
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("does not grant or trigger a retry when two-factor authentication is disabled", async () => {
    const { result, setTasks } = renderOperations({ totpEnabled: false });
    await expect(result.current.retryTask(7, () => true)).rejects.toBeInstanceOf(StepUpPrerequisiteError);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(apiClientMock.getAlerts).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("does not grant a retry while authentication is transitioning", async () => {
    beginAuthTransitionBarrier();
    const { result, setTasks } = renderOperations();
    await expect(result.current.retryTask(7, () => true)).rejects.toBeInstanceOf(StepUpPausedError);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(apiClientMock.getAlerts).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("ignores stale or unmounted retry attempts during an authentication transition", async () => {
    const stale = renderOperations();
    const retired = renderOperations();
    const retry = retired.result.current.retryTask;
    retired.unmount();
    beginAuthTransitionBarrier();
    await expect(stale.result.current.retryTask(7, () => false)).resolves.toBeUndefined();
    await expect(retry(7, () => true)).resolves.toBeUndefined();
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(apiClientMock.getAlerts).not.toHaveBeenCalled();
  });

  it("returns api log failures instead of an empty success", async () => {
    const forbidden = new ApiError(403, "denied");
    forbidden.httpStatus = 403;
    apiClientMock.getTaskLogs.mockRejectedValueOnce(forbidden);
    const denied = renderOperations();
    await expect(denied.result.current.fetchTaskLogs(7)).rejects.toBe(forbidden);

    const network = new Error("network down");
    apiClientMock.getTaskLogs.mockRejectedValueOnce(network);
    const failed = renderOperations();
    await expect(failed.result.current.fetchTaskLogs(7)).rejects.toBe(network);
  });

  it("returns an empty log list when the api succeeds with no rows", async () => {
    apiClientMock.getTaskLogs.mockResolvedValueOnce([]);
    const { result } = renderOperations();
    await expect(result.current.fetchTaskLogs(7)).resolves.toEqual([]);
  });

  it("keeps the no-token log path from calling the api", async () => {
    const { result } = renderOperations({ token: null });
    await expect(result.current.fetchTaskLogs(7)).resolves.toEqual([]);
    expect(apiClientMock.getTaskLogs).not.toHaveBeenCalled();
  });
});

describe("useTaskOperations update completion continuity", () => {
  const expectedRevision = "1772791200000000000";
  const loaded: TaskRecord = {
    ...createTask(7),
    lastRunAt: "2026-03-06 10:00:00",
    lastFinishedAt: "2026-03-06 10:05:00",
    lastDurationMs: 300000,
    lastActivityMs: 3000,
  };

  function applyUpdate(setTasks: Mock, previous: TaskRecord): TaskRecord {
    expect(setTasks).toHaveBeenCalledTimes(1);
    const next = setTasks.mock.calls[0]?.[0]([previous, createTask(8)]) as TaskRecord[];
    expect(next[1]).toEqual(createTask(8));
    return next[0];
  }

  beforeEach(() => {
    clearAuthTransitionBarrier();
    apiClientMock.updateTask.mockReset();
    apiClientMock.getTask.mockReset();
  });

  afterEach(() => {
    clearAuthTransitionBarrier();
  });

  it("keeps active admission through a partial same-node save and accepts explicit false", async () => {
    const active = { ...loaded, hasActiveRun: true, activeProgress: 0 };
    apiClientMock.updateTask.mockResolvedValueOnce({ ...loaded, name: "saved" });
    const first = renderOperations({ tasks: [active] });
    await act(async () => first.result.current.updateTask(7, { name: "saved", expectedRevision }));
    expect(applyUpdate(first.setTasks, active)).toMatchObject({ hasActiveRun: true, activeProgress: 0 });

    apiClientMock.updateTask.mockResolvedValueOnce({ ...loaded, hasActiveRun: false });
    const second = renderOperations({ tasks: [active] });
    await act(async () => second.result.current.updateTask(7, { name: "saved", expectedRevision }));
    expect(applyUpdate(second.setTasks, active).hasActiveRun).toBe(false);
  });

  it("hydrates completion without losing activity retained from a partial save", async () => {
    const active = { ...createTask(7), revision: expectedRevision, hasActiveRun: true, activeProgress: 0 };
    const saved = { ...createTask(7), revision: "1772791200000000001" };
    const read = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockResolvedValueOnce(saved);
    apiClientMock.getTask.mockReturnValueOnce(read.promise);
    const { result, setTasks } = renderOperations({ tasks: [active] });
    await act(async () => result.current.updateTask(7, { name: "saved", expectedRevision }));
    const savedRow = (setTasks.mock.calls[0][0] as (rows: TaskRecord[]) => TaskRecord[])([active])[0];
    await act(async () => { read.resolve({ ...saved, hasActiveRun: true, activeProgress: 0, lastFinishedAt: "finished", lastDurationMs: 50 }); await read.promise; });
    const hydrated = (setTasks.mock.calls[1][0] as (rows: TaskRecord[]) => TaskRecord[])([savedRow])[0];
    expect(hydrated).toMatchObject({ hasActiveRun: true, activeProgress: 0, lastFinishedAt: "finished", lastDurationMs: 50 });
  });

  it("retains same-node queued execution on partial save, respects explicit false and node changes, and reconciles via guarded detail read", async () => {
    const queued = { ...loaded, hasQueuedExecution: true };
    const savedPartial = { ...createTask(7), revision: "1772791200000000001", name: "rescheduled" };
    const read = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockResolvedValueOnce(savedPartial);
    apiClientMock.getTask.mockReturnValueOnce(read.promise);

    // Loaded queued=true + completion present + PUT omits hasQueuedExecution: retains true immediately and triggers guarded detail read.
    const first = renderOperations({ tasks: [queued] });
    await act(async () => first.result.current.updateTask(7, { name: "rescheduled", expectedRevision }));
    const retainedRow = (first.setTasks.mock.calls[0][0] as (rows: TaskRecord[]) => TaskRecord[])([queued])[0];
    expect(retainedRow).toMatchObject({ name: "rescheduled", hasQueuedExecution: true, lastFinishedAt: loaded.lastFinishedAt });
    expect(apiClientMock.getTask).toHaveBeenCalledTimes(1);

    // Authoritative detail read returning false clears the retained queued fact.
    await act(async () => { read.resolve({ ...savedPartial, hasQueuedExecution: false, lastFinishedAt: loaded.lastFinishedAt }); await read.promise; });
    const clearedRow = (first.setTasks.mock.calls[1][0] as (rows: TaskRecord[]) => TaskRecord[])([retainedRow])[0];
    expect(clearedRow.hasQueuedExecution).toBe(false);

    // Explicit false from PUT clears retained true without an extra detail read.
    apiClientMock.getTask.mockReset();
    apiClientMock.updateTask.mockResolvedValueOnce({ ...loaded, hasQueuedExecution: false });
    const second = renderOperations({ tasks: [queued] });
    await act(async () => second.result.current.updateTask(7, { name: "saved", expectedRevision }));
    expect(applyUpdate(second.setTasks, queued).hasQueuedExecution).toBe(false);
    expect(apiClientMock.getTask).not.toHaveBeenCalled();

    // Node change drops the previous node's queued fact when omitted.
    const movedRead = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(movedRead.promise);
    apiClientMock.updateTask.mockResolvedValueOnce({ ...createTask(7), nodeId: 2, revision: "1772791200000000002" });
    const third = renderOperations({ tasks: [queued] });
    await act(async () => third.result.current.updateTask(7, { nodeId: 2, expectedRevision }));
    const movedRow = (third.setTasks.mock.calls[0][0] as (rows: TaskRecord[]) => TaskRecord[])([queued])[0];
    expect(movedRow.hasQueuedExecution).toBeUndefined();
    await act(async () => { movedRead.resolve({ ...createTask(7), nodeId: 2, hasQueuedExecution: true }); await movedRead.promise; });
    const hydratedMovedRow = (third.setTasks.mock.calls[1][0] as (rows: TaskRecord[]) => TaskRecord[])([movedRow])[0];
    expect(hydratedMovedRow.hasQueuedExecution).toBe(true);

    // Loaded false/undefined with completion present does not trigger an extra detail read.
    apiClientMock.getTask.mockReset();
    apiClientMock.updateTask.mockResolvedValueOnce({ ...createTask(7), name: "unchanged" });
    const fourth = renderOperations({ tasks: [{ ...loaded, hasQueuedExecution: false }] });
    await act(async () => fourth.result.current.updateTask(7, { name: "unchanged", expectedRevision }));
    expect(applyUpdate(fourth.setTasks, { ...loaded, hasQueuedExecution: false }).hasQueuedExecution).toBe(false);
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
  });

  it("reconciles queued execution when PUT includes completion but omits hasQueuedExecution", async () => {
    const queued = { ...loaded, hasQueuedExecution: true };
    const savedWithCompletion = { ...loaded, revision: "1772791200000000001", name: "rescheduled" };
    const read = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockResolvedValueOnce(savedWithCompletion);
    apiClientMock.getTask.mockReturnValueOnce(read.promise);

    const ops = renderOperations({ tasks: [queued] });
    await act(async () => ops.result.current.updateTask(7, { name: "rescheduled", expectedRevision }));
    const savedRow = (ops.setTasks.mock.calls[0][0] as (rows: TaskRecord[]) => TaskRecord[])([queued])[0];
    expect(savedRow.hasQueuedExecution).toBe(true);
    expect(apiClientMock.getTask).toHaveBeenCalledTimes(1);

    await act(async () => { read.resolve({ ...savedWithCompletion, hasQueuedExecution: false }); await read.promise; });
    const hydrated = (ops.setTasks.mock.calls[1][0] as (rows: TaskRecord[]) => TaskRecord[])([savedRow])[0];
    expect(hydrated.hasQueuedExecution).toBe(false);
  });

  it.each([
    { returnedActivity: undefined, expectedActivity: 3000 },
    { returnedActivity: 1000, expectedActivity: 3000 },
    { returnedActivity: 5000, expectedActivity: 5000 },
  ])("keeps the loaded completion pair when a same-node save omits it (activity $returnedActivity)", async ({ returnedActivity, expectedActivity }) => {
    apiClientMock.updateTask.mockResolvedValue({
      ...createTask(7),
      name: "renamed",
      lastActivityMs: returnedActivity,
    });
    const { result, setTasks, markTasksMutated } = renderOperations({ tasks: [loaded] });
    await act(async () => {
      await result.current.updateTask(7, { name: "renamed", expectedRevision });
    });

    expect(apiClientMock.updateTask).toHaveBeenCalledTimes(1);
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    expect(markTasksMutated).toHaveBeenCalledTimes(1);
    expect(applyUpdate(setTasks, loaded)).toMatchObject({
      name: "renamed",
      nodeId: 1,
      lastFinishedAt: "2026-03-06 10:05:00",
      lastDurationMs: 300000,
      lastActivityMs: expectedActivity,
    });
  });

  it("takes a returned same-node completion pair whole, including a missing duration", async () => {
    apiClientMock.updateTask.mockResolvedValue({
      ...createTask(7),
      lastFinishedAt: "2026-03-06 11:00:00",
      lastDurationMs: undefined,
      lastActivityMs: 7000,
    });
    const { result, setTasks } = renderOperations({ tasks: [loaded] });
    await act(async () => {
      await result.current.updateTask(7, { name: "renamed", expectedRevision });
    });

    const updated = applyUpdate(setTasks, loaded);
    expect(updated.lastFinishedAt).toBe("2026-03-06 11:00:00");
    expect(updated.lastDurationMs).toBeUndefined();
    expect(updated.lastActivityMs).toBe(7000);
  });

  it("clears the old node's completion, then hydrates the destination's from the task read", async () => {
    const putRow: TaskRecord = { ...createTask(7), nodeId: 2, nodeName: "node-2", lastActivityMs: 1000 };
    const read = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockResolvedValue(putRow);
    apiClientMock.getTask.mockReturnValue(read.promise);
    const { result, setTasks, markTasksMutated } = renderOperations();
    await act(async () => {
      await result.current.updateTask(7, { nodeId: 2, expectedRevision });
    });

    expect(apiClientMock.getTask).toHaveBeenCalledWith("token-1", 7);
    const cleared = applyUpdate(setTasks, loaded);
    expect(cleared).toBe(putRow);
    expect(cleared.lastFinishedAt).toBeUndefined();
    expect(cleared.lastDurationMs).toBeUndefined();

    await act(async () => {
      read.resolve({
        ...putRow,
        lastFinishedAt: "2026-03-05 08:00:00",
        lastDurationMs: 60000,
        lastActivityMs: 2000,
      });
      await read.promise;
    });
    await waitFor(() => expect(setTasks).toHaveBeenCalledTimes(2));
    expect(markTasksMutated).toHaveBeenCalledTimes(1);
    const hydrate = setTasks.mock.calls[1]?.[0] as (prev: TaskRecord[]) => TaskRecord[];
    expect(hydrate([putRow, createTask(8)])).toEqual([
      { ...putRow, lastFinishedAt: "2026-03-05 08:00:00", lastDurationMs: 60000, lastActivityMs: 2000 },
      createTask(8),
    ]);
    const superseded = { ...putRow, name: "edited again" };
    expect(hydrate([superseded])[0]).toBe(superseded);
  });

  it("hydrates the newest row when a same-node save follows a move before its read lands", async () => {
    const moved: TaskRecord = { ...createTask(7), nodeId: 2, nodeName: "node-2" };
    const renamed: TaskRecord = { ...moved, name: "renamed" };
    const firstRead = createDeferred<TaskRecord>();
    const secondRead = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockResolvedValueOnce(moved).mockResolvedValueOnce(renamed);
    apiClientMock.getTask.mockReturnValueOnce(firstRead.promise).mockReturnValueOnce(secondRead.promise);
    const { result, rerender, setTasks } = renderOperations({ tasks: [loaded] });
    const applyCall = (index: number, prev: TaskRecord[]) =>
      setTasks.mock.calls[index]?.[0](prev) as TaskRecord[];

    await act(async () => {
      await result.current.updateTask(7, { nodeId: 2, expectedRevision });
    });
    const afterMove = applyCall(0, [loaded]);
    expect(afterMove[0]).toBe(moved);
    rerender({ currentTasks: afterMove });

    await act(async () => {
      await result.current.updateTask(7, { name: "renamed", expectedRevision });
    });
    expect(apiClientMock.getTask).toHaveBeenCalledTimes(2);
    const afterRename = applyCall(1, afterMove);
    expect(afterRename[0]).toBe(renamed);

    await act(async () => {
      secondRead.resolve({ ...renamed, lastFinishedAt: "2026-03-05 08:00:00", lastDurationMs: 60000, lastActivityMs: 2000 });
      await secondRead.promise;
    });
    await waitFor(() => expect(setTasks).toHaveBeenCalledTimes(3));
    const hydrated = applyCall(2, afterRename);
    expect(hydrated[0]).toEqual({ ...renamed, lastFinishedAt: "2026-03-05 08:00:00", lastDurationMs: 60000, lastActivityMs: 2000 });

    await act(async () => {
      firstRead.resolve({ ...moved, lastFinishedAt: "2026-03-01 08:00:00", lastDurationMs: 1000, lastActivityMs: 1000 });
      await firstRead.promise;
    });
    await waitFor(() => expect(setTasks).toHaveBeenCalledTimes(4));
    expect(applyCall(3, hydrated)[0]).toBe(hydrated[0]);
    expect(applyCall(3, afterRename)[0]).toBe(renamed);
  });

  it("keeps the cleared row when the follow-up read fails or the session moves on", async () => {
    const putRow: TaskRecord = { ...createTask(7), nodeId: 2, nodeName: "node-2" };
    apiClientMock.updateTask.mockResolvedValue(putRow);

    apiClientMock.getTask.mockRejectedValueOnce(new Error("read down"));
    const failed = renderOperations();
    await act(async () => {
      await failed.result.current.updateTask(7, { nodeId: 2, expectedRevision });
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(failed.setTasks).toHaveBeenCalledTimes(1);

    const read = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(read.promise);
    const stale = renderOperations();
    await act(async () => {
      await stale.result.current.updateTask(7, { nodeId: 2, expectedRevision });
    });
    beginAuthTransitionBarrier();
    await act(async () => {
      read.resolve({ ...putRow, lastFinishedAt: "2026-03-05 08:00:00", lastDurationMs: 60000 });
      await read.promise;
    });
    expect(stale.setTasks).toHaveBeenCalledTimes(1);
  });

  it("uses a completion pair returned with a node change without reading again", async () => {
    apiClientMock.updateTask.mockResolvedValue({
      ...createTask(7),
      nodeId: 2,
      nodeName: "node-2",
      lastFinishedAt: "2026-03-05 08:00:00",
      lastDurationMs: undefined,
      lastActivityMs: 2000,
    });
    const { result, setTasks } = renderOperations();
    await act(async () => {
      await result.current.updateTask(7, { nodeId: 2, expectedRevision });
    });
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    const updated = applyUpdate(setTasks, loaded);
    expect(updated).toMatchObject({ nodeId: 2, lastFinishedAt: "2026-03-05 08:00:00", lastActivityMs: 2000 });
    expect(updated.lastDurationMs).toBeUndefined();
  });

  it("leaves the row untouched when the save fails", async () => {
    apiClientMock.updateTask.mockRejectedValue(new Error("save down"));
    const { result, setTasks, markTasksMutated } = renderOperations();
    await expect(act(async () => {
      await result.current.updateTask(7, { name: "renamed", expectedRevision });
    })).rejects.toThrow("save down");
    expect(setTasks).not.toHaveBeenCalled();
    expect(markTasksMutated).not.toHaveBeenCalled();
  });

  it("clears demo completion only when the node changes", async () => {
    const sameNode = renderOperations({ token: null, demo: true });
    await act(async () => {
      await sameNode.result.current.updateTask(7, { name: "renamed", nodeId: 1, expectedRevision });
    });
    expect(apiClientMock.updateTask).not.toHaveBeenCalled();
    expect(applyUpdate(sameNode.setTasks, loaded)).toMatchObject({
      name: "renamed",
      lastFinishedAt: "2026-03-06 10:05:00",
      lastDurationMs: 300000,
    });

    const moved = renderOperations({ token: null, demo: true });
    await act(async () => {
      await moved.result.current.updateTask(7, { nodeId: 2, expectedRevision });
    });
    const cleared = applyUpdate(moved.setTasks, loaded);
    expect(cleared.nodeId).toBe(2);
    expect(cleared.lastFinishedAt).toBeUndefined();
    expect(cleared.lastDurationMs).toBeUndefined();
  });

  it.each([
    { label: "session generation bump", retire: () => { bumpAuthSessionGeneration(); } },
    { label: "auth transition", retire: () => { beginAuthTransitionBarrier(); } },
  ])("drops a save that lands after its session retired ($label)", async ({ retire }) => {
    const saved = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockReturnValueOnce(saved.promise);
    const succeeded = renderOperations({ tasks: [loaded] });
    const pending = succeeded.result.current.updateTask(7, { nodeId: 2, expectedRevision });
    retire();
    saved.resolve({ ...createTask(7), nodeId: 2, nodeName: "node-2" });
    await act(async () => {
      await pending;
    });
    expect(succeeded.setTasks).not.toHaveBeenCalled();
    expect(succeeded.markTasksMutated).not.toHaveBeenCalled();
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    clearAuthTransitionBarrier();

    const failing = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockReturnValueOnce(failing.promise);
    const failed = renderOperations({ tasks: [loaded] });
    const rejected = failed.result.current.updateTask(7, { name: "renamed", expectedRevision });
    retire();
    const error = new Error("save down");
    const settled = expect(rejected).rejects.toBe(error);
    failing.reject(error);
    await act(async () => {
      await settled;
    });
    expect(failed.handleWriteApiError).not.toHaveBeenCalled();
    expect(failed.setTasks).not.toHaveBeenCalled();
    expect(failed.markTasksMutated).not.toHaveBeenCalled();
  });

  it("keeps a newer loaded row when an older save lands late", async () => {
    const saved = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockReturnValueOnce(saved.promise);
    const original: TaskRecord = { ...loaded, revision: "1772791200000000000" };
    const { result, rerender, setTasks, markTasksMutated } = renderOperations({ tasks: [original] });
    const pending = result.current.updateTask(7, { name: "renamed", expectedRevision: "1772791200000000000" });

    // A list read lands first with a later edit: moved, then finished on the new node.
    // The revisions differ only past Number precision.
    const newer: TaskRecord = {
      ...original,
      revision: "1772791200000000002",
      name: "edited elsewhere",
      nodeId: 3,
      nodeName: "node-3",
      lastFinishedAt: "2026-03-07 09:00:00",
      lastDurationMs: 1000,
      lastActivityMs: 9000,
    };
    rerender({ currentTasks: [newer] });
    saved.resolve({ ...createTask(7), name: "renamed", revision: "1772791200000000001" });
    await act(async () => {
      await pending;
    });

    expect(markTasksMutated).not.toHaveBeenCalled();
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    expect(applyUpdate(setTasks, newer)).toBe(newer);
  });

  it("accepts a successful compare-and-set after the server clock moves backward", async () => {
    const original: TaskRecord = { ...loaded, revision: "1772791200000000001" };
    const saved: TaskRecord = { ...createTask(7), nodeId: 2, revision: "1772791200000000000" };
    apiClientMock.updateTask.mockResolvedValueOnce(saved);
    apiClientMock.getTask.mockResolvedValueOnce(saved);
    const { result, setTasks, markTasksMutated } = renderOperations({ tasks: [original] });

    await act(async () => {
      await result.current.updateTask(7, { nodeId: 2, expectedRevision: "1772791200000000001" });
    });

    expect(setTasks).toHaveBeenCalledTimes(2);
    const savedRow = setTasks.mock.calls[0][0]([original, createTask(8)]) as TaskRecord[];
    expect(savedRow[0]).toBe(saved);
    const hydrated = setTasks.mock.calls[1][0](savedRow) as TaskRecord[];
    expect(hydrated[0]).toMatchObject(saved);
    expect(hydrated[1]).toEqual(createTask(8));
    expect(markTasksMutated).toHaveBeenCalledTimes(1);
    expect(apiClientMock.getTask).toHaveBeenCalledWith("token-1", 7);
  });

  it("applies a later save over an older list read that landed while it was in flight", async () => {
    const saved = createDeferred<TaskRecord>();
    apiClientMock.updateTask.mockReturnValueOnce(saved.promise);
    const original: TaskRecord = { ...createTask(7), revision: "9999999999999999998" };
    const { result, rerender, setTasks, markTasksMutated } = renderOperations({ tasks: [original] });
    const pending = result.current.updateTask(7, { name: "renamed", expectedRevision: "9999999999999999998" });

    // A new row object from a read older than the save, now carrying a same-node
    // completion. Revisions differ in length, so string order would invert them.
    const refreshed: TaskRecord = {
      ...original,
      revision: "9999999999999999999",
      lastFinishedAt: "2026-03-06 10:05:00",
      lastDurationMs: 300000,
      lastActivityMs: 4000,
    };
    rerender({ currentTasks: [refreshed] });
    const putRow: TaskRecord = { ...createTask(7), name: "renamed", revision: "10000000000000000000" };
    saved.resolve(putRow);
    await act(async () => {
      await pending;
    });

    expect(markTasksMutated).toHaveBeenCalledTimes(1);
    // The rendered row already holds this node's completion, so no read starts.
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    expect(applyUpdate(setTasks, refreshed)).toEqual({
      ...putRow,
      lastFinishedAt: "2026-03-06 10:05:00",
      lastDurationMs: 300000,
      lastActivityMs: 4000,
    });
  });

  it("propagates the confirmed save immediately and lets the editor perform one ordered reload", async () => {
    const savedLatest: TaskRecord = { ...loaded, name: "saved-name", revision: "1772791200000000099" };
    apiClientMock.updateTask.mockRejectedValueOnce(
      new ApiError(503, "任务配置已保存，但定时调度暂不可用；服务恢复后将自动对账恢复，无需重复编辑"),
    );
    apiClientMock.getTask.mockResolvedValueOnce(savedLatest);
    const { result, setTasks, markTasksMutated, handleWriteApiError } = renderOperations({ tasks: [loaded] });

    await expect(act(async () => {
      await result.current.updateTask(7, { name: "saved-name", expectedRevision });
    })).rejects.toMatchObject({ status: 503 });
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    expect(handleWriteApiError).not.toHaveBeenCalled();
    expect(markTasksMutated).toHaveBeenCalledTimes(1);
    expect(await act(async () => result.current.reloadTaskById(7))).toEqual(savedLatest);
    expect(apiClientMock.getTask).toHaveBeenCalledTimes(1);
    expect(applyUpdate(setTasks, loaded)).toBe(savedLatest);
  });
});

describe("useTaskOperations session generation guards and reloadTaskById", () => {
  beforeEach(() => {
    clearAuthTransitionBarrier();
    apiClientMock.createTask.mockReset();
    apiClientMock.deleteTask.mockReset();
    apiClientMock.cancelTask.mockReset();
    apiClientMock.pauseTask.mockReset();
    apiClientMock.resumeTask.mockReset();
    apiClientMock.skipNextTask.mockReset();
    apiClientMock.getTask.mockReset();
  });

  afterEach(() => {
    clearAuthTransitionBarrier();
  });

  it("drops late mutations when auth session generation bumps while in flight", async () => {
    const createDeferredOp = createDeferred<TaskRecord>();
    apiClientMock.createTask.mockReturnValueOnce(createDeferredOp.promise);
    const created = renderOperations();
    const pendingCreate = created.result.current.createTask({ name: "new", nodeId: 1 });
    bumpAuthSessionGeneration();
    createDeferredOp.resolve(createTask(99));
    await expect(pendingCreate).resolves.toBe(-1);
    expect(created.setTasks).not.toHaveBeenCalled();
    expect(created.markTasksMutated).not.toHaveBeenCalled();

    const opDeferred = createDeferred<void>();
    for (const [name, fn] of [
      ["deleteTask", (ops: ReturnType<typeof useTaskOperations>) => ops.deleteTask(7)],
      ["cancelTask", (ops: ReturnType<typeof useTaskOperations>) => ops.cancelTask(7)],
      ["pauseTask", (ops: ReturnType<typeof useTaskOperations>) => ops.pauseTask(7)],
      ["resumeTask", (ops: ReturnType<typeof useTaskOperations>) => ops.resumeTask(7)],
      ["skipNextTask", (ops: ReturnType<typeof useTaskOperations>) => ops.skipNextTask(7)],
    ] as const) {
      apiClientMock[name].mockReturnValueOnce(opDeferred.promise);
      const rendered = renderOperations();
      const pending = fn(rendered.result.current);
      bumpAuthSessionGeneration();
      opDeferred.resolve(undefined);
      const outcome = await act(async () => pending);
      if (name === "deleteTask") expect(outcome).toBe(false);
      expect(rendered.setTasks).not.toHaveBeenCalled();
      expect(rendered.markTasksMutated).not.toHaveBeenCalled();
      expect(rendered.setAlerts).not.toHaveBeenCalled();
    }
  });

  it("blocks mutations while auth transition barrier is active", async () => {
    beginAuthTransitionBarrier();
    const { result, setTasks } = renderOperations();
    await act(async () => {
      expect(await result.current.createTask({ name: "t", nodeId: 1 })).toBe(-1);
      expect(await result.current.deleteTask(7)).toBe(false);
      await result.current.cancelTask(7);
      await result.current.pauseTask(7);
      await result.current.resumeTask(7);
      await result.current.skipNextTask(7);
      expect(await result.current.reloadTaskById(7)).toBeNull();
    });
    expect(apiClientMock.createTask).not.toHaveBeenCalled();
    expect(apiClientMock.deleteTask).not.toHaveBeenCalled();
    expect(apiClientMock.cancelTask).not.toHaveBeenCalled();
    expect(apiClientMock.pauseTask).not.toHaveBeenCalled();
    expect(apiClientMock.resumeTask).not.toHaveBeenCalled();
    expect(apiClientMock.skipNextTask).not.toHaveBeenCalled();
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    expect(setTasks).not.toHaveBeenCalled();
  });

  it("returns true after an allowed local demo deletion", async () => {
    const task = createTask(7);
    const { result, setTasks, setAlerts, ensureDemoWriteAllowed, markTasksMutated } = renderOperations({ token: null, demo: true, tasks: [task] });
    expect(await act(async () => result.current.deleteTask(7))).toBe(true);
    expect(ensureDemoWriteAllowed).toHaveBeenCalledOnce();
    expect(apiClientMock.deleteTask).not.toHaveBeenCalled();
    expect(setTasks.mock.calls[0][0]([task])).toEqual([]);
    expect(setAlerts).toHaveBeenCalledOnce();
    expect(markTasksMutated).toHaveBeenCalledOnce();
  });

  it("preserves throwing error handlers on failed deletion", async () => {
    const failure = new Error("delete failed");
    apiClientMock.deleteTask.mockRejectedValueOnce(failure);
    const { result, setTasks, setAlerts, markTasksMutated } = renderOperations();
    await expect(result.current.deleteTask(7)).rejects.toBe(failure);
    expect(setTasks).not.toHaveBeenCalled();
    expect(setAlerts).not.toHaveBeenCalled();
    expect(markTasksMutated).not.toHaveBeenCalled();
  });

  it("keeps local demo cancellation behavior without a remote request", async () => {
    const active = { ...createTask(7), status: "running" as const, progress: 40, speedMbps: 10 };
    const { result, setTasks } = renderOperations({ token: null, demo: true, tasks: [active] });
    await act(async () => result.current.cancelTask(7));
    expect(apiClientMock.cancelTask).not.toHaveBeenCalled();
    expect(setTasks.mock.calls[0][0]([active])[0]).toMatchObject({ status: "canceled", progress: 0, speedMbps: 0 });
  });

  it("reloadTaskById updates task state without marking mutated and returns latest when session stays current", async () => {
    const latest: TaskRecord = { ...createTask(7), revision: "200", name: "fresh" };
    apiClientMock.getTask.mockResolvedValueOnce(latest);
    const { result, setTasks, markTasksMutated } = renderOperations();
    const reloaded = await result.current.reloadTaskById(7);
    expect(reloaded).toBe(latest);
    expect(markTasksMutated).not.toHaveBeenCalled();
    const next = setTasks.mock.calls[0]?.[0]([createTask(7), createTask(8)]) as TaskRecord[];
    expect(next[0]).toBe(latest);
  });

  it("refreshTask preserves newer loaded revisions while reloadTaskById accepts backward clock revisions", async () => {
    const newerLoaded: TaskRecord = { ...createTask(7), revision: "500", name: "newer-local" };
    const olderFromServer: TaskRecord = { ...createTask(7), revision: "300", name: "stale-server" };
    apiClientMock.getTask.mockResolvedValueOnce(olderFromServer);

    const { result, setTasks, markTasksMutated } = renderOperations({ tasks: [newerLoaded] });
    await act(async () => {
      await result.current.refreshTask(7);
    });
    expect(markTasksMutated).not.toHaveBeenCalled();
    const afterRefresh = setTasks.mock.calls.at(-1)?.[0]([newerLoaded]) as TaskRecord[];
    expect(afterRefresh[0]).toBe(newerLoaded);

    const loaded200: TaskRecord = { ...createTask(7), revision: "200", name: "before-clock-jump" };
    const backward100: TaskRecord = { ...createTask(7), revision: "100", name: "authoritative-backward-clock" };
    apiClientMock.getTask.mockResolvedValueOnce(backward100);
    const reloadOps = renderOperations({ tasks: [loaded200] });
    const returned = await act(async () => reloadOps.result.current.reloadTaskById(7));
    expect(returned).toBe(backward100);
    expect(reloadOps.markTasksMutated).not.toHaveBeenCalled();
    const afterReload = reloadOps.setTasks.mock.calls.at(-1)?.[0]([loaded200]) as TaskRecord[];
    expect(afterReload[0]).toBe(backward100);
  });

  it("preserves a newer row loaded while a generic refresh is in flight", async () => {
    const initial: TaskRecord = { ...createTask(7), revision: "100" };
    const newer: TaskRecord = { ...initial, revision: "500", name: "newer" };
    const read = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(read.promise);
    const { result, rerender, setTasks } = renderOperations({ tasks: [initial] });
    const pending = result.current.refreshTask(7);
    rerender({ currentTasks: [newer] });
    await act(async () => { read.resolve({ ...initial, revision: "300" }); await pending; });
    const rows = setTasks.mock.calls.at(-1)?.[0]([newer]) as TaskRecord[];
    expect(rows[0]).toBe(newer);
  });

  it("removes an archived task on generic refresh even after a backward revision", async () => {
    const loaded: TaskRecord = { ...createTask(7), revision: "500" };
    apiClientMock.getTask.mockResolvedValueOnce({ ...loaded, revision: "100", archived: true });
    const { result, setTasks } = renderOperations({ tasks: [loaded] });
    await act(async () => result.current.refreshTask(7));
    expect(setTasks.mock.calls.at(-1)?.[0]([loaded])).toEqual([]);
  });

  it("reloadTaskById does not clobber a concurrent updateTask write on the same task", async () => {
    const initial: TaskRecord = { ...createTask(7), revision: "100", name: "initial", lastFinishedAt: "2026-03-06 10:00:00" };
    const updatedRow: TaskRecord = { ...createTask(7), revision: "101", name: "saved-during-reload", lastFinishedAt: "2026-03-06 10:00:00" };
    const staleReloadRow: TaskRecord = { ...createTask(7), revision: "100", name: "stale-reload", lastFinishedAt: "2026-03-06 10:00:00" };
    const reloadDeferred = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(reloadDeferred.promise);
    apiClientMock.updateTask.mockResolvedValueOnce(updatedRow);

    const { result, rerender, setTasks, markTasksMutated } = renderOperations({ tasks: [initial] });
    const pendingReload = result.current.reloadTaskById(7);

    await act(async () => {
      await result.current.updateTask(7, { name: "saved-during-reload", expectedRevision: "100" });
    });
    rerender({ currentTasks: [updatedRow] });
    expect(markTasksMutated).toHaveBeenCalledTimes(1);

    reloadDeferred.resolve(staleReloadRow);
    const reloadResult = await act(async () => pendingReload);
    expect(reloadResult).toBe(updatedRow);
    expect(markTasksMutated).toHaveBeenCalledTimes(1);
    expect(setTasks).toHaveBeenCalledTimes(1);
  });

  it("pauseTask refreshes task state in background when cancelRunning fails after pause", async () => {
    const loaded: TaskRecord = { ...createTask(7), enabled: true, revision: "100" };
    const pausedServer: TaskRecord = { ...createTask(7), enabled: false, revision: "101" };
    apiClientMock.pauseTask.mockRejectedValueOnce(new Error("cancel failed"));
    apiClientMock.getTask.mockResolvedValueOnce(pausedServer);

    const { result, setTasks, markTasksMutated } = renderOperations({ tasks: [loaded] });
    await expect(act(async () => {
      await result.current.pauseTask(7, true);
    })).rejects.toThrow("cancel failed");

    expect(apiClientMock.getTask).toHaveBeenCalledWith("token-1", 7);
    await waitFor(() => {
      expect(markTasksMutated).toHaveBeenCalledTimes(1);
      expect(setTasks).toHaveBeenCalled();
    });
    const afterPauseRefresh = setTasks.mock.calls.at(-1)?.[0]([loaded]) as TaskRecord[];
    expect(afterPauseRefresh[0]).toBe(pausedServer);
  });
});

describe("useTasksDomain causal start-order monotonicity", () => {
  beforeEach(() => {
    clearAuthTransitionBarrier();
    apiClientMock.getTask.mockReset();
    apiClientMock.getTasks.mockReset();
    apiClientMock.createTask.mockReset();
    apiClientMock.deleteTask.mockReset();
    apiClientMock.cancelTask.mockReset();
    apiClientMock.pauseTask.mockReset();
    apiClientMock.resumeTask.mockReset();
    apiClientMock.skipNextTask.mockReset();
  });

  function renderDomain(initialTasks: TaskRecord[], options?: { demo?: boolean; alerts?: AlertRecord[] }) {
    const authValue: AuthContextValue = {
      token: "token-1",
      username: "operator",
      role: "operator",
      userId: 2,
      totpEnabled: true,
      isAuthenticated: true,
      authTransitioning: false,
      beginTOTPActivation: vi.fn(() => 1),
      abortTOTPActivation: vi.fn(),
      completeTOTPActivation: vi.fn(() => false),
      login: vi.fn(),
      logout: vi.fn(),
      setTotpEnabled: vi.fn(),
      ensureStepUpProof: vi.fn(),
      clearStepUpProof: vi.fn(),
    };
    const taskVersionRef = { current: 0 };
    const markTasksMutated = vi.fn(() => {
      taskVersionRef.current += 1;
    });
    const rendered = renderHook(() => {
      const [tasks, setTasks] = useState(initialTasks);
      const [alerts, setAlerts] = useState<AlertRecord[]>(options?.alerts ?? []);
      const [warning, setWarning] = useState<string | null>(null);
      const domain = useTasksDomain({
        token: "token-1",
        demoModeEnabled: options?.demo ?? false,
        nodes: [],
        policies: [],
        tasks,
        setTasks,
        setAlerts,
        taskVersionRef,
        markTasksMutated,
        ensureDemoWriteAllowed: vi.fn(),
        handleWriteApiError: vi.fn((_action, err) => {
          if (options?.demo) {
            setWarning(err instanceof Error ? err.message : "write error");
            return;
          }
          throw err instanceof Error ? err : new Error("write error");
        }),
      });
      return { ...domain, alerts, warning };
    }, {
      wrapper: ({ children }: PropsWithChildren) => (
        <AuthContext.Provider value={authValue}>{children}</AuthContext.Provider>
      ),
    });
    return { ...rendered, markTasksMutated };
  }

  it("reports a rejected authenticated delete in demo mode without changing tasks or alerts", async () => {
    const task = createTask(7);
    const alert: AlertRecord = {
      id: "alert-7", nodeName: "node-1", nodeId: 1, taskId: 7, policyName: "daily",
      severity: "critical", status: "open", errorCode: "failure", message: "failed",
      triggeredAt: "2026-03-06 10:00:00", retryable: true,
    };
    apiClientMock.deleteTask.mockRejectedValueOnce(new Error("delete failed"));
    const { result, markTasksMutated } = renderDomain([task], { demo: true, alerts: [alert] });

    expect(await act(async () => result.current.deleteTask(7))).toBe(false);
    expect(apiClientMock.deleteTask).toHaveBeenCalledWith("token-1", 7);
    expect(result.current.warning).toBe("delete failed");
    expect(result.current.tasks).toEqual([task]);
    expect(result.current.alerts).toEqual([alert]);
    expect(markTasksMutated).not.toHaveBeenCalled();
  });

  it("authorizes inventory absence only after an accepted single-page read in the current session", async () => {
    const pending = createDeferred<TaskRecord[]>();
    apiClientMock.getTasks.mockReturnValueOnce(pending.promise).mockResolvedValueOnce([createTask(7)]);
    const { result, rerender, markTasksMutated } = renderDomain([]);
    expect(result.current.tasksInventoryComplete).toBe(false);
    let stale!: ReturnType<typeof result.current.refreshTasks>;
    act(() => { stale = result.current.refreshTasks(); });
    act(() => markTasksMutated());
    await act(async () => { pending.resolve([]); await stale; });
    expect(result.current.tasksInventoryComplete).toBe(false);
    await act(async () => result.current.refreshTasks());
    expect(result.current.tasksInventoryComplete).toBe(true);
    act(() => { bumpAuthSessionGeneration(); rerender(); });
    expect(result.current.tasksInventoryComplete).toBe(false);
  });

  it("bounds a stalled editor reload and ignores its eventual late result", async () => {
    vi.useFakeTimers();
    try {
      const initial = createTask(7);
      const stalled = createDeferred<TaskRecord>();
      apiClientMock.getTask.mockReturnValueOnce(stalled.promise);
      const { result } = renderDomain([initial]);
      const pending = result.current.reloadTaskById(7);
      await act(async () => { vi.advanceTimersByTime(10_000); });
      expect(await pending).toBeNull();
      await act(async () => { stalled.resolve({ ...initial, name: "late" }); await stalled.promise; });
      expect(result.current.tasks).toEqual([initial]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("preserves an inventory row seen before its delayed create response", async () => {
    const created = createDeferred<TaskRecord>();
    const rich = { ...createTask(7), name: "inventory", hasActiveRun: true, activeProgress: 0 };
    apiClientMock.createTask.mockReturnValueOnce(created.promise);
    apiClientMock.getTasks.mockResolvedValueOnce([rich]);
    const { result } = renderDomain([]);
    const pending = result.current.createTask({ name: "created", nodeId: 1 });
    await act(async () => result.current.refreshTasks());
    await act(async () => { created.resolve({ ...createTask(7), name: "partial" }); await pending; });
    expect(result.current.tasks).toEqual([rich]);
  });

  it("does not resurrect a created task removed after inventory observed it", async () => {
    const created = createDeferred<TaskRecord>();
    apiClientMock.createTask.mockReturnValueOnce(created.promise);
    apiClientMock.getTasks.mockResolvedValueOnce([createTask(7)]).mockResolvedValueOnce([]);
    const { result } = renderDomain([]);
    const pending = result.current.createTask({ name: "created", nodeId: 1 });
    await act(async () => result.current.refreshTasks());
    await act(async () => result.current.refreshTasks());
    await act(async () => { created.resolve(createTask(7)); await pending; });
    expect(result.current.tasks).toEqual([]);
  });

  it("keeps an active task coherent after accepted cancellation when detail is unavailable and refreshes inventory", async () => {
    const active = { ...createTask(7), status: "running" as const, hasActiveRun: true, activeProgress: 40, progress: 40 };
    const authoritative = { ...active, status: "canceled" as const, hasActiveRun: false, activeProgress: undefined, progress: 0 };
    const list = createDeferred<TaskRecord[]>();
    apiClientMock.cancelTask.mockResolvedValueOnce(undefined);
    apiClientMock.getTask.mockRejectedValueOnce(new Error("offline"));
    apiClientMock.getTasks.mockReturnValueOnce(list.promise);
    const { result } = renderDomain([active]);
    await act(async () => result.current.cancelTask(7));
    expect(result.current.tasks).toEqual([active]);
    expect(apiClientMock.getTasks).toHaveBeenCalledTimes(1);
    await act(async () => { list.resolve([authoritative]); await list.promise; });
    expect(result.current.tasks).toEqual([authoritative]);
  });

  it("prevents a delayed reloadTaskById started before a newer refreshTasks list load from overwriting row B with stale A", async () => {
    const initialRow: TaskRecord = { ...createTask(7), name: "initial", revision: "100" };
    const staleDetailA: TaskRecord = { ...createTask(7), name: "stale-A", revision: "101" };
    const newerListB: TaskRecord = { ...createTask(7), name: "newer-B", revision: "102" };
    const detailDeferred = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(detailDeferred.promise);
    apiClientMock.getTasks.mockResolvedValueOnce([newerListB]);

    const { result } = renderDomain([initialRow]);
    const pendingReload = result.current.reloadTaskById(7);

    await act(async () => {
      await result.current.refreshTasks();
    });
    expect(result.current.tasks[0]).toEqual(newerListB);

    detailDeferred.resolve(staleDetailA);
    const reloaded = await act(async () => pendingReload);
    expect(reloaded).toEqual(newerListB);
    expect(result.current.tasks[0]).toEqual(newerListB);
  });

  it("allows reloadTaskById started after an older refreshTasks list load to accept a backward server clock revision", async () => {
    const initialRow: TaskRecord = { ...createTask(7), name: "initial", revision: "150" };
    const list200: TaskRecord = { ...createTask(7), name: "list-200", revision: "200" };
    const backward100: TaskRecord = { ...createTask(7), name: "detail-100", revision: "100" };
    apiClientMock.getTasks.mockResolvedValueOnce([list200]);
    apiClientMock.getTask.mockResolvedValueOnce(backward100);

    const { result } = renderDomain([initialRow]);
    await act(async () => {
      await result.current.refreshTasks();
    });
    expect(result.current.tasks[0]).toEqual(list200);

    const reloaded = await act(async () => result.current.reloadTaskById(7));
    expect(reloaded).toEqual(backward100);
    expect(result.current.tasks[0]).toEqual(backward100);
  });

  it("does not let reloadTaskById invalidate a subsequent refreshTasks list snapshot with backward clock jump", async () => {
    const initial7: TaskRecord = { ...createTask(7), name: "initial-7", revision: "150" };
    const initial8: TaskRecord = { ...createTask(8), name: "initial-8", revision: "100" };
    const detail7_200: TaskRecord = { ...createTask(7), name: "detail-7-200", revision: "200" };
    const list7_100: TaskRecord = { ...createTask(7), name: "list-7-100", revision: "100" };
    const list8_50: TaskRecord = { ...createTask(8), name: "list-8-50", revision: "50" };

    const detailDeferred = createDeferred<TaskRecord>();
    const listDeferred = createDeferred<TaskRecord[]>();
    apiClientMock.getTask.mockReturnValueOnce(detailDeferred.promise);
    apiClientMock.getTasks.mockReturnValueOnce(listDeferred.promise);

    const { result } = renderDomain([initial7, initial8]);
    let pendingReload!: ReturnType<typeof result.current.reloadTaskById>;
    let pendingRefresh!: ReturnType<typeof result.current.refreshTasks>;
    act(() => {
      pendingReload = result.current.reloadTaskById(7);
      pendingRefresh = result.current.refreshTasks();
    });

    detailDeferred.resolve(detail7_200);
    await act(async () => {
      await pendingReload;
    });
    expect(result.current.tasks[0]).toEqual(detail7_200);

    listDeferred.resolve([list7_100, list8_50]);
    await act(async () => {
      await pendingRefresh;
    });
    expect(result.current.tasks).toEqual([list7_100, list8_50]);
  });

  it("fences list omissions so a delayed reloadTaskById returns null and never resurrects an omitted task", async () => {
    const initial7: TaskRecord = { ...createTask(7), name: "initial-7", revision: "100" };
    const initial8: TaskRecord = { ...createTask(8), name: "initial-8", revision: "100" };
    const staleDetail7: TaskRecord = { ...createTask(7), name: "stale-7", revision: "101" };

    const detailDeferred = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(detailDeferred.promise);
    apiClientMock.getTasks.mockResolvedValueOnce([initial8]);

    const { result } = renderDomain([initial7, initial8]);
    const pendingReload = result.current.reloadTaskById(7);

    await act(async () => {
      await result.current.refreshTasks();
    });
    expect(result.current.tasks).toEqual([initial8]);

    detailDeferred.resolve(staleDetail7);
    const reloaded = await act(async () => pendingReload);
    expect(reloaded).toBeNull();
    expect(result.current.tasks).toEqual([initial8]);
  });

  it("does not falsely fence an active task omitted by a multi-page offset pagination shift", async () => {
    const initialTasks = Array.from({ length: 101 }, (_, index) => ({
      ...createTask(index + 1),
      name: `task-${index + 1}`,
      revision: "100",
    }));
    const active101: TaskRecord = { ...createTask(101), name: "active-101", revision: "105" };
    const page1Raw = Array.from({ length: 100 }, (_, index) => ({
      id: index + 1,
      name: `task-${index + 1}`,
      status: "success",
      revision: "100",
      node_id: 1,
      policy_id: 1,
    }));
    const fetchMock = vi.fn()
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        headers: { get: () => null },
        text: async () => JSON.stringify({
          code: 0,
          message: "ok",
          data: page1Raw,
          total: 101,
          page: 1,
          page_size: 100,
        }),
      } as unknown as Response)
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        headers: { get: () => null },
        text: async () => JSON.stringify({
          code: 0,
          message: "ok",
          data: [],
          total: 100,
          page: 2,
          page_size: 100,
        }),
      } as unknown as Response);
    vi.stubGlobal("fetch", fetchMock);

    try {
      const realApi = createTasksApi();
      const detailDeferred = createDeferred<TaskRecord>();
      apiClientMock.getTask.mockReturnValueOnce(detailDeferred.promise);
      apiClientMock.getTasks.mockImplementationOnce(() => realApi.getTasks("token-1"));

      const { result } = renderDomain(initialTasks);
      const pendingReload = result.current.reloadTaskById(101);

      await act(async () => {
        await result.current.refreshTasks();
      });
      expect(result.current.tasks).toHaveLength(100);
      expect(result.current.tasksInventoryComplete).toBe(false);

      detailDeferred.resolve(active101);
      const reloaded = await act(async () => pendingReload);
      expect(reloaded).toEqual(active101);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("refreshTask uses causal ordering without calling markTasksMutated so concurrent refreshTasks keeps newer task7 and applies task8", async () => {
    const initial7: TaskRecord = { ...createTask(7), name: "initial-7", revision: "100" };
    const initial8: TaskRecord = { ...createTask(8), name: "initial-8", revision: "50" };
    const refreshed7: TaskRecord = { ...createTask(7), name: "refreshed-7", revision: "105" };
    const list7_100: TaskRecord = { ...createTask(7), name: "list-7-100", revision: "100" };
    const list8_60: TaskRecord = { ...createTask(8), name: "list-8-60", revision: "60" };

    const listDeferred = createDeferred<TaskRecord[]>();
    apiClientMock.getTasks.mockReturnValueOnce(listDeferred.promise);
    apiClientMock.getTask.mockResolvedValueOnce(refreshed7);

    const { result, markTasksMutated } = renderDomain([initial7, initial8]);
    let pendingRefresh!: ReturnType<typeof result.current.refreshTasks>;
    act(() => {
      pendingRefresh = result.current.refreshTasks();
    });

    await act(async () => {
      await result.current.refreshTask(7);
    });
    expect(markTasksMutated).not.toHaveBeenCalled();
    expect(result.current.tasks[0]).toEqual(refreshed7);

    listDeferred.resolve([list7_100, list8_60]);
    await act(async () => {
      await pendingRefresh;
    });
    expect(result.current.tasks).toEqual([refreshed7, list8_60]);
  });

  it("returns confirmed row when single-page refreshTasks includes task 1 before a two-page offset shift drops it", async () => {
    const initial1: TaskRecord = { ...createTask(1), name: "task-1", revision: "100" };
    const singlePage1_150: TaskRecord = { ...createTask(1), name: "task-1-confirmed", revision: "150" };
    const staleDetail1_100: TaskRecord = { ...createTask(1), name: "task-1-stale", revision: "100" };
    const twoPageRaw = Array.from({ length: 100 }, (_, index) => ({
      id: index + 2,
      name: `task-${index + 2}`,
      status: "success",
      revision: "100",
      node_id: 1,
      policy_id: 1,
    }));
    const fetchMock = vi.fn()
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        headers: { get: () => null },
        text: async () => JSON.stringify({
          code: 0,
          message: "ok",
          data: twoPageRaw,
          total: 102,
          page: 1,
          page_size: 100,
        }),
      } as unknown as Response)
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        headers: { get: () => null },
        text: async () => JSON.stringify({
          code: 0,
          message: "ok",
          data: [],
          total: 101,
          page: 2,
          page_size: 100,
        }),
      } as unknown as Response);
    vi.stubGlobal("fetch", fetchMock);

    try {
      const realApi = createTasksApi();
      const detailDeferred = createDeferred<TaskRecord>();
      apiClientMock.getTask.mockReturnValueOnce(detailDeferred.promise);
      apiClientMock.getTasks
        .mockResolvedValueOnce([singlePage1_150])
        .mockImplementationOnce(() => realApi.getTasks("token-1"));

      const { result } = renderDomain([initial1]);
      let pendingReload!: ReturnType<typeof result.current.reloadTaskById>;
      act(() => {
        pendingReload = result.current.reloadTaskById(1);
      });

      await act(async () => {
        await result.current.refreshTasks();
      });
      expect(result.current.tasks).toEqual([singlePage1_150]);
      expect(result.current.tasksInventoryComplete).toBe(true);

      await act(async () => {
        await result.current.refreshTasks();
      });
      expect(result.current.tasks).toHaveLength(100);
      expect(result.current.tasksInventoryComplete).toBe(false);

      detailDeferred.resolve(staleDetail1_100);
      const reloaded = await act(async () => pendingReload);
      expect(reloaded).toEqual(singlePage1_150);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("does not resurrect an archived detail-only task read via refreshTask during single-page refreshTasks", async () => {
    const task8: TaskRecord = { ...createTask(8), name: "task-8", revision: "100" };
    const archivedTask7: TaskRecord = { ...createTask(7), name: "archived-7", revision: "105" };
    const staleDetail7: TaskRecord = { ...createTask(7), name: "stale-7", revision: "105" };

    const listDeferred = createDeferred<TaskRecord[]>();
    const secondDetailDeferred = createDeferred<TaskRecord>();
    apiClientMock.getTasks
      .mockReturnValueOnce(listDeferred.promise)
      .mockResolvedValueOnce([task8]);
    apiClientMock.getTask
      .mockResolvedValueOnce(archivedTask7)
      .mockReturnValueOnce(secondDetailDeferred.promise);

    const { result } = renderDomain([task8]);
    let pendingRefresh!: ReturnType<typeof result.current.refreshTasks>;
    act(() => {
      pendingRefresh = result.current.refreshTasks();
    });

    await act(async () => {
      await result.current.refreshTask(7);
    });
    expect(result.current.tasks).toEqual([task8]);

    listDeferred.resolve([task8]);
    await act(async () => {
      await pendingRefresh;
    });
    expect(result.current.tasks).toEqual([task8]);

    let pendingReload!: ReturnType<typeof result.current.reloadTaskById>;
    act(() => {
      pendingReload = result.current.reloadTaskById(7);
    });

    await act(async () => {
      await result.current.refreshTasks();
    });
    expect(result.current.tasks).toEqual([task8]);

    secondDetailDeferred.resolve(staleDetail7);
    const reloaded = await act(async () => pendingReload);
    expect(reloaded).toBeNull();
    expect(result.current.tasks).toEqual([task8]);
  });

  it("fences delayed reloadTaskById after explicit deleteTask", async () => {
    const initial7: TaskRecord = { ...createTask(7), name: "task-7", revision: "100" };
    const initial8: TaskRecord = { ...createTask(8), name: "task-8", revision: "100" };
    const staleDetail7: TaskRecord = { ...createTask(7), name: "stale-7", revision: "101" };

    const detailDeferred = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(detailDeferred.promise);
    apiClientMock.deleteTask.mockResolvedValueOnce(undefined);

    const { result } = renderDomain([initial7, initial8]);
    let pendingReload!: ReturnType<typeof result.current.reloadTaskById>;
    act(() => {
      pendingReload = result.current.reloadTaskById(7);
    });

    expect(await act(async () => result.current.deleteTask(7))).toBe(true);
    expect(result.current.tasks).toEqual([initial8]);

    detailDeferred.resolve(staleDetail7);
    const reloaded = await act(async () => pendingReload);
    expect(reloaded).toBeNull();
    expect(result.current.tasks).toEqual([initial8]);
  });

  it.each(["pauseTask", "resumeTask", "skipNextTask"] as const)("accepts %s readback after a backward revision", async (action) => {
    const initial = { ...createTask(7), revision: "200" };
    const latest = { ...initial, revision: "100", enabled: action === "resumeTask", skipNext: true };
    apiClientMock[action].mockResolvedValueOnce(undefined);
    apiClientMock.getTask.mockResolvedValueOnce(latest);
    const { result } = renderDomain([initial]);
    await act(async () => result.current[action](7));
    expect(result.current.tasks).toEqual([latest]);
  });

  it("does not let an older write readback overwrite a later task read", async () => {
    const initial = { ...createTask(7), revision: "200" };
    const delayed = createDeferred<TaskRecord>();
    const newer = { ...initial, revision: "90", enabled: true };
    apiClientMock.pauseTask.mockResolvedValueOnce(undefined);
    apiClientMock.getTask.mockReturnValueOnce(delayed.promise).mockResolvedValueOnce(newer);
    const { result } = renderDomain([initial]);
    let pause!: Promise<void>;
    await act(async () => { pause = result.current.pauseTask(7); await Promise.resolve(); });
    await act(async () => result.current.reloadTaskById(7));
    await act(async () => { delayed.resolve({ ...initial, revision: "100", enabled: false }); await pause; });
    expect(result.current.tasks).toEqual([newer]);
  });

  it("returns archived detail to the editor and fences older inventory and detail reads", async () => {
    const initial = { ...createTask(7), revision: "200" };
    const archived = { ...initial, revision: "100", archived: true };
    const list = createDeferred<TaskRecord[]>();
    const stale = createDeferred<TaskRecord>();
    apiClientMock.getTasks.mockReturnValueOnce(list.promise);
    apiClientMock.getTask.mockReturnValueOnce(stale.promise).mockResolvedValueOnce(archived);
    const { result } = renderDomain([initial]);
    let oldList!: Promise<void>;
    let oldDetail!: Promise<TaskRecord | null>;
    act(() => { oldList = result.current.refreshTasks(); oldDetail = result.current.reloadTaskById(7); });
    expect(await act(async () => result.current.reloadTaskById(7))).toEqual(archived);
    expect(result.current.tasks).toEqual([]);
    await act(async () => { stale.resolve(initial); list.resolve([initial]); await oldList; });
    expect(await oldDetail).toBeNull();
    expect(result.current.tasks).toEqual([]);
  });

  it("fences a detail read when a sibling removes the task", async () => {
    const initial = createTask(7);
    const delayed = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(delayed.promise);
    const { result } = renderDomain([initial]);
    const pending = result.current.reloadTaskById(7);
    act(() => result.current.setTasksFromSibling((rows) => rows.filter((row) => row.id !== 7)));
    await act(async () => { delayed.resolve(initial); });
    expect(await pending).toBeNull();
    expect(result.current.tasks).toEqual([]);
  });

  it("ignores a readback after unmount and refuses new work from its retired callback", async () => {
    const initial = createTask(7);
    const delayed = createDeferred<TaskRecord>();
    apiClientMock.getTask.mockReturnValueOnce(delayed.promise);
    const { result, unmount, markTasksMutated } = renderDomain([initial]);
    const reload = result.current.reloadTaskById;
    const pending = reload(7);
    unmount();
    delayed.resolve({ ...initial, name: "late" });
    expect(await pending).toBeNull();
    expect(await reload(7)).toBeNull();
    expect(apiClientMock.getTask).toHaveBeenCalledTimes(1);
    expect(markTasksMutated).not.toHaveBeenCalled();
  });

  it("ignores a write readback when the authentication generation changes", async () => {
    const initial = createTask(7);
    const delayed = createDeferred<TaskRecord>();
    apiClientMock.resumeTask.mockResolvedValueOnce(undefined);
    apiClientMock.getTask.mockReturnValueOnce(delayed.promise);
    const { result } = renderDomain([initial]);
    let pending!: Promise<void>;
    await act(async () => { pending = result.current.resumeTask(7); await Promise.resolve(); });
    bumpAuthSessionGeneration();
    await act(async () => { delayed.resolve({ ...initial, enabled: false }); await pending; });
    expect(result.current.tasks).toEqual([initial]);
  });
});
