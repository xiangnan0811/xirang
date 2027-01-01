import { describe, expect, it } from "vitest";

import {
  RECOVERY_BATCH_STATE_KEY,
  batchRowNodeIds,
  batchRowPlanBinding,
  canEditBatchRowSplit,
  collectBlockedNodeIds,
  createBatchRow,
  followupActionsForRow,
  isRowDeliverySucceeded,
  isRowFollowupEligible,
  isRowOutcomeUnknown,
  orderBatchRowsForExecution,
  readRecoveryBatchTaskIds,
  rowIntersectsNodes,
} from "./recovery-batch-model";

describe("readRecoveryBatchTaskIds", () => {
  it("deduplicates positive safe integers and caps at 50", () => {
    expect(readRecoveryBatchTaskIds({ [RECOVERY_BATCH_STATE_KEY]: [3, 1, 3, 0, -2, "4", 2] })).toEqual([3, 1, 2]);
    const many = Array.from({ length: 60 }, (_, i) => i + 1);
    expect(readRecoveryBatchTaskIds({ [RECOVERY_BATCH_STATE_KEY]: many })).toHaveLength(50);
    expect(readRecoveryBatchTaskIds(null)).toEqual([]);
    expect(readRecoveryBatchTaskIds({})).toEqual([]);
  });
});

describe("orderBatchRowsForExecution", () => {
  it("places selected upstream dependencies before dependents", () => {
    const child = createBatchRow({ id: 2, name: "app", nodeId: 1, nodeName: "n1", dependsOnTaskId: 1 }, null);
    const parent = createBatchRow({ id: 1, name: "db", nodeId: 1, nodeName: "n1" }, null);
    const other = createBatchRow({ id: 3, name: "cache", nodeId: 2, nodeName: "n2" }, null);

    const result = orderBatchRowsForExecution([child, other, parent]);
    expect(result.status).toBe("ok");
    if (result.status === "ok") {
      expect(result.ordered.map((r) => r.taskId)).toEqual([1, 2, 3]);
    }
  });

  it("blocks dependency cycles without falling back to original order", () => {
    const a = createBatchRow({ id: 1, name: "a", nodeId: 1, nodeName: "n1", dependsOnTaskId: 2 }, null);
    const b = createBatchRow({ id: 2, name: "b", nodeId: 1, nodeName: "n1", dependsOnTaskId: 1 }, null);

    const result = orderBatchRowsForExecution([a, b]);
    expect(result).toEqual({ status: "cycle", taskIds: [1, 2] });
  });
});

describe("createBatchRow legacy cluster defaults", () => {
  it("defaults launchKind to idle and legacyClusterImport to false (files only)", () => {
    const row = createBatchRow({ id: 7, name: "pg-legacy", nodeId: 1, nodeName: "n1" }, null);
    expect(row.launchKind).toBe("idle");
    expect(row.legacyClusterImport).toBe(false);
    expect(row.startAfterRestore).toBe(false);
    expect(row.finish).toBe("files");
    expect(row.databaseScope).toBeNull();
  });
});

describe("isRowFollowupEligible", () => {
  it("requires accepted + jobId + phase=succeeded + filesPublished + finishedAt + taskRevision", () => {
    const base = {
      execStatus: "accepted" as const,
      jobId: "1".repeat(32),
      deliveryPhase: "succeeded" as const,
      deliveryPublished: true,
      deliveryFinishedAt: 1_700_000_000_000,
      taskRevision: "rev-1",
    };
    expect(isRowFollowupEligible(base)).toBe(true);
    expect(isRowFollowupEligible({ ...base, deliveryPhase: "published" })).toBe(false);
    expect(isRowFollowupEligible({ ...base, deliveryPublished: false })).toBe(false);
    expect(isRowFollowupEligible({ ...base, deliveryFinishedAt: null })).toBe(false);
    expect(isRowFollowupEligible({ ...base, taskRevision: "" })).toBe(false);
    expect(isRowFollowupEligible({ ...base, execStatus: "unknown" })).toBe(false);
  });

  it("requires confirmed Y delivery, import, connection verification, and no mismatch for dual-target rows", () => {
    const splitBase = {
      execStatus: "accepted" as const,
      jobId: "1".repeat(32),
      deliveryPhase: "succeeded" as const,
      deliveryPublished: true,
      deliveryFinishedAt: 1_700_000_000_000,
      taskRevision: "rev-1",
      databaseTarget: { targetNodeId: 9, absoluteDestination: "/srv/db" },
      deliveryDatabasePhase: "succeeded" as const,
      deliveryDatabasePublished: true,
      deliveryDatabaseConnectionVerified: true,
      deliveryDatabaseMismatch: false,
      deliveryFidelityLimited: false,
    };
    expect(isRowFollowupEligible(splitBase)).toBe(true);
    expect(isRowFollowupEligible({ ...splitBase, deliveryFidelityLimited: true })).toBe(false);
    expect(isRowFollowupEligible({ ...splitBase, deliveryFidelityLimited: null })).toBe(false);
    expect(isRowFollowupEligible({ ...splitBase, deliveryFidelityLimited: undefined })).toBe(false);
    expect(isRowFollowupEligible({ ...splitBase, deliveryDatabasePhase: "published" })).toBe(false);
    expect(isRowFollowupEligible({ ...splitBase, deliveryDatabasePublished: false })).toBe(false);
    expect(isRowFollowupEligible({ ...splitBase, deliveryDatabaseConnectionVerified: false })).toBe(false);
    expect(isRowFollowupEligible({ ...splitBase, deliveryDatabaseMismatch: true })).toBe(false);
  });
});

describe("dual-target helpers and X/Y overlap blocking", () => {
  const composedPoint = {
    repositoryId: "repo-1",
    recoveryPointId: "a".repeat(32),
    catalogGenerationId: "gen-1",
    label: "point-1",
    capturedAt: null,
    producingNodeId: 1,
    producingNodeName: "src-1",
    composedSource: true as const,
  };

  it("computes deduplicated node IDs across X and Y", () => {
    expect(batchRowNodeIds({ targetNodeId: 8, databaseTarget: { targetNodeId: 9, absoluteDestination: "/srv/db" } })).toEqual([8, 9]);
    expect(batchRowNodeIds({ targetNodeId: 8, databaseTarget: { targetNodeId: 8, absoluteDestination: "/srv/db" } })).toEqual([8]);
    expect(batchRowNodeIds({ targetNodeId: 8, databaseTarget: { targetNodeId: 0, absoluteDestination: "" } })).toEqual([8]);
    expect(batchRowNodeIds({ targetNodeId: null })).toEqual([]);
  });

  it("gates split editing to whole composed points with X selected and excludes legacy cluster or unsupported", () => {
    expect(canEditBatchRowSplit({ selectedPoint: composedPoint, targetNodeId: 8, launchKind: "idle" })).toBe(true);
    expect(canEditBatchRowSplit({ selectedPoint: composedPoint, targetNodeId: 8, launchKind: "docker_compose" })).toBe(true);
    expect(canEditBatchRowSplit({ selectedPoint: composedPoint, targetNodeId: 8, launchKind: "postgres_cluster" })).toBe(false);
    expect(canEditBatchRowSplit({ selectedPoint: composedPoint, targetNodeId: 8, launchKind: "unsupported" })).toBe(false);
    expect(canEditBatchRowSplit({ selectedPoint: { ...composedPoint, composedSource: undefined }, targetNodeId: 8, launchKind: "idle" })).toBe(false);
    expect(canEditBatchRowSplit({ selectedPoint: composedPoint, targetNodeId: null, launchKind: "idle" })).toBe(false);
    expect(canEditBatchRowSplit({
      selectedPoint: null,
      targetNodeId: null,
      launchKind: "error",
      databaseTarget: { targetNodeId: 9, absoluteDestination: "/srv/db" },
    })).toBe(true);
  });

  it("disables follow-up create for dual-target rows only", () => {
    expect(followupActionsForRow({})).toEqual(["restore_only", "create", "migrate"]);
    expect(followupActionsForRow({ databaseTarget: { targetNodeId: 9, absoluteDestination: "/srv/db" } })).toEqual(["restore_only", "migrate"]);
  });

  it("includes Y target in plan binding without changing single-machine bindings", () => {
    const base = {
      selectedPoint: composedPoint,
      targetNodeId: 8,
      byPath: true,
      targetRootId: "",
      absoluteDestination: "/srv/app",
    };
    const single = batchRowPlanBinding(base);
    const splitA = batchRowPlanBinding({ ...base, databaseTarget: { targetNodeId: 9, absoluteDestination: "/srv/db-a" } });
    const splitB = batchRowPlanBinding({ ...base, databaseTarget: { targetNodeId: 9, absoluteDestination: "/srv/db-b" } });
    const splitC = batchRowPlanBinding({ ...base, databaseTarget: { targetNodeId: 10, absoluteDestination: "/srv/db-a" } });
    expect(single).not.toBeNull();
    expect(splitA).not.toBe(single);
    expect(splitB).not.toBe(splitA);
    expect(splitC).not.toBe(splitA);
  });

  it("fences both X and Y nodes when either role is unknown, unconfirmed, or drifted", () => {
    const splitBase = {
      ...createBatchRow({ id: 1, name: "A", nodeId: 1, nodeName: "src-A" }, composedPoint),
      targetNodeId: 8,
      databaseTarget: { targetNodeId: 9, absoluteDestination: "/srv/db" },
      execStatus: "accepted" as const,
      deliveryPhase: "succeeded" as const,
      deliveryDatabasePhase: "succeeded" as const,
      deliveryDatabasePublished: true,
      deliveryDatabaseConnectionVerified: true,
      deliveryDatabaseMismatch: false,
    };

    expect(isRowDeliverySucceeded(splitBase)).toBe(true);
    expect(isRowOutcomeUnknown(splitBase)).toBe(false);
    expect([...collectBlockedNodeIds([splitBase])]).toEqual([]);

    for (const bad of [
      { ...splitBase, execStatus: "unknown" as const },
      { ...splitBase, deliveryPhase: "unknown" as const },
      { ...splitBase, deliveryDatabasePhase: "unknown" as const },
      { ...splitBase, deliveryDatabaseMismatch: true },
      { ...splitBase, deliveryDatabasePublished: false },
      { ...splitBase, deliveryDatabaseConnectionVerified: false },
    ]) {
      expect(isRowDeliverySucceeded(bad)).toBe(false);
      expect(isRowOutcomeUnknown(bad)).toBe(true);
      const blocked = collectBlockedNodeIds([bad]);
      expect([...blocked].sort((a, b) => a - b)).toEqual([8, 9]);
      expect(rowIntersectsNodes({ targetNodeId: 9 }, blocked)).toBe(true);
      expect(rowIntersectsNodes({ targetNodeId: 10, databaseTarget: { targetNodeId: 8, absoluteDestination: "/srv/db2" } }, blocked)).toBe(true);
      expect(rowIntersectsNodes({ targetNodeId: 10, databaseTarget: { targetNodeId: 11, absoluteDestination: "/srv/db3" } }, blocked)).toBe(false);
    }

    const failedSingle = {
      ...createBatchRow({ id: 2, name: "B", nodeId: 2, nodeName: "src-B" }, composedPoint),
      targetNodeId: 12,
      execStatus: "accepted" as const,
      deliveryPhase: "failed" as const,
    };
    expect(isRowOutcomeUnknown(failedSingle)).toBe(false);
    expect([...collectBlockedNodeIds([failedSingle])]).toEqual([]);
  });
});
