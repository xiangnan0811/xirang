import "@testing-library/jest-dom/vitest";
import { StrictMode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { ApiError } from "@/lib/api/core";
import { PoliciesPage } from "./policies-page";

const {
  authRef,
  confirmMock,
  toastSuccessMock,
  toastErrorMock,
  policyEditorMock,
  batchTogglePoliciesMock,
  clonePolicyFromTemplateMock,
  getPoliciesMock,
} = vi.hoisted(() => ({
  authRef: {
    current: {
      token: "test-token" as string | null,
      role: "admin" as "admin" | "operator" | "viewer" | null,
      authTransitioning: false,
    },
  },
  confirmMock: vi.fn().mockResolvedValue(true),
  toastSuccessMock: vi.fn(),
  toastErrorMock: vi.fn(),
  policyEditorMock: vi.fn(),
  batchTogglePoliciesMock: vi.fn().mockResolvedValue(undefined),
  clonePolicyFromTemplateMock: vi.fn().mockResolvedValue({ id: 99 }),
  getPoliciesMock: vi.fn(),
}));

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

type PolicyFixture = {
  id: number;
  name: string;
  sourcePath: string;
  targetPath: string;
  cron: string;
  naturalLanguage: string;
  criticalThreshold: number;
  enabled: boolean;
  isTemplate?: boolean;
};

const sharedRef: { current: Record<string, unknown> } = { current: {} };
const nodesRef: { current: Record<string, unknown> } = { current: {} };
const policiesRef: { current: Record<string, unknown> } = { current: {} };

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

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>(
    "react-router-dom"
  );
  return { ...actual };
});

vi.mock("@/context/shared-context.hooks", () => ({
  useSharedContext: () => sharedRef.current,
}));
vi.mock("@/context/nodes-context.hooks", () => ({
  useNodesContext: () => nodesRef.current,
}));
vi.mock("@/context/policies-context.hooks", () => ({
  usePoliciesContext: () => policiesRef.current,
}));

vi.mock("@/components/policy-editor-dialog", () => ({
  PolicyEditorDialog: (props: {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    onSave: (draft: {
      id?: number;
      name: string;
      sourcePath: string;
      targetPath: string;
      cron: string;
      criticalThreshold: number;
      enabled: boolean;
      nodeIds: number[];
      verifyEnabled: boolean;
      verifySampleRate: number;
    }) => Promise<void> | void;
    editingPolicy?: { id?: number; name?: string } | null;
    verification?: React.ReactNode;
    writeBlocked?: boolean;
  }) => {
    policyEditorMock(props);
    if (!props.open) return null;
    const editing = props.editingPolicy;
    return (
      <div role="dialog" aria-label="策略编辑器">
        {props.verification}
        <button type="button" onClick={() => props.onOpenChange(false)}>
          关闭策略编辑器
        </button>
        <button
          type="button"
          disabled={props.writeBlocked}
          onClick={() => void props.onSave({
            id: editing?.id,
            name: editing?.name ?? "新建策略",
            sourcePath: "/data/source",
            targetPath: "/backup",
            cron: "0 2 * * *",
            criticalThreshold: 1,
            enabled: true,
            nodeIds: [],
            verifyEnabled: false,
            verifySampleRate: 0,
          })}
        >
          保存策略
        </button>
      </div>
    );
  },
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    batchTogglePolicies: (...args: unknown[]) => batchTogglePoliciesMock(...args),
    clonePolicyFromTemplate: (...args: unknown[]) => clonePolicyFromTemplateMock(...args),
    getPolicies: (...args: unknown[]) => getPoliciesMock(...args),
  },
}));

vi.mock("@/hooks/use-confirm", () => ({
  useConfirm: () => ({
    confirm: confirmMock,
    dialog: null,
  }),
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    success: (...args: unknown[]) => toastSuccessMock(...args),
    error: (...args: unknown[]) => toastErrorMock(...args),
  },
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => authRef.current,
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
    nodes: [],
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
  };
  policiesRef.current = {
    policies: [
      {
        id: 1,
        name: "每日备份",
        sourcePath: "/data/source",
        targetPath: "/data/target",
        cron: "0 2 * * *",
        naturalLanguage: "每天凌晨 2 点",
        criticalThreshold: 1,
        enabled: true,
      },
      {
        id: 2,
        name: "每小时备份",
        sourcePath: "/data/hourly",
        targetPath: "/backup/hourly",
        cron: "0 * * * *",
        naturalLanguage: "每小时整点",
        criticalThreshold: 2,
        enabled: false,
      },
    ],
    createPolicy: vi.fn().mockResolvedValue(77),
    updatePolicy: vi.fn().mockResolvedValue(undefined),
    deletePolicy: vi.fn().mockResolvedValue(undefined),
    togglePolicy: vi.fn().mockResolvedValue(undefined),
    refreshPolicies: vi.fn().mockResolvedValue(undefined),
    policiesLoading: false,
    policiesError: null,
    policiesLoaded: true,
    updatePolicySchedule: vi.fn(),
    ...(overrides?.policies !== undefined ? { policies: overrides.policies } : {}),
    ...(overrides?.createPolicy !== undefined ? { createPolicy: overrides.createPolicy } : {}),
    ...(overrides?.updatePolicy !== undefined ? { updatePolicy: overrides.updatePolicy } : {}),
    ...(overrides?.deletePolicy !== undefined ? { deletePolicy: overrides.deletePolicy } : {}),
    ...(overrides?.togglePolicy !== undefined ? { togglePolicy: overrides.togglePolicy } : {}),
    ...(overrides?.refreshPolicies !== undefined ? { refreshPolicies: overrides.refreshPolicies } : {}),
    ...(overrides?.policiesLoading !== undefined ? { policiesLoading: overrides.policiesLoading } : {}),
    ...(overrides?.policiesError !== undefined ? { policiesError: overrides.policiesError } : {}),
    ...(overrides?.policiesLoaded !== undefined ? { policiesLoaded: overrides.policiesLoaded } : {}),
  };
}

function renderPolicies(initialEntry = "/app/policies") {
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <PoliciesPage />
    </MemoryRouter>
  );
}

function manyPolicies(count: number): PolicyFixture[] {
  return Array.from({ length: count }, (_, index) => ({
    id: index + 1,
    name: `策略 ${index + 1}`,
    sourcePath: `/data/${index + 1}`,
    targetPath: `/backup/${index + 1}`,
    cron: "0 2 * * *",
    naturalLanguage: "每天凌晨 2 点",
    criticalThreshold: 1,
    enabled: true,
  }));
}

function withTemplate(policies: PolicyFixture[]): PolicyFixture[] {
  return policies.map((policy) => (policy.id === 2 ? { ...policy, isTemplate: true } : policy));
}

function LocationProbe() {
  const location = useLocation();
  return <output data-testid="location">{`${location.pathname}${location.search}`}</output>;
}

function HistoryControls() {
  const navigate = useNavigate();
  return (
    <>
      <button type="button" onClick={() => navigate(-1)}>history-back</button>
      <button type="button" onClick={() => navigate(1)}>history-forward</button>
    </>
  );
}

function PoliciesTargetHarness({ initialEntry }: { initialEntry: string }) {
  return (
    <MemoryRouter initialEntries={[initialEntry]}>
      <Routes>
        <Route path="/from" element={<Link to="/app/policies?policyId=21&view=archive">打开策略定位</Link>} />
        <Route path="/app/tasks" element={<LocationProbe />} />
        <Route
          path="/app/policies"
          element={(
            <>
              <HistoryControls />
              <PoliciesPage />
              <LocationProbe />
            </>
          )}
        />
      </Routes>
    </MemoryRouter>
  );
}

describe("PoliciesPage", () => {
  beforeEach(() => {
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: createMemoryStorage(),
    });
    window.localStorage.clear();
    authRef.current = { token: "test-token", role: "admin", authTransitioning: false };
    confirmMock.mockReset();
    confirmMock.mockResolvedValue(true);
    toastSuccessMock.mockClear();
    toastErrorMock.mockClear();
    policyEditorMock.mockClear();
    batchTogglePoliciesMock.mockReset();
    batchTogglePoliciesMock.mockResolvedValue(undefined);
    clonePolicyFromTemplateMock.mockReset();
    clonePolicyFromTemplateMock.mockResolvedValue({ id: 99 });
    createContext();
  });

  it("渲染策略工作台标题、摘要和数据面", () => {
    const { container } = render(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );

    expect(
      screen.getByRole("heading", { level: 1, name: "策略" })
    ).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { level: 2, name: "每日备份" })
    ).toBeInTheDocument();
    expect(screen.queryByRole("heading", { level: 3 })).not.toBeInTheDocument();
    expect(container.querySelector(".sticky-filter")).toBeNull();
    expect(screen.getByText("启用 1")).toBeInTheDocument();
    expect(screen.getByText("停用 1")).toBeInTheDocument();
    expect(screen.queryByText("策略清单")).not.toBeInTheDocument();
    expect(screen.queryByText(/已选/)).not.toBeInTheDocument();
  });

  it("重置筛选时会同时清空全局搜索并恢复策略列表", async () => {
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
        <PoliciesPage />
      </MemoryRouter>
    );

    expect(screen.getAllByText("没有符合条件的策略")).toHaveLength(2);

    await user.click(screen.getAllByRole("button", { name: "重置筛选" })[0]);

    expect(setGlobalSearchMock).toHaveBeenCalledWith("");

    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );

    expect(screen.getAllByText("每日备份").length).toBeGreaterThan(0);
  });

  it("admin 在桌面表格和移动卡片上可以切换、克隆、批量启停、删除并保存策略", async () => {
    const user = userEvent.setup();
    const policies = withTemplate(policiesRef.current.policies as PolicyFixture[]);
    const togglePolicy = vi.fn().mockResolvedValue(undefined);
    const deletePolicy = vi.fn().mockResolvedValue(undefined);
    const updatePolicy = vi.fn().mockResolvedValue(undefined);
    createContext({ policies, togglePolicy, deletePolicy, updatePolicy });

    renderPolicies();

    expect(screen.getAllByText("每日备份").length).toBeGreaterThanOrEqual(2);
    expect(screen.getAllByText("源路径：/data/source").length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText("/data/source").length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByRole("button", { name: "新增策略" })).toHaveLength(1);
    expect(screen.getAllByRole("switch")).toHaveLength(4);
    expect(screen.getAllByRole("button", { name: "编辑策略" })).toHaveLength(4);
    expect(screen.getAllByRole("button", { name: "从模板 每小时备份 创建策略" })).toHaveLength(2);
    expect(policyEditorMock).toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "新增策略" }));
    expect(screen.getByRole("dialog", { name: "策略编辑器" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "关闭策略编辑器" }));
    expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();

    await user.click(screen.getAllByRole("button", { name: "编辑策略" })[0]);
    expect(screen.getByRole("dialog", { name: "策略编辑器" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "保存策略" }));
    await waitFor(() => {
      expect(updatePolicy).toHaveBeenCalledWith(1, expect.objectContaining({
        name: "每日备份",
        sourcePath: "/data/source",
      }));
    });
    expect(toastSuccessMock).toHaveBeenCalled();
    expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();

    toastSuccessMock.mockClear();
    await user.click(screen.getAllByRole("switch", { name: "停用策略 每日备份" })[0]);
    await waitFor(() => {
      expect(togglePolicy).toHaveBeenCalledWith(1);
    });
    expect(toastSuccessMock).toHaveBeenCalled();

    toastSuccessMock.mockClear();
    await user.click(screen.getAllByRole("button", { name: "从模板 每小时备份 创建策略" })[0]);
    await waitFor(() => {
      expect(clonePolicyFromTemplateMock).toHaveBeenCalledWith("test-token", 2);
    });
    expect(toastSuccessMock).toHaveBeenCalled();

    toastSuccessMock.mockClear();
    await user.click(screen.getAllByRole("checkbox", { name: "选择策略 每日备份" })[0]);
    expect(screen.getByRole("button", { name: "批量停用 (1)" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "批量启用 (1)" }));
    await waitFor(() => {
      expect(batchTogglePoliciesMock).toHaveBeenCalledWith("test-token", [1], true);
    });
    expect(toastSuccessMock).toHaveBeenCalled();

    toastSuccessMock.mockClear();
    await user.click(screen.getAllByRole("button", { name: "删除策略 每日备份" })[0]);
    await waitFor(() => {
      expect(deletePolicy).toHaveBeenCalledWith(1);
    });
    expect(confirmMock).toHaveBeenCalledTimes(1);
    expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({
      confirmText: "删除",
      tone: "destructive",
    }));
    expect(toastSuccessMock).toHaveBeenCalled();
  });

  it("admin 从桌面和移动空态新增策略会创建记录", async () => {
    const user = userEvent.setup();
    const createPolicy = vi.fn().mockResolvedValue(77);
    createContext({ globalSearch: "does-not-match", createPolicy });

    renderPolicies();

    const addButtons = screen.getAllByRole("button", { name: "新增策略" });
    expect(addButtons.length).toBeGreaterThanOrEqual(3);
    await user.click(addButtons[addButtons.length - 1]);
    expect(screen.getByRole("dialog", { name: "策略编辑器" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "保存策略" }));
    await waitFor(() => {
      expect(createPolicy).toHaveBeenCalledWith(expect.objectContaining({
        name: "新建策略",
        sourcePath: "/data/source",
      }));
    });
    expect(toastSuccessMock).toHaveBeenCalled();
  });

  it("仅数据库策略保存时清除已隐藏的源路径", async () => {
    const createPolicy = vi.fn().mockResolvedValue(77);
    createContext({ createPolicy });
    renderPolicies();

    const { onSave } = policyEditorMock.mock.lastCall![0];
    await act(async () => {
      await onSave({
        name: "数据库",
        sourcePath: "/typed/then/hidden",
        cron: "0 2 * * *",
        criticalThreshold: 1,
        enabled: true,
        appProfile: "mysql",
        appCredentialId: 4,
        backupScope: "database_only",
      });
    });

    expect(createPolicy).toHaveBeenCalledWith(expect.objectContaining({
      sourcePath: "",
      backupScope: "database_only",
    }));
  });

  it("新的数据库策略按返回编号指向关联任务，并说明还不能备份", async () => {
    const createPolicy = vi.fn().mockResolvedValue(77);
    createContext({ createPolicy });
    renderPolicies();
    const save = async (patch: Record<string, unknown>) => {
      const { onSave } = policyEditorMock.mock.lastCall![0];
      await act(async () => {
        await onSave({
          name: "整库", sourcePath: "/data", cron: "0 2 * * *", criticalThreshold: 1, enabled: true,
          appProfile: "postgres", appCredentialId: 4, backupScope: "database_only", ...patch,
        });
      });
    };

    await save({ nodeIds: [3] });
    expect(screen.getByRole("link", { name: "去准备备份目录" })).toHaveAttribute("href", "/app/tasks?policyId=77");
    expect(screen.getByText("策略 整库 已保存，还不能备份")).toBeInTheDocument();

    // Without nodes no task exists, and file copies need no preparation.
    await save({ nodeIds: [] });
    expect(screen.queryByRole("link", { name: "去准备备份目录" })).not.toBeInTheDocument();
    await save({ nodeIds: [3], backupScope: "database_and_files" });
    expect(screen.queryByRole("link", { name: "去准备备份目录" })).not.toBeInTheDocument();
  });

  describe("从其他页面打开新建策略", () => {
    function StateProbe() {
      const location = useLocation();
      return <output data-testid="state">{`${location.search}|${JSON.stringify(location.state)}`}</output>;
    }
    const renderIntent = (state: unknown) => render(
      <StrictMode>
        <MemoryRouter initialEntries={[{ pathname: "/app/policies", search: "?view=archive", state }]}>
          <PoliciesPage />
          <StateProbe />
        </MemoryRouter>
      </StrictMode>,
    );

    it("只打开一次并保留其他状态", async () => {
      const user = userEvent.setup();
      renderIntent({ openCreatePolicy: true, keep: "yes" });
      expect(await screen.findByRole("dialog", { name: "策略编辑器" })).toBeInTheDocument();
      expect(screen.getByTestId("state")).toHaveTextContent('?view=archive|{"keep":"yes"}');
      await user.click(screen.getByRole("button", { name: "关闭策略编辑器" }));
      expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    });

    it("非管理员只清除请求", async () => {
      authRef.current.role = "operator";
      renderIntent({ openCreatePolicy: true });
      await waitFor(() => expect(screen.getByTestId("state")).toHaveTextContent("?view=archive|null"));
      expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    });

    it("忽略不是 true 的值", () => {
      renderIntent({ openCreatePolicy: "true" });
      expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    });

    it("携带 database_only 意图时一次性默认仅数据库，普通新建仍无预设范围", async () => {
      const user = userEvent.setup();
      renderIntent({ openCreatePolicy: true, createPolicyScope: "database_only", keep: "yes" });
      expect(await screen.findByRole("dialog", { name: "策略编辑器" })).toBeInTheDocument();
      expect(policyEditorMock.mock.lastCall?.[0]).toMatchObject({ initialBackupScope: "database_only" });
      expect(screen.getByTestId("state")).toHaveTextContent('?view=archive|{"keep":"yes"}');
      await user.click(screen.getByRole("button", { name: "关闭策略编辑器" }));
      await user.click(screen.getByRole("button", { name: "新增策略" }));
      expect(policyEditorMock.mock.lastCall?.[0].initialBackupScope).toBeUndefined();
    });

    it("非管理员同时清除 createPolicyScope 且不打开编辑器", async () => {
      authRef.current.role = "operator";
      renderIntent({ openCreatePolicy: true, createPolicyScope: "database_only" });
      await waitFor(() => expect(screen.getByTestId("state")).toHaveTextContent("?view=archive|null"));
      expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    });
  });

  it.each([new ApiError(500, "sync failed"), new TypeError("fetch failed")])("keeps the editor open for verification after an ambiguous save %s", async (error) => {
    const user = userEvent.setup();
    const updatePolicy = vi.fn().mockRejectedValue(error);
    createContext({ updatePolicy });
    renderPolicies();
    await user.click(screen.getAllByRole("button", { name: "编辑策略" })[0]);
    await user.click(screen.getByRole("button", { name: "保存策略" }));
    expect(screen.getByRole("alert")).toHaveTextContent("请先刷新策略列表");
    expect(screen.getByRole("button", { name: "保存策略" })).toBeDisabled();
    getPoliciesMock.mockReset().mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(policiesRef.current.policies);
    await user.click(screen.getByRole("button", { name: "核对已保存策略" }));
    expect(await screen.findByText(/策略列表加载失败/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存策略" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "核对已保存策略" }));
    expect(await screen.findByText(/同名记录不能证明/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存策略" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "继续编辑此草稿" }));
    expect(screen.getByRole("button", { name: "保存策略" })).toBeEnabled();
    expect(getPoliciesMock).toHaveBeenCalledWith("test-token", expect.objectContaining({ signal: expect.any(AbortSignal) }));
    expect(updatePolicy).toHaveBeenCalledTimes(1);
    expect(toastSuccessMock).not.toHaveBeenCalled();
  });

  it("checks the submitted name after an unconfirmed policy creation", async () => {
    const user = userEvent.setup();
    const createPolicy = vi.fn().mockRejectedValueOnce(new TypeError("offline"));
    createContext({ createPolicy });
    getPoliciesMock.mockReset().mockResolvedValueOnce([
      { id: 3, name: "新建策略", cron: "@daily", sourcePath: "/data", targetPath: "/backup" },
      { id: 4, name: "unrelated", cron: "@daily", sourcePath: "/data", targetPath: "/backup" },
    ]);
    renderPolicies();
    await user.click(screen.getAllByRole("button", { name: "新增策略" })[0]);
    await user.click(screen.getByRole("button", { name: "保存策略" }));
    await user.click(screen.getByRole("button", { name: "核对已保存策略" }));
    expect(await screen.findByText(/#3 · 新建策略/)).toBeInTheDocument();
    expect(screen.queryByText(/#4 · unrelated/)).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存策略" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "继续编辑此草稿" }));
    expect(screen.getByRole("button", { name: "保存策略" })).toBeEnabled();
    expect(createPolicy).toHaveBeenCalledTimes(1);
  });

  it("allows discarding an unconfirmed draft while a read is pending without affecting the next editor", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<PolicyFixture[]>();
    const updatePolicy = vi.fn().mockRejectedValueOnce(new TypeError("offline"));
    createContext({ updatePolicy });
    getPoliciesMock.mockReset().mockReturnValueOnce(pending.promise);
    renderPolicies();
    await user.click(screen.getAllByRole("button", { name: "编辑策略" })[0]);
    await user.click(screen.getByRole("button", { name: "保存策略" }));
    expect(screen.getByText(/关闭将放弃此草稿/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "核对已保存策略" }));
    const signal = getPoliciesMock.mock.calls[0][1].signal as AbortSignal;
    await user.click(screen.getByRole("button", { name: "关闭策略编辑器" }));
    expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    expect(signal.aborted).toBe(true);
    await user.click(screen.getAllByRole("button", { name: "编辑策略" })[0]);
    await act(async () => pending.resolve(policiesRef.current.policies as PolicyFixture[]));
    expect(screen.queryByRole("button", { name: "继续编辑此草稿" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存策略" })).toBeEnabled();
    expect(updatePolicy).toHaveBeenCalledTimes(1);
  });

  it("discards a pending policy readback when the role changes", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<PolicyFixture[]>();
    createContext({ updatePolicy: vi.fn().mockRejectedValueOnce(new TypeError("offline")) });
    getPoliciesMock.mockReset().mockReturnValueOnce(pending.promise);
    const view = renderPolicies();
    await user.click(screen.getAllByRole("button", { name: "编辑策略" })[0]);
    await user.click(screen.getByRole("button", { name: "保存策略" }));
    await user.click(screen.getByRole("button", { name: "核对已保存策略" }));
    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter initialEntries={["/app/policies"]}><PoliciesPage /></MemoryRouter>);
    await act(async () => pending.resolve(policiesRef.current.policies as PolicyFixture[]));
    expect(screen.queryByRole("button", { name: "继续编辑此草稿" })).not.toBeInTheDocument();
  });

  it("保存被旧单文件保护拒绝时提供关联任务入口", async () => {
    const updatePolicy = vi.fn().mockRejectedValue(new ApiError(409, "conflict", {
      code: 409,
      message: "conflict",
      data: { error_code: "database_repair_required" },
    }));
    createContext({ updatePolicy });
    render(<PoliciesTargetHarness initialEntry="/app/policies" />);

    const { onSave } = policyEditorMock.mock.lastCall![0];
    await act(async () => {
      await onSave({ id: 2, name: "旧策略", sourcePath: "/data", cron: "0 2 * * *", criticalThreshold: 1, enabled: true });
    });

    expect(toastSuccessMock).not.toHaveBeenCalled();
    const options = toastErrorMock.mock.calls[0][1] as { action: { label: string; onClick: () => void } };
    expect(options.action.label).toBe("查看关联任务");
    await act(async () => options.action.onClick());
    expect(screen.getByTestId("location")).toHaveTextContent("/app/tasks?policyId=2");
  });

  it("服务端拒绝切换备份范围时说明原因并保留编辑窗口", async () => {
    const user = userEvent.setup();
    const updatePolicy = vi.fn().mockRejectedValue(new ApiError(409, "conflict", {
      code: 409,
      message: "conflict",
      data: { error_code: "backup_scope_change_blocked" },
    }));
    createContext({ updatePolicy });
    renderPolicies();

    await user.click(screen.getAllByRole("button", { name: "编辑策略" })[0]);
    await user.click(screen.getByRole("button", { name: "保存策略" }));

    await waitFor(() => expect(toastErrorMock).toHaveBeenCalledWith(expect.stringContaining("请新建策略")));
    expect(screen.getByRole("dialog", { name: "策略编辑器" })).toBeInTheDocument();
  });

  it("列表说明数据库备份范围，并把旧单文件策略引导到关联任务", () => {
    const [first, second] = policiesRef.current.policies as PolicyFixture[];
    createContext({
      policies: [
        { ...first, sourcePath: "", backupScope: "database_only" },
        { ...second, sourcePath: "/tmp/xirang-mysql-backup.sql", backupScope: "", legacyExportSource: true },
      ],
    });
    renderPolicies();

    expect(screen.getAllByText("整个数据库服务")).toHaveLength(2);
    const links = screen.getAllByRole("link", { name: "查看关联任务 每小时备份" });
    expect(links).toHaveLength(2);
    for (const link of links) expect(link).toHaveAttribute("href", "/app/tasks?policyId=2");
  });

  it.each([
    ["operator", "operator"],
    ["viewer", "viewer"],
    ["null", null],
  ] as const)("%s 在桌面表格和移动卡片上不能写策略，读取内容仍保留", (_label, role) => {
    authRef.current = { token: "test-token", role, authTransitioning: false };
    const policies = withTemplate(policiesRef.current.policies as PolicyFixture[]);
    createContext({ policies });
    policyEditorMock.mockClear();

    renderPolicies();

    expect(screen.getAllByText("每日备份").length).toBeGreaterThanOrEqual(2);
    expect(screen.getAllByText("每小时备份").length).toBeGreaterThanOrEqual(2);
    expect(screen.getAllByText("源路径：/data/source").length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText("/data/source").length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText("暂无演练").length).toBeGreaterThanOrEqual(2);
    expect(screen.getAllByText("启用").length).toBeGreaterThanOrEqual(2);
    expect(screen.getAllByText("停用").length).toBeGreaterThanOrEqual(2);
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "新增策略" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "编辑策略" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "删除策略 每日备份" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "从模板 每小时备份 创建策略" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /批量启用/ })).not.toBeInTheDocument();
    expect(screen.queryByText("已选 0 个策略")).not.toBeInTheDocument();
    expect(policyEditorMock).not.toHaveBeenCalled();
    expect(policiesRef.current.refreshPolicies).toHaveBeenCalled();
    expect(nodesRef.current.refreshNodes).toHaveBeenCalled();
    expect(policiesRef.current.createPolicy).not.toHaveBeenCalled();
    expect(policiesRef.current.updatePolicy).not.toHaveBeenCalled();
    expect(policiesRef.current.deletePolicy).not.toHaveBeenCalled();
    expect(policiesRef.current.togglePolicy).not.toHaveBeenCalled();
    expect(batchTogglePoliciesMock).not.toHaveBeenCalled();
    expect(clonePolicyFromTemplateMock).not.toHaveBeenCalled();
  });

  it("非管理员空筛选结果只保留清空筛选，不挂载编辑器", () => {
    authRef.current = { token: "test-token", role: "viewer", authTransitioning: false };
    createContext({ globalSearch: "does-not-match" });
    policyEditorMock.mockClear();

    renderPolicies();

    expect(screen.getAllByRole("button", { name: "清空筛选" }).length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "新增策略" })).not.toBeInTheDocument();
    expect(policyEditorMock).not.toHaveBeenCalled();
    expect(policiesRef.current.refreshPolicies).toHaveBeenCalled();
  });

  it("编辑器与批量选择在降级后关闭，恢复管理员不会重新打开", async () => {
    const user = userEvent.setup();
    const view = renderPolicies();

    await user.click(screen.getAllByRole("checkbox", { name: "选择策略 每日备份" })[0]);
    expect(screen.getByRole("button", { name: "批量启用 (1)" })).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "编辑策略" })[0]);
    expect(screen.getByRole("dialog", { name: "策略编辑器" })).toBeInTheDocument();

    policyEditorMock.mockClear();
    authRef.current = { token: "test-token", role: "viewer", authTransitioning: false };
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );

    expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    expect(policyEditorMock).not.toHaveBeenCalled();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /批量启用/ })).not.toBeInTheDocument();
    expect(screen.getAllByText("每日备份").length).toBeGreaterThanOrEqual(2);
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();

    authRef.current = { token: "test-token", role: "admin", authTransitioning: false };
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );

    expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /批量启用/ })).not.toBeInTheDocument();
    expect(screen.getAllByRole("checkbox", { name: "选择策略 每日备份" })[0]).not.toBeChecked();
    expect(screen.getAllByRole("switch").length).toBeGreaterThan(0);
  });

  it("删除确认挂起后降级，不再删除也不提示成功", async () => {
    const user = userEvent.setup();
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    const deletePolicy = vi.fn().mockResolvedValue(undefined);
    createContext({ deletePolicy });

    const view = renderPolicies();
    await user.click(screen.getAllByRole("button", { name: "删除策略 每日备份" })[0]);
    expect(confirmMock).toHaveBeenCalledTimes(1);

    authRef.current = { token: "test-token", role: "viewer", authTransitioning: false };
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );

    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(deletePolicy).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();
  });

  it.each([
    ["role", { token: "test-token", role: "operator" as const, authTransitioning: false }, { token: "test-token", role: "admin" as const, authTransitioning: false }],
    ["token", { token: "other-token", role: "admin" as const, authTransitioning: false }, { token: "test-token", role: "admin" as const, authTransitioning: false }],
  ])("删除确认期间 %s 发生 A-B-A 后，即使回到原身份也不删除", async (_kind, mid, restored) => {
    const user = userEvent.setup();
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    const deletePolicy = vi.fn().mockResolvedValue(undefined);
    createContext({ deletePolicy });

    const view = renderPolicies();
    await user.click(screen.getAllByRole("button", { name: "删除策略 每日备份" })[0]);
    expect(confirmMock).toHaveBeenCalledTimes(1);

    authRef.current = mid;
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );
    authRef.current = restored;
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );

    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(deletePolicy).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();
  });

  it("批量启停返回时身份已降级，不提示成功且不重复刷新", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<void>();
    batchTogglePoliciesMock.mockImplementationOnce(() => pending.promise);
    const view = renderPolicies();
    const refreshPolicies = policiesRef.current.refreshPolicies as ReturnType<typeof vi.fn>;

    await user.click(screen.getAllByRole("checkbox", { name: "选择策略 每日备份" })[0]);
    await user.click(screen.getByRole("button", { name: "批量启用 (1)" }));
    expect(batchTogglePoliciesMock).toHaveBeenCalledTimes(1);
    const refreshCalls = refreshPolicies.mock.calls.length;

    authRef.current = { token: "test-token", role: "operator", authTransitioning: false };
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );
    await act(async () => {
      pending.resolve();
    });

    expect(batchTogglePoliciesMock).toHaveBeenCalledTimes(1);
    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(toastErrorMock).not.toHaveBeenCalled();
    expect(refreshPolicies).toHaveBeenCalledTimes(refreshCalls);
  });

  it("保存成功返回时身份已降级，不提示成功，恢复管理员也不会重新打开编辑器", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<void>();
    const createPolicy = vi.fn(() => pending.promise);
    createContext({ createPolicy });
    const view = renderPolicies();

    await user.click(screen.getByRole("button", { name: "新增策略" }));
    await user.click(screen.getByRole("button", { name: "保存策略" }));
    expect(createPolicy).toHaveBeenCalledTimes(1);

    authRef.current = { token: "test-token", role: "viewer", authTransitioning: false };
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );
    await act(async () => {
      pending.resolve();
    });

    expect(toastSuccessMock).not.toHaveBeenCalled();
    authRef.current = { token: "test-token", role: "admin", authTransitioning: false };
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );
    expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
  });

  it("保存失败返回时身份已降级，不提示错误", async () => {
    const user = userEvent.setup();
    const pending = createDeferred<void>();
    const updatePolicy = vi.fn(() => pending.promise);
    createContext({ updatePolicy });
    const view = renderPolicies();

    await user.click(screen.getAllByRole("button", { name: "编辑策略" })[0]);
    await user.click(screen.getByRole("button", { name: "保存策略" }));
    expect(updatePolicy).toHaveBeenCalledTimes(1);

    authRef.current = { token: "test-token", role: "operator", authTransitioning: false };
    view.rerender(
      <MemoryRouter>
        <PoliciesPage />
      </MemoryRouter>
    );
    await act(async () => {
      pending.reject(new Error("save failed"));
    });

    expect(toastErrorMock).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();
  });

  it("链接进入第 2 页目标时忽略不匹配的已存关键词且不打开编辑器", async () => {
    const user = userEvent.setup();
    const policies = manyPolicies(25);
    createContext({ policies });
    const view = render(<PoliciesTargetHarness initialEntry="/app/policies" />);

    expect(screen.getAllByText("策略 1").length).toBeGreaterThan(0);
    expect(screen.queryByText("策略 21")).not.toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "下一页" })[0]);
    expect(screen.getAllByText("第 2 页 · 共 25 条").length).toBeGreaterThan(0);
    expect(screen.getAllByText("策略 21").length).toBeGreaterThan(0);
    expect(screen.queryByText("策略 1")).not.toBeInTheDocument();

    window.localStorage.setItem("xirang.policies.keyword", "不匹配关键字");
    view.unmount();
    createContext({ policies });
    render(<PoliciesTargetHarness initialEntry="/from" />);
    await user.click(screen.getByRole("link", { name: "打开策略定位" }));

    expect(screen.getByTestId("location")).toHaveTextContent("/app/policies?policyId=21&view=archive");
    expect(screen.queryByRole("textbox", { name: "搜索策略、路径或cron表达式" })).not.toBeInTheDocument();
    expect(screen.getAllByText("策略 21").length).toBeGreaterThan(0);
    expect(screen.queryByText("策略 1")).not.toBeInTheDocument();
    expect(screen.queryByText("策略 20")).not.toBeInTheDocument();
    expect(screen.queryByText("没有符合条件的策略")).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "已定位策略 策略 21（ID 21）" })).toHaveFocus();
    expect(screen.getByRole("heading", { level: 3, name: "策略 21" })).toBeInTheDocument();
    expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    expect(policiesRef.current.createPolicy).not.toHaveBeenCalled();
    expect(policiesRef.current.updatePolicy).not.toHaveBeenCalled();
    expect(policiesRef.current.deletePolicy).not.toHaveBeenCalled();
    expect(window.localStorage.getItem("xirang.policies.keyword")).toBe("不匹配关键字");
  });

  it("显示全部只删除 policyId 并恢复关键词，后退和前进恢复定位", async () => {
    const user = userEvent.setup();
    window.localStorage.setItem("xirang.policies.keyword", "每小时");
    render(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1&view=archive" />);

    expect(screen.getByTestId("location")).toHaveTextContent("/app/policies?policyId=1&view=archive");
    expect(screen.queryByRole("textbox", { name: "搜索策略、路径或cron表达式" })).not.toBeInTheDocument();
    expect(screen.getAllByText("每日备份").length).toBeGreaterThan(0);
    expect(screen.queryByText("每小时备份")).not.toBeInTheDocument();
    expect(window.localStorage.getItem("xirang.policies.keyword")).toBe("每小时");

    await user.click(screen.getByRole("button", { name: "显示全部策略" }));
    expect(screen.getByTestId("location")).toHaveTextContent("/app/policies?view=archive");
    expect(screen.getByTestId("location").textContent).not.toContain("policyId");
    expect(screen.getByRole("textbox", { name: "搜索策略、路径或cron表达式" })).toHaveValue("每小时");
    expect(screen.queryByText("每日备份")).not.toBeInTheDocument();
    expect(screen.getAllByText("每小时备份").length).toBeGreaterThan(0);

    await user.click(screen.getByRole("button", { name: "history-back" }));
    expect(screen.getByTestId("location")).toHaveTextContent("/app/policies?policyId=1&view=archive");
    expect(screen.queryByRole("textbox", { name: "搜索策略、路径或cron表达式" })).not.toBeInTheDocument();
    expect(screen.getAllByText("每日备份").length).toBeGreaterThan(0);
    expect(screen.queryByText("每小时备份")).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "已定位策略 每日备份（ID 1）" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "history-forward" }));
    expect(screen.getByTestId("location")).toHaveTextContent("/app/policies?view=archive");
    expect(screen.getByRole("textbox", { name: "搜索策略、路径或cron表达式" })).toHaveValue("每小时");
    expect(screen.getAllByText("每小时备份").length).toBeGreaterThan(0);
  });

  it.each([
    ["zero", "/app/policies?policyId=0"],
    ["negative", "/app/policies?policyId=-1"],
    ["decimal", "/app/policies?policyId=1.5"],
    ["signed", "/app/policies?policyId=%2B1"],
    ["leading zero", "/app/policies?policyId=01"],
    ["exponent", "/app/policies?policyId=1e2"],
    ["empty", "/app/policies?policyId="],
    ["unsafe", "/app/policies?policyId=9007199254740993"],
    ["duplicate", "/app/policies?policyId=1&policyId=2"],
  ])("拒绝无效 policyId（%s）且不定位任何策略", (_label, entry) => {
    window.localStorage.setItem("xirang.policies.keyword", "不匹配关键字");
    const policies = manyPolicies(2);
    policies.push({
      id: 9007199254740992,
      name: "越界舍入策略",
      sourcePath: "/data/rounded",
      targetPath: "/backup/rounded",
      cron: "0 2 * * *",
      naturalLanguage: "每天凌晨 2 点",
      criticalThreshold: 1,
      enabled: true,
    });
    createContext({ policies });
    render(<PoliciesTargetHarness initialEntry={entry} />);

    expect(screen.getByText("策略定位参数无效。")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "显示全部策略" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: /已定位策略/ })).not.toBeInTheDocument();
    expect(screen.queryByText("找不到该策略或当前账户不可见。")).not.toBeInTheDocument();
    expect(screen.queryByRole("textbox", { name: "搜索策略、路径或cron表达式" })).not.toBeInTheDocument();
    expect(screen.getByTestId("location").textContent).toContain("policyId");
    expect(screen.queryByRole("dialog", { name: "策略编辑器" })).not.toBeInTheDocument();
    expect(screen.getAllByText("策略 1").length).toBeGreaterThan(0);
    expect(screen.getAllByText("策略 2").length).toBeGreaterThan(0);
    expect(screen.getAllByText("越界舍入策略").length).toBeGreaterThan(0);
    expect(screen.queryByText("没有符合条件的策略")).not.toBeInTheDocument();
  });

  it("接受唯一的最大安全整数 policyId", () => {
    const id = Number.MAX_SAFE_INTEGER;
    createContext({
      policies: [{
        ...manyPolicies(1)[0],
        id,
        name: "边界策略",
      }],
    });
    render(<PoliciesTargetHarness initialEntry={`/app/policies?policyId=${id}`} />);
    expect(screen.getByRole("heading", { name: `已定位策略 边界策略（ID ${id}）` })).toHaveFocus();
    expect(screen.queryByText("策略定位参数无效。")).not.toBeInTheDocument();
    expect(screen.getAllByText("边界策略").length).toBeGreaterThan(0);
  });

  it("成功加载但目标不可见时提示不可见，不宣称已删除", () => {
    render(<PoliciesTargetHarness initialEntry="/app/policies?policyId=999" />);
    expect(screen.getAllByText("找不到该策略或当前账户不可见。")).toHaveLength(2);
    expect(screen.queryByText(/已删除/)).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: /已定位策略/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重试" })).not.toBeInTheDocument();
    expect(screen.queryByText("没有符合条件的策略")).not.toBeInTheDocument();
    expect(screen.queryByText("每日备份")).not.toBeInTheDocument();
    expect(screen.queryByText("策略数据加载中")).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "显示全部策略" })).toHaveLength(2);
  });

  it("加载失败时只提供重试，不用旧库存宣布已找到或目标不存在", async () => {
    const user = userEvent.setup();
    const refreshPolicies = vi.fn().mockResolvedValue(undefined);
    createContext({
      policiesError: "策略列表加载失败",
      policiesLoaded: true,
      refreshPolicies,
    });
    render(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1" />);
    expect(screen.getByText("策略列表加载失败")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "重试" })).toBeInTheDocument();
    expect(screen.queryByText("找不到该策略或当前账户不可见。")).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: /已定位策略/ })).not.toBeInTheDocument();
    expect(screen.queryByText("每日备份")).not.toBeInTheDocument();
    expect(screen.queryByText("策略数据加载中")).not.toBeInTheDocument();
    expect(screen.queryByText("没有符合条件的策略")).not.toBeInTheDocument();
    refreshPolicies.mockClear();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(refreshPolicies).toHaveBeenCalledTimes(1);
  });

  it("目标库存尚未成功加载时不显示缺失或定位", () => {
    createContext({
      policies: [],
      policiesLoaded: false,
      policiesLoading: true,
      policiesError: null,
    });
    render(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1" />);
    expect(screen.getAllByText("策略数据加载中").length).toBeGreaterThan(0);
    expect(screen.queryByText("找不到该策略或当前账户不可见。")).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: /已定位策略/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重试" })).not.toBeInTheDocument();
  });

  it("身份转换期间不定位旧库存，同令牌刷新不抢焦点，换令牌后要等新库存才定位一次", () => {
    authRef.current = { token: "test-token", role: "admin", authTransitioning: true };
    const view = render(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1" />);
    expect(screen.queryByRole("heading", { name: /已定位策略/ })).not.toBeInTheDocument();
    expect(screen.queryByText("找不到该策略或当前账户不可见。")).not.toBeInTheDocument();
    expect(screen.queryByText("每日备份")).not.toBeInTheDocument();
    expect(screen.getByText("策略数据加载中")).toBeInTheDocument();

    authRef.current = { token: "test-token", role: "admin", authTransitioning: false };
    view.rerender(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1" />);
    const locatedName = "已定位策略 每日备份（ID 1）";
    expect(screen.getByRole("heading", { name: locatedName })).toHaveFocus();
    expect(screen.getAllByText("每日备份").length).toBeGreaterThan(0);

    screen.getByRole("button", { name: "显示全部策略" }).focus();
    const current = policiesRef.current;
    policiesRef.current = {
      ...current,
      policies: (current.policies as PolicyFixture[]).map((policy) => ({ ...policy })),
    };
    view.rerender(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1" />);
    expect(screen.getByRole("button", { name: "显示全部策略" })).toHaveFocus();
    expect(screen.getByRole("heading", { name: locatedName })).not.toHaveFocus();

    authRef.current = { token: "next-token", role: "admin", authTransitioning: false };
    policiesRef.current = {
      ...policiesRef.current,
      policiesLoaded: false,
      policiesLoading: true,
      policiesError: null,
    };
    view.rerender(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1" />);
    expect(screen.queryByRole("heading", { name: /已定位策略/ })).not.toBeInTheDocument();
    expect(screen.queryByText("找不到该策略或当前账户不可见。")).not.toBeInTheDocument();
    expect(screen.queryByText("每日备份")).not.toBeInTheDocument();
    expect(screen.queryByText("没有符合条件的策略")).not.toBeInTheDocument();
    expect(screen.getByText("策略数据加载中")).toBeInTheDocument();

    policiesRef.current = {
      ...policiesRef.current,
      policies: (policiesRef.current.policies as PolicyFixture[]).map((policy) => (
        policy.id === 1 ? { ...policy, name: "令牌B备份" } : policy
      )),
      policiesLoaded: true,
      policiesLoading: false,
      policiesError: null,
    };
    view.rerender(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1" />);
    const tokenBName = "已定位策略 令牌B备份（ID 1）";
    expect(screen.getByRole("heading", { name: tokenBName })).toHaveFocus();
    expect(screen.getAllByText("令牌B备份").length).toBeGreaterThan(0);
    expect(screen.queryByText("每日备份")).not.toBeInTheDocument();

    screen.getByRole("button", { name: "显示全部策略" }).focus();
    view.rerender(<PoliciesTargetHarness initialEntry="/app/policies?policyId=1" />);
    expect(screen.getByRole("button", { name: "显示全部策略" })).toHaveFocus();
    expect(screen.getByRole("heading", { name: tokenBName })).not.toHaveFocus();
  });

  it("切换定位目标时清空选择，并且只能选中当前目标", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter initialEntries={["/app/policies"]}>
        <Routes>
          <Route
            path="/app/policies"
            element={(
              <>
                <Link to="/app/policies?policyId=2">定位每小时</Link>
                <PoliciesPage />
              </>
            )}
          />
        </Routes>
      </MemoryRouter>,
    );

    await user.click(screen.getAllByRole("checkbox", { name: "选择策略 每日备份" })[0]);
    expect(screen.getByText("已选 1 个策略")).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "定位每小时" }));
    expect(screen.queryByText(/已选/)).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: "选择策略 每日备份" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /批量启用/ })).not.toBeInTheDocument();

    await user.click(screen.getByRole("checkbox", { name: "全选策略" }));
    expect(screen.getByText("已选 1 个策略")).toBeInTheDocument();
    expect(screen.getAllByRole("checkbox", { name: "选择策略 每小时备份" })).toHaveLength(2);
    await user.click(screen.getByRole("button", { name: "批量启用 (1)" }));
    await waitFor(() => {
      expect(batchTogglePoliciesMock).toHaveBeenCalledWith("test-token", [2], true);
    });
  });

  it("加载中或加载失败时统计徽章显示破折号而非 0", () => {
    createContext({ policies: [], policiesLoaded: false, policiesLoading: true, policiesError: null });
    const view = renderPolicies();
    expect(screen.getByText("启用 —")).toBeInTheDocument();
    expect(screen.getByText("停用 —")).toBeInTheDocument();
    expect(screen.getByText("筛选 —")).toBeInTheDocument();

    createContext({ policies: [], policiesLoaded: true, policiesLoading: false, policiesError: "网络错误" });
    view.rerender(<MemoryRouter initialEntries={["/app/policies"]}><PoliciesPage /></MemoryRouter>);
    expect(screen.getByText("启用 —")).toBeInTheDocument();
    expect(screen.getByText("停用 —")).toBeInTheDocument();
    expect(screen.getByText("筛选 —")).toBeInTheDocument();
  });

  it("空库存显示“还没有策略”且不提供清空筛选，与筛选无结果区分", () => {
    createContext({ policies: [], policiesLoaded: true, policiesLoading: false, policiesError: null });
    renderPolicies();
    expect(screen.getAllByRole("heading", { level: 2, name: "还没有策略" })).toHaveLength(2);
    expect(screen.queryByRole("heading", { level: 3 })).not.toBeInTheDocument();
    expect(screen.queryByText("没有符合条件的策略")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "清空筛选" })).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "新增策略" })).toHaveLength(3);
  });

  it("API 映射的 Cron 文案不重复显示同一表达式", () => {
    createContext({
      policies: [
        {
          id: 1,
          name: "接口策略",
          sourcePath: "/data/source",
          targetPath: "/data/target",
          cron: "0 2 * * *",
          naturalLanguage: "按照 0 2 * * * 调度",
          criticalThreshold: 1,
          enabled: true,
        },
        {
          id: 2,
          name: "复杂表达式策略",
          sourcePath: "/data/complex",
          targetPath: "/data/target2",
          cron: "0 2 1 * 1",
          naturalLanguage: "按照 0 2 1 * 1 调度",
          criticalThreshold: 1,
          enabled: true,
        },
      ],
    });
    renderPolicies();
    // 桌面表格 + 移动卡片各展示 1 次表达式
    expect(screen.getAllByText(/0 2 \* \* \*/)).toHaveLength(2);
    expect(screen.getAllByText("每天 02:00 执行")).toHaveLength(2);
    expect(screen.getAllByText(/0 2 1 \* 1/)).toHaveLength(2);
    expect(screen.queryByText(/按照 0 2/)).not.toBeInTheDocument();
  });
});
