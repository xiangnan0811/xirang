import "@testing-library/jest-dom/vitest";
import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import type { DatabaseRepairLookup } from "@/hooks/use-database-repair-previews";
import type { DatabaseRepairPreview, TaskRecord } from "@/types/domain";
import { TaskActionsMenu } from "./tasks-page.actions-menu";
import { describeRunScope, followersByTask } from "./tasks-page.run-scope";
import { resolveTaskPrimaryAction, taskRunBlock, type TaskRunBlock } from "./tasks-page.actions-menu.utils";

const failedTask: TaskRecord = {
  id: 2, name: "pgdb", policyName: "pgdb", policyId: 5, nodeId: 2, nodeName: "node", status: "failed",
  progress: 0, startedAt: "-", speedMbps: 0, enabled: true, executorType: "rsync",
};

function preview(overrides: Partial<DatabaseRepairPreview>): DatabaseRepairPreview {
  return {
    taskId: 2, revision: "r", state: "available", reason: "legacy_export_source",
    affectedTaskIds: [2], configurationChanged: false, canRepair: true, canResume: false, ...overrides,
  };
}

function renderMenu(
  databaseRepair: DatabaseRepairLookup | undefined,
  options: { task?: TaskRecord; role?: "admin" | "operator" | "viewer"; layout?: "card" | "row" } = {},
) {
  const role = options.role ?? "admin";
  const canAct = role !== "viewer";
  const handlers = { onRetry: vi.fn(), onTrigger: vi.fn(), onResume: vi.fn(), onOpenDatabaseRepair: vi.fn() };
  const unused = vi.fn();
  render(
    <MemoryRouter>
      <TaskActionsMenu
        layout={options.layout ?? "card"}
        task={options.task ?? failedTask}
        canWriteTasks={canAct}
        canTriggerTasks={canAct}
        canConnectTaskPreview={false}
        canBrowseBackupData={canAct}
        canManageRsyncVersioning={false}
        canManageRcloneVersioning={false}
        databaseRepair={databaseRepair}
        canManageDatabaseRepair={role === "admin"}
        onOpenHistory={unused}
        onCancel={unused}
        onEdit={unused}
        onPause={unused}
        onConnectTaskPreview={unused}
        onManageRsyncVersioning={unused}
        onManageRcloneVersioning={unused}
        onDelete={unused}
        {...handlers}
      />
    </MemoryRouter>,
  );
  return handlers;
}

const actionName = (key: string) => i18n.t("databaseRepair.action.ariaLabel", { action: i18n.t(`databaseRepair.action.${key}`), name: "pgdb" });
const retryButton = () => screen.queryByRole("button", { name: i18n.t("tasks.retry") });
const triggerButton = () => screen.queryByRole("button", { name: i18n.t("tasks.triggerBackup") });
const resumeButton = () => screen.queryByRole("button", { name: i18n.t("tasks.resume") });

async function runFromMenu() {
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: i18n.t("tasks.moreActionsAriaLabel", { name: "pgdb" }) }));
  await user.click(await screen.findByRole("menuitem", { name: i18n.t("tasks.runCurrentConfiguration") }));
}

describe("TaskActionsMenu database repair", () => {
  it("replaces retry and trigger with the repair for a target that cannot work", async () => {
    const handlers = renderMenu(preview({}));
    expect(retryButton()).not.toBeInTheDocument();
    expect(triggerButton()).not.toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole("button", { name: actionName("repair") }));
    expect(handlers.onOpenDatabaseRepair).toHaveBeenCalledTimes(1);
    expect(handlers.onRetry).not.toHaveBeenCalled();
  });

  it.each<[string, DatabaseRepairLookup | undefined]>([
    ["the repair does not apply", preview({ state: "not_applicable", reason: "", canRepair: false })],
    ["the check failed", "error"],
    ["the task was not asked about", undefined],
  ])("keeps retry when %s", (_name, lookup) => {
    renderMenu(lookup);
    expect(retryButton()).toBeEnabled();
  });

  it("does not offer retry before the server has answered", () => {
    renderMenu("loading");
    expect(retryButton()).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: i18n.t("databaseRepair.action.checking") })).toBeDisabled();
  });

  it.each<[DatabaseRepairPreview["reason"], Partial<TaskRecord>]>([
    ["evidence_missing", {}],
    ["evidence_conflict", { enabled: false }],
    ["copy_unavailable", { enabled: false, status: "pending" }],
    ["config_changed", { status: "success" }],
  ])("offers only the reason, no run or resume, for a target known not to work: %s", (reason, overrides) => {
    renderMenu(preview({ state: "blocked", reason, canRepair: false }), { task: { ...failedTask, ...overrides } });
    expect(screen.getByRole("button", { name: actionName("reason") })).toBeEnabled();
    expect(retryButton()).not.toBeInTheDocument();
    expect(triggerButton()).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: i18n.t("tasks.resume") })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: i18n.t("tasks.moreActionsAriaLabel", { name: "pgdb" }) })).toBeEnabled();
  });

  it("still lets a running task be stopped while its check is blocked", () => {
    renderMenu(preview({ state: "blocked", reason: "busy", canRepair: false }), { task: { ...failedTask, status: "running" } });
    expect(screen.getByRole("button", { name: i18n.t("tasks.stop") })).toBeEnabled();
  });

  it("returns to the normal actions once the new target is ready, whatever the old failure was", () => {
    const task = { ...failedTask, lastError: "backup asset operation forbidden: legacy_fallback_blocked" };
    renderMenu(preview({ state: "ready", reason: "", canRepair: false }), { task });
    expect(retryButton()).toBeEnabled();
    expect(screen.queryByRole("button", { name: actionName("reason") })).not.toBeInTheDocument();
  });

  it("puts the reason first when blocked but still allows an explicit run", async () => {
    const handlers = renderMenu(preview({ state: "blocked", reason: "manual_review", canRepair: false }));
    expect(screen.getByRole("button", { name: actionName("reason") })).toBeEnabled();
    expect(retryButton()).not.toBeInTheDocument();
    expect(triggerButton()).not.toBeInTheDocument();
    await runFromMenu();
    expect(handlers.onTrigger).toHaveBeenCalledWith(2);
  });

  it("keeps the normal actions of a succeeding task when its check is blocked", () => {
    renderMenu(preview({ state: "blocked", reason: "manual_review", canRepair: false }), { task: { ...failedTask, status: "success" } });
    expect(triggerButton()).toBeEnabled();
    expect(screen.queryByRole("button", { name: actionName("reason") })).not.toBeInTheDocument();
  });

  it("never routes a past protection refusal to an inapplicable database repair", async () => {
    const handlers = renderMenu(preview({ state: "not_applicable", reason: "", canRepair: false }), {
      task: { ...failedTask, lastError: "backup asset operation forbidden: legacy_fallback_blocked" },
    });
    expect(screen.queryByRole("button", { name: actionName("reason") })).not.toBeInTheDocument();
    expect(retryButton()).toBeEnabled();
    await runFromMenu();
    expect(handlers.onTrigger).toHaveBeenCalledWith(2);
  });

  it("offers preparation before the first run and ahead of resuming a paused task", () => {
    renderMenu(preview({ reason: "unlinked_target" }), { task: { ...failedTask, status: "pending", enabled: false } });
    expect(screen.getByRole("button", { name: actionName("prepare") })).toBeEnabled();
    expect(screen.queryByRole("button", { name: i18n.t("tasks.resume") })).not.toBeInTheDocument();
  });

  it.each(["operator", "viewer"] as const)("shows %s the reason, not a repair they cannot confirm", (role) => {
    renderMenu(preview({}), { role });
    expect(screen.getByRole("button", { name: actionName("reason") })).toBeEnabled();
    expect(screen.queryByRole("button", { name: actionName("repair") })).not.toBeInTheDocument();
  });
});

const repaired = (lastFinishedRelation: "before_repair" | "after_repair" | "unknown"): Partial<TaskRecord> => ({
  databaseRepair: { state: "ready", lastFinishedRelation },
  lastError: "backup asset operation forbidden: legacy_fallback_blocked",
});

describe("TaskActionsMenu next step", () => {
  it("keeps the protected retry prominent and an ordinary run in the menu", async () => {
    const handlers = renderMenu(undefined);
    expect(retryButton()).toBeEnabled();
    expect(triggerButton()).not.toBeInTheDocument();
    await runFromMenu();
    expect(handlers.onTrigger).toHaveBeenCalledWith(2);
    expect(handlers.onRetry).not.toHaveBeenCalled();
  });

  it("asks for a new backup, not a retry, when the only failure predates the repair", async () => {
    const handlers = renderMenu(preview({ state: "ready", reason: "", canRepair: false }), {
      task: { ...failedTask, ...repaired("before_repair") },
    });
    expect(retryButton()).not.toBeInTheDocument();
    await userEvent.setup().click(triggerButton()!);
    expect(handlers.onTrigger).toHaveBeenCalledWith(2);
  });

  it("offers only enabling for a repaired task that is still paused", () => {
    renderMenu(preview({ state: "ready", reason: "", canRepair: false }), {
      task: { ...failedTask, ...repaired("before_repair"), enabled: false },
    });
    expect(resumeButton()).toBeEnabled();
    expect(triggerButton()).not.toBeInTheDocument();
    expect(retryButton()).not.toBeInTheDocument();
  });

  it("returns to retry when a run after the repair failed", () => {
    renderMenu(preview({ state: "ready", reason: "", canRepair: false }), { task: { ...failedTask, ...repaired("after_repair") } });
    expect(retryButton()).toBeEnabled();
  });

  it("continues an unfinished repair before its preview has loaded", () => {
    renderMenu(undefined, {
      task: { ...failedTask, enabled: false, databaseRepair: { state: "connecting", lastFinishedRelation: "unknown" } },
    });
    expect(screen.getByRole("button", {
      name: i18n.t("databaseRepair.action.ariaLabel", { action: i18n.t("tasks.continueRepair"), name: "pgdb" }),
    })).toBeEnabled();
    expect(resumeButton()).not.toBeInTheDocument();
  });

  it("links to a disabled policy instead of enabling a task that still could not run", () => {
    renderMenu(undefined, { task: { ...failedTask, enabled: false, policyEnabled: false }, role: "viewer" });
    expect(screen.getByRole("link", { name: i18n.t("tasks.viewPolicyAriaLabel", { name: "pgdb" }) }))
      .toHaveAttribute("href", "/app/policies?policyId=5&returnTask=2");
    expect(resumeButton()).not.toBeInTheDocument();
  });

  it("promotes View logs and demotes Retry on ordinary failed tasks across card and row layouts", () => {
    const { unmount } = render(
      <MemoryRouter>
        <TaskActionsMenu
          layout="card"
          task={failedTask}
          canWriteTasks
          canTriggerTasks
          canConnectTaskPreview={false}
          canBrowseBackupData
          canManageRsyncVersioning={false}
          canManageRcloneVersioning={false}
          databaseRepair={undefined}
          canManageDatabaseRepair
          onOpenDatabaseRepair={vi.fn()}
          onOpenHistory={vi.fn()}
          onTrigger={vi.fn()}
          onCancel={vi.fn()}
          onRetry={vi.fn()}
          onResume={vi.fn()}
          onEdit={vi.fn()}
          onPause={vi.fn()}
          onConnectTaskPreview={vi.fn()}
          onManageRsyncVersioning={vi.fn()}
          onManageRcloneVersioning={vi.fn()}
          onDelete={vi.fn()}
        />
      </MemoryRouter>,
    );
    const logsLink = screen.getByRole("link", { name: "查看日志：pgdb (#2)" });
    expect(logsLink).toHaveAttribute("href", "/app/logs?task=2");
    expect(logsLink.className).toContain("bg-primary");
    expect(logsLink.className).toContain("px-2.5");
    expect(logsLink.className).toContain("gap-1.5");
    const retry = retryButton()!;
    expect(retry).toBeEnabled();
    expect(retry.className).toContain("border");
    expect(retry.className).not.toContain("bg-primary");
    expect(retry.className).toContain("px-2.5");
    expect(retry.className).toContain("gap-1.5");
    // Card groups primary actions separately from icon utilities so 320px English wraps at most into 2 balanced rows.
    const primaryGroup = logsLink.parentElement!;
    expect(primaryGroup).toContainElement(retry);
    const utilityGroup = screen.getByRole("button", { name: "查看 pgdb (#2) 执行历史" }).parentElement!;
    expect(utilityGroup).not.toBe(primaryGroup);
    expect(utilityGroup).toContainElement(screen.getByRole("button", { name: "任务 pgdb 更多操作" }));
    expect(utilityGroup.className).toContain("ml-auto");
    unmount();

    renderMenu(undefined, { layout: "row" });
    const rowLogsLink = screen.getByRole("link", { name: "查看日志：pgdb (#2)" });
    expect(rowLogsLink).toHaveAttribute("href", "/app/logs?task=2");
    expect(rowLogsLink.className).toContain("bg-primary");
    expect(retryButton()!.className).toContain("border");
  });

  it("keeps View logs prominent and readable for viewer on ordinary failed tasks without Retry", () => {
    renderMenu(undefined, { role: "viewer", layout: "row" });
    const logsLink = screen.getByRole("link", { name: "查看日志：pgdb (#2)" });
    expect(logsLink).toHaveAttribute("href", "/app/logs?task=2");
    expect(logsLink.className).toContain("bg-primary");
    expect(retryButton()).not.toBeInTheDocument();
  });

  it("does not demote repair or linked write-refusal priority to emphasize logs", () => {
    const { rerender } = render(
      <MemoryRouter>
        <TaskActionsMenu
          layout="card"
          task={{
            ...failedTask,
            lastError: "legacy_fallback_blocked",
            rsyncPublication: {
              mode: "legacy_mutable",
              state: "legacy",
              reasonCode: "legacy",
              capabilityRevision: 1,
              taskRevision: "1",
              seedFullCopyRequired: false,
              previewRecoveryPointId: "rp-1",
            },
          }}
          canWriteTasks
          canTriggerTasks
          canConnectTaskPreview={false}
          canBrowseBackupData
          canManageRsyncVersioning={false}
          canManageRcloneVersioning={false}
          databaseRepair={undefined}
          canManageDatabaseRepair
          onOpenDatabaseRepair={vi.fn()}
          onOpenHistory={vi.fn()}
          onTrigger={vi.fn()}
          onCancel={vi.fn()}
          onRetry={vi.fn()}
          onResume={vi.fn()}
          onEdit={vi.fn()}
          onPause={vi.fn()}
          onConnectTaskPreview={vi.fn()}
          onManageRsyncVersioning={vi.fn()}
          onManageRcloneVersioning={vi.fn()}
          onDelete={vi.fn()}
        />
      </MemoryRouter>,
    );
    expect(screen.getByRole("link", { name: "查看 pgdb (#2) 日志" })).toBeInTheDocument();
    expect(retryButton()!.className).toContain("bg-primary");

    rerender(
      <MemoryRouter>
        <TaskActionsMenu
          layout="card"
          task={failedTask}
          canWriteTasks
          canTriggerTasks
          canConnectTaskPreview={false}
          canBrowseBackupData
          canManageRsyncVersioning={false}
          canManageRcloneVersioning={false}
          databaseRepair={preview({})}
          canManageDatabaseRepair
          onOpenDatabaseRepair={vi.fn()}
          onOpenHistory={vi.fn()}
          onTrigger={vi.fn()}
          onCancel={vi.fn()}
          onRetry={vi.fn()}
          onResume={vi.fn()}
          onEdit={vi.fn()}
          onPause={vi.fn()}
          onConnectTaskPreview={vi.fn()}
          onManageRsyncVersioning={vi.fn()}
          onManageRcloneVersioning={vi.fn()}
          onDelete={vi.fn()}
        />
      </MemoryRouter>,
    );
    expect(screen.getByRole("link", { name: "查看 pgdb (#2) 日志" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: actionName("repair") }).className).toContain("bg-primary");
  });
});

describe("followersByTask", () => {
  it("lists enabled transitive A→B→C chains, excludes paused/archived links, and guards cycles", () => {
    const followers = followersByTask([
      { ...failedTask, id: 1, name: "A", enabled: true, dependsOnTaskId: null },
      { ...failedTask, id: 2, name: "B", enabled: true, dependsOnTaskId: 1 },
      { ...failedTask, id: 3, name: "C", enabled: true, dependsOnTaskId: 2 },
      { ...failedTask, id: 4, name: "Paused", enabled: false, dependsOnTaskId: 1 },
      { ...failedTask, id: 5, name: "BehindPaused", enabled: true, dependsOnTaskId: 4 },
      { ...failedTask, id: 6, name: "Archived", archived: true, dependsOnTaskId: 1 },
      { ...failedTask, id: 10, name: "LoopA", enabled: true, dependsOnTaskId: 11 },
      { ...failedTask, id: 11, name: "LoopB", enabled: true, dependsOnTaskId: 10 },
    ]);
    expect(followers.get(1)).toEqual(["B (#2)", "C (#3)"]);
    expect(followers.get(2)).toEqual(["C (#3)"]);
    expect(followers.get(4)).toEqual(["BehindPaused (#5)"]);
    expect(followers.get(10)).toEqual(["LoopB (#11)"]);
    expect(followers.get(11)).toEqual(["LoopA (#10)"]);
  });
});

describe("describeRunScope", () => {
  const source = { kind: "files" as const, path: "/srv", excludes: [] };
  it.each<[string, Partial<TaskRecord>, string]>([
    ["composed sources", {
      executorType: "composed",
      backupSources: { version: 1, sources: [{ ...source, id: "a", output: "a" }, { ...source, id: "b", output: "b" }] },
    }, i18n.t("tasks.runScope.composed", { total: 2 })],
    ["a command", { executorType: "command" }, i18n.t("tasks.runScope.command")],
    ["nothing it cannot tell", { executorType: "composed", backupSources: null }, ""],
  ])("adds %s", (_name, overrides, detail) => {
    expect(describeRunScope(i18n.t, { ...failedTask, ...overrides }))
      .toBe([i18n.t("tasks.runScope.whole", { node: "node" }), detail].filter(Boolean).join(" "));
  });
});

describe("taskRunBlock", () => {
  it.each<[string, Partial<TaskRecord>, DatabaseRepairLookup | undefined, TaskRunBlock | null]>([
    ["an active run on a paused task", { enabled: false, hasActiveRun: true }, undefined, "active"],
    ["a queued-only occurrence on a paused task", { enabled: false, hasActiveRun: false, hasQueuedExecution: true }, undefined, "active"],
    ["a queued-only occurrence on a failed task", { status: "failed", hasActiveRun: false, hasQueuedExecution: true }, undefined, "active"],
    ["an idle pending task without queued execution", { status: "pending", hasActiveRun: false, hasQueuedExecution: false }, undefined, null],
    ["a paused task", { enabled: false }, undefined, "paused"],
    ["a disabled policy on a paused task", { enabled: false, policyEnabled: false }, undefined, "policy_disabled"],
    ["an unknown policy state", { policyEnabled: undefined }, undefined, null],
    ["a chained task", { dependsOnTaskId: 1 }, undefined, "upstream"],
    ["an unfinished repair without a preview", { databaseRepair: { state: "reserved", lastFinishedRelation: "unknown" } }, "error", "repair"],
    ["a newer ready preview", { databaseRepair: { state: "connecting", lastFinishedRelation: "unknown" } }, preview({ state: "ready" }), null],
    ["custom hooks awaiting manual review", {}, preview({ state: "blocked", reason: "manual_review" }), null],
    ["a failed check", {}, "error", null],
  ])("decides whether %s can run", (_name, overrides, repair, expected) => {
    expect(taskRunBlock({ ...failedTask, ...overrides }, repair)).toBe(expected);
  });

  it("offers stop rather than retry or trigger only when queued or active", () => {
    expect(resolveTaskPrimaryAction({ ...failedTask, hasActiveRun: false, hasQueuedExecution: true })).toBe("stop");
    expect(resolveTaskPrimaryAction({ ...failedTask, enabled: false, policyEnabled: false, hasActiveRun: false, hasQueuedExecution: true })).toBe("stop");
    expect(resolveTaskPrimaryAction({ ...failedTask, status: "pending", hasActiveRun: false, hasQueuedExecution: false })).toBe("trigger");
    expect(resolveTaskPrimaryAction({ ...failedTask, status: "pending", hasActiveRun: false })).toBe("trigger");
  });
});
