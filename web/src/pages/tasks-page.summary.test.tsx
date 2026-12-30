import "@testing-library/jest-dom/vitest";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import i18n, { getLanguage, setLanguage, type SupportedLanguage } from "@/i18n";
import type { TaskRecord } from "@/types/domain";
import { formatUtcOffset } from "@/lib/date-utils";
import {
  TaskActiveProgress,
  TaskIdentity,
  TaskLatestRun,
  TaskScheduleSummary,
  TaskStatusNote,
  TaskStatusSummary,
} from "./tasks-page.summary";

const failedTask: TaskRecord = {
  id: 2, name: "pgdb", policyName: "pgdb", policyId: 5, nodeId: 2, nodeName: "node", status: "failed",
  progress: 0, startedAt: "-", speedMbps: 0, enabled: true, executorType: "rsync",
  lastError: "backup asset operation forbidden: legacy_fallback_blocked",
  lastFinishedAt: "2026-12-24 20:00:00", lastFinishedAtIso: "2026-12-24T12:00:00Z",
  lastFinishedRunId: 24, lastFinishedStatus: "failed", lastDurationMs: 0,
};

function renderTask(overrides: Partial<TaskRecord>) {
  const task = { ...failedTask, ...overrides };
  render(
    <>
      <TaskStatusSummary task={task} />
      <TaskStatusNote task={task} />
      <TaskActiveProgress task={task} name={task.policyName} />
      <TaskLatestRun task={task} />
      <TaskScheduleSummary task={task} />
    </>,
  );
}

const failedLabel = () => i18n.t("status.task.failed");

describe("task summary", () => {
  let previousLanguage: SupportedLanguage;
  beforeAll(async () => {
    previousLanguage = getLanguage();
    await setLanguage("zh");
  });
  afterAll(async () => {
    await setLanguage(previousLanguage);
  });

  const linked: TaskRecord["rsyncPublication"] = {
    mode: "legacy_mutable", state: "legacy", reasonCode: "legacy", capabilityRevision: 1,
    taskRevision: "1", seedFullCopyRequired: false, previewRecoveryPointId: "a".repeat(32), previewBrowseState: "indexing",
  };

  it("separates the last refusal from the current link without claiming a new run", () => {
    renderTask({ policyId: undefined, rsyncPublication: linked });
    expect(screen.getByText(i18n.t("tasks.storageReview.previousFailure"))).toBeVisible();
    expect(screen.getByText(i18n.t("tasks.storageReview.linkedHistory"))).toBeVisible();
    expect(screen.getByText("#24")).toBeVisible();
    expect(screen.queryByText(i18n.t("taskErrors.writeProtected"))).not.toBeInTheDocument();
    expect(screen.queryByText(i18n.t("status.task.success"))).not.toBeInTheDocument();
  });

  it("keeps a different failure actionable even with a linked directory", () => {
    renderTask({ rsyncPublication: linked, lastError: "SSH 连接失败" });
    expect(screen.getByText(failedLabel())).toBeVisible();
    expect(screen.getByText(i18n.t("taskErrors.connection"))).toBeVisible();
    expect(screen.queryByText(i18n.t("tasks.storageReview.linkedHistory"))).not.toBeInTheDocument();
  });

  it("shows a pre-repair failure as history, not as the task's problem", () => {
    renderTask({ enabled: false, databaseRepair: { state: "ready", lastFinishedRelation: "before_repair" } });
    expect(screen.getByText(i18n.t("tasks.paused"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("tasks.repairReady"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("taskErrors.writeProtected"))).not.toBeInTheDocument();
    expect(screen.getByText(i18n.t("tasks.latestRunBeforeRepair"))).toBeInTheDocument();
    expect(screen.getByText("#24")).toBeInTheDocument();
    expect(screen.getByText(failedLabel()).className).not.toContain("destructive");
    expect(screen.getByText(i18n.t("tasks.lastDurationLabel", { duration: "0ms" }))).toBeInTheDocument();
  });

  it("keeps the failure when its order against the repair is unproven", () => {
    renderTask({ databaseRepair: { state: "ready", lastFinishedRelation: "unknown" } });
    expect(screen.getByText(failedLabel())).toBeInTheDocument();
    expect(screen.getByText(i18n.t("taskErrors.writeProtected"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("tasks.repairReadyUnknownOrder"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("tasks.latestRunBeforeRepair"))).not.toBeInTheDocument();
  });

  it("states the result of a new successful run once and drops the repair note", () => {
    renderTask({
      status: "success", lastError: "", lastFinishedRunId: 26, lastFinishedStatus: "success", lastDurationMs: 15000,
      databaseRepair: { state: "ready", lastFinishedRelation: "after_repair" },
    });
    expect(screen.getAllByText(i18n.t("status.task.success"))).toHaveLength(1);
    expect(screen.getByText("#26")).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("tasks.repairReady"))).not.toBeInTheDocument();
  });

  it("does not hide a paused task's failure when the server omits the run outcome", () => {
    renderTask({ enabled: false, lastFinishedStatus: undefined, lastFinishedRunId: undefined });
    expect(screen.getByText(i18n.t("tasks.paused"))).toBeInTheDocument();
    expect(screen.getByText(failedLabel()).className).toContain("destructive");
  });

  it("shows both facts when a paused task is still running, without the previous run's error", () => {
    renderTask({ enabled: false, status: "running", hasActiveRun: true });
    expect(screen.getByText(i18n.t("tasks.statusRunning"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("tasks.paused"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("taskErrors.writeProtected"))).not.toBeInTheDocument();
  });

  // While the new run waits, the task still records #24: its status, error, start time and verification.
  const staleFailure: Partial<TaskRecord> = {
    hasActiveRun: true, verifyStatus: "failed",
    startedAt: "2026-12-24 19:59:00", lastRunAtIso: "2026-12-24T11:59:00Z",
    databaseRepair: { state: "ready", lastFinishedRelation: "unknown" },
  };

  it("shows a queued run after the repair without reviving the old failure", () => {
    renderTask({ ...staleFailure, activeRunStatus: "pending" });
    expect(screen.getByText(i18n.t("tasks.stateQueued"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("taskErrors.writeProtected"))).not.toBeInTheDocument();
    expect(screen.queryByText(i18n.t("tasks.verifyFailed"))).not.toBeInTheDocument();
    expect(screen.queryByText("2026-12-24 19:59:00")).not.toBeInTheDocument();
    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
    expect(screen.getByText(i18n.t("tasks.previousRun"))).toBeInTheDocument();
    expect(screen.getByText("#24")).toBeInTheDocument();
    expect(screen.getByText(failedLabel()).className).not.toContain("destructive");
  });

  it("shows the running run's own start time, not the previous run's", () => {
    renderTask({
      ...staleFailure, activeRunStatus: "running", activeProgress: 40,
      activeStartedAt: "2026-12-26 10:00:00", activeStartedAtIso: "2026-12-26T02:00:00Z",
    });
    expect(screen.getByText(i18n.t("tasks.statusRunning"))).toBeInTheDocument();
    expect(screen.getByText("2026-12-26 10:00:00")).toHaveAttribute("datetime", "2026-12-26T02:00:00Z");
    expect(screen.queryByText("2026-12-24 19:59:00")).not.toBeInTheDocument();
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "40");
    expect(screen.getByText(failedLabel()).className).not.toContain("destructive");
  });

  it("omits a start time an older server cannot attribute to the active run", () => {
    renderTask(staleFailure);
    expect(screen.queryByText("2026-12-24 19:59:00")).not.toBeInTheDocument();
    expect(screen.queryByText(i18n.t("taskErrors.writeProtected"))).not.toBeInTheDocument();
  });

  it("shows a queued-only scheduled occurrence without inventing progress or start time and keeps the schedule", () => {
    renderTask({
      hasActiveRun: false,
      hasQueuedExecution: true,
      verifyStatus: "failed",
      startedAt: "2026-12-24 19:59:00",
      lastRunAtIso: "2026-12-24T11:59:00Z",
      cronSpec: "0 2 * * *",
      nextRunAt: "2026-12-27 10:00:00",
    });
    expect(screen.getByText(i18n.t("tasks.stateQueued"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("taskErrors.writeProtected"))).not.toBeInTheDocument();
    expect(screen.queryByText(i18n.t("tasks.verifyFailed"))).not.toBeInTheDocument();
    expect(screen.queryByText("2026-12-24 19:59:00")).not.toBeInTheDocument();
    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
    expect(screen.getByText(i18n.t("tasks.previousRun"))).toBeInTheDocument();
    expect(screen.getByText("#24")).toBeInTheDocument();
    expect(screen.getByText(failedLabel()).className).not.toContain("destructive");
    expect(screen.getByText("2026-12-27 10:00:00")).toBeInTheDocument();
  });

  it("keeps active running display ahead of hasQueuedExecution and does not infer queued from idle pending", () => {
    renderTask({
      hasActiveRun: true,
      activeRunStatus: "running",
      hasQueuedExecution: true,
      activeProgress: 40,
      activeStartedAt: "2026-12-26 10:00:00",
      activeStartedAtIso: "2026-12-26T02:00:00Z",
    });
    expect(screen.getByText(i18n.t("tasks.statusRunning"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("tasks.stateQueued"))).not.toBeInTheDocument();
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "40");
    cleanup();

    renderTask({ status: "pending", hasActiveRun: false, hasQueuedExecution: false, lastFinishedAt: undefined, lastFinishedRunId: undefined, lastFinishedStatus: undefined });
    expect(screen.getByText(i18n.t("tasks.statusPending"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("tasks.stateQueued"))).not.toBeInTheDocument();
  });

  it.each(["0 2 1 * 1", "CRON_TZ=Asia/Shanghai 0 2 * * *"])("shows the expression exactly once: %s", (cronSpec) => {
    renderTask({ cronSpec });
    expect(screen.getAllByText((text) => text.includes(cronSpec))).toHaveLength(1);
  });

  it("explains a schedule in the time zone it sets, and names UTC for one it cannot explain", () => {
    renderTask({ cronSpec: "CRON_TZ=Asia/Shanghai 0 2 * * *" });
    expect(screen.getByText(`${i18n.t("cron.dailyAtTime", { time: "02:00" })}（Asia/Shanghai）`)).toBeInTheDocument();
    expect(screen.queryByText("UTC")).not.toBeInTheDocument();
    cleanup();

    renderTask({ cronSpec: "0 2 1 * 1" });
    expect(screen.getByText("UTC")).toBeInTheDocument();
    cleanup();

    // A zone this browser does not know stays visible in the expression and is never replaced by UTC.
    renderTask({ cronSpec: "CRON_TZ=Mars/Base 0 2 * * *" });
    expect(screen.getByText("CRON_TZ=Mars/Base 0 2 * * *")).toBeInTheDocument();
    expect(screen.queryByText("UTC")).not.toBeInTheDocument();
  });

  it.each<[string, Partial<TaskRecord>, "copiesLatest" | "copiesVersions" | null]>([
    ["a mutable copy", { rsyncPublication: linked }, "copiesLatest"],
    ["versioned publication", { rsyncPublication: { ...linked!, mode: "versioned_hardlink", state: "ready", reasonCode: "ready" } }, "copiesVersions"],
    ["Restic", { executorType: "restic" }, "copiesVersions"],
    ["an activated composed task", { executorType: "composed", rsyncPublication: { ...linked!, mode: "versioned_full_copy", state: "ready", reasonCode: "ready" } }, "copiesVersions"],
    ["a composed task still being set up", { executorType: "composed" }, null],
    ["a command", { executorType: "command" }, null],
    ["an unknown publication", {}, null],
  ])("states how many copies are kept only when known: %s", (_name, overrides, expected) => {
    render(<TaskIdentity task={{ ...failedTask, ...overrides }} title="pgdb" executorLabel="x" />);
    for (const key of ["copiesLatest", "copiesVersions"] as const) {
      expect(screen.queryAllByText(i18n.t(`tasks.${key}`))).toHaveLength(key === expected ? 1 : 0);
    }
  });

  it("separates the UTC schedule from the local time of the next run", () => {
    const nextRunAtIso = "2026-12-27T02:00:00Z";
    renderTask({ cronSpec: "0 2 * * *", nextRunAt: "2026-12-27 10:00:00", nextRunAtIso });
    expect(screen.getByText(`${i18n.t("cron.dailyAtTime", { time: "02:00" })}（UTC）`)).toBeInTheDocument();
    const next = screen.getByText("2026-12-27 10:00:00");
    expect(next).toHaveAttribute("datetime", nextRunAtIso);
    expect(next.nextElementSibling).toHaveTextContent(formatUtcOffset(new Date(nextRunAtIso)));
  });

  it("explains that a paused schedule also stops manual runs instead of showing a next run", () => {
    renderTask({ enabled: false, cronSpec: "0 2 * * *", nextRunAt: "2026-12-27 10:00:00" });
    expect(screen.getByText(i18n.t("tasks.pausedScheduleHint"))).toBeInTheDocument();
    expect(screen.queryByText("2026-12-27 10:00:00")).not.toBeInTheDocument();
  });

  it("shows only never-run text without empty completion and duration placeholders when a task has never run", () => {
    renderTask({
      status: "pending",
      startedAt: "-",
      lastError: "",
      lastFinishedAt: undefined,
      lastFinishedAtIso: undefined,
      lastFinishedRunId: undefined,
      lastFinishedStatus: undefined,
      lastDurationMs: undefined,
    });
    expect(screen.getByText(i18n.t("tasks.neverRun"))).toBeInTheDocument();
    expect(screen.queryByText(/最近完成/)).not.toBeInTheDocument();
    expect(screen.queryByText(/最近耗时/)).not.toBeInTheDocument();
  });
});
