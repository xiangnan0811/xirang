import "@testing-library/jest-dom/vitest";
import { StrictMode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { toast } from "@/components/ui/toast-sonner";
import { StepUpPrerequisiteError } from "@/lib/step-up-prerequisite";
import { taskPreviewConnectEligibility } from "./tasks-page.utils";
import { TasksPage } from "./tasks-page";

const confirmMock = vi.fn().mockResolvedValue(true);
const cancelPendingMock = vi.fn();
const navigateMock = vi.fn();
const { apiClientMock, authRef, withStepUpMock, useStepUpActionMock, clearStepUpProofMock, oneShotStepUpOptions } = vi.hoisted(() => {
  const clearStepUpProofMock = vi.fn();
  const withStepUpMock = vi.fn((action: (proof?: string) => Promise<unknown>) => action("step-up-marker"));
  const stepUpHookMock = vi.fn((stepUpAction?: unknown, options?: unknown) => {
    stepUpHookMock.lastAction = stepUpAction;
    stepUpHookMock.lastOptions = options;
    return withStepUpMock;
  }) as ReturnType<typeof vi.fn> & { lastAction?: unknown; lastOptions?: unknown };

  return {
    apiClientMock: {
      requestTaskBatchTriggerCredentialGrant: vi.fn(),
      batchTriggerTasks: vi.fn(),
      queryTaskStatistics: vi.fn(),
    },
    authRef: {
      current: {
        token: "test-token",
        username: "admin",
        role: "admin" as "admin" | "operator" | "viewer" | null,
        logout: vi.fn(),
      } as {
        token: string;
        username: string;
        role: "admin" | "operator" | "viewer" | null;
        logout: () => void;
        totpEnabled?: boolean;
        authTransitioning?: boolean;
      },
    },
    withStepUpMock,
    clearStepUpProofMock,
    useStepUpActionMock: stepUpHookMock,
    oneShotStepUpOptions: { persist: false, reuseCached: false },
  };
});

const sharedRef: { current: Record<string, unknown> } = { current: {} };
const nodesRef: { current: Record<string, unknown> } = { current: {} };
const tasksRef: { current: Record<string, unknown> } = { current: {} };
const policiesRef: { current: Record<string, unknown> } = { current: {} };

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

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

function legacyRsyncTask(id: number, name: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    name,
    policyName: name,
    nodeId: 1,
    nodeName: "node-prod-1",
    status: "success" as const,
    progress: 100,
    startedAt: "-",
    speedMbps: 0,
    executorType: "rsync" as const,
    rsyncPublication: {
      mode: "legacy_mutable" as const,
      state: "legacy" as const,
      reasonCode: "legacy" as const,
      capabilityRevision: 1,
      taskRevision: "1",
      seedFullCopyRequired: false,
    },
    ...overrides,
  };
}

function previewConnectName(name: string) {
  return `文件预览 接入或刷新任务 ${name} 的文件预览`;
}

function expectVisiblePreviewLabel(action: HTMLElement) {
  const visibleLabel = within(action).getByText("文件预览", { exact: true });
  expect(visibleLabel).not.toHaveClass("sr-only");
  expect(action).toHaveAccessibleName(/^文件预览 /);
}

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>(
    "react-router-dom"
  );
  return {
    ...actual,
    useNavigate: () => navigateMock,
  };
});

vi.mock("@/context/shared-context.hooks", () => ({
  useSharedContext: () => sharedRef.current,
}));
vi.mock("@/context/nodes-context.hooks", () => ({
  useNodesContext: () => nodesRef.current,
}));
vi.mock("@/context/tasks-context.hooks", () => ({
  useTasksContext: () => tasksRef.current,
}));
vi.mock("@/context/policies-context.hooks", () => ({
  usePoliciesContext: () => policiesRef.current,
}));

vi.mock("@/hooks/use-confirm", () => ({
  useConfirm: () => ({
    confirm: confirmMock,
    dialog: null,
    cancelPending: cancelPendingMock,
  }),
}));

vi.mock("@/components/task-create-dialog", () => ({
  TaskCreateDialog: () => null,
  TaskEditorDialog: ({ open, onCreate, onUpdate, editingTask, onOpenChange }: {
    open: boolean;
    onCreate?: (input: Record<string, unknown>) => Promise<void>;
    onUpdate?: (input: Record<string, unknown>) => Promise<void>;
    editingTask?: { id: number; name?: string } | null;
    onOpenChange?: (open: boolean) => void;
  }) => {
    if (!open) return null;
    if (editingTask) {
      return (
        <div data-testid="edit-dialog">
          <span data-testid="editing-task-id">{editingTask.id}</span>
          <button
            data-testid="edit-save-btn"
            onClick={() => void onUpdate?.({ expectedRevision: "1", name: "新名称" })}
          >
            保存
          </button>
          <button type="button" data-testid="edit-close-btn" onClick={() => onOpenChange?.(false)}>
            关闭
          </button>
        </div>
      );
    }
    return (
      <div data-testid="create-dialog">
        <button
          data-testid="create-save-btn"
          onClick={() => void onCreate?.({ name: "新任务", nodeId: 1 })}
        >
          创建
        </button>
        <button type="button" data-testid="create-close-btn" onClick={() => onOpenChange?.(false)}>
          关闭
        </button>
      </div>
    );
  },
}));

type MockDialogProps = {
  open: boolean;
  task: { id: number } | null;
  onOpenChange: (open: boolean) => void;
  onCloseAutoFocus?: (event: Event) => void;
  onConnectPreview?: () => boolean;
};

// Closing mirrors Radix: the dialog closes, then its close-autofocus hook may redirect focus.
function closeMockDialog({ onOpenChange, onCloseAutoFocus }: MockDialogProps) {
  onOpenChange(false);
  onCloseAutoFocus?.(new Event("focus", { cancelable: true }));
}

vi.mock("@/components/task-rsync-versioning-dialog", () => ({
  TaskRsyncVersioningDialog: (props: MockDialogProps) => (
    props.open ? (
      <div data-testid="rsync-versioning-dialog">
        {props.task?.id}
        <button type="button" onClick={() => closeMockDialog(props)}>mock close versioning</button>
        {props.onConnectPreview ? (
          <button type="button" onClick={() => props.onConnectPreview?.()}>mock handoff to preview</button>
        ) : null}
      </div>
    ) : null
  ),
}));

vi.mock("@/components/task-rclone-versioning-dialog", () => ({
  TaskRcloneVersioningDialog: ({ open, task }: { open: boolean; task: { id: number } | null }) => (
    open ? <div data-testid="rclone-versioning-dialog">{task?.id}</div> : null
  ),
}));

vi.mock("@/components/task-preview-connect-dialog", () => ({
  TaskPreviewConnectDialog: (props: MockDialogProps) => (
    props.open ? (
      <div data-testid="task-preview-connect-dialog">
        {props.task?.id}
        <button type="button" onClick={() => closeMockDialog(props)}>mock close preview</button>
      </div>
    ) : null
  ),
}));

vi.mock("@/components/task-run-history", () => ({
  TaskRunHistory: () => <div data-testid="task-run-history">历史记录</div>,
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: apiClientMock,
}));

vi.mock("@/hooks/use-step-up-action", () => ({
  useStepUpAction: useStepUpActionMock,
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ ...authRef.current, clearStepUpProof: clearStepUpProofMock }),
}));

function createContext(overrides?: Record<string, unknown>) {
  sharedRef.current = {
    loading: false,
    globalSearch: "",
    setGlobalSearch: vi.fn(),
    warning: null,
    lastSyncedAt: "",
    refreshVersion: 0,
    refresh: vi.fn(),
    overview: {},
    fetchOverviewTraffic: vi.fn(),
    ...(overrides?.globalSearch !== undefined ? { globalSearch: overrides.globalSearch } : {}),
    ...(overrides?.setGlobalSearch !== undefined ? { setGlobalSearch: overrides.setGlobalSearch } : {}),
    ...(overrides?.loading !== undefined ? { loading: overrides.loading } : {}),
  };
  nodesRef.current = {
    nodes: [{ id: 1, name: "node-prod-1" }, { id: 2, name: "node-dr-2" }],
    refreshNodes: vi.fn().mockResolvedValue(undefined),
    nodesLoading: false,
    nodesError: null,
    nodesLoaded: true,
    createNode: vi.fn(),
    updateNode: vi.fn(),
    deleteNode: vi.fn(),
    deleteNodes: vi.fn(),
    testNodeConnection: vi.fn(),
    triggerNodeBackup: vi.fn(),
    ...(overrides?.nodes !== undefined ? { nodes: overrides.nodes } : {}),
    ...(overrides?.refreshNodes !== undefined ? { refreshNodes: overrides.refreshNodes } : {}),
  };
  tasksRef.current = {
    tasks: [
      {
        id: 101,
        name: "每日备份任务",
        policyId: 1,
        policyName: "每日备份",
        nodeId: 1,
        nodeName: "node-prod-1",
        status: "failed" as const,
        progress: 20,
        startedAt: "2026-02-24 10:00:00",
        nextRunAt: "2026-02-24 22:00:00",
        errorCode: "E_CONN",
        lastError: "连接失败",
        cronSpec: "0 0 * * *",
        speedMbps: 32,
      },
      {
        id: 102,
        name: "手动同步",
        policyId: 2,
        policyName: "每小时备份",
        nodeId: 2,
        nodeName: "node-dr-2",
        status: "success" as const,
        progress: 100,
        startedAt: "2026-02-24 09:30:00",
        nextRunAt: "2026-02-24 10:30:00",
        speedMbps: 64,
      },
    ],
    createTask: vi.fn().mockResolvedValue(201),
    updateTask: vi.fn().mockResolvedValue(undefined),
    deleteTask: vi.fn().mockResolvedValue(undefined),
    triggerTask: vi.fn().mockResolvedValue(undefined),
    cancelTask: vi.fn().mockResolvedValue(undefined),
    retryTask: vi.fn().mockResolvedValue(undefined),
    refreshTasks: vi.fn().mockResolvedValue(undefined),
    tasksLoading: false,
    tasksError: null,
    tasksLoaded: true,
    pauseTask: vi.fn().mockResolvedValue(undefined),
    resumeTask: vi.fn().mockResolvedValue(undefined),
    skipNextTask: vi.fn().mockResolvedValue(undefined),
    refreshTask: vi.fn().mockResolvedValue(undefined),
    fetchTaskLogs: vi.fn().mockResolvedValue([]),
    ...(overrides?.tasks !== undefined ? { tasks: overrides.tasks } : {}),
    ...(overrides?.createTask !== undefined ? { createTask: overrides.createTask } : {}),
    ...(overrides?.updateTask !== undefined ? { updateTask: overrides.updateTask } : {}),
    ...(overrides?.deleteTask !== undefined ? { deleteTask: overrides.deleteTask } : {}),
    ...(overrides?.triggerTask !== undefined ? { triggerTask: overrides.triggerTask } : {}),
    ...(overrides?.cancelTask !== undefined ? { cancelTask: overrides.cancelTask } : {}),
    ...(overrides?.retryTask !== undefined ? { retryTask: overrides.retryTask } : {}),
    ...(overrides?.pauseTask !== undefined ? { pauseTask: overrides.pauseTask } : {}),
    ...(overrides?.resumeTask !== undefined ? { resumeTask: overrides.resumeTask } : {}),
    ...(overrides?.skipNextTask !== undefined ? { skipNextTask: overrides.skipNextTask } : {}),
    ...(overrides?.refreshTasks !== undefined ? { refreshTasks: overrides.refreshTasks } : {}),
  };
  policiesRef.current = {
    policies: [],
    refreshPolicies: vi.fn().mockResolvedValue(undefined),
    policiesLoading: false,
    policiesError: null,
    policiesLoaded: true,
    createPolicy: vi.fn(),
    updatePolicy: vi.fn(),
    deletePolicy: vi.fn(),
    togglePolicy: vi.fn(),
    updatePolicySchedule: vi.fn(),
    ...(overrides?.policies !== undefined ? { policies: overrides.policies } : {}),
    ...(overrides?.refreshPolicies !== undefined ? { refreshPolicies: overrides.refreshPolicies } : {}),
  };
}

describe("TasksPage", () => {
  beforeEach(() => {
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: createMemoryStorage(),
    });
    window.localStorage.clear();
    confirmMock.mockClear();
    cancelPendingMock.mockClear();
    navigateMock.mockReset();
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockReset();
    apiClientMock.batchTriggerTasks.mockReset();
    apiClientMock.queryTaskStatistics.mockReset();
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockResolvedValue([{ id: 1, status: "active" }]);
    apiClientMock.batchTriggerTasks.mockResolvedValue({ successCount: 2, total: 2 });
    apiClientMock.queryTaskStatistics.mockImplementation(async (_token: string, query: { metric: string }) => {
      const value = query.metric === "task.success_rate" ? 0.75 : query.metric === "task.throughput" ? 20 : 1500;
      return {
        series: [{ name: "全部任务", points: [{ ts: "2026-04-21T10:00:00.000Z", value }] }],
        stepSeconds: 900,
        truncated: false,
      };
    });
    withStepUpMock.mockClear();
    withStepUpMock.mockImplementation((action: (proof?: string) => Promise<unknown>) => action("step-up-marker"));
    useStepUpActionMock.mockClear();
    clearStepUpProofMock.mockReset();
    useStepUpActionMock.lastAction = undefined;
    useStepUpActionMock.lastOptions = undefined;
    authRef.current = {
      token: "test-token",
      username: "admin",
      role: "admin",
      totpEnabled: true,
      authTransitioning: false,
      logout: vi.fn(),
    };
    createContext();
  });

  it("shares strict preview-connect eligibility across task layouts", () => {
    const legacyRsync = {
      id: 701,
      name: "Legacy Rsync",
      policyName: "Legacy Rsync",
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "success" as const,
      progress: 100,
      startedAt: "-",
      speedMbps: 0,
      enabled: false,
      executorType: "rsync" as const,
      rsyncPublication: {
        mode: "legacy_mutable" as const,
        state: "legacy" as const,
        reasonCode: "legacy" as const,
        capabilityRevision: 1,
        taskRevision: "1",
        seedFullCopyRequired: false,
      },
    };

    expect(taskPreviewConnectEligibility(legacyRsync, true)).toEqual({ visible: true, disabled: false });
    expect(taskPreviewConnectEligibility({ ...legacyRsync, status: "running" }, true)).toEqual({ visible: true, disabled: true });
    expect(taskPreviewConnectEligibility({ ...legacyRsync, status: "retrying" }, true)).toEqual({ visible: true, disabled: true });
    expect(taskPreviewConnectEligibility({ ...legacyRsync, hasActiveRun: true }, true)).toEqual({ visible: true, disabled: true });
    expect(taskPreviewConnectEligibility(legacyRsync, false).visible).toBe(false);
    expect(taskPreviewConnectEligibility({
      ...legacyRsync,
      rsyncPublication: { ...legacyRsync.rsyncPublication, mode: "versioned_hardlink" },
    }, true).visible).toBe(false);
    expect(taskPreviewConnectEligibility({
      ...legacyRsync,
      rsyncPublication: {
        ...legacyRsync.rsyncPublication,
        state: "blocked",
        reasonCode: "unsupported",
      },
    }, true).visible).toBe(false);
    expect(taskPreviewConnectEligibility({
      ...legacyRsync,
      rsyncPublication: { ...legacyRsync.rsyncPublication, reasonCode: "unsupported" },
    }, true).visible).toBe(false);
    expect(taskPreviewConnectEligibility({ ...legacyRsync, executorType: "rclone" }, true).visible).toBe(false);
    expect(taskPreviewConnectEligibility({ ...legacyRsync, executorType: undefined }, true).visible).toBe(false);
  });

  it("shows the card action only for admin legacy Rsync and explains active-run disabling", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        legacyRsyncTask(711, "暂停的旧 Rsync", { enabled: false }),
        legacyRsyncTask(712, "运行中的旧 Rsync", { status: "running", hasActiveRun: true }),
        legacyRsyncTask(713, "受管 Rsync", {
          rsyncPublication: {
            ...legacyRsyncTask(713, "受管 Rsync").rsyncPublication,
            mode: "versioned_hardlink",
          },
        }),
        { ...legacyRsyncTask(714, "Rclone 任务"), executorType: "rclone", rsyncPublication: undefined },
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const pausedAction = screen.getByRole("button", { name: previewConnectName("暂停的旧 Rsync") });
    expectVisiblePreviewLabel(pausedAction);
    expect(pausedAction).toBeEnabled();
    await user.click(pausedAction);
    expect(screen.getByTestId("task-preview-connect-dialog")).toHaveTextContent("711");

    const activeAction = screen.getByRole("button", { name: previewConnectName("运行中的旧 Rsync") });
    expectVisiblePreviewLabel(activeAction);
    expect(activeAction).toHaveAttribute("aria-disabled", "true");
    const tooltipId = activeAction.getAttribute("aria-describedby");
    expect(tooltipId).toBeTruthy();
    expect(document.getElementById(tooltipId!)).toHaveAttribute("role", "tooltip");
    expect(activeAction).toHaveAccessibleDescription(/当前任务运行结束.*接入文件预览/);
    expect(screen.queryByRole("button", { name: previewConnectName("受管 Rsync") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: previewConnectName("Rclone 任务") })).not.toBeInTheDocument();
  });

  it("exposes the same preview-connect action in list view", async () => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    createContext({
      tasks: [
        legacyRsyncTask(721, "列表旧 Rsync", { enabled: false }),
        legacyRsyncTask(722, "列表重试 Rsync", { status: "retrying", hasActiveRun: true }),
      ],
    });
    const user = userEvent.setup();

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const table = screen.getByRole("table");
    expect(table).toBeInTheDocument();
    expect(table.parentElement).toHaveClass("overflow-x-auto");
    const retryingAction = screen.getByRole("button", { name: previewConnectName("列表重试 Rsync") });
    expectVisiblePreviewLabel(retryingAction);
    expect(retryingAction).toHaveAttribute("aria-disabled", "true");
    const tooltipId = retryingAction.getAttribute("aria-describedby");
    expect(tooltipId).toBeTruthy();
    const tooltip = document.getElementById(tooltipId!);
    expect(tooltip).toHaveAttribute("role", "tooltip");
    expect(retryingAction).toHaveAccessibleDescription(/当前任务运行结束.*接入文件预览/);
    const listAction = screen.getByRole("button", { name: previewConnectName("列表旧 Rsync") });
    expectVisiblePreviewLabel(listAction);
    await user.click(listAction);
    expect(screen.getByTestId("task-preview-connect-dialog")).toHaveTextContent("721");
  });

  it.each([
    ["card", "cards"],
    ["list", "list"],
  ])("returns focus to the %s trigger that opened versioning or preview, including after a handoff", (_label, view) => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify(view));
    createContext({ tasks: [legacyRsyncTask(741, "焦点旧 Rsync", { enabled: false })] });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    // fireEvent.click leaves focus on <body>, like Safari pointer clicks, so only the captured trigger can restore it.
    const versioningTrigger = screen.getByRole("button", { name: "管理任务 焦点旧 Rsync 的 Rsync 版本化恢复点" });
    fireEvent.click(versioningTrigger);
    expect(versioningTrigger).not.toHaveFocus();
    fireEvent.click(screen.getByRole("button", { name: "mock close versioning" }));
    expect(screen.queryByTestId("rsync-versioning-dialog")).not.toBeInTheDocument();
    expect(versioningTrigger).toHaveFocus();

    const previewTrigger = screen.getByRole("button", { name: previewConnectName("焦点旧 Rsync") });
    fireEvent.click(previewTrigger);
    expect(previewTrigger).not.toHaveFocus();
    fireEvent.click(screen.getByRole("button", { name: "mock close preview" }));
    expect(previewTrigger).toHaveFocus();

    fireEvent.click(versioningTrigger);
    fireEvent.click(screen.getByRole("button", { name: "mock handoff to preview" }));
    expect(screen.queryByTestId("rsync-versioning-dialog")).not.toBeInTheDocument();
    expect(screen.getByTestId("task-preview-connect-dialog")).toHaveTextContent("741");
    fireEvent.click(screen.getByRole("button", { name: "mock close preview" }));
    expect(versioningTrigger).toHaveFocus();
  });

  it("hides preview-connect actions from non-admin roles", () => {
    authRef.current = {
      token: "test-token",
      username: "operator",
      role: "operator",
      logout: vi.fn(),
    };
    createContext({ tasks: [legacyRsyncTask(731, "受限旧 Rsync")] });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    expect(screen.queryByRole("button", { name: previewConnectName("受限旧 Rsync") })).not.toBeInTheDocument();
    expect(screen.queryByText("文件预览", { exact: true })).not.toBeInTheDocument();
  });

  it("支持筛选到空态并可重置恢复", async () => {
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByText("当前筛选 2 / 2 条任务")).toBeInTheDocument();

    await user.selectOptions(
      screen.getByRole("combobox", { name: "任务状态筛选" }),
      "failed"
    );
    expect(screen.getByText("当前筛选 1 / 2 条任务")).toBeInTheDocument();

    await user.selectOptions(
      screen.getByRole("combobox", { name: "任务节点筛选" }),
      "2"
    );
    expect(screen.getByText("当前筛选 0 / 2 条任务")).toBeInTheDocument();
    expect(screen.getByText("当前筛选条件下没有任务")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "重置" }));
    expect(screen.getByText("当前筛选 2 / 2 条任务")).toBeInTheDocument();
  });

  it("日志入口使用链接语义跳转到对应任务日志页", () => {
    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByRole("link", { name: "查看任务 #101 日志" }))
      .toHaveAttribute("href", "/app/logs?task=101");
  });

  it("重置筛选时会同时清空全局搜索并恢复任务列表", async () => {
    const user = userEvent.setup();
    const setGlobalSearchMock = vi.fn((value: string) => {
      createContext({
        globalSearch: value,
        setGlobalSearch: setGlobalSearchMock,
      });
    });

    createContext({
      globalSearch: "does-not-match",
      setGlobalSearch: setGlobalSearchMock,
    });

    const view = render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByText("当前筛选 0 / 2 条任务")).toBeInTheDocument();
    expect(screen.getByText("当前筛选条件下没有任务")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "重置" }));

    expect(setGlobalSearchMock).toHaveBeenCalledWith("");

    view.rerender(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByText("当前筛选 2 / 2 条任务")).toBeInTheDocument();
    expect(screen.getByText("每日备份任务")).toBeInTheDocument();
  });

  it("任务标题优先显示 task.name，搜索也命中 task.name", async () => {
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    // 标题显示 task.name 而非 policyName
    expect(screen.getByText("每日备份任务")).toBeInTheDocument();
    expect(screen.getByText("手动同步")).toBeInTheDocument();

    // 搜索 task.name 能命中
    const searchInput = screen.getByRole("textbox", { name: "任务关键词筛选" });
    await user.type(searchInput, "手动同步");
    expect(screen.getByText("当前筛选 1 / 2 条任务")).toBeInTheDocument();
  });

  it("无 cronSpec 的任务显示手动标识", () => {
    createContext({
      tasks: [
        {
          id: 201,
          name: "手动任务",
          policyName: "手动任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "pending" as const,
          progress: 0,
          startedAt: "-",
          speedMbps: 0,
        },
        {
          id: 202,
          name: "定时任务",
          policyName: "定时任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          cronSpec: "0 */2 * * *",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    const badges = screen.getAllByText("手动");
    expect(badges.length).toBeGreaterThanOrEqual(1);
    const scheduledBadges = screen.getAllByText("定时");
    expect(scheduledBadges.length).toBeGreaterThanOrEqual(1);
  });

  it.each(["cards", "list"] as const)("%s 视图常显 cron 原文、保守自然语言和时间基准，并随语言切换", async (view) => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify(view));
    const scheduled = (id: number, name: string, cronSpec: string) => ({
      id,
      name,
      policyName: name,
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "success" as const,
      progress: 100,
      startedAt: "2026-02-24 10:00:00",
      nextRunAt: `2026-03-0${id - 300} 02:00:00`,
      cronSpec,
      speedMbps: 0,
    });
    createContext({
      tasks: [
        scheduled(301, "每日任务", "0 2 * * *"),
        scheduled(302, "月日加星期任务", "0 2 1 * 1"),
        scheduled(303, "指定时区任务", "CRON_TZ=Asia/Shanghai 0 2 * * *"),
        {
          id: 304,
          name: "手动任务",
          policyName: "手动任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "pending" as const,
          progress: 0,
          startedAt: "-",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    try {
      await i18n.changeLanguage("zh");
      render(<MemoryRouter><TasksPage /></MemoryRouter>);

      expect(screen.getByText("0 2 * * *")).toBeInTheDocument();
      expect(screen.getByText("每天 02:00 执行")).toBeInTheDocument();
      // DOM 与 DOW 同时受限：不得解释成“每周一 02:00”，只展示原表达式。
      expect(screen.getByText("0 2 1 * 1")).toBeInTheDocument();
      expect(screen.getByText(i18n.t("cron.byCronExpression", { cron: "0 2 1 * 1" }))).toBeInTheDocument();
      expect(screen.queryByText(i18n.t("cron.weeklyDaysAtTime", { days: i18n.t("cron.weekdayNames.1"), time: "02:00" }))).not.toBeInTheDocument();
      expect(screen.getAllByText("任务调度使用 UTC；以下次服务端运行时间为准。")).toHaveLength(2);
      expect(screen.getAllByText("时区由表达式指定；以下次服务端运行时间为准。")).toHaveLength(1);
      // 服务端 nextRunAt 原样展示，不被前端估算覆盖。
      expect(screen.getByText(/2026-03-01 02:00:00/)).toBeInTheDocument();

      await act(async () => {
        await i18n.changeLanguage("en");
      });
      expect(screen.getByText("Daily at 02:00")).toBeInTheDocument();
      expect(screen.getAllByText("Task schedules use UTC; the server-reported next run is authoritative.")).toHaveLength(2);
      expect(screen.getAllByText("The expression specifies its timezone; the server-reported next run is authoritative.")).toHaveLength(1);
      expect(screen.queryByText("任务调度使用 UTC；以下次服务端运行时间为准。")).not.toBeInTheDocument();
    } finally {
      await act(async () => {
        await i18n.changeLanguage("zh");
      });
    }
  });

  it.each(["cards", "list"] as const)("%s 视图展示当前节点最近完成时间与耗时，缺失元数据不借用创建/开始时间", async (view) => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify(view));
    const timed = (id: number, name: string, overrides: Record<string, unknown>) => ({
      id,
      name,
      policyName: name,
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "success" as const,
      progress: 100,
      startedAt: "-",
      speedMbps: 0,
      ...overrides,
    });
    createContext({
      tasks: [
        // 运行中：保留上一次已完成运行的时间与耗时，开始时间仍是本次运行。
        timed(401, "运行中任务", {
          status: "running",
          progress: 40,
          hasActiveRun: true,
          startedAt: "2026-03-02 08:00:00",
          lastRunAt: "2026-03-02 08:00:00",
          lastFinishedAt: "2026-03-01 08:00:05",
          lastDurationMs: 125000,
        }),
        timed(402, "零耗时任务", { lastFinishedAt: "2026-03-01 09:00:00", lastDurationMs: 0 }),
        // 无完成运行：createdAt/startedAt 不能冒充完成时间，孤立耗时也没有对应运行身份。
        timed(403, "无完成记录", {
          status: "pending",
          progress: 0,
          createdAt: "2026-02-01 00:00:00",
          startedAt: "2026-02-01 00:00:00",
          lastDurationMs: 3000,
        }),
        timed(404, "缺少耗时", { lastFinishedAt: "2026-03-01 10:00:00" }),
      ] as unknown as Record<string, unknown>[],
    });

    try {
      await i18n.changeLanguage("zh");
      render(<MemoryRouter><TasksPage /></MemoryRouter>);

      expect(screen.getByText("开始：2026-03-02 08:00:00")).toBeInTheDocument();
      expect(screen.getByText("最近完成：2026-03-01 08:00:05")).toBeInTheDocument();
      expect(screen.getByText("最近耗时：2m 5s")).toBeInTheDocument();
      expect(screen.getByText("最近完成：2026-03-01 09:00:00")).toBeInTheDocument();
      expect(screen.getByText("最近耗时：0ms")).toBeInTheDocument();
      expect(screen.getByText("最近完成：2026-03-01 10:00:00")).toBeInTheDocument();
      expect(screen.getAllByText("最近完成：—")).toHaveLength(1);
      expect(screen.getAllByText("最近耗时：—")).toHaveLength(2);
      expect(screen.queryByText(/最近完成：2026-02-01/)).not.toBeInTheDocument();
      expect(screen.queryByText("最近耗时：3s")).not.toBeInTheDocument();

      await act(async () => {
        await i18n.changeLanguage("en");
      });
      expect(screen.getByText("Last completed: 2026-03-01 08:00:05")).toBeInTheDocument();
      expect(screen.getByText("Last duration: 2m 5s")).toBeInTheDocument();
      expect(screen.getByText("Last duration: 0ms")).toBeInTheDocument();
      expect(screen.getAllByText("Last completed: —")).toHaveLength(1);
      expect(screen.getAllByText("Last duration: —")).toHaveLength(2);
    } finally {
      await act(async () => {
        await i18n.changeLanguage("zh");
      });
    }
  });

  it("点击编辑按钮打开编辑弹窗，保存成功后调用 updateTask", async () => {
    const updateTaskMock = vi.fn().mockResolvedValue(undefined);
    createContext({ updateTask: updateTaskMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    // 点击第一个编辑按钮
    const editButtons = screen.getAllByRole("button", { name: "编辑任务" });
    await user.click(editButtons[0]);

    // 编辑弹窗打开并显示任务 ID（任务按 ID 降序排列，第一个是 102）
    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();
    expect(screen.getByTestId("editing-task-id")).toHaveTextContent("102");

    // 点击保存
    await user.click(screen.getByTestId("edit-save-btn"));
    expect(updateTaskMock).toHaveBeenCalledWith(102, expect.objectContaining({ name: "新名称" }));
  });

  it("点击新建任务按钮打开创建弹窗，保存成功后调用 createTask", async () => {
    const createTaskMock = vi.fn().mockResolvedValue(201);
    createContext({ createTask: createTaskMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    // 点击新建任务按钮（工具栏中带 + 图标的按钮）
    await user.click(screen.getByRole("button", { name: "新建任务" }));

    // 创建弹窗出现
    expect(screen.getByTestId("create-dialog")).toBeInTheDocument();

    // 点击保存（弹窗内）
    await user.click(screen.getByTestId("create-save-btn"));

    expect(createTaskMock).toHaveBeenCalledWith(
      expect.objectContaining({ name: "新任务", nodeId: 1 })
    );
  });

  it("点击触发按钮调用 triggerTask", async () => {
    const triggerTaskMock = vi.fn().mockResolvedValue(undefined);
    createContext({ triggerTask: triggerTaskMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    // 任务按 ID 降序排列，第一条是 102（手动同步，status=success）
    const triggerButtons = screen.getAllByRole("button", { name: "触发" });
    await user.click(triggerButtons[0]);

    expect(triggerTaskMock).toHaveBeenCalledWith(102, expect.any(Function));
    expect((triggerTaskMock.mock.calls[0]?.[1] as () => boolean)()).toBe(true);
  });

  it("triggers an ordinary backup without two-factor authentication and scopes the enrollment notice", async () => {
    authRef.current.totpEnabled = false;
    authRef.current.role = "operator";
    const triggerTaskMock = vi.fn().mockResolvedValue(undefined);
    const retryTaskMock = vi.fn().mockResolvedValue(undefined);
    createContext({ triggerTask: triggerTaskMock, retryTask: retryTaskMock });
    vi.mocked(toast.success).mockClear();
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>,
    );

    await user.click(screen.getAllByRole("button", { name: "触发" })[0]);

    expect(triggerTaskMock).toHaveBeenCalledWith(102, expect.any(Function));
    expect((triggerTaskMock.mock.calls[0]?.[1] as () => boolean)()).toBe(true);
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith(i18n.t("tasks.triggerSuccess", { id: 102 })));
    expect(screen.getByText(i18n.t("tasks.triggerPrerequisiteNotice"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("stepUp.prerequisiteNotice"))).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /stepUp.enableTOTP|启用两步验证|Enable two-factor/ })).toHaveAttribute(
      "href",
      "/app/settings?tab=account",
    );

    const retry = screen.getAllByRole("button", { name: "重试任务" }).find((button) => !button.hasAttribute("disabled"));
    await user.click(retry!);
    expect(retryTaskMock).not.toHaveBeenCalled();
  });

  it("offers account security when a protected trigger needs two-factor enrollment", async () => {
    authRef.current.totpEnabled = false;
    const triggerTaskMock = vi.fn().mockRejectedValue(new StepUpPrerequisiteError());
    createContext({ triggerTask: triggerTaskMock });
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>,
    );

    await user.click(screen.getAllByRole("button", { name: "触发" })[0]);

    await waitFor(() => expect(toast.error).toHaveBeenCalledTimes(1));
    const [message, options] = vi.mocked(toast.error).mock.calls[0] as unknown as [string, { action: { label: string; onClick: () => void } }];
    expect(message).toBe(i18n.t("tasks.triggerProtectedTotpRequired", { id: 102 }));
    expect(options.action.label).toBe(i18n.t("settings.tabs.account"));
    options.action.onClick();
    expect(navigateMock).toHaveBeenCalledWith("/app/settings?tab=account", { state: { securityReturnTo: "/app/tasks" } });
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("does not confirm a batch trigger when two-factor authentication is disabled", async () => {
    authRef.current.totpEnabled = false;
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>,
    );

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "触发 2 个任务" }));

    expect(confirmMock).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.batchTriggerTasks).not.toHaveBeenCalled();
  });

  it("批量触发会先申请任务级授权，再触发任务", async () => {
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({ refreshTasks: refreshTasksMock });
    const user = userEvent.setup();


    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "触发 2 个任务" }));

    expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({ title: "批量触发任务" }));
    expect(withStepUpMock).toHaveBeenCalledTimes(1);
    expect(useStepUpActionMock).toHaveBeenCalledWith(
      STEP_UP_ACTIONS.taskBatchTrigger,
      oneShotStepUpOptions,
    );
    expect(withStepUpMock).toHaveBeenCalledWith(expect.any(Function));
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).toHaveBeenCalledWith("test-token", {
      taskIds: [102, 101],
      reason: "批量触发 2 个任务",
      requestedTtlSeconds: 600,
    }, "step-up-marker");
    expect(apiClientMock.batchTriggerTasks).toHaveBeenCalledWith("test-token", [102, 101], "step-up-marker");
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant.mock.invocationCallOrder[0]).toBeLessThan(apiClientMock.batchTriggerTasks.mock.invocationCallOrder[0]);
  });

  it("hasActiveRun 为 true 时启动 5 秒轮询（覆盖 restore 场景）", async () => {
    vi.useFakeTimers();
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({
      tasks: [
        {
          id: 301,
          name: "恢复中的任务",
          policyName: "恢复中的任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const, // restore 不改变 Task.status
          progress: 25,
          hasActiveRun: true, // 有活跃的 restore run
          startedAt: "2026-02-24 10:00:00",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
      refreshTasks: refreshTasksMock,
      tasksLoading: false,
      tasksError: null,
      tasksLoaded: true,
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    // 初始加载会调用 refreshTasks，清除计数
    refreshTasksMock.mockClear();

    // 推进 5 秒，应触发轮询
    await vi.advanceTimersByTimeAsync(5_100);
    expect(refreshTasksMock).toHaveBeenCalled();

    vi.useRealTimers();
  });

  it("所有任务完成且无活跃 run 时不启动 5 秒轮询", async () => {
    vi.useFakeTimers();
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({
      tasks: [
        {
          id: 302,
          name: "已完成任务",
          policyName: "已完成任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          // hasActiveRun 缺省为 undefined（无活跃 run）
          startedAt: "2026-02-24 10:00:00",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
      refreshTasks: refreshTasksMock,
      tasksLoading: false,
      tasksError: null,
      tasksLoaded: true,
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    refreshTasksMock.mockClear();

    // 推进 10 秒，不应触发轮询
    await vi.advanceTimersByTimeAsync(10_100);
    expect(refreshTasksMock).not.toHaveBeenCalled();

    vi.useRealTimers();
  });

  it("Restic 执行历史用资产工作区深链替代快照浏览/搜索弹层", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        {
          id: 401,
          name: "Restic 备份任务",
          policyName: "Restic 备份",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "restic",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await user.click(screen.getByRole("button", { name: "查看任务 #401 执行历史" }));

    expect(screen.getByRole("link", { name: /文件工作区任务上下文|file workspace task context/i }))
      .toHaveAttribute("href", "/app/backups/data?taskId=401");
    expect(screen.getByRole("link", { name: "搜索文件" }))
      .toHaveAttribute("href", "/app/backups/data?view=search&taskId=401");
    expect(screen.getByRole("link", { name: "从此备份恢复" }))
      .toHaveAttribute("href", "/app/backups/recovery?taskId=401");
    expect(screen.queryByRole("button", { name: "浏览快照" })).not.toBeInTheDocument();
    // Snapshot comparison is retired: the history dialog offers no compare toggle.
    expect(within(screen.getByRole("dialog")).queryByRole("button", { name: /对比|比较|compare/i }))
      .not.toBeInTheDocument();
    expect(screen.getByTestId("task-run-history")).toBeInTheDocument();
  });

  it("Rsync 恢复入口进入 /app/backups/recovery，不再挂载旧恢复对话框", async () => {
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({
      tasks: [
        {
          id: 501,
          name: "rsync 备份任务",
          policyName: "rsync 备份",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "rsync",
          rsyncSource: "/data",
          rsyncTarget: "/backup/data",
          rsyncPublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            capabilityRevision: 1,
            taskRevision: "9007199254740993",
            seedFullCopyRequired: false,
          },
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
      refreshTasks: refreshTasksMock,
      tasksLoading: false,
      tasksError: null,
      tasksLoaded: true,
    });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    refreshTasksMock.mockClear();

    await user.click(screen.getByRole("button", { name: "查看任务 #501 执行历史" }));

    const restoreLink = screen.getByRole("link", { name: "从此备份恢复" });
    expect(restoreLink).toHaveAttribute("href", "/app/backups/recovery?taskId=501");
    expect(restoreLink.getAttribute("href")).not.toMatch(/snapshot|path|query/);
    expect(screen.queryByRole("button", { name: "从此备份恢复" })).not.toBeInTheDocument();
    expect(refreshTasksMock).not.toHaveBeenCalled();
  });

  it("管理员可从 Rsync 任务操作区打开版本化迁移", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        {
          id: 601,
          name: "Rsync 迁移任务",
          policyName: "Rsync 迁移任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "rsync",
          rsyncPublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            capabilityRevision: 1,
            taskRevision: "9007199254740993",
            seedFullCopyRequired: false,
          },
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await user.click(screen.getByRole("button", { name: "管理任务 Rsync 迁移任务 的 Rsync 版本化恢复点" }));
    expect(screen.getByTestId("rsync-versioning-dialog")).toHaveTextContent("601");
  });

  it("管理员可在卡片视图查看 Rclone publication 状态并打开版本化管理", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        {
          id: 611,
          name: "Rclone 归档任务",
          policyName: "Rclone 归档任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-07-16 20:00:00",
          executorType: "rclone",
          rclonePublication: {
            mode: "versioned_prefix",
            state: "ready",
            reasonCode: "ready",
            taskRevision: "9007199254740993",
            bindingRevision: "1",
            capabilityRevision: "2",
            consistencyClass: "observationally_stable",
            hashFidelity: "download_verified_bytes",
            estimatedReadBytes: "4096",
            apiCostClass: "moderate",
            storageCostClass: "low",
            egressCostClass: "high",
            encryptionProfile: "none",
            kmsKeyStatus: "not_applicable",
            kmsReadKeyCount: 0,
            rollbackLocatorPresent: true,
            rollbackCapability: "clean_available",
          },
          speedMbps: 0,
        },
      ],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByText("已就绪")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "管理任务 Rclone 归档任务 的 Rclone 版本化恢复点" }));
    expect(screen.getByTestId("rclone-versioning-dialog")).toHaveTextContent("611");
  });

  it("Rclone 版本化管理入口也出现在列表视图", async () => {
    const user = userEvent.setup();
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    createContext({
      tasks: [
        {
          id: 612,
          name: "Rclone 列表任务",
          policyName: "Rclone 列表任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-07-16 20:00:00",
          executorType: "rclone",
          rclonePublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            taskRevision: "9007199254740993",
            bindingRevision: "0",
            capabilityRevision: "0",
            consistencyClass: "not_evaluated",
            hashFidelity: "not_evaluated",
            estimatedReadBytes: "0",
            apiCostClass: "not_evaluated",
            storageCostClass: "not_evaluated",
            egressCostClass: "not_evaluated",
            encryptionProfile: "none",
            kmsKeyStatus: "not_applicable",
            kmsReadKeyCount: 0,
            rollbackLocatorPresent: false,
            rollbackCapability: "preparation_only",
          },
          speedMbps: 0,
        },
      ],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByRole("table")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "管理任务 Rclone 列表任务 的 Rclone 版本化恢复点" }));
    expect(screen.getByTestId("rclone-versioning-dialog")).toHaveTextContent("612");
  });

  it("非管理员不会看到 Rsync 版本化迁移操作", () => {
    authRef.current = {
      token: "test-token",
      username: "operator",
      role: "operator",
      logout: vi.fn(),
    };
    createContext({
      tasks: [
        {
          id: 602,
          name: "受限 Rsync 任务",
          policyName: "受限 Rsync 任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "rsync",
          rsyncPublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            capabilityRevision: 1,
            taskRevision: "9007199254740993",
            seedFullCopyRequired: false,
          },
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.queryByRole("button", { name: "管理任务 受限 Rsync 任务 的 Rsync 版本化恢复点" })).not.toBeInTheDocument();
  });

  it("非管理员不会看到 Rclone 版本化管理操作", () => {
    authRef.current = {
      token: "test-token",
      username: "operator",
      role: "operator",
      logout: vi.fn(),
    };
    createContext({
      tasks: [
        {
          id: 613,
          name: "受限 Rclone 任务",
          policyName: "受限 Rclone 任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-07-16 20:00:00",
          executorType: "rclone",
          rclonePublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            taskRevision: "1",
            bindingRevision: "0",
            capabilityRevision: "0",
            consistencyClass: "not_evaluated",
            hashFidelity: "not_evaluated",
            estimatedReadBytes: "0",
            apiCostClass: "not_evaluated",
            storageCostClass: "not_evaluated",
            egressCostClass: "not_evaluated",
            encryptionProfile: "none",
            kmsKeyStatus: "not_applicable",
            kmsReadKeyCount: 0,
            rollbackLocatorPresent: false,
            rollbackCapability: "preparation_only",
          },
          speedMbps: 0,
        },
      ],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.queryByRole("button", { name: "管理任务 受限 Rclone 任务 的 Rclone 版本化恢复点" })).not.toBeInTheDocument();
  });

  it("缺少安全 publication 摘要时隐藏旧 Rsync 恢复入口", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        {
          id: 603,
          name: "未分类 Rsync 任务",
          policyName: "未分类 Rsync 任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "rsync",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await user.click(screen.getByRole("button", { name: "查看任务 #603 执行历史" }));
    expect(screen.queryByRole("button", { name: "从此备份恢复" })).not.toBeInTheDocument();
  });

  it("updateTask 失败时不关闭弹窗且显示错误 toast", async () => {
    const { toast } = await import("@/components/ui/toast-sonner");
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const updateTaskMock = vi.fn().mockRejectedValue(new Error("更新任务失败"));
    createContext({ updateTask: updateTaskMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    const editButtons = screen.getAllByRole("button", { name: "编辑任务" });
    await user.click(editButtons[0]);

    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();

    await user.click(screen.getByTestId("edit-save-btn"));

    // 弹窗仍然存在（未关闭）
    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();
    // 显示错误 toast，不显示成功 toast
    expect(toast.error).toHaveBeenCalled();
    expect(toast.success).not.toHaveBeenCalledWith(expect.stringContaining("已更新"));
  });

  it("loads historical run charts for all visible tasks without using the current page", async () => {
    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await waitFor(() => expect(apiClientMock.queryTaskStatistics).toHaveBeenCalledTimes(3));
    const queries = apiClientMock.queryTaskStatistics.mock.calls.map((call) => call[1] as {
      metric: string;
      aggregation: string;
      start: string;
      end: string;
      taskIds?: number[];
    });
    const byMetric = Object.fromEntries(queries.map((query) => [query.metric, query]));
    expect(byMetric["task.success_rate"]?.aggregation).toBe("avg");
    expect(byMetric["task.throughput"]?.aggregation).toBe("avg");
    expect(byMetric["task.duration"]?.aggregation).toBe("p95");
    for (const query of queries) {
      expect(query.taskIds).toBeUndefined();
      expect(Date.parse(query.end) - Date.parse(query.start)).toBe(24 * 60 * 60 * 1000);
      expect(apiClientMock.queryTaskStatistics.mock.calls[0]?.[0]).toBe("test-token");
    }
    expect((await screen.findAllByText("75%")).length).toBeGreaterThan(0);
    expect(screen.getAllByText("20 Mbps").length).toBeGreaterThan(0);
    expect(screen.getAllByText("1.5 s").length).toBeGreaterThan(0);
    expect(screen.getByRole("button", { name: "24 小时" })).toHaveAttribute("aria-pressed", "true");
  });

  it("changes the historical window and duration quantile without following list filters", async () => {
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await waitFor(() => expect(apiClientMock.queryTaskStatistics).toHaveBeenCalledTimes(3));

    await user.click(screen.getByRole("button", { name: "7 天" }));
    await waitFor(() => expect(apiClientMock.queryTaskStatistics.mock.calls.length).toBeGreaterThanOrEqual(6));
    const windowed = apiClientMock.queryTaskStatistics.mock.calls.slice(-3).map((call) => call[1] as {
      start: string;
      end: string;
      taskIds?: number[];
    });
    expect(windowed.every((query) => Date.parse(query.end) - Date.parse(query.start) === 7 * 24 * 60 * 60 * 1000)).toBe(true);
    expect(windowed.every((query) => query.taskIds === undefined)).toBe(true);

    await user.selectOptions(screen.getByLabelText("运行时长分位"), "p99");
    await waitFor(() => {
      const duration = apiClientMock.queryTaskStatistics.mock.calls
        .map((call) => call[1] as { metric: string; aggregation: string })
        .filter((query) => query.metric === "task.duration");
      expect(duration.at(-1)?.aggregation).toBe("p99");
    });

    await user.selectOptions(screen.getByLabelText("统计范围"), "specified");
    expect(await screen.findByText("至少选择一个任务。未选择时不会改成查询全部可见任务。")).toBeInTheDocument();
    const callsAfterScope = apiClientMock.queryTaskStatistics.mock.calls.length;
    await user.selectOptions(screen.getByLabelText("任务状态筛选"), "failed");
    expect(screen.queryByRole("button", { name: "查看任务 #102 执行历史" })).not.toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "统计任务 手动同步" })).toBeInTheDocument();
    expect(apiClientMock.queryTaskStatistics).toHaveBeenCalledTimes(callsAfterScope);

    await user.click(screen.getByRole("checkbox", { name: "统计任务 手动同步" }));
    await waitFor(() => {
      const specified = apiClientMock.queryTaskStatistics.mock.calls.slice(callsAfterScope);
      expect(specified.length).toBeGreaterThanOrEqual(3);
      expect(specified.every((call) => {
        const query = call[1] as { taskIds?: number[] };
        return query.taskIds?.length === 1 && query.taskIds[0] === 102;
      })).toBe(true);
    });
  });

  it("shows an empty historical chart without fabricating zeroes", async () => {
    apiClientMock.queryTaskStatistics.mockResolvedValue({
      series: [{ name: "全部任务", points: [] }],
      stepSeconds: 900,
      truncated: false,
    });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(await screen.findAllByText("该窗口没有历史样本")).toHaveLength(3);
    expect(screen.queryByText("0%")).not.toBeInTheDocument();
    expect(screen.queryByText("0 Mbps")).not.toBeInTheDocument();
  });

  it("shows a historical statistics error and retries the query", async () => {
    apiClientMock.queryTaskStatistics.mockRejectedValue(new Error("统计失败"));
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(await screen.findAllByText("统计失败")).toHaveLength(3);

    apiClientMock.queryTaskStatistics.mockImplementation(async (_token: string, query: { metric: string }) => ({
      series: [{ name: "全部任务", points: [{ ts: "2026-04-21T10:00:00.000Z", value: query.metric === "task.success_rate" ? 0.75 : 1 }] }],
      stepSeconds: 900,
      truncated: false,
    }));
    await user.click(screen.getByRole("button", { name: "重试成功率" }));
    expect((await screen.findAllByText("75%")).length).toBeGreaterThan(0);
  });

  it("warns to narrow the window when a historical query is truncated", async () => {
    apiClientMock.queryTaskStatistics.mockImplementation(async (_token: string, query: { metric: string }) => ({
      series: [{ name: "全部任务", points: [{ ts: "2026-04-21T10:00:00.000Z", value: query.metric === "task.success_rate" ? 0.5 : 10 }] }],
      stepSeconds: 3600,
      truncated: query.metric === "task.throughput",
    }));
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(await screen.findByRole("alert")).toHaveTextContent("缩小时间窗口");
    const before = apiClientMock.queryTaskStatistics.mock.calls.length;
    await user.click(screen.getByRole("button", { name: "刷新历史统计" }));
    await waitFor(() => expect(apiClientMock.queryTaskStatistics.mock.calls.length).toBe(before + 3));
  });

  function taskFixture(overrides: Record<string, unknown>) {
    return {
      id: 1,
      name: "任务",
      policyId: 1,
      policyName: "策略",
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "success" as const,
      progress: 100,
      startedAt: "2026-02-24 10:00:00",
      nextRunAt: "2026-02-24 22:00:00",
      speedMbps: 1,
      ...overrides,
    };
  }

  function expectWriteActionsAbsent() {
    expect(screen.queryByRole("button", { name: "新建任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "编辑任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "暂停" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "恢复" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "取消任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "删除任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重试任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "触发" })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: "全选" })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: /选择任务/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /批量执行/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /触发 \d+ 个任务/ })).not.toBeInTheDocument();
  }

  it("keeps operator card mutations and single-task trigger", async () => {
    authRef.current.role = "operator";
    const updateTask = vi.fn().mockResolvedValue(undefined);
    const pauseTask = vi.fn().mockResolvedValue(undefined);
    const retryTask = vi.fn().mockResolvedValue(undefined);
    const triggerTask = vi.fn().mockResolvedValue(undefined);
    createContext({ updateTask, pauseTask, retryTask, triggerTask });
    const user = userEvent.setup();

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getAllByRole("button", { name: "编辑任务" })[0]);
    await user.click(screen.getByTestId("edit-save-btn"));
    expect(updateTask).toHaveBeenCalledWith(102, expect.objectContaining({ name: "新名称" }));

    await user.click(screen.getAllByRole("button", { name: "暂停" })[0]);
    expect(pauseTask).toHaveBeenCalledWith(102, undefined);

    const retry = screen.getAllByRole("button", { name: "重试任务" }).find((button) => !button.hasAttribute("disabled"));
    await user.click(retry!);
    expect(retryTask).toHaveBeenCalledWith(101, expect.any(Function));
    expect((retryTask.mock.calls[0]?.[1] as () => boolean)()).toBe(true);

    await user.click(screen.getAllByRole("button", { name: "触发" })[0]);
    expect(triggerTask).toHaveBeenCalledWith(102, expect.any(Function));
    expect((triggerTask.mock.calls[0]?.[1] as () => boolean)()).toBe(true);
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
  });

  it("keeps operator list delete and batch trigger grant", async () => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    authRef.current.role = "operator";
    const deleteTask = vi.fn().mockResolvedValue(undefined);
    createContext({ deleteTask });
    const user = userEvent.setup();

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    expect(screen.getByRole("table")).toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "全选" })).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "删除任务" })[0]);
    expect(deleteTask).toHaveBeenCalledWith(102);

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "触发 2 个任务" }));
    expect(withStepUpMock).toHaveBeenCalledTimes(1);
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).toHaveBeenCalledWith("test-token", {
      taskIds: [102, 101],
      reason: "批量触发 2 个任务",
      requestedTtlSeconds: 600,
    }, "step-up-marker");
    expect(apiClientMock.batchTriggerTasks).toHaveBeenCalledWith("test-token", [102, 101], "step-up-marker");
  });

  it("hides viewer write and trigger actions on cards and list without mutations or grants", async () => {
    authRef.current.role = "viewer";
    const createTask = vi.fn();
    const updateTask = vi.fn();
    const deleteTask = vi.fn();
    const triggerTask = vi.fn();
    const cancelTask = vi.fn();
    const retryTask = vi.fn();
    const pauseTask = vi.fn();
    const resumeTask = vi.fn();
    const skipNextTask = vi.fn();
    createContext({
      tasks: [
        taskFixture({ id: 102, name: "手动同步", policyName: "每小时备份", nodeId: 2, nodeName: "node-dr-2", status: "success" }),
        taskFixture({ id: 101, name: "每日备份任务", policyName: "每日备份", status: "failed", progress: 20, cronSpec: "0 0 * * *", lastError: "连接失败" }),
        taskFixture({ id: 103, name: "运行中的任务", status: "running", progress: 40 }),
        taskFixture({ id: 104, name: "已暂停任务", enabled: false, status: "success" }),
      ],
      createTask,
      updateTask,
      deleteTask,
      triggerTask,
      cancelTask,
      retryTask,
      pauseTask,
      resumeTask,
      skipNextTask,
    });
    const user = userEvent.setup();
    const cards = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    expectWriteActionsAbsent();
    expect(screen.getByRole("link", { name: "查看任务 #102 日志" })).toHaveAttribute("href", "/app/logs?task=102");
    await user.click(screen.getByRole("button", { name: "查看任务 #102 执行历史" }));
    expect(screen.getByTestId("task-run-history")).toBeInTheDocument();
    expect(createTask).not.toHaveBeenCalled();
    expect(updateTask).not.toHaveBeenCalled();
    expect(deleteTask).not.toHaveBeenCalled();
    expect(triggerTask).not.toHaveBeenCalled();
    expect(cancelTask).not.toHaveBeenCalled();
    expect(retryTask).not.toHaveBeenCalled();
    expect(pauseTask).not.toHaveBeenCalled();
    expect(resumeTask).not.toHaveBeenCalled();
    expect(skipNextTask).not.toHaveBeenCalled();
    expect(withStepUpMock).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.batchTriggerTasks).not.toHaveBeenCalled();

    cards.unmount();
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByRole("table")).toBeInTheDocument();
    expectWriteActionsAbsent();
    expect(screen.getByRole("link", { name: "查看任务 #102 日志" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "查看任务 #102 执行历史" })).toBeInTheDocument();
    expect(withStepUpMock).not.toHaveBeenCalled();
    expect(apiClientMock.batchTriggerTasks).not.toHaveBeenCalled();
  });

  it("does not offer create when a viewer has no tasks", () => {
    authRef.current.role = "viewer";
    createContext({ tasks: [] });
    const cards = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByRole("button", { name: "新建任务" })).not.toBeInTheDocument();
    cards.unmount();

    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByRole("table")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "新建任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: "全选" })).not.toBeInTheDocument();
  });

  it("treats a null role as read-only", () => {
    authRef.current.role = null;
    const deleteTask = vi.fn();
    const triggerTask = vi.fn();
    createContext({ deleteTask, triggerTask });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expectWriteActionsAbsent();
    expect(screen.getByRole("button", { name: "查看任务 #102 执行历史" })).toBeInTheDocument();
    expect(deleteTask).not.toHaveBeenCalled();
    expect(triggerTask).not.toHaveBeenCalled();
    expect(withStepUpMock).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
  });

  it("still closes the task editor for an admin", async () => {
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getAllByRole("button", { name: "编辑任务" })[0]);
    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();
    await user.click(screen.getByTestId("edit-close-btn"));
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
  });

  it("drops an open editor on downgrade and does not restore it when write access returns", async () => {
    const pendingUpdate = createDeferred<void>();
    const updateTask = vi.fn().mockReturnValue(pendingUpdate.promise);
    createContext({ updateTask });
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getAllByRole("button", { name: "编辑任务" })[0]);
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();

    await act(async () => {
      pendingUpdate.resolve();
    });
    expect(toast.success).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();
    expect(updateTask).toHaveBeenCalledTimes(1);

    authRef.current.role = "admin";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "编辑任务" })[0]);
    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();
  });

  it("removes a pause choice dialog on downgrade and does not reopen it", async () => {
    const pauseTask = vi.fn().mockResolvedValue(undefined);
    const skipNextTask = vi.fn().mockResolvedValue(undefined);
    createContext({ pauseTask, skipNextTask });
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getAllByRole("button", { name: "暂停" })[1]);
    expect(screen.getByRole("radiogroup", { name: "暂停定时任务" })).toBeInTheDocument();

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByRole("radiogroup", { name: "暂停定时任务" })).not.toBeInTheDocument();
    expect(pauseTask).not.toHaveBeenCalled();
    expect(skipNextTask).not.toHaveBeenCalled();

    authRef.current.role = "admin";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByRole("radiogroup", { name: "暂停定时任务" })).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "暂停" }).length).toBeGreaterThan(0);
  });

  it("does not delete after confirmation if the role leaves and returns", async () => {
    const deleteTask = vi.fn().mockResolvedValue(undefined);
    createContext({ deleteTask });
    confirmMock.mockReset();
    confirmMock.mockResolvedValue(true);
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    vi.mocked(toast.success).mockClear();
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getAllByRole("button", { name: "删除任务" })[0]);
    await waitFor(() => expect(confirmMock).toHaveBeenCalledTimes(1));

    authRef.current.role = "operator";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    authRef.current.role = "admin";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(deleteTask).not.toHaveBeenCalled();
    expect(toast.success).not.toHaveBeenCalled();

    await user.click(screen.getAllByRole("button", { name: "删除任务" })[0]);
    await waitFor(() => expect(deleteTask).toHaveBeenCalledTimes(1));
    expect(deleteTask).toHaveBeenCalledWith(102);
  });

  it("does not delete when the page unmounts during confirmation", async () => {
    const deleteTask = vi.fn().mockResolvedValue(undefined);
    createContext({ deleteTask });
    confirmMock.mockReset();
    confirmMock.mockResolvedValue(true);
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getAllByRole("button", { name: "删除任务" })[0]);
    await waitFor(() => expect(confirmMock).toHaveBeenCalledTimes(1));
    view.unmount();
    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(deleteTask).not.toHaveBeenCalled();
  });

  it("does not grant or trigger a batch after the role drops during confirmation", async () => {
    confirmMock.mockReset();
    confirmMock.mockResolvedValue(true);
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "触发 2 个任务" }));
    await waitFor(() => expect(confirmMock).toHaveBeenCalledTimes(1));

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(withStepUpMock).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(apiClientMock.batchTriggerTasks).not.toHaveBeenCalled();
  });

  it("does not continue a batch trigger after the grant if the identity changed", async () => {
    const pendingGrant = createDeferred<unknown>();
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockReturnValueOnce(pendingGrant.promise);
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "触发 2 个任务" }));
    await waitFor(() => expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).toHaveBeenCalledTimes(1));

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    authRef.current.role = "admin";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => {
      pendingGrant.resolve([{ id: 1, status: "active" }]);
    });

    expect(apiClientMock.batchTriggerTasks).not.toHaveBeenCalled();
    expect(toast.success).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();
  });

  it("keeps an operator trigger after StrictMode replay and drops drafts when the token changes", async () => {
    authRef.current.role = "operator";
    const pendingUpdate = createDeferred<void>();
    const updateTask = vi.fn().mockReturnValue(pendingUpdate.promise);
    const triggerTask = vi.fn().mockResolvedValue(undefined);
    createContext({ updateTask, triggerTask });
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const user = userEvent.setup();
    const view = render(
      <StrictMode>
        <MemoryRouter><TasksPage /></MemoryRouter>
      </StrictMode>,
    );

    await user.click(screen.getAllByRole("button", { name: "触发" })[0]);
    expect(triggerTask).toHaveBeenCalledTimes(1);
    expect(triggerTask).toHaveBeenCalledWith(102, expect.any(Function));
    const triggerIsCurrent = triggerTask.mock.calls[0]?.[1] as () => boolean;
    expect(triggerIsCurrent()).toBe(true);

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getAllByRole("button", { name: "编辑任务" })[0]);
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();

    authRef.current = { ...authRef.current, token: "replacement-token" };
    view.rerender(
      <StrictMode>
        <MemoryRouter><TasksPage /></MemoryRouter>
      </StrictMode>,
    );
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "选择任务 手动同步" })).not.toBeChecked();

    authRef.current = { ...authRef.current, token: "test-token" };
    view.rerender(
      <StrictMode>
        <MemoryRouter><TasksPage /></MemoryRouter>
      </StrictMode>,
    );
    await act(async () => {
      pendingUpdate.resolve();
    });

    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "选择任务 手动同步" })).not.toBeChecked();
    expect(toast.success).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();
    expect(updateTask).toHaveBeenCalledTimes(1);
    expect(triggerTask).toHaveBeenCalledTimes(1);
    expect(triggerIsCurrent()).toBe(false);
    expect(cancelPendingMock).toHaveBeenCalled();
  });
});
