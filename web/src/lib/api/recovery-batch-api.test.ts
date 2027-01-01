import { describe, expect, it, vi } from "vitest";

import { ApiError } from "./core";
import {
  RECOVERY_BATCH_BLOCKING_CODES,
  RECOVERY_BATCH_MAX_ITEMS,
  classifyRecoveryBatchError,
  createRecoveryBatchApi,
  isRecoveryBatchBlockingIssue,
  mapRecoveryBatchPreflight,
  mapRecoveryFollowup,
  type RecoveryBatchPreflightItemInput,
} from "./recovery-batch-api";

const rpId = "1".repeat(32);
const planId = "2".repeat(32);
const preflightId = "3".repeat(32);
const jobId = "4".repeat(32);

function makeItem(overrides: Partial<RecoveryBatchPreflightItemInput> = {}): RecoveryBatchPreflightItemInput {
  return {
    taskId: 1,
    recoveryPointId: rpId,
    planId,
    preflightId,
    destination: "app-restored",
    startAfterRestore: true,
    ...overrides,
  };
}

describe("mapRecoveryBatchPreflight", () => {
  it("maps valid single and multi-item responses with issues and omitted task_id", () => {
    const req = [
      makeItem({ taskId: 1, planId: "a".repeat(32) }),
      makeItem({ taskId: 2, planId: "b".repeat(32) }),
    ];
    const result = mapRecoveryBatchPreflight({
      schema_version: 1,
      items: [
        {
          task_id: 1,
          plan_id: "a".repeat(32),
          target_node_id: 9,
          task_revision: "rev-1",
          blocked: false,
          issues: [{ code: "dependency_selected", task_id: 2 }, { code: "point_time_differs" }],
        },
        {
          task_id: 2,
          plan_id: "b".repeat(32),
          target_node_id: 9,
          task_revision: "rev-2",
          blocked: true,
          issues: [{ code: "path_conflict", task_id: 1 }, { code: "capacity" }],
        },
      ],
    }, req);

    expect(result).toEqual({
      status: "available",
      value: {
        items: [
          {
            taskId: 1,
            planId: "a".repeat(32),
            targetNodeId: 9,
            taskRevision: "rev-1",
            blocked: false,
            issues: [{ code: "dependency_selected", taskId: 2 }, { code: "point_time_differs" }],
          },
          {
            taskId: 2,
            planId: "b".repeat(32),
            targetNodeId: 9,
            taskRevision: "rev-2",
            blocked: true,
            issues: [{ code: "path_conflict", taskId: 1 }, { code: "capacity" }],
          },
        ],
      },
    });
  });

  it("allows target_node_id=0 and empty task_revision only when blocked=true (early unavailable)", () => {
    const req = [makeItem()];
    expect(mapRecoveryBatchPreflight({
      schema_version: 1,
      items: [{
        task_id: 1,
        plan_id: planId,
        target_node_id: 0,
        task_revision: "",
        blocked: true,
        issues: [{ code: "unavailable" }],
      }],
    }, req)).toEqual({
      status: "available",
      value: {
        items: [{
          taskId: 1,
          planId,
          targetNodeId: 0,
          taskRevision: "",
          blocked: true,
          issues: [{ code: "unavailable" }],
        }],
      },
    });

    expect(mapRecoveryBatchPreflight({
      schema_version: 1,
      items: [{
        task_id: 1,
        plan_id: planId,
        target_node_id: 0,
        task_revision: "",
        blocked: false,
        issues: [],
      }],
    }, req)).toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("rejects unknown issue codes, non-array issues, mismatched plans, and extra keys", () => {
    const req = [makeItem()];
    const baseItem = {
      task_id: 1,
      plan_id: planId,
      target_node_id: 9,
      task_revision: "r1",
      blocked: false,
      issues: [],
    };
    expect(mapRecoveryBatchPreflight({ schema_version: 2, items: [baseItem] }, req).status).toBe("unavailable");
    expect(mapRecoveryBatchPreflight({ schema_version: 1, items: [{ ...baseItem, issues: null }] }, req).status).toBe("unavailable");
    expect(mapRecoveryBatchPreflight({ schema_version: 1, items: [{ ...baseItem, issues: [{ code: "made_up" }] }] }, req).status).toBe("unavailable");
    expect(mapRecoveryBatchPreflight({ schema_version: 1, items: [{ ...baseItem, plan_id: "f".repeat(32) }] }, req).status).toBe("unavailable");
    expect(mapRecoveryBatchPreflight({ schema_version: 1, items: [baseItem], extra: true }, req).status).toBe("unavailable");
  });

  it("maps optional database_target_node_id and both database_target_unavailable issue shapes", () => {
    expect(RECOVERY_BATCH_BLOCKING_CODES).toContain("database_target_unavailable");
    expect(isRecoveryBatchBlockingIssue("database_target_unavailable")).toBe(true);

    const req = [
      makeItem({ taskId: 1, planId: "a".repeat(32) }),
      makeItem({ taskId: 2, planId: "b".repeat(32) }),
      makeItem({ taskId: 3, planId: "c".repeat(32) }),
    ];
    const result = mapRecoveryBatchPreflight({
      schema_version: 1,
      items: [
        {
          task_id: 1,
          plan_id: "a".repeat(32),
          target_node_id: 9,
          database_target_node_id: 12,
          task_revision: "rev-1",
          blocked: true,
          issues: [{ code: "database_target_unavailable", task_id: 2 }],
        },
        {
          task_id: 2,
          plan_id: "b".repeat(32),
          target_node_id: 10,
          task_revision: "rev-2",
          blocked: true,
          issues: [{ code: "database_target_unavailable" }],
        },
        {
          task_id: 3,
          plan_id: "c".repeat(32),
          target_node_id: 9,
          task_revision: "rev-3",
          blocked: false,
          issues: [],
        },
      ],
    }, req);

    expect(result).toEqual({
      status: "available",
      value: {
        items: [
          {
            taskId: 1,
            planId: "a".repeat(32),
            targetNodeId: 9,
            databaseTargetNodeId: 12,
            taskRevision: "rev-1",
            blocked: true,
            issues: [{ code: "database_target_unavailable", taskId: 2 }],
          },
          {
            taskId: 2,
            planId: "b".repeat(32),
            targetNodeId: 10,
            taskRevision: "rev-2",
            blocked: true,
            issues: [{ code: "database_target_unavailable" }],
          },
          {
            taskId: 3,
            planId: "c".repeat(32),
            targetNodeId: 9,
            taskRevision: "rev-3",
            blocked: false,
            issues: [],
          },
        ],
      },
    });
    expect(result.status === "available" && Object.hasOwn(result.value.items[1], "databaseTargetNodeId")).toBe(false);
    expect(result.status === "available" && Object.hasOwn(result.value.items[2], "databaseTargetNodeId")).toBe(false);

    const singleReq = [makeItem()];
    const baseItem = {
      task_id: 1,
      plan_id: planId,
      target_node_id: 9,
      task_revision: "r1",
      blocked: false,
      issues: [],
    };
    for (const badY of [0, -1, 1.5, "12", null, 9]) {
      expect(mapRecoveryBatchPreflight({
        schema_version: 1,
        items: [{ ...baseItem, database_target_node_id: badY }],
      }, singleReq)).toEqual({ status: "unavailable", reason: "invalid_product" });
    }
  });
});

describe("mapRecoveryFollowup", () => {
  it("maps create, migrate, restore_only, and unconfirmed strictly", () => {
    expect(mapRecoveryFollowup({ schema_version: 1, action: "create", task_id: 10, replay: false }, "create")).toEqual({
      status: "available",
      value: { action: "create", taskId: 10, replay: false },
    });
    expect(mapRecoveryFollowup({ schema_version: 1, action: "migrate", task_id: 11, replay: true }, "migrate")).toEqual({
      status: "available",
      value: { action: "migrate", taskId: 11, replay: true },
    });
    expect(mapRecoveryFollowup({ schema_version: 1, action: "restore_only", replay: false }, "restore_only")).toEqual({
      status: "available",
      value: { action: "restore_only", replay: false },
    });
    expect(mapRecoveryFollowup({ schema_version: 1, action: "unconfirmed", replay: false })).toEqual({
      status: "available",
      value: { action: "unconfirmed", replay: false },
    });
    expect(mapRecoveryFollowup({ schema_version: 1, action: "migrate", task_id: 11, replay: true, schedule_pending: true }, "migrate")).toEqual({
      status: "available",
      value: { action: "migrate", taskId: 11, replay: true, schedulePending: true },
    });
    expect(mapRecoveryFollowup({ schema_version: 1, action: "migrate", task_id: 11, replay: true, schedule_pending: true })).toEqual({
      status: "available",
      value: { action: "migrate", taskId: 11, replay: true, schedulePending: true },
    });
    expect(mapRecoveryFollowup({ schema_version: 1, action: "migrate", task_id: 11, replay: true, schedule_pending: false })).toEqual({
      status: "available",
      value: { action: "migrate", taskId: 11, replay: true },
    });
    expect(mapRecoveryFollowup({ schema_version: 1, action: "create", task_id: 10, replay: false, schedule_pending: false }, "create")).toEqual({
      status: "available",
      value: { action: "create", taskId: 10, replay: false },
    });
  });

  it("rejects mismatched action, invalid schedule_pending, unconfirmed with task_id or replay=true, and create without task_id", () => {
    expect(mapRecoveryFollowup({ schema_version: 1, action: "create", task_id: 10, replay: false }, "migrate").status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "unconfirmed", replay: false }, "create").status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "unconfirmed", task_id: 1, replay: false }).status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "unconfirmed", replay: true }).status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "create", replay: false }, "create").status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "restore_only", task_id: 1, replay: false }).status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "create", task_id: 10, replay: false, schedule_pending: true }, "create").status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "restore_only", replay: false, schedule_pending: true }).status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "unconfirmed", replay: false, schedule_pending: true }).status).toBe("unavailable");
    expect(mapRecoveryFollowup({ schema_version: 1, action: "migrate", task_id: 11, replay: true, schedule_pending: "true" }).status).toBe("unavailable");
  });
});

describe("createRecoveryBatchApi", () => {
  it("serializes snake_case fields including legacy cluster scope with startAfterRestore=false", async () => {
    const requester = vi.fn().mockResolvedValue({
      schema_version: 1,
      items: [
        {
          task_id: 1,
          plan_id: "a".repeat(32),
          target_node_id: 9,
          task_revision: "r1",
          blocked: false,
          issues: [],
        },
        {
          task_id: 2,
          plan_id: "b".repeat(32),
          target_node_id: 9,
          task_revision: "r2",
          blocked: false,
          issues: [],
        },
        {
          task_id: 3,
          plan_id: "c".repeat(32),
          target_node_id: 9,
          task_revision: "r3",
          blocked: false,
          issues: [],
        },
      ],
    });
    const api = createRecoveryBatchApi(requester);
    await api.preflightBatch("tok", [
      makeItem({ taskId: 1, planId: "a".repeat(32), startAfterRestore: true, management: "compose", databaseScope: "database" }),
      makeItem({ taskId: 2, planId: "b".repeat(32), startAfterRestore: false }),
      makeItem({ taskId: 3, planId: "c".repeat(32), startAfterRestore: false, databaseScope: "cluster" }),
    ]);

    expect(requester).toHaveBeenCalledWith("/recovery-batches/preflight", {
      method: "POST",
      token: "tok",
      signal: undefined,
      body: {
        schema_version: 1,
        items: [
          {
            task_id: 1,
            recovery_point_id: rpId,
            plan_id: "a".repeat(32),
            preflight_id: preflightId,
            destination: "app-restored",
            start_after_restore: true,
            management: "compose",
            database_scope: "database",
          },
          {
            task_id: 2,
            recovery_point_id: rpId,
            plan_id: "b".repeat(32),
            preflight_id: preflightId,
            destination: "app-restored",
            start_after_restore: false,
          },
          {
            task_id: 3,
            recovery_point_id: rpId,
            plan_id: "c".repeat(32),
            preflight_id: preflightId,
            destination: "app-restored",
            start_after_restore: false,
            database_scope: "cluster",
          },
        ],
      },
    });
  });

  it("rejects database scope when startAfterRestore is false and enforces 1..50 unique items", async () => {
    const requester = vi.fn();
    const api = createRecoveryBatchApi(requester);
    await expect(api.preflightBatch("tok", [])).rejects.toThrow("invalid recovery batch request");
    await expect(api.preflightBatch("tok", [makeItem({ startAfterRestore: false, databaseScope: "database" })]))
      .rejects.toThrow("invalid recovery batch request");
    await expect(api.preflightBatch("tok", [
      makeItem({ taskId: 1, planId: "a".repeat(32) }),
      makeItem({ taskId: 1, planId: "b".repeat(32) }),
    ])).rejects.toThrow("invalid recovery batch request");
    const tooMany = Array.from({ length: RECOVERY_BATCH_MAX_ITEMS + 1 }, (_, i) =>
      makeItem({ taskId: i + 1, planId: String(i + 1).padStart(32, "0") }));
    await expect(api.preflightBatch("tok", tooMany)).rejects.toThrow("invalid recovery batch request");
    expect(requester).not.toHaveBeenCalled();
  });

  it("limits new backups to the directory and distinguishes an unverified scope from revision drift", async () => {
    const requester = vi.fn().mockResolvedValue({ schema_version: 1, action: "create", task_id: 42, replay: false });
    await createRecoveryBatchApi(requester).submitFollowup("tok", jobId, { action: "create", expectedTaskRevision: "rev-9" });
    expect(requester).toHaveBeenCalledWith(`/recovery-jobs/${jobId}/followup`, expect.objectContaining({
      body: { schema_version: 1, action: "create", scope: "directory_only", expected_task_revision: "rev-9" },
    }));
    const detail = { data: { reason: { code: "followup_scope_unverified", params: {} } } };
    expect(classifyRecoveryBatchError(new ApiError(409, "", detail))).toBe("scope_unverified");
  });

  it("calls POST and GET followup with strict paths and payloads", async () => {
    const requester = vi.fn()
      .mockResolvedValueOnce({ schema_version: 1, action: "migrate", task_id: 42, replay: false })
      .mockResolvedValueOnce({ schema_version: 1, action: "unconfirmed", replay: false });
    const api = createRecoveryBatchApi(requester);

    const posted = await api.submitFollowup("tok", jobId, { action: "migrate", expectedTaskRevision: "rev-9" });
    expect(posted).toEqual({ status: "available", value: { action: "migrate", taskId: 42, replay: false } });
    expect(requester).toHaveBeenNthCalledWith(1, `/recovery-jobs/${jobId}/followup`, {
      method: "POST",
      token: "tok",
      signal: undefined,
      body: { schema_version: 1, action: "migrate", expected_task_revision: "rev-9" },
    });

    const fetched = await api.getFollowup("tok", jobId);
    expect(fetched).toEqual({ status: "available", value: { action: "unconfirmed", replay: false } });
    expect(requester).toHaveBeenNthCalledWith(2, `/recovery-jobs/${jobId}/followup`, {
      method: "GET",
      token: "tok",
      signal: undefined,
    });
  });
});

describe("classifyRecoveryBatchError", () => {
  it("maps HTTP statuses to safe error kinds and treats transport errors as unknown", () => {
    expect(classifyRecoveryBatchError(new ApiError(400, "bad"))).toBe("invalid");
    expect(classifyRecoveryBatchError(new ApiError(403, "no"))).toBe("forbidden");
    expect(classifyRecoveryBatchError(new ApiError(404, "missing"))).toBe("not_found");
    expect(classifyRecoveryBatchError(new ApiError(409, "drift"))).toBe("conflict");
    expect(classifyRecoveryBatchError(new ApiError(503, "down"))).toBe("unavailable");
    expect(classifyRecoveryBatchError(new ApiError(500, "err"))).toBe("unknown");
    expect(classifyRecoveryBatchError(new TypeError("network"))).toBe("unknown");
  });
});
