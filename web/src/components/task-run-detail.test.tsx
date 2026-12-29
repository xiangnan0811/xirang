import "@testing-library/jest-dom/vitest";
import { describe, expect, it, vi, beforeEach } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { TaskRunDetail } from "./task-run-detail";
import type { TaskRunRecord } from "@/types/domain";

const { getTaskRunMock, getTaskRunLogsMock } = vi.hoisted(() => ({
  getTaskRunMock: vi.fn(),
  getTaskRunLogsMock: vi.fn(),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    getTaskRun: getTaskRunMock,
    getTaskRunLogs: getTaskRunLogsMock,
    getRecoveryPoint: vi.fn().mockResolvedValue({ status: "available", value: { id: "b".repeat(32), semantics: "xirang_manifest", lineage: { producingTaskId: 7, producingTaskRunId: 42 }, sourceProofStored: false } }),
  },
}));

const baseRun: TaskRunRecord = {
  id: 42,
  taskId: 7,
  triggerType: "drill",
  status: "failed",
  startedAt: "2026-05-17T10:00:00Z",
  finishedAt: "2026-05-17T10:02:03Z",
  durationMs: 123000,
  verifyStatus: "failed",
  throughputMbps: 0,
  progress: 100,
  lastError: "演习 post_verify 失败",
  createdAt: "2026-05-17T09:59:59Z",
};

describe("TaskRunDetail", () => {
  beforeEach(() => {
    getTaskRunMock.mockReset();
    getTaskRunLogsMock.mockReset();
    getTaskRunLogsMock.mockResolvedValue([]);
  });

  it.each([
    ["001", "Redis 备份账号权限不足", "CONFIG GET"],
    ["002", "Redis 后台保存失败", "快照目录的写入权限"],
    ["003", "无法确认原因", "Redis 日志"],
  ])("shows the Redis backup outcome and next step for %s", async (code, outcome, advice) => {
    const run: TaskRunRecord = { ...baseRun, triggerType: "manual", lastError: `[XR-REDIS-${code}] server diagnostic` };
    getTaskRunMock.mockResolvedValue(run);
    render(<MemoryRouter><TaskRunDetail run={run} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
    const message = await screen.findByText(new RegExp(outcome));
    expect(message).toHaveTextContent(advice);
    expect(message).toHaveTextContent("本次备份未发布");
    expect(message).not.toHaveTextContent(/磁盘已满|server diagnostic/);
  });

  it("fetches full run detail and renders drill evidence from task-run detail API", async () => {
    const detailedRun: TaskRunRecord = {
      ...baseRun,
      drillEvidence: {
        id: 99,
        policyId: 3,
        taskId: 7,
        taskRunId: 42,
        sourceTaskRunId: 40,
        snapshotRef: "task_run:40",
        sandboxNodeId: 5,
        sandboxNodeName: "sandbox-node",
        sandboxPath: "/tmp/xirang-drill",
        status: "failed",
        failedStep: "post_verify",
        confidenceEligible: false,
        startedAt: "2026-05-17T10:00:00Z",
        finishedAt: "2026-05-17T10:02:03Z",
        durationMs: 123000,
        restoreStatus: "success",
        restoreStartedAt: "2026-05-17T10:00:05Z",
        restoreFinishedAt: "2026-05-17T10:01:00Z",
        verifyStatus: "success",
        verifyStartedAt: "2026-05-17T10:01:01Z",
        verifyFinishedAt: "2026-05-17T10:01:30Z",
        postVerifyStatus: "failed",
        postVerifyFinishedAt: "2026-05-17T10:01:31Z",
        postVerifyError: "post verify token=***",
        cleanupStatus: "success",
        cleanupStartedAt: "2026-05-17T10:01:31Z",
        cleanupFinishedAt: "2026-05-17T10:02:03Z",
        createdAt: "2026-05-17T09:59:59Z",
        updatedAt: "2026-05-17T10:02:03Z",
      },
    };
    getTaskRunMock.mockResolvedValue(detailedRun);

    render(
      <MemoryRouter>
        <TaskRunDetail run={baseRun} token="token-task" onBack={vi.fn()} />
      </MemoryRouter>,
    );

    expect(screen.getByRole("link", { name: "查看本次完整日志" })).toHaveAttribute(
      "href",
      "/app/logs?task=7&run=42",
    );

    await waitFor(() => {
      expect(screen.getByText("恢复演练证据")).toBeInTheDocument();
    });

    expect(screen.getByText("sandbox-node")).toBeInTheDocument();
    expect(screen.getByText("/tmp/xirang-drill")).toBeInTheDocument();
    expect(screen.getByText("#40")).toBeInTheDocument();
    expect(screen.getByText("task_run:40")).toBeInTheDocument();
    expect(screen.getByText("post verify token=***")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /备份/ })).not.toBeInTheDocument();
  });

  it("distinguishes run evidence from current status and links to its task", async () => {
    getTaskRunMock.mockResolvedValue(baseRun);
    render(<MemoryRouter><TaskRunDetail run={baseRun} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
    expect(await screen.findByText(/这是本次执行的记录/)).toBeInTheDocument();
    expect(screen.getByText(/联系相应服务负责人处理/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "查看任务当前状态" })).toHaveAttribute("href", "/app/tasks?taskIds=7");
    expect(screen.getByText(/这些日志记录的是该次执行/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /数据库修复/ })).not.toBeInTheDocument();
  });

  it("reports recorded facts and never turns a missing one into a negative result", async () => {
    const run: TaskRunRecord = {
      ...baseRun,
      triggerType: "manual",
      diagnostic: { stage: "admission", reason: "legacy_fallback_blocked", protectionReason: "active_publication_lease", writeStarted: false },
    };
    getTaskRunMock.mockResolvedValue(run);
    render(<MemoryRouter><TaskRunDetail run={run} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
    expect(await screen.findByText("写入前检查")).toBeInTheDocument();
    expect(screen.getByText("另一项备份正在写入仓库")).toBeInTheDocument();
    expect(screen.getByText("未开始写入")).toBeInTheDocument();
    expect(screen.getByText("未记录")).toBeInTheDocument();
    expect(screen.queryByText("未通过")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /数据库修复/ })).not.toBeInTheDocument();
  });

  it("warns on the exact ordinary run when proof is missing", async () => {
    const run: TaskRunRecord = { ...baseRun, triggerType: "manual", status: "success", rsyncRecoveryPointId: "b".repeat(32) };
    getTaskRunMock.mockResolvedValue(run);
    render(<MemoryRouter><TaskRunDetail run={run} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
    expect(await screen.findByText(/缺少来源证明/)).toBeVisible();
    expect(screen.getByRole("link", { name: "查看本次备份" })).toHaveAttribute("href", `/app/backups/data?taskId=7&recoveryPointId=${run.rsyncRecoveryPointId}`);
  });

  it.each<[string, Partial<TaskRunRecord>]>([
    ["no exact version", {}],
    ["conflicting versions", { composedRecoveryPointId: "a".repeat(32), rsyncRecoveryPointId: "b".repeat(32) }],
  ])("states that a successful run has no backup of its own with %s", async (_name, points) => {
    const run: TaskRunRecord = { ...baseRun, triggerType: "manual", status: "success", lastError: undefined };
    getTaskRunMock.mockResolvedValue({ ...run, ...points });
    render(<MemoryRouter><TaskRunDetail run={run} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
    expect(await screen.findByText(/最新副本不代表本次内容/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /备份/ })).not.toBeInTheDocument();
  });

  it("offers no backup link for a restore even if a version is returned", async () => {
    const run: TaskRunRecord = { ...baseRun, triggerType: "restore", status: "success", lastError: undefined };
    getTaskRunMock.mockResolvedValue({ ...run, throughputMbps: 3, rsyncRecoveryPointId: "b".repeat(32) });
    render(<MemoryRouter><TaskRunDetail run={run} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
    expect(await screen.findByText("3.00 Mbps")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "查看本次备份" })).not.toBeInTheDocument();
  });

  it("rejects a detail that belongs to another task", async () => {
    getTaskRunMock.mockResolvedValue({
      ...baseRun, triggerType: "manual", taskId: 8, lastError: "other task failure", rsyncRecoveryPointId: "b".repeat(32),
    });
    render(<MemoryRouter><TaskRunDetail run={{ ...baseRun, triggerType: "manual" }} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
    expect(await screen.findByText(/与所选记录不一致/)).toBeInTheDocument();
    expect(screen.queryByText("other task failure")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "查看本次备份" })).not.toBeInTheDocument();
  });

  it("takes the UTC offset from the original instant when the local hour repeats", async () => {
    const secondHour = "2026-11-01T06:30:00Z";
    const offset = vi.spyOn(Date.prototype, "getTimezoneOffset").mockImplementation(function (this: Date) {
      return this.getTime() === Date.parse(secondHour) ? 300 : 240;
    });
    try {
      const run: TaskRunRecord = {
        ...baseRun, triggerType: "manual",
        startedAt: "2026-11-01 01:30:00", startedAtIso: secondHour,
        finishedAt: "2026-11-01 01:45:00", finishedAtIso: undefined,
      };
      getTaskRunMock.mockResolvedValue(run);
      render(<MemoryRouter><TaskRunDetail run={run} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
      expect(await screen.findByText("2026-11-01 01:30:00 UTC-05:00")).toBeInTheDocument();
      // Without the original instant no offset is guessed.
      expect(screen.getByText("2026-11-01 01:45:00")).toBeInTheDocument();
    } finally {
      offset.mockRestore();
    }
  });

  it("keeps the raw error in collapsed details and shows a readable cause", async () => {
    const run: TaskRunRecord = { ...baseRun, triggerType: "manual", lastError: "SSH 连接失败: dial tcp: i/o timeout" };
    getTaskRunMock.mockResolvedValue(run);
    render(<MemoryRouter><TaskRunDetail run={run} token="token-task" onBack={vi.fn()} /></MemoryRouter>);
    expect(await screen.findByText(/无法通过 SSH 连接节点/)).toBeVisible();
    expect(screen.getByText(/dial tcp/).closest("details")).not.toHaveAttribute("open");
  });

  it("opens the recovery point produced by the selected run", async () => {
    const pointId = "a".repeat(32);
    const run: TaskRunRecord = { ...baseRun, triggerType: "manual" };
    getTaskRunMock.mockResolvedValue({ ...run, composedRecoveryPointId: pointId });

    render(
      <MemoryRouter>
        <TaskRunDetail run={run} token="token-task" onBack={vi.fn()} />
      </MemoryRouter>,
    );

    const link = await screen.findByRole("link", { name: "查看本次备份" });
    expect(link).toHaveAttribute("href", `/app/backups/data?taskId=7&recoveryPointId=${pointId}`);
  });

  it("ignores detail completion for a previous run after changing the selection", async () => {
    let resolveOld!: (run: TaskRunRecord) => void;
    getTaskRunMock.mockReturnValueOnce(new Promise<TaskRunRecord>((resolve) => { resolveOld = resolve; }));
    const nextRun = { ...baseRun, id: 43, lastError: "current run failure" };
    getTaskRunMock.mockResolvedValueOnce(nextRun);
    const { rerender } = render(
      <MemoryRouter>
        <TaskRunDetail run={baseRun} token="token-task" onBack={vi.fn()} />
      </MemoryRouter>,
    );
    rerender(
      <MemoryRouter>
        <TaskRunDetail run={nextRun} token="token-task" onBack={vi.fn()} />
      </MemoryRouter>,
    );
    expect(await screen.findByText("current run failure")).toBeInTheDocument();
    await act(async () => { resolveOld({ ...baseRun, lastError: "stale run failure" }); });
    expect(screen.queryByText("stale run failure")).not.toBeInTheDocument();
    expect(screen.getByText("current run failure")).toBeInTheDocument();
  });

  it("renders Mbps throughput, formatted duration, deduplicated warning badge, trigger labels, and detail error alert", async () => {
    getTaskRunMock.mockRejectedValueOnce(new Error("详情服务暂时不可用"));
    const warningRun: TaskRunRecord = {
      ...baseRun,
      id: 55,
      triggerType: "chain",
      status: "warning",
      verifyStatus: "warning",
      durationMs: 96_000,
      throughputMbps: 12.5,
    };

    render(
      <MemoryRouter>
        <TaskRunDetail run={warningRun} token="token-task" onBack={vi.fn()} />
      </MemoryRouter>,
    );

    expect(screen.getByText("依赖链触发")).toBeInTheDocument();
    expect(screen.getByText("完成但有警告")).toBeInTheDocument();
    expect(screen.queryByText("校验异常")).not.toBeInTheDocument();
    expect(screen.getByText("1m 36s")).toBeInTheDocument();
    expect(screen.getByText("12.50 Mbps")).toBeInTheDocument();
    expect(screen.queryByText(/MB\/s/)).not.toBeInTheDocument();
    expect(await screen.findByText("详情服务暂时不可用")).toBeInTheDocument();
  });
});
