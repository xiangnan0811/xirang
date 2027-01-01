import { act, renderHook, waitFor } from "@testing-library/react";
import { StrictMode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type {
  BackupRecoveryApi,
  RecoveryAuthorization,
  RecoveryJob,
  RecoveryJobItem,
  RecoveryPage,
  RecoveryPlan,
  RecoveryPreflight,
  RecoveryPlanReceipt,
  RecoveryProduct,
} from "@/lib/api/backup-recovery-api";
import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import type { AssetRef } from "@/types/domain";

import { useBackupRecovery } from "./use-backup-recovery";
import { pendingPlan } from "./recovery-plan-requests";

const planId = "1".repeat(32);
const jobId = "2".repeat(32);
const preflightId = "3".repeat(32);
const grantId = "4".repeat(32);
const checkpointId = "5".repeat(32);
const attemptId = "6".repeat(32);
const ref: AssetRef = { recoveryPointId: "7".repeat(32), entryId: "8".repeat(64) };

function available<T>(value: T): RecoveryProduct<T> {
  return { status: "available", value };
}

function plan(overrides: Partial<RecoveryPlan> = {}): RecoveryPlan {
  return {
    id: planId,
    state: "preflight_ready",
    revision: "8",
    repositoryId: "9".repeat(32),
    recoveryPointId: ref.recoveryPointId,
    targetMode: "in_place",
    targetNodeId: 4,
    targetRootId: "root-1",
    conflictPolicy: "exact_mirror",
    securityDecision: "allow_clean",
    estimatedItems: 2,
    estimatedBytes: 4096,
    createdAt: "2026-08-16T01:00:00.000Z",
    updatedAt: "2026-08-16T01:01:00.000Z",
    ...overrides,
  };
}

function preflight(overrides: Partial<RecoveryPreflight> = {}): RecoveryPreflight {
  return {
    planId,
    persisted: true,
    planRevision: "8",
    eligible: true,
    preferred: false,
    reasons: [],
    preflightId,
    targetMode: "in_place",
    conflictPolicy: "exact_mirror",
    impact: {
      createCount: 1, overwriteCount: 1, skipCount: 0, deleteCount: 2,
      estimatedItems: 4, estimatedBytes: 4096,
    },
    security: { decision: "allow_clean", findingCount: 0, overridableCategories: [] },
    observedAt: "2026-08-16T01:01:00.000Z",
    expiresAt: "2026-08-16T01:11:00.000Z",
    ...overrides,
  };
}

function authorization(overrides: Partial<RecoveryAuthorization> = {}): RecoveryAuthorization {
  return {
    receiptId: "a".repeat(32),
    planId,
    grant: {
      id: grantId,
      category: "write",
      expiresAt: "2026-08-16T01:10:00.000Z",
      status: "issued",
    },
    jobId: null,
    operation: "write_authorize",
    category: "write",
    planRevision: "9",
    replay: false,
    ...overrides,
  };
}

function job(overrides: Partial<RecoveryJob> = {}): RecoveryJob {
  return {
    id: jobId,
    planId,
    outcome: "running",
    revision: "11",
    targetMode: "in_place",
    targetNodeId: 4,
    targetRootId: "root-1",
    estimatedItems: 4,
    estimatedBytes: 4096,
    progress: {
      totalItems: 4, completedItems: 2, succeededItems: 1, skippedItems: 1, failedItems: 0, bytesWritten: 2048,
    },
    failureCategory: null,
    deleteCheckpoint: {
      id: checkpointId,
      attemptId,
      expectedPlanRevision: "10",
      status: "awaiting_authorization",
      expiresAt: "2026-08-16T01:20:00.000Z",
    },
    resultSet: null,
    plaintextDeadline: null,
    guidedReadiness: null,
    createdAt: "2026-08-16T01:02:00.000Z",
    updatedAt: "2026-08-16T01:05:00.000Z",
    ...overrides,
  };
}

function mockApi(overrides: Partial<BackupRecoveryApi> = {}): BackupRecoveryApi {
  return {
    createPlan: vi.fn(),
    getPlan: vi.fn().mockResolvedValue(available(plan())),
    getControlledJob: vi.fn().mockResolvedValue(available({ planId, jobId: null })),
    preflight: vi.fn(),
    overrideSecurity: vi.fn(),
    authorizeWrite: vi.fn(),
    execute: vi.fn(),
    getJob: vi.fn(),
    authorizeExactMirrorDelete: vi.fn(),
    getJobItems: vi.fn(),
    getJobResults: vi.fn(),
    cancelPlan: vi.fn(),
    cancelJob: vi.fn(),
    retainResults: vi.fn(),
    issueResultDownloadTicket: vi.fn(),
    cleanupResults: vi.fn(),
    ...overrides,
  };
}

function options(api: BackupRecoveryApi) {
  return {
    token: "token",
    role: "admin" as const,
    sessionKey: "session-1",
    api,
    ensureStepUpProof: vi.fn().mockResolvedValueOnce("write-proof").mockResolvedValueOnce("execute-proof"),
    totpEnabled: true,
    authTransitioning: false,
    onRouteChange: vi.fn(),
    newIdempotencyKey: (endpoint: string) => `${endpoint}-stable-replay-key`,
    cryptoSource: {
      getRandomValues(bytes: Uint8Array) {
        bytes.fill(7);
        return bytes;
      },
    },
  };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}

describe("useBackupRecovery", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
  });

  it("keeps the exact secure-transport result ticket denial distinct", async () => {
    const resultSet = {
      id: "a".repeat(32), lifecycle: "ready" as const,
      plaintextDeadline: "2026-08-16T01:20:00.000Z", hardDeadline: "2026-08-16T02:20:00.000Z",
      createdAt: "2026-08-16T01:00:00.000Z", updatedAt: "2026-08-16T01:10:00.000Z",
    };
    const resultPage = {
      jobId, resultSet, page: 1, pageSize: 25, total: 1,
      items: [{ id: "e".repeat(32), kind: "regular_file" as const, size: 10, modifiedAt: null, createdAt: "2026-08-16T01:10:00.000Z" }],
    };
    const api = mockApi({
      getJob: vi.fn().mockResolvedValue(available(job({
        outcome: "succeeded", targetMode: "isolated", deleteCheckpoint: null, resultSet,
        progress: { totalItems: 1, completedItems: 1, succeededItems: 1, skippedItems: 0, failedItems: 0, bytesWritten: 10 },
      }))),
      getJobResults: vi.fn().mockResolvedValue(available(resultPage)),
      issueResultDownloadTicket: vi.fn().mockRejectedValue(new ApiError(503, "localized", {
        data: { reason: { code: "secure_transport_required", params: {} } },
      })),
    });
    const hookOptions = { ...options(api), planId, jobId };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    await waitFor(() => expect(result.current.state.job?.id).toBe(jobId));
    await act(async () => result.current.loadJobResults(1));

    await act(async () => result.current.downloadResult(resultPage.items[0]!.id));

    expect(result.current.state.error).toBe("secure_transport_required");
    expect(JSON.stringify(result.current.state)).not.toContain("localized");
  });

  it("hands explicit selection through create, preflight, write authority and execute without serializing secrets", async () => {
    const executeReceipt = authorization({
      grant: { id: grantId, category: "write", expiresAt: "2026-08-16T01:10:00.000Z", status: "consumed" },
      jobId,
      operation: "execute",
      category: "execute",
      planRevision: "10",
    });
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight())),
      authorizeWrite: vi.fn().mockResolvedValue(available(authorization())),
      execute: vi.fn().mockResolvedValue(available(executeReceipt)),
      getJob: vi.fn().mockResolvedValue(available(job())),
    });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery(hookOptions));

    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    await act(async () => result.current.authorizeWrite("approved write"));
    await act(async () => result.current.execute());

    expect(api.createPlan).toHaveBeenCalledWith("token", expect.objectContaining({
      recoveryPointId: ref.recoveryPointId,
      entryIds: [ref.entryId],
    }));
    expect(hookOptions.ensureStepUpProof).toHaveBeenNthCalledWith(1, STEP_UP_ACTIONS.assetRecover, {
      persist: false, reuseCached: false,
    });
    const writeInput = vi.mocked(api.authorizeWrite).mock.calls[0]?.[1];
    const executeInput = vi.mocked(api.execute).mock.calls[0]?.[1];
    expect(writeInput?.grantSecret).toHaveLength(43);
    expect(executeInput?.grantSecret).toBe(writeInput?.grantSecret);
    expect(hookOptions.onRouteChange).toHaveBeenNthCalledWith(1, { planId, jobId: null }, { replace: false });
    expect(hookOptions.onRouteChange).toHaveBeenNthCalledWith(2, { planId, jobId }, { replace: false });
    expect(result.current.state.job?.id).toBe(jobId);
    const serialized = JSON.stringify(result.current.state);
    for (const forbidden of [writeInput?.grantSecret ?? "", "write-proof", "execute-proof", "approved write"]) {
      expect(serialized).not.toContain(forbidden);
    }
  });

  it("does not resend an ambiguous write authorization and clears it on session replacement", async () => {
    const authorizeWrite = vi.fn()
      .mockRejectedValueOnce(new TypeError("ambiguous network failure"))
      .mockResolvedValueOnce(available(authorization({ replay: true })));
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight())),
      authorizeWrite,
    });
    const cryptoSource = { getRandomValues: vi.fn((bytes: Uint8Array) => { bytes.fill(12); return bytes; }) };
    const hookOptions = { ...options(api), cryptoSource };
    const { result, rerender } = renderHook(
      ({ sessionKey }) => useBackupRecovery({ ...hookOptions, sessionKey }),
      { initialProps: { sessionKey: "session-1" } },
    );
    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());

    await act(async () => result.current.authorizeWrite("same reason"));
    expect(result.current.state).toMatchObject({ phase: "authority_unknown", error: null });
    await expect(result.current.authorizeWrite("same reason")).rejects.toThrow("recovery preflight unavailable");
    await act(async () => { result.current.checkSubmission(); await Promise.resolve(); });
    expect(result.current.state).toMatchObject({ phase: "authority_unknown", announcement: "authority_unconfirmed" });
    expect(authorizeWrite).toHaveBeenCalledTimes(1);
    expect(cryptoSource.getRandomValues).toHaveBeenCalledTimes(1);
    expect(hookOptions.ensureStepUpProof).toHaveBeenCalledTimes(1);

    rerender({ sessionKey: "session-2" });
    expect(result.current.state).toMatchObject({ phase: "closed", writeGrant: null, plan: null, job: null });
    await expect(result.current.execute()).rejects.toThrow("write authority unavailable");
    expect(api.execute).not.toHaveBeenCalled();
  });

  it("fences an unresolved authority proof when its owning session is replaced", async () => {
    const proof = deferred<string>();
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight())),
      authorizeWrite: vi.fn(),
    });
    const hookOptions = { ...options(api), ensureStepUpProof: vi.fn(() => proof.promise) };
    const { result, rerender } = renderHook(
      ({ sessionKey }) => useBackupRecovery({ ...hookOptions, sessionKey }),
      { initialProps: { sessionKey: "session-1" } },
    );
    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());

    let authorization!: Promise<void>;
    act(() => { authorization = result.current.authorizeWrite("session-owned reason"); });
    expect(hookOptions.ensureStepUpProof).toHaveBeenCalledTimes(1);
    rerender({ sessionKey: "session-2" });
    await act(async () => {
      proof.resolve("stale-proof");
      await authorization;
    });

    expect(api.authorizeWrite).not.toHaveBeenCalled();
    expect(result.current.state).toMatchObject({ phase: "closed", plan: null, writeGrant: null });
    expect(JSON.stringify(result.current.state)).not.toContain("session-owned reason");
    expect(JSON.stringify(result.current.state)).not.toContain("stale-proof");
  });

  it("does not submit recovery authority when step-up is disabled or the auth generation changes", async () => {
    const authorizeWrite = vi.fn();
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight())),
      authorizeWrite,
    });
    const disabled = renderHook(() => useBackupRecovery({
      ...options(api),
      totpEnabled: false,
      ensureStepUpProof: vi.fn(),
    }));
    act(() => disabled.result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => disabled.result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => disabled.result.current.createPlan());
    await act(async () => disabled.result.current.runPreflight());
    await act(async () => disabled.result.current.authorizeWrite("same reason"));
    expect(disabled.result.current.state.error).toBe("totp_required");
    expect(authorizeWrite).not.toHaveBeenCalled();

    const ensureStepUpProof = vi.fn(async () => {
      bumpAuthSessionGeneration();
      return "stale-write-proof";
    });
    const stale = renderHook(() => useBackupRecovery({ ...options(api), ensureStepUpProof }));
    act(() => stale.result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => stale.result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => stale.result.current.createPlan());
    await act(async () => stale.result.current.runPreflight());
    await act(async () => stale.result.current.authorizeWrite("same reason"));
    expect(authorizeWrite).not.toHaveBeenCalled();
  });

  it("uses an independent confirmation, reason, proof, key and one-shot secret at the exact delete checkpoint", async () => {
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight())),
      authorizeWrite: vi.fn().mockResolvedValue(available(authorization())),
      execute: vi.fn().mockResolvedValue(available(authorization({
        grant: { id: grantId, category: "write", expiresAt: "2026-08-16T01:10:00.000Z", status: "consumed" },
        jobId, operation: "execute", category: "execute", planRevision: "10",
      }))),
      getJob: vi.fn().mockResolvedValue(available(job())),
      authorizeExactMirrorDelete: vi.fn()
        .mockRejectedValueOnce(new ApiError(503, "lost delete response"))
        .mockResolvedValueOnce(available(authorization({
          grant: {
            id: "c".repeat(32), category: "exact_mirror_delete",
            expiresAt: "2026-08-16T01:19:00.000Z", status: "issued",
          },
          jobId,
          operation: "exact_mirror_delete_authorize",
          category: "exact_mirror_delete",
          planRevision: "10",
          replay: true,
        }))),
    });
    const hookOptions = {
      ...options(api),
      ensureStepUpProof: vi.fn().mockResolvedValue("fresh-purpose-proof"),
    };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    await act(async () => result.current.authorizeWrite("write reason"));
    await act(async () => result.current.execute());
    await act(async () => result.current.authorizeExactMirrorDelete("delete reason", true));
    expect(result.current.state).toMatchObject({ phase: "authority_unknown", error: null });
    await expect(result.current.authorizeExactMirrorDelete("delete reason", true)).rejects.toThrow("delete confirmation unavailable");

    expect(api.authorizeExactMirrorDelete).toHaveBeenLastCalledWith("token", expect.objectContaining({
      jobId,
      planId,
      checkpointId,
      attemptId,
      expectedRevision: "10",
      reason: "delete reason",
      proof: "fresh-purpose-proof",
      idempotencyKey: "delete-stable-replay-key",
      grantSecret: expect.stringMatching(/^[A-Za-z0-9_-]{43}$/),
    }));
    expect(api.authorizeExactMirrorDelete).toHaveBeenCalledTimes(1);
    expect(api.getJob).toHaveBeenCalledTimes(2);
    expect(result.current.state.phase).toBe("authority_unknown");
    expect(JSON.stringify(result.current.state)).not.toContain("delete reason");
    expect(JSON.stringify(result.current.state)).not.toContain("fresh-purpose-proof");
  });

  it("reconciles an opaque reload handle, pauses polling while hidden and resumes on visibility", async () => {
    vi.useFakeTimers();
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    const getJob = vi.fn().mockResolvedValue(available(job({ deleteCheckpoint: null })));
    const api = mockApi({ getJob });
    const hookOptions = { ...options(api), jobId, planId, pollIntervalMs: 1_000 };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));

    await act(async () => { await Promise.resolve(); });
    expect(getJob).not.toHaveBeenCalled();

    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(getJob).toHaveBeenCalledTimes(1);
    expect(result.current.state.job?.id).toBe(jobId);

    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await vi.advanceTimersByTimeAsync(2_000);
    });
    expect(getJob).toHaveBeenCalledTimes(1);
  });

  it("observes only cleanup at retry time without canceling terminal pagination or polling cleaned jobs", async () => {
    vi.useFakeTimers();
    const retryAt = new Date(Date.now() + 8 * 3_600_000).toISOString();
    const terminal = job({ outcome: "needs_attention", targetMode: "isolated", deleteCheckpoint: null,
      failureCategory: "guided_delivery_failed", workspaceCleanup: { status: "retry", reason: "workspace_missing", retryAt } });
    const getJob = vi.fn().mockResolvedValueOnce(available(terminal))
      .mockResolvedValueOnce(available({ ...terminal, workspaceCleanup: { status: "pending" } }))
      .mockResolvedValue(available({ ...terminal, workspaceCleanup: { status: "cleaned" } }));
    const page = deferred<RecoveryProduct<RecoveryPage<RecoveryJobItem>>>();
    const getJobItems = vi.fn().mockReturnValue(page.promise);
    const api = mockApi({ getJob, getJobItems });
    const settings = { ...options(api), planId, jobId, pollIntervalMs: 5 };
    const { result } = renderHook(() => useBackupRecovery(settings));
    const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
    await advance(0);
    await advance(8 * 3_600_000 - 1);
    expect(getJob).toHaveBeenCalledTimes(1);
    act(() => { void result.current.loadJobItems(2); });
    await advance(1);
    expect(getJob).toHaveBeenCalledTimes(2);
    expect(getJobItems.mock.calls[0][1].signal.aborted).toBe(false);
    expect(result.current.state.job?.workspaceCleanup?.status).toBe("pending");
    await act(async () => page.resolve(available({ jobId, page: 2, pageSize: 25, total: 0, items: [] })));
    await advance(59_999);
    expect(getJob).toHaveBeenCalledTimes(2);
    await advance(1);
    expect(result.current.state.job?.workspaceCleanup?.status).toBe("cleaned");
    expect(result.current.state.job?.outcome).toBe("needs_attention");
    expect(result.current.state.itemPage?.page).toBe(2);
    await advance(600_000);
    expect(getJob).toHaveBeenCalledTimes(3);
    expect(api.getPlan).toHaveBeenCalledTimes(1);
    expect(api.cleanupResults).not.toHaveBeenCalled();
    expect(api.execute).not.toHaveBeenCalled();
  });

  it("stops cleanup polling on R09 stopped+workspace_missing initially and after transition", async () => {
    vi.useFakeTimers();
    const advance = async (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
    const initialStopped = job({ outcome: "needs_attention", targetMode: "isolated", deleteCheckpoint: null,
      failureCategory: "guided_delivery_failed", workspaceCleanup: { status: "stopped", reason: "workspace_missing" } });
    const getJobStopped = vi.fn().mockResolvedValue(available(initialStopped));
    const apiStopped = mockApi({ getJob: getJobStopped });
    const stoppedSettings = { ...options(apiStopped), planId, jobId, pollIntervalMs: 5 };
    const stoppedHook = renderHook(() => useBackupRecovery(stoppedSettings));
    await advance(0);
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await vi.advanceTimersByTimeAsync(600_000);
    });
    expect(getJobStopped).toHaveBeenCalledTimes(1);
    expect(stoppedHook.result.current.state.job?.workspaceCleanup).toEqual({ status: "stopped", reason: "workspace_missing" });
    stoppedHook.unmount();

    const retryAt = new Date(Date.now() + 60_000).toISOString();
    const retrying = { ...initialStopped, workspaceCleanup: { status: "retry" as const, reason: "workspace_missing" as const, retryAt } };
    const getJobTransition = vi.fn()
      .mockResolvedValueOnce(available(retrying))
      .mockResolvedValue(available(initialStopped));
    const apiTransition = mockApi({ getJob: getJobTransition });
    const transitionSettings = { ...options(apiTransition), planId, jobId, pollIntervalMs: 5 };
    const transitionHook = renderHook(() => useBackupRecovery(transitionSettings));
    await advance(0);
    await advance(60_000);
    expect(getJobTransition).toHaveBeenCalledTimes(2);
    expect(transitionHook.result.current.state.job?.workspaceCleanup).toEqual({ status: "stopped", reason: "workspace_missing" });
    await advance(600_000);
    expect(getJobTransition).toHaveBeenCalledTimes(2);
    transitionHook.unmount();
  });

  it("defers overdue cleanup while hidden and aborts a late read when auth changes", async () => {
    vi.useFakeTimers();
    const terminal = job({ outcome: "canceled", targetMode: "isolated", deleteCheckpoint: null,
      workspaceCleanup: { status: "retry", reason: "timeout", retryAt: new Date(Date.now() - 1).toISOString() } });
    const pending = deferred<RecoveryProduct<RecoveryJob>>();
    const getJob = vi.fn().mockResolvedValueOnce(available(terminal)).mockReturnValue(pending.promise);
    const settings = { ...options(mockApi({ getJob })), planId, jobId };
    const { result } = renderHook(() => useBackupRecovery(settings));
    const visible = (value: boolean) => {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: value ? "visible" : "hidden" });
      document.dispatchEvent(new Event("visibilitychange"));
    };
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
      visible(false);
      visible(true);
      visible(false);
      await vi.advanceTimersByTimeAsync(120_000);
    });
    expect(getJob).toHaveBeenCalledTimes(1);
    act(() => visible(true));
    expect(getJob).toHaveBeenCalledTimes(2);
    const signal = getJob.mock.calls[1][2] as AbortSignal;
    await act(async () => { await vi.advanceTimersByTimeAsync(120_000); });
    expect(getJob).toHaveBeenCalledTimes(2);
    act(() => { bumpAuthSessionGeneration(); });
    expect(signal.aborted).toBe(true);
    await act(async () => {
      pending.resolve(available({ ...terminal, workspaceCleanup: { status: "cleaned" } }));
      await vi.advanceTimersByTimeAsync(120_000);
    });
    expect(getJob).toHaveBeenCalledTimes(2);
    expect(result.current.state.job?.workspaceCleanup?.status).toBe("retry");
  });

  it("keeps terminal operations usable through temporary cleanup read errors and stops on a foreign job", async () => {
    vi.useFakeTimers();
    const terminal = job({ outcome: "failed", targetMode: "isolated", deleteCheckpoint: null,
      failureCategory: "partial_write", workspaceCleanup: { status: "pending" } });
    const getJob = vi.fn().mockResolvedValueOnce(available(terminal))
      .mockRejectedValueOnce(new ApiError(503, "temporary"))
      .mockResolvedValue(available({ ...terminal, planId: "a".repeat(32), workspaceCleanup: { status: "cleaned" } }));
    const settings = { ...options(mockApi({ getJob })), jobId, planId };
    const { result } = renderHook(() => useBackupRecovery(settings));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    await act(async () => { await vi.advanceTimersByTimeAsync(10 * 60_000); });
    expect(getJob).toHaveBeenCalledTimes(3);
    expect(result.current.state.phase).toBe("verification");
    expect(result.current.state.job).toEqual(terminal);
    expect(settings.onRouteChange).not.toHaveBeenCalled();
  });

  it("keeps live job reconciliation scheduled while loading a bounded item page", async () => {
    vi.useFakeTimers();
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    const getJob = vi.fn().mockResolvedValue(available(job({ deleteCheckpoint: null })));
    const getJobItems = vi.fn().mockResolvedValue(available({
      jobId, page: 1, pageSize: 25, total: 1,
      items: [{
        id: "d".repeat(32), ordinal: 0, operation: "create" as const, outcome: "pending" as const,
        estimatedBytes: 10, bytesWritten: 0, verifiedSize: 0, failureCategory: null,
        createdAt: "2026-08-16T01:02:00.000Z", updatedAt: "2026-08-16T01:02:00.000Z",
      }],
    }));
    const api = mockApi({ getJob, getJobItems });
    const hookOptions = { ...options(api), planId, jobId, pollIntervalMs: 1_000 };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));

    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(getJob).toHaveBeenCalledTimes(1);
    await act(async () => result.current.loadJobItems(1));
    act(() => vi.advanceTimersByTime(1_000));
    await act(async () => { await Promise.resolve(); await Promise.resolve(); });

    expect(getJobItems).toHaveBeenCalledTimes(1);
    expect(getJob).toHaveBeenCalledTimes(2);
    expect(result.current.state.itemPage?.items).toHaveLength(1);
  });

  it("hydrates an exact durable plan handle on recovery-page reload", async () => {
    const api = mockApi({ getPlan: vi.fn().mockResolvedValue(available(plan())) });
    const hookOptions = { ...options(api), planId, jobId: undefined };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));

    await waitFor(() => expect(result.current.state.plan?.id).toBe(planId));
    expect(result.current.state.phase).toBe("target");
    expect(api.getPlan).toHaveBeenCalledWith("token", planId, expect.any(AbortSignal));
  });

  it("resets before hydrating a replacement recovery-page plan handle", async () => {
    const replacementPlanId = "a".repeat(32);
    const api = mockApi({
      getPlan: vi.fn().mockImplementation((_token, requestedPlanId) => Promise.resolve(available(
        plan({ id: requestedPlanId }),
      ))),
    });
    let routePlanId = planId;
    const hookOptions = options(api);
    const { result, rerender } = renderHook(() => useBackupRecovery({
      ...hookOptions,
      planId: routePlanId,
      jobId: undefined,
    }));

    await waitFor(() => expect(result.current.state.plan?.id).toBe(planId));

    routePlanId = replacementPlanId;
    rerender();

    await waitFor(() => expect(result.current.state.plan?.id).toBe(replacementPlanId));
    expect(api.getPlan).toHaveBeenLastCalledWith("token", replacementPlanId, expect.any(AbortSignal));
  });

  it("replaces bounded server pages and clears the download ticket after one-shot handoff", async () => {
    const resultSet = {
      id: "c".repeat(32),
      lifecycle: "ready" as const,
      plaintextDeadline: "2026-08-17T01:00:00.000Z",
      hardDeadline: "2026-08-18T01:00:00.000Z",
      createdAt: "2026-08-16T01:00:00.000Z",
      updatedAt: "2026-08-16T01:10:00.000Z",
    };
    const terminalJob = job({
      outcome: "succeeded",
      targetMode: "isolated",
      deleteCheckpoint: null,
      resultSet,
      plaintextDeadline: resultSet.plaintextDeadline,
      progress: {
        totalItems: 4, completedItems: 4, succeededItems: 3, skippedItems: 1, failedItems: 0, bytesWritten: 4096,
      },
    });
    const itemPage = {
      jobId, page: 2, pageSize: 25, total: 26,
      items: [{
        id: "d".repeat(32), ordinal: 25, operation: "skip" as const, outcome: "skipped" as const,
        estimatedBytes: 0, bytesWritten: 0, verifiedSize: 0, failureCategory: null,
        createdAt: "2026-08-16T01:00:00.000Z", updatedAt: "2026-08-16T01:01:00.000Z",
      }],
    };
    const resultPage = {
      jobId,
      resultSet,
      page: 1,
      pageSize: 25,
      total: 1,
      items: [{
        id: "e".repeat(32), kind: "regular_file" as const, size: 4096,
        modifiedAt: null, createdAt: "2026-08-16T01:10:00.000Z",
      }],
    };
    const ticket = {
      contentUrl: `/api/v1/asset-content/${"f".repeat(32)}`,
      contentType: "application/octet-stream",
      contentLength: 4096,
      etag: '"safe"',
      lastModified: null,
      range: "single" as const,
      classification: "non_secret" as const,
      expiresAt: "2026-08-16T01:20:00.000Z",
      idleExpiresAt: "2026-08-16T01:15:00.000Z",
    };
    const api = mockApi({
      getJob: vi.fn().mockResolvedValue(available(terminalJob)),
      getJobItems: vi.fn().mockResolvedValue(available(itemPage)),
      getJobResults: vi.fn().mockResolvedValue(available(resultPage)),
      retainResults: vi.fn().mockResolvedValue(available({
        resultSetId: resultSet.id, jobId, jobRevision: "12",
        plaintextDeadline: "2026-08-17T12:00:00.000Z", hardDeadline: resultSet.hardDeadline,
      })),
      issueResultDownloadTicket: vi.fn().mockResolvedValue(available(ticket)),
      cleanupResults: vi.fn().mockResolvedValue(available({
        jobId, resultSetId: resultSet.id, lifecycle: "revoking", scheduledAt: "2026-08-16T01:12:00.000Z",
      })),
    });
    const hookOptions = {
      ...options(api), planId, jobId,
      ensureStepUpProof: vi.fn().mockResolvedValueOnce("retain-proof").mockResolvedValueOnce("download-proof"),
      onDownloadTicket: vi.fn(),
    };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    await waitFor(() => expect(result.current.state.job?.id).toBe(jobId));

    await act(async () => result.current.loadJobItems(2));
    await act(async () => result.current.loadJobResults(1));
    await act(async () => result.current.retainResults("2026-08-17T12:00:00Z"));
    await act(async () => result.current.downloadResult(resultPage.items[0]!.id));
    expect(result.current.state.announcement).toBe("download_handoff");
    expect(result.current.state.resultPage?.items).toHaveLength(1);
    await act(async () => result.current.cleanupResults());

    expect(api.getJobItems).toHaveBeenCalledWith("token", expect.objectContaining({ jobId, page: 2, pageSize: 25 }));
    expect(api.getJobResults).toHaveBeenCalledWith("token", expect.objectContaining({ jobId, page: 1, pageSize: 25 }));
    expect(api.retainResults).toHaveBeenCalledWith("token", expect.objectContaining({
      proof: "retain-proof", expectedRevision: "11",
    }));
    expect(api.issueResultDownloadTicket).toHaveBeenCalledWith("token", expect.objectContaining({
      resultId: resultPage.items[0]!.id, proof: "download-proof",
    }));
    expect(hookOptions.onDownloadTicket).toHaveBeenCalledWith(ticket);
    expect(result.current.state.itemPage?.items).toHaveLength(1);
    expect(result.current.state.resultPage).toBeNull();
    expect(result.current.state.job).toMatchObject({
      outcome: "succeeded",
      revision: "12",
      resultSet: { lifecycle: "revoking" },
    });
    expect(result.current.state.ticket).toBeNull();
  });

  it.each(["close", "A-B-A", "downgrade", "unmount"])("fences a late create receipt after %s", async (action) => {
    const receipt = deferred<RecoveryProduct<RecoveryPlanReceipt>>();
    const api = mockApi({ createPlan: vi.fn().mockReturnValue(receipt.promise) });
    const settings = { ...options(api), sessionKey: "17" };
    const { result, unmount, rerender } = renderHook(({ role }: { role: "admin" | "viewer" }) =>
      useBackupRecovery({ ...settings, role }), { initialProps: { role: "admin" as "admin" | "viewer" } });
    act(() => result.current.open([ref], { repositoryId: plan().repositoryId, catalogGenerationId: "b".repeat(32) }, {
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    let sending!: Promise<void>;
    act(() => { sending = result.current.createPlan(); void result.current.createPlan(); });
    expect(api.createPlan).toHaveBeenCalledTimes(1);
    expect(pendingPlan(17, "controlled", ref.recoveryPointId)).toBeDefined();
    if (action === "close") act(() => result.current.dismiss());
    if (action === "unmount") unmount();
    if (action === "downgrade") rerender({ role: "viewer" });
    if (action === "A-B-A") { bumpAuthSessionGeneration(); bumpAuthSessionGeneration(); }
    await act(async () => { receipt.resolve(available({ planId, state: "draft", replay: false })); await sending; });
    expect(settings.onRouteChange).not.toHaveBeenCalled();
    expect(api.getPlan).not.toHaveBeenCalled();
    if (action === "close") expect(result.current.state.phase).toBe("planning_unknown");
    if (action === "A-B-A") expect(pendingPlan(17, "controlled", ref.recoveryPointId)).toBeUndefined();
    bumpAuthSessionGeneration();
  });

  it("does not resend an ambiguous plan creation", async () => {
    const createPlan = vi.fn()
      .mockRejectedValueOnce(new TypeError("lost create response"))
      .mockResolvedValueOnce(available({ planId, state: "draft", replay: true }));
    const api = mockApi({
      createPlan,
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1" }))),
    });
    let keySequence = 0;
    const hookOptions = {
      ...options(api),
      newIdempotencyKey: vi.fn((endpoint: string) => `${endpoint}-${++keySequence}-stable-replay-key`),
    };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));

    await act(async () => result.current.createPlan());
    expect(result.current.state).toMatchObject({ phase: "planning_unknown", error: null });
    await expect(result.current.createPlan()).rejects.toThrow("recovery unavailable");

    expect(createPlan).toHaveBeenCalledTimes(1);
    expect(hookOptions.newIdempotencyKey).toHaveBeenCalledTimes(1);
    expect(result.current.state.plan).toBeNull();
  });

  it("applies create and execute results after a StrictMode effect replay", async () => {
    const create = deferred<RecoveryProduct<RecoveryPlanReceipt>>();
    const createPlan = vi.fn().mockReturnValueOnce(create.promise);
    const api = mockApi({
      createPlan,
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight())),
      authorizeWrite: vi.fn().mockResolvedValue(available(authorization())),
      execute: vi.fn().mockResolvedValue(available(authorization({
        grant: { id: grantId, category: "write", expiresAt: "2026-08-16T01:10:00.000Z", status: "consumed" },
        jobId,
        operation: "execute",
        category: "execute",
        planRevision: "10",
      }))),
      getJob: vi.fn().mockResolvedValue(available(job())),
    });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery(hookOptions), { wrapper: StrictMode });
    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));

    let creating!: Promise<void>;
    act(() => { creating = result.current.createPlan(); });
    expect(result.current.state.phase).toBe("creating");
    await act(async () => {
      create.resolve(available({ planId, state: "draft", replay: false }));
      await creating;
    });
    expect(result.current.state).toMatchObject({ phase: "target", error: null, plan: { id: planId } });
    expect(createPlan).toHaveBeenCalledTimes(1);

    await act(async () => result.current.runPreflight());
    await act(async () => result.current.authorizeWrite("approved write"));
    await act(async () => result.current.execute());

    expect(api.execute).toHaveBeenCalledTimes(1);
    expect(hookOptions.onRouteChange).toHaveBeenLastCalledWith({ planId, jobId }, { replace: false });
    expect(result.current.state.job?.id).toBe(jobId);
  });

  it("reads the original job after an ambiguous execute without resending it", async () => {
    const execute = vi.fn().mockRejectedValueOnce(new ApiError(503, "ambiguous execute"));
    const getControlledJob = vi.fn()
      .mockResolvedValueOnce(available({ planId, jobId: null }))
      .mockResolvedValueOnce(available({ planId, jobId: null }))
      .mockResolvedValueOnce(available({ planId, jobId }));
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight())),
      authorizeWrite: vi.fn().mockResolvedValue(available(authorization())),
      execute,
      getControlledJob,
      getJob: vi.fn().mockResolvedValue(available(job())),
    });
    let keySequence = 0;
    const hookOptions = {
      ...options(api),
      ensureStepUpProof: vi.fn()
        .mockResolvedValueOnce("write-proof")
        .mockResolvedValueOnce("execute-proof")
        .mockResolvedValueOnce("must-not-be-used"),
      newIdempotencyKey: vi.fn((endpoint: string) => `${endpoint}-${++keySequence}-stable-replay-key`),
    };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    await act(async () => result.current.authorizeWrite("write reason"));

    await act(async () => result.current.execute());
    expect(result.current.state).toMatchObject({ phase: "submission_unknown", error: null });
    await expect(result.current.execute()).rejects.toThrow("write authority unavailable");
    await act(async () => { result.current.checkSubmission(); await Promise.resolve(); await Promise.resolve(); });

    expect(execute).toHaveBeenCalledTimes(1);
    expect(getControlledJob).toHaveBeenCalledTimes(3);
    expect(hookOptions.ensureStepUpProof).toHaveBeenCalledTimes(2);
    expect(hookOptions.onRouteChange).toHaveBeenLastCalledWith({ planId, jobId }, { replace: true });
    expect(result.current.state.job?.id).toBe(jobId);
  });

  it("allows only an explicitly confirmed overridable security finding and keeps its authority separate", async () => {
    const blocked = preflight({
      eligible: false,
      reasons: ["security_blocked"],
      security: { decision: "block", findingCount: 1, overridableCategories: ["suspicious"] },
    });
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(plan({ state: "draft", revision: "1", securityDecision: "block" }))),
      preflight: vi.fn().mockResolvedValue(available(blocked)),
      overrideSecurity: vi.fn()
        .mockRejectedValueOnce(new ApiError(503, "lost override response"))
        .mockResolvedValueOnce(available(authorization({
          grant: null,
          operation: "security_override",
          category: "security_override",
          planRevision: "9",
          replay: true,
        }))),
    });
    const hookOptions = {
      ...options(api),
      ensureStepUpProof: vi.fn().mockResolvedValue("override-proof"),
    };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());

    await expect(result.current.overrideSecurity("suspicious", "override reason", false)).rejects.toThrow(
      "security override confirmation required",
    );
    expect(api.overrideSecurity).not.toHaveBeenCalled();
    await act(async () => result.current.overrideSecurity("suspicious", "override reason", true));
    expect(result.current.state).toMatchObject({ phase: "authority_unknown", error: null });
    await expect(result.current.overrideSecurity("suspicious", "override reason", true)).rejects.toThrow("security finding is not overridable");

    expect(api.overrideSecurity).toHaveBeenCalledWith("token", expect.objectContaining({
      findingCategory: "suspicious",
      reason: "override reason",
      proof: "override-proof",
      idempotencyKey: "override-stable-replay-key",
    }));
    expect(api.overrideSecurity).toHaveBeenCalledTimes(1);
    expect(hookOptions.ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(result.current.state).toMatchObject({ phase: "authority_unknown" });
    expect(JSON.stringify(result.current.state)).not.toContain("override reason");
    expect(JSON.stringify(result.current.state)).not.toContain("override-proof");
  });

  it("aborts stale route reads and clears all context-owned state when the recovery context changes", async () => {
    const firstJobId = "d".repeat(32);
    const secondJobId = "e".repeat(32);
    const first = deferred<RecoveryProduct<RecoveryJob>>();
    const second = deferred<RecoveryProduct<RecoveryJob>>();
    const signals: AbortSignal[] = [];
    const getJob = vi.fn((_: string, requestedJobId: string, signal?: AbortSignal) => {
      if (signal) signals.push(signal);
      return requestedJobId === firstJobId ? first.promise : second.promise;
    });
    const api = mockApi({ getJob });
    const hookOptions = options(api);
    const { result, rerender } = renderHook(
      ({ routeJobId, contextKey }) => useBackupRecovery({
        ...hookOptions,
        planId,
        jobId: routeJobId,
        contextKey,
      }),
      { initialProps: { routeJobId: firstJobId as string | undefined, contextKey: "source-context-1" } },
    );
    await waitFor(() => expect(getJob).toHaveBeenCalledTimes(1));

    rerender({ routeJobId: secondJobId, contextKey: "source-context-1" });
    await waitFor(() => expect(getJob).toHaveBeenCalledTimes(2));
    expect(signals[0]?.aborted).toBe(true);
    await act(async () => {
      second.resolve(available(job({ id: secondJobId, deleteCheckpoint: null })));
      await Promise.resolve();
    });
    expect(result.current.state.job?.id).toBe(secondJobId);
    await act(async () => {
      first.resolve(available(job({ id: firstJobId, deleteCheckpoint: null })));
      await Promise.resolve();
    });
    expect(result.current.state.job?.id).toBe(secondJobId);

    rerender({ routeJobId: undefined, contextKey: "source-context-2" });
    expect(result.current.state).toMatchObject({
      phase: "closed", selection: [], plan: null, job: null, itemPage: null, resultPage: null, ticket: null,
    });
    await waitFor(() => expect(result.current.state.plan?.id).toBe(planId));
  });

  it("reconciles an ambiguous cancel by reading the exact handle without duplicating the mutation", async () => {
    const getJob = vi.fn()
      .mockResolvedValueOnce(available(job({ deleteCheckpoint: null })))
      .mockResolvedValueOnce(available(job({
        outcome: "canceled",
        deleteCheckpoint: null,
        progress: {
          totalItems: 4, completedItems: 2, succeededItems: 1, skippedItems: 1, failedItems: 0, bytesWritten: 2048,
        },
      })));
    const cancelJob = vi.fn().mockRejectedValueOnce(new TypeError("lost cancel response"));
    const api = mockApi({ getJob, cancelJob });
    const hookOptions = { ...options(api), planId, jobId };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    await waitFor(() => expect(result.current.state.job?.id).toBe(jobId));

    await act(async () => result.current.cancelRecovery());

    expect(cancelJob).toHaveBeenCalledTimes(1);
    expect(cancelJob).toHaveBeenCalledWith("token", expect.objectContaining({ jobId, expectedRevision: "11" }));
    expect(getJob).toHaveBeenCalledTimes(2);
    expect(result.current.state).toMatchObject({ phase: "verification", job: { outcome: "canceled" } });
  });

  it("reconciles ambiguous retain and cleanup receipts from the exact job without duplicating either mutation", async () => {
    const readySet = {
      id: "c".repeat(32), lifecycle: "ready" as const,
      plaintextDeadline: "2026-08-17T01:00:00.000Z", hardDeadline: "2026-08-18T01:00:00.000Z",
      createdAt: "2026-08-16T01:00:00.000Z", updatedAt: "2026-08-16T01:10:00.000Z",
    };
    const initialJob = job({
      outcome: "succeeded", targetMode: "isolated", deleteCheckpoint: null, resultSet: readySet,
      plaintextDeadline: readySet.plaintextDeadline,
    });
    const retainedJob = job({
      ...initialJob,
      revision: "12",
      plaintextDeadline: "2026-08-17T12:00:00.000Z",
      resultSet: { ...readySet, plaintextDeadline: "2026-08-17T12:00:00.000Z" },
    });
    const revokingJob = job({
      ...retainedJob,
      revision: "13",
      resultSet: { ...retainedJob.resultSet!, lifecycle: "revoking" },
    });
    const getJob = vi.fn()
      .mockResolvedValueOnce(available(initialJob))
      .mockResolvedValueOnce(available(retainedJob))
      .mockResolvedValueOnce(available(revokingJob));
    const retainResults = vi.fn().mockRejectedValueOnce(new ApiError(503, "lost retain response"));
    const cleanupResults = vi.fn().mockRejectedValueOnce(new TypeError("lost cleanup response"));
    const api = mockApi({ getJob, retainResults, cleanupResults });
    const hookOptions = {
      ...options(api), planId, jobId,
      ensureStepUpProof: vi.fn().mockResolvedValue("retain-proof"),
    };
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    await waitFor(() => expect(result.current.state.job?.id).toBe(jobId));

    await act(async () => result.current.retainResults("2026-08-17T12:00:00Z"));
    expect(retainResults).toHaveBeenCalledTimes(1);
    expect(result.current.state.job).toMatchObject({ revision: "12", resultSet: { lifecycle: "ready" } });

    await act(async () => result.current.cleanupResults());
    expect(cleanupResults).toHaveBeenCalledTimes(1);
    expect(getJob).toHaveBeenCalledTimes(3);
    expect(result.current.state.job).toMatchObject({ revision: "13", resultSet: { lifecycle: "revoking" } });
    expect(result.current.state.resultPage).toBeNull();
  });

  it("keeps an unpersisted external preflight denial on the same target and blocks authorization", async () => {
    const draft = plan({ state: "draft", revision: "1" });
    const rejected = preflight({ persisted: false, planRevision: null, preflightId: null,
      targetMode: null, conflictPolicy: null, eligible: false, reasons: ["node_offline"] });
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(draft)),
      preflight: vi.fn().mockResolvedValueOnce(available(rejected)).mockResolvedValueOnce(available(preflight())),
    });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    act(() => result.current.open([ref], { repositoryId: draft.repositoryId, catalogGenerationId: "b".repeat(32) }));
    act(() => result.current.setTarget({ targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror" }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    expect(result.current.state).toMatchObject({ phase: "preflight_blocked", plan: { id: planId }, preflight: { reasons: ["node_offline"] } });
    await expect(result.current.authorizeWrite("reason")).rejects.toThrow("recovery preflight unavailable");
    expect(api.authorizeWrite).not.toHaveBeenCalled();
    await act(async () => result.current.runPreflight());
    expect(api.preflight).toHaveBeenLastCalledWith("token", expect.objectContaining({ planId, expectedRevision: "1" }));
    expect(result.current.state.phase).toBe("impact");
  });

  it("treats an authorized plan with no confirmed job as unknown after reload", async () => {
    const api = mockApi({ getPlan: vi.fn().mockResolvedValue(available(plan({ state: "authorized" }))) });
    const { result } = renderHook(() => useBackupRecovery({ ...options(api), planId }));
    await waitFor(() => expect(result.current.state.phase).toBe("submission_unknown"));
    expect(api.getControlledJob).toHaveBeenCalledWith("token", planId, expect.any(AbortSignal));
    expect(api.execute).not.toHaveBeenCalled();
  });

  it("hydrates a retired plan for reselection instead of running its preflight", async () => {
    const api = mockApi({ getPlan: vi.fn().mockResolvedValue(available(plan({ state: "canceled" }))) });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery({ ...hookOptions, planId }));
    await waitFor(() => expect(result.current.state.phase).toBe("replan_ready"));
    expect(api.preflight).not.toHaveBeenCalled();
    expect(api.createPlan).not.toHaveBeenCalled();
  });

  it("retires a hydrated authorized plan only after checking its original job", async () => {
    const authorized = plan({ state: "authorized", revision: "9" });
    const api = mockApi({ getPlan: vi.fn().mockResolvedValue(available(authorized)),
      cancelPlan: vi.fn().mockResolvedValue(available(plan({ state: "canceled", revision: "10" }))) });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery({ ...hookOptions, planId }));
    await waitFor(() => expect(result.current.state.phase).toBe("submission_unknown"));
    await act(async () => result.current.retirePlanForRecheck());
    expect(api.cancelPlan).toHaveBeenCalledWith("token", expect.objectContaining({ planId, expectedRevision: "9" }));
    expect(result.current.state).toMatchObject({ phase: "replan_ready", plan: { state: "canceled" } });
    expect(api.execute).not.toHaveBeenCalled();
    expect(api.createPlan).not.toHaveBeenCalled();
  });

  it("recovers the original job when execution wins the cancellation race", async () => {
    const authorized = plan({ state: "authorized", revision: "9" });
    const api = mockApi({
      getPlan: vi.fn().mockResolvedValueOnce(available(authorized)).mockResolvedValueOnce(available(authorized))
        .mockResolvedValue(available(plan({ state: "executed", revision: "10" }))),
      getControlledJob: vi.fn().mockResolvedValueOnce(available({ planId, jobId: null }))
        .mockResolvedValueOnce(available({ planId, jobId: null })).mockResolvedValue(available({ planId, jobId })),
      cancelPlan: vi.fn().mockRejectedValue(new ApiError(409, "execution won")),
    });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery({ ...hookOptions, planId }));
    await waitFor(() => expect(result.current.state.phase).toBe("submission_unknown"));
    await act(async () => result.current.retirePlanForRecheck());
    expect(hookOptions.onRouteChange).toHaveBeenCalledWith({ planId, jobId }, { replace: true });
    expect(api.cancelPlan).toHaveBeenCalledTimes(1);
    expect(api.createPlan).not.toHaveBeenCalled();
    expect(api.execute).not.toHaveBeenCalled();
  });

  it("accepts a lost cancellation response only after confirming the same plan was canceled", async () => {
    const authorized = plan({ state: "authorized", revision: "9" });
    const api = mockApi({
      getPlan: vi.fn().mockResolvedValueOnce(available(authorized)).mockResolvedValueOnce(available(authorized))
        .mockResolvedValue(available(plan({ state: "canceled", revision: "10" }))),
      cancelPlan: vi.fn().mockRejectedValue(new ApiError(503, "lost")),
    });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery({ ...hookOptions, planId }));
    await waitFor(() => expect(result.current.state.phase).toBe("submission_unknown"));
    await act(async () => result.current.retirePlanForRecheck());
    expect(result.current.state).toMatchObject({ phase: "replan_ready", plan: { state: "canceled" } });
    expect(api.cancelPlan).toHaveBeenCalledTimes(1);
    expect(api.createPlan).not.toHaveBeenCalled();
  });

  it("does not replace an authorized plan when cancellation and reconciliation are unconfirmed", async () => {
    const authorized = plan({ state: "authorized", revision: "9" });
    const api = mockApi({
      getPlan: vi.fn().mockResolvedValue(available(authorized)),
      getControlledJob: vi.fn().mockResolvedValueOnce(available({ planId, jobId: null }))
        .mockResolvedValueOnce(available({ planId, jobId: null })).mockRejectedValue(new ApiError(503, "lost")),
      cancelPlan: vi.fn().mockRejectedValue(new ApiError(503, "lost")),
    });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery({ ...hookOptions, planId }));
    await waitFor(() => expect(result.current.state.phase).toBe("submission_unknown"));
    await act(async () => result.current.retirePlanForRecheck());
    expect(result.current.state).toMatchObject({ phase: "submission_unknown", error: "unavailable" });
    expect(api.cancelPlan).toHaveBeenCalledTimes(1);
    expect(api.execute).not.toHaveBeenCalled();
    expect(api.createPlan).not.toHaveBeenCalled();
  });

  it("retires a stale plan only after checking the original job and preserves the target for a fresh plan", async () => {
    const draft = plan({ state: "draft", revision: "1" });
    const canceled = plan({ state: "canceled", revision: "2" });
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(draft)),
      preflight: vi.fn().mockRejectedValue(new ApiError(409, "target changed")),
      cancelPlan: vi.fn().mockResolvedValue(available(canceled)),
    });
    const { result } = renderHook(() => useBackupRecovery(options(api)));
    act(() => result.current.open([ref], { repositoryId: draft.repositoryId, catalogGenerationId: "b".repeat(32) }));
    const target = { targetMode: "in_place" as const, targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror" as const };
    act(() => result.current.setTarget(target));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    expect(result.current.state.phase).toBe("plan_stale");
    await act(async () => result.current.retirePlanForRecheck());
    expect(api.getControlledJob).toHaveBeenCalledWith("token", planId, expect.any(AbortSignal));
    expect(api.cancelPlan).toHaveBeenCalledWith("token", expect.objectContaining({ planId, expectedRevision: "1" }));
    expect(result.current.state).toMatchObject({ phase: "replan_ready", target, plan: { state: "canceled" } });
    act(() => result.current.beginReplacement());
    expect(result.current.state).toMatchObject({ phase: "target", plan: null, target });
    expect(api.createPlan).toHaveBeenCalledTimes(1);
  });

  it("does not replace a stale plan whose original job lookup fails or whose write authority exists", async () => {
    const draft = plan({ state: "draft", revision: "1" });
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValueOnce(available(draft)).mockResolvedValueOnce(available(draft))
        .mockResolvedValueOnce(available(plan({ state: "authorized", revision: "9" }))),
      preflight: vi.fn().mockRejectedValue(new ApiError(409, "changed")),
      getControlledJob: vi.fn().mockRejectedValueOnce(new ApiError(503, "unavailable"))
        .mockResolvedValueOnce(available({ planId, jobId: null })),
    });
    const { result } = renderHook(() => useBackupRecovery(options(api)));
    act(() => result.current.open([ref], { repositoryId: draft.repositoryId, catalogGenerationId: "b".repeat(32) }));
    act(() => result.current.setTarget({ targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror" }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    await act(async () => result.current.retirePlanForRecheck());
    expect(result.current.state).toMatchObject({ phase: "plan_stale", error: "unavailable" });
    await act(async () => result.current.retirePlanForRecheck());
    expect(result.current.state.phase).toBe("submission_unknown");
    expect(api.cancelPlan).not.toHaveBeenCalled();
    expect(api.createPlan).toHaveBeenCalledTimes(1);
  });

  it("routes to an existing job instead of retiring a stale plan", async () => {
    const draft = plan({ state: "draft", revision: "1" });
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValue(available(draft)),
      preflight: vi.fn().mockRejectedValue(new ApiError(409, "changed")),
      getControlledJob: vi.fn().mockResolvedValue(available({ planId, jobId })),
    });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    act(() => result.current.open([ref], { repositoryId: draft.repositoryId, catalogGenerationId: "b".repeat(32) }));
    act(() => result.current.setTarget({ targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror" }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    await act(async () => result.current.retirePlanForRecheck());
    expect(hookOptions.onRouteChange).toHaveBeenLastCalledWith({ planId, jobId }, { replace: true });
    expect(api.cancelPlan).not.toHaveBeenCalled();
  });

  it("reports a recorded write authorization after reading the original plan and job", async () => {
    const draft = plan({ state: "draft", revision: "1" });
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValueOnce(available(draft)).mockResolvedValue(available(plan({ state: "authorized", revision: "9" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight())),
      authorizeWrite: vi.fn().mockRejectedValue(new ApiError(503, "lost")),
    });
    const { result } = renderHook(() => useBackupRecovery(options(api)));
    act(() => result.current.open([ref], { repositoryId: draft.repositoryId, catalogGenerationId: "b".repeat(32) }));
    act(() => result.current.setTarget({ targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror" }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    await act(async () => result.current.authorizeWrite("reason"));
    await act(async () => { result.current.checkSubmission(); await Promise.resolve(); await Promise.resolve(); });
    expect(result.current.state).toMatchObject({ phase: "authority_unknown", announcement: "authority_recorded", plan: { state: "authorized", revision: "9" } });
    expect(api.getControlledJob).toHaveBeenCalledWith("token", planId, expect.any(AbortSignal));
    expect(api.authorizeWrite).toHaveBeenCalledTimes(1);
  });

  it("recognizes a recorded security override by its revised plan without replaying it", async () => {
    const draft = plan({ state: "draft", revision: "1", securityDecision: "block" });
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan: vi.fn().mockResolvedValueOnce(available(draft))
        .mockResolvedValue(available(plan({ state: "preflight_ready", revision: "9", securityDecision: "admin_override" }))),
      preflight: vi.fn().mockResolvedValue(available(preflight({ eligible: false, reasons: ["security_blocked"],
        security: { decision: "block", findingCount: 1, overridableCategories: ["suspicious"] } }))),
      overrideSecurity: vi.fn().mockRejectedValue(new ApiError(503, "lost")),
    });
    const { result } = renderHook(() => useBackupRecovery({ ...options(api), ensureStepUpProof: vi.fn().mockResolvedValue("proof") }));
    act(() => result.current.open([ref], { repositoryId: draft.repositoryId, catalogGenerationId: "b".repeat(32) }));
    act(() => result.current.setTarget({ targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror" }));
    await act(async () => result.current.createPlan());
    await act(async () => result.current.runPreflight());
    await act(async () => result.current.overrideSecurity("suspicious", "reason", true));
    await act(async () => { result.current.checkSubmission(); await Promise.resolve(); await Promise.resolve(); });
    expect(result.current.state).toMatchObject({ phase: "authority_unknown", announcement: "authority_recorded" });
    expect(api.getControlledJob).toHaveBeenCalledWith("token", planId, expect.any(AbortSignal));
    expect(api.overrideSecurity).toHaveBeenCalledTimes(1);
  });

  it("reconciles an ambiguous preflight against the exact plan before allowing an explicit same-revision retry", async () => {
    const draft = plan({ state: "draft", revision: "1" });
    const getPlan = vi.fn().mockResolvedValueOnce(available(draft)).mockResolvedValueOnce(available(draft));
    const runPreflight = vi.fn()
      .mockRejectedValueOnce(new ApiError(503, "lost preflight response"))
      .mockResolvedValueOnce(available(preflight({ planRevision: "2" })));
    const api = mockApi({
      createPlan: vi.fn().mockResolvedValue(available({ planId, state: "draft", replay: false })),
      getPlan,
      preflight: runPreflight,
    });
    const hookOptions = options(api);
    const { result } = renderHook(() => useBackupRecovery(hookOptions));
    act(() => result.current.open([ref], {
      repositoryId: plan().repositoryId,
      catalogGenerationId: "b".repeat(32),
    }));
    act(() => result.current.setTarget({
      targetMode: "in_place", targetNodeId: 4, targetRootId: "root-1", conflictPolicy: "exact_mirror",
    }));
    await act(async () => result.current.createPlan());

    await act(async () => result.current.runPreflight());
    expect(runPreflight).toHaveBeenCalledTimes(1);
    expect(getPlan).toHaveBeenCalledTimes(2);
    expect(result.current.state).toMatchObject({ phase: "target", plan: { state: "draft", revision: "1" } });

    await act(async () => result.current.runPreflight());
    expect(runPreflight).toHaveBeenCalledTimes(2);
    expect(runPreflight.mock.calls[1]?.[1]).toMatchObject({ planId, expectedRevision: "1" });
    expect(result.current.state.phase).toBe("impact");
  });

  it("aborts the active read and removes its poll timer on unmount", async () => {
    vi.useFakeTimers();
    const signals: AbortSignal[] = [];
    const getJob = vi.fn((_: string, __: string, signal?: AbortSignal) => {
      if (signal) signals.push(signal);
      return Promise.resolve(available(job({ deleteCheckpoint: null })));
    });
    const api = mockApi({ getJob });
    const hookOptions = { ...options(api), planId, jobId, pollIntervalMs: 1_000 };
    const { unmount } = renderHook(() => useBackupRecovery(hookOptions));
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(getJob).toHaveBeenCalledTimes(1);

    unmount();
    expect(signals[0]?.aborted).toBe(true);
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(getJob).toHaveBeenCalledTimes(1);
  });
});
