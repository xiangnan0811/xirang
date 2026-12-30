import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import { formatTime } from "@/lib/date-utils";
import type { BackupConfidenceData } from "@/types/domain";
import { BackupConfidencePanel } from "./backup-confidence-panel";

const { getBackupConfidenceMock, getDatabaseRepairMock, tasksContextRef } = vi.hoisted(() => ({
  getBackupConfidenceMock: vi.fn(),
  getDatabaseRepairMock: vi.fn(),
  tasksContextRef: { current: null as { tasks: Array<{ id: number; name: string }> } | null },
}));

vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => ({ token: "token", role: "admin" }) }));
vi.mock("@/context/tasks-context.hooks", () => ({ useTasksContextOptional: () => tasksContextRef.current }));
vi.mock("@/lib/api/client", () => ({ apiClient: { getBackupConfidence: getBackupConfidenceMock } }));
vi.mock("@/lib/api/database-repair", () => ({
  createDatabaseRepairApi: () => ({ getDatabaseRepair: getDatabaseRepairMock }),
}));

const failedAt = "2026-12-24T02:00:00Z";
const succeededAt = "2026-11-30T02:00:00Z";
const data: BackupConfidenceData = {
  generatedAt: failedAt,
  summary: { healthy: 0, warning: 0, atRisk: 1, insufficient: 0, total: 1 },
  items: [{
    id: "policy-5",
    scope: "policy",
    policyId: 5,
    policyName: "pgdb",
    status: "at_risk",
    score: 40,
    reasons: [{ code: "recent_backup_failed", severity: "critical", message: "最近一次备份未成功" }],
    evidence: [
      { type: "backup_attempt", status: "failed", message: "attempt message", observedAt: failedAt, taskId: 2, taskRunId: 24 },
      { type: "backup", status: "manifest", message: "durable fact message", observedAt: succeededAt, taskId: 2, taskRunId: 6 },
      { type: "drill", status: "missing", message: "drill message" },
    ],
    nextSteps: [{ code: "rerun_backup", label: "重新执行备份" }],
    targets: [],
  }],
};

const preview = {
  taskId: 2, revision: "r", state: "available", reason: "legacy_export_source",
  oldCopy: { status: "present", size: 1, integrity: "unchecked" }, affectedTaskIds: [2], canRepair: true, canResume: false,
};

describe("BackupConfidencePanel failed attempt", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    tasksContextRef.current = null;
    getBackupConfidenceMock.mockResolvedValue(data);
  });

  it("shows failure, last success and restore state as separate facts with one repair action", async () => {
    getDatabaseRepairMock.mockResolvedValue(preview);
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const card = await screen.findByRole("article");
    expect(await within(card).findByRole("button", { name: new RegExp(i18n.t("databaseRepair.action.repair")) })).toBeEnabled();
    expect(within(card).getByText(formatTime(failedAt))).toBeInTheDocument();
    expect(within(card).getByText(formatTime(succeededAt))).toBeInTheDocument();
    expect(within(card).getByText(i18n.t("databaseRepair.confidence.restoreUnverified"))).toBeInTheDocument();
    expect(within(card).getByText(i18n.t("databaseRepair.oldCopy.status.present"))).toBeInTheDocument();
    expect(within(card).getAllByRole("link")).toHaveLength(1);
    expect(within(card).getByRole("link", { name: /任务 #2/ })).toHaveAttribute("href", "/app/logs?task=2&run=24");
    expect(within(card).queryByText("重新执行备份")).not.toBeInTheDocument();
    expect(within(card).queryByText(/durable fact message/)).not.toBeInTheDocument();
  });

  it("keeps the server's next step when no repair applies", async () => {
    getDatabaseRepairMock.mockResolvedValue({ ...preview, state: "not_applicable", reason: "", oldCopy: undefined, canRepair: false });
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);
    expect(await screen.findByText("重新执行备份")).toBeInTheDocument();
    expect(within(screen.getByRole("article")).queryByRole("button")).not.toBeInTheDocument();
  });

  it("does not ask about repairs while the latest backup succeeded", async () => {
    const [item] = data.items;
    getBackupConfidenceMock.mockResolvedValue({
      ...data,
      items: [{ ...item, evidence: [{ ...item.evidence[0], status: "success" }, item.evidence[1]] }],
    });
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);
    expect(await screen.findByText(/durable fact message/)).toBeInTheDocument();
    expect(getDatabaseRepairMock).not.toHaveBeenCalled();
  });

  it("states policy-level coverage scope including standalone-task limitation", async () => {
    getDatabaseRepairMock.mockResolvedValue({ ...preview, state: "not_applicable", reason: "", oldCopy: undefined, canRepair: false });
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);
    expect(await screen.findByText(/按策略汇总.*未覆盖所有独立任务/)).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupConfidence.scopeLabel"))).toBeInTheDocument();
  });
});

describe("BackupConfidencePanel prioritization, expansion, and independent retry", () => {
  const makeItem = (
    id: string,
    status: BackupConfidenceData["items"][number]["status"],
    score: number,
    overrides: Partial<BackupConfidenceData["items"][number]> = {},
  ): BackupConfidenceData["items"][number] => ({
    ...data.items[0],
    id,
    policyName: id,
    status,
    score,
    reasons: status === "healthy" ? [] : [{ code: "issue", severity: status === "at_risk" ? "critical" : "warning", message: `${id} reason` }],
    evidence: [],
    nextSteps: [],
    ...overrides,
  });

  beforeEach(() => {
    vi.resetAllMocks();
  });

  it("prioritizes issue items before truncating and exposes all items via show-all toggle", async () => {
    const user = userEvent.setup();
    const items = [
      makeItem("healthy-1", "healthy", 98),
      makeItem("healthy-2", "healthy", 95),
      makeItem("healthy-3", "healthy", 92),
      makeItem("healthy-4", "healthy", 99),
      makeItem("healthy-5", "healthy", 91),
      makeItem("healthy-6", "healthy", 90),
      makeItem("insufficient-low", "insufficient", 50),
      makeItem("warning-item", "warning", 65),
      makeItem("at-risk-item", "at_risk", 30, {
        evidence: [
          { type: "backup_attempt", status: "failed", message: "failed", observedAt: failedAt, taskId: 9, taskRunId: 91 },
        ],
      }),
    ];
    getBackupConfidenceMock.mockResolvedValue({
      generatedAt: failedAt,
      summary: { healthy: 6, warning: 1, atRisk: 1, insufficient: 1, total: 9 },
      items,
    });
    getDatabaseRepairMock.mockResolvedValue({ ...preview, taskId: 9, state: "not_applicable", reason: "", oldCopy: undefined, canRepair: false });

    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const initialCards = await screen.findAllByRole("article");
    expect(initialCards.map((card) => within(card).getByRole("heading").textContent)).toEqual([
      "at-risk-item",
      "warning-item",
      "insufficient-low",
      "healthy-6",
      "healthy-5",
      "healthy-3",
    ]);
    expect(screen.queryByRole("heading", { name: "healthy-4" })).not.toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupConfidence.showingCount", { shown: 6, total: 9 }))).toBeInTheDocument();

    const toggle = screen.getByRole("button", { name: i18n.t("backupConfidence.showAll", { count: 9 }) });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(toggle);

    expect(screen.getAllByRole("article")).toHaveLength(9);
    expect(screen.getByRole("heading", { name: "healthy-4" })).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupConfidence.showingCount", { shown: 9, total: 9 }))).toBeInTheDocument();

    const collapse = screen.getByRole("button", { name: i18n.t("backupConfidence.showLess") });
    expect(collapse).toHaveAttribute("aria-expanded", "true");
    await user.click(collapse);
    expect(screen.getAllByRole("article")).toHaveLength(6);
  });

  it("defers repair preview lookup for hidden failed items until show-all is opened", async () => {
    const user = userEvent.setup();
    const items = [
      ...Array.from({ length: 6 }, (_, index) => makeItem(`risk-${index + 1}`, "at_risk", 10 + index)),
      makeItem("risk-hidden", "at_risk", 45, {
        evidence: [
          { type: "backup_attempt", status: "failed", message: "failed", observedAt: failedAt, taskId: 77, taskRunId: 771 },
        ],
      }),
    ];
    getBackupConfidenceMock.mockResolvedValue({
      generatedAt: failedAt,
      summary: { healthy: 0, warning: 0, atRisk: 7, insufficient: 0, total: 7 },
      items,
    });
    getDatabaseRepairMock.mockResolvedValue({ ...preview, taskId: 77, state: "not_applicable", reason: "", oldCopy: undefined, canRepair: false });

    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    await screen.findAllByRole("article");
    expect(getDatabaseRepairMock).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: i18n.t("backupConfidence.showAll", { count: 7 }) }));
    await waitFor(() => expect(getDatabaseRepairMock).toHaveBeenCalledWith("token", 77, expect.anything()));
  });

  it("retries confidence loading independently and guards duplicate clicks while pending", async () => {
    const user = userEvent.setup();
    let resolveRetry!: (value: BackupConfidenceData) => void;
    getBackupConfidenceMock
      .mockRejectedValueOnce(new Error("confidence offline"))
      .mockImplementationOnce(() => new Promise<BackupConfidenceData>((resolve) => {
        resolveRetry = resolve;
      }));
    getDatabaseRepairMock.mockResolvedValue(preview);

    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    expect(await screen.findByText("confidence offline")).toBeInTheDocument();
    const retryButton = screen.getByRole("button", { name: i18n.t("backupConfidence.retry") });
    await user.click(retryButton);

    expect(retryButton).toHaveAttribute("aria-busy", "true");
    expect(retryButton).toHaveAttribute("aria-disabled", "true");
    await user.click(retryButton);
    expect(getBackupConfidenceMock).toHaveBeenCalledTimes(2);

    resolveRetry(data);
    expect(await screen.findByRole("article")).toBeInTheDocument();
    expect(screen.queryByText("confidence offline")).not.toBeInTheDocument();
  });
});

describe("BackupConfidencePanel policy with three tasks", () => {
  // Same order as the API: one attempt per task, then the policy-wide completion, RPO and drills.
  const threeTaskItem: BackupConfidenceData["items"][number] = {
    ...data.items[0],
    status: "healthy",
    score: 100,
    reasons: [],
    nextSteps: [],
    evidence: [
      { type: "backup_attempt", status: "success", message: "latest attempt, task 3", observedAt: failedAt, taskId: 3, taskRunId: 33 },
      { type: "backup_attempt", status: "success", message: "attempt, task 1", observedAt: failedAt, taskId: 1, taskRunId: 31 },
      { type: "backup_attempt", status: "success", message: "attempt, task 2", observedAt: failedAt, taskId: 2, taskRunId: 32 },
      { type: "backup", status: "manifest", message: "policy completion", observedAt: succeededAt, taskId: 1, taskRunId: 31 },
      { type: "rpo", status: "observed", message: "policy rpo", observedAt: succeededAt, taskId: 1, taskRunId: 31 },
      { type: "drill", status: "success", message: "policy drill", observedAt: failedAt, taskId: 1, taskRunId: 41 },
      { type: "drill", status: "success", message: "drill, task 2", observedAt: failedAt, taskId: 2, taskRunId: 42 },
      { type: "drill", status: "success", message: "drill, task 3", observedAt: failedAt, taskId: 3, taskRunId: 43 },
    ],
  };

  function mockItem(item: BackupConfidenceData["items"][number]) {
    getBackupConfidenceMock.mockResolvedValue({ ...data, items: [item] });
  }

  async function previewRows() {
    const list = await screen.findByLabelText(i18n.t("backupConfidence.evidenceLabel"));
    return Array.from(list.children, (row) => row.textContent?.split(" · ")[1]);
  }

  beforeEach(() => {
    vi.resetAllMocks();
    tasksContextRef.current = null;
  });

  it("previews the latest attempt, current completion and current drill when every task succeeded", async () => {
    mockItem(threeTaskItem);
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);
    expect(await previewRows()).toEqual(["latest attempt, task 3", "policy completion", "policy drill"]);
  });

  it("keeps the API's order for a single task, where no other attempt displaces evidence", async () => {
    mockItem({ ...threeTaskItem, evidence: threeTaskItem.evidence.filter(({ taskId }, index) => taskId === 1 || index === 0).slice(1) });
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);
    expect(await previewRows()).toEqual(["attempt, task 1", "policy completion", "policy rpo"]);
  });

  describe("single task without an RPO target", () => {
    const [, attempt, , completion, , drill] = threeTaskItem.evidence;
    const migration = { type: "task_attempt", status: "success", message: "历史迁移执行状态 success", observedAt: succeededAt, taskId: 1, taskRunId: 20 };

    it.each([
      ["before", [attempt, migration, completion, drill]],
      ["after", [attempt, completion, drill, migration]],
    ])("previews current evidence when the API lists an earlier migration %s it", async (_position, evidence) => {
      mockItem({ ...threeTaskItem, evidence });
      render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);
      expect(await previewRows()).toEqual(["attempt, task 1", "policy completion", "policy drill"]);
    });

    it("keeps a current failed run, which the API lists after the completion, in its place", async () => {
      const failedRun = { type: "task_attempt", status: "failed", message: "最近任务执行状态 failed", observedAt: failedAt, taskId: 1, taskRunId: 50 };
      mockItem({ ...threeTaskItem, evidence: [attempt, migration, completion, failedRun, drill] });
      render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);
      expect(await previewRows()).toEqual(["attempt, task 1", "policy completion", "最近任务执行状态 failed"]);
    });
  });

  it("names the attempt types instead of showing their codes", async () => {
    mockItem({
      ...threeTaskItem,
      evidence: [threeTaskItem.evidence[0], { type: "task_attempt", status: "failed", message: "older run", taskId: 1, taskRunId: 9 }],
    });
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);
    expect(await previewRows()).toEqual(["latest attempt, task 3", "older run"]);
    expect(screen.queryByText(/backup_attempt|task_attempt/)).not.toBeInTheDocument();
  });

  it("does not treat historical failed attempts without recent_backup_failed as current failure while preserving repair access", async () => {
    mockItem({
      ...threeTaskItem,
      status: "at_risk",
      reasons: [],
      evidence: threeTaskItem.evidence.map((evidence) =>
        evidence.taskRunId === 32 ? { ...evidence, status: "failed" } : evidence),
    });
    getDatabaseRepairMock.mockResolvedValue(preview);
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const card = await screen.findByRole("article");
    expect(await within(card).findByRole("button", { name: new RegExp(i18n.t("databaseRepair.action.repair")) })).toBeEnabled();
    expect(within(card).queryByText(i18n.t("databaseRepair.confidence.latest"))).not.toBeInTheDocument();
    expect(await previewRows()).toEqual(["latest attempt, task 3", "policy completion", "policy drill"]);
  });

  it("separates latest policy run B success from failed task A with IDs, exact logs, repair on A, and non-contradictory alert", async () => {
    const yesterdayFailedAt = "2026-12-23T02:00:00Z";
    const todaySucceededAt = "2026-12-24T02:00:00Z";
    tasksContextRef.current = {
      tasks: [
        { id: 10, name: "db-a" },
        { id: 20, name: "db-b" },
      ],
    };
    mockItem({
      ...threeTaskItem,
      status: "at_risk",
      targets: [{ nodeId: 1, nodeName: "node-1" }],
      reasons: [{ code: "recent_backup_failed", severity: "critical", message: "最近一次备份未成功" }],
      evidence: [
        // API newest-created first: B succeeded today, A failed yesterday.
        { type: "backup_attempt", status: "success", message: "attempt, task B", observedAt: todaySucceededAt, taskId: 20, taskRunId: 201 },
        { type: "backup_attempt", status: "failed", message: "attempt, task A", observedAt: yesterdayFailedAt, taskId: 10, taskRunId: 101 },
        // Unlabeled single-target completion fact must NOT be attributed by target count.
        { type: "backup", status: "manifest", message: "policy completion", observedAt: succeededAt },
        { type: "drill", status: "missing", message: "policy drill" },
      ],
    });
    getDatabaseRepairMock.mockResolvedValue({ ...preview, taskId: 10, affectedTaskIds: [10] });
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const card = await screen.findByRole("article");
    expect(await within(card).findByRole("button", { name: new RegExp(i18n.t("databaseRepair.action.repair")) })).toBeEnabled();
    expect(getDatabaseRepairMock).toHaveBeenCalledWith("token", 10, expect.anything());
    expect(within(card).getByText(i18n.t("backupConfidence.taskLatestBackupFailed"))).toBeInTheDocument();
    expect(within(card).queryByText("最近一次备份未成功")).not.toBeInTheDocument();

    const latestRow = within(card).getByText(i18n.t("databaseRepair.confidence.latest")).closest("div") as HTMLElement;
    expect(within(latestRow).getByText("db-b (#20)")).toBeInTheDocument();
    expect(within(latestRow).getByText(i18n.t("status.task.success"))).toBeInTheDocument();
    expect(within(latestRow).getByText(formatTime(todaySucceededAt))).toBeInTheDocument();
    expect(within(latestRow).getByRole("link", { name: /db-b \(#20\)/ })).toHaveAttribute("href", "/app/logs?task=20&run=201");

    const failedRow = within(card).getByText(i18n.t("backupConfidence.failedTask")).closest("div") as HTMLElement;
    expect(within(failedRow).getByText("db-a (#10)")).toBeInTheDocument();
    expect(within(failedRow).getByText(i18n.t("status.task.failed"))).toBeInTheDocument();
    expect(within(failedRow).getByText(formatTime(yesterdayFailedAt))).toBeInTheDocument();
    expect(within(failedRow).getByRole("link", { name: /db-a \(#10\)/ })).toHaveAttribute("href", "/app/logs?task=10&run=101");

    expect(within(card).getByText(i18n.t("databaseRepair.confidence.lastSuccess"))).toBeInTheDocument();
    expect(within(card).getByText("仅有策略汇总，无法确认该任务的成功时间。")).toBeInTheDocument();
    expect(within(card).queryByText("策略覆盖不完整，无法确认该任务的成功时间。")).not.toBeInTheDocument();
    expect(within(card).queryByText(formatTime(succeededAt))).not.toBeInTheDocument();
  });

  it("keeps coverage incomplete and verified time unknown when backup aggregate is missing even if another task has older success", async () => {
    mockItem({
      ...threeTaskItem,
      status: "at_risk",
      targets: [
        { nodeId: 1, nodeName: "node-1" },
        { nodeId: 2, nodeName: "node-2" },
      ],
      reasons: [{ code: "recent_backup_failed", severity: "critical", message: "最近一次备份未成功" }],
      evidence: [
        { type: "backup_attempt", status: "failed", message: "uncovered task B failed", observedAt: failedAt, taskId: 2, taskRunId: 32 },
        { type: "backup_attempt", status: "success", message: "older task A succeeded", observedAt: succeededAt, taskId: 1, taskRunId: 31 },
      ],
    });
    getDatabaseRepairMock.mockResolvedValue(preview);
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const card = await screen.findByRole("article");
    expect(await within(card).findByRole("button", { name: new RegExp(i18n.t("databaseRepair.action.repair")) })).toBeEnabled();
    expect(within(card).getByRole("link", { name: /任务 #2/ })).toHaveAttribute("href", "/app/logs?task=2&run=32");
    expect(within(card).getByText(i18n.t("databaseRepair.confidence.lastSuccess"))).toBeInTheDocument();
    expect(within(card).getByText("策略覆盖不完整，无法确认该任务的成功时间。")).toBeInTheDocument();
    expect(within(card).queryByText("仅有策略汇总，无法确认该任务的成功时间。")).not.toBeInTheDocument();
    expect(within(card).queryByText(formatTime(succeededAt))).not.toBeInTheDocument();
  });

  it("flags incomplete evidence when backup aggregate is absent without a single failed attempt", async () => {
    mockItem({
      ...threeTaskItem,
      status: "insufficient",
      reasons: [],
      evidence: [
        { type: "backup_attempt", status: "success", message: "older task A succeeded", observedAt: succeededAt, taskId: 1, taskRunId: 31 },
      ],
    });
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const card = await screen.findByRole("article");
    expect(within(card).getByText("策略覆盖不完整，无法确认已验证成功时间。")).toBeInTheDocument();
    expect(within(card).queryByText(/该任务/)).not.toBeInTheDocument();
  });

  it("does not attribute another task's success time to the currently failing task in a mixed multi-node policy", async () => {
    mockItem({
      ...threeTaskItem,
      status: "at_risk",
      targets: [
        { nodeId: 1, nodeName: "node-1" },
        { nodeId: 2, nodeName: "node-2" },
        { nodeId: 3, nodeName: "node-3" },
      ],
      reasons: [{ code: "recent_backup_failed", severity: "critical", message: "最近一次备份未成功" }],
      evidence: threeTaskItem.evidence.map((evidence) =>
        evidence.taskRunId === 32 ? { ...evidence, status: "failed" } : evidence),
    });
    getDatabaseRepairMock.mockResolvedValue(preview);
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const card = await screen.findByRole("article");
    expect(await within(card).findByRole("button", { name: new RegExp(i18n.t("databaseRepair.action.repair")) })).toBeEnabled();
    expect(within(card).getByRole("link", { name: /任务 #3/ })).toHaveAttribute("href", "/app/logs?task=3&run=33");
    expect(within(card).getByRole("link", { name: /任务 #2/ })).toHaveAttribute("href", "/app/logs?task=2&run=32");
    expect(within(card).getByText(i18n.t("backupConfidence.taskLatestBackupFailed"))).toBeInTheDocument();
    expect(within(card).getByText(i18n.t("backupConfidence.policyLevelSuccessUnknown"))).toBeInTheDocument();
    expect(within(card).queryByText(formatTime(succeededAt))).not.toBeInTheDocument();
  });

  it("keeps original evidence without singling out one task when multiple failed attempts are ambiguous", async () => {
    mockItem({
      ...threeTaskItem,
      status: "at_risk",
      reasons: [{ code: "recent_backup_failed", severity: "critical", message: "最近一次备份未成功" }],
      evidence: threeTaskItem.evidence.map((evidence) =>
        evidence.taskRunId === 31 || evidence.taskRunId === 32 ? { ...evidence, status: "failed" } : evidence),
    });
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const card = await screen.findByRole("article");
    expect(within(card).queryByText(i18n.t("databaseRepair.confidence.latest"))).not.toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: new RegExp(i18n.t("databaseRepair.action.repair")) })).not.toBeInTheDocument();
    expect(await previewRows()).toEqual(["latest attempt, task 3", "policy completion", "policy drill"]);
  });
});
