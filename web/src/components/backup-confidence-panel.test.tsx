import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import { formatTime } from "@/lib/date-utils";
import type { BackupConfidenceData } from "@/types/domain";
import { BackupConfidencePanel } from "./backup-confidence-panel";

const { getBackupConfidenceMock, getDatabaseRepairMock } = vi.hoisted(() => ({
  getBackupConfidenceMock: vi.fn(),
  getDatabaseRepairMock: vi.fn(),
}));

vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => ({ token: "token", role: "admin" }) }));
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
    expect(within(card).getByRole("link")).toHaveAttribute("href", "/app/logs?task=2&run=24");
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

  it("keeps another task's failed attempt as its own fact and leaves the preview to the remaining evidence", async () => {
    mockItem({
      ...threeTaskItem,
      status: "at_risk",
      evidence: threeTaskItem.evidence.map((evidence) =>
        evidence.taskRunId === 32 ? { ...evidence, status: "failed" } : evidence),
    });
    getDatabaseRepairMock.mockResolvedValue(preview);
    render(<MemoryRouter><BackupConfidencePanel /></MemoryRouter>);

    const card = await screen.findByRole("article");
    expect(await within(card).findByRole("button", { name: new RegExp(i18n.t("databaseRepair.action.repair")) })).toBeEnabled();
    expect(within(card).getByRole("link")).toHaveAttribute("href", "/app/logs?task=2&run=32");
    expect(within(card).getByText(formatTime(succeededAt))).toBeInTheDocument();
    expect(await previewRows()).toEqual(["policy rpo"]);
  });
});
