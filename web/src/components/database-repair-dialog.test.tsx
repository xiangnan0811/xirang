import "@testing-library/jest-dom/vitest";
import type { ComponentProps } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import { DatabaseBackupDownloadError, type DatabaseBackupDownloadOptions } from "@/lib/database-backup-download";
import { runAxe } from "@/test/a11y-helpers";
import type { DatabaseRepairOldCopy, DatabaseRepairPreview, TaskRecord, TaskRunRecord } from "@/types/domain";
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

const ready: DatabaseRepairPreview = {
  ...available, revision: "0", state: "ready", reason: "", affectedTaskIds: [], canRepair: false, canResume: false,
};

function task(overrides: Partial<TaskRecord> = {}): TaskRecord {
  return {
    id: 2, name: "pgdb-2", policyName: "pgdb", nodeName: "node-2", nodeId: 1, status: "failed", progress: 0,
    startedAt: "-", speedMbps: 0, enabled: true, ...overrides,
  };
}

/** The task as the server returns it once its directory is ready and only the old failure exists. */
function repairedTask(overrides: Partial<TaskRecord> = {}): TaskRecord {
  return task({ enabled: false, databaseRepair: { state: "ready", lastFinishedRelation: "before_repair" }, ...overrides });
}

type DialogProps = Partial<ComponentProps<typeof DatabaseRepairDialog>>;

function renderDialog(props: DialogProps = {}) {
  const onUpdated = vi.fn();
  const onOpenChange = vi.fn();
  const dialog = (current: DialogProps) => (
    <MemoryRouter>
      <DatabaseRepairDialog
        open onOpenChange={onOpenChange} taskId={2} taskName="pgdb" token="token" onUpdated={onUpdated} {...current}
      />
    </MemoryRouter>
  );
  const { rerender, unmount } = render(dialog(props));
  return {
    onUpdated, onOpenChange, unmount, user: userEvent.setup(),
    setProps: (next: DialogProps) => rerender(dialog(next)),
  };
}

const button = (key: string, values?: Record<string, unknown>) =>
  screen.findByRole("button", { name: i18n.t(`databaseRepair.${key}`, values) });
const noButton = (key: string) =>
  expect(screen.queryByRole("button", { name: i18n.t(`databaseRepair.${key}`) })).not.toBeInTheDocument();
const openDetails = async (user: ReturnType<typeof userEvent.setup>) =>
  user.click(await screen.findByText(i18n.t("databaseRepair.details")));

const confirmName = () => i18n.t("databaseRepair.confirm");
const downloadName = () => i18n.t("databaseRepair.oldCopy.download");

describe("DatabaseRepairDialog", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    authRef.role = "admin";
    repairApi.getDatabaseRepair.mockResolvedValue(available);
    getTaskMock.mockImplementation((_token: string, id: number) =>
      Promise.resolve(task({ id, name: `pgdb-${id}`, nodeName: `node-${id}` })));
    getTaskRunsMock.mockImplementation((_token: string, _taskId: number, options: { status?: string }) =>
      Promise.resolve(page(options.status === "success"
        ? [run({ id: 30, status: "success", triggerType: "drill" }), run({ id: 6, status: "success" })]
        : [run({})])));
  });

  it("shows the decision first and reads paths and history only when they are opened", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({
      ...available, appProfile: "docker-postgres", currentHosts: { 2: "192.0.2.20" },
    });
    const { user } = renderDialog();

    expect(await screen.findByText(i18n.t("databaseRepair.summary.legacy_export_source"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.plan.effect"))).toBeInTheDocument();
    expect(screen.getByText(/PostgreSQL/)).toBeInTheDocument();
    expect(screen.getByText("(192.0.2.20)")).toBeInTheDocument();
    expect(screen.queryByText("/backup/old")).not.toBeInTheDocument();
    expect(getTaskRunsMock).not.toHaveBeenCalled();

    await openDetails(user);
    expect(await screen.findByText("/backup/old")).toBeInTheDocument();
    expect(screen.getByText("/backup/new")).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.oldCopy.restoreUnproven"))).toBeInTheDocument();
    // Run 6 wrote the old file and is also the last success, so its log is linked once.
    await waitFor(() => expect(screen.getAllByRole("link").map((link) => link.getAttribute("href"))).toEqual([
      "/app/logs?task=2&run=6",
      "/app/logs?task=2&run=24",
      "/app/audit",
    ]));
    expect(await runAxe(document.body)).toHaveNoViolations();
  });

  it("explains a configuration change without blocking the check or the single confirmation", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({
      ...available, configurationChanged: true, affectedTaskIds: [2, 3], oldCopy: { ...oldCopy, configurationChanged: true },
    });
    getTaskMock.mockImplementation((_token: string, id: number) => id === 3
      ? Promise.reject(new Error("offline"))
      : Promise.resolve(task({ name: "pgdb", nodeName: "nas-1" })));
    renderDialog();

    expect(await screen.findByText(i18n.t("databaseRepair.configurationChanged.thisTask", { id: 6 }))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.plan.affectedTask", { id: 2, name: "pgdb", node: "nas-1" })))
      .toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.plan.affectedUnread", { id: 3 }))).toBeInTheDocument();
    expect(await button("oldCopy.verify")).toBeEnabled();
    expect(await button("confirm")).toBeEnabled();
  });

  it("names which tasks of a policy the schedule choice covers", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({ ...available, affectedTaskIds: [2, 3, 5], resumableTaskIds: [2, 5] });
    renderDialog();
    expect(await screen.findByRole("checkbox")).toHaveAccessibleDescription(
      i18n.t("databaseRepair.plan.resumeSome", { tasks: "#2, #5", paused: "#3" }),
    );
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
      expect(onUpdated).toHaveBeenCalledWith([2]);
      expect(repairApi.repairDatabaseBackup).not.toHaveBeenCalled();
    },
  );

  it("prepares once, never resumes or backs up by itself, and reports each task as the server left it", async () => {
    repairApi.getDatabaseRepair.mockResolvedValue({ ...available, affectedTaskIds: [2, 3] });
    repairApi.repairDatabaseBackup.mockResolvedValue(ready);
    const onEnableTask = vi.fn();
    const onBackupNow = vi.fn();
    const { onUpdated, user } = renderDialog({ onEnableTask, onBackupNow });

    const confirm = await button("confirm");
    expect(screen.getByRole("checkbox", { name: i18n.t("databaseRepair.plan.resume") })).not.toBeChecked();
    getTaskMock.mockImplementation((_token: string, id: number) => Promise.resolve(repairedTask({ id, enabled: id === 3 })));
    await user.click(confirm);

    expect(await screen.findByText(i18n.t("databaseRepair.state.ready"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.taskState.paused"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.taskState.pausedBadge"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("databaseRepair.taskState.enabledBadge"))).toBeInTheDocument();
    expect(repairApi.repairDatabaseBackup).toHaveBeenCalledTimes(1);
    expect(repairApi.repairDatabaseBackup).toHaveBeenCalledWith("token", 2, { revision: "rev-1", resumeSchedule: false });
    expect(onUpdated).toHaveBeenCalledWith([2, 3]);
    noButton("confirm");
    expect(onEnableTask).not.toHaveBeenCalled();
    expect(onBackupNow).not.toHaveBeenCalled();
  });

  it("does not claim the schedule is back when the server left the task paused", async () => {
    repairApi.repairDatabaseBackup.mockResolvedValue(ready);
    const { user } = renderDialog();
    await user.click(await screen.findByRole("checkbox"));
    getTaskMock.mockResolvedValue(repairedTask());
    await user.click(await button("confirm"));

    expect(repairApi.repairDatabaseBackup).toHaveBeenCalledWith("token", 2, { revision: "rev-1", resumeSchedule: true });
    expect(await screen.findByText(i18n.t("databaseRepair.taskState.paused"))).toBeInTheDocument();
    expect(screen.getByRole("link", { name: i18n.t("databaseRepair.openTasks") })).toHaveAttribute("href", "/app/tasks?taskIds=2");
  });

  describe("after the directory is ready", () => {
    beforeEach(() => {
      repairApi.getDatabaseRepair.mockResolvedValue(ready);
      getTaskMock.mockResolvedValue(repairedTask());
    });

    it("enables, then offers a separate backup, then opens the run that was submitted", async () => {
      const onEnableTask = vi.fn(async () => { getTaskMock.mockResolvedValue(repairedTask({ enabled: true })); });
      const onBackupNow = vi.fn(async () => {
        getTaskMock.mockResolvedValue(repairedTask({ enabled: true, hasActiveRun: true }));
        return 26;
      });
      const onViewRun = vi.fn();
      const { onOpenChange, onUpdated, user } = renderDialog({ onEnableTask, onBackupNow, onViewRun });

      await user.click(await button("enableTask"));
      const backup = await button("backupNow");
      expect(onEnableTask).toHaveBeenCalledTimes(1);
      expect(onUpdated).toHaveBeenCalledWith([2]);
      expect(onBackupNow).not.toHaveBeenCalled();

      await user.click(backup);
      expect(await screen.findByText(i18n.t("databaseRepair.backupSubmitted", { id: 26 }))).toBeInTheDocument();
      expect(await screen.findByText(i18n.t("databaseRepair.taskState.active"))).toBeInTheDocument();
      expect(onBackupNow).toHaveBeenCalledTimes(1);
      noButton("backupNow");

      await user.click(await button("viewRun", { id: 26 }));
      expect(onOpenChange).toHaveBeenCalledWith(false);
      expect(onViewRun).toHaveBeenCalledWith(2, 26);
    });

    it("submits nothing when the task changed after it was shown", async () => {
      getTaskMock.mockResolvedValueOnce(repairedTask({ enabled: true }));
      const onBackupNow = vi.fn();
      const { user } = renderDialog({ onEnableTask: vi.fn(), onBackupNow });

      // Someone else paused the task before the click.
      await user.click(await button("backupNow"));
      expect(await screen.findByText(i18n.t("databaseRepair.taskChanged"))).toBeInTheDocument();
      expect(onBackupNow).not.toHaveBeenCalled();
      expect(await button("enableTask")).toBeEnabled();
    });

    it("submits nothing when the state can no longer be read", async () => {
      const onEnableTask = vi.fn();
      const { user } = renderDialog({ onEnableTask });
      const enable = await button("enableTask");
      repairApi.getDatabaseRepair.mockRejectedValue(new Error("offline"));
      await user.click(enable);
      expect(await screen.findByText(i18n.t("databaseRepair.loadFailed"))).toBeInTheDocument();
      expect(screen.queryByText(i18n.t("databaseRepair.state.ready"))).not.toBeInTheDocument();
      expect(onEnableTask).not.toHaveBeenCalled();
    });

    it("submits nothing when the right to change tasks is withdrawn during the read", async () => {
      const onEnableTask = vi.fn();
      const { setProps, user } = renderDialog({ onEnableTask });
      const enable = await button("enableTask");
      let answer!: (value: DatabaseRepairPreview) => void;
      repairApi.getDatabaseRepair.mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
      await user.click(enable);
      setProps({});
      await act(async () => answer(ready));
      expect(await screen.findByText(i18n.t("databaseRepair.taskChanged"))).toBeInTheDocument();
      expect(onEnableTask).not.toHaveBeenCalled();
    });

    it("submits nothing after the session changed", async () => {
      const onEnableTask = vi.fn();
      const { onUpdated, user } = renderDialog({ onEnableTask });
      const enable = await button("enableTask");
      let answer!: (value: DatabaseRepairPreview) => void;
      repairApi.getDatabaseRepair.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
      await user.click(enable);
      bumpAuthSessionGeneration();
      await act(async () => answer(ready));
      expect(onEnableTask).not.toHaveBeenCalled();
      expect(onUpdated).not.toHaveBeenCalled();
    });

    it("does not report a task as enabled until the server shows it", async () => {
      const { user } = renderDialog({ onEnableTask: vi.fn().mockResolvedValue(undefined), onBackupNow: vi.fn() });
      await user.click(await button("enableTask"));
      expect(await screen.findByText(i18n.t("databaseRepair.enableUnconfirmed"))).toBeInTheDocument();
      noButton("backupNow");
    });

    it("treats a backup without a run number as unconfirmed and does not offer it again", async () => {
      getTaskMock.mockResolvedValue(repairedTask({ enabled: true }));
      const { user } = renderDialog({ onBackupNow: vi.fn().mockResolvedValue(undefined) });
      await user.click(await button("backupNow"));
      expect(await screen.findByText(i18n.t("databaseRepair.backupUnconfirmed"))).toBeInTheDocument();
      expect(screen.getByRole("link", { name: i18n.t("databaseRepair.viewTaskLogs") })).toHaveAttribute("href", "/app/logs?task=2");
      await waitFor(() => noButton("submitting"));
      noButton("backupNow");
    });

    it.each([
      ["the server refused it", new ApiError(409, "任务已停用")],
      ["the verification was canceled", new Error(i18n.t("stepUp.cancelled"))],
    ])("keeps the backup available when %s", async (_name, error) => {
      getTaskMock.mockResolvedValue(repairedTask({ enabled: true }));
      const onBackupNow = vi.fn().mockRejectedValue(error);
      const { user } = renderDialog({ onBackupNow });
      await user.click(await button("backupNow"));
      expect(await screen.findByText(i18n.t("databaseRepair.backupFailed", { error: error.message }))).toBeInTheDocument();
      expect(await button("backupNow")).toBeEnabled();
      expect(onBackupNow).toHaveBeenCalledTimes(1);
    });

    it("does not offer the backup again when the failed request may have started a run", async () => {
      getTaskMock.mockResolvedValue(repairedTask({ enabled: true }));
      const { user } = renderDialog({ onBackupNow: vi.fn().mockRejectedValue(new TypeError("Failed to fetch")) });
      await user.click(await button("backupNow"));
      expect(await screen.findByText(i18n.t("databaseRepair.backupUnconfirmed"))).toBeInTheDocument();
      await waitFor(() => noButton("submitting"));
      noButton("backupNow");
    });

    it.each<[string, Partial<TaskRecord>]>([
      ["policyDisabled", { policyEnabled: false, policyId: 9 }],
      ["archived", { archived: true }],
    ])("explains %s and offers neither action", async (key, overrides) => {
      getTaskMock.mockResolvedValue(repairedTask(overrides));
      renderDialog({ onEnableTask: vi.fn(), onBackupNow: vi.fn() });
      expect(await screen.findByText(i18n.t(`databaseRepair.taskState.${key}`))).toBeInTheDocument();
      if (key === "policyDisabled") expect(screen.getByRole("link", { name: i18n.t("tasks.viewPolicy") })).toHaveAttribute("href", "/app/policies?policyId=9&returnTask=2");
      noButton("enableTask");
      noButton("backupNow");
    });

    it.each<[string, Partial<TaskRecord>]>([
      ["a backup finished after the repair", { databaseRepair: { state: "ready", lastFinishedRelation: "after_repair" } }],
      ["the task is running", { hasActiveRun: true }],
      ["an upstream task starts it", { dependsOnTaskId: 9 }],
    ])("offers no manual backup when %s", async (_name, overrides) => {
      getTaskMock.mockResolvedValue(repairedTask({ enabled: true, ...overrides }));
      renderDialog({ onEnableTask: vi.fn(), onBackupNow: vi.fn() });
      expect(await screen.findByText(i18n.t("databaseRepair.state.ready"))).toBeInTheDocument();
      noButton("backupNow");
      noButton("enableTask");
    });

    it("keeps a failed check of the old file visible after the task is enabled", async () => {
      repairApi.verifyDatabaseOldCopy.mockResolvedValue({ ...ready, oldCopy: { ...oldCopy, integrity: "failed" } });
      const onEnableTask = vi.fn(async () => { getTaskMock.mockResolvedValue(repairedTask({ enabled: true })); });
      const { user } = renderDialog({ onEnableTask, onBackupNow: vi.fn() });
      await user.click(await button("oldCopy.verify"));
      expect(await screen.findByText(i18n.t("databaseRepair.oldCopy.integrityStatus.failed"))).toBeInTheDocument();
      await user.click(await button("enableTask"));
      expect(await button("backupNow")).toBeEnabled();
      expect(screen.getByText(i18n.t("databaseRepair.oldCopy.integrityStatus.failed"))).toBeInTheDocument();
    });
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
    expect(onUpdated).toHaveBeenCalledWith([2]);
    expect(repairApi.repairDatabaseBackup).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("checkbox")).not.toBeChecked();

    repairApi.repairDatabaseBackup.mockResolvedValue(ready);
    await user.click(confirm);
    expect(repairApi.repairDatabaseBackup).toHaveBeenLastCalledWith("token", 2, { revision: "rev-2", resumeSchedule: false });
  });

  it("asks for a new read instead of passing on a result that arrives after the dialog closed", async () => {
    let answer!: (value: DatabaseRepairPreview) => void;
    repairApi.verifyDatabaseOldCopy.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    const { onUpdated, unmount, user } = renderDialog();
    await user.click(await button("oldCopy.verify"));
    unmount();
    expect(onUpdated).not.toHaveBeenCalled();
    await act(async () => answer(available));
    expect(onUpdated.mock.calls).toEqual([[[2]]]);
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
    await openDetails(userEvent.setup());
    expect(screen.queryByRole("link", { name: i18n.t("databaseRepair.viewAudit") })).not.toBeInTheDocument();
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
    const { user } = renderDialog();
    await openDetails(user);
    expect(await screen.findAllByText(i18n.t("databaseRepair.runs.unavailable"))).toHaveLength(2);
    expect(await screen.findByRole("button", { name: confirmName() })).toBeEnabled();
  });
});
