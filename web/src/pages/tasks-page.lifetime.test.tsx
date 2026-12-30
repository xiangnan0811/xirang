import "@testing-library/jest-dom/vitest";
import { useState } from "react";
import { StrictMode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { ApiError } from "@/lib/api/core";
import { StepUpPrerequisiteError } from "@/lib/step-up-prerequisite";
import { TasksPage } from "./tasks-page";

const { apiClientMock, batchTriggerMock, authRef, toastMock } = vi.hoisted(() => ({
  toastMock: {
    success: vi.fn(),
    warning: vi.fn(),
    error: vi.fn(),
  },
  apiClientMock: {
    requestTaskBatchTriggerCredentialGrant: vi.fn(),
    getTasks: vi.fn(),
  },
  batchTriggerMock: vi.fn(),
  authRef: {
    current: {
      token: "test-token" as string | null,
      username: "admin",
      role: "admin" as "admin" | "operator" | "viewer" | null,
      totpEnabled: true,
      authTransitioning: false,
      ensureStepUpProof: vi.fn(),
      clearStepUpProof: vi.fn(),
      logout: vi.fn(),
    },
  },
}));

const tasksRef: { current: Record<string, unknown> } = { current: {} };
const nodesRef: { current: Record<string, unknown> } = { current: {} };
const policiesRef: { current: Record<string, unknown> } = { current: {} };
const sharedRef: { current: Record<string, unknown> } = { current: {} };

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => authRef.current,
}));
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
vi.mock("@/lib/api/client", () => ({ apiClient: apiClientMock }));
vi.mock("@/lib/api/task-batch-trigger-api", () => ({
  createTaskBatchTriggerApi: () => ({ batchTriggerTasks: batchTriggerMock }),
}));
vi.mock("@/components/ui/toast-sonner", () => ({ toast: toastMock }));
vi.mock("@/components/task-create-dialog", () => ({
  TaskCreateDialog: () => null,
  TaskEditorDialog: () => null,
}));
vi.mock("@/components/task-rsync-versioning-dialog", () => ({
  TaskRsyncVersioningDialog: () => null,
}));
vi.mock("@/components/task-rclone-versioning-dialog", () => ({
  TaskRcloneVersioningDialog: () => null,
}));
vi.mock("@/components/task-preview-connect-dialog", () => ({
  TaskPreviewConnectDialog: () => null,
}));

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function stepUpRequired() {
  return new ApiError(403, "需要二次验证", {
    code: 403,
    message: "需要二次验证",
    data: { error_code: "STEP_UP_REQUIRED", proof_ttl_seconds: 300 },
  });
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

function createContext(overrides?: Record<string, unknown>) {
  sharedRef.current = {
    globalSearch: "",
    setGlobalSearch: vi.fn(),
  };
  nodesRef.current = {
    nodes: [{ id: 1, name: "node-prod-1" }, { id: 2, name: "node-dr-2" }],
    refreshNodes: vi.fn().mockResolvedValue(undefined),
  };
  tasksRef.current = {
    tasks: [
      {
        id: 101,
        name: "每日备份任务",
        policyId: 1,
        revision: "1010",
        policyRevision: "11",
        policyName: "每日备份",
        nodeId: 1,
        nodeName: "node-prod-1",
        status: "failed" as const,
        progress: 20,
        startedAt: "2026-02-24 10:00:00",
        speedMbps: 32,
        enabled: true,
        cronSpec: "0 0 * * *",
      },
      {
        id: 102,
        name: "手动同步",
        policyId: 2,
        revision: "1020",
        policyRevision: "22",
        policyName: "每小时备份",
        nodeId: 2,
        nodeName: "node-dr-2",
        status: "success" as const,
        progress: 100,
        startedAt: "2026-02-24 09:30:00",
        speedMbps: 64,
        enabled: true,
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
    ...(overrides?.tasks !== undefined ? { tasks: overrides.tasks } : {}),
    ...(overrides?.cancelTask !== undefined ? { cancelTask: overrides.cancelTask } : {}),
    ...(overrides?.pauseTask !== undefined ? { pauseTask: overrides.pauseTask } : {}),
    ...(overrides?.updateTask !== undefined ? { updateTask: overrides.updateTask } : {}),
    ...(overrides?.deleteTask !== undefined ? { deleteTask: overrides.deleteTask } : {}),
    ...(overrides?.triggerTask !== undefined ? { triggerTask: overrides.triggerTask } : {}),
    ...(overrides?.refreshTasks !== undefined ? { refreshTasks: overrides.refreshTasks } : {}),
  };
  policiesRef.current = {
    policies: [],
    refreshPolicies: vi.fn().mockResolvedValue(undefined),
  };
}

function pageTree(strict: boolean) {
  const page = (
    <MemoryRouter>
      <TasksPage />
    </MemoryRouter>
  );
  return strict ? <StrictMode>{page}</StrictMode> : page;
}

describe("TasksPage confirm and batch lifetime", () => {
  beforeEach(() => {
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: createMemoryStorage(),
    });
    authRef.current.token = "test-token";
    authRef.current.role = "admin";
    authRef.current.totpEnabled = true;
    authRef.current.ensureStepUpProof.mockReset();
    authRef.current.clearStepUpProof.mockReset();
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockReset();
    apiClientMock.getTasks.mockReset().mockImplementation(async () => tasksRef.current.tasks);
    batchTriggerMock.mockReset();
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockResolvedValue([{ id: 1, status: "active" }]);
    batchTriggerMock.mockResolvedValue({
      total: 2,
      successCount: 2,
      triggered: 2,
      failed: 0,
      succeededTaskIds: [102, 101],
      results: [{ taskId: 102, runId: 11 }, { taskId: 101, runId: 12 }],
    });
    toastMock.success.mockReset();
    toastMock.warning.mockReset();
    toastMock.error.mockReset();
    createContext();
  });

  it("cancels the real delete confirm on role change and does not revive it", async () => {
    const deleteTask = vi.fn().mockResolvedValue(true);
    createContext({ deleteTask });
    const user = userEvent.setup();
    const view = render(pageTree(true));

    await user.click(screen.getByRole("button", { name: "任务 手动同步 更多操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    expect(await screen.findByRole("alertdialog")).toHaveTextContent("确定要删除任务「手动同步」(#102) 吗？");

    authRef.current.role = "viewer";
    view.rerender(pageTree(true));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(deleteTask).not.toHaveBeenCalled();

    authRef.current.role = "admin";
    view.rerender(pageTree(true));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "任务 手动同步 更多操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    const revived = await screen.findByRole("alertdialog");
    expect(revived).toHaveTextContent("确定要删除任务「手动同步」(#102) 吗？");
    await user.click(within(revived).getByRole("button", { name: "取消" }));
    expect(deleteTask).not.toHaveBeenCalled();
  });

  it("cancels the real delete confirm when the page unmounts", async () => {
    const deleteTask = vi.fn().mockResolvedValue(true);
    createContext({ deleteTask });
    const user = userEvent.setup();
    const view = render(pageTree(true));
    await user.click(screen.getByRole("button", { name: "任务 手动同步 更多操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    expect(await screen.findByRole("alertdialog")).toBeInTheDocument();
    view.unmount();
    expect(deleteTask).not.toHaveBeenCalled();
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });

  it("swallows a stale batch grant step-up rejection without opening a challenge", async () => {
    const grant = createDeferred<unknown>();
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockReturnValueOnce(grant.promise);
    const user = userEvent.setup();
    const view = render(pageTree(true));

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "触发 2 个任务" }));
    await waitFor(() => expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).toHaveBeenCalledTimes(1));

    authRef.current.role = "viewer";
    view.rerender(pageTree(true));
    authRef.current.role = "admin";
    view.rerender(pageTree(true));
    await act(async () => {
      grant.reject(stepUpRequired());
    });

    expect(authRef.current.ensureStepUpProof).not.toHaveBeenCalled();
    expect(authRef.current.clearStepUpProof).not.toHaveBeenCalled();
    expect(batchTriggerMock).not.toHaveBeenCalled();
    expect(toastMock.error).not.toHaveBeenCalled();
    expect(toastMock.success).not.toHaveBeenCalled();
  });

  it("still step-up challenges an operator batch grant that is current", async () => {
    authRef.current.role = "operator";
    authRef.current.ensureStepUpProof.mockResolvedValue("proof-1");
    apiClientMock.requestTaskBatchTriggerCredentialGrant
      .mockRejectedValueOnce(stepUpRequired())
      .mockResolvedValueOnce([{ id: 1, status: "active" }]);
    const user = userEvent.setup();
    render(pageTree(false));

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "触发 2 个任务" }));

    await waitFor(() => expect(batchTriggerMock).toHaveBeenCalledWith(
      "test-token",
      [102, 101],
      "proof-1",
      [
        { taskId: 102, expectedRevision: "1020", expectedPolicyRevision: "22" },
        { taskId: 101, expectedRevision: "1010", expectedPolicyRevision: "11" },
      ],
    ));
    expect(authRef.current.ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(toastMock.success).toHaveBeenCalled();
    expect(toastMock.error).not.toHaveBeenCalled();
  });

  it("drops a Trigger settlement after a role A-B-A change", async () => {
    authRef.current.totpEnabled = false;
    const first = createDeferred<void>();
    const second = createDeferred<number>();
    const triggerTask = vi.fn()
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);
    createContext({ triggerTask });
    const user = userEvent.setup();
    const view = render(pageTree(true));

    await user.click(screen.getAllByRole("button", { name: /^(立即执行|立即备份)$/ })[0]);
    expect(triggerTask).toHaveBeenCalledTimes(1);
    const isCurrent = triggerTask.mock.calls[0]?.[1] as () => boolean;
    expect(isCurrent()).toBe(true);

    authRef.current.role = "viewer";
    view.rerender(pageTree(true));
    authRef.current.role = "admin";
    view.rerender(pageTree(true));
    expect(isCurrent()).toBe(false);

    await act(async () => {
      first.reject(new StepUpPrerequisiteError());
    });
    expect(toastMock.error).not.toHaveBeenCalled();
    expect(toastMock.success).not.toHaveBeenCalled();

    await user.click(screen.getAllByRole("button", { name: /^(立即执行|立即备份)$/ })[0]);
    expect(triggerTask).toHaveBeenCalledTimes(2);
    await act(async () => {
      second.resolve(26);
    });
    expect(toastMock.success).toHaveBeenCalledTimes(1);
  });

  it("drops a Trigger settlement after the page unmounts", async () => {
    const pending = createDeferred<void>();
    const triggerTask = vi.fn().mockReturnValueOnce(pending.promise);
    createContext({ triggerTask });
    const user = userEvent.setup();
    const view = render(pageTree(false));

    await user.click(screen.getAllByRole("button", { name: /^(立即执行|立即备份)$/ })[0]);
    const isCurrent = triggerTask.mock.calls[0]?.[1] as () => boolean;
    view.unmount();
    expect(isCurrent()).toBe(false);
    await act(async () => {
      pending.resolve();
    });
    expect(toastMock.success).not.toHaveBeenCalled();
    expect(toastMock.error).not.toHaveBeenCalled();
  });

  it("confirms stop with real AlertDialog, restores focus on cancel/Escape, and submits once on confirm", async () => {
    const cancelTask = vi.fn().mockResolvedValue(undefined);
    const pauseTask = vi.fn().mockResolvedValue(undefined);
    const updateTask = vi.fn().mockResolvedValue(undefined);
    createContext({
      cancelTask,
      pauseTask,
      updateTask,
      tasks: [
        {
          id: 203,
          name: "计划备份任务",
          policyName: "计划备份任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "running" as const,
          hasActiveRun: true,
          activeProgress: 42,
          progress: 42,
          startedAt: "2026-04-01 01:00:00",
          speedMbps: 12,
          enabled: true,
          cronSpec: "0 2 * * *",
        },
      ],
    });
    const user = userEvent.setup();
    render(pageTree(true));

    const stopButton = screen.getByRole("button", { name: "停止" });
    await user.click(stopButton);
    expect(cancelTask).not.toHaveBeenCalled();

    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText("停止当前执行？")).toBeInTheDocument();
    expect(dialog).toHaveTextContent("将停止「计划备份任务」（#203）正在进行和已排队的执行，本次已写入的内容可能不完整。定时计划不变。");

    await user.click(within(dialog).getByRole("button", { name: "继续运行" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(cancelTask).not.toHaveBeenCalled();
    await waitFor(() => expect(stopButton).toHaveFocus());

    await user.click(stopButton);
    await screen.findByRole("alertdialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(cancelTask).not.toHaveBeenCalled();
    await waitFor(() => expect(stopButton).toHaveFocus());

    await user.click(stopButton);
    const confirmDialog = await screen.findByRole("alertdialog");
    await user.click(within(confirmDialog).getByRole("button", { name: "停止执行" }));
    await waitFor(() => expect(cancelTask).toHaveBeenCalledWith(203));
    expect(cancelTask).toHaveBeenCalledTimes(1);
    expect(pauseTask).not.toHaveBeenCalled();
    expect(updateTask).not.toHaveBeenCalled();
  });

  it("cancels the real stop confirm on role change without sending a request", async () => {
    const cancelTask = vi.fn().mockResolvedValue(undefined);
    createContext({
      cancelTask,
      tasks: [
        {
          id: 204,
          name: "运行中任务",
          policyName: "运行中任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "running" as const,
          hasActiveRun: true,
          progress: 20,
          startedAt: "2026-04-01 01:00:00",
          speedMbps: 12,
          enabled: true,
        },
      ],
    });
    const user = userEvent.setup();
    const view = render(pageTree(true));

    await user.click(screen.getByRole("button", { name: "停止" }));
    await screen.findByRole("alertdialog");

    authRef.current.role = "viewer";
    view.rerender(pageTree(true));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(cancelTask).not.toHaveBeenCalled();
  });

  it("confirms queued-only cancel with real AlertDialog, restores focus on keep/Escape, and cancels once without pause/update", async () => {
    const cancelTask = vi.fn().mockResolvedValue(undefined);
    const pauseTask = vi.fn().mockResolvedValue(undefined);
    const updateTask = vi.fn().mockResolvedValue(undefined);
    const refreshTasks = vi.fn().mockResolvedValue(undefined);
    createContext({
      cancelTask,
      pauseTask,
      updateTask,
      refreshTasks,
      tasks: [
        {
          id: 205,
          name: "排队定时任务",
          policyName: "排队定时任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "failed" as const,
          hasActiveRun: false,
          hasQueuedExecution: true,
          progress: 0,
          startedAt: "-",
          speedMbps: 0,
          enabled: true,
          cronSpec: "0 2 * * *",
          nextRunAt: "2026-04-02 02:00:00",
        },
      ],
    });
    const user = userEvent.setup();
    render(pageTree(true));
    refreshTasks.mockClear();

    const stopButton = screen.getByRole("button", { name: "停止" });
    await user.click(stopButton);
    expect(cancelTask).not.toHaveBeenCalled();

    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText("取消排队中的执行？")).toBeInTheDocument();
    expect(dialog).toHaveTextContent("「排队定时任务」（#205）尚未开始，将取消已排队的执行。定时计划不变。");

    await user.click(within(dialog).getByRole("button", { name: "保留排队" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(cancelTask).not.toHaveBeenCalled();
    await waitFor(() => expect(stopButton).toHaveFocus());

    await user.click(stopButton);
    await screen.findByRole("alertdialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(cancelTask).not.toHaveBeenCalled();
    await waitFor(() => expect(stopButton).toHaveFocus());

    await user.click(stopButton);
    const confirmDialog = await screen.findByRole("alertdialog");
    await user.click(within(confirmDialog).getByRole("button", { name: "取消执行" }));
    await waitFor(() => expect(cancelTask).toHaveBeenCalledWith(205));
    expect(cancelTask).toHaveBeenCalledTimes(1);
    expect(refreshTasks).toHaveBeenCalledTimes(1);
    expect(pauseTask).not.toHaveBeenCalled();
    expect(updateTask).not.toHaveBeenCalled();
    expect(screen.getByText("2026-04-02 02:00:00")).toBeInTheDocument();
  });
});
