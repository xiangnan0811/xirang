import { describe, test, expect, vi, beforeEach } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import { formatTime } from "@/lib/date-utils";
import TasksTab from "./tasks-tab";

const { mockGetTasks } = vi.hoisted(() => ({
  mockGetTasks: vi.fn().mockResolvedValue([]),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: { getTasks: mockGetTasks },
}));

const makeTask = (overrides: { id?: number; name?: string; nodeId?: number; status?: string }) => ({
  id: 1,
  name: "task",
  nodeId: 1,
  status: "success" as const,
  startedAt: "2024-01-01T10:00:00Z",
  nextRunAt: "2024-01-02T10:00:00Z",
  policyName: "policy",
  policyId: null,
  nodeName: "node",
  dependsOnTaskId: null,
  createdAt: "2024-01-01T00:00:00Z",
  progress: 100,
  hasActiveRun: false,
  errorCode: undefined,
  lastError: undefined,
  retryCount: 0,
  executorType: "rsync" as const,
  enabled: true,
  skipNext: false,
  speedMbps: 0,
  source: "cron",
  verifyStatus: "none" as const,
  updatedAt: "2024-01-01T10:00:00Z",
  ...overrides,
});

describe("TasksTab", () => {
  beforeEach(() => {
    mockGetTasks.mockReset();
    mockGetTasks.mockResolvedValue([]);
  });

  test("renders filter chips and empty state", async () => {
    render(
      <MemoryRouter>
        <TasksTab nodeId={1} token="test-token" />
      </MemoryRouter>,
    );
    expect(screen.getByTestId("filter-all")).toBeInTheDocument();
    expect(screen.getByTestId("filter-running")).toBeInTheDocument();
    expect(screen.getByTestId("filter-failed")).toBeInTheDocument();
    expect(await screen.findByText(/暂无关联任务记录/)).toBeInTheDocument();
    expect(mockGetTasks).toHaveBeenCalledWith("test-token", expect.objectContaining({
      signal: expect.any(AbortSignal),
    }));
  });

  test("renders task rows for the given nodeId and filters out other nodes", async () => {
    mockGetTasks.mockResolvedValueOnce([
      makeTask({ id: 10, name: "daily-backup", nodeId: 1 }),
      makeTask({ id: 20, name: "other-node-task", nodeId: 99 }),
    ]);

    render(
      <MemoryRouter>
        <TasksTab nodeId={1} token="test-token" />
      </MemoryRouter>,
    );

    const taskLink = await screen.findByRole("link", { name: "daily-backup" });
    const region = screen.getByRole("region", { name: i18n.t("nodes.nodeDetail.tabTasks") });
    expect(region).toHaveAttribute("tabindex", "0");
    expect(region).toContainElement(taskLink);
    expect(taskLink).toHaveAttribute("href", "/app/tasks?taskIds=10");
    expect(screen.getByText(formatTime("2024-01-01T10:00:00Z"))).toBeInTheDocument();
    expect(screen.getByText(formatTime("2024-01-02T10:00:00Z"))).toBeInTheDocument();
    expect(screen.queryByText("other-node-task")).not.toBeInTheDocument();
  });

  test("starts with the given filter, separates no match from no tasks, and links each run log", async () => {
    mockGetTasks.mockResolvedValue([
      { ...makeTask({ id: 10, name: "daily-backup" }), lastFinishedRunId: 55 },
    ]);
    render(
      <MemoryRouter>
        <TasksTab nodeId={1} token="test-token" initialFilter="failed" />
      </MemoryRouter>,
    );
    expect(await screen.findByText("没有符合当前筛选的任务。")).toBeInTheDocument();
    fireEvent.click(screen.getByTestId("filter-all"));
    expect(screen.getByRole("link", { name: "最近运行日志" })).toHaveAttribute("href", "/app/logs?task=10&run=55");
  });

  test("retries a failed read without claiming there are no tasks", async () => {
    mockGetTasks.mockRejectedValueOnce(new Error("network")).mockResolvedValueOnce([makeTask({ id: 10, name: "daily-backup" })]);
    render(
      <MemoryRouter>
        <TasksTab nodeId={1} token="test-token" />
      </MemoryRouter>,
    );
    expect(await screen.findByRole("alert")).toHaveTextContent("任务加载失败");
    expect(screen.queryByText(/暂无关联任务记录/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByRole("link", { name: "daily-backup" })).toBeInTheDocument();
  });

  test("skips fetching when token is missing", () => {
    render(
      <MemoryRouter>
        <TasksTab nodeId={1} token={null} />
      </MemoryRouter>,
    );
    expect(mockGetTasks).not.toHaveBeenCalled();
  });

  test("aligns running filter with authoritative running runs and distinguishes pending, queued, retrying, and stale status", async () => {
    mockGetTasks.mockResolvedValueOnce([
      { ...makeTask({ id: 1, name: "active-running", status: "failed" }), hasActiveRun: true, activeRunStatus: "running" as const },
      { ...makeTask({ id: 2, name: "active-queued", status: "running" }), hasActiveRun: true, activeRunStatus: "pending" as const },
      { ...makeTask({ id: 3, name: "active-retrying", status: "running" }), hasActiveRun: true, activeRunStatus: "retrying" as const },
      { ...makeTask({ id: 4, name: "idle-pending", status: "pending" }), hasActiveRun: false },
      { ...makeTask({ id: 5, name: "stale-running", status: "running" }), hasActiveRun: false, lastFinishedStatus: "success" as const },
      { ...makeTask({ id: 6, name: "legacy-running", status: "running" }), hasActiveRun: undefined },
      { ...makeTask({ id: 7, name: "stale-running-failed", status: "running" }), hasActiveRun: false, lastFinishedStatus: "failed" as const },
    ]);
    render(
      <MemoryRouter>
        <TasksTab nodeId={1} token="test-token" />
      </MemoryRouter>,
    );

    expect(await screen.findByText("排队中")).toBeInTheDocument();
    expect(screen.getByText("待执行（未启动）")).toBeInTheDocument();
    expect(screen.getByText("重试中")).toBeInTheDocument();

    fireEvent.click(screen.getByTestId("filter-running"));
    expect(screen.getByRole("link", { name: "active-running" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "legacy-running" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "active-queued" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "active-retrying" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "idle-pending" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "stale-running" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "stale-running-failed" })).not.toBeInTheDocument();

    fireEvent.click(screen.getByTestId("filter-failed"));
    expect(screen.queryByRole("link", { name: "active-running" })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "stale-running-failed" })).toBeInTheDocument();
  });
});
