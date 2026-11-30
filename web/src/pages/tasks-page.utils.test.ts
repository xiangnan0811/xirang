import { describe, expect, it } from "vitest";
import type { TaskRecord } from "@/types/domain";
import { getTaskStatusMeta } from "@/lib/status";
import { getVisibleChainTasks, orderTasksWithDependencyChains, taskExecutorLabelKey } from "./tasks-page.utils";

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

  it("labels skipped and unknown executors explicitly", () => {
    expect(getTaskStatusMeta("skipped").label).not.toBe(getTaskStatusMeta("pending").label);
    expect(taskExecutorLabelKey(undefined)).toBe("tasks.executor.unknown");
  });
});
