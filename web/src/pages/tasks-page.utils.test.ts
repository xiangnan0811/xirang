import { describe, expect, it } from "vitest";
import type { TaskRecord } from "@/types/domain";
import { getTaskStatusMeta } from "@/lib/status";
import {
  computeTaskStats,
  currentTaskStatus,
  distinctVerifyStatus,
  getVisibleChainTasks,
  hasCurrentTaskError,
  isTaskActivelyRunning,
  matchesTaskStatusFilter,
  orderTasksWithDependencyChains,
  sortTasks,
  taskActivity,
  taskExecutorLabelKey,
  type TaskStatusFilter,
} from "./tasks-page.utils";

function task(id: number, dependsOnTaskId?: number): TaskRecord {
  return { id, dependsOnTaskId, name: String(id), policyName: String(id), nodeId: 1, nodeName: "node", status: "pending", progress: 0, startedAt: "-", speedMbps: 0, enabled: true };
}

describe("task inventory utilities", () => {
  it("orders and folds a deep dependency chain without recursive traversal", () => {
    const chain = Array.from({ length: 12000 }, (_, index) => task(index + 1, index ? index : undefined));
    const ordered = orderTasksWithDependencyChains([...chain].reverse());
    expect(ordered.map((item) => item.id)).toEqual(chain.map((item) => item.id));
    expect(getVisibleChainTasks(ordered, new Set([6000])).map((item) => item.id)).toEqual(chain.slice(0, 6000).map((item) => item.id));
  });

  it("folds cycles without hiding the collapsed node itself", () => {
    const cycle = [task(1, 2), task(2, 1), task(3, 2)];
    expect(orderTasksWithDependencyChains(cycle)).toHaveLength(3);
    expect(getVisibleChainTasks(cycle, new Set([1])).map((item) => item.id)).toEqual([1]);
    expect(getVisibleChainTasks(cycle, new Set([1, 2]))).toEqual([]);
  });

  it("never shows an earlier pass beside an attempt that did not complete", () => {
    for (const status of ["failed", "retrying", "canceled"] as const) {
      expect(distinctVerifyStatus({ status, verifyStatus: "passed" })).toBeNull();
      expect(distinctVerifyStatus({ status, verifyStatus: "failed" })).toBe("failed");
    }
    expect(distinctVerifyStatus({ status: "success", verifyStatus: "passed" })).toBe("passed");
    expect(distinctVerifyStatus({ status: "success", verifyStatus: "none" })).toBeNull();
    expect(distinctVerifyStatus({ status: "warning", verifyStatus: "warning" })).toBeNull();
  });

  it("drops a verification result that checked the target a repair replaced", () => {
    const databaseRepair = { state: "ready" as const, lastFinishedRelation: "before_repair" as const };
    expect(distinctVerifyStatus({ status: "success", verifyStatus: "passed", databaseRepair })).toBeNull();
    expect(distinctVerifyStatus({
      status: "success", verifyStatus: "passed", databaseRepair: { ...databaseRepair, lastFinishedRelation: "after_repair" },
    })).toBe("passed");
  });

  it("counts, filters and sorts a pre-repair failure as history and keeps every other failure current", () => {
    const failed = (id: number, overrides: Partial<TaskRecord>): TaskRecord => ({ ...task(id), status: "failed", ...overrides });
    const ready = (lastFinishedRelation: "before_repair" | "after_repair" | "unknown") => ({ state: "ready" as const, lastFinishedRelation });
    const tasks = [
      failed(1, { databaseRepair: ready("before_repair") }),
      failed(2, { databaseRepair: ready("before_repair"), enabled: false }),
      failed(3, { databaseRepair: ready("after_repair") }),
      failed(4, { databaseRepair: ready("unknown") }),
      { ...task(5), status: "success" as const, enabled: false, databaseRepair: { state: "connecting" as const, lastFinishedRelation: "unknown" as const } },
    ];
    const ids = (filter: TaskStatusFilter) =>
      tasks.filter((item) => matchesTaskStatusFilter(item, filter)).map((item) => item.id);

    expect(computeTaskStats(tasks)).toEqual({ pending: 1, running: 0, success: 0, attention: 3, paused: 2 });
    expect(ids("attention")).toEqual([3, 4, 5]);
    expect(ids("failed")).toEqual([3, 4]);
    expect(ids("pending")).toEqual([1]);
    expect(ids("paused")).toEqual([2, 5]);
    expect(sortTasks(tasks, "attention_recent").map((item) => item.id)).toEqual([5, 4, 3, 2, 1]);
  });

  it.each<[NonNullable<TaskRecord["activeRunStatus"]>, TaskStatusFilter[]]>([
    ["pending", ["all", "active"]],
    ["running", ["all", "active", "running"]],
    ["retrying", ["all", "active", "retrying"]],
  ])("counts and filters a %s run instead of the failure the task still records", (activeRunStatus, expected) => {
    const active: TaskRecord = {
      ...task(1), status: "failed", lastError: "old", hasActiveRun: true, activeRunStatus,
      databaseRepair: { state: "ready", lastFinishedRelation: "unknown" },
    };
    const filters: TaskStatusFilter[] = ["all", "attention", "active", "paused", "pending", "running", "retrying", "failed", "success"];
    expect(computeTaskStats([active])).toEqual({ pending: 0, running: 1, success: 0, attention: 0, paused: 0 });
    expect(filters.filter((filter) => matchesTaskStatusFilter(active, filter))).toEqual(expected);
    expect(hasCurrentTaskError(active)).toBe(false);
    // A current failure stays ahead of it, and the recorded one returns if the run ends without replacing it.
    expect(sortTasks([active, { ...task(2), status: "failed" }], "attention_recent").map((item) => item.id)).toEqual([2, 1]);
    expect(computeTaskStats([{ ...active, hasActiveRun: false, activeRunStatus: undefined }])).toMatchObject({ running: 0, attention: 1 });
  });

  it("counts and filters queued-only occurrences without inferring old pending and preserves active precedence", () => {
    const filters: TaskStatusFilter[] = ["all", "attention", "active", "paused", "pending", "running", "retrying", "failed", "success"];
    const queuedFailed: TaskRecord = { ...task(1), status: "failed", lastError: "old", hasActiveRun: false, hasQueuedExecution: true };
    const queuedSuccess: TaskRecord = { ...task(2), status: "success", hasQueuedExecution: true };
    const queuedIdlePending: TaskRecord = { ...task(3), status: "pending", hasActiveRun: false, hasQueuedExecution: true };
    for (const item of [queuedFailed, queuedSuccess, queuedIdlePending]) {
      expect(isTaskActivelyRunning(item)).toBe(true);
      expect(taskActivity(item)).toBe("queued");
      expect(currentTaskStatus(item)).toBe("pending");
      expect(hasCurrentTaskError(item)).toBe(false);
      expect(computeTaskStats([item])).toEqual({ pending: 0, running: 1, success: 0, attention: 0, paused: 0 });
      expect(filters.filter((filter) => matchesTaskStatusFilter(item, filter))).toEqual(["all", "active"]);
    }

    for (const flag of [undefined, false] as const) {
      const idlePending: TaskRecord = { ...task(4), status: "pending", hasActiveRun: false, hasQueuedExecution: flag };
      expect(isTaskActivelyRunning(idlePending)).toBe(false);
      expect(taskActivity(idlePending)).toBeNull();
      expect(computeTaskStats([idlePending])).toEqual({ pending: 1, running: 0, success: 0, attention: 0, paused: 0 });
      expect(filters.filter((filter) => matchesTaskStatusFilter(idlePending, filter))).toEqual(["all", "pending"]);
    }

    const mixedRunning: TaskRecord = { ...task(5), status: "failed", hasActiveRun: true, activeRunStatus: "running", hasQueuedExecution: true };
    expect(taskActivity(mixedRunning)).toBe("running");
    expect(filters.filter((filter) => matchesTaskStatusFilter(mixedRunning, filter))).toEqual(["all", "active", "running"]);

    const mixedRetrying: TaskRecord = { ...task(6), status: "failed", hasActiveRun: true, activeRunStatus: "retrying", hasQueuedExecution: true };
    expect(taskActivity(mixedRetrying)).toBe("retrying");
    expect(filters.filter((filter) => matchesTaskStatusFilter(mixedRetrying, filter))).toEqual(["all", "active", "retrying"]);

    const mixedPending: TaskRecord = { ...task(7), status: "failed", hasActiveRun: true, activeRunStatus: "pending", hasQueuedExecution: true };
    expect(taskActivity(mixedPending)).toBe("queued");
    expect(filters.filter((filter) => matchesTaskStatusFilter(mixedPending, filter))).toEqual(["all", "active"]);
  });

  it("treats a disabled policy as paused only when the server says so", () => {
    const tasks = [{ ...task(1), policyEnabled: false }, { ...task(2), policyEnabled: undefined }];
    expect(computeTaskStats(tasks)).toMatchObject({ pending: 1, paused: 1 });
  });

  it("labels skipped and unknown executors explicitly", () => {
    expect(getTaskStatusMeta("skipped").label).not.toBe(getTaskStatusMeta("pending").label);
    expect(taskExecutorLabelKey(undefined)).toBe("tasks.executor.unknown");
  });
});
