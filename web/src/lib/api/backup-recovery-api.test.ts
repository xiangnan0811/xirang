import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, request } from "./core";
import {
  createBackupRecoveryApi,
  generateRecoveryGrantSecret,
  mapRecoveryAuthorizationProduct,
  mapRecoveryJobItemPageProduct,
  mapRecoveryJobProduct,
  mapRecoveryPlanProduct,
  mapRecoveryPreflightProduct,
  mapRecoveryResultPageProduct,
  sameDatabaseTarget,
} from "./backup-recovery-api";

vi.mock("./core", async () => {
  const actual = await vi.importActual<typeof import("./core")>("./core");
  return { ...actual, request: vi.fn() };
});

const requestMock = vi.mocked(request);

const planId = "1".repeat(32);
const repositoryId = "2".repeat(32);
const recoveryPointId = "3".repeat(32);
const preflightId = "4".repeat(32);
const jobId = "5".repeat(32);
const checkpointId = "6".repeat(32);
const attemptId = "7".repeat(32);
const resultSetId = "8".repeat(32);
const resultId = "9".repeat(32);
const grantId = "a".repeat(32);
const receiptId = "b".repeat(32);

describe("controlled recovery job lookup", () => {
  it("accepts only a job lookup bound to the requested plan", async () => {
    const requester = vi.fn()
      .mockResolvedValueOnce({ schema_version: 1, plan_id: planId, job_id: null })
      .mockResolvedValueOnce({ schema_version: 1, plan_id: planId, job_id: jobId })
      .mockResolvedValueOnce({ schema_version: 1, plan_id: repositoryId, job_id: jobId })
      .mockResolvedValueOnce({ schema_version: 1, plan_id: planId, job_id: jobId, private_path: "/secret" });
    const api = createBackupRecoveryApi(requester);
    expect(await api.getControlledJob("token", planId)).toEqual({ status: "available", value: { planId, jobId: null } });
    expect(await api.getControlledJob("token", planId)).toEqual({ status: "available", value: { planId, jobId } });
    expect(await api.getControlledJob("token", planId)).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(await api.getControlledJob("token", planId)).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(requester).toHaveBeenCalledWith(`/recovery-plans/${planId}/controlled-job`, { token: "token", signal: undefined });
  });
});

function rawPlan() {
  return {
    schema_version: 1,
    id: planId,
    state: "preflight_ready",
    revision: "7",
    repository_id: repositoryId,
    recovery_point_id: recoveryPointId,
    target_mode: "in_place",
    target_node_id: 4,
    target_root_id: "root-1",
    conflict_policy: "exact_mirror",
    security_decision: "allow_clean",
    selection_digest: "a".repeat(64),
    operation_set_digest: "b".repeat(64),
    delete_set_digest: "c".repeat(64),
    estimated_items: 2,
    estimated_bytes: 4096,
    created_at: "2026-08-16T01:02:03Z",
    updated_at: "2026-08-16T01:03:04Z",
  };
}

function rawPreflight() {
  return {
    schema_version: 1,
    plan_id: planId,
    persisted: true,
    plan_revision: "8",
    eligible: true,
    preferred: false,
    reasons: [],
    preflight_id: preflightId,
    preflight_revision: "preflight-v1",
    target_mode: "in_place",
    conflict_policy: "exact_mirror",
    operation_set_digest: "b".repeat(64),
    delete_set_digest: "c".repeat(64),
    impact: {
      create_count: 1,
      overwrite_count: 1,
      skip_count: 0,
      delete_count: 3,
      estimated_items: 5,
      estimated_bytes: 4096,
    },
    security: {
      decision: "allow_clean",
      finding_count: 0,
      overridable_categories: [],
    },
    observed_at: "2026-08-16T01:04:00Z",
    expires_at: "2026-08-16T01:14:00Z",
  };
}

function rawJob(overrides: Record<string, unknown> = {}) {
  return {
    schema_version: 1,
    id: jobId,
    plan_id: planId,
    state: "running",
    revision: "11",
    target_mode: "in_place",
    target_node_id: 4,
    target_root_id: "root-1",
    estimated_items: 5,
    estimated_bytes: 4096,
    progress: {
      total_items: 5,
      completed_items: 2,
      succeeded_items: 1,
      skipped_items: 1,
      failed_items: 0,
      bytes_written: 2048,
    },
    delete_checkpoint: {
      id: checkpointId,
      attempt_id: attemptId,
      expected_plan_revision: "8",
      status: "awaiting_authorization",
      expires_at: "2026-08-16T01:20:00Z",
    },
    created_at: "2026-08-16T01:05:00Z",
    updated_at: "2026-08-16T01:10:00Z",
    ...overrides,
  };
}

describe("backup recovery API boundary", () => {
  it("keeps cleanup separate from delivery and rejects private or contradictory diagnostics", () => {
    const retry = { status: "retry", reason: "access", retry_at: "2026-08-16T02:00:00Z" };
    const job = rawJob({ state: "needs_attention", failure_category: "guided_delivery_failed",
      target_mode: "isolated", delete_checkpoint: undefined, workspace_cleanup: retry });
    expect(mapRecoveryJobProduct(job)).toMatchObject({ status: "available", value: {
      outcome: "needs_attention", workspaceCleanup: { status: "retry", reason: "access", retryAt: "2026-08-16T02:00:00.000Z" },
    } });
    for (const cleanup of [{ ...retry, reason: "/private" }, { ...retry, retry_at: "yesterday" },
      { ...retry, path: "/private" }, { ...retry, status: "cleaned" }, { status: "retry" }]) {
      expect(mapRecoveryJobProduct({ ...job, workspace_cleanup: cleanup }).status).toBe("unavailable");
    }
    expect(mapRecoveryJobProduct({ ...job, target_mode: "in_place" }).status).toBe("unavailable");
    expect(mapRecoveryJobProduct(rawJob({ workspace_cleanup: retry })).status).toBe("unavailable");

    const stopped = { status: "stopped", reason: "workspace_missing" };
    expect(mapRecoveryJobProduct({ ...job, workspace_cleanup: stopped })).toMatchObject({
      status: "available", value: { workspaceCleanup: stopped },
    });
    for (const invalidStopped of [
      { ...stopped, retry_at: "2026-08-16T02:00:00Z" },
      { ...stopped, retry_at: null },
      { ...stopped, path: "/private" },
      { status: "stopped", reason: "access" },
      { status: "stopped", reason: "identity_changed" },
      { status: "stopped" },
    ]) {
      expect(mapRecoveryJobProduct({ ...job, workspace_cleanup: invalidStopped }).status).toBe("unavailable");
    }
    expect(mapRecoveryJobProduct({ ...job, target_mode: "in_place", workspace_cleanup: stopped }).status).toBe("unavailable");
    expect(mapRecoveryJobProduct(rawJob({ workspace_cleanup: stopped })).status).toBe("unavailable");
  });
  beforeEach(() => {
    requestMock.mockReset();
  });
  it("RecoveryReviewF1 maps one closed snake_case plan product to safe camelCase state", () => {
    const mapped = mapRecoveryPlanProduct({
      schema_version: 1,
      id: planId,
      state: "preflight_ready",
      revision: "7",
      repository_id: repositoryId,
      recovery_point_id: recoveryPointId,
      target_mode: "isolated",
      target_node_id: 4,
      target_root_id: "recovery-root",
      conflict_policy: "fail_on_conflict",
      security_decision: "allow_clean",
      selection_digest: "a".repeat(64),
      operation_set_digest: "b".repeat(64),
      delete_set_digest: "c".repeat(64),
      estimated_items: 2,
      estimated_bytes: 4096,
      created_at: "2026-08-16T01:02:03Z",
      updated_at: "2026-08-16T01:03:04Z",
    });

    expect(mapped).toEqual({
      status: "available",
      value: {
        id: planId,
        state: "preflight_ready",
        revision: "7",
        repositoryId,
        recoveryPointId,
        targetMode: "isolated",
        targetNodeId: 4,
        targetRootId: "recovery-root",
        conflictPolicy: "fail_on_conflict",
        securityDecision: "allow_clean",
        estimatedItems: 2,
        estimatedBytes: 4096,
        createdAt: "2026-08-16T01:02:03.000Z",
        updatedAt: "2026-08-16T01:03:04.000Z",
      },
    });
    expect(JSON.stringify(mapped)).not.toContain("schema_version");
  });

  it("validates live plan summary digests privately without exporting them", () => {
    const mapped = mapRecoveryPlanProduct({
      schema_version: 1,
      id: planId,
      state: "preflight_ready",
      revision: "7",
      repository_id: repositoryId,
      recovery_point_id: recoveryPointId,
      target_mode: "in_place",
      target_node_id: 4,
      target_root_id: "root-1",
      conflict_policy: "exact_mirror",
      security_decision: "allow_clean",
      selection_digest: "a".repeat(64),
      operation_set_digest: "b".repeat(64),
      delete_set_digest: "c".repeat(64),
      estimated_items: 2,
      estimated_bytes: 4096,
      created_at: "2026-08-16T01:02:03Z",
      updated_at: "2026-08-16T01:03:04Z",
    });

    expect(mapped.status).toBe("available");
    expect(JSON.stringify(mapped)).not.toContain("digest");
    expect(mapRecoveryPlanProduct({
      schema_version: 1,
      id: planId,
      state: "preflight_ready",
      revision: "7",
      repository_id: repositoryId,
      recovery_point_id: recoveryPointId,
      target_mode: "isolated",
      target_node_id: 4,
      target_root_id: "r".repeat(33),
      conflict_policy: "fail_on_conflict",
      security_decision: "allow_clean",
      selection_digest: "a".repeat(64),
      operation_set_digest: "b".repeat(64),
      delete_set_digest: "c".repeat(64),
      estimated_items: 2,
      estimated_bytes: 4096,
      created_at: "2026-08-16T01:02:03Z",
      updated_at: "2026-08-16T01:03:04Z",
    })).toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("maps complete preflight, authorization, job, item and result products", () => {
    const preflight = mapRecoveryPreflightProduct(rawPreflight());
    expect(preflight).toMatchObject({
      status: "available",
      value: {
        planId,
        persisted: true,
        planRevision: "8",
        preflightId,
        eligible: true,
        impact: { createCount: 1, overwriteCount: 1, deleteCount: 3, estimatedItems: 5 },
        security: { decision: "allow_clean", findingCount: 0, overridableCategories: [] },
      },
    });
    expect(JSON.stringify(preflight)).not.toContain("digest");

    const authorization = mapRecoveryAuthorizationProduct({
      schema_version: 1,
      receipt_id: receiptId,
      plan_id: planId,
      grant_id: grantId,
      grant_category: "write",
      grant_binding_digest: "d".repeat(64),
      grant_expires_at: "2026-08-16T01:19:00Z",
      grant_status: "issued",
      operation: "write_authorize",
      category: "write",
      plan_transition_revision: "9",
      replay: false,
    });
    expect(authorization).toMatchObject({
      status: "available",
      value: {
        receiptId,
        planId,
        grant: { id: grantId, category: "write", status: "issued" },
        operation: "write_authorize",
        planRevision: "9",
        replay: false,
      },
    });
    expect(JSON.stringify(authorization)).not.toContain("binding");

    expect(mapRecoveryJobProduct(rawJob())).toMatchObject({
      status: "available",
      value: {
        id: jobId,
        planId,
        outcome: "running",
        progress: { totalItems: 5, completedItems: 2, bytesWritten: 2048 },
        deleteCheckpoint: { id: checkpointId, attemptId, expectedPlanRevision: "8" },
        resultSet: null,
      },
    });

    expect(mapRecoveryJobItemPageProduct({
      schema_version: 1,
      job_id: jobId,
      page: 1,
      page_size: 25,
      total: 1,
      items: [{
        id: "c".repeat(32), ordinal: 0, operation: "overwrite", outcome: "succeeded",
        estimated_bytes: 4096, bytes_written: 4096, verified_size: 4096,
        created_at: "2026-08-16T01:05:00Z", updated_at: "2026-08-16T01:08:00Z",
      }],
    })).toMatchObject({ status: "available", value: { page: 1, total: 1, items: [{ ordinal: 0 }] } });

    expect(mapRecoveryJobItemPageProduct({
      schema_version: 1,
      job_id: jobId,
      page: 1,
      page_size: 25,
      total: 1,
      items: [{
        id: "d".repeat(32), ordinal: 0, operation: "skip", outcome: "skipped",
        estimated_bytes: 1024, bytes_written: 0, verified_size: 1024,
        created_at: "2026-08-16T01:05:00Z", updated_at: "2026-08-16T01:08:00Z",
      }],
    })).toMatchObject({
      status: "available",
      value: { items: [{ operation: "skip", outcome: "skipped", bytesWritten: 0, verifiedSize: 1024 }] },
    });

    expect(mapRecoveryResultPageProduct({
      schema_version: 1,
      job_id: jobId,
      result_set: {
        id: resultSetId,
        state: "ready",
        plaintext_deadline: "2026-08-17T01:00:00Z",
        hard_deadline: "2026-08-18T01:00:00Z",
        created_at: "2026-08-16T01:00:00Z",
        updated_at: "2026-08-16T01:10:00Z",
      },
      page: 1,
      page_size: 25,
      total: 1,
      items: [{
        id: resultId,
        kind: "regular_file",
        size: 4096,
        created_at: "2026-08-16T01:10:00Z",
      }],
    })).toMatchObject({
      status: "available",
      value: {
        jobId, resultSet: { id: resultSetId, lifecycle: "ready" }, items: [{ id: resultId, modifiedAt: null }],
      },
    });
  });

  it("RecoveryReviewF7 atomically rejects unknown, dual and contradictory products", () => {
    expect(mapRecoveryPlanProduct({ ...rawPlan(), workspace_phase: "private" })).toEqual({
      status: "unavailable", reason: "invalid_product",
    });
    expect(mapRecoveryPreflightProduct({
      ...rawPreflight(),
      security: { decision: "block", finding_count: 1, overridable_categories: ["unknown"] },
      eligible: true,
    })).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(mapRecoveryAuthorizationProduct({
      schema_version: 1,
      receipt_id: receiptId,
      plan_id: planId,
      job_id: jobId,
      operation: "security_override",
      category: "security_override",
      plan_transition_revision: "9",
      replay: false,
    })).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(mapRecoveryJobProduct(rawJob({
      state: "succeeded",
      target_mode: "isolated",
      delete_checkpoint: rawJob().delete_checkpoint,
      result_set: {
        id: resultSetId,
        state: "ready",
        plaintext_deadline: "2026-08-17T01:00:00Z",
        hard_deadline: "2026-08-18T01:00:00Z",
        created_at: "2026-08-16T01:00:00Z",
        updated_at: "2026-08-16T01:10:00Z",
      },
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });

    expect(mapRecoveryJobProduct(rawJob({
      state: "succeeded",
      delete_checkpoint: undefined,
      progress: {
        total_items: 5, completed_items: 4, succeeded_items: 3,
        skipped_items: 1, failed_items: 0, bytes_written: 2048,
      },
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(mapRecoveryJobProduct(rawJob({
      state: "degraded",
      delete_checkpoint: undefined,
      failure_category: "partial_write",
      progress: {
        total_items: 5, completed_items: 5, succeeded_items: 4,
        skipped_items: 1, failed_items: 0, bytes_written: 4096,
      },
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(mapRecoveryJobProduct(rawJob({
      state: "succeeded",
      target_mode: "isolated",
      delete_checkpoint: undefined,
      progress: {
        total_items: 5, completed_items: 5, succeeded_items: 4,
        skipped_items: 1, failed_items: 0, bytes_written: 4096,
      },
      result_set: {
        id: resultSetId,
        state: "ready",
        plaintext_deadline: "2026-08-17T01:00:00Z",
        hard_deadline: "2026-08-18T01:00:00Z",
        created_at: "2026-08-17T01:00:00Z",
        updated_at: "2026-08-17T01:00:00Z",
      },
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(mapRecoveryJobProduct(rawJob({
      state: "failed",
      delete_checkpoint: undefined,
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(mapRecoveryJobProduct(rawJob({
      state: "failed",
      delete_checkpoint: undefined,
      failure_category: "source_drift",
    }))).toMatchObject({ status: "available", value: { outcome: "failed", failureCategory: "source_drift" } });
    expect(mapRecoveryJobProduct(rawJob({
      state: "failed",
      delete_checkpoint: undefined,
      failure_category: "pre_write_failed",
      progress: {
        total_items: 5, completed_items: 0, succeeded_items: 0,
        skipped_items: 0, failed_items: 0, bytes_written: 0,
      },
    }))).toMatchObject({
      status: "available",
      value: {
        outcome: "failed", failureCategory: "pre_write_failed",
        progress: { completedItems: 0, failedItems: 0, bytesWritten: 0 },
      },
    });
    expect(mapRecoveryJobProduct(rawJob({
      state: "failed",
      delete_checkpoint: undefined,
      failure_category: "unknown_failure",
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });

    const itemPage = (item: Record<string, unknown>) => ({
      schema_version: 1,
      job_id: jobId,
      page: 1,
      page_size: 25,
      total: 1,
      items: [{
        id: "d".repeat(32), ordinal: 0, operation: "create", outcome: "succeeded",
        estimated_bytes: 10, bytes_written: 10, verified_size: 10,
        created_at: "2026-08-16T01:05:00Z", updated_at: "2026-08-16T01:08:00Z",
        ...item,
      }],
    });
    expect(mapRecoveryJobItemPageProduct(itemPage({ verified_size: 9 }))).toEqual({
      status: "unavailable", reason: "invalid_product",
    });
    expect(mapRecoveryJobItemPageProduct(itemPage({ bytes_written: 9, verified_size: 9 }))).toEqual({
      status: "unavailable", reason: "invalid_product",
    });
    expect(mapRecoveryJobItemPageProduct(itemPage({
      operation: "overwrite", bytes_written: 9, verified_size: 10,
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(mapRecoveryJobItemPageProduct(itemPage({
      operation: "delete", estimated_bytes: 0, bytes_written: 0, verified_size: 1,
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(mapRecoveryJobItemPageProduct(itemPage({ ordinal: 1 }))).toEqual({
      status: "unavailable", reason: "invalid_product",
    });
    expect(mapRecoveryJobItemPageProduct({ ...itemPage({}), total: 2 })).toEqual({
      status: "unavailable", reason: "invalid_product",
    });
  });

  it.each([
    { scenario: "attention state", state: "needs_attention", completed: 0, skipped: 0, bytes: 0 },
    { scenario: "completed operation", state: "failed", completed: 1, skipped: 1, bytes: 0 },
    { scenario: "written bytes", state: "failed", completed: 0, skipped: 0, bytes: 1 },
  ])("rejects a contradictory prewrite failure with $scenario", ({ state, completed, skipped, bytes }) => {
    expect(mapRecoveryJobProduct(rawJob({
      state,
      delete_checkpoint: undefined,
      failure_category: "pre_write_failed",
      progress: {
        total_items: 5, completed_items: completed, succeeded_items: 0,
        skipped_items: skipped, failed_items: 0, bytes_written: bytes,
      },
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("decodes the latest guided readiness check of a finished job and keeps the recorded outcome", () => {
    const timedOut = {
      state: "needs_attention", delete_checkpoint: undefined, failure_category: "guided_delivery_failed",
      target_mode: "isolated",
      progress: { total_items: 5, completed_items: 5, succeeded_items: 5, skipped_items: 0, failed_items: 0, bytes_written: 4096 },
    };
    const product = mapRecoveryJobProduct(rawJob({
      ...timedOut, guided_readiness: { status: "ready", checked_at: "2026-08-16T01:50:50Z" },
    }));
    expect(product).toMatchObject({
      status: "available",
      value: {
        outcome: "needs_attention", failureCategory: "guided_delivery_failed",
        guidedReadiness: { status: "ready", checkedAt: Date.parse("2026-08-16T01:50:50Z") },
      },
    });
    expect(mapRecoveryJobProduct(rawJob(timedOut))).toMatchObject({ value: { guidedReadiness: null } });
    for (const guided_readiness of [
      { status: "healthy", checked_at: "2026-08-16T01:50:50Z" },
      { status: "ready", checked_at: "2026-08-16T09:50:50+08:00" },
      { status: "ready", checked_at: "2026-08-16T01:50:50Z", source: "manual" },
      { status: "ready", checked_at: "2026-08-15T00:00:00Z" },
    ]) {
      expect(mapRecoveryJobProduct(rawJob({ ...timedOut, guided_readiness }))).toEqual({
        status: "unavailable", reason: "invalid_product",
      });
    }
    // A running job has no delivery that could have been checked yet.
    expect(mapRecoveryJobProduct(rawJob({
      guided_readiness: { status: "ready", checked_at: "2026-08-16T01:50:50Z" },
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("RecoveryReviewF7 propagates an old-backend 404 without attempting a legacy fallback", async () => {
    const missing = new ApiError(404, "recovery endpoint not found");
    const requester = vi.fn().mockRejectedValue(missing);
    const api = createBackupRecoveryApi(requester);

    await expect(api.getPlan("token", planId)).rejects.toBe(missing);
    expect(requester).toHaveBeenCalledTimes(1);
    expect(requester).toHaveBeenCalledWith(`/recovery-plans/${planId}`, { token: "token", signal: undefined });
    expect(requester.mock.calls.some(([path]) => String(path).includes("restore"))).toBe(false);
  });

  it("generates one canonical 256-bit grant secret and fails closed without Web Crypto", () => {
    const getRandomValues = vi.fn((bytes: Uint8Array) => {
      bytes.forEach((_, index) => { bytes[index] = index; });
      return bytes;
    });
    const randomSpy = vi.spyOn(Math, "random");

    expect(generateRecoveryGrantSecret({ getRandomValues })).toBe(
      "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8",
    );
    expect(getRandomValues).toHaveBeenCalledTimes(1);
    expect(getRandomValues.mock.calls[0]?.[0]).toHaveLength(32);
    expect(randomSpy).not.toHaveBeenCalled();
    expect(() => generateRecoveryGrantSecret(null)).toThrow("secure random unavailable");
  });

  it("uses exact recovery endpoints and caller-owned replay keys, secrets, proofs and signals", async () => {
    const signal = new AbortController().signal;
    const secret = "A".repeat(43);
    requestMock
      .mockResolvedValueOnce({ schema_version: 1, plan_id: planId, state: "draft", replay: false })
      .mockResolvedValueOnce(rawPlan())
      .mockResolvedValueOnce(rawPreflight())
      .mockResolvedValueOnce({
        schema_version: 1, receipt_id: receiptId, plan_id: planId,
        operation: "security_override", category: "security_override",
        plan_transition_revision: "9", replay: false,
      })
      .mockResolvedValueOnce({
        schema_version: 1, receipt_id: receiptId, plan_id: planId, grant_id: grantId,
        grant_category: "write", grant_binding_digest: "d".repeat(64),
        grant_expires_at: "2026-08-16T01:19:00Z", grant_status: "issued",
        operation: "write_authorize", category: "write", plan_transition_revision: "10", replay: false,
      })
      .mockResolvedValueOnce({
        schema_version: 1, receipt_id: receiptId, plan_id: planId, grant_id: grantId, job_id: jobId,
        grant_category: "write", grant_binding_digest: "d".repeat(64),
        grant_expires_at: "2026-08-16T01:19:00Z", grant_status: "consumed",
        operation: "execute", category: "execute", plan_transition_revision: "11", replay: false,
      })
      .mockResolvedValueOnce(rawJob())
      .mockResolvedValueOnce({
        schema_version: 1, receipt_id: receiptId, plan_id: planId, grant_id: grantId, job_id: jobId,
        grant_category: "exact_mirror_delete", grant_binding_digest: "e".repeat(64),
        grant_expires_at: "2026-08-16T01:19:00Z", grant_status: "issued",
        operation: "exact_mirror_delete_authorize", category: "exact_mirror_delete",
        plan_transition_revision: "11", replay: true,
      })
      .mockResolvedValueOnce({
        schema_version: 1, job_id: jobId, page: 2, page_size: 25, total: 26,
        items: [{
          id: "c".repeat(32), ordinal: 25, operation: "skip", outcome: "skipped",
          estimated_bytes: 0, bytes_written: 0, verified_size: 0,
          created_at: "2026-08-16T01:05:00Z", updated_at: "2026-08-16T01:08:00Z",
        }],
      })
      .mockResolvedValueOnce({
        schema_version: 1, job_id: jobId,
        result_set: {
          id: resultSetId, state: "ready", plaintext_deadline: "2026-08-17T01:00:00Z",
          hard_deadline: "2026-08-18T01:00:00Z", created_at: "2026-08-16T01:00:00Z",
          updated_at: "2026-08-16T01:10:00Z",
        },
        page: 1, page_size: 25, total: 1,
        items: [{ id: resultId, kind: "regular_file", size: 4096, created_at: "2026-08-16T01:10:00Z" }],
      })
      .mockResolvedValueOnce({
        schema_version: 1, result_set_id: resultSetId, job_id: jobId, job_revision: "12",
        plaintext_deadline: "2026-08-17T12:00:00Z", hard_deadline: "2026-08-18T01:00:00Z",
      })
      .mockResolvedValueOnce({
        schema_version: 1,
        content_url: `/api/v1/asset-content/${"f".repeat(32)}`,
        action: "download",
        renderer: "attachment",
        profile: "original_v1",
        content_type: "application/octet-stream",
        content_length: 4096,
        etag: '"safe-etag"',
        last_modified: null,
        range: "single",
        classification: "non_secret",
        expires_at: "2026-08-16T01:20:00Z",
        idle_expires_at: "2026-08-16T01:15:00Z",
        capability_reason: null,
        fallback_actions: [],
      })
      .mockResolvedValueOnce(rawPlan())
      .mockResolvedValueOnce(rawJob({ delete_checkpoint: undefined }))
      .mockResolvedValueOnce({
        schema_version: 1, job_id: jobId, result_set_id: resultSetId,
        state: "revoking", scheduled_at: "2026-08-16T01:12:00Z",
      });

    const api = createBackupRecoveryApi();
    await api.createPlan("token", {
      repositoryId, recoveryPointId, catalogGenerationId: "d".repeat(32), entryIds: ["e".repeat(64)],
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
      idempotencyKey: "create-replay-key", signal,
    });
    await api.getPlan("token", planId, signal);
    await api.preflight("token", { planId, expectedRevision: "7", signal });
    await api.overrideSecurity("token", {
      planId, expectedRevision: "8", preflightId, findingCategory: "suspicious",
      reason: "reviewed finding", proof: "override-proof", idempotencyKey: "override-replay-key", signal,
    });
    await api.authorizeWrite("token", {
      planId, expectedRevision: "9", preflightId, reason: "approved write", proof: "write-proof",
      idempotencyKey: "write-replay-key", grantSecret: secret, signal,
    });
    await api.execute("token", {
      planId, expectedRevision: "10", preflightId, grantId, grantSecret: secret,
      proof: "execute-proof", idempotencyKey: "execute-replay-key", signal,
    });
    await api.getJob("token", jobId, signal);
    await api.authorizeExactMirrorDelete("token", {
      jobId, planId, checkpointId, attemptId, expectedRevision: "11", reason: "approved delete",
      proof: "delete-proof", idempotencyKey: "delete-replay-key", grantSecret: secret, signal,
    });
    await api.getJobItems("token", { jobId, page: 2, pageSize: 25, signal });
    await api.getJobResults("token", { jobId, page: 1, pageSize: 25, signal });
    await api.retainResults("token", {
      jobId, expectedRevision: "11", requestedDeadline: "2026-08-17T12:00:00Z",
      proof: "retain-proof", signal,
    });
    await api.issueResultDownloadTicket("token", { jobId, resultId, proof: "download-proof", signal });
    await api.cancelPlan("token", { planId, expectedRevision: "11", signal });
    await api.cancelJob("token", { jobId, expectedRevision: "11", signal });
    await api.cleanupResults("token", { jobId, expectedRevision: "11", signal });

    expect(requestMock).toHaveBeenNthCalledWith(1, "/recovery-plans", {
      method: "POST", token: "token", idempotencyKey: "create-replay-key", signal,
      body: {
        schema_version: 1, repository_id: repositoryId, recovery_point_id: recoveryPointId,
        catalog_generation_id: "d".repeat(32), entry_ids: ["e".repeat(64)], target_mode: "in_place",
        target_node_id: 4, target_root_id: "root-1", conflict_policy: "exact_mirror",
      },
    });
    expect(requestMock).toHaveBeenNthCalledWith(4, `/recovery-plans/${planId}/security-overrides`, {
      method: "POST", token: "token", stepUpProof: "override-proof", idempotencyKey: "override-replay-key", signal,
      body: { schema_version: 1, expected_revision: "8", preflight_id: preflightId, finding_category: "suspicious", reason: "reviewed finding" },
    });
    expect(requestMock).toHaveBeenNthCalledWith(5, `/recovery-plans/${planId}/write-authorizations`, expect.objectContaining({
      idempotencyKey: "write-replay-key", stepUpProof: "write-proof",
      body: expect.objectContaining({ grant_secret: secret }),
    }));
    expect(requestMock).toHaveBeenNthCalledWith(6, `/recovery-plans/${planId}/execute`, expect.objectContaining({
      idempotencyKey: "execute-replay-key", body: expect.objectContaining({ grant_id: grantId, grant_secret: secret }),
    }));
    expect(requestMock).toHaveBeenNthCalledWith(8, `/recovery-jobs/${jobId}/exact-mirror-delete-authorizations`, expect.objectContaining({
      idempotencyKey: "delete-replay-key", stepUpProof: "delete-proof",
      body: expect.objectContaining({ checkpoint_id: checkpointId, attempt_id: attemptId, grant_secret: secret }),
    }));
    expect(requestMock).toHaveBeenNthCalledWith(9, `/recovery-jobs/${jobId}/items?page=2&page_size=25`, {
      token: "token", signal,
    });
    expect(requestMock).toHaveBeenNthCalledWith(10, `/recovery-jobs/${jobId}/results?page=1&page_size=25`, {
      token: "token", signal,
    });
    expect(requestMock).toHaveBeenNthCalledWith(11, `/recovery-jobs/${jobId}/results/retain`, {
      method: "POST", token: "token", stepUpProof: "retain-proof", signal,
      body: {
        schema_version: 1, expected_revision: "11", requested_deadline: "2026-08-17T12:00:00.000Z",
      },
    });
    expect(requestMock).toHaveBeenNthCalledWith(
      12,
      `/recovery-jobs/${jobId}/results/${resultId}/download-ticket`,
      { method: "POST", token: "token", stepUpProof: "download-proof", signal, body: { schema_version: 1 } },
    );
    expect(requestMock).toHaveBeenNthCalledWith(15, `/recovery-jobs/${jobId}/results/cleanup`, {
      method: "POST", token: "token", signal,
      body: { schema_version: 1, expected_revision: "11" },
    });
  });
});

describe("split database target", () => {
  const splitTarget = { targetNodeId: 12, absoluteDestination: "/srv/app-db" };

  it("compares database targets strictly as pairs", () => {
    expect(sameDatabaseTarget(undefined, undefined)).toBe(true);
    expect(sameDatabaseTarget(splitTarget, undefined)).toBe(false);
    expect(sameDatabaseTarget(undefined, splitTarget)).toBe(false);
    expect(sameDatabaseTarget(splitTarget, { ...splitTarget })).toBe(true);
    expect(sameDatabaseTarget(splitTarget, { ...splitTarget, targetNodeId: 13 })).toBe(false);
    expect(sameDatabaseTarget(splitTarget, { ...splitTarget, absoluteDestination: "/srv/other-db" })).toBe(false);
  });

  it("maps valid paired Y fields on isolated fail-on-conflict plans and omits them on single-node plans", () => {
    const base = {
      ...rawPlan(),
      target_mode: "isolated",
      target_node_id: 4,
      target_root_id: "guided-abc123",
      conflict_policy: "fail_on_conflict",
    };
    const single = mapRecoveryPlanProduct(base);
    expect(single.status).toBe("available");
    expect(single.status === "available" && Object.hasOwn(single.value, "databaseTarget")).toBe(false);

    const split = mapRecoveryPlanProduct({
      ...base,
      absolute_destination: "/srv/app",
      database_target_node_id: 12,
      database_absolute_destination: "/srv/app-db",
    });
    expect(split).toEqual({
      status: "available",
      value: expect.objectContaining({
        targetNodeId: 4,
        absoluteDestination: "/srv/app",
        databaseTarget: splitTarget,
      }),
    });
    expect(single.status === "available" && Object.hasOwn(single.value, "absoluteDestination")).toBe(false);
  });

  it.each([
    ["only database_target_node_id", { database_target_node_id: 12 }],
    ["only database_absolute_destination", { database_absolute_destination: "/srv/app-db" }],
    ["missing application absolute_destination", { database_target_node_id: 12, database_absolute_destination: "/srv/app-db" }],
    ["malformed application absolute_destination", { absolute_destination: "srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" }],
    ["null application absolute_destination", { absolute_destination: null, database_target_node_id: 12, database_absolute_destination: "/srv/app-db" }],
    ["single-node plan leaking absolute_destination", { absolute_destination: "/srv/app" }],
    ["same node as application", { absolute_destination: "/srv/app", database_target_node_id: 4, database_absolute_destination: "/srv/app-db" }],
    ["zero database node id", { absolute_destination: "/srv/app", database_target_node_id: 0, database_absolute_destination: "/srv/app-db" }],
    ["negative database node id", { absolute_destination: "/srv/app", database_target_node_id: -2, database_absolute_destination: "/srv/app-db" }],
    ["string database node id", { absolute_destination: "/srv/app", database_target_node_id: "12", database_absolute_destination: "/srv/app-db" }],
    ["null database_target_node_id", { absolute_destination: "/srv/app", database_target_node_id: null, database_absolute_destination: "/srv/app-db" }],
    ["relative database path", { absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "srv/app-db" }],
    ["trailing slash database path", { absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db/" }],
    ["reserved workspace database path", { absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/.xirang-guided-jobs/db" }],
    ["in-place split plan", { target_mode: "in_place", absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" }],
    ["overwrite split plan", { conflict_policy: "overwrite_selected", absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" }],
  ])("rejects plan with %s", (_label, overrides) => {
    const base = {
      ...rawPlan(),
      target_mode: "isolated",
      target_node_id: 4,
      target_root_id: "guided-abc123",
      conflict_policy: "fail_on_conflict",
      ...overrides,
    };
    expect(mapRecoveryPlanProduct(base)).toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("maps valid paired Y fields on persisted and unpersisted preflights and rejects half-pairs or invalid policies", () => {
    const base = {
      ...rawPreflight(),
      target_mode: "isolated",
      conflict_policy: "fail_on_conflict",
    };
    const single = mapRecoveryPreflightProduct(base);
    expect(single.status).toBe("available");
    expect(single.status === "available" && Object.hasOwn(single.value, "databaseTarget")).toBe(false);

    const persistedSplit = mapRecoveryPreflightProduct({
      ...base,
      absolute_destination: "/srv/app",
      database_target_node_id: 12,
      database_absolute_destination: "/srv/app-db",
    });
    expect(persistedSplit).toEqual({
      status: "available",
      value: expect.objectContaining({
        persisted: true,
        absoluteDestination: "/srv/app",
        databaseTarget: splitTarget,
      }),
    });
    expect(single.status === "available" && Object.hasOwn(single.value, "absoluteDestination")).toBe(false);

    const unpersistedSplit = mapRecoveryPreflightProduct({
      schema_version: 1,
      plan_id: planId,
      persisted: false,
      eligible: false,
      preferred: false,
      reasons: ["node_offline"],
      impact: base.impact,
      security: base.security,
      absolute_destination: "/srv/app",
      database_target_node_id: 12,
      database_absolute_destination: "/srv/app-db",
    });
    expect(unpersistedSplit).toEqual({
      status: "available",
      value: expect.objectContaining({
        persisted: false,
        absoluteDestination: "/srv/app",
        databaseTarget: splitTarget,
      }),
    });

    for (const invalid of [
      { ...base, database_target_node_id: 12 },
      { ...base, database_absolute_destination: "/srv/app-db" },
      { ...base, database_target_node_id: 12, database_absolute_destination: "/srv/app-db" },
      { ...base, absolute_destination: "srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" },
      { ...base, absolute_destination: "/srv/app" },
      { ...base, absolute_destination: "/srv/app", database_target_node_id: 0, database_absolute_destination: "/srv/app-db" },
      { ...base, absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/db" },
      { ...rawPreflight(), absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" },
      {
        schema_version: 1,
        plan_id: planId,
        persisted: false,
        eligible: false,
        preferred: false,
        reasons: ["node_offline"],
        impact: base.impact,
        security: base.security,
        database_target_node_id: 12,
      },
      {
        schema_version: 1,
        plan_id: planId,
        persisted: false,
        eligible: false,
        preferred: false,
        reasons: ["node_offline"],
        impact: base.impact,
        security: base.security,
        database_target_node_id: 12,
        database_absolute_destination: "/srv/app-db",
      },
      {
        schema_version: 1,
        plan_id: planId,
        persisted: false,
        eligible: false,
        preferred: false,
        reasons: ["node_offline"],
        impact: base.impact,
        security: base.security,
        absolute_destination: "/srv/app",
      },
    ]) {
      expect(mapRecoveryPreflightProduct(invalid)).toEqual({ status: "unavailable", reason: "invalid_product" });
    }
  });
});

describe("split transfer progress and item placement", () => {
  const itemPage = (item: Record<string, unknown>) => ({
    schema_version: 1,
    job_id: jobId,
    page: 1,
    page_size: 25,
    total: 1,
    items: [{
      id: "d".repeat(32), ordinal: 0, operation: "create", outcome: "succeeded",
      estimated_bytes: 1024, bytes_written: 1024, verified_size: 1024,
      created_at: "2026-08-16T01:05:00Z", updated_at: "2026-08-16T01:08:00Z",
      ...item,
    }],
  });

  it("maps source_only succeeded items with zero bytes_written and full verified_size", () => {
    expect(mapRecoveryJobItemPageProduct(itemPage({
      placement: "source_only", bytes_written: 0, verified_size: 1024,
    }))).toMatchObject({
      status: "available",
      value: {
        items: [{ placement: "source_only", bytesWritten: 0, verifiedSize: 1024, estimatedBytes: 1024 }],
      },
    });
  });

  it.each(["application", "database", "both"] as const)(
    "keeps strict single-copy byte checks for placement=%s",
    (placement) => {
      expect(mapRecoveryJobItemPageProduct(itemPage({ placement }))).toMatchObject({
        status: "available",
        value: { items: [{ placement, bytesWritten: 1024, verifiedSize: 1024 }] },
      });
      expect(mapRecoveryJobItemPageProduct(itemPage({
        placement, bytes_written: 0, verified_size: 1024,
      }))).toEqual({ status: "unavailable", reason: "invalid_product" });
    },
  );

  it("omits placement on legacy single-node items and rejects invalid placement or source_only mismatch", () => {
    const legacy = mapRecoveryJobItemPageProduct(itemPage({}));
    expect(legacy.status).toBe("available");
    expect(legacy.status === "available" && Object.hasOwn(legacy.value.items[0]!, "placement")).toBe(false);

    for (const bad of [
      { placement: "source_only", bytes_written: 1024, verified_size: 1024 },
      { placement: "source_only", bytes_written: 0, verified_size: 512 },
      { placement: "unknown" },
      { placement: null },
      { bytes_written: 0, verified_size: 1024 },
    ]) {
      expect(mapRecoveryJobItemPageProduct(itemPage(bad))).toEqual({
        status: "unavailable", reason: "invalid_product",
      });
    }
  });

  it("maps paired transfer progress counters while preserving zero and omitting them on single-node jobs", () => {
    const legacy = mapRecoveryJobProduct(rawJob({ delete_checkpoint: undefined, target_mode: "isolated" }));
    expect(legacy.status).toBe("available");
    if (legacy.status === "available") {
      expect(Object.hasOwn(legacy.value.progress, "transferTotalBytes")).toBe(false);
      expect(Object.hasOwn(legacy.value.progress, "transferConfirmedBytes")).toBe(false);
    }

    const zero = mapRecoveryJobProduct(rawJob({
      delete_checkpoint: undefined,
      target_mode: "isolated",
      progress: {
        total_items: 5, completed_items: 0, succeeded_items: 0, skipped_items: 0, failed_items: 0,
        bytes_written: 0, transfer_total_bytes: 0, transfer_confirmed_bytes: 0,
      },
    }));
    expect(zero).toMatchObject({
      status: "available",
      value: { progress: { transferTotalBytes: 0, transferConfirmedBytes: 0 } },
    });

    const dualCopy = mapRecoveryJobProduct(rawJob({
      delete_checkpoint: undefined,
      target_mode: "isolated",
      estimated_bytes: 4096,
      progress: {
        total_items: 5, completed_items: 1, succeeded_items: 1, skipped_items: 0, failed_items: 0,
        bytes_written: 0, transfer_total_bytes: 8192, transfer_confirmed_bytes: 4096,
      },
    }));
    expect(dualCopy).toMatchObject({
      status: "available",
      value: { progress: { bytesWritten: 0, transferTotalBytes: 8192, transferConfirmedBytes: 4096 } },
    });

    for (const invalidProgress of [
      { transfer_total_bytes: 100 },
      { transfer_confirmed_bytes: 0 },
      { transfer_total_bytes: 100, transfer_confirmed_bytes: 101 },
      { transfer_total_bytes: -1, transfer_confirmed_bytes: 0 },
      { transfer_total_bytes: 100, transfer_confirmed_bytes: null },
    ]) {
      expect(mapRecoveryJobProduct(rawJob({
        delete_checkpoint: undefined,
        target_mode: "isolated",
        progress: {
          total_items: 5, completed_items: 1, succeeded_items: 1, skipped_items: 0, failed_items: 0,
          bytes_written: 0, ...invalidProgress,
        },
      }))).toEqual({ status: "unavailable", reason: "invalid_product" });
    }

    expect(mapRecoveryJobProduct(rawJob({
      state: "queued",
      delete_checkpoint: undefined,
      target_mode: "isolated",
      progress: {
        total_items: 5, completed_items: 0, succeeded_items: 0, skipped_items: 0, failed_items: 0,
        bytes_written: 0, transfer_total_bytes: 8192, transfer_confirmed_bytes: 1,
      },
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });

    expect(mapRecoveryJobProduct(rawJob({
      state: "failed",
      failure_category: "pre_write_failed",
      delete_checkpoint: undefined,
      target_mode: "isolated",
      progress: {
        total_items: 5, completed_items: 0, succeeded_items: 0, skipped_items: 0, failed_items: 0,
        bytes_written: 0, transfer_total_bytes: 8192, transfer_confirmed_bytes: 1,
      },
    }))).toEqual({ status: "unavailable", reason: "invalid_product" });
  });
});
