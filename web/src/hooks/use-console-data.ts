import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useReadScope } from "@/hooks/use-read-scope";
import { useAuth } from "@/context/auth-context.hooks";
import i18n from "@/i18n";
import { useRefreshInterval } from "@/hooks/use-user-preferences";
import { useVisibilityPolling } from "@/hooks/use-visibility-polling";
import { apiClient } from "@/lib/api/client";
import { getErrorMessage } from "@/lib/utils";
import { ApiError, formatTimeOnly, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import type { SSHKeyReplacementOptions } from "@/lib/ssh-key-replacement";
import type { NodesContextValue } from "@/context/nodes-context.shared";

// mock 数据仅在 demo 模式下动态导入，避免生产包包含 mock 代码
const loadMocks = () => import("@/data/mock");
import { deriveOverview } from "@/hooks/use-console-data.utils";
import { useNodesDomain } from "@/hooks/use-console-nodes-domain";
import { useTasksDomain } from "@/hooks/use-console-tasks-domain";
import { usePoliciesDomain } from "@/hooks/use-console-policies-domain";
import { useAlertsIntegrationsDomain } from "@/hooks/use-console-alerts-integrations-domain";
import type {
  AlertDeliveryRecord,
  AlertBulkRetryResult,
  AlertDeliveryRetryResult,
  AlertDeliveryStats,
  AlertRecord,
  IntegrationChannel,
  IntegrationProbeResult,
  LogEvent,
  NewIntegrationInput,
  NewPolicyInput,
  NewSSHKeyInput,
  NewTaskInput,
  UpdateTaskInput,
  NodeRecord,
  OverviewStats,
  OverviewSummary,
  HealthIncidentTimelineData,
  OverviewTrafficSeries,
  OverviewTrafficWindow,
  PolicyRecord,
  SSHKeyRecord,
  TaskRecord
} from "@/types/domain";

type ReadErrors = Partial<Record<"failedAlerts" | "failedOverview", "readFailed" | "readDenied" | "retrying">>;

export interface ConsoleDataState {
  overview: OverviewStats;
  nodes: NodeRecord[];
  nodesLoading: boolean;
  nodesError: string | null;
  nodesLoaded: boolean;
  policies: PolicyRecord[];
  policiesLoading: boolean;
  policiesError: string | null;
  policiesLoaded: boolean;
  tasks: TaskRecord[];
  tasksLoading: boolean;
  tasksError: string | null;
  tasksLoaded: boolean;
  tasksInventoryComplete?: boolean;
  alerts: AlertRecord[];
  integrations: IntegrationChannel[];
  sshKeys: SSHKeyRecord[];
  sshKeysLoaded: boolean;
  sshKeysLoading: boolean;
  sshKeysError: string | null;
  loading: boolean;
  warning: string | null;
  readErrors: ReadErrors;
  retryReads: () => void;
  retryingReads: boolean;
  lastSyncedAt: string;
  refreshVersion: number;
  overviewPollVersion: number;
  globalSearch: string;
  setGlobalSearch: (keyword: string) => void;
  refresh: () => void;
  fetchOverviewTraffic: (window: OverviewTrafficWindow, options?: { signal?: AbortSignal }) => Promise<OverviewTrafficSeries>;
  fetchHealthIncidentTimeline: (options?: { windowHours?: number; signal?: AbortSignal }) => Promise<HealthIncidentTimelineData>;
  refreshNodes: (options?: { limit?: number; offset?: number }) => Promise<void>;
  refreshPolicies: () => Promise<void>;
  refreshTasks: (options?: { limit?: number; offset?: number; force?: boolean }) => Promise<void>;
  refreshSSHKeys: () => Promise<void>;
  refreshIntegrations: () => Promise<void>;

  createNode: NodesContextValue["createNode"];
  updateNode: NodesContextValue["updateNode"];
  deleteNode: (nodeId: number, isCurrent?: () => boolean) => Promise<void>;
  deleteNodes: (nodeIds: number[], isCurrent?: () => boolean) => Promise<{ deleted: number; notFoundIds: number[] }>;
  testNodeConnection: NodesContextValue["testNodeConnection"];

  createPolicy: (input: NewPolicyInput) => Promise<number>;
  updatePolicy: (policyId: number, input: NewPolicyInput) => Promise<void>;
  deletePolicy: (policyId: number) => Promise<void>;
  createTask: (input: NewTaskInput) => Promise<number>;
  updateTask: (taskId: number, input: UpdateTaskInput) => Promise<void>;
  deleteTask: (taskId: number) => Promise<boolean>;
  triggerTask: (
    taskId: number,
    isCurrent?: () => boolean,
    expected?: { revision?: string; policyRevision?: string },
  ) => Promise<number | void>;
  cancelTask: (taskId: number) => Promise<void>;
  retryTask: (
    taskId: number,
    isCurrent?: () => boolean,
    expected?: { revision?: string; policyRevision?: string },
  ) => Promise<number | void>;
  pauseTask: (taskId: number, cancelRunning?: boolean) => Promise<void>;
  resumeTask: (taskId: number) => Promise<void>;
  skipNextTask: (taskId: number) => Promise<void>;
  refreshTask: (taskId: number) => Promise<void>;
  reloadTaskById: (taskId: number) => Promise<TaskRecord | null>;
  fetchTaskLogs: (taskId: number, options?: { beforeId?: number; limit?: number }) => Promise<LogEvent[]>;
  togglePolicy: (policyId: number) => Promise<void>;
  updatePolicySchedule: (policyId: number, cron: string, naturalLanguage: string) => Promise<void>;

  addIntegration: (input: NewIntegrationInput) => Promise<void>;
  removeIntegration: (integrationId: string) => Promise<void>;
  toggleIntegration: (integrationId: string) => Promise<void>;
  updateIntegration: (integrationId: string, patch: Partial<IntegrationChannel> & { secret?: string; skipEndpointHint?: boolean }) => Promise<void>;
  patchIntegration: (integrationId: string, patch: Record<string, unknown>) => Promise<void>;

  createSSHKey: (input: NewSSHKeyInput, isCurrent?: () => boolean) => Promise<string>;
  updateSSHKey: (keyId: string, input: NewSSHKeyInput, options: SSHKeyReplacementOptions) => Promise<void>;
  deleteSSHKey: (keyId: string) => Promise<boolean>;

  retryAlert: (alertId: string) => Promise<void>;
  acknowledgeAlert: (alertId: string) => Promise<void>;
  resolveAlert: (alertId: string) => Promise<void>;
  fetchAlertDeliveries: (alertId: string) => Promise<AlertDeliveryRecord[]>;
  fetchAlertDeliveryStats: (hours?: number) => Promise<AlertDeliveryStats>;
  retryAlertDelivery: (alertId: string, integrationId: string) => Promise<AlertDeliveryRetryResult>;
  retryFailedAlertDeliveries: (alertId: string) => Promise<AlertBulkRetryResult>;
  testIntegration: (integrationId: string) => Promise<IntegrationProbeResult>;
}

export function useConsoleData(token: string | null): ConsoleDataState {
  const demoModeEnabled = import.meta.env.VITE_ENABLE_DEMO_MODE === "true";
  const { generation, transitioning: authTransitioning } = useReadScope(token);
  const { role } = useAuth();

  // 域数组与全局 UI 状态仍由协调者集中持有，避免引入注册式 setter 通道
  // （loadData 需直接写入各域 state，且需与 7 个 context 切片配合做重渲染隔离）。
  const [nodes, setNodes] = useState<NodeRecord[]>([]);
  const [policies, setPolicies] = useState<PolicyRecord[]>([]);
  const [tasks, setTasks] = useState<TaskRecord[]>([]);
  const [alerts, setAlerts] = useState<AlertRecord[]>([]);
  const [integrations, setIntegrations] = useState<IntegrationChannel[]>([]);
  const [sshKeys, setSSHKeys] = useState<SSHKeyRecord[]>([]);
  const [overviewSummary, setOverviewSummary] = useState<OverviewSummary | null>(null);
  const [loading, setLoading] = useState<boolean>(true);
  const [warning, setWarning] = useState<string | null>(null);
  const [globalSearch, setGlobalSearch] = useState("");
  const [lastSyncedAt, setLastSyncedAt] = useState("");
  const [readErrors, setReadErrors] = useState<ReadErrors>({});
  const [owner, setOwner] = useState({ token, generation, role, authTransitioning });
  if (owner.token !== token || owner.generation !== generation || owner.role !== role || owner.authTransitioning !== authTransitioning) {
    setOwner({ token, generation, role, authTransitioning });
    setOverviewSummary(null);
    setAlerts([]);
    setLastSyncedAt("");
    setReadErrors({});
    setWarning(null);
    setLoading(true);
  }
  const [refreshVersion, setRefreshVersion] = useState(0);
  const [overviewPollVersion, setOverviewPollVersion] = useState(0);
  const retryingReads = readErrors.failedAlerts === "retrying" || readErrors.failedOverview === "retrying";
  const canRetry = Object.values(readErrors).some(reason => reason !== "retrying");
  const loadAbortRef = useRef<AbortController | null>(null);
  const inventoryVersionRef = useRef(0);
  const taskVersionRef = useRef(0);

  const markInventoryMutated = useCallback(() => {
    inventoryVersionRef.current += 1;
  }, []);

  const markTasksMutated = useCallback(() => {
    taskVersionRef.current += 1;
  }, []);

  const ensureDemoWriteAllowed = useCallback(
    (action: string) => {
      if (demoModeEnabled) {
        return;
      }
      const message = i18n.t("console.actionFailedNoBackend", { action });
      setWarning(message);
      throw new Error(message);
    },
    [demoModeEnabled]
  );

  const handleWriteApiError = useCallback(
    (action: string, error: unknown) => {
      const detail = getErrorMessage(error, i18n.t("console.actionRequestFailed", { action }));
      if (demoModeEnabled) {
        setWarning(detail);
        return;
      }
      const message = i18n.t("console.actionFailed", { action, detail });
      setWarning(message);
      throw error instanceof Error ? error : new Error(message);
    },
    [demoModeEnabled]
  );

  // 逐域接线下沉到独立 domain hook：每个 hook 自持 refreshX 与 abort/版本戳逻辑，
  // 并将协调者的 state/setter/helper 透传给既有操作 hook（操作 hook 签名不变）。
  const tasksDomain = useTasksDomain({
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
  });

  const nodesDomain = useNodesDomain({
    token,
    demoModeEnabled,
    nodes,
    setNodes,
    setTasks: tasksDomain.setTasksFromSibling,
    setAlerts,
    setSSHKeys,
    setWarning,
    inventoryVersionRef,
    markInventoryMutated,
    markTasksMutated,
    ensureDemoWriteAllowed,
    handleWriteApiError,
  });

  const policiesDomain = usePoliciesDomain({
    token,
    policies,
    setPolicies,
    setTasks: tasksDomain.setTasksFromSibling,
    setAlerts,
    markTasksMutated,
    refreshTasks: tasksDomain.refreshTasks,
    ensureDemoWriteAllowed,
    handleWriteApiError,
  });

  const alertsIntegrationsDomain = useAlertsIntegrationsDomain({
    token,
    alerts,
    integrations,
    setAlerts,
    setIntegrations,
    setWarning,
    ensureDemoWriteAllowed,
    handleWriteApiError,
    retryTask: tasksDomain.retryTask,
  });

  const loadData = useCallback(async (retry?: ReadErrors) => {
    if (isAuthTransitionActive() || generation !== getAuthSessionGeneration()) return;
    // Partial retries share the current batch's cancellation boundary, never its pending sibling.
    if (!retry) loadAbortRef.current?.abort();
    const controller = retry && loadAbortRef.current ? loadAbortRef.current : new AbortController();
    loadAbortRef.current = controller;
    const { signal } = controller;
    const current = () => !signal.aborted && !isAuthTransitionActive() && generation === getAuthSessionGeneration();
    if (retry) {
      setReadErrors(prev => ({ ...prev,
        ...(retry.failedAlerts && { failedAlerts: "retrying" }),
        ...(retry.failedOverview && { failedOverview: "retrying" }),
      }));
    } else {
      setLoading(true);
      setWarning(null);
      setReadErrors({});
    }
    try {
      if (!token) {
        if (!demoModeEnabled) {
          setWarning(i18n.t("console.notLoggedIn"));
          return;
        }
        const mocks = await loadMocks();
        if (!current()) return;
        setNodes(mocks.mockNodes);
        setPolicies(mocks.mockPolicies);
        setTasks(mocks.mockTasks);
        setAlerts(mocks.mockAlerts);
        setIntegrations(mocks.mockIntegrations);
        setSSHKeys(mocks.mockSSHKeys);
        setOverviewSummary(mocks.mockOverviewSummary);
      } else {
        // Publish each result independently. A slow sibling must not delay invalidation or recovery.
        const read = async <T,>(key: keyof ReadErrors, request: Promise<T>, publish: (value: T) => void, clear: () => void) => {
          try {
            const value = await request;
            if (!current()) return false;
            publish(value);
            setReadErrors(prev => {
              if (!prev[key]) return prev;
              const next = { ...prev };
              delete next[key];
              return next;
            });
            return true;
          } catch (error) {
            if (!current()) return false;
            clear();
            const reason = error instanceof ApiError && error.status === 403 ? "readDenied" : "readFailed";
            setReadErrors(prev => ({ ...prev, [key]: reason }));
            return false;
          }
        };
        const [alertsOK, overviewOK] = await Promise.all([
          retry && !retry.failedAlerts ? true : read("failedAlerts", apiClient.getAlerts(token, { signal }), setAlerts, () => setAlerts([])),
          retry && !retry.failedOverview ? true : read("failedOverview", apiClient.getOverviewSummary(token, { signal }), setOverviewSummary, () => setOverviewSummary(null)),
        ]);
        if (!alertsOK || !overviewOK || retry || !current()) return;
      }
      setLastSyncedAt(formatTimeOnly(new Date().toISOString()));
    } finally {
      if (!retry && current()) setLoading(false);
    }
  }, [token, demoModeEnabled, generation]);

  useEffect(() => {
    if (authTransitioning) {
      loadAbortRef.current?.abort();
      return;
    }
    // eslint-disable-next-line react-hooks/set-state-in-effect
    void loadData();
    return () => {
      loadAbortRef.current?.abort();
    };
  }, [authTransitioning, loadData, role]);

  // 稳定 refresh：避免在每次渲染时新建函数，从而破坏
  // app-shell.tsx 中 sharedContextValue 的 useMemo（其依赖项含 refresh）。
  const refresh = useCallback(() => {
    setRefreshVersion((current) => current + 1);
    void loadData();
  }, [loadData]);

  const [refreshIntervalSeconds] = useRefreshInterval();

  // 自动刷新：间隔取自响应式偏好（改设置即时重建定时器，无需重新挂载）；
  // 仅推进 overviewPollVersion 同步刷新概览保护态势、流量、最近任务和健康事件，
  // 避免推进全局 refreshVersion 误重置通知中心选区或备份文件列表分页；
  // 后台标签页不轮询，切回前台立即补拉一次；关闭刷新（<=0）时停止。
  useVisibilityPolling(
    () => {
      setOverviewPollVersion((current) => current + 1);
      if (!loading && !retryingReads) void loadData();
    },
    refreshIntervalSeconds > 0 ? refreshIntervalSeconds * 1000 : 0,
    { enabled: Boolean(token) && !authTransitioning, immediate: false }
  );

  const overview = useMemo(
    () => deriveOverview(policiesDomain.policies, overviewSummary, policiesDomain.policiesLoaded && !policiesDomain.policiesError),
    [overviewSummary, policiesDomain.policies, policiesDomain.policiesLoaded, policiesDomain.policiesError]
  );

  const fetchOverviewTraffic = useCallback(async (window: OverviewTrafficWindow, options?: { signal?: AbortSignal }): Promise<OverviewTrafficSeries> => {
    if (!token) {
      if (demoModeEnabled) {
        const mocks = await loadMocks();
        return mocks.buildMockOverviewTrafficSeries(window);
      }
      return {
        window,
        bucketMinutes: window === "1h" ? 5 : window === "24h" ? 30 : 180,
        hasRealSamples: false,
        generatedAt: new Date().toISOString(),
        points: []
      };
    }
    return apiClient.getOverviewTraffic(token, { window, signal: options?.signal });
  }, [demoModeEnabled, token]);

  const fetchHealthIncidentTimeline = useCallback(async (options?: { windowHours?: number; signal?: AbortSignal }): Promise<HealthIncidentTimelineData> => {
    if (!token) {
      if (demoModeEnabled) {
        const mocks = await loadMocks();
        return mocks.buildMockHealthIncidentTimeline();
      }
      return {
        generatedAt: new Date().toISOString(),
        windowHours: options?.windowHours ?? 72,
        summary: { total: 0, critical: 0, warning: 0, info: 0 },
        groups: []
      };
    }
    return apiClient.getHealthIncidentTimeline(token, { windowHours: options?.windowHours, signal: options?.signal });
  }, [demoModeEnabled, token]);

  return {
    overview,
    nodes: nodesDomain.nodes,
    nodesLoading: nodesDomain.nodesLoading,
    nodesError: nodesDomain.nodesError,
    nodesLoaded: nodesDomain.nodesLoaded,
    policies: policiesDomain.policies,
    policiesLoading: policiesDomain.policiesLoading,
    policiesError: policiesDomain.policiesError,
    policiesLoaded: policiesDomain.policiesLoaded,
    tasks: tasksDomain.tasks,
    tasksLoading: tasksDomain.tasksLoading,
    tasksError: tasksDomain.tasksError,
    tasksLoaded: tasksDomain.tasksLoaded,
    tasksInventoryComplete: tasksDomain.tasksInventoryComplete,
    alerts: alertsIntegrationsDomain.alerts,
    integrations: alertsIntegrationsDomain.integrations,
    sshKeys,
    sshKeysLoaded: nodesDomain.sshKeysLoaded,
    sshKeysLoading: nodesDomain.sshKeysLoading,
    sshKeysError: nodesDomain.sshKeysError,
    loading,
    warning,
    readErrors,
    retryReads: () => {
      if (canRetry) void loadData({
        failedAlerts: readErrors.failedAlerts === "retrying" ? undefined : readErrors.failedAlerts,
        failedOverview: readErrors.failedOverview === "retrying" ? undefined : readErrors.failedOverview,
      });
    },
    retryingReads: retryingReads && !canRetry,
    lastSyncedAt,
    refreshVersion,
    overviewPollVersion,
    globalSearch,
    setGlobalSearch,
    fetchOverviewTraffic,
    fetchHealthIncidentTimeline,
    refresh,
    refreshNodes: nodesDomain.refreshNodes,
    refreshPolicies: policiesDomain.refreshPolicies,
    refreshTasks: tasksDomain.refreshTasks,
    refreshSSHKeys: nodesDomain.refreshSSHKeys,
    refreshIntegrations: alertsIntegrationsDomain.refreshIntegrations,

    createNode: nodesDomain.createNode,
    updateNode: nodesDomain.updateNode,
    deleteNode: nodesDomain.deleteNode,
    deleteNodes: nodesDomain.deleteNodes,
    testNodeConnection: nodesDomain.testNodeConnection,

    createPolicy: policiesDomain.createPolicy,
    updatePolicy: policiesDomain.updatePolicy,
    deletePolicy: policiesDomain.deletePolicy,
    createTask: tasksDomain.createTask,
    updateTask: tasksDomain.updateTask,
    deleteTask: tasksDomain.deleteTask,
    triggerTask: tasksDomain.triggerTask,
    cancelTask: tasksDomain.cancelTask,
    retryTask: tasksDomain.retryTask,
    pauseTask: tasksDomain.pauseTask,
    resumeTask: tasksDomain.resumeTask,
    skipNextTask: tasksDomain.skipNextTask,
    refreshTask: tasksDomain.refreshTask,
    reloadTaskById: tasksDomain.reloadTaskById,
    fetchTaskLogs: tasksDomain.fetchTaskLogs,
    togglePolicy: policiesDomain.togglePolicy,
    updatePolicySchedule: policiesDomain.updatePolicySchedule,

    addIntegration: alertsIntegrationsDomain.addIntegration,
    removeIntegration: alertsIntegrationsDomain.removeIntegration,
    toggleIntegration: alertsIntegrationsDomain.toggleIntegration,
    updateIntegration: alertsIntegrationsDomain.updateIntegration,
    patchIntegration: alertsIntegrationsDomain.patchIntegration,

    createSSHKey: nodesDomain.createSSHKey,
    updateSSHKey: nodesDomain.updateSSHKey,
    deleteSSHKey: nodesDomain.deleteSSHKey,

    retryAlert: alertsIntegrationsDomain.retryAlert,
    acknowledgeAlert: alertsIntegrationsDomain.acknowledgeAlert,
    resolveAlert: alertsIntegrationsDomain.resolveAlert,
    fetchAlertDeliveries: alertsIntegrationsDomain.fetchAlertDeliveries,
    fetchAlertDeliveryStats: alertsIntegrationsDomain.fetchAlertDeliveryStats,
    retryAlertDelivery: alertsIntegrationsDomain.retryAlertDelivery,
    retryFailedAlertDeliveries: alertsIntegrationsDomain.retryFailedAlertDeliveries,
    testIntegration: alertsIntegrationsDomain.testIntegration
  };
}
