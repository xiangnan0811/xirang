import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AlertRecord, NewTaskInput, NodeRecord, OverviewTrafficSeries, TaskRecord } from "@/types/domain";
import { ApiError, beginAuthTransitionBarrier, bumpAuthSessionGeneration, clearAuthTransitionBarrier } from "@/lib/api/core";
import { AuthProvider } from "@/context/auth-context";
import { useConsoleData } from "./use-console-data";
import { useRefreshInterval } from "./use-user-preferences";

function ConsoleAuth({ children }: { children: ReactNode }) {
  return <AuthProvider>{children}</AuthProvider>;
}

const { apiClientMock, useStepUpActionMock } = vi.hoisted(() => {
  const stepUpHookMock = vi.fn((stepUpAction?: unknown, options?: unknown) => async <T,>(action: (proof?: string) => Promise<T>) => {
    stepUpHookMock.lastAction = stepUpAction;
    stepUpHookMock.lastOptions = options;
    return action();
  }) as ReturnType<typeof vi.fn> & { lastAction?: unknown; lastOptions?: unknown };

  return {
    useStepUpActionMock: stepUpHookMock,
    apiClientMock: {
      getNodes: vi.fn(),
      getPolicies: vi.fn(),
      getTasks: vi.fn(),
      getAlerts: vi.fn(),
      getSSHKeys: vi.fn(),
      getIntegrations: vi.fn(),
      getOverviewSummary: vi.fn(),
      getOverviewTraffic: vi.fn(),
      createNode: vi.fn(),
      updateNode: vi.fn(),
      deleteNode: vi.fn(),
      deleteNodes: vi.fn(),
      testNodeConnection: vi.fn(),
      createSSHKey: vi.fn(),
      updateSSHKey: vi.fn(),
      deleteSSHKey: vi.fn(),
      createTask: vi.fn(),
      updateTask: vi.fn(),
      deleteTask: vi.fn(),
      triggerTask: vi.fn(),
      triggerTaskBackup: vi.fn(),
      cancelTask: vi.fn(),
      retryTask: vi.fn(),
      getTask: vi.fn(),
      requestTaskManualTriggerCredentialGrant: vi.fn(),
      getTaskLogs: vi.fn(),
      createPolicy: vi.fn(),
      updatePolicy: vi.fn(),
      deletePolicy: vi.fn(),
      togglePolicy: vi.fn(),
      updatePolicySchedule: vi.fn(),
      addIntegration: vi.fn(),
      removeIntegration: vi.fn(),
      toggleIntegration: vi.fn(),
      updateIntegration: vi.fn(),
      patchIntegration: vi.fn(),
      retryAlert: vi.fn(),
      acknowledgeAlert: vi.fn(),
      resolveAlert: vi.fn(),
      getAlertDeliveries: vi.fn(),
      getAlertDeliveryStats: vi.fn(),
      retryAlertDelivery: vi.fn(),
      retryFailedAlertDeliveries: vi.fn(),
      testIntegration: vi.fn(),
    },
  };
});

type Deferred<T> = {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (error: unknown) => void;
};

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

vi.mock("@/lib/api/client", () => ({
  apiClient: apiClientMock,
  ApiError: class ApiError extends Error {
    detail?: unknown;
    status: number;

    constructor(status: number, message: string, detail?: unknown) {
      super(message);
      this.name = "ApiError";
      this.status = status;
      this.detail = detail;
    }
  },
}));

vi.mock("@/hooks/use-step-up-action", () => ({
  useStepUpAction: useStepUpActionMock,
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    warning: vi.fn(),
    success: vi.fn(),
    error: vi.fn(),
  },
}));


function createNode(id: number, name: string): NodeRecord {
  return {
    id,
    name,
    host: `${name}.example.com`,
    address: `10.0.0.${id}`,
    ip: `10.0.0.${id}`,
    port: 22,
    username: "root",
    authType: "key",
    keyId: "key-1",
    basePath: "/",
    tags: ["prod"],
    status: "offline",
    lastSeenAt: "-",
    lastBackupAt: "-",
    connectionLatencyMs: undefined,
  };
}

function createTask(id: number, status: TaskRecord["status"], progress: number): TaskRecord {
  return {
    id,
    name: `task-${id}`,
    policyName: "每日备份",
    policyId: 1,
    nodeName: "node-1",
    nodeId: 1,
    status,
    progress,
    startedAt: "2026-03-06 10:00:00",
    nextRunAt: undefined,
    errorCode: undefined,
    lastError: undefined,
    retryCount: 0,
    command: undefined,
    rsyncSource: "/data/src",
    rsyncTarget: "/data/dst",
    executorType: "rsync",
    cronSpec: undefined,
    updatedAt: "2026-03-06 10:00:00",
    speedMbps: 120,
    enabled: true,
  };
}

function createAlert(id: string, taskId: number, status: AlertRecord["status"]): AlertRecord {
  return {
    id,
    nodeName: "node-1",
    nodeId: 1,
    taskId,
    policyName: "每日备份",
    severity: "critical",
    status,
    errorCode: "TASK_FAILED",
    message: "task failed",
    triggeredAt: "2026-03-06 10:00:00",
    retryable: status !== "resolved",
  };
}

function createTaskInput(id: number): NewTaskInput {
  return {
    name: `task-${id}`,
    nodeId: 1,
    executorType: "rsync",
    rsyncSource: "/data/src",
    rsyncTarget: "/data/dst",
  };
}

function createTrafficSeries(window: OverviewTrafficSeries["window"] = "1h"): OverviewTrafficSeries {
  return {
    window,
    bucketMinutes: window === "1h" ? 5 : window === "24h" ? 30 : 180,
    hasRealSamples: true,
    generatedAt: "2026-03-08T00:30:00Z",
    points: [
      {
        timestamp: "2026-03-08T00:00:00Z",
        timestampMs: 1741392000000,
        label: "00:00",
        throughputMbps: 128,
        sampleCount: 2,
        activeTaskCount: 1,
        startedCount: 0,
        failedCount: 0,
      }
    ]
  };
}

describe("useConsoleData", () => {
  afterEach(() => {
    clearAuthTransitionBarrier();
  });
  beforeEach(() => {
    sessionStorage.setItem("xirang-auth-token", "token-1");
    sessionStorage.setItem("xirang-username", "alice");
    sessionStorage.setItem("xirang-role", "admin");
    sessionStorage.setItem("xirang-user-id", "1");
    sessionStorage.setItem("xirang-totp-enabled", "true");
    vi.clearAllMocks();
    for (const fn of Object.values(apiClientMock)) {
      if (typeof fn === "function" && "mockReset" in fn) {
        fn.mockReset();
      }
    }
    useStepUpActionMock.lastAction = undefined;
    useStepUpActionMock.lastOptions = undefined;
    apiClientMock.getPolicies.mockResolvedValue([]);
    apiClientMock.getTasks.mockResolvedValue([]);
    apiClientMock.getAlerts.mockResolvedValue([]);
    apiClientMock.getSSHKeys.mockResolvedValue([]);
    apiClientMock.getIntegrations.mockResolvedValue([]);
    apiClientMock.getOverviewSummary.mockResolvedValue({
      activePolicies: 0,
    });
    apiClientMock.getOverviewTraffic.mockResolvedValue(createTrafficSeries());
  });

  it("starts a fresh ordered task inventory after a policy write while an older refresh is pending", async () => {
    const oldList = createDeferred<TaskRecord[]>();
    const newList = createDeferred<TaskRecord[]>();
    const oldRow = createTask(1, "success", 100);
    const newRow = createTask(2, "pending", 0);
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getTasks.mockReturnValueOnce(oldList.promise).mockReturnValueOnce(newList.promise);
    apiClientMock.createPolicy.mockResolvedValue({ id: 5, name: "policy", cron: "0 2 * * *" });
    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    let oldRefresh!: Promise<void>;
    act(() => { oldRefresh = result.current.refreshTasks(); });
    await act(async () => result.current.createPolicy({
      name: "policy", sourcePath: "/src", cron: "0 2 * * *", criticalThreshold: 1,
      enabled: true, nodeIds: [1], verifyEnabled: false, verifySampleRate: 0,
    }));
    expect(apiClientMock.getTasks).toHaveBeenCalledTimes(2);
    expect(apiClientMock.getTasks.mock.calls[0][1]?.signal.aborted).toBe(true);
    await act(async () => { newList.resolve([newRow]); await Promise.resolve(); });
    await act(async () => { oldList.resolve([oldRow]); await oldRefresh; });
    expect(result.current.tasks).toEqual([newRow]);
  });

  it("不会让旧的节点加载结果覆盖刚新增的节点", async () => {
    const staleNodes = [createNode(1, "node-old")];
    const createdNode = createNode(2, "node-new");
    const pendingNodes = createDeferred<NodeRecord[]>();

    apiClientMock.getNodes.mockReturnValueOnce(pendingNodes.promise);
    apiClientMock.createNode.mockResolvedValue(createdNode);

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

    await act(async () => {
      const saved = await result.current.createNode({
        name: createdNode.name,
        host: createdNode.host,
        username: createdNode.username,
        port: createdNode.port,
        authType: "key",
        keyId: createdNode.keyId,
        tags: createdNode.tags.join(","),
        basePath: createdNode.basePath,
      });

      // The fixture predates config revisions, so the committed result carries only the node id.
      expect(saved).toEqual({ id: createdNode.id });
    });

    expect(result.current.nodes.map((node) => node.id)).toContain(createdNode.id);

    await act(async () => {
      pendingNodes.resolve(staleNodes);
    });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    expect(result.current.nodes.map((node) => node.id)).toContain(createdNode.id);
    expect(result.current.nodes.find((node) => node.id === createdNode.id)?.name).toBe(createdNode.name);
  });

  it("refreshTask 会拉取并覆盖最新任务状态", async () => {
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getTasks.mockResolvedValue([createTask(101, "running", 18)]);
    apiClientMock.getTask.mockResolvedValue(createTask(101, "success", 100));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    // 按需加载任务列表（D9 lazy load）
    await act(async () => {
      await result.current.refreshTasks();
    });

    await waitFor(() => {
      expect(result.current.tasks).toHaveLength(1);
    });

    await act(async () => {
      await result.current.refreshTask(101);
    });

    expect(result.current.tasks[0]?.status).toBe("success");
    expect(result.current.tasks[0]?.progress).toBe(100);
  });

  it("不会让旧的任务加载结果覆盖 refreshTask 更新后的终态", async () => {
    const pendingTasks = createDeferred<TaskRecord[]>();
    const createdTask = createTask(101, "pending", 0);

    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getTasks.mockReturnValueOnce(pendingTasks.promise);
    apiClientMock.createTask.mockResolvedValue(createdTask);
    apiClientMock.getTask.mockResolvedValue(createTask(101, "success", 100));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

    await act(async () => {
      await result.current.createTask(createTaskInput(101));
    });
    await act(async () => {
      await result.current.refreshTask(101);
    });

    expect(result.current.tasks[0]?.status).toBe("success");

    await act(async () => {
      pendingTasks.resolve([createTask(101, "running", 18)]);
    });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    expect(result.current.tasks[0]?.status).toBe("success");
    expect(result.current.tasks[0]?.progress).toBe(100);
  });

  it("不会让旧的任务加载结果覆盖 triggerTask 更新后的本地状态", async () => {
    const pendingTasks = createDeferred<TaskRecord[]>();
    const createdTask = createTask(202, "pending", 0);

    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getTasks.mockReturnValueOnce(pendingTasks.promise);
    apiClientMock.createTask.mockResolvedValue(createdTask);
    apiClientMock.triggerTaskBackup.mockResolvedValue({ runId: 1 });
    apiClientMock.getTask.mockResolvedValue(createTask(202, "running", 12));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

    await act(async () => {
      await result.current.createTask(createTaskInput(202));
    });
    await act(async () => {
      await result.current.triggerTask(202);
    });

    // The ordinary backup attempt never enters the protected step-up wrapper.
    expect(useStepUpActionMock.lastAction).toBeUndefined();
    expect(apiClientMock.triggerTaskBackup).toHaveBeenCalledWith("token-1", 202);
    expect(apiClientMock.requestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.triggerTask).not.toHaveBeenCalled();
    expect(result.current.tasks[0]?.status).toBe("running");

    await act(async () => {
      pendingTasks.resolve([createTask(202, "pending", 0)]);
    });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    expect(result.current.tasks[0]?.status).toBe("running");
  });

  it("demo 模式下 updateTask 只应用提交字段且不从策略回填", async () => {
    vi.stubEnv("VITE_ENABLE_DEMO_MODE", "true");

    const { result } = renderHook(() => useConsoleData(null), { wrapper: ConsoleAuth });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    expect(result.current.nodes.length).toBeGreaterThan(1);
    expect(result.current.policies.length).toBeGreaterThan(0);
    expect(result.current.tasks.length).toBeGreaterThan(0);

    const task = result.current.tasks[0]!;
    const targetNode = result.current.nodes[1]!;
    const targetPolicy = result.current.policies[0]!;
    const originalSource = task.rsyncSource;
    const originalTarget = task.rsyncTarget;
    const originalCron = task.cronSpec;

    await act(async () => {
      await result.current.updateTask(task.id, {
        expectedRevision: task.revision ?? "1",
        name: "重新命名后的任务",
        nodeId: targetNode.id,
        policyId: targetPolicy.id,
        executorType: "rsync",
      });
    });

    const updatedTask = result.current.tasks.find((item) => item.id === task.id);
    expect(updatedTask).toMatchObject({
      id: task.id,
      name: "重新命名后的任务",
      nodeId: targetNode.id,
      nodeName: targetNode.name,
      policyId: targetPolicy.id,
      policyName: targetPolicy.name,
    });
    expect(updatedTask?.rsyncSource).toBe(originalSource);
    expect(updatedTask?.rsyncTarget).toBe(originalTarget);
    expect(updatedTask?.cronSpec).toBe(originalCron);
    expect(updatedTask?.rsyncSource).not.toBe(targetPolicy.sourcePath);
    expect(updatedTask?.cronSpec).not.toBe(targetPolicy.cron);

    vi.unstubAllEnvs();
  });

  it("启用 demo 时，已登录用户单删和批删节点遇到 409 仍会收到具体阻断原因", async () => {
    vi.stubEnv("VITE_ENABLE_DEMO_MODE", "true");
    try {
      const message = "节点 node-prod-1 仍有关联恢复点 point-123，无法删除";
      const conflict = new ApiError(409, message, { code: 409, message });
      apiClientMock.deleteNode.mockRejectedValueOnce(conflict);
      apiClientMock.deleteNodes.mockRejectedValueOnce(conflict);
      const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

      await act(async () => {
        await expect(result.current.deleteNode(1)).rejects.toThrow(message);
        await expect(result.current.deleteNodes([1, 2])).rejects.toThrow(message);
      });
    } finally {
      vi.unstubAllEnvs();
    }
  });

  it("demo 模式下带 token 且 API 更新失败时，updateTask 会抛错", async () => {
    vi.stubEnv("VITE_ENABLE_DEMO_MODE", "true");
    apiClientMock.updateTask.mockRejectedValueOnce(new Error("boom"));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    await act(async () => {
      await expect(
        result.current.updateTask(101, {
          expectedRevision: "1",
          name: "task-101",
          nodeId: 1,
          executorType: "rsync",
        })
      ).rejects.toThrow("更新任务失败");
    });

    vi.unstubAllEnvs();
  });

  it("会用服务端概览摘要覆盖 activePolicies", async () => {
    apiClientMock.getPolicies.mockResolvedValue([]);
    apiClientMock.getOverviewSummary.mockResolvedValue({
      activePolicies: 4,
    });

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    expect(result.current.overview.activePolicies).toBe(4);
  });

  it("摘要失败且策略列表未加载时 activePolicies 返回 null 而非 0，加载后回退到真实数量", async () => {
    apiClientMock.getOverviewSummary.mockRejectedValueOnce(new Error("overview down"));
    apiClientMock.getPolicies.mockResolvedValueOnce([]);

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    expect(result.current.policiesLoaded).toBe(false);
    expect(result.current.overview.activePolicies).toBeNull();

    await act(async () => {
      await result.current.refreshPolicies();
    });

    expect(result.current.policiesLoaded).toBe(true);
    expect(result.current.overview.activePolicies).toBe(0);
  });

  it("publishes partial data and retries only missing reads without resetting other pages", async () => {
    apiClientMock.getAlerts.mockRejectedValueOnce(new ApiError(403, "private"));
    apiClientMock.getOverviewSummary.mockResolvedValueOnce({ activePolicies: 4 });
    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.readErrors).toEqual({ failedAlerts: "readDenied" });
    expect(result.current.lastSyncedAt).toBe("");
    expect(result.current.overview.activePolicies).toBe(4);
    apiClientMock.getAlerts.mockResolvedValueOnce([createAlert("new", 1, "open")]);
    act(() => result.current.retryReads());
    await waitFor(() => expect(result.current.readErrors).toEqual({}));
    expect(result.current.alerts[0].id).toBe("new");
    expect(result.current.refreshVersion).toBe(0);
    expect(apiClientMock.getOverviewSummary).toHaveBeenCalledTimes(1);
  });

  it("invalidates failed snapshots while another read is pending and clears errors on identity change", async () => {
    apiClientMock.getOverviewSummary.mockResolvedValueOnce({ activePolicies: 8 });
    apiClientMock.getAlerts.mockResolvedValueOnce([createAlert("old", 1, "open")]);
    const pending = createDeferred<AlertRecord[]>();
    const { result, rerender } = renderHook((token: string) => useConsoleData(token), { initialProps: "token-1", wrapper: ConsoleAuth });
    await waitFor(() => expect(result.current.overview.activePolicies).toBe(8));
    apiClientMock.getOverviewSummary.mockRejectedValueOnce(new Error("down"));
    apiClientMock.getAlerts.mockReturnValueOnce(pending.promise);
    act(() => result.current.refresh());
    await waitFor(() => expect(result.current.readErrors.failedOverview).toBe("readFailed"));
    expect(result.current.overview.activePolicies).toBeNull();
    expect(result.current.loading).toBe(true);
    apiClientMock.getOverviewSummary.mockResolvedValueOnce({ activePolicies: 9 });
    act(() => result.current.retryReads());
    await waitFor(() => expect(result.current.overview.activePolicies).toBe(9));
    expect(result.current.loading).toBe(true);
    expect(result.current.readErrors).toEqual({});
    expect(apiClientMock.getAlerts).toHaveBeenCalledTimes(2);
    await act(async () => pending.reject(new Error("down")));
    expect(result.current.alerts).toEqual([]);
    expect(result.current.readErrors.failedAlerts).toBe("readFailed");
    rerender("token-2");
    expect(result.current.readErrors).toEqual({});
    expect(result.current.lastSyncedAt).toBe("");
    await waitFor(() => expect(result.current.loading).toBe(false));
  });

  it("retries a later failure while the first retry is still pending", async () => {
    const firstRetry = createDeferred<AlertRecord[]>();
    const slowOverview = createDeferred<{ activePolicies: number }>();
    apiClientMock.getAlerts.mockRejectedValueOnce(new Error("offline")).mockReturnValueOnce(firstRetry.promise);
    apiClientMock.getOverviewSummary.mockReturnValueOnce(slowOverview.promise).mockResolvedValueOnce({ activePolicies: 5 });
    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => expect(result.current.readErrors.failedAlerts).toBe("readFailed"));
    act(() => result.current.retryReads());
    await act(async () => slowOverview.reject(new Error("timeout")));
    expect(result.current.retryingReads).toBe(false);
    act(() => result.current.retryReads());
    await waitFor(() => expect(result.current.overview.activePolicies).toBe(5));
    expect(apiClientMock.getAlerts).toHaveBeenCalledTimes(2);
    await act(async () => firstRetry.resolve([createAlert("recovered", 1, "open")]));
    expect(result.current.alerts[0].id).toBe("recovered");
    expect(result.current.readErrors).toEqual({});
  });

  it("refresh 会推进 refreshVersion", async () => {
    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    const before = result.current.refreshVersion;
    await act(async () => {
      result.current.refresh();
    });

    expect(result.current.refreshVersion).toBeGreaterThan(before);
  });

  it("demo 模式且无 token 时会返回 mock 数据与 mock 趋势", async () => {
    vi.stubEnv("VITE_ENABLE_DEMO_MODE", "true");

    const { result } = renderHook(() => useConsoleData(null), { wrapper: ConsoleAuth });

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    expect(result.current.warning).toBeNull();
    expect(result.current.nodes.length).toBeGreaterThan(0);
    expect(result.current.tasks.length).toBeGreaterThan(0);
    expect(result.current.overview.activePolicies).toBeGreaterThan(0);
    expect(result.current.policies.find((policy) => policy.id === 1)?.latestDrill?.status).toBe("success");
    expect(result.current.policies.find((policy) => policy.id === 11)?.latestDrill?.status).toBe("failed");

    const traffic = await result.current.fetchOverviewTraffic("24h");
    expect(traffic.window).toBe("24h");
    expect(traffic.points.length).toBeGreaterThan(0);

    const timeline = await result.current.fetchHealthIncidentTimeline({ windowHours: 72 });
    expect(timeline.groups[0]?.likelyCause).toContain("演示故障");

    const logs = await result.current.fetchTaskLogs(3014);
    expect(logs.some((log) => log.message.includes("XR-AUTH-011"))).toBe(true);

    vi.unstubAllEnvs();
  });

  it("updateNode 使用 {node, warning} 更新列表并展示 warning", async () => {
    const existing = createNode(1, "node-old");
    apiClientMock.getNodes.mockResolvedValue([existing]);
    apiClientMock.updateNode.mockResolvedValue({
      node: { ...existing, name: "node-updated", host: "updated.example.com" },
      warning: "备份目录标识已更改",
    });

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });
    await act(async () => {
      await result.current.refreshNodes();
    });
    expect(result.current.nodes[0]?.name).toBe("node-old");

    await act(async () => {
      await result.current.updateNode(1, {
        name: "node-updated",
        host: "updated.example.com",
        username: existing.username,
        port: existing.port,
        authType: "key",
        keyId: existing.keyId,
        tags: existing.tags.join(","),
        basePath: existing.basePath,
      });
    });

    expect(result.current.nodes).toHaveLength(1);
    expect(result.current.nodes[0]?.id).toBe(1);
    expect(result.current.nodes[0]?.name).toBe("node-updated");
    expect(result.current.nodes[0]?.host).toBe("updated.example.com");
    expect(result.current.warning).toBe("备份目录标识已更改");
  });

  it("任务刷新失败时保留旧数据并暴露可重试错误", async () => {
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getTasks.mockReset();
    apiClientMock.getTasks
      .mockResolvedValueOnce([createTask(101, "running", 18)])
      .mockRejectedValueOnce(new Error("tasks down"));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });
    await act(async () => {
      await result.current.refreshTasks();
    });
    expect(result.current.tasks).toHaveLength(1);
    expect(result.current.tasks[0]?.id).toBe(101);
    expect(result.current.tasksLoaded).toBe(true);
    expect(result.current.tasksError).toBeNull();

    await act(async () => {
      await result.current.refreshTasks();
    });
    expect(result.current.tasks).toHaveLength(1);
    expect(result.current.tasks[0]?.id).toBe(101);
    expect(result.current.tasksError).toBeTruthy();
    expect(result.current.tasksLoading).toBe(false);
  });

  it("中止中的节点刷新不会覆盖当前状态或写入错误", async () => {
    const existing = createNode(1, "keep-me");
    const pending = createDeferred<NodeRecord[]>();
    apiClientMock.getNodes
      .mockResolvedValueOnce([existing])
      .mockReturnValueOnce(pending.promise)
      .mockResolvedValueOnce([existing]);

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await act(async () => {
      await result.current.refreshNodes();
    });
    expect(result.current.nodes[0]?.name).toBe("keep-me");

    let abortedRefresh: Promise<void> | undefined;
    await act(async () => {
      abortedRefresh = result.current.refreshNodes();
    });
    await act(async () => {
      const successor = result.current.refreshNodes();
      pending.reject(new DOMException("Aborted", "AbortError"));
      await abortedRefresh;
      await successor;
    });

    expect(result.current.nodes[0]?.name).toBe("keep-me");
    expect(result.current.nodesError).toBeNull();
  });

  it("slow multi-page task refresh is not aborted by a 5s poll and eventually commits all tasks", async () => {
    vi.useFakeTimers();
    try {
      apiClientMock.getNodes.mockResolvedValue([]);
      let capturedSignal: AbortSignal | undefined;
      apiClientMock.getTasks.mockImplementation((_token: string, options?: { signal?: AbortSignal }) => {
        capturedSignal = options?.signal;
        return new Promise<TaskRecord[]>((resolve, reject) => {
          const timer = setTimeout(() => {
            resolve([
              createTask(1, "running", 10),
              createTask(2, "pending", 0),
            ]);
          }, 6_000);
          options?.signal?.addEventListener("abort", () => {
            clearTimeout(timer);
            reject(new DOMException("Aborted", "AbortError"));
          });
        });
      });

      const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
      await act(async () => {
        await Promise.resolve();
      });

      let refreshPromise!: Promise<void>;
      await act(async () => {
        refreshPromise = result.current.refreshTasks();
      });
      expect(apiClientMock.getTasks).toHaveBeenCalledTimes(1);
      expect(capturedSignal?.aborted).toBe(false);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(5_000);
        void result.current.refreshTasks();
      });
      expect(apiClientMock.getTasks).toHaveBeenCalledTimes(1);
      expect(capturedSignal?.aborted).toBe(false);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(1_200);
        await refreshPromise;
      });

      expect(result.current.tasks.map((task) => task.id)).toEqual([1, 2]);
      expect(result.current.tasksLoaded).toBe(true);
      expect(result.current.tasksError).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("unmount aborts an in-flight task inventory fetch", async () => {
    const pending = createDeferred<TaskRecord[]>();
    let capturedSignal: AbortSignal | undefined;
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getTasks.mockImplementation((_token: string, options?: { signal?: AbortSignal }) => {
      capturedSignal = options?.signal;
      return pending.promise;
    });

    const { result, unmount } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });
    await act(async () => {
      void result.current.refreshTasks();
    });
    expect(capturedSignal?.aborted).toBe(false);

    unmount();
    expect(capturedSignal?.aborted).toBe(true);
    pending.reject(new DOMException("Aborted", "AbortError"));
  });

  it("retryTask 不会 resolve 告警，排队/运行中保持 open/acked", async () => {
    const openAlert = createAlert("alert-1", 101, "open");
    const ackedAlert = createAlert("alert-2", 101, "acked");
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getAlerts.mockResolvedValue([openAlert, ackedAlert]);
    apiClientMock.getTasks.mockResolvedValue([createTask(101, "failed", 0)]);
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockResolvedValue({ id: 1, status: "active" });
    apiClientMock.triggerTask.mockResolvedValue(undefined);
    apiClientMock.getTask.mockResolvedValue(createTask(101, "running", 12));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });
    await act(async () => {
      await result.current.refreshTasks();
      await result.current.retryTask(101);
    });

    expect(apiClientMock.resolveAlert).not.toHaveBeenCalled();
    expect(apiClientMock.getAlerts).toHaveBeenCalledTimes(2);
    expect(result.current.alerts.map((alert) => alert.status)).toEqual(["open", "acked"]);
    expect(result.current.alerts.map((alert) => alert.retryable)).toEqual([true, true]);
    expect(result.current.alerts.map((alert) => alert.message)).toEqual(["task failed", "task failed"]);
    expect(result.current.tasks[0]?.status).toBe("running");
  });

  it("retryAlert 走任务重试且保持后端权威状态", async () => {
    const openAlert = createAlert("alert-9", 202, "open");
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getAlerts
      .mockResolvedValueOnce([openAlert])
      .mockResolvedValueOnce([{ ...openAlert, status: "acked", retryable: true }]);
    apiClientMock.getTasks.mockResolvedValue([createTask(202, "failed", 0)]);
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockResolvedValue({ id: 2, status: "active" });
    apiClientMock.triggerTask.mockResolvedValue(undefined);
    apiClientMock.getTask.mockResolvedValue(createTask(202, "pending", 0));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });
    await act(async () => {
      await result.current.refreshTasks();
      await result.current.retryAlert("alert-9");
    });

    expect(apiClientMock.resolveAlert).not.toHaveBeenCalled();
    expect(result.current.alerts).toEqual([
      expect.objectContaining({ id: "alert-9", status: "acked", retryable: true, message: "task failed" }),
    ]);
    expect(result.current.tasks[0]?.status).toBe("pending");
  });

  it("retry 后告警刷新失败时仍保持 open，不写成 resolved", async () => {
    const openAlert = createAlert("alert-3", 303, "open");
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getAlerts
      .mockResolvedValueOnce([openAlert])
      .mockRejectedValueOnce(new Error("alerts down"));
    apiClientMock.getTasks.mockResolvedValue([createTask(303, "failed", 0)]);
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockResolvedValue({ id: 3, status: "active" });
    apiClientMock.triggerTask.mockResolvedValue(undefined);
    apiClientMock.getTask.mockResolvedValue(createTask(303, "running", 8));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });

    await act(async () => {
      await result.current.retryTask(303);
    });

    expect(apiClientMock.resolveAlert).not.toHaveBeenCalled();
    expect(result.current.alerts).toEqual([
      expect.objectContaining({ id: "alert-3", status: "open", retryable: true }),
    ]);
  });

  it("后端真正成功关闭后前端与服务端一致且未调用 resolveAlert", async () => {
    const openAlert = createAlert("alert-4", 404, "open");
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getAlerts
      .mockResolvedValueOnce([openAlert])
      .mockResolvedValueOnce([{ ...openAlert, status: "resolved", retryable: false }]);
    apiClientMock.getTasks.mockResolvedValue([createTask(404, "failed", 0)]);
    apiClientMock.requestTaskManualTriggerCredentialGrant.mockResolvedValue({ id: 4, status: "active" });
    apiClientMock.triggerTask.mockResolvedValue(undefined);
    apiClientMock.getTask.mockResolvedValue(createTask(404, "success", 100));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });
    await act(async () => {
      await result.current.refreshTasks();
      await result.current.retryTask(404);
    });

    expect(apiClientMock.resolveAlert).not.toHaveBeenCalled();
    expect(result.current.alerts[0]?.status).toBe("resolved");
    expect(result.current.alerts[0]?.retryable).toBe(false);
    expect(result.current.tasks[0]?.status).toBe("success");
  });

  it("已登录时投递统计失败会传给调用者", async () => {
    apiClientMock.getNodes.mockResolvedValue([]);
    apiClientMock.getAlertDeliveryStats.mockRejectedValue(new Error("stats down"));

    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });
    expect(result.current.warning).toBeNull();

    await act(async () => {
      await expect(result.current.fetchAlertDeliveryStats(24)).rejects.toThrow("stats down");
    });

    expect(result.current.warning).toBeNull();
    expect(apiClientMock.getAlertDeliveryStats).toHaveBeenCalledWith("token-1", { hours: 24 });
  });

  it("启用换发期间丢弃在途总览结果并且不再发起轮询", async () => {
    const pendingAlerts = createDeferred<AlertRecord[]>();
    const pendingOverview = createDeferred<{ activePolicies: number }>();
    apiClientMock.getAlerts.mockReturnValue(pendingAlerts.promise);
    apiClientMock.getOverviewSummary.mockReturnValue(pendingOverview.promise);
    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => expect(apiClientMock.getAlerts).toHaveBeenCalledTimes(1));

    act(() => {
      beginAuthTransitionBarrier();
    });
    await act(async () => {
      pendingAlerts.resolve([createAlert("stale-alert", 1, "open")]);
      pendingOverview.resolve({ activePolicies: 9 });
    });

    expect(result.current.alerts).toEqual([]);
    expect(result.current.overview.activePolicies).not.toBe(9);
    expect(apiClientMock.getAlerts).toHaveBeenCalledTimes(1);

    act(() => {
      clearAuthTransitionBarrier();
    });
    await waitFor(() => expect(apiClientMock.getAlerts.mock.calls.length).toBeGreaterThan(1));
  });

  it("drops an in-flight overview that started before the session generation moved A→B→A", async () => {
    const pendingAlerts = createDeferred<AlertRecord[]>();
    const pendingOverview = createDeferred<{ activePolicies: number }>();
    apiClientMock.getAlerts.mockReturnValueOnce(pendingAlerts.promise);
    apiClientMock.getOverviewSummary.mockReturnValueOnce(pendingOverview.promise);
    apiClientMock.getAlerts.mockResolvedValue([]);
    apiClientMock.getOverviewSummary.mockResolvedValue({ activePolicies: 1 });
    const { result } = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
    await waitFor(() => expect(apiClientMock.getOverviewSummary).toHaveBeenCalledTimes(1));

    act(() => {
      bumpAuthSessionGeneration();
      bumpAuthSessionGeneration();
    });
    await act(async () => {
      pendingAlerts.resolve([createAlert("stale-alert", 1, "open")]);
      pendingOverview.resolve({ activePolicies: 9 });
    });

    expect(result.current.alerts).toEqual([]);
    expect(result.current.overview.activePolicies).not.toBe(9);
  });

  describe("auto refresh preference", () => {
    const REFRESH_INTERVAL_KEY = "xirang.settings.refresh-interval";

    function setHidden(hidden: boolean) {
      Object.defineProperty(document, "hidden", {
        configurable: true,
        get: () => hidden,
      });
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        get: () => (hidden ? "hidden" : "visible"),
      });
      document.dispatchEvent(new Event("visibilitychange"));
    }

    async function changeVisibility(hidden: boolean) {
      await act(async () => {
        setHidden(hidden);
        await vi.advanceTimersByTimeAsync(0);
      });
    }

    async function advance(ms: number) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(ms);
      });
    }

    /** Stores the preference through the same store the settings page writes, then mounts the console. */
    async function renderConsoleWithRefreshPreference(value: string) {
      const preference = renderHook(() => useRefreshInterval());
      act(() => {
        preference.result.current[1](value);
      });
      renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
      await advance(0);
      return (next: string) => {
        act(() => {
          preference.result.current[1](next);
        });
      };
    }

    const overviewLoads = () => apiClientMock.getOverviewSummary.mock.calls.length;

    beforeEach(() => {
      vi.useFakeTimers();
      setHidden(false);
      apiClientMock.getNodes.mockResolvedValue([]);
    });

    afterEach(() => {
      cleanup();
      const preference = renderHook(() => useRefreshInterval());
      act(() => {
        preference.result.current[1]("60");
      });
      preference.unmount();
      localStorage.removeItem(REFRESH_INTERVAL_KEY);
      vi.useRealTimers();
      setHidden(false);
    });

    it("does not starve slow global reads with scheduled polls", async () => {
      const pending = createDeferred<{ activePolicies: number }>();
      apiClientMock.getOverviewSummary.mockReturnValueOnce(pending.promise);
      await renderConsoleWithRefreshPreference("5");
      await advance(12_000);
      expect(overviewLoads()).toBe(1);
      await act(async () => pending.resolve({ activePolicies: 3 }));
      await advance(3_000);
      expect(overviewLoads()).toBe(2);
    });

    it("persisted Off schedules no console polling until a non-zero interval is chosen", async () => {
      const setPreference = await renderConsoleWithRefreshPreference("0");
      expect(localStorage.getItem(REFRESH_INTERVAL_KEY)).toBe("0");
      expect(overviewLoads()).toBe(1);

      await advance(10 * 60_000);
      expect(overviewLoads()).toBe(1);
      await changeVisibility(true);
      await changeVisibility(false);
      expect(overviewLoads()).toBe(1);

      setPreference("30");
      await advance(29_999);
      expect(overviewLoads()).toBe(1);
      await advance(1);
      expect(overviewLoads()).toBe(2);

      await changeVisibility(true);
      await advance(60_000);
      expect(overviewLoads()).toBe(2);
      await changeVisibility(false);
      expect(overviewLoads()).toBe(3);

      setPreference("0");
      await advance(10 * 60_000);
      await changeVisibility(true);
      await changeVisibility(false);
      expect(overviewLoads()).toBe(3);
    });

    it("advances overviewPollVersion on scheduled polling ticks without bumping global refreshVersion", async () => {
      const preference = renderHook(() => useRefreshInterval());
      act(() => {
        preference.result.current[1]("30");
      });
      const consoleHook = renderHook(() => useConsoleData("token-1"), { wrapper: ConsoleAuth });
      await advance(0);

      expect(consoleHook.result.current.refreshVersion).toBe(0);
      expect(consoleHook.result.current.overviewPollVersion).toBe(0);
      expect(overviewLoads()).toBe(1);

      await advance(30_000);
      expect(overviewLoads()).toBe(2);
      expect(consoleHook.result.current.overviewPollVersion).toBe(1);
      // Global refreshVersion must stay unchanged so non-overview pages (AlertCenter selection,
      // backup file source pagination) are not reset by background auto-refresh.
      expect(consoleHook.result.current.refreshVersion).toBe(0);

      await act(async () => {
        consoleHook.result.current.refresh();
      });
      expect(consoleHook.result.current.refreshVersion).toBe(1);
      expect(consoleHook.result.current.overviewPollVersion).toBe(1);
    });

    it.each(["abc", "-30", "0abc", "0.5", "-0.5", "-0", " 0", "1e3", "2147484"])("invalid stored interval %j falls back to the 60s default", async (stored) => {
      await renderConsoleWithRefreshPreference(stored);
      expect(overviewLoads()).toBe(1);

      await advance(59_999);
      expect(overviewLoads()).toBe(1);
      await advance(1);
      expect(overviewLoads()).toBe(2);
    });
  });
});
