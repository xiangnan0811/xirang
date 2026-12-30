import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { StrictMode } from "react";
import { render as rtlRender, screen, waitFor, within, act, fireEvent, type RenderOptions } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import type { ReactElement } from "react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { server } from "@/test/mocks/server";
import {
  ApiError,
  beginAuthTransitionBarrier,
  bumpAuthSessionGeneration,
  clearAuthTransitionBarrier,
  isAuthTransitionActive,
  releaseAuthTransitionBarrier,
  rememberAuthIdentity,
} from "@/lib/api/core";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import type { AlertDeliveryStats, NodeRecord, Silence, TaskRecord } from "@/types/domain";
import type { TaskFailureSummary } from "@/lib/api/tasks-api";
import { apiClient } from "@/lib/api/client";
import { NotificationsPage } from "./notifications-page";
import { AlertCenter } from "./notifications/alert-center";

// Alert actions use navigate(), so the page needs a router context.
function render(ui: ReactElement, options?: RenderOptions) {
  return rtlRender(<MemoryRouter>{ui}</MemoryRouter>, options);
}

/* ---------- hoisted mocks (referenced in vi.mock factories) ---------- */

const {
  toastSuccessMock,
  toastErrorMock,
  mockGetAlertsPaginated,
  mockAckAlert,
  mockResolveAlert,
  mockResolveAlertsBulk,
  mockGetAlertDeliveries,
  mockRetryDelivery,
  mockGetAlertUnreadCount,
  mockTriggerTask,
  mockGetTask,
  mockRequestTaskManualTriggerCredentialGrant,
  mockGetAlerts,
  mockGetTaskFailureSummary,
  mockGetNode,
  mockCreateSilence,
  useStepUpActionMock,
  oneShotStepUpOptions,
  authRef,
} = vi.hoisted(() => {
  const stepUpHookMock = vi.fn((stepUpAction?: unknown, options?: unknown) => async <T,>(action: (proof?: string) => Promise<T>) => {
    stepUpHookMock.lastAction = stepUpAction;
    stepUpHookMock.lastOptions = options;
    return action("step-up-marker");
  }) as ReturnType<typeof vi.fn> & { lastAction?: unknown; lastOptions?: unknown };

  return {
    toastSuccessMock: vi.fn(),
    toastErrorMock: vi.fn(),
    mockGetAlertsPaginated: vi.fn(),
    mockAckAlert: vi.fn(),
    mockResolveAlert: vi.fn(),
    mockResolveAlertsBulk: vi.fn(),
    mockGetAlertDeliveries: vi.fn(),
    mockRetryDelivery: vi.fn(),
    mockGetAlertUnreadCount: vi.fn(),
    mockTriggerTask: vi.fn(),
    mockGetTask: vi.fn(),
    mockRequestTaskManualTriggerCredentialGrant: vi.fn(),
    mockGetAlerts: vi.fn(),
    mockGetTaskFailureSummary: vi.fn(),
    mockGetNode: vi.fn(),
    mockCreateSilence: vi.fn(),
    useStepUpActionMock: stepUpHookMock,
    oneShotStepUpOptions: { persist: false, reuseCached: false },
    authRef: {
      current: {
        token: "test-token",
        role: "admin",
      } as {
        token: string | null;
        role: "admin" | "operator" | "viewer" | null;
        totpEnabled?: boolean;
        authTransitioning?: boolean;
      },
    },
  };
});

/* ---------- context ref ---------- */

const sharedRef: { current: Record<string, unknown> } = { current: {} };
const tasksRef: { current: Record<string, unknown> } = { current: {} };
const alertsRef: { current: Record<string, unknown> } = { current: {} };
const integrationsRef: { current: Record<string, unknown> } = { current: {} };
function createMemoryStorage() {
  const store = new Map<string, string>();
  return {
    clear: () => store.clear(),
    getItem: (key: string) => store.get(key) ?? null,
    key: (index: number) => Array.from(store.keys())[index] ?? null,
    removeItem: (key: string) => store.delete(key),
    setItem: (key: string, value: string) => store.set(key, value),
    get length() {
      return store.size;
    },
  } satisfies Storage;
}

/* ---------- module mocks ---------- */

vi.mock("@/context/shared-context.hooks", () => ({
  useSharedContext: () => sharedRef.current,
}));
vi.mock("@/context/tasks-context.hooks", () => ({
  useTasksContext: () => tasksRef.current,
}));
vi.mock("@/context/alerts-context.hooks", () => ({
  useAlertsContext: () => alertsRef.current,
}));
vi.mock("@/context/integrations-context.hooks", () => ({
  useIntegrationsContext: () => integrationsRef.current,
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    success: toastSuccessMock,
    error: toastErrorMock,
  },
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({
    ...authRef.current,
    totpEnabled: authRef.current.totpEnabled ?? true,
    authTransitioning: authRef.current.authTransitioning ?? false,
  }),
}));

vi.mock("@/hooks/use-step-up-action", () => ({
  useStepUpAction: useStepUpActionMock,
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    getAlertsPaginated: mockGetAlertsPaginated,
    ackAlert: mockAckAlert,
    resolveAlert: mockResolveAlert,
    resolveAlertsBulk: mockResolveAlertsBulk,
    getAlertDeliveries: mockGetAlertDeliveries,
    getAlertUnreadCount: mockGetAlertUnreadCount,
    triggerTask: mockTriggerTask,
    getTask: mockGetTask,
    requestTaskManualTriggerCredentialGrant: mockRequestTaskManualTriggerCredentialGrant,
    getAlerts: mockGetAlerts,
    getTaskFailureSummary: mockGetTaskFailureSummary,
    getNode: mockGetNode,
    createSilence: mockCreateSilence,
    getAlert: vi.fn().mockRejectedValue(new Error("not found")),
    // Lazy-fetched for the "+N 条同类" badge when a delivery panel opens.
    // Default resolves with count=1 so badge never renders in existing
    // tests; individual tests can override via mockResolvedValueOnce.
    getAlertGroupInfo: vi.fn().mockResolvedValue({ count: 1, siblingNodeIds: [] }),
    retryDelivery: mockRetryDelivery,
    // Used by AnomalyAlertContext rendered inside alert detail; default to
    // empty so nothing renders by default.
    listAnomalyEvents: vi.fn().mockResolvedValue({ data: [], total: 0 }),
  },
  ApiError: class ApiError extends Error {
    status: number;
    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  },
}));
vi.mock("@/lib/api/task-failure-summary-api", () => ({ getTaskFailureSummary: mockGetTaskFailureSummary }));

// Used by AlertEscalationTimeline rendered inside alert detail; default to
// empty so nothing renders by default.
vi.mock("@/lib/api/escalation", () => ({
  createEscalationApi: () => ({
    listEscalationPolicies: vi.fn().mockResolvedValue([]),
    listAlertEscalationEvents: vi.fn().mockResolvedValue([]),
  }),
}));

/* ---------- default mock return values ---------- */

const defaultAlerts = [
  {
    id: "alert-open",
    nodeName: "node-1",
    nodeId: 1,
    taskId: 101,
    taskRunId: null,
    policyName: "\u6BCF\u65E5\u5907\u4EFD",
    severity: "critical",
    status: "open",
    errorCode: "E_CONN",
    message: "\u8FDE\u63A5\u5931\u8D25",
    triggeredAt: "2026-02-24 10:00:00",
    retryable: true,
  },
  {
    id: "alert-acked",
    nodeName: "node-2",
    nodeId: 2,
    taskId: 202,
    taskRunId: null,
    policyName: "\u6BCF\u5C0F\u65F6\u5907\u4EFD",
    severity: "warning",
    status: "acked",
    errorCode: "E_WARN",
    message: "\u5EF6\u8FDF\u5347\u9AD8",
    triggeredAt: "2026-02-24 09:00:00",
    retryable: true,
  },
];

const readStorage = vi.hoisted(() => vi.fn());
vi.mock("@/lib/api/backup-ga-api", async (importOriginal) => ({
  ...await importOriginal<typeof import("@/lib/api/backup-ga-api")>(),
  createBackupGaApi: () => ({ getReadiness: readStorage }),
}));

function retryTask(overrides: Partial<TaskRecord> = {}): TaskRecord {
  return {
    id: 101, name: "task-101", nodeId: 1, nodeName: "node-1", revision: "100", policyId: 1,
    policyName: "policy", policyEnabled: true, policyRevision: "200", enabled: true, status: "failed", hasActiveRun: false,
    progress: 0, startedAt: "", speedMbps: 0, ...overrides,
  };
}

function setupDefaultMocks() {
  mockGetAlertsPaginated.mockResolvedValue({
    items: defaultAlerts,
    total: 2,
    page: 1,
    pageSize: 20,
  });
  mockAckAlert.mockResolvedValue({
    id: "alert-open",
    status: "acked",
  });
  mockResolveAlert.mockResolvedValue({
    id: "alert-open",
    status: "resolved",
  });
  mockResolveAlertsBulk.mockResolvedValue({
    resolvedCount: 2,
    skippedCount: 0,
  });
  mockGetAlertDeliveries.mockResolvedValue([
    {
      id: "delivery-1",
      alertId: "alert-open",
      integrationId: "int-1",
      status: "failed",
      error: "timeout",
      createdAt: "2026-02-24 10:01:00",
    },
  ]);
  mockRetryDelivery.mockResolvedValue(undefined);
  mockGetAlertUnreadCount.mockResolvedValue({
    total: 1,
    critical: 1,
    warning: 0,
  });
  mockTriggerTask.mockResolvedValue({ runId: 1 });
  mockGetTask.mockImplementation(async (_token: string, id: number) => retryTask({ id, nodeId: id === 101 ? 1 : 2 }));
  mockRequestTaskManualTriggerCredentialGrant.mockResolvedValue({ id: 1, status: "active" });
  mockGetAlerts.mockResolvedValue([]);
  mockGetTaskFailureSummary.mockResolvedValue({ failedTasks: 0, windowHours: 24 });
  // Resolves even if the caller aborts. Identity generation has to drop the stale result.
  mockGetNode.mockImplementation(async (_token: string, nodeId: number) => matchedNode(nodeId, `node-${nodeId}`));
  mockCreateSilence.mockResolvedValue(createdSilence);
}

/* ---------- context builder ---------- */

function createContext(overrides?: Record<string, unknown>) {
  sharedRef.current = {
    globalSearch: "",
    setGlobalSearch: vi.fn(),
    refreshVersion: 0,
    loading: false,
    warning: null,
    lastSyncedAt: "",
    refresh: vi.fn(),
    overview: {},
    fetchOverviewTraffic: vi.fn(),
    ...(overrides?.globalSearch !== undefined ? { globalSearch: overrides.globalSearch } : {}),
    ...(overrides?.setGlobalSearch !== undefined ? { setGlobalSearch: overrides.setGlobalSearch } : {}),
    ...(overrides?.refreshVersion !== undefined ? { refreshVersion: overrides.refreshVersion } : {}),
  };
  tasksRef.current = {
    tasks: [
      {
        id: 101,
        policyId: 1,
        policyName: "\u6BCF\u65E5\u5907\u4EFD",
        nodeId: 1,
        nodeName: "node-1",
        status: "failed",
        progress: 20,
        startedAt: "2026-02-24 10:00:00",
        speedMbps: 50,
      },
    ],
    refreshTasks: vi.fn().mockResolvedValue(undefined),
    tasksLoading: false,
    tasksError: null,
    tasksLoaded: true,
    createTask: vi.fn(),
    updateTask: vi.fn(),
    deleteTask: vi.fn(),
    triggerTask: vi.fn(),
    cancelTask: vi.fn(),
    retryTask: vi.fn(),
    pauseTask: vi.fn(),
    resumeTask: vi.fn(),
    skipNextTask: vi.fn(),
    refreshTask: vi.fn(),
    fetchTaskLogs: vi.fn(),
    ...(overrides?.tasks !== undefined ? { tasks: overrides.tasks } : {}),
    ...(overrides?.refreshTasks !== undefined ? { refreshTasks: overrides.refreshTasks } : {}),
  };
  alertsRef.current = {
    alerts: [],
    retryAlert: vi.fn(),
    acknowledgeAlert: vi.fn(),
    resolveAlert: vi.fn(),
    fetchAlertDeliveries: vi.fn(),
    fetchAlertDeliveryStats: vi.fn().mockResolvedValue({
      windowHours: 24,
      totalSent: 12,
      totalFailed: 1,
      successRate: 92.3,
      byIntegration: [
        {
          integrationId: "int-1",
          name: "\u8FD0\u7EF4\u90AE\u7BB1",
          type: "email",
          sent: 12,
          failed: 1,
          successRate: 92.3,
        },
      ],
    }),
    retryAlertDelivery: vi.fn(),
    retryFailedAlertDeliveries: vi.fn(),
    ...(overrides?.fetchAlertDeliveryStats !== undefined ? { fetchAlertDeliveryStats: overrides.fetchAlertDeliveryStats } : {}),
  };
  integrationsRef.current = {
    integrations: [
      {
        id: "int-1",
        type: "email",
        name: "\u8FD0\u7EF4\u90AE\u7BB1",
        endpoint: "ops@example.com",
        hasSecret: false,
        enabled: true,
        failThreshold: 2,
        cooldownMinutes: 5,
        proxyUrl: "",
      },
    ],
    refreshIntegrations: vi.fn().mockResolvedValue(undefined),
    addIntegration: vi.fn().mockResolvedValue(undefined),
    removeIntegration: vi.fn().mockResolvedValue(undefined),
    toggleIntegration: vi.fn().mockResolvedValue(undefined),
    updateIntegration: vi.fn().mockResolvedValue(undefined),
    patchIntegration: vi.fn().mockResolvedValue(undefined),
    testIntegration: vi.fn().mockResolvedValue({
      ok: true,
      message: "\u6D4B\u8BD5\u6210\u529F",
      latencyMs: 20,
    }),
    ...(overrides?.integrations !== undefined ? { integrations: overrides.integrations } : {}),
    ...(overrides?.refreshIntegrations !== undefined ? { refreshIntegrations: overrides.refreshIntegrations } : {}),
  };
}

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

function deliveryStatsResult(partial: Pick<AlertDeliveryStats, "totalSent" | "totalFailed" | "successRate">): AlertDeliveryStats {
  return {
    windowHours: 24,
    byIntegration: [],
    ...partial,
  };
}

type AlertUnreadStats = { total: number; critical: number; warning: number };

function deferredUnreadCounts() {
  const calls: Array<Deferred<AlertUnreadStats>> = [];
  mockGetAlertUnreadCount.mockImplementation(() => {
    const deferred = createDeferred<AlertUnreadStats>();
    calls.push(deferred);
    return deferred.promise;
  });
  return calls;
}

async function renderSettledUnread(initial: AlertUnreadStats) {
  const calls = deferredUnreadCounts();
  createContext();
  const view = render(<NotificationsPage />);
  await waitFor(() => {
    expect(calls.length).toBe(1);
  });
  await act(async () => {
    calls[0]?.resolve(initial);
  });
  await waitFor(() => {
    expect(alertStatCard("待处理告警").value).toHaveTextContent(String(initial.total));
  });
  return { calls, view };
}

function alertStatCard(title: string) {
  const card = screen.getByText(title).closest("[data-tone]");
  if (!(card instanceof HTMLElement)) {
    throw new Error(`missing ${title} stat card`);
  }
  const value = card.querySelector(".tabular-nums");
  if (!(value instanceof HTMLElement)) {
    throw new Error(`missing ${title} stat value`);
  }
  return { card, value };
}

function failureStatParts() {
  const card = screen.getByText("24h 失败任务").closest("[data-tone]");
  if (!(card instanceof HTMLElement)) {
    throw new Error("missing failed task stat card");
  }
  const value = card.querySelector(".tabular-nums");
  if (!(value instanceof HTMLElement)) {
    throw new Error("missing failed task stat value");
  }
  return { card, value };
}

function deferredFailureSummaries() {
  const calls: Array<Deferred<TaskFailureSummary>> = [];
  mockGetTaskFailureSummary.mockImplementation(() => {
    const deferred = createDeferred<TaskFailureSummary>();
    calls.push(deferred);
    return deferred.promise;
  });
  return calls;
}

function deliveryStatParts() {
  const card = screen.getByText("24h 投递失败").closest("[data-tone]");
  if (!(card instanceof HTMLElement)) {
    throw new Error("missing delivery stat card");
  }
  const value = card.querySelector(".tabular-nums");
  if (!(value instanceof HTMLElement)) {
    throw new Error("missing delivery stat value");
  }
  return { card, value };
}

function alertSurfaces() {
  const heading = screen.getByRole("heading", { level: 2, name: "告警列表" });
  const surface = heading.closest("section");
  const mobile = surface?.querySelector(".md\\:hidden");
  const desktop = surface?.querySelector(".hidden.md\\:block");
  if (!(mobile instanceof HTMLElement) || !(desktop instanceof HTMLElement)) {
    throw new Error("missing alert list surfaces");
  }
  return { mobile, desktop };
}

function deliveryHero() {
  const hero = screen.getByRole("heading", { level: 1, name: "告警中心" }).closest("header");
  if (!(hero instanceof HTMLElement)) {
    throw new Error("missing notifications hero");
  }
  return hero;
}

/* ---------- tests ---------- */

const createdSilence: Silence = {
  id: 9,
  name: "created",
  matchNodeId: 42,
  matchCategory: "XR-EXEC",
  matchTags: [],
  startsAt: "2026-10-10T00:00:00.000Z",
  endsAt: "2026-10-10T01:00:00.000Z",
  createdBy: 1,
  note: "",
  createdAt: "",
  updatedAt: "",
};

function matchedNode(id: number, name: string): NodeRecord {
  return {
    id,
    name,
    host: "10.0.0.8",
    address: "10.0.0.8",
    ip: "10.0.0.8",
    port: 22,
    username: "backup",
    authType: "key",
    status: "online",
    tags: [],
    lastSeenAt: "",
    lastBackupAt: "",
  };
}

function quickAlert(partial: {
  id: string;
  nodeId: number;
  errorCode: string;
  message: string;
  sloId?: number | null;
}) {
  return {
    id: partial.id,
    nodeName: partial.nodeId > 0 ? `node-${partial.nodeId}` : "platform",
    nodeId: partial.nodeId,
    taskId: null,
    taskRunId: null,
    sloId: partial.sloId ?? null,
    policyName: "每日备份",
    severity: "warning" as const,
    status: "open" as const,
    errorCode: partial.errorCode,
    message: partial.message,
    triggeredAt: "2026-10-10 01:00:00",
    retryable: false,
  };
}

function showAlerts(items: ReturnType<typeof quickAlert>[]) {
  mockGetAlertsPaginated.mockResolvedValue({
    items,
    total: items.length,
    page: 1,
    pageSize: 20,
  });
}

function bumpAlertRefresh(view: { rerender: (ui: ReactElement) => void }, version: number) {
  sharedRef.current = { ...sharedRef.current, refreshVersion: version };
  view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
}

function rowMore(surface: HTMLElement, message: string) {
  const text = within(surface).getByText(message);
  const row = text.closest("tr") ?? text.closest("div.rounded-lg");
  if (!(row instanceof HTMLElement)) throw new Error(`missing row for ${message}`);
  return within(row).getByRole("button", { name: "更多操作" });
}

async function chooseSilence(user: { click: (target: Element) => Promise<void> }, more: HTMLElement) {
  await user.click(more);
  await user.click(await screen.findByRole("menuitem", { name: "静默此类告警" }));
}

// The provider updates Context identity and the core snapshot together; owner guards compare both.
function syncAuth(next: typeof authRef.current) {
  authRef.current = next;
  rememberAuthIdentity(next.token, next.role);
}

// A real login also advances the session generation.
function setAuth(next: { token: string | null; role: "admin" | "operator" | "viewer" | null }) {
  syncAuth({ ...authRef.current, token: next.token, role: next.role });
  act(() => { bumpAuthSessionGeneration(); });
}

describe("NotificationsPage", () => {
  beforeEach(() => {
    if (isAuthTransitionActive()) clearAuthTransitionBarrier();
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: createMemoryStorage(),
    });
    window.localStorage.clear();
    syncAuth({ token: "test-token", role: "admin" });
    toastSuccessMock.mockReset();
    toastErrorMock.mockReset();
    mockGetAlertsPaginated.mockReset();
    mockAckAlert.mockReset();
    mockResolveAlert.mockReset();
    mockResolveAlertsBulk.mockReset();
    mockGetAlertDeliveries.mockReset();
    mockRetryDelivery.mockReset();
    mockGetAlertUnreadCount.mockReset();
    mockTriggerTask.mockReset();
    mockGetTask.mockReset();
    mockRequestTaskManualTriggerCredentialGrant.mockReset();
    useStepUpActionMock.mockClear();
    useStepUpActionMock.lastAction = undefined;
    useStepUpActionMock.lastOptions = undefined;
    mockGetAlerts.mockReset();
    mockGetTaskFailureSummary.mockReset();
    mockGetNode.mockReset();
    mockCreateSilence.mockReset();
    setupDefaultMocks();
    createContext();
  });

  afterEach(() => {
    if (isAuthTransitionActive()) clearAuthTransitionBarrier();
  });

  it("preserves unresolved alert selection across an external refresh", async () => {
    const user = userEvent.setup();
    const setGlobalSearch = vi.fn();
    const center = (refreshVersion: number) => <MemoryRouter><AlertCenter token="test-token" canWriteAlerts canTriggerTasks canRetryDelivery integrations={[]} globalSearch="" setGlobalSearch={setGlobalSearch} refreshVersion={refreshVersion} /></MemoryRouter>;
    const view = rtlRender(center(0));
    const checkbox = (await screen.findAllByRole("checkbox", { name: "选择节点 node-1 的告警 E_CONN" }))[0];
    await user.click(checkbox);
    view.rerender(center(1));
    await waitFor(() => expect(mockGetAlertsPaginated).toHaveBeenCalledTimes(2));
    expect((await screen.findAllByRole("checkbox", { name: "选择节点 node-1 的告警 E_CONN" }))[0]).toBeChecked();
  });

  it("withdraws rows, total and paging when the list fails, then recovers the same selection in place", async () => {
    const user = userEvent.setup();
    const setGlobalSearch = vi.fn();
    const center = (refreshVersion: number) => <MemoryRouter><AlertCenter token="test-token" canWriteAlerts canTriggerTasks canRetryDelivery integrations={[]} globalSearch="" setGlobalSearch={setGlobalSearch} refreshVersion={refreshVersion} /></MemoryRouter>;
    const name = { name: "选择节点 node-1 的告警 E_CONN" };
    const view = rtlRender(center(0));
    await user.click((await screen.findAllByRole("checkbox", name))[0]);
    expect(screen.getByRole("navigation", { name: "分页导航" })).toBeInTheDocument();

    mockGetAlertsPaginated.mockRejectedValueOnce(new Error("503")).mockRejectedValueOnce(new Error("503"));
    view.rerender(center(1));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("未能读取告警列表");
    expect(screen.queryAllByRole("checkbox")).toHaveLength(0);
    expect(screen.getAllByText("总数未知").length).toBeGreaterThan(0);
    expect(screen.queryByText("共 2 条")).not.toBeInTheDocument();
    expect(screen.queryByRole("navigation", { name: "分页导航" })).not.toBeInTheDocument();
    expect(screen.queryByText("当前筛选条件下没有待处理通知")).not.toBeInTheDocument();
    // Hidden rows must not stay actionable through the bulk bar.
    expect(screen.queryByRole("button", { name: "标记所选告警为已解决" })).not.toBeInTheDocument();
    expect(toastErrorMock).not.toHaveBeenCalled();

    const retry = within(alert).getByRole("button", { name: "重试" });
    await user.click(retry);
    await waitFor(() => expect(mockGetAlertsPaginated).toHaveBeenCalledTimes(3));
    expect(await screen.findByRole("button", { name: "重试" })).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect((await screen.findAllByRole("checkbox", name))[0]).toBeChecked();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("group", { name: "告警列表" })).toHaveFocus();
    expect(screen.getByText("共 2 条")).toBeInTheDocument();
  });

  it("returns to the last page that still has alerts instead of showing an empty list", async () => {
    const user = userEvent.setup();
    mockGetAlertsPaginated.mockImplementation(async (_token: string, query: { page: number }) => (
      query.page === 1 ? { items: defaultAlerts, total: mockGetAlertsPaginated.mock.calls.length === 1 ? 45 : 2, page: 1, pageSize: 20 }
        : { items: [], total: 2, page: query.page, pageSize: 20 }));
    render(<NotificationsPage />);
    await screen.findByText("共 45 条");
    await user.click(screen.getByRole("button", { name: "下一页" }));
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(mockGetAlertsPaginated.mock.calls.map((call) => call[1].page)).toEqual([1, 2, 1]);
    expect((await screen.findAllByText("连接失败")).length).toBeGreaterThan(0);
    expect(screen.queryByText("当前筛选条件下没有待处理通知")).not.toBeInTheDocument();
  });

  it("withdraws delivery records when a reread fails and ignores a slower earlier read", async () => {
    const user = userEvent.setup();
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    const slow = createDeferred<unknown[]>();
    mockGetAlertDeliveries.mockReset().mockReturnValueOnce(slow.promise).mockRejectedValueOnce(new Error("503"))
      .mockResolvedValue([{ id: "delivery-9", alertId: "alert-open", integrationId: "int-1", status: "failed", lastError: "line one\nhttps://host.example/very/long/path", createdAt: "x" }]);
    // The record entry is a direct action on the row.
    const open = screen.getAllByRole("button", { name: "投递记录" })[0];
    await user.click(open);
    expect(open).toHaveAttribute("aria-expanded", "true");
    await user.click(open);
    await user.click(open);
    const alerts = await screen.findAllByRole("alert");
    expect(alerts[0]).toHaveTextContent("未能读取投递记录");
    await act(async () => slow.resolve([]));
    expect(screen.queryByText("暂无投递记录")).not.toBeInTheDocument();
    expect(toastErrorMock).not.toHaveBeenCalled();
    await user.click(within(alerts[0]).getByRole("button", { name: "重试" }));
    expect((await screen.findAllByText("投递 #9")).length).toBeGreaterThan(0);
    // The whole reason stays readable, not a clipped preview.
    expect(screen.getAllByText(/line one\s+https:\/\/host\.example\/very\/long\/path/)[0]).not.toHaveClass("truncate");
  });

  it("does not offer to resend deliveries that policy decided against", async () => {
    const user = userEvent.setup();
    mockGetAlertDeliveries.mockResolvedValue([
      { id: "delivery-1", alertId: "alert-open", integrationId: "int-1", status: "failed", decision: "suppressed", createdAt: "x" },
      { id: "delivery-2", alertId: "alert-open", integrationId: "int-1", status: "failed", decision: "deliver", createdAt: "x" },
    ]);
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "投递记录" })[0]);
    const panel = (await screen.findAllByRole("region", { name: "告警 E_CONN 的投递记录" }))[0];
    expect(await within(panel).findByText(/已由策略决定（suppressed）/)).toBeInTheDocument();
    expect(within(panel).getAllByRole("button", { name: "重发通知" })).toHaveLength(1);
    await user.click(within(panel).getByRole("button", { name: "重发全部失败投递" }));
    await waitFor(() => expect(mockRetryDelivery).toHaveBeenCalledTimes(1));
    expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-2");
  });

  it.each(["viewer", "operator"] as const)("shows a %s the failure reason without suggesting a resend", async (role) => {
    const user = userEvent.setup();
    syncAuth({ token: "test-token", role });
    mockGetAlertDeliveries.mockResolvedValue([
      { id: "delivery-1", alertId: "alert-open", integrationId: "int-1", status: "failed", decision: "deliver", lastError: "SMTP timeout", createdAt: "x" },
    ]);
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "投递记录" })[0]);
    const panel = (await screen.findAllByRole("region", { name: "告警 E_CONN 的投递记录" }))[0];
    expect(await within(panel).findByText("SMTP timeout")).toBeInTheDocument();
    expect(within(panel).getByText("当前为只读权限，可在此查看投递失败原因。")).toBeInTheDocument();
    expect(within(panel).queryByText(/重发/)).not.toBeInTheDocument();
  });

  it("explains in the existing confirmation what a re-run covers", async () => {
    const user = userEvent.setup();
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    const dialog = await screen.findByRole("alertdialog");
    for (const text of ["当前已保存的任务配置重新执行整个任务", "不是只补失败的文件", "不会扩展到同策略的其他节点", "成功或带警告完成，依赖它的下游任务链仍可能按既有规则触发"]) {
      expect(dialog).toHaveTextContent(text);
    }
  });

  it("does not count channels it could not read, and retries only that read", async () => {
    const user = userEvent.setup();
    const refreshIntegrations = vi.fn().mockRejectedValueOnce(new Error("503")).mockResolvedValue(undefined);
    createContext({ refreshIntegrations });
    render(<NotificationsPage />);
    await waitFor(() => expect(alertStatCard("已启用渠道").card).toHaveTextContent("通知渠道加载失败"));
    expect(alertStatCard("已启用渠道").value).toHaveTextContent("—");
    expect(alertStatCard("已启用渠道").card).not.toHaveTextContent("0/0");
    const listReads = mockGetAlertsPaginated.mock.calls.length;
    await user.click(screen.getByRole("button", { name: "重试加载通知渠道" }));
    await waitFor(() => expect(alertStatCard("已启用渠道").value).toHaveTextContent("1/1"));
    expect(alertStatCard("已启用渠道").card).toHaveTextContent("启用不代表每条都发送，还受阈值、冷却和静默规则限制");
    expect(mockGetAlertsPaginated).toHaveBeenCalledTimes(listReads);
  });

  it("opens the failed list above everything else, keeps ordinary paging, and returns focus on close", async () => {
    const user = userEvent.setup();
    const reads: string[] = [];
    server.use(http.get("/api/v1/alerts/failed-deliveries", ({ request }) => {
      reads.push(new URL(request.url).search);
      return HttpResponse.json({ code: 0, message: "ok", data: { window_hours: 24, next_cursor: null, items: [{
        id: 31, alert_id: 7, integration_id: 1, integration_name: "运维邮箱", created_at: "2026-12-30T01:00:00Z", attempt_count: 4, next_retry_at: null,
      }] } });
    }));
    mockGetAlertsPaginated.mockImplementation(async (_token: string, query: { page: number }) => ({ items: defaultAlerts, total: 45, page: query.page, pageSize: 20 }));
    render(<NotificationsPage />);
    await screen.findByText("共 45 条");
    await user.click(screen.getByRole("button", { name: "下一页" }));
    await waitFor(() => expect(mockGetAlertsPaginated).toHaveBeenCalledTimes(2));
    // MemoryRouter starts at "/", so enter through the 24h failure stat card link.
    await waitFor(() => expect(deliveryStatParts().value).toHaveTextContent("1"));
    await user.click(deliveryStatParts().card);
    expect(await screen.findByText("投递 #31")).toBeInTheDocument();
    expect(reads).toEqual(["?hours=24"]);
    const panel = screen.getByRole("region", { name: "失败投递" });
    expect(panel.compareDocumentPosition(screen.getByText("24h 投递失败")) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(within(panel).getByRole("link")).toHaveAttribute("href", "/app/notifications?alert=alert-7");
    expect(mockGetAlertsPaginated).toHaveBeenCalledTimes(2);
    expect(screen.getByText("第 2 页 · 共 45 条")).toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: "返回正常视图" }));
    expect(screen.queryByRole("region", { name: "失败投递" })).not.toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("textbox", { name: "告警关键词筛选" })).toHaveFocus());
  });

  it("links the 24-hour failure statistic to the failed list without repeating a hero badge", async () => {
    render(<NotificationsPage />);
    await waitFor(() => expect(deliveryStatParts().value).toHaveTextContent("1"));
    expect(deliveryStatParts().card).toHaveAttribute("href", "/app/notifications?delivery=failed&hours=24");
    expect(within(deliveryHero()).queryByRole("link", { name: /投递失败/ })).not.toBeInTheDocument();
  });

  it("discards alert responses from the previous token session", async () => {
    let resolveOld: (value: { items: typeof defaultAlerts; total: number }) => void = () => {};
    mockGetAlertsPaginated.mockImplementationOnce(() => new Promise((resolve) => { resolveOld = resolve; }));
    mockGetAlertsPaginated.mockResolvedValueOnce({ items: [defaultAlerts[1]], total: 1 });
    const setGlobalSearch = vi.fn();
    const center = (token: string) => <MemoryRouter><AlertCenter token={token} canWriteAlerts canTriggerTasks canRetryDelivery integrations={[]} globalSearch="" setGlobalSearch={setGlobalSearch} /></MemoryRouter>;
    syncAuth({ token: "old-token", role: "admin" });
    const view = rtlRender(center("old-token"));
    syncAuth({ token: "new-token", role: "admin" });
    view.rerender(center("new-token"));
    expect((await screen.findAllByRole("checkbox", { name: "选择节点 node-2 的告警 E_WARN" }))[0]).toBeInTheDocument();
    await act(async () => { resolveOld({ items: [defaultAlerts[0]], total: 1 }); });
    await waitFor(() => expect(screen.queryByRole("checkbox", { name: "选择节点 node-1 的告警 E_CONN" })).not.toBeInTheDocument());
  });

  it("渲染通知工作台标题和告警数据面", async () => {
    render(<NotificationsPage />);

    expect(
      await screen.findByRole("heading", { level: 1, name: "告警中心" })
    ).toBeInTheDocument();
    await waitFor(() => expect(alertStatCard("待处理告警").value).toHaveTextContent("1"));
    await waitFor(() => expect(alertStatCard("已启用渠道").value).toHaveTextContent("1/1"));
    const statGrid = alertStatCard("待处理告警").card.parentElement;
    expect(statGrid).toHaveClass("xl:grid-cols-5", "[&>:last-child]:col-span-2", "xl:[&>:last-child]:col-span-1");
    expect(within(deliveryHero()).queryByText("1 条待处理")).not.toBeInTheDocument();
    expect(within(deliveryHero()).queryByText("1/1 渠道启用")).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "告警列表" })).toBeInTheDocument();
  });

  it("\u652F\u6301\u591A\u7EF4\u7B5B\u9009\u4E0E\u91CD\u7F6E", async () => {
    const user = userEvent.setup();
    render(<NotificationsPage />);

    // 无关键词筛选时，显示 "共 2 条"
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();

    const [severitySelect, statusSelect] = screen.getAllByRole("combobox");

    // 选择 severity=critical -> 服务端会重新请求
    mockGetAlertsPaginated.mockResolvedValueOnce({
      items: [defaultAlerts[0]],
      total: 1,
      page: 1,
      pageSize: 20,
    });
    await user.selectOptions(severitySelect, "critical");
    expect(await screen.findByText("\u5171 1 \u6761")).toBeInTheDocument();

    // 选择 status=resolved -> 服务端返回空
    mockGetAlertsPaginated.mockResolvedValueOnce({
      items: [],
      total: 0,
      page: 1,
      pageSize: 20,
    });
    await user.selectOptions(statusSelect, "resolved");
    expect(await screen.findByText("\u5171 0 \u6761")).toBeInTheDocument();
    expect(screen.getByText("\u5F53\u524D\u7B5B\u9009\u6761\u4EF6\u4E0B\u6CA1\u6709\u5F85\u5904\u7406\u901A\u77E5")).toBeInTheDocument();

    // 重置筛选
    mockGetAlertsPaginated.mockResolvedValueOnce({
      items: defaultAlerts,
      total: 2,
      page: 1,
      pageSize: 20,
    });
    await user.click(screen.getAllByRole("button", { name: "\u91CD\u7F6E\u7B5B\u9009" })[0]);
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();
  });

  it("支持多选批量恢复未解决告警", async () => {
    const user = userEvent.setup();
    createContext();

    render(<NotificationsPage />);
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();

    await user.click(screen.getAllByRole("checkbox", { name: "\u9009\u62E9\u8282\u70B9 node-1 \u7684\u544A\u8B66 E_CONN" })[0]);
    await user.click(screen.getAllByRole("checkbox", { name: "\u9009\u62E9\u8282\u70B9 node-2 \u7684\u544A\u8B66 E_WARN" })[0]);

    expect(screen.getByText("已选择 2 条未解决告警")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "标记所选告警为已解决" }));

    await waitFor(() => {
      expect(mockResolveAlertsBulk).toHaveBeenCalledWith("test-token", { alertIds: ["alert-open", "alert-acked"] });
    });
    expect(toastSuccessMock).toHaveBeenCalledWith("已将 2 条告警标记为解决");
    expect(mockGetAlertUnreadCount).toHaveBeenCalledTimes(2);
  });

  it("\u652F\u6301\u4ECE\u884C\u83DC\u5355\u786E\u8BA4\u540E\u6062\u590D\u67D0\u8282\u70B9\u672A\u5904\u7406\u544A\u8B66", async () => {
    const user = userEvent.setup();
    createContext();

    render(<NotificationsPage />);
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();

    const moreButtons = screen.getAllByRole("button", { name: "\u66F4\u591A\u64CD\u4F5C" });
    await user.click(moreButtons[0]);
    await user.click(await screen.findByRole("menuitem", { name: "\u89E3\u51B3\u6B64\u8282\u70B9\u672A\u5904\u7406\u544A\u8B66" }));

    expect(await screen.findByRole("alertdialog")).toBeInTheDocument();
    expect(screen.getByText(/确认将节点「node-1」的所有未处理告警标记为已解决/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "标记节点告警为已解决" }));

    await waitFor(() => {
      expect(mockResolveAlertsBulk).toHaveBeenCalledWith("test-token", { nodeId: 1 });
    });
    expect(toastSuccessMock).toHaveBeenCalledWith("节点「node-1」已将 2 条告警标记为解决");
    expect(mockGetAlertUnreadCount).toHaveBeenCalledTimes(2);
  });

  it("\u544A\u8B66\u4E00\u952E\u91CD\u8BD5\u4F1A\u5148\u7533\u8BF7\u4EFB\u52A1\u7EA7\u6388\u6743\uFF0C\u518D\u89E6\u53D1\u4EFB\u52A1", async () => {
    const user = userEvent.setup();
    createContext();

    render(<NotificationsPage />);
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();

    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    const confirmation = await screen.findByRole("alertdialog");
    expect(confirmation).toHaveTextContent("task-101");
    expect(confirmation).toHaveTextContent("node-1");
    await user.click(within(confirmation).getByRole("button", { name: "发起执行" }));

    await waitFor(() => {
      expect(mockRequestTaskManualTriggerCredentialGrant).toHaveBeenCalledWith("test-token", {
        taskId: 101,
        reason: "\u624B\u52A8\u89E6\u53D1\u4EFB\u52A1 #101",
        requestedTtlSeconds: 600,
      }, "step-up-marker");
    });
    expect(useStepUpActionMock.lastAction).toBe(STEP_UP_ACTIONS.taskManualTrigger);
    expect(useStepUpActionMock.lastOptions).toEqual(oneShotStepUpOptions);
    expect(mockTriggerTask).toHaveBeenCalledWith("test-token", 101, "step-up-marker", "100", "200");
    expect(mockGetTask).toHaveBeenCalledTimes(2);
    expect(mockGetTask.mock.invocationCallOrder[0]).toBeLessThan(mockRequestTaskManualTriggerCredentialGrant.mock.invocationCallOrder[0]);
    expect(mockRequestTaskManualTriggerCredentialGrant.mock.invocationCallOrder[0]).toBeLessThan(mockGetTask.mock.invocationCallOrder[1]);
    expect(mockGetTask.mock.invocationCallOrder[1]).toBeLessThan(mockTriggerTask.mock.invocationCallOrder[0]);
    expect(await screen.findByRole("link", { name: "查看本次执行日志" })).toHaveAttribute("href", "/app/logs?task=101&run=1");
  });

  it("does not request a grant when the operator cancels the reviewed task", async () => {
    const user = userEvent.setup();
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "取消" }));
    expect(mockRequestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(mockTriggerTask).not.toHaveBeenCalled();
  });

  it.each([
    ["revision", { revision: "101" }],
    ["node", { nodeId: 2 }],
    ["identity", { id: 202 }],
    ["active run", { hasActiveRun: true }],
    ["paused", { enabled: false }],
    ["policy", { policyEnabled: false }],
    ["policy hook edit", { policyRevision: "201" }],
    ["dependency", { dependsOnTaskId: 5 }],
    ["executor", { executorType: "command" }],
  ] as Array<[string, Partial<TaskRecord>]>) ("does not submit when %s changes after the grant", async (_label, change) => {
      mockGetTask.mockResolvedValueOnce(retryTask()).mockResolvedValueOnce(retryTask(change));
      const user = userEvent.setup();
      render(<NotificationsPage />);
      await screen.findByText("共 2 条");
      await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "发起执行" }));
      expect(await screen.findByText(/当前任务状态无法安全确认或已改变/)).toBeInTheDocument();
      expect(mockRequestTaskManualTriggerCredentialGrant).toHaveBeenCalledTimes(1);
      expect(mockTriggerTask).not.toHaveBeenCalled();
      expect(screen.getAllByRole("link", { name: "查看任务当前状态" })[0]).toHaveAttribute("href", "/app/tasks?taskIds=101");
    });

  it("keeps the reviewed revision across a late storage check and reports a reservation conflict", async () => {
    const task = retryTask({ executorType: "rsync", lastError: "legacy_fallback_blocked" });
    mockGetTask.mockResolvedValue(task);
    const pending = createDeferred<{ issues: [] }>();
    readStorage.mockResolvedValueOnce({ issues: [] }).mockReturnValueOnce(pending.promise);
    mockTriggerTask.mockRejectedValueOnce(Object.assign(new ApiError(409, "changed"), { httpStatus: 409 }));
    const user = userEvent.setup();
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "发起执行" }));
    await waitFor(() => expect(readStorage).toHaveBeenCalledTimes(2));
    expect(mockTriggerTask).not.toHaveBeenCalled();
    await act(async () => pending.resolve({ issues: [] }));
    expect(mockTriggerTask).toHaveBeenCalledWith("test-token", 101, "step-up-marker", "100", "200");
    expect(await screen.findByText(/当前任务状态无法安全确认或已改变/)).toBeVisible();
  });

  it("routes current write-protection evidence to the task without requesting a grant", async () => {
    mockGetTask.mockResolvedValueOnce(retryTask({ executorType: "rsync", status: "success" }));
    readStorage.mockResolvedValueOnce({ issues: [{ code: "backup_blocked", taskIds: [101] }] });
    const user = userEvent.setup();
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    expect(await screen.findByText(/当前任务状态无法安全确认或已改变/)).toBeInTheDocument();
    expect(mockRequestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(mockTriggerTask).not.toHaveBeenCalled();
  });

  it.each(["transport failure", "missing receipt"]) ("reads back but never replays an unconfirmed write: %s", async (failure) => {
    if (failure === "transport failure") mockTriggerTask.mockRejectedValueOnce(new Error("connection lost"));
    else mockTriggerTask.mockResolvedValueOnce({});
    const user = userEvent.setup();
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "发起执行" }));
    expect(await screen.findByText(/执行请求结果未确认/)).toBeInTheDocument();
    await waitFor(() => expect(mockGetTask).toHaveBeenCalledTimes(3));
    expect(mockTriggerTask).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("link", { name: "查看本次执行日志" })).not.toBeInTheDocument();
    const buttons = screen.getAllByRole("button", { name: "重新执行" });
    expect(buttons[0]).toBeDisabled();
    expect(screen.getAllByRole("link", { name: "查看任务当前状态" })[0]).toHaveAttribute("href", "/app/tasks?taskIds=101");
  });

  it("can complete a step-up challenge before the grant and still submits once", async () => {
    const original = useStepUpActionMock.getMockImplementation();
    useStepUpActionMock.mockImplementation(() => async (action: (proof?: string) => Promise<void>) => {
      try { await action(); } catch { await action("step-up-marker"); }
    });
    try {
      mockRequestTaskManualTriggerCredentialGrant.mockRejectedValueOnce(new Error("step-up required"));
      const user = userEvent.setup();
      render(<NotificationsPage />);
      await screen.findByText("共 2 条");
      await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "发起执行" }));
      expect(await screen.findByRole("link", { name: "查看本次执行日志" })).toHaveAttribute("href", "/app/logs?task=101&run=1");
      expect(mockRequestTaskManualTriggerCredentialGrant).toHaveBeenCalledTimes(2);
      expect(mockTriggerTask).toHaveBeenCalledTimes(1);
    } finally {
      if (original) useStepUpActionMock.mockImplementation(original);
    }
  });

  it("does not replay a submitted write if the step-up wrapper invokes its callback again", async () => {
    const original = useStepUpActionMock.getMockImplementation();
    useStepUpActionMock.mockImplementation(() => async (action: (proof?: string) => Promise<void>) => {
      await action("step-up-marker");
      await action("second-proof");
    });
    try {
      mockTriggerTask.mockRejectedValueOnce(new Error("connection lost"));
      const user = userEvent.setup();
      render(<NotificationsPage />);
      await screen.findByText("共 2 条");
      await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
      await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "发起执行" }));
      await screen.findByText(/执行请求结果未确认/);
      await waitFor(() => expect(mockGetTask).toHaveBeenCalledTimes(3));
      expect(mockTriggerTask).toHaveBeenCalledTimes(1);
      expect(mockRequestTaskManualTriggerCredentialGrant).toHaveBeenCalledTimes(1);
    } finally {
      if (original) useStepUpActionMock.mockImplementation(original);
    }
  });

  it.each([
    ["no revision", { revision: "" }],
    ["already active", { hasActiveRun: true }],
    ["wrong task", { id: 202 }],
  ] as Array<[string, Partial<TaskRecord>]>) ("does not request authorization for %s", async (_label, change) => {
    mockGetTask.mockResolvedValueOnce(retryTask(change));
    const user = userEvent.setup();
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    await screen.findByText(/当前任务状态无法安全确认或已改变/);
    expect(mockRequestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(mockTriggerTask).not.toHaveBeenCalled();
  });

  it("does not submit if the task cannot be reread after authorization", async () => {
    mockGetTask.mockResolvedValueOnce(retryTask()).mockRejectedValueOnce(new Error("unavailable"));
    const user = userEvent.setup();
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "发起执行" }));
    await screen.findByText(/当前任务状态无法安全确认或已改变/);
    expect(mockRequestTaskManualTriggerCredentialGrant).toHaveBeenCalledTimes(1);
    expect(mockTriggerTask).not.toHaveBeenCalled();
  });

  it("discards an initial task read after the identity changes", async () => {
    const pending = createDeferred<TaskRecord>();
    mockGetTask.mockReturnValueOnce(pending.promise);
    const user = userEvent.setup();
    const view = render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    syncAuth({ token: "test-token", role: "viewer" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await act(async () => pending.resolve(retryTask()));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(mockRequestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(mockTriggerTask).not.toHaveBeenCalled();
  });

  it("\u6295\u9012\u8BB0\u5F55\u901A\u8FC7\u66F4\u591A\u83DC\u5355\u5C55\u5F00\u4E14\u6309\u9700\u52A0\u8F7D", async () => {
    const user = userEvent.setup();
    createContext();

    render(<NotificationsPage />);
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();

    // 打开第一个告警的更多操作菜单
    // 注意：jsdom 不处理 CSS 媒体查询，mobile + desktop 视图同时渲染，
    // 每个告警在两个视图中各有一个"更多操作"按钮
    const moreButtons = screen.getAllByRole("button", { name: "\u66F4\u591A\u64CD\u4F5C" });
    await user.click(moreButtons[0]);
    await user.click(await screen.findByRole("menuitem", { name: "\u6295\u9012\u8BB0\u5F55" }));

    await waitFor(() => {
      expect(mockGetAlertDeliveries).toHaveBeenCalledWith("test-token", "alert-open");
    });
    // 投递面板在 mobile + desktop 视图中各出现一次
    const panels = screen.getAllByRole("region", { name: "\u544A\u8B66 E_CONN \u7684\u6295\u9012\u8BB0\u5F55" });
    expect(panels.length).toBeGreaterThanOrEqual(1);

    // 再次打开菜单收起投递
    await user.click(moreButtons[0]);
    await user.click(await screen.findByRole("menuitem", { name: "\u6536\u8D77\u6295\u9012" }));
    expect(
      screen.queryAllByRole("region", { name: "\u544A\u8B66 E_CONN \u7684\u6295\u9012\u8BB0\u5F55" })
    ).toHaveLength(0);

    // 再次展开不应重复请求（组件内缓存在 deliveryMap 中）
    await user.click(moreButtons[0]);
    await user.click(await screen.findByRole("menuitem", { name: "\u6295\u9012\u8BB0\u5F55" }));
    await waitFor(() => {
      expect(
        screen.getAllByRole("region", { name: "\u544A\u8B66 E_CONN \u7684\u6295\u9012\u8BB0\u5F55" }).length
      ).toBeGreaterThanOrEqual(1);
    });
    expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(1);
  });
  it("drops old delivery caches and pending errors across token A→B→A", async () => {
    const user = userEvent.setup();
    const oldDelivery = createDeferred<never>();
    mockGetAlertDeliveries.mockReturnValueOnce(oldDelivery.promise);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledWith("test-token", "alert-open"));

    syncAuth({ token: "other-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(screen.queryByRole("region", { name: "告警 E_CONN 的投递记录" })).not.toBeInTheDocument();
    syncAuth({ token: "test-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await act(async () => oldDelivery.reject(new Error("old principal delivery")));
    expect(toastErrorMock).not.toHaveBeenCalled();
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2));
    expect(await screen.findAllByRole("button", { name: "重发通知" })).not.toHaveLength(0);
  });


  it("\u5931\u8D25\u6295\u9012\u652F\u6301\u91CD\u53D1\u5E76\u5237\u65B0\u6295\u9012\u8BB0\u5F55", async () => {
    const user = userEvent.setup();
    createContext();

    render(<NotificationsPage />);
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();

    const moreButtons = screen.getAllByRole("button", { name: "\u66F4\u591A\u64CD\u4F5C" });
    await user.click(moreButtons[0]);
    await user.click(await screen.findByRole("menuitem", { name: "\u6295\u9012\u8BB0\u5F55" }));
    // mobile + desktop 视图各渲染一个"重发通知"按钮
    const retryBtns = await screen.findAllByRole("button", { name: "\u91CD\u53D1\u901A\u77E5" });
    expect(retryBtns.length).toBeGreaterThanOrEqual(1);

    await user.click(retryBtns[0]);

    await waitFor(() => {
      expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-1");
    });
    expect(toastSuccessMock).toHaveBeenCalledWith("通知重发已提交");
    // 重发后会刷新投递记录列表
    await waitFor(() => {
      expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2);
    });
  });

  it("\u5931\u8D25\u6295\u9012\u652F\u6301\u6279\u91CF\u91CD\u53D1\u5E76\u5237\u65B0\u5217\u8868", async () => {
    const user = userEvent.setup();
    createContext();

    render(<NotificationsPage />);
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();

    const moreButtons = screen.getAllByRole("button", { name: "\u66F4\u591A\u64CD\u4F5C" });
    await user.click(moreButtons[0]);
    await user.click(await screen.findByRole("menuitem", { name: "\u6295\u9012\u8BB0\u5F55" }));
    // mobile + desktop 视图各渲染一个"重发全部失败投递"按钮
    const batchRetryBtns = await screen.findAllByRole("button", { name: "\u91CD\u53D1\u5168\u90E8\u5931\u8D25\u6295\u9012" });
    expect(batchRetryBtns.length).toBeGreaterThanOrEqual(1);

    await user.click(batchRetryBtns[0]);

    // 批量重发现在通过 retryDelivery 逐条调用，每条失败投递调用一次
    await waitFor(() => {
      expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-1");
    });
    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
    expect(toastSuccessMock).toHaveBeenCalledWith("批量重发已提交");
    // 批量重发后会刷新投递记录列表
    await waitFor(() => {
      expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2);
    });
  });

  it("keeps scheduled automatic retries out of manual resend, including a batch", async () => {
    const user = userEvent.setup();
    mockGetAlertDeliveries.mockResolvedValue([
      { id: "delivery-auto", alertId: "alert-open", integrationId: "int-1", status: "retrying", nextRetryAt: "2030-01-01T00:00:00Z", createdAt: "2026-02-24 10:01:00" },
      { id: "delivery-scheduled", alertId: "alert-open", integrationId: "int-1", status: "failed", nextRetryAt: "2030-01-01T00:00:00Z", createdAt: "2026-02-24 10:01:00" },
      { id: "delivery-failed", alertId: "alert-open", integrationId: "int-1", status: "failed", createdAt: "2026-02-24 10:01:00" },
    ]);
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    const panel = (await screen.findAllByRole("region", { name: "告警 E_CONN 的投递记录" }))[0];
    const buttons = within(panel).getAllByRole("button", { name: "重发通知" });
    expect(buttons[0]).toBeDisabled();
    expect(buttons[1]).toBeDisabled();
    expect(buttons[2]).toBeEnabled();
    await user.click(within(panel).getByRole("button", { name: "重发全部失败投递" }));
    await waitFor(() => expect(mockRetryDelivery).toHaveBeenCalledTimes(1));
    expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-failed");
  });

  it("rereads an unknown single resend without replaying or offering another resend", async () => {
    const user = userEvent.setup();
    mockRetryDelivery.mockRejectedValueOnce(new Error("connection lost"));
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await user.click((await screen.findAllByRole("button", { name: "重发通知" }))[0]);
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2));
    expect(mockGetAlertDeliveries).toHaveBeenLastCalledWith("test-token", "alert-open");
    expect(toastErrorMock).toHaveBeenCalledWith(expect.stringContaining("重发结果未确认"));
    expect(toastSuccessMock).not.toHaveBeenCalled();
    const buttons = await screen.findAllByRole("button", { name: "重发通知" });
    expect(buttons.every((button) => (button as HTMLButtonElement).disabled)).toBe(true);
    expect(screen.queryByRole("button", { name: "重发全部失败投递" })).not.toBeInTheDocument();
    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
  });

  it("clears an unknown resend when the original delivery is confirmed sent", async () => {
    const user = userEvent.setup();
    const original = { id: "delivery-1", alertId: "alert-open", integrationId: "int-1", status: "failed", attemptCount: 2, createdAt: "2026-02-24 10:01:00" };
    mockGetAlertDeliveries.mockResolvedValueOnce([original]).mockResolvedValueOnce([{ ...original, status: "sent", attemptCount: 3 }]);
    mockRetryDelivery.mockRejectedValueOnce(new Error("connection lost"));
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await user.click((await screen.findAllByRole("button", { name: "重发通知" }))[0]);
    await screen.findAllByText("发送成功");
    expect(screen.queryByText(/重发结果未确认/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "复查投递记录" })).not.toBeInTheDocument();
    expect(mockGetAlertDeliveries).toHaveBeenLastCalledWith("test-token", "alert-open");
    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
  });

  it("rechecks the original delivery after read failure and permits only an explicit resend after a new failed attempt", async () => {
    const user = userEvent.setup();
    const original = { id: "delivery-1", alertId: "alert-open", integrationId: "int-1", status: "failed", attemptCount: 2, createdAt: "2026-02-24 10:01:00" };
    mockGetAlertDeliveries.mockResolvedValueOnce([original]).mockRejectedValueOnce(new Error("read failed"))
      .mockResolvedValueOnce([original]).mockResolvedValueOnce([{ ...original, attemptCount: 3 }]);
    mockRetryDelivery.mockRejectedValueOnce(new Error("connection lost"));
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await user.click((await screen.findAllByRole("button", { name: "重发通知" }))[0]);
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2));
    const recheck = (await screen.findAllByRole("button", { name: "复查投递记录" }))[0];
    await waitFor(() => expect(recheck).toBeEnabled());
    await user.click(recheck);
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(3));
    expect(await screen.findAllByText(/重发结果未确认/)).not.toHaveLength(0);
    await waitFor(() => expect(screen.getAllByRole("button", { name: "复查投递记录" })[0]).toBeEnabled());
    await user.click(screen.getAllByRole("button", { name: "复查投递记录" })[0]);
    await waitFor(() => expect(screen.queryByText(/重发结果未确认/)).not.toBeInTheDocument());
    expect(mockGetAlertDeliveries).toHaveBeenLastCalledWith("test-token", "alert-open");
    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
    const resend = (await screen.findAllByRole("button", { name: "重发通知" }))[0];
    expect(resend).toBeEnabled();
    await user.click(resend);
    await waitFor(() => expect(mockRetryDelivery).toHaveBeenCalledTimes(2));
    expect(mockRetryDelivery).toHaveBeenLastCalledWith("test-token", "delivery-1");
  });

  it("treats a generic 400 receipt error as unknown and rereads the original delivery", async () => {
    const user = userEvent.setup();
    const error = new ApiError(400, "receipt commit failed");
    error.httpStatus = 400;
    mockRetryDelivery.mockRejectedValueOnce(error);
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await user.click((await screen.findAllByRole("button", { name: "重发通知" }))[0]);
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2));
    expect(toastErrorMock).toHaveBeenCalledWith(expect.stringContaining("重发结果未确认"));
    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
  });

  it("discards a late unknown resend after identity changes without rereading or replaying", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<void>();
    mockRetryDelivery.mockReturnValueOnce(pending.promise);
    const view = render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await user.click((await screen.findAllByRole("button", { name: "重发通知" }))[0]);
    syncAuth({ token: "other-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await act(async () => pending.reject(new Error("connection lost")));
    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
    expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(1);
    expect(toastErrorMock).not.toHaveBeenCalled();
    expect(screen.queryByText(/重发结果未确认/)).not.toBeInTheDocument();
  });

  it("separates unknown and rejected batch outcomes and preserves the original targets", async () => {
    const user = userEvent.setup();
    mockGetAlertDeliveries.mockResolvedValue(["a", "b", "c"].map((id) => ({
      id: `delivery-${id}`, alertId: "alert-open", integrationId: "int-1", status: "failed", createdAt: "2026-02-24 10:01:00",
    })));
    const rejection = new ApiError(403, "rejected");
    rejection.httpStatus = 403;
    mockRetryDelivery.mockRejectedValueOnce(new Error("connection lost")).mockRejectedValueOnce(rejection).mockResolvedValueOnce(undefined);
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await user.click((await screen.findAllByRole("button", { name: "重发全部失败投递" }))[0]);
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2));
    expect(mockRetryDelivery.mock.calls.map((call) => call[1])).toEqual(["delivery-a", "delivery-b", "delivery-c"]);
    expect(toastErrorMock).toHaveBeenCalledWith("批量重发：1 已提交，1 已拒绝，1 结果未确认。请核实原投递记录。");
    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect((await screen.findAllByText(/重发结果未确认/)).length).toBeGreaterThan(0);
  });

  it("blocks synchronous cross-entry single and batch resend clicks with one shared in-flight lock", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<void>();
    mockGetAlertDeliveries.mockResolvedValue([
      { id: "delivery-a", alertId: "alert-open", integrationId: "int-1", status: "failed", attemptCount: 1, createdAt: "2026-02-24 10:01:00" },
      { id: "delivery-b", alertId: "alert-open", integrationId: "int-1", status: "failed", attemptCount: 1, createdAt: "2026-02-24 10:01:30" },
    ]);
    mockRetryDelivery.mockReturnValueOnce(pending.promise);
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    const panel = (await screen.findAllByRole("region", { name: "告警 E_CONN 的投递记录" }))[0];
    const single = within(panel).getAllByRole("button", { name: "重发通知" })[0];
    const batch = within(panel).getByRole("button", { name: "重发全部失败投递" });

    act(() => {
      fireEvent.click(single);
      fireEvent.click(batch);
    });
    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
    expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-a");
    await act(async () => pending.resolve(undefined));
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2));
  });

  it("keeps an unknown delivery locked on missing, in-progress, mismatched, or insufficient attempt evidence", async () => {
    const user = userEvent.setup();
    const original = { id: "delivery-1", alertId: "alert-open", integrationId: "int-1", status: "failed", attemptCount: 2, createdAt: "2026-02-24 10:01:00" };
    const error = new ApiError(400, "receipt commit failed");
    error.httpStatus = 400;
    mockGetAlertDeliveries
      .mockResolvedValueOnce([original])
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([{ ...original, status: "retrying", attemptCount: 3 }])
      .mockResolvedValueOnce([{ ...original, alertId: "alert-other", status: "sent", attemptCount: 4 }])
      .mockResolvedValueOnce([{ ...original, attemptCount: 2 }])
      .mockResolvedValueOnce([{ ...original, attemptCount: 1 }])
      .mockResolvedValueOnce([{ id: "delivery-1", alertId: "alert-open", integrationId: "int-1", status: "failed", createdAt: "2026-02-24 10:01:00" }])
      .mockResolvedValueOnce([{ ...original, attemptCount: 3 }]);
    mockRetryDelivery.mockRejectedValueOnce(error);
    render(<NotificationsPage />);
    await screen.findByText("共 2 条");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    const panel = (await screen.findAllByRole("region", { name: "告警 E_CONN 的投递记录" }))[0];
    await user.click(within(panel).getByRole("button", { name: "重发通知" }));
    await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(2));

    for (let read = 3; read <= 7; read += 1) {
      expect(within(panel).getByText(/重发结果未确认/)).toBeInTheDocument();
      const recheck = within(panel).getByRole("button", { name: "复查投递记录" });
      await waitFor(() => expect(recheck).toBeEnabled());
      await user.click(recheck);
      await waitFor(() => expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(read));
    }
    expect(within(panel).getByText(/重发结果未确认/)).toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: "重发通知" })).toBeDisabled();

    const finalRecheck = within(panel).getByRole("button", { name: "复查投递记录" });
    await waitFor(() => expect(finalRecheck).toBeEnabled());
    await user.click(finalRecheck);
    await waitFor(() => expect(within(panel).queryByText(/重发结果未确认/)).not.toBeInTheDocument());
    expect(within(panel).getByRole("button", { name: "重发通知" })).toBeEnabled();
    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
  });

  it("bulk retry fans out across all failed deliveries", async () => {
    const user = userEvent.setup();
    // Seed 2 failed deliveries
    mockGetAlertDeliveries.mockResolvedValue([
      {
        id: "delivery-a",
        alertId: "alert-open",
        integrationId: "int-1",
        status: "failed",
        error: "timeout",
        createdAt: "2026-02-24 10:01:00",
      },
      {
        id: "delivery-b",
        alertId: "alert-open",
        integrationId: "int-1",
        status: "failed",
        error: "connection refused",
        createdAt: "2026-02-24 10:01:30",
      },
    ]);
    mockRetryDelivery.mockResolvedValue(undefined);
    createContext();

    render(<NotificationsPage />);
    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();

    const moreButtons = screen.getAllByRole("button", { name: "\u66F4\u591A\u64CD\u4F5C" });
    await user.click(moreButtons[0]);
    await user.click(await screen.findByRole("menuitem", { name: "\u6295\u9012\u8BB0\u5F55" }));

    const batchRetryBtns = await screen.findAllByRole("button", { name: "\u91CD\u53D1\u5168\u90E8\u5931\u8D25\u6295\u9012" });
    expect(batchRetryBtns.length).toBeGreaterThanOrEqual(1);

    await user.click(batchRetryBtns[0]);

    await waitFor(() => {
      expect(mockRetryDelivery).toHaveBeenCalledTimes(2);
    });
    expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-a");
    expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-b");
    expect(toastSuccessMock).toHaveBeenCalledWith("批量重发已提交");
  });

  it("投递失败统计卡片显示 24h 失败数", async () => {
    createContext();
    render(<NotificationsPage />);
    await waitFor(() => {
      expect(deliveryStatParts().value.textContent).toBe("1");
    });
    const { card } = deliveryStatParts();
    expect(card).toHaveAttribute("data-tone", "warning");
    expect(card).toHaveTextContent("近 24 小时内失败的通知投递数");
    expect(within(deliveryHero()).queryByText("1 条投递失败")).not.toBeInTheDocument();
  });

  it("顶部投递失败在首次和刷新失败时保持未知，恢复后显示数字", async () => {
    const requests: Array<Deferred<AlertDeliveryStats>> = [];
    let mode: "reject" | "defer" = "reject";
    const fetchAlertDeliveryStats = vi.fn(() => {
      if (mode === "reject") {
        return Promise.reject(new Error("stats down"));
      }
      const deferred = createDeferred<AlertDeliveryStats>();
      requests.push(deferred);
      return deferred.promise;
    });
    createContext({ fetchAlertDeliveryStats });
    const view = render(<NotificationsPage />);

    await waitFor(() => {
      expect(deliveryStatParts().card).toHaveAttribute("data-tone", "warning");
    });
    expect(deliveryStatParts().value.textContent).toBe("—");
    expect(deliveryStatParts().card).toHaveTextContent("获取告警投递统计失败");
    expect(deliveryStatParts().card).not.toHaveAttribute("data-tone", "success");

    mode = "defer";
    createContext({ fetchAlertDeliveryStats, refreshVersion: 1 });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(deliveryStatParts().card).toHaveTextContent("加载中...");
      expect(deliveryStatParts().card).not.toHaveTextContent("获取告警投递统计失败");
    });
    expect(deliveryStatParts().value.textContent).toBe("—");
    expect(deliveryStatParts().card).not.toHaveAttribute("data-tone", "success");

    await act(async () => {
      requests.at(-1)?.reject(new Error("refresh down"));
    });
    await waitFor(() => {
      expect(deliveryStatParts().card).toHaveAttribute("data-tone", "warning");
    });
    expect(deliveryStatParts().value.textContent).toBe("—");
    expect(deliveryStatParts().card).toHaveTextContent("获取告警投递统计失败");

    createContext({ fetchAlertDeliveryStats, refreshVersion: 2 });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(deliveryStatParts().card).toHaveTextContent("加载中...");
    });
    await act(async () => {
      requests.at(-1)?.resolve(deliveryStatsResult({ totalSent: 10, totalFailed: 2, successRate: 83.3 }));
    });
    await waitFor(() => {
      expect(deliveryStatParts().value.textContent).toBe("2");
    });
    expect(deliveryStatParts().card).toHaveAttribute("data-tone", "warning");
    expect(deliveryStatParts().card).toHaveTextContent("近 24 小时内失败的通知投递数");
  });

  it("迟到的旧身份投递统计不能写回当前顶部数字", async () => {
    const calls: Array<Deferred<AlertDeliveryStats>> = [];
    const fetchAlertDeliveryStats = vi.fn(() => {
      const deferred = createDeferred<AlertDeliveryStats>();
      calls.push(deferred);
      return deferred.promise;
    });
    syncAuth({ token: "user-a", role: "admin" });
    createContext({ fetchAlertDeliveryStats });
    const view = render(<NotificationsPage />);

    await waitFor(() => {
      expect(calls.length).toBeGreaterThanOrEqual(2);
    });
    const firstGeneration = calls.length;

    syncAuth({ token: "user-b", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(calls.length).toBeGreaterThan(firstGeneration);
    });
    const secondGeneration = calls.length;

    await act(async () => {
      calls.slice(0, firstGeneration).forEach((deferred) => {
        deferred.resolve(deliveryStatsResult({ totalSent: 1, totalFailed: 7, successRate: 12.5 }));
      });
    });
    expect(deliveryStatParts().value.textContent).toBe("—");
    expect(deliveryStatParts().card).toHaveTextContent("加载中...");

    syncAuth({ token: "user-c", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(calls.length).toBeGreaterThan(secondGeneration);
    });

    await act(async () => {
      calls.slice(firstGeneration, secondGeneration).forEach((deferred) => {
        deferred.reject(new Error("old identity failed"));
      });
    });
    expect(deliveryStatParts().value.textContent).toBe("—");
    expect(deliveryStatParts().card).toHaveTextContent("加载中...");
    expect(deliveryStatParts().card).not.toHaveTextContent("获取告警投递统计失败");
    expect(deliveryStatParts().card).not.toHaveAttribute("data-tone", "success");

    await act(async () => {
      calls.at(-1)?.resolve(deliveryStatsResult({ totalSent: 8, totalFailed: 2, successRate: 80 }));
    });
    await waitFor(() => {
      expect(deliveryStatParts().value.textContent).toBe("2");
    });
  });

  it("退出登录后不保留上一身份的投递失败数字", async () => {
    const calls: Array<Deferred<AlertDeliveryStats>> = [];
    const fetchAlertDeliveryStats = vi.fn(() => {
      const deferred = createDeferred<AlertDeliveryStats>();
      calls.push(deferred);
      return deferred.promise;
    });
    createContext({ fetchAlertDeliveryStats });
    const view = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBeGreaterThanOrEqual(2);
    });
    const beforeLogout = calls.length;

    syncAuth({ token: null, role: null });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(deliveryStatParts().value.textContent).toBe("—");
    });

    await act(async () => {
      calls.slice(0, beforeLogout).forEach((deferred) => {
        deferred.resolve(deliveryStatsResult({ totalSent: 3, totalFailed: 4, successRate: 42.9 }));
      });
    });
    expect(deliveryStatParts().value.textContent).toBe("—");
    expect(deliveryStatParts().card).not.toHaveAttribute("data-tone", "success");
    expect(deliveryStatParts().card).toHaveTextContent("暂无可用的投递统计");
    expect(deliveryStatParts().card).not.toHaveTextContent("加载中...");
    expect(fetchAlertDeliveryStats).toHaveBeenCalledTimes(beforeLogout);
  });

  it("失败任务摘要与当前任务状态不一致时以摘要为准", async () => {
    mockGetTaskFailureSummary.mockResolvedValue({ failedTasks: 0, windowHours: 24 });
    createContext();
    render(<NotificationsPage />);

    await waitFor(() => {
      expect(failureStatParts().value.textContent).toBe("0");
    });
    const { card } = failureStatParts();
    expect(card).toHaveAttribute("data-tone", "info");
    expect(card).toHaveTextContent("按任务去重，清理历史后可能减少");
    expect(failureStatParts().value.textContent).not.toBe("1");
    expect(screen.queryByRole("button", { name: "重试失败任务统计" })).not.toBeInTheDocument();
    expect(tasksRef.current.refreshTasks).not.toHaveBeenCalled();
    expect(integrationsRef.current.refreshIntegrations).toHaveBeenCalled();
  });

  it("失败任务摘要未返回时显示加载和破折号", async () => {
    const calls = deferredFailureSummaries();
    createContext();
    render(<NotificationsPage />);

    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("加载中...");
    expect(failureStatParts().card).not.toHaveAttribute("data-tone", "warning");
    expect(screen.queryByRole("button", { name: "重试失败任务统计" })).not.toBeInTheDocument();
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().value.textContent).not.toBe("0");
    expect(failureStatParts().value.textContent).not.toBe("1");
  });

  it("失败任务摘要失败时显示错误、破折号和可操作的重试按钮", async () => {
    const calls = deferredFailureSummaries();
    createContext();
    render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });

    await act(async () => {
      calls[0]?.reject(new Error("summary down"));
    });
    await waitFor(() => {
      expect(failureStatParts().card).toHaveAttribute("data-tone", "warning");
    });
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().value.textContent).not.toBe("1");
    expect(failureStatParts().card).toHaveTextContent("失败任务统计加载失败");
    const retry = screen.getByRole("button", { name: "重试失败任务统计" });
    expect(retry).toHaveTextContent("重试");
    expect(retry).toBeEnabled();
  });

  it("重试失败任务摘要成功后显示新数字", async () => {
    const user = userEvent.setup();
    const calls = deferredFailureSummaries();
    createContext();
    render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });
    await act(async () => {
      calls[0]?.reject(new Error("summary down"));
    });
    await screen.findByRole("button", { name: "重试失败任务统计" });

    await user.click(screen.getByRole("button", { name: "重试失败任务统计" }));
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("加载中...");
    expect(screen.queryByRole("button", { name: "重试失败任务统计" })).not.toBeInTheDocument();
    expect(calls.length).toBe(2);

    await act(async () => {
      calls[1]?.resolve({ failedTasks: 5, windowHours: 24 });
    });
    await waitFor(() => {
      expect(failureStatParts().value.textContent).toBe("5");
    });
    expect(failureStatParts().card).toHaveAttribute("data-tone", "info");
    expect(failureStatParts().card).not.toHaveTextContent("失败任务统计加载失败");
    expect(screen.queryByRole("button", { name: "重试失败任务统计" })).not.toBeInTheDocument();
  });

  it("刷新后立即隐藏上一轮失败任务数字", async () => {
    const calls = deferredFailureSummaries();
    createContext();
    const view = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });
    await act(async () => {
      calls[0]?.resolve({ failedTasks: 3, windowHours: 24 });
    });
    await waitFor(() => {
      expect(failureStatParts().value.textContent).toBe("3");
    });

    createContext({ refreshVersion: 1 });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("加载中...");
    expect(failureStatParts().card).not.toHaveTextContent("按任务去重，清理历史后可能减少");
    expect(calls.length).toBe(2);

    await act(async () => {
      calls[1]?.resolve({ failedTasks: 1, windowHours: 24 });
    });
    await waitFor(() => {
      expect(failureStatParts().value.textContent).toBe("1");
    });
  });

  it("失败任务摘要在 token A→B→A 与迟到结果下不提交旧值", async () => {
    const calls = deferredFailureSummaries();
    syncAuth({ token: "token-a", role: "admin" });
    createContext();
    const view = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });

    syncAuth({ token: "token-b", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(failureStatParts().value.textContent).toBe("—");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });

    syncAuth({ token: "token-a", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(failureStatParts().value.textContent).toBe("—");
    await waitFor(() => {
      expect(calls.length).toBe(3);
    });

    await act(async () => {
      calls[0]?.resolve({ failedTasks: 8, windowHours: 24 });
    });
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("加载中...");

    await act(async () => {
      calls[1]?.reject(new Error("stale token B"));
    });
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("加载中...");
    expect(failureStatParts().card).not.toHaveTextContent("失败任务统计加载失败");
    expect(screen.queryByRole("button", { name: "重试失败任务统计" })).not.toBeInTheDocument();

    await act(async () => {
      calls[2]?.resolve({ failedTasks: 2, windowHours: 24 });
    });
    await waitFor(() => {
      expect(failureStatParts().value.textContent).toBe("2");
    });
    expect(failureStatParts().value.textContent).not.toBe("8");
  });

  it("退出登录后立即隐藏失败任务数字且不提交迟到结果", async () => {
    const calls = deferredFailureSummaries();
    createContext();
    const view = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });
    await act(async () => {
      calls[0]?.resolve({ failedTasks: 6, windowHours: 24 });
    });
    await waitFor(() => {
      expect(failureStatParts().value.textContent).toBe("6");
    });

    createContext({ refreshVersion: 1 });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });

    syncAuth({ token: null, role: null });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("暂无可用的执行历史统计");
    expect(mockGetTaskFailureSummary).toHaveBeenCalledTimes(2);

    await act(async () => {
      calls[1]?.resolve({ failedTasks: 4, windowHours: 24 });
    });
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("暂无可用的执行历史统计");
    expect(failureStatParts().card).not.toHaveTextContent("失败任务统计加载失败");
    expect(mockGetTaskFailureSummary).toHaveBeenCalledTimes(2);
  });

  it("无 token 时不请求失败任务摘要并显示不可用", async () => {
    syncAuth({ token: null, role: null });
    createContext();
    await act(async () => { render(<NotificationsPage />); });

    expect(mockGetTaskFailureSummary).not.toHaveBeenCalled();
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("暂无可用的执行历史统计");
    expect(failureStatParts().card).not.toHaveTextContent("加载中...");
    expect(screen.queryByRole("button", { name: "重试失败任务统计" })).not.toBeInTheDocument();
  });

  it("卸载后迟到的成功或失败结果不会显示在新挂载上", async () => {
    const calls = deferredFailureSummaries();
    const first = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });
    first.unmount();
    await act(async () => {
      calls[0]?.resolve({ failedTasks: 9, windowHours: 24 });
    });

    const second = render(<NotificationsPage />);
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("加载中...");
    expect(failureStatParts().value.textContent).not.toBe("9");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });
    second.unmount();
    await act(async () => {
      calls[1]?.reject(new Error("late reject"));
    });

    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(failureStatParts().value.textContent).toBe("—");
    expect(failureStatParts().card).toHaveTextContent("加载中...");
    expect(failureStatParts().card).not.toHaveTextContent("失败任务统计加载失败");
    expect(failureStatParts().value.textContent).not.toBe("9");
  });

  // 注意：通知方式（IntegrationManager）相关测试已移至 settings-page.channels 中

  it("\u91CD\u7F6E\u7B5B\u9009\u65F6\u4F1A\u540C\u65F6\u6E05\u7A7A\u5168\u5C40\u641C\u7D22\u5E76\u6062\u590D\u544A\u8B66\u5217\u8868", async () => {
    const user = userEvent.setup();
    const setGlobalSearchMock = vi.fn((value: string) => {
      createContext({
        globalSearch: value,
        setGlobalSearch: setGlobalSearchMock,
      });
    });

    // 服务端关键词搜索不匹配时返回空列表
    mockGetAlertsPaginated.mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      pageSize: 20,
    });

    createContext({
      globalSearch: "does-not-match",
      setGlobalSearch: setGlobalSearchMock,
    });

    const view = render(<NotificationsPage />);

    // 服务端返回 0 条，显示空态提示
    expect(await screen.findByText("\u5F53\u524D\u7B5B\u9009\u6761\u4EF6\u4E0B\u6CA1\u6709\u5F85\u5904\u7406\u901A\u77E5")).toBeInTheDocument();

    // 重置筛选
    mockGetAlertsPaginated.mockResolvedValueOnce({
      items: defaultAlerts,
      total: 2,
      page: 1,
      pageSize: 20,
    });
    await user.click(screen.getAllByRole("button", { name: "\u91CD\u7F6E\u7B5B\u9009" })[0]);

    expect(setGlobalSearchMock).toHaveBeenCalledWith("");

    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);

    expect(await screen.findByText("\u5171 2 \u6761")).toBeInTheDocument();
    // mobile + desktop 视图各渲染一次，使用 getAllByText
    expect(screen.getAllByText("\u8FDE\u63A5\u5931\u8D25").length).toBeGreaterThanOrEqual(1);
  });

  it("未读统计未返回时显示破折号和未知态，而不是成功零值", async () => {
    const calls = deferredUnreadCounts();
    createContext();
    render(<NotificationsPage />);

    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("0");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("加载中...");
    expect(alertStatCard("待处理告警").card).not.toHaveAttribute("data-tone", "destructive");
    expect(alertStatCard("严重告警").card).not.toHaveAttribute("data-tone", "warning");
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
  });

  it("未读统计成功后才恢复待处理和严重数量", async () => {
    const calls = deferredUnreadCounts();
    createContext();
    render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });

    await act(async () => {
      calls[0]?.resolve({ total: 4, critical: 1, warning: 2 });
    });

    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("4");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("1");
    expect(alertStatCard("待处理告警").card).toHaveAttribute("data-tone", "destructive");
    expect(alertStatCard("严重告警").card).toHaveAttribute("data-tone", "warning");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("当前待处理的告警数量");
    expect(alertStatCard("严重告警").card).not.toHaveTextContent("当前严重级别的告警数量");
    expect(within(deliveryHero()).queryByText("4 条待处理")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重试告警统计" })).not.toBeInTheDocument();
  });

  it("未读统计失败后重试成功并显示 9/3/6", async () => {
    const user = userEvent.setup();
    const calls = deferredUnreadCounts();
    createContext();
    render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });

    await act(async () => {
      calls[0]?.reject(new Error("unread down"));
    });

    await waitFor(() => {
      expect(alertStatCard("待处理告警").card).toHaveAttribute("data-tone", "warning");
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("告警统计加载失败");

    const retry = screen.getByRole("button", { name: "重试告警统计" });
    expect(retry).toHaveTextContent("重试");
    expect(retry).toBeEnabled();
    await user.click(retry);

    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("加载中...");
    expect(screen.queryByRole("button", { name: "重试告警统计" })).not.toBeInTheDocument();
    expect(calls.length).toBe(2);

    await act(async () => {
      calls[1]?.resolve({ total: 9, critical: 3, warning: 6 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("9");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("3");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
  });

  it("同一 token 刷新后提交 B 的成功 7，再忽略 A 的成功 0 和旧失败", async () => {
    const calls = deferredUnreadCounts();
    createContext();
    const view = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });

    createContext({ refreshVersion: 1 });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });

    await act(async () => {
      calls[1]?.resolve({ total: 7, critical: 2, warning: 5 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("7");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("2");

    await act(async () => {
      calls[0]?.resolve({ total: 0, critical: 0, warning: 0 });
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("7");
    expect(alertStatCard("严重告警").value).toHaveTextContent("2");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("0");

    view.unmount();
    const failureCalls = deferredUnreadCounts();
    createContext({ refreshVersion: 0 });
    const again = render(<NotificationsPage />);
    await waitFor(() => {
      expect(failureCalls.length).toBe(1);
    });
    createContext({ refreshVersion: 1 });
    again.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(failureCalls.length).toBe(2);
    });

    await act(async () => {
      failureCalls[1]?.resolve({ total: 7, critical: 2, warning: 5 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("7");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("2");

    await act(async () => {
      failureCalls[0]?.reject(new Error("old failure"));
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("7");
    expect(alertStatCard("严重告警").value).toHaveTextContent("2");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
    expect(alertStatCard("严重告警").card).not.toHaveTextContent("告警统计加载失败");
    expect(screen.queryByRole("button", { name: "重试告警统计" })).not.toBeInTheDocument();
  });

  it("未读统计在 token A→B→A 下忽略旧成功和旧失败", async () => {
    const calls = deferredUnreadCounts();
    syncAuth({ token: "token-a", role: "admin" });
    createContext();
    const view = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });

    syncAuth({ token: "token-b", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });

    syncAuth({ token: "token-a", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    await waitFor(() => {
      expect(calls.length).toBe(3);
    });

    await act(async () => {
      calls[0]?.resolve({ total: 8, critical: 8, warning: 0 });
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("加载中...");

    await act(async () => {
      calls[1]?.reject(new Error("stale token B"));
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("加载中...");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
    expect(screen.queryByRole("button", { name: "重试告警统计" })).not.toBeInTheDocument();

    await act(async () => {
      calls[2]?.resolve({ total: 2, critical: 1, warning: 1 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("2");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("1");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("8");
  });

  it("退出登录后立即隐藏未读统计且不提交迟到结果", async () => {
    const calls = deferredUnreadCounts();
    createContext();
    const view = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });
    await act(async () => {
      calls[0]?.resolve({ total: 6, critical: 1, warning: 2 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("6");
    });

    createContext({ refreshVersion: 1 });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });

    syncAuth({ token: null, role: null });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("暂无可用的告警统计");
    expect(mockGetAlertUnreadCount).toHaveBeenCalledTimes(2);

    await act(async () => {
      calls[1]?.resolve({ total: 4, critical: 4, warning: 0 });
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("暂无可用的告警统计");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
    expect(mockGetAlertUnreadCount).toHaveBeenCalledTimes(2);
  });

  it("无 token 时不请求未读统计并显示不可用", async () => {
    syncAuth({ token: null, role: null });
    createContext();
    await act(async () => { render(<NotificationsPage />); });

    expect(mockGetAlertUnreadCount).not.toHaveBeenCalled();
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("暂无可用的告警统计");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("加载中...");
    expect(screen.queryByRole("button", { name: "重试告警统计" })).not.toBeInTheDocument();
  });

  it("卸载后迟到的未读成功或失败不会显示在新挂载上", async () => {
    const calls = deferredUnreadCounts();
    const first = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });
    first.unmount();
    await act(async () => {
      calls[0]?.resolve({ total: 9, critical: 9, warning: 0 });
    });

    const second = render(<NotificationsPage />);
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("加载中...");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });
    second.unmount();
    await act(async () => {
      calls[1]?.reject(new Error("late reject"));
    });

    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("加载中...");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
  });

  it("严格模式下 mock 故意忽略 abort，只显示仍有效的未读统计", async () => {
    const calls = deferredUnreadCounts();
    createContext();
    render(<StrictMode><NotificationsPage /></StrictMode>);

    await waitFor(() => {
      expect(calls.length).toBe(2);
    });

    await act(async () => {
      calls[1]?.resolve({ total: 4, critical: 1, warning: 2 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("4");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("1");

    await act(async () => {
      calls[0]?.resolve({ total: 8, critical: 8, warning: 8 });
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("4");
    expect(alertStatCard("严重告警").value).toHaveTextContent("1");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("8");
    expect(alertStatCard("严重告警").value).not.toHaveTextContent("8");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
    expect(screen.queryByRole("button", { name: "重试告警统计" })).not.toBeInTheDocument();
  });

  it("确认告警后未读统计先失效，再显示新的数量", async () => {
    const user = userEvent.setup();
    const { calls } = await renderSettledUnread({ total: 3, critical: 2, warning: 1 });
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();

    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "确认" }));

    await waitFor(() => {
      expect(mockAckAlert).toHaveBeenCalledWith("test-token", "alert-open");
    });
    expect(toastSuccessMock).toHaveBeenCalledWith("告警 E_CONN 已确认");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("加载中...");

    await act(async () => {
      calls[1]?.resolve({ total: 2, critical: 1, warning: 1 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("2");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("1");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
  });

  it("恢复告警后未读统计先失效，再显示新的数量", async () => {
    const user = userEvent.setup();
    const { calls } = await renderSettledUnread({ total: 3, critical: 2, warning: 1 });
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();

    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "标记解决" }));

    await waitFor(() => {
      expect(mockResolveAlert).toHaveBeenCalledWith("test-token", "alert-open");
    });
    expect(toastSuccessMock).toHaveBeenCalledWith("告警 E_CONN 已标记解决");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");

    await act(async () => {
      calls[1]?.resolve({ total: 1, critical: 0, warning: 1 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("1");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("0");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("3");
  });

  it("批量恢复后未读统计先失效，再显示新的数量", async () => {
    const user = userEvent.setup();
    const { calls } = await renderSettledUnread({ total: 5, critical: 2, warning: 3 });
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();

    await user.click(screen.getAllByRole("checkbox", { name: "选择节点 node-1 的告警 E_CONN" })[0]);
    await user.click(screen.getAllByRole("checkbox", { name: "选择节点 node-2 的告警 E_WARN" })[0]);
    expect(screen.getByText("已选择 2 条未解决告警")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "标记所选告警为已解决" }));

    await waitFor(() => {
      expect(mockResolveAlertsBulk).toHaveBeenCalledWith("test-token", { alertIds: ["alert-open", "alert-acked"] });
    });
    expect(toastSuccessMock).toHaveBeenCalledWith("已将 2 条告警标记为解决");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");

    await act(async () => {
      calls[1]?.resolve({ total: 0, critical: 0, warning: 0 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("0");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("0");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
  });

  it("全局刷新与告警确认重叠时只提交当前未读统计", async () => {
    const user = userEvent.setup();
    const { calls, view } = await renderSettledUnread({ total: 4, critical: 1, warning: 1 });
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();

    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "确认" }));
    await waitFor(() => {
      expect(mockAckAlert).toHaveBeenCalledWith("test-token", "alert-open");
    });
    expect(toastSuccessMock).toHaveBeenCalledWith("告警 E_CONN 已确认");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");

    createContext({ refreshVersion: 1 });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(calls.length).toBe(3);
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");

    await act(async () => {
      calls[1]?.resolve({ total: 9, critical: 9, warning: 0 });
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");

    await act(async () => {
      calls[2]?.resolve({ total: 2, critical: 0, warning: 2 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("2");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("0");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("4");
  });

  it("展示 9/3/6 后全局刷新立即未知，当前失败不恢复 9，重试得到新数量", async () => {
    const user = userEvent.setup();
    const calls = deferredUnreadCounts();
    createContext();
    const view = render(<NotificationsPage />);
    await waitFor(() => {
      expect(calls.length).toBe(1);
    });

    await act(async () => {
      calls[0]?.resolve({ total: 9, critical: 3, warning: 6 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("9");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("3");

    createContext({ refreshVersion: 1 });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").card).toHaveTextContent("加载中...");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
    expect(alertStatCard("严重告警").value).not.toHaveTextContent("3");
    await waitFor(() => {
      expect(calls.length).toBe(2);
    });

    await act(async () => {
      calls[1]?.reject(new Error("current unread failed"));
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").card).toHaveTextContent("告警统计加载失败");
    });
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
    expect(alertStatCard("严重告警").value).not.toHaveTextContent("3");

    await user.click(screen.getByRole("button", { name: "重试告警统计" }));
    expect(alertStatCard("待处理告警").value).toHaveTextContent("—");
    expect(alertStatCard("严重告警").value).toHaveTextContent("—");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
    expect(screen.queryByRole("button", { name: "重试告警统计" })).not.toBeInTheDocument();
    await waitFor(() => {
      expect(calls.length).toBe(3);
    });

    await act(async () => {
      calls[2]?.resolve({ total: 2, critical: 1, warning: 1 });
    });
    await waitFor(() => {
      expect(alertStatCard("待处理告警").value).toHaveTextContent("2");
    });
    expect(alertStatCard("严重告警").value).toHaveTextContent("1");
    expect(alertStatCard("待处理告警").value).not.toHaveTextContent("9");
    expect(alertStatCard("严重告警").value).not.toHaveTextContent("3");
    expect(alertStatCard("待处理告警").card).not.toHaveTextContent("告警统计加载失败");
    expect(screen.queryByRole("button", { name: "重试告警统计" })).not.toBeInTheDocument();
  });

  it("lets an operator ack and retry a task from both mobile cards and the desktop table", async () => {
    const user = userEvent.setup();
    syncAuth({ token: "test-token", role: "operator" });
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    const { mobile, desktop } = alertSurfaces();

    expect(within(mobile).getAllByRole("button", { name: "重新执行" })).toHaveLength(2);
    expect(within(mobile).getByRole("checkbox", { name: "选择节点 node-1 的告警 E_CONN" })).toBeInTheDocument();
    expect(within(mobile).queryByRole("checkbox", { name: "选择当前页所有未解决告警" })).not.toBeInTheDocument();
    expect(within(desktop).getAllByRole("button", { name: "重新执行" })).toHaveLength(2);
    expect(within(desktop).getByRole("checkbox", { name: "选择当前页所有未解决告警" })).toBeInTheDocument();
    expect(within(desktop).getByRole("checkbox", { name: "选择节点 node-1 的告警 E_CONN" })).toBeInTheDocument();

    await user.click(within(mobile).getAllByRole("button", { name: "更多操作" })[0]);
    expect(screen.getByRole("menuitem", { name: "确认" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "标记解决" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "解决此节点未处理告警" })).toBeInTheDocument();
    await user.click(screen.getByRole("menuitem", { name: "确认" }));
    await waitFor(() => {
      expect(mockAckAlert).toHaveBeenCalledWith("test-token", "alert-open");
    });
    expect(toastSuccessMock).toHaveBeenCalledWith("告警 E_CONN 已确认");

    // Ack reloads the list and unmounts the previous mobile/desktop nodes.
    await waitFor(() => {
      expect(within(alertSurfaces().desktop).getAllByRole("button", { name: "更多操作" })).toHaveLength(2);
    });
    const { desktop: liveDesktop } = alertSurfaces();

    await user.click(within(liveDesktop).getAllByRole("button", { name: "更多操作" })[0]);
    expect(screen.getByRole("menuitem", { name: "标记解决" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "解决此节点未处理告警" })).toBeInTheDocument();
    await user.click(screen.getByRole("menuitem", { name: "投递记录" }));

    await user.click(within(liveDesktop).getAllByRole("button", { name: "重新执行" })[0]);
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "发起执行" }));
    await waitFor(() => {
      expect(mockRequestTaskManualTriggerCredentialGrant).toHaveBeenCalledWith("test-token", {
        taskId: 101,
        reason: "手动触发任务 #101",
        requestedTtlSeconds: 600,
      }, "step-up-marker");
    });
    expect(mockTriggerTask).toHaveBeenCalledWith("test-token", 101, "step-up-marker", "100", "200");
    expect(mockRequestTaskManualTriggerCredentialGrant.mock.invocationCallOrder[0]).toBeLessThan(
      mockTriggerTask.mock.invocationCallOrder[0],
    );
    expect(await screen.findByRole("link", { name: "查看本次执行日志" })).toHaveAttribute("href", "/app/logs?task=101&run=1");
    expect(mockRetryDelivery).not.toHaveBeenCalled();
  });

  it("hides delivery resend from an operator and does not call retryDelivery", async () => {
    const user = userEvent.setup();
    syncAuth({ token: "test-token", role: "operator" });
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    const { mobile, desktop } = alertSurfaces();

    await user.click(within(mobile).getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    expect((await screen.findAllByRole("region", { name: "告警 E_CONN 的投递记录" })).length).toBeGreaterThan(0);
    expect(mockGetAlertDeliveries).toHaveBeenCalledWith("test-token", "alert-open");
    expect(within(mobile).queryByRole("button", { name: "重发通知" })).not.toBeInTheDocument();
    expect(within(desktop).queryByRole("button", { name: "重发通知" })).not.toBeInTheDocument();
    expect(within(mobile).queryByRole("button", { name: "重发全部失败投递" })).not.toBeInTheDocument();
    expect(within(desktop).queryByRole("button", { name: "重发全部失败投递" })).not.toBeInTheDocument();
    expect(mockRetryDelivery).not.toHaveBeenCalled();
  });

  it("keeps alert reads for a viewer and issues no mutation, step-up, or grant", async () => {
    const user = userEvent.setup();
    syncAuth({ token: "test-token", role: "viewer" });
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(mockGetAlertsPaginated).toHaveBeenCalled();
    const { mobile, desktop } = alertSurfaces();

    expect(within(mobile).queryByRole("checkbox")).not.toBeInTheDocument();
    expect(within(desktop).queryByRole("checkbox")).not.toBeInTheDocument();
    expect(within(mobile).queryByRole("button", { name: "重新执行" })).not.toBeInTheDocument();
    expect(within(desktop).queryByRole("button", { name: "重新执行" })).not.toBeInTheDocument();

    await user.click(within(mobile).getAllByRole("button", { name: "更多操作" })[0]);
    expect(screen.getByRole("menuitem", { name: "投递记录" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "确认" })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "标记解决" })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "解决此节点未处理告警" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("menuitem", { name: "投递记录" }));
    expect((await screen.findAllByRole("region", { name: "告警 E_CONN 的投递记录" })).length).toBeGreaterThan(0);
    expect(mockGetAlertDeliveries).toHaveBeenCalledWith("test-token", "alert-open");

    await user.click(within(mobile).getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "收起投递" }));
    expect(screen.queryByRole("region", { name: "告警 E_CONN 的投递记录" })).not.toBeInTheDocument();

    await user.click(within(desktop).getAllByRole("button", { name: "更多操作" })[0]);
    expect(screen.queryByRole("menuitem", { name: "确认" })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "标记解决" })).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "解决此节点未处理告警" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重发通知" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重发全部失败投递" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "标记所选告警为已解决" })).not.toBeInTheDocument();

    expect(mockAckAlert).not.toHaveBeenCalled();
    expect(mockResolveAlert).not.toHaveBeenCalled();
    expect(mockResolveAlertsBulk).not.toHaveBeenCalled();
    expect(mockRetryDelivery).not.toHaveBeenCalled();
    expect(mockRequestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(mockTriggerTask).not.toHaveBeenCalled();
    expect(useStepUpActionMock.lastAction).toBeUndefined();
  });

  it("treats a null role as read-only", async () => {
    syncAuth({ token: "test-token", role: null });
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(mockGetAlertsPaginated).toHaveBeenCalled();
    const { mobile, desktop } = alertSurfaces();
    expect(within(mobile).queryByRole("checkbox")).not.toBeInTheDocument();
    expect(within(desktop).queryByRole("checkbox")).not.toBeInTheDocument();
    expect(within(mobile).queryByRole("button", { name: "重新执行" })).not.toBeInTheDocument();
    expect(within(desktop).queryByRole("button", { name: "重新执行" })).not.toBeInTheDocument();
    expect(mockAckAlert).not.toHaveBeenCalled();
    expect(mockResolveAlert).not.toHaveBeenCalled();
    expect(mockResolveAlertsBulk).not.toHaveBeenCalled();
    expect(mockRetryDelivery).not.toHaveBeenCalled();
    expect(mockRequestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(mockTriggerTask).not.toHaveBeenCalled();
  });

  it("clears write selection on downgrade and does not restore it when write access returns", async () => {
    const user = userEvent.setup();
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await user.click(screen.getAllByRole("checkbox", { name: "选择节点 node-1 的告警 E_CONN" })[0]);
    expect(screen.getByText("已选择 1 条未解决告警")).toBeInTheDocument();

    syncAuth({ token: "test-token", role: "viewer" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(screen.queryByText("已选择 1 条未解决告警")).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();

    syncAuth({ token: "test-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(screen.queryByText("已选择 1 条未解决告警")).not.toBeInTheDocument();
    // A role change remounts the alert session, so wait for its fresh list.
    for (const box of await screen.findAllByRole("checkbox", { name: "选择节点 node-1 的告警 E_CONN" })) {
      expect(box).not.toBeChecked();
    }
    expect(screen.queryByText("已选择 1 条未解决告警")).not.toBeInTheDocument();
  });

  it("drops a pending ack when the role leaves admin and returns", async () => {
    const user = userEvent.setup();
    const ack = createDeferred<{ id: string; status: string }>();
    mockAckAlert.mockReturnValueOnce(ack.promise);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "确认" }));
    await waitFor(() => {
      expect(mockAckAlert).toHaveBeenCalledWith("test-token", "alert-open");
    });

    syncAuth({ token: "test-token", role: "viewer" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    syncAuth({ token: "test-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await act(async () => {
      ack.resolve({ id: "alert-open", status: "acked" });
    });

    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(toastErrorMock).not.toHaveBeenCalled();
    expect(mockAckAlert).toHaveBeenCalledTimes(1);
  });

  it.each(["operator", "viewer"] as const)("closes a pending node-resolve confirm on downgrade to %s and does not reopen it", async (role) => {
    const user = userEvent.setup();
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "解决此节点未处理告警" }));
    expect(await screen.findByRole("alertdialog")).toBeInTheDocument();

    syncAuth({ token: "test-token", role });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => {
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    });
    expect(mockResolveAlertsBulk).not.toHaveBeenCalled();

    syncAuth({ token: "test-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(mockResolveAlertsBulk).not.toHaveBeenCalled();
  });

  it("cancels node resolve without calling the resolve API", async () => {
    const user = userEvent.setup();
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "解决此节点未处理告警" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "取消" }));
    await waitFor(() => {
      expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    });
    expect(mockResolveAlertsBulk).not.toHaveBeenCalled();
  });

  it("does not trigger a task when the role drops while the grant is pending", async () => {
    const user = userEvent.setup();
    const grant = createDeferred<{ id: number; status: string }>();
    mockRequestTaskManualTriggerCredentialGrant.mockReturnValueOnce(grant.promise);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "发起执行" }));
    await waitFor(() => {
      expect(mockRequestTaskManualTriggerCredentialGrant).toHaveBeenCalledTimes(1);
    });

    syncAuth({ token: "test-token", role: "viewer" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await act(async () => {
      grant.resolve({ id: 1, status: "active" });
    });

    expect(mockTriggerTask).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(toastErrorMock).not.toHaveBeenCalled();
    expect(mockRequestTaskManualTriggerCredentialGrant).toHaveBeenCalledTimes(1);
  });

  it("does not toast a delivery resend that finishes after admin access is lost", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<void>();
    mockRetryDelivery.mockReturnValueOnce(pending.promise);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await user.click((await screen.findAllByRole("button", { name: "重发通知" }))[0]);
    await waitFor(() => {
      expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-1");
    });

    syncAuth({ token: "test-token", role: "operator" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await act(async () => {
      pending.resolve(undefined);
    });

    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(toastErrorMock).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "重发通知" })).not.toBeInTheDocument();
    // The downgraded session remounts without the old panel and does not reopen or re-read it.
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(screen.queryAllByRole("region", { name: "告警 E_CONN 的投递记录" })).toHaveLength(0);
    expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(1);
  });

  it("stops later delivery retries when admin access is lost during the batch", async () => {
    const user = userEvent.setup();
    mockGetAlertDeliveries.mockResolvedValue([
      {
        id: "delivery-a",
        alertId: "alert-open",
        integrationId: "int-1",
        status: "failed",
        error: "timeout",
        createdAt: "2026-02-24 10:01:00",
      },
      {
        id: "delivery-b",
        alertId: "alert-open",
        integrationId: "int-1",
        status: "failed",
        error: "connection refused",
        createdAt: "2026-02-24 10:01:30",
      },
    ]);
    const first = createDeferred<void>();
    mockRetryDelivery.mockImplementation((_token: string, id: string) => {
      if (id === "delivery-a") return first.promise;
      return Promise.resolve();
    });
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "投递记录" }));
    await user.click((await screen.findAllByRole("button", { name: "重发全部失败投递" }))[0]);
    await waitFor(() => {
      expect(mockRetryDelivery).toHaveBeenCalledWith("test-token", "delivery-a");
    });

    syncAuth({ token: "test-token", role: "operator" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await act(async () => {
      first.resolve(undefined);
    });

    expect(mockRetryDelivery).toHaveBeenCalledTimes(1);
    expect(mockRetryDelivery).not.toHaveBeenCalledWith("test-token", "delivery-b");
    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(toastErrorMock).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "重发全部失败投递" })).not.toBeInTheDocument();
    // The downgraded session remounts without the old panel and does not reopen or re-read it.
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(screen.queryAllByRole("region", { name: "告警 E_CONN 的投递记录" })).toHaveLength(0);
    expect(mockGetAlertDeliveries).toHaveBeenCalledTimes(1);
  });

  it("does not grant a task retry when two-factor authentication is disabled", async () => {
    syncAuth({ token: "test-token", role: "operator", totpEnabled: false });
    const user = userEvent.setup();
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();

    await user.click(screen.getAllByRole("button", { name: "重新执行" })[0]);

    expect(mockRequestTaskManualTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(mockTriggerTask).not.toHaveBeenCalled();
    expect(screen.getByRole("link", { name: /stepUp.enableTOTP|启用两步验证|Enable two-factor/ })).toHaveAttribute(
      "href",
      "/app/settings?tab=account",
    );
  });

  it("links admins to channel, silence, and escalation settings", async () => {
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    const hero = screen.getByRole("heading", { level: 1, name: "告警中心" });
    const nav = screen.getByRole("navigation", { name: "告警配置" });
    expect(hero.compareDocumentPosition(nav) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(hero.closest("header")).toContainElement(nav);
    expect(within(nav).getByRole("link", { name: "通知渠道" })).toHaveAttribute("href", "/app/settings?tab=channels");
    expect(within(nav).getByRole("link", { name: "静默规则" })).toHaveAttribute("href", "/app/settings?tab=silences");
    expect(within(nav).getByRole("link", { name: "升级策略" })).toHaveAttribute("href", "/app/settings?tab=escalation");
  });

  it.each(["operator", "viewer"] as const)("hides silence settings and the silence action from %s", async (role) => {
    syncAuth({ token: "test-token", role });
    const user = userEvent.setup();
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(screen.queryByRole("navigation", { name: "告警配置" })).not.toBeInTheDocument();
    const { mobile, desktop } = alertSurfaces();
    await user.click(within(mobile).getAllByRole("button", { name: "更多操作" })[0]);
    expect(screen.queryByRole("menuitem", { name: "静默此类告警" })).not.toBeInTheDocument();
    await user.keyboard("{Escape}");
    await user.click(within(desktop).getAllByRole("button", { name: "更多操作" })[0]);
    expect(screen.queryByRole("menuitem", { name: "静默此类告警" })).not.toBeInTheDocument();
    expect(mockGetNode).not.toHaveBeenCalled();
    expect(mockCreateSilence).not.toHaveBeenCalled();
    expect(mockAckAlert).not.toHaveBeenCalled();
    expect(mockResolveAlert).not.toHaveBeenCalled();
  });

  it("does not open quick silence unless the core identity is still admin", async () => {
    const user = userEvent.setup();
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    rememberAuthIdentity("test-token", "viewer");
    await user.click(screen.getAllByRole("button", { name: "更多操作" })[0]);
    await user.click(await screen.findByRole("menuitem", { name: "静默此类告警" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(mockGetNode).not.toHaveBeenCalled();
    expect(mockCreateSilence).not.toHaveBeenCalled();
  });

  it("unmounts alert actions during an auth transition and does not resume a quick silence after release", async () => {
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    let barrier = 0;
    act(() => {
      barrier = beginAuthTransitionBarrier();
    });
    expect(screen.queryByRole("heading", { level: 2, name: "告警列表" })).not.toBeInTheDocument();
    expect(screen.queryAllByRole("button", { name: "更多操作" })).toHaveLength(0);
    act(() => {
      releaseAuthTransitionBarrier(barrier);
    });
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(mockGetNode).not.toHaveBeenCalled();
    expect(mockCreateSilence).not.toHaveBeenCalled();
  });

  it("creates one fixed silence from the table and replaces the draft from the card", async () => {
    const user = userEvent.setup();
    showAlerts([
      quickAlert({ id: "alert-101", nodeId: 42, errorCode: "XR-EXEC-17", message: "执行失败" }),
      quickAlert({ id: "alert-102", nodeId: 7, errorCode: "XR-VRFY-9", message: "校验失败" }),
    ]);
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    await waitFor(() => expect(mockGetAlertUnreadCount.mock.calls.length).toBeGreaterThan(0));
    const unreadCalls = mockGetAlertUnreadCount.mock.calls.length;
    const listCalls = mockGetAlertsPaginated.mock.calls.length;
    const { mobile, desktop } = alertSurfaces();

    const desktopMore = rowMore(desktop, "执行失败");
    await chooseSilence(user, desktopMore);
    const first = await screen.findByRole("dialog");
    expect(within(first).getByText("#42")).toBeInTheDocument();
    expect(within(first).getByText("XR-EXEC")).toBeInTheDocument();
    expect(await within(first).findByText("node-42")).toBeInTheDocument();
    expect(within(first).getByText("此节点的这一类告警都会静默，不是仅当前这一条。")).toBeInTheDocument();
    expect(within(first).queryByRole("combobox")).not.toBeInTheDocument();
    expect(mockGetNode).toHaveBeenCalledWith("test-token", 42, expect.objectContaining({ signal: expect.any(AbortSignal) }));
    await user.click(within(first).getByRole("button", { name: "创建" }));
    expect(mockCreateSilence).not.toHaveBeenCalled();
    await user.type(within(first).getByLabelText("名称"), "old-draft");
    await user.click(within(first).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(desktopMore).toHaveFocus());
    expect(screen.queryByDisplayValue("old-draft")).not.toBeInTheDocument();

    const mobileMore = rowMore(mobile, "校验失败");
    await chooseSilence(user, mobileMore);
    const replaced = await screen.findByRole("dialog");
    expect(await within(replaced).findByLabelText("名称")).toHaveValue("");
    expect(within(replaced).getByText("#7")).toBeInTheDocument();
    expect(within(replaced).getByText("XR-VRFY")).toBeInTheDocument();
    expect(within(replaced).queryByDisplayValue("old-draft")).not.toBeInTheDocument();
    expect(mockCreateSilence).not.toHaveBeenCalled();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(mobileMore).toHaveFocus());

    await chooseSilence(user, desktopMore);
    const ready = await screen.findByRole("dialog");
    expect(await within(ready).findByLabelText("名称")).toHaveValue("");
    await user.type(within(ready).getByLabelText("名称"), "quiet-exec");
    await user.click(within(ready).getByRole("button", { name: "创建" }));
    await waitFor(() => expect(mockCreateSilence).toHaveBeenCalledTimes(1));
    const payload = mockCreateSilence.mock.calls[0]?.[1] as { endsAt: string; startsAt: string; matchNodeId: number };
    expect(payload).toEqual(expect.objectContaining({
      name: "quiet-exec",
      matchNodeId: 42,
      matchCategory: "XR-EXEC",
      matchTags: [],
    }));
    expect(payload.matchNodeId).not.toBeNull();
    expect(Date.parse(payload.endsAt) - Date.parse(payload.startsAt)).toBe(3_600_000);
    expect(mockAckAlert).not.toHaveBeenCalled();
    expect(mockResolveAlert).not.toHaveBeenCalled();
    expect(mockResolveAlertsBulk).not.toHaveBeenCalled();
    expect(mockGetAlertUnreadCount).toHaveBeenCalledTimes(unreadCalls);
    expect(mockGetAlertsPaginated).toHaveBeenCalledTimes(listCalls);
    expect(toastSuccessMock.mock.calls.some((call) => String(call[0]).includes("静默规则已创建"))).toBe(true);
    const notice = await screen.findByRole("status");
    expect(notice).toHaveTextContent("已创建静默规则。它只影响之后匹配的通知，不会确认或解决当前告警。");
    expect(within(notice).getByRole("link", { name: "查看静默规则" })).toHaveAttribute("href", "/app/settings?tab=silences");
    await waitFor(() => expect(desktopMore).toHaveFocus());
  });

  it("explains unsupported sources without reading a node or creating a rule", async () => {
    const user = userEvent.setup();
    showAlerts([
      quickAlert({ id: "alert-103", nodeId: 0, errorCode: "XR-EXEC-17", message: "平台定时" }),
      quickAlert({ id: "alert-104", nodeId: 42, errorCode: "XR-NODE-1", message: "退役节点" }),
      quickAlert({ id: "alert-105", nodeId: 42, errorCode: "XR-SERVICE-DOWN-123", message: "未知来源" }),
      quickAlert({ id: "alert-106", nodeId: 42, errorCode: "XR-EXEC-17", message: "SLO 来源", sloId: 4 }),
      quickAlert({ id: "alert-107", nodeId: -1, errorCode: "XR-EXEC-17", message: "坏节点" }),
    ]);
    render(<NotificationsPage />);
    expect(await screen.findByText("共 5 条")).toBeInTheDocument();
    const { mobile, desktop } = alertSurfaces();

    const platformMore = rowMore(desktop, "平台定时");
    act(() => { platformMore.focus(); });
    await user.keyboard("{Enter}");
    const platformItem = await screen.findByRole("menuitem", { name: "静默此类告警" });
    act(() => { platformItem.focus(); });
    await user.keyboard("{Enter}");
    const platform = await screen.findByRole("dialog");
    expect(platform).toHaveAccessibleName("无法快捷静默");
    expect(platform).toHaveAccessibleDescription("现有快捷规则不能精确限定该平台来源，不会自动创建跨节点静默");
    expect(within(platform).queryByRole("button", { name: "创建" })).not.toBeInTheDocument();
    expect(within(platform).getByRole("link", { name: "查看静默规则" })).toHaveAttribute("href", "/app/settings?tab=silences");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(platformMore).toHaveFocus());

    const cases = [
      ["退役节点", "这个来源不可靠或尚未支持"],
      ["未知来源", "这个来源不可靠或尚未支持"],
      ["SLO 来源", "这个来源不可靠或尚未支持"],
      ["坏节点", "这个节点不可靠"],
    ] as const;
    for (const [message, reason] of cases) {
      const more = rowMore(mobile, message);
      await chooseSilence(user, more);
      const dialog = await screen.findByRole("dialog");
      expect(within(dialog).getByText(reason, { exact: false })).toBeInTheDocument();
      expect(within(dialog).queryByRole("button", { name: "创建" })).not.toBeInTheDocument();
      await user.click(within(dialog).getAllByRole("button", { name: "关闭" }).at(-1)!);
      await waitFor(() => expect(more).toHaveFocus());
    }
    expect(mockGetNode).not.toHaveBeenCalled();
    expect(mockCreateSilence).not.toHaveBeenCalled();
    expect(mockAckAlert).not.toHaveBeenCalled();
    expect(mockResolveAlert).not.toHaveBeenCalled();
  });

  it("discards the quick draft and ignores a late create after the auth generation changes", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<Silence>();
    mockCreateSilence.mockReturnValueOnce(pending.promise);
    showAlerts([
      quickAlert({ id: "alert-101", nodeId: 42, errorCode: "XR-EXEC-17", message: "执行失败" }),
    ]);
    render(<NotificationsPage />);
    expect(await screen.findByText("共 1 条")).toBeInTheDocument();
    const more = rowMore(alertSurfaces().desktop, "执行失败");
    await chooseSilence(user, more);
    const dialog = await screen.findByRole("dialog");
    await user.type(await within(dialog).findByLabelText("名称"), "kept");
    await user.click(within(dialog).getByRole("button", { name: "创建" }));
    await waitFor(() => expect(mockCreateSilence).toHaveBeenCalledTimes(1));

    act(() => {
      bumpAuthSessionGeneration();
    });
    // The alert center belongs to the old session epoch and remounts without the draft.
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(await screen.findByText("共 1 条")).toBeInTheDocument();
    await act(async () => {
      pending.resolve(createdSilence);
    });

    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(screen.queryByText(/已创建静默规则/)).not.toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(mockCreateSilence).toHaveBeenCalledTimes(1);
    expect(mockAckAlert).not.toHaveBeenCalled();
    expect(mockResolveAlert).not.toHaveBeenCalled();
    expect(mockGetAlertUnreadCount.mock.calls.length).toBeGreaterThan(0);
  });

  it("does not apply a silence that settles after transition or A→B→A", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<Silence>();
    mockCreateSilence.mockReturnValueOnce(pending.promise);
    showAlerts([
      quickAlert({ id: "alert-101", nodeId: 42, errorCode: "XR-EXEC-17", message: "执行失败" }),
    ]);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 1 条")).toBeInTheDocument();
    await chooseSilence(user, rowMore(alertSurfaces().desktop, "执行失败"));
    const dialog = await screen.findByRole("dialog");
    await user.type(await within(dialog).findByLabelText("名称"), "late");
    await user.click(within(dialog).getByRole("button", { name: "创建" }));
    await waitFor(() => expect(mockCreateSilence).toHaveBeenCalledTimes(1));

    let barrier = 0;
    act(() => {
      barrier = beginAuthTransitionBarrier();
    });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    act(() => {
      releaseAuthTransitionBarrier(barrier);
    });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByText(/已创建静默规则/)).not.toBeInTheDocument();

    setAuth({ token: "other-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    setAuth({ token: "test-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(await screen.findByText("共 1 条")).toBeInTheDocument();
    const unreadAfterReturn = mockGetAlertUnreadCount.mock.calls.length;
    await act(async () => {
      pending.resolve(createdSilence);
    });

    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(screen.queryByText(/已创建静默规则/)).not.toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(mockAckAlert).not.toHaveBeenCalled();
    expect(mockResolveAlert).not.toHaveBeenCalled();
    expect(mockResolveAlertsBulk).not.toHaveBeenCalled();
    expect(mockGetAlertUnreadCount).toHaveBeenCalledTimes(unreadAfterReturn);
    expect(mockCreateSilence).toHaveBeenCalledTimes(1);

    await chooseSilence(user, rowMore(alertSurfaces().desktop, "执行失败"));
    expect(await screen.findByLabelText("名称")).toHaveValue("");
  });

  it("does not revive a silence when the same token loses admin and returns", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<Silence>();
    mockCreateSilence.mockReturnValueOnce(pending.promise);
    showAlerts([
      quickAlert({ id: "alert-101", nodeId: 42, errorCode: "XR-EXEC-17", message: "执行失败" }),
    ]);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 1 条")).toBeInTheDocument();
    await waitFor(() => expect(mockGetAlertUnreadCount.mock.calls.length).toBeGreaterThan(0));
    await chooseSilence(user, rowMore(alertSurfaces().mobile, "执行失败"));
    const dialog = await screen.findByRole("dialog");
    await user.type(await within(dialog).findByLabelText("名称"), "downgraded");
    await user.click(within(dialog).getByRole("button", { name: "创建" }));
    await waitFor(() => expect(mockCreateSilence).toHaveBeenCalledTimes(1));

    setAuth({ token: "test-token", role: "operator" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "静默此类告警" })).not.toBeInTheDocument();

    setAuth({ token: "test-token", role: "admin" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    // Each identity reads its own counts; the late silence must not add another read.
    const unreadCalls = mockGetAlertUnreadCount.mock.calls.length;
    await act(async () => {
      pending.resolve(createdSilence);
    });

    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(screen.queryByText(/已创建静默规则/)).not.toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(mockGetAlertUnreadCount).toHaveBeenCalledTimes(unreadCalls);
    expect(mockAckAlert).not.toHaveBeenCalled();
    expect(mockResolveAlert).not.toHaveBeenCalled();
    expect(mockCreateSilence).toHaveBeenCalledTimes(1);

    await chooseSilence(user, rowMore(alertSurfaces().mobile, "执行失败"));
    expect(await screen.findByLabelText("名称")).toHaveValue("");
  });

  it("restores silence focus onto the replaced row for both dialogs", async () => {
    const user = userEvent.setup();
    showAlerts([
      quickAlert({ id: "alert-101", nodeId: 42, errorCode: "XR-EXEC-17", message: "执行失败" }),
      quickAlert({ id: "alert-103", nodeId: 0, errorCode: "XR-EXEC-17", message: "平台定时" }),
    ]);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();

    const supported = rowMore(alertSurfaces().desktop, "执行失败");
    await chooseSilence(user, supported);
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    bumpAlertRefresh(view, 1);
    await waitFor(() => {
      expect(supported.isConnected).toBe(false);
      expect(document.querySelector('[data-silence-focus-scope] button[data-silence-alert="alert-101"]')).toBeInstanceOf(HTMLButtonElement);
    });
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(document.activeElement).toHaveAttribute("data-silence-alert", "alert-101"));
    expect(supported.isConnected).toBe(false);
    expect(document.activeElement).not.toBe(supported);

    const explanation = rowMore(alertSurfaces().desktop, "平台定时");
    await chooseSilence(user, explanation);
    expect(await screen.findByRole("dialog")).toHaveAccessibleName("无法快捷静默");
    bumpAlertRefresh(view, 2);
    await waitFor(() => {
      expect(explanation.isConnected).toBe(false);
      expect(document.querySelector('[data-silence-focus-scope] button[data-silence-alert="alert-103"]')).toBeInstanceOf(HTMLButtonElement);
    });
    await user.click(within(screen.getByRole("dialog")).getAllByRole("button", { name: "关闭" }).at(-1)!);
    await waitFor(() => expect(document.activeElement).toHaveAttribute("data-silence-alert", "alert-103"));
    expect(explanation.isConnected).toBe(false);
    expect(document.activeElement).not.toBe(explanation);
    expect(mockCreateSilence).not.toHaveBeenCalled();
    expect(mockGetNode).not.toHaveBeenCalledWith("test-token", 0, expect.anything());
  });

  it("restores silence focus to the visible trigger when the saved surface is hidden", async () => {
    const user = userEvent.setup();
    showAlerts([
      quickAlert({ id: "alert-101", nodeId: 42, errorCode: "XR-EXEC-17", message: "执行失败" }),
      quickAlert({ id: "alert-103", nodeId: 0, errorCode: "XR-EXEC-17", message: "平台定时" }),
    ]);
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    const { mobile, desktop } = alertSurfaces();

    const supported = rowMore(desktop, "执行失败");
    await chooseSilence(user, supported);
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    // jsdom does not apply breakpoint CSS. Inline display:none is the hidden desktop surface.
    desktop.style.display = "none";
    expect(supported.isConnected).toBe(true);
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "取消" }));
    await waitFor(() => expect(rowMore(mobile, "执行失败")).toHaveFocus());
    expect(supported).not.toHaveFocus();

    desktop.style.display = "";
    const explanation = rowMore(desktop, "平台定时");
    await chooseSilence(user, explanation);
    desktop.style.display = "none";
    expect(explanation.isConnected).toBe(true);
    await user.click(within(screen.getByRole("dialog")).getAllByRole("button", { name: "关闭" }).at(-1)!);
    await waitFor(() => expect(rowMore(mobile, "平台定时")).toHaveFocus());
    expect(explanation).not.toHaveFocus();
    expect(mockCreateSilence).not.toHaveBeenCalled();
  });

  it("restores silence focus to the toolbar when the alert row is gone", async () => {
    const user = userEvent.setup();
    showAlerts([
      quickAlert({ id: "alert-101", nodeId: 42, errorCode: "XR-EXEC-17", message: "执行失败" }),
    ]);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 1 条")).toBeInTheDocument();
    await chooseSilence(user, rowMore(alertSurfaces().desktop, "执行失败"));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    mockGetAlertsPaginated.mockResolvedValue({ items: [], total: 0, page: 1, pageSize: 20 });
    bumpAlertRefresh(view, 1);
    await waitFor(() => expect(screen.queryByRole("button", { name: "更多操作" })).not.toBeInTheDocument());
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "取消" }));
    await waitFor(() => {
      const fallback = document.querySelector("[data-silence-focus-fallback]");
      expect(fallback).toContainElement(document.activeElement as HTMLElement);
    });
  });

  it("shows the admin's unread restore results apart from alert counts", async () => {
    const planId = "c".repeat(32);
    const jobId = "d".repeat(32);
    server.use(http.get("/api/v1/recovery-jobs/notifications", () => HttpResponse.json({
      code: 0,
      message: "ok",
      data: {
        schema_version: 1,
        unread_count: 1,
        items: [{ job_id: jobId, plan_id: planId, outcome: "files_success", created_at: new Date().toISOString() }],
      },
    })));

    render(<NotificationsPage />);

    const card = await screen.findByRole("region", { name: "恢复结果" });
    expect(await within(card).findByText("文件已恢复")).toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "查看恢复结果：文件已恢复，作业 dddddddd" })).toBeInTheDocument();
    // Unread alert totals stay the alert service's numbers; restore results never add to them.
    await waitFor(() => expect(alertStatCard("待处理告警").value).toHaveTextContent(/^1$/));
    // Unread restore results are pinned before stat cards and the alert list.
    const statCard = alertStatCard("待处理告警").card;
    const alertHeading = screen.getByRole("heading", { level: 2, name: "告警列表" });
    expect(card.compareDocumentPosition(statCard) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(statCard.compareDocumentPosition(alertHeading) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
  });

  it("places empty restore results and delivery stats after the alert list", async () => {
    render(<NotificationsPage />);
    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    const statCard = alertStatCard("待处理告警").card;
    const alertHeading = screen.getByRole("heading", { level: 2, name: "告警列表" });
    const recoveryCard = await screen.findByRole("region", { name: "恢复结果" });
    const deliveryStats = screen.getByRole("button", { name: /投递统计/ });
    expect(statCard.compareDocumentPosition(alertHeading) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(alertHeading.compareDocumentPosition(recoveryCard) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(alertHeading.compareDocumentPosition(deliveryStats) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
  });

  it.each(["operator", "viewer"] as const)("never reads restore results for %s", async (role) => {
    let calls = 0;
    server.use(http.get("/api/v1/recovery-jobs/notifications", () => {
      calls += 1;
      return HttpResponse.json({ code: 0, message: "ok", data: { schema_version: 1, unread_count: 0, items: [] } });
    }));
    syncAuth({ token: "test-token", role });

    render(<NotificationsPage />);

    expect(await screen.findByText("共 2 条")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "恢复结果" })).not.toBeInTheDocument();
    expect(calls).toBe(0);
  });

  it("does not restore silence focus for an identity that no longer owns the dialog", async () => {
    const user = userEvent.setup();
    showAlerts([
      quickAlert({ id: "alert-103", nodeId: 0, errorCode: "XR-EXEC-17", message: "平台定时" }),
    ]);
    const view = render(<NotificationsPage />);
    expect(await screen.findByText("共 1 条")).toBeInTheDocument();
    const more = rowMore(alertSurfaces().desktop, "平台定时");
    await chooseSilence(user, more);
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    setAuth({ token: "test-token", role: "operator" });
    view.rerender(<MemoryRouter><NotificationsPage /></MemoryRouter>);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 0));
    });
    expect(more).not.toHaveFocus();
    expect(document.activeElement).not.toHaveAttribute("data-silence-alert");
    expect(mockCreateSilence).not.toHaveBeenCalled();
  });

  it.each(["target-first", "list-first"] as const)(
    "excludes an out-of-list targeted alert from select-all and bulk resolve (%s)",
    async (order) => {
      const user = userEvent.setup();
      const originalScrollIntoView = Element.prototype.scrollIntoView;
      Element.prototype.scrollIntoView = vi.fn();
      try {
      const targetAlert = quickAlert({ id: "alert-901", nodeId: 9, errorCode: "PINNED_ERR", message: "额外定位告警" });
      const listAlert = quickAlert({ id: "alert-101", nodeId: 1, errorCode: "LIST_ERR", message: "列表告警" });

      let resolveList!: (value: { items: typeof listAlert[]; total: number; page: number; pageSize: number }) => void;
      let resolveTarget!: (value: typeof targetAlert) => void;
      mockGetAlertsPaginated.mockImplementationOnce(
        () => new Promise((resolve) => { resolveList = resolve; }),
      );
      vi.mocked(apiClient.getAlert).mockImplementationOnce(
        () => new Promise((resolve) => { resolveTarget = resolve; }),
      );
      mockResolveAlertsBulk.mockResolvedValueOnce({ resolvedCount: 1 });

      rtlRender(
        <MemoryRouter initialEntries={["/app/notifications?alert=901"]}>
          <NotificationsPage />
        </MemoryRouter>,
      );

      await waitFor(() => {
        expect(resolveList).toBeDefined();
        expect(resolveTarget).toBeDefined();
      });

      if (order === "target-first") {
        await act(async () => {
          resolveTarget(targetAlert);
        });
        await screen.findAllByText("额外定位告警");
        await act(async () => {
          resolveList({ items: [listAlert], total: 1, page: 1, pageSize: 20 });
        });
      } else {
        await act(async () => {
          resolveList({ items: [listAlert], total: 1, page: 1, pageSize: 20 });
        });
        await screen.findAllByText("列表告警");
        await act(async () => {
          resolveTarget(targetAlert);
        });
      }

      const desktop = alertSurfaces().desktop;
      expect((await within(desktop).findAllByText("额外定位告警")).length).toBeGreaterThan(0);
      expect((await within(desktop).findAllByText("列表告警")).length).toBeGreaterThan(0);

      const pinnedCheckbox = within(desktop).getByRole("checkbox", { name: /PINNED_ERR/ });
      expect(pinnedCheckbox).toBeDisabled();
      expect(pinnedCheckbox).toHaveAttribute("aria-checked", "false");

      const selectAll = within(desktop).getByRole("checkbox", { name: "选择当前页所有未解决告警" });
      await user.click(selectAll);
      expect(pinnedCheckbox).toHaveAttribute("aria-checked", "false");

      await user.click(screen.getByRole("button", { name: "标记所选告警为已解决" }));
      await waitFor(() => {
        expect(mockResolveAlertsBulk).toHaveBeenCalledWith("test-token", { alertIds: ["alert-101"] });
      });
      } finally {
        Element.prototype.scrollIntoView = originalScrollIntoView;
      }
    },
  );
});
