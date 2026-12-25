import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import { ApiError } from "@/lib/api/core";
import { DatabaseBackupDownloadError, type DatabaseBackupDownloadOptions } from "@/lib/database-backup-download";
import { runAxe } from "@/test/a11y-helpers";
import type { DatabaseRepairOldCopy, DatabaseRepairPreview, TaskRunRecord } from "@/types/domain";
import { DatabaseRepairDialog } from "./database-repair-dialog";

const { repairApi, getTaskRunsMock, getTaskMock, ensureStepUpProofMock, downloadMock, authRef } = vi.hoisted(() => ({
  repairApi: {
    getDatabaseRepair: vi.fn(),
    repairDatabaseBackup: vi.fn(),
    verifyDatabaseOldCopy: vi.fn(),
    registerDatabaseOldCopy: vi.fn(),
    issueDatabaseOldCopyTicket: vi.fn(),
  },
  getTaskRunsMock: vi.fn(),
  getTaskMock: vi.fn(),
  ensureStepUpProofMock: vi.fn(),
  downloadMock: vi.fn(),
  authRef: { role: "admin" },
}));

vi.mock("@/lib/api/database-repair", () => ({ createDatabaseRepairApi: () => repairApi }));
vi.mock("@/lib/api/client", () => ({ apiClient: { getTaskRuns: getTaskRunsMock, getTask: getTaskMock } }));
vi.mock("@/lib/database-backup-download", async (importOriginal) => ({
  ...await importOriginal<typeof import("@/lib/database-backup-download")>(),
  downloadDatabaseBackup: downloadMock,
}));
vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ token: "token", role: authRef.role, totpEnabled: true, ensureStepUpProof: ensureStepUpProofMock }),
}));

const oldCopy: DatabaseRepairOldCopy = {
  status: "present", size: 90674951, runId: 6, location: "/backup/old", integrity: "unchecked", configurationChanged: false,
};
const available: DatabaseRepairPreview = {
  taskId: 2,
  revision: "rev-1",
  state: "available",
  reason: "legacy_export_source",
  oldCopy,
  affectedTaskIds: [2],
  newLocation: "/backup/new",
  configurationChanged: false,
  canRepair: true,
  canResume: true,
};

function run(overrides: Partial<TaskRunRecord>): TaskRunRecord {
  return {
    id: 24, taskId: 2, triggerType: "manual", status: "failed", durationMs: 1, verifyStatus: "none",
    throughputMbps: 0, progress: 0, createdAt: "2026-12-24 10:00:00", finishedAt: "2026-12-24 10:00:01", ...overrides,
  };
}

function page(items: TaskRunRecord[]) {
  return { items, total: items.length, page: 1, pageSize: 20 };
}

function renderDialog() {
  const onUpdated = vi.fn();
  const { unmount } = render(
    <MemoryRouter>
      <DatabaseRepairDialog open onOpenChange={vi.fn()} taskId={2} taskName="pgdb" token="token" onUpdated={onUpdated} />
    </MemoryRouter>,
  );
  return { onUpdated, unmount, user: userEvent.setup() };
}

const confirmName = () => i18n.t("databaseRepair.confirm");
const downloadName = () => i18n.t("databaseRepair.oldCopy.download");

describe("DatabaseRepairDialog", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    authRef.role = "admin";
    repairApi.getDatabaseRepair.mockResolvedValue(available);
    getTaskMock.mockImplementation((_token: string, id: number) =>
      Promise.resolve({ id, name: `pgdb-${id}`, policyName: "pgdb", nodeName: `node-${id}` }));
    getTaskRunsMock.mockImplementation((_token: string, _taskId: number, options: { status?: string }) =>
      Promise.resolve(page(options.status === "success"
        ? [run({ id: 30, status: "success", triggerType: "drill" }), run({ id: 6, status: "success" })]
        : [run({})])));
  });

  it("separates the failure, the last backup success and the unproven old file", async () => {
    renderDialog();

    expect(await screen.findByText(i18n.t("databaseRepair.reason.legacy_export_source"))).toBeInTheDocument();
    await waitFor(() => expect(screen.getAllByRole("link").map((link) => link.getAttribute("href"))).toEqual([
      "/app/logs?task=2&run=24",
      "/app/logs?task=2&run=6",
      "/app/logs?task=2&run=6",
    ]));
    expect(screen.getByText("/backup/old")).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.oldCopy.restoreUnproven"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.scope.database_only"))).toBeInTheDocument();
    expect(await runAxe(document.body)).toHaveNoViolations();
  });

  it("explains a configuration change without blocking the check or the single confirmation", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({
      ...available, configurationChanged: true, affectedTaskIds: [2, 3], oldCopy: { ...oldCopy, configurationChanged: true },
    });
    getTaskMock.mockImplementation((_token: string, id: number) => id === 3
      ? Promise.reject(new Error("offline"))
      : Promise.resolve({ id, name: "pgdb", policyName: "pgdb", nodeName: "nas-1" }));
    renderDialog();

    expect(await screen.findByText(i18n.t("databaseRepair.configurationChanged.thisTask", { id: 6 }))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.configurationChanged.effect"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.plan.currentConfiguration"))).toBeInTheDocument();
    expect(await screen.findByText(i18n.t("databaseRepair.plan.affectedTask", { id: 2, name: "pgdb", node: "nas-1" })))
      .toBeInTheDocument();
    expect(await screen.findByText(i18n.t("databaseRepair.plan.affectedUnread", { id: 3 }))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: i18n.t("databaseRepair.oldCopy.verify") })).toBeEnabled();
    expect(screen.getByRole("button", { name: confirmName() })).toBeEnabled();
    expect(await runAxe(document.body)).toHaveNoViolations();
  });

  it("does not attribute another task's configuration change to this task's file", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({ ...available, configurationChanged: true });
    renderDialog();
    expect(await screen.findByText(i18n.t("databaseRepair.configurationChanged.otherTask"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("databaseRepair.configurationChanged.thisTask", { id: 6 }))).not.toBeInTheDocument();
  });

  it.each(["evidence_missing", "evidence_conflict", "copy_unavailable"] as const)(
    "explains %s and can check again after it is corrected",
    async (reason) => {
      repairApi.getDatabaseRepair.mockResolvedValueOnce({
        ...available, state: "blocked", reason, canRepair: false, oldCopy: { ...oldCopy, runId: undefined },
      });
      const { onUpdated, user } = renderDialog();

      expect(await screen.findByText(i18n.t(`databaseRepair.reason.${reason}`))).toBeInTheDocument();
      expect(screen.getByText(i18n.t(reason === "evidence_conflict"
        ? "databaseRepair.oldCopy.conflictingRecord"
        : "databaseRepair.oldCopy.noRecord"))).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: confirmName() })).not.toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: i18n.t("databaseRepair.recheck") }));
      expect(await screen.findByRole("button", { name: confirmName() })).toBeEnabled();
      expect(onUpdated).toHaveBeenCalledWith(available, [2]);
      expect(repairApi.repairDatabaseBackup).not.toHaveBeenCalled();
    },
  );

  it("prepares once without resuming the schedule unless the admin chose to", async () => {
    repairApi.repairDatabaseBackup.mockResolvedValue({ ...available, state: "ready", reason: "", canRepair: false });
    const { onUpdated, user } = renderDialog();

    const confirm = await screen.findByRole("button", { name: confirmName() });
    expect(screen.getByRole("checkbox", { name: i18n.t("databaseRepair.plan.resume") })).not.toBeChecked();
    await user.click(confirm);

    expect(await screen.findByText(i18n.t("databaseRepair.state.ready"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.schedulePaused"))).toBeInTheDocument();
    expect(repairApi.repairDatabaseBackup).toHaveBeenCalledTimes(1);
    expect(repairApi.repairDatabaseBackup).toHaveBeenCalledWith("token", 2, { revision: "rev-1", resumeSchedule: false });
    expect(onUpdated).toHaveBeenCalledWith(expect.objectContaining({ state: "ready" }), [2]);
    expect(screen.queryByRole("button", { name: confirmName() })).not.toBeInTheDocument();
  });

  it("shows the server's reason and current state after a failure, and requires a new confirmation", async () => {
    repairApi.repairDatabaseBackup.mockRejectedValueOnce(new ApiError(409, "备份目录身份已变化，任务保持暂停"));
    const { onUpdated, user } = renderDialog();

    await user.click(await screen.findByRole("checkbox"));
    const partial = { ...available, state: "preparing", reason: "binding_required", revision: "rev-2" };
    repairApi.getDatabaseRepair.mockResolvedValue(partial);
    await user.click(screen.getByRole("button", { name: confirmName() }));

    expect(await screen.findByText(/备份目录身份已变化，任务保持暂停/)).toBeInTheDocument();
    const confirm = await screen.findByRole("button", { name: i18n.t("databaseRepair.continue") });
    expect(onUpdated).toHaveBeenCalledWith(partial, [2]);
    expect(repairApi.repairDatabaseBackup).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("checkbox")).not.toBeChecked();

    repairApi.repairDatabaseBackup.mockResolvedValue({ ...available, state: "ready", reason: "", canRepair: false });
    await user.click(confirm);
    expect(repairApi.repairDatabaseBackup).toHaveBeenLastCalledWith("token", 2, { revision: "rev-2", resumeSchedule: false });
  });

  it("rechecks the digest after a failed check instead of trusting the same file size", async () => {
    const mismatch = { ...available, state: "blocked", reason: "copy_unavailable", canRepair: false,
      oldCopy: { ...oldCopy, integrity: "failed" } };
    repairApi.getDatabaseRepair.mockResolvedValueOnce(mismatch);
    repairApi.verifyDatabaseOldCopy.mockResolvedValueOnce(mismatch).mockResolvedValueOnce({ ...available, oldCopy: { ...oldCopy, integrity: "passed" } });
    const { user } = renderDialog();
    const recheck = () => screen.findByRole("button", { name: i18n.t("databaseRepair.recheck") });
    await user.click(await recheck());
    expect(repairApi.verifyDatabaseOldCopy).toHaveBeenCalledWith("token", 2);
    expect(screen.queryByRole("button", { name: confirmName() })).not.toBeInTheDocument();
    await user.click(await recheck());
    expect(await screen.findByRole("button", { name: confirmName() })).toBeEnabled();
  });
  it("lets an operator read the reason but not repair, check or download", async () => {
    authRef.role = "operator";
    repairApi.getDatabaseRepair.mockResolvedValue({
      ...available, oldCopy: { ...available.oldCopy, location: undefined, integrity: "passed" },
    });
    renderDialog();

    expect(await screen.findByText(i18n.t("databaseRepair.adminRequired"))).toBeInTheDocument();
    for (const key of ["databaseRepair.confirm", "databaseRepair.oldCopy.verify", "databaseRepair.oldCopy.download"]) {
      expect(screen.queryByRole("button", { name: i18n.t(key) })).not.toBeInTheDocument();
    }
  });

  it("offers the download only after a passed check, and reports a pending scan without downloading", async () => {
    repairApi.verifyDatabaseOldCopy.mockResolvedValue({
      ...available, oldCopy: { ...available.oldCopy, integrity: "passed" },
    });
    repairApi.registerDatabaseOldCopy.mockResolvedValue("a".repeat(32));
    ensureStepUpProofMock.mockResolvedValueOnce("proof-1").mockResolvedValueOnce("proof-2");
    repairApi.issueDatabaseOldCopyTicket
      .mockResolvedValueOnce({ state: "pending" })
      .mockResolvedValueOnce({ state: "ready", filename: "database-backup.sql" });
    downloadMock.mockResolvedValue(undefined);
    const { user } = renderDialog();

    const verify = await screen.findByRole("button", { name: i18n.t("databaseRepair.oldCopy.verify") });
    expect(screen.queryByRole("button", { name: downloadName() })).not.toBeInTheDocument();
    await user.click(verify);
    await user.click(await screen.findByRole("button", { name: downloadName() }));

    expect(await screen.findByText(i18n.t("databaseRepair.oldCopy.scanPending"))).toBeInTheDocument();
    expect(downloadMock).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: i18n.t("databaseRepair.oldCopy.downloadAgain") }));
    expect(await screen.findByText(i18n.t("databaseRepair.oldCopy.downloadStarted"))).toBeInTheDocument();
    expect(downloadMock).toHaveBeenCalledTimes(1);
    expect(repairApi.issueDatabaseOldCopyTicket.mock.calls.map((call) => call[2])).toEqual(["proof-1", "proof-2"]);
    expect(ensureStepUpProofMock).toHaveBeenCalledWith("asset.download", expect.objectContaining({ persist: false, reuseCached: false }));
  });

  describe("while the old file downloads", () => {
    let options: DatabaseBackupDownloadOptions;
    let fail: (error: unknown) => void;

    beforeEach(() => {
      repairApi.getDatabaseRepair.mockResolvedValue({ ...available, oldCopy: { ...available.oldCopy, integrity: "passed" } });
      repairApi.registerDatabaseOldCopy.mockResolvedValue("a".repeat(32));
      ensureStepUpProofMock.mockResolvedValue("proof");
      repairApi.issueDatabaseOldCopyTicket.mockResolvedValue({ state: "ready", filename: "database-backup.sql" });
      downloadMock.mockImplementation((_ticket: unknown, received: DatabaseBackupDownloadOptions) => {
        options = received;
        return new Promise((_resolve, reject) => { fail = reject; });
      });
    });

    async function startDownload() {
      const view = renderDialog();
      await view.user.click(await screen.findByRole("button", { name: downloadName() }));
      await screen.findByRole("progressbar");
      return view;
    }

    it("reports progress and why nothing was saved", async () => {
      await startDownload();
      act(() => options.onProgress(67_108_864, 90_674_951));
      expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "74");
      expect(screen.queryByText(i18n.t("databaseRepair.oldCopy.downloadStarted"))).not.toBeInTheDocument();

      act(() => fail(new DatabaseBackupDownloadError("changed")));
      expect(await screen.findByRole("alert")).toHaveTextContent(i18n.t("databaseRepair.oldCopy.downloadError.changed"));
      expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: downloadName() })).toBeEnabled();
    });

    it("cancels on request and returns focus to the download button", async () => {
      const { user } = await startDownload();
      await user.click(screen.getByRole("button", { name: i18n.t("databaseRepair.oldCopy.downloadCancel") }));
      expect(options.signal.aborted).toBe(true);
      expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: downloadName() })).toHaveFocus();
    });

    it("cancels when the dialog goes away", async () => {
      const { unmount } = await startDownload();
      unmount();
      expect(options.signal.aborted).toBe(true);
    });
  });

  it("says the task stays paused when there is no schedule to resume", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({ ...available, canResume: false });
    renderDialog();
    expect(await screen.findByText(i18n.t("databaseRepair.plan.staysPaused"))).toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
  });

  it("does not claim a directory exists when the backup service is not ready", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({ ...available, state: "blocked", reason: "binding_required", canRepair: false });
    renderDialog();
    expect(await screen.findByText(i18n.t("databaseRepair.serviceNotReady"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("databaseRepair.reason.binding_required"))).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: i18n.t("databaseRepair.openReadiness") }))
      .toHaveAttribute("href", "/app/backups/overview#backup-assets-ga");
  });

  it("offers neither a check nor a download for a file without its original record", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({ ...available, oldCopy: { ...available.oldCopy, runId: undefined } });
    renderDialog();
    expect(await screen.findByText(i18n.t("databaseRepair.oldCopy.noRecord"))).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: i18n.t("databaseRepair.oldCopy.verify") })).not.toBeInTheDocument();
    expect(screen.queryByText(i18n.t("databaseRepair.oldCopy.downloadNeedsCheck"))).not.toBeInTheDocument();
  });

  it("keeps the diagnosis usable when run history cannot be read", async () => {
    getTaskRunsMock.mockRejectedValue(new Error("offline"));
    renderDialog();
    expect(await screen.findAllByText(i18n.t("databaseRepair.runs.unavailable"))).toHaveLength(2);
    expect(await screen.findByRole("button", { name: confirmName() })).toBeEnabled();
  });
});
