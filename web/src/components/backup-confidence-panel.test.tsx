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
