import "@testing-library/jest-dom/vitest";
import { useState } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { runAxe } from "@/test/a11y-helpers";

const confirmMock = vi.fn().mockResolvedValue(true);
const cancelPending = vi.fn();
const navigateMock = vi.fn();

const sharedRef: { current: Record<string, unknown> } = { current: {} };
const nodesRef: { current: Record<string, unknown> } = { current: {} };
const tasksRef: { current: Record<string, unknown> } = { current: {} };
const policiesRef: { current: Record<string, unknown> } = { current: {} };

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
  useTaskReceipts: () => useState([]),
}));
vi.mock("@/context/policies-context.hooks", () => ({
  usePoliciesContext: () => policiesRef.current,
}));

vi.mock("@/hooks/use-confirm", () => ({
  useConfirm: () => ({
    confirm: confirmMock,
    dialog: null,
    cancelPending,
  }),
}));

vi.mock("@/components/task-run-history", () => ({
  TaskRunHistory: () => <div>暂无执行记录</div>,
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    success: vi.fn(),
    warning: vi.fn(),
    error: vi.fn(),
  },
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    connectBackupRepository: vi.fn(),
    getTask: vi.fn(),
  },
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({
    token: "test-token",
    username: "admin",
    role: "admin",
    totpEnabled: true,
    logout: vi.fn(),
  }),
}));

function buildContext() {
  sharedRef.current = {
    loading: false,
    globalSearch: "",
    setGlobalSearch: vi.fn(),
    warning: null,
    lastSyncedAt: "",
    refreshVersion: 0,
    overviewPollVersion: 0,
    refresh: vi.fn(),
    overview: {},
    fetchOverviewTraffic: vi.fn(),
  };
  nodesRef.current = {
    nodes: [
      { id: 1, name: "node-prod-1" },
      { id: 2, name: "node-dr-2" },
    ],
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
  tasksRef.current = {
    tasks: [
      {
        id: 101,
        name: "每日备份任务",
        policyId: 1,
        policyName: "每日备份",
        nodeId: 1,
        nodeName: "node-prod-1",
        status: "success" as const,
        progress: 100,
        startedAt: "2026-02-24 10:00:00",
        lastFinishedAt: "2026-02-24 10:02:00",
        lastDurationMs: 120000,
        nextRunAt: "2026-02-24 22:00:00",
        cronSpec: "0 0 * * *",
        executorType: "rsync",
        enabled: true,
        isRemoteNode: false,
        rsyncPublication: {
          mode: "legacy_mutable" as const,
          state: "legacy" as const,
          reasonCode: "legacy" as const,
          capabilityRevision: 1,
          taskRevision: "1",
          seedFullCopyRequired: false,
          localVersioningSupported: true,
        },
        speedMbps: 32,
      },
      {
        id: 102,
        name: "活动恢复任务",
        policyId: 2,
        policyName: "活动恢复任务",
        nodeId: 2,
        nodeName: "node-dr-2",
        status: "running" as const,
        progress: 45,
        activeProgress: 45,
        hasActiveRun: true,
        startedAt: "2026-02-24 11:00:00",
        executorType: "restic",
        enabled: true,
        speedMbps: 16,
      },
    ],
    createTask: vi.fn().mockResolvedValue(201),
    updateTask: vi.fn().mockResolvedValue(undefined),
    deleteTask: vi.fn().mockResolvedValue(true),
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
  };
}

import { TasksPage } from "../tasks-page";

describe("TasksPage a11y smoke", () => {
  beforeEach(() => {
    window.localStorage.clear();
    confirmMock.mockClear();
    navigateMock.mockReset();
    buildContext();
  });

  it("初始视图无 axe violations（关 color-contrast）", async () => {
    render(
      <MemoryRouter>
        <main>
          <TasksPage />
        </main>
      </MemoryRouter>
    );

    // Admin dialogs mount lazily even when closed. Let Suspense settle before axe scans the page.
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(screen.getByRole("heading", { name: "任务", level: 1 })).toBeInTheDocument();
    expect(await screen.findByText("每日备份任务")).toBeInTheDocument();

    const results = await runAxe(document.body);
    expect(results).toHaveNoViolations();
  });

  it("打开更多菜单、执行历史、创建/编辑弹窗与文件预览扫描弹窗均无 axe violations", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <main>
          <TasksPage />
        </main>
      </MemoryRouter>
    );

    // 1. Open More menu
    await user.click(screen.getByRole("button", { name: "任务 每日备份任务 更多操作" }));
    const menu = await screen.findByRole("menu");
    expect(await runAxe(menu)).toHaveNoViolations();

    // 2. Open Preview Connect from More menu
    await user.click(screen.getByRole("menuitem", { name: "查看备份文件" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(await runAxe(document.body)).toHaveNoViolations();
    await user.keyboard("{Escape}");

    // 3. Open History dialog
    await user.click(screen.getByRole("button", { name: "查看 每日备份任务 (#101) 执行历史" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(await runAxe(document.body)).toHaveNoViolations();
    await user.keyboard("{Escape}");

    // 4. Open Create dialog
    await user.click(screen.getByRole("button", { name: "新建任务" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(await runAxe(document.body)).toHaveNoViolations();
    await user.keyboard("{Escape}");

    // 5. Open Edit dialog from More menu
    await user.click(screen.getByRole("button", { name: "任务 每日备份任务 更多操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    const editDialog = await screen.findByRole("dialog");
    expect(within(editDialog).getByRole("button", { name: "保存修改" })).toBeInTheDocument();
    expect(await runAxe(document.body)).toHaveNoViolations();
  });
  it("keeps an unavailable preview keyboard reachable without activating it", async () => {
    const tasks = tasksRef.current.tasks as Array<Record<string, unknown>>;
    tasks[0] = { ...tasks[0], hasActiveRun: true };
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("button", { name: "任务 每日备份任务 更多操作" }));
    const preview = screen.getByRole("menuitem", { name: /查看备份文件.*运行/ });
    expect(preview).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Home}");
    expect(preview).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("menu")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });
});
