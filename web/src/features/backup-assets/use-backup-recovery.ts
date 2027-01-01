import { useCallback, useEffect, useRef, useState } from "react";

import type { AuthContextValue, AuthRole } from "@/context/auth-context.shared";
import {
  createBackupRecoveryApi,
  generateRecoveryGrantSecret,
  type BackupRecoveryApi,
  type RecoveryConflictPolicy,
  type RecoveryCryptoSource,
  type RecoveryDownloadTicket,
  type RecoveryGrantCategory,
  type RecoveryGrantStatus,
  type RecoveryJob,
  type RecoveryJobItem,
  type RecoveryPage,
  type RecoveryPlan,
  type RecoveryPreflight,
  type RecoveryResultPage,
  type RecoverySecurityFindingCategory,
  type RecoveryTargetMode,
} from "@/lib/api/backup-recovery-api";
import { ApiError, subscribeAuthSessionGeneration } from "@/lib/api/core";
import { mapBackupAssetsError } from "@/lib/api/backup-assets-error";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import {
  backupAuthGeneration,
  backupSensitiveBlock,
  backupSensitiveCurrent,
  backupSensitiveDenialFromError,
  backupSensitiveRuntime,
  beginBackupSensitiveAction,
  type BackupSensitiveDenial,
} from "@/features/backup-assets/backup-sensitive-runtime";
import type { AssetRef } from "@/types/domain";
import { forgetPlan, pendingPlan, planCreationUncertain, rememberPlan, type PlanRequest } from "./recovery-plan-requests";

export type BackupRecoveryPhase =
  | "closed"
  | "target"
  | "creating"
  | "planning_unknown"
  | "preflighting"
  | "preflight_blocked"
  | "plan_stale"
  | "replan_ready"
  | "submission_unknown"
  | "authority_unknown"
  | "security"
  | "impact"
  | "authorizing_write"
  | "executing"
  | "progress"
  | "delete_authorization"
  | "verification"
  | "result"
  | "unavailable"
  | "error";

export type BackupRecoveryError = "forbidden" | "not_found" | "invalid" | "conflict" | "unavailable" | "secure_transport_required" | "totp_required" | "auth_transitioning";

export interface RecoverySourceContext {
  repositoryId: string;
  catalogGenerationId: string;
}

export interface RecoveryTargetDraft {
  targetMode: RecoveryTargetMode;
  targetNodeId: number;
  targetRootId: string;
  conflictPolicy: RecoveryConflictPolicy;
}

export interface RecoveryPublicGrant {
  id: string;
  category: RecoveryGrantCategory;
  expiresAt: string;
  status: RecoveryGrantStatus;
}

export interface BackupRecoveryState {
  phase: BackupRecoveryPhase;
  creation?: PlanRequest;
  selection: AssetRef[];
  source: RecoverySourceContext | null;
  target: RecoveryTargetDraft | null;
  plan: RecoveryPlan | null;
  preflight: RecoveryPreflight | null;
  writeGrant: RecoveryPublicGrant | null;
  job: RecoveryJob | null;
  itemPage: RecoveryPage<RecoveryJobItem> | null;
  resultPage: RecoveryResultPage | null;
  ticket: RecoveryDownloadTicket | null;
  error: BackupRecoveryError | null;
  announcement: string | null;
}

export interface RecoveryRouteHandles {
  planId: string | null;
  jobId: string | null;
}

export interface UseBackupRecoveryOptions {
  token: string | null;
  role: AuthRole | null;
  sessionKey: string | null;
  contextKey?: string;
  planId?: string;
  jobId?: string;
  ensureStepUpProof?: AuthContextValue["ensureStepUpProof"];
  totpEnabled?: boolean;
  authTransitioning?: boolean;
  onRouteChange: (handles: RecoveryRouteHandles, options: { replace: boolean }) => void;
  api?: BackupRecoveryApi;
  cryptoSource?: RecoveryCryptoSource;
  newIdempotencyKey?: (endpoint: string) => string;
  pollIntervalMs?: number;
  onDownloadTicket?: (ticket: RecoveryDownloadTicket) => void;
}

interface PendingWriteAuthority {
  planId: string;
  preflightId: string;
  expectedRevision: string;
  reason: string;
  proof: string;
  idempotencyKey: string;
  grantSecret: string;
  grant: RecoveryPublicGrant | null;
}

interface PendingDeleteAuthority {
  jobId: string;
  planId: string;
  checkpointId: string;
  attemptId: string;
  expectedRevision: string;
  reason: string;
  proof: string;
  idempotencyKey: string;
  grantSecret: string;
}

interface PendingExecute {
  planId: string;
  preflightId: string;
  expectedRevision: string;
  grantId: string;
  proof: string;
  idempotencyKey: string;
}

interface PendingSecurityOverride {
  planId: string;
  preflightId: string;
  expectedRevision: string;
  findingCategory: RecoverySecurityFindingCategory;
  reason: string;
  proof: string;
  idempotencyKey: string;
}

function initialState(): BackupRecoveryState {
  return {
    phase: "closed",
    selection: [],
    source: null,
    target: null,
    plan: null,
    preflight: null,
    writeGrant: null,
    job: null,
    itemPage: null,
    resultPage: null,
    ticket: null,
    error: null,
    announcement: null,
  };
}

function classifyError(error: unknown): BackupRecoveryError {
  const denial = backupSensitiveDenialFromError(error);
  if (denial) return denial;
  if (mapBackupAssetsError(error, "content_ticket").code === "secure_transport_required") {
    return "secure_transport_required";
  }
  if (error instanceof ApiError) {
    if (error.status === 400) return "invalid";
    if (error.status === 401 || error.status === 403) return "forbidden";
    if (error.status === 404) return "not_found";
    if (error.status === 409) return "conflict";
  }
  return "unavailable";
}

function validRef(ref: AssetRef): boolean {
  return /^[0-9a-f]{32}$/.test(ref.recoveryPointId) && /^[0-9a-f]{64}$/.test(ref.entryId);
}

function snapshotSelection(refs: readonly AssetRef[]): AssetRef[] {
  if (refs.length === 0 || refs.length > 10_000 || refs.some((ref) => !validRef(ref))) {
    throw new Error("invalid recovery selection");
  }
  const recoveryPointId = refs[0]?.recoveryPointId;
  const keys = new Set<string>();
  return refs.map((ref) => {
    if (ref.recoveryPointId !== recoveryPointId || keys.has(ref.entryId)) {
      throw new Error("invalid recovery selection");
    }
    keys.add(ref.entryId);
    return { recoveryPointId: ref.recoveryPointId, entryId: ref.entryId };
  });
}

function isAmbiguous(error: unknown): boolean {
  return !(error instanceof ApiError) || error.status === 408 || error.status >= 500;
}

function nextPhaseForJob(job: RecoveryJob): BackupRecoveryPhase {
  if (job.deleteCheckpoint !== null) return "delete_authorization";
  if (job.outcome === "verifying") return "verification";
  if (["succeeded", "degraded", "failed", "needs_attention", "canceled"].includes(job.outcome)) {
    return job.resultSet !== null ? "result" : "verification";
  }
  return "progress";
}

function shouldPoll(job: RecoveryJob): boolean {
  return !["succeeded", "degraded", "failed", "needs_attention", "canceled"].includes(job.outcome);
}

function pageVisible(): boolean {
  return typeof document === "undefined" || document.visibilityState !== "hidden";
}

const CLEANUP_INTERVAL_MS = 60_000;

/** Independent of active-job polling: never cancel a page read or refresh delivery/readiness here. */
export function observeWorkspaceCleanup(
  job: RecoveryJob,
  token: string,
  api: BackupRecoveryApi,
  publish: (cleanup: NonNullable<RecoveryJob["workspaceCleanup"]>) => void,
) {
  const initial = job.workspaceCleanup;
  if (!initial || initial.status === "cleaned" || initial.status === "stopped") return;
  const generation = backupAuthGeneration();
  let timer: number | undefined;
  let request: AbortController | undefined;
  let nextAt = nextCheck(initial);
  let stopped = false;
  const unsubscribe = subscribeAuthSessionGeneration(stop);

  function stop() {
    stopped = true;
    clearTimeout(timer);
    request?.abort();
    document.removeEventListener("visibilitychange", schedule);
    unsubscribe();
  }

  function schedule() {
    clearTimeout(timer);
    if (stopped || !backupSensitiveCurrent(generation)) return stop();
    if (!pageVisible()) {
      request?.abort();
      return;
    }
    if (request) return;
    const delay = nextAt - Date.now();
    if (delay <= 0) void refresh();
    else timer = window.setTimeout(schedule, Math.min(delay, 2_147_483_647));
  }

  function nextCheck(cleanup: NonNullable<RecoveryJob["workspaceCleanup"]>) {
    const now = Date.now();
    const retryAt = cleanup.status === "retry" ? Date.parse(cleanup.retryAt) : 0;
    return retryAt > now ? retryAt : now + CLEANUP_INTERVAL_MS;
  }

  async function refresh() {
    const controller = new AbortController();
    request = controller;
    nextAt = Date.now() + CLEANUP_INTERVAL_MS;
    try {
      const product = await api.getJob(token, job.id, controller.signal);
      if (controller.signal.aborted || !pageVisible() || !backupSensitiveCurrent(generation)) return;
      if (product.status !== "available" || product.value.id !== job.id || product.value.planId !== job.planId ||
        product.value.outcome !== job.outcome || !product.value.workspaceCleanup) return stop();
      const cleanup = product.value.workspaceCleanup;
      publish(cleanup);
      if (cleanup.status === "cleaned" || cleanup.status === "stopped") return stop();
      nextAt = Math.max(nextAt, nextCheck(cleanup));
    } catch (error) {
      if (error instanceof ApiError && [401, 403, 404].includes(error.status)) stop();
    } finally {
      request = undefined;
      if (!stopped) schedule();
    }
  }

  document.addEventListener("visibilitychange", schedule);
  schedule();
  return stop;
}

function samePlanIntent(left: RecoveryPlan, right: RecoveryPlan): boolean {
  return left.id === right.id && left.repositoryId === right.repositoryId &&
    left.recoveryPointId === right.recoveryPointId && left.targetMode === right.targetMode &&
    left.targetNodeId === right.targetNodeId && left.targetRootId === right.targetRootId &&
    left.conflictPolicy === right.conflictPolicy && left.createdAt === right.createdAt;
}

export function useBackupRecovery(options: UseBackupRecoveryOptions) {
  const [state, setState] = useState<BackupRecoveryState>(initialState);
  const stateRef = useRef(state);
  const operationRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const pageOperationRef = useRef(0);
  const pageAbortRef = useRef<AbortController | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const pendingWriteRef = useRef<PendingWriteAuthority | null>(null);
  const pendingDeleteRef = useRef<PendingDeleteAuthority | null>(null);
  const creatingRef = useRef(false);
  const pendingExecuteRef = useRef<PendingExecute | null>(null);
  const pendingOverrideRef = useRef<PendingSecurityOverride | null>(null);
  const retiringRef = useRef(false);
  const unknownAuthorityRef = useRef<{ kind: "write" | "override"; revision: string } | null>(null);
  const authorityProofRef = useRef(0);
  const mountedRef = useRef(true);

  const update = useCallback((next: BackupRecoveryState | ((current: BackupRecoveryState) => BackupRecoveryState)) => {
    setState((current) => {
      const resolved = typeof next === "function" ? next(current) : next;
      stateRef.current = resolved;
      return resolved;
    });
  }, []);

  const clearWork = useCallback(() => {
    abortRef.current?.abort();
    abortRef.current = null;
    pageAbortRef.current?.abort();
    pageAbortRef.current = null;
    pageOperationRef.current += 1;
    if (timerRef.current !== null) clearTimeout(timerRef.current);
    timerRef.current = null;
  }, []);

  const clearSensitive = useCallback(() => {
    authorityProofRef.current += 1;
    creatingRef.current = false;
    pendingWriteRef.current = null;
    pendingDeleteRef.current = null;
    pendingExecuteRef.current = null;
    pendingOverrideRef.current = null;
    unknownAuthorityRef.current = null;
  }, []);

  const reset = useCallback(() => {
    operationRef.current += 1;
    clearWork();
    clearSensitive();
    update(initialState());
  }, [clearSensitive, clearWork, update]);

  const begin = useCallback(() => {
    clearWork();
    const controller = new AbortController();
    abortRef.current = controller;
    operationRef.current += 1;
    return { controller, operation: operationRef.current };
  }, [clearWork]);

  const current = useCallback((operation: number) => mountedRef.current && operation === operationRef.current, []);
  const beginPage = useCallback(() => {
    pageAbortRef.current?.abort();
    const controller = new AbortController();
    pageAbortRef.current = controller;
    pageOperationRef.current += 1;
    return { controller, operation: pageOperationRef.current };
  }, []);
  const currentPage = useCallback(
    (operation: number) => mountedRef.current && operation === pageOperationRef.current,
    [],
  );
  const getApi = useCallback(() => options.api ?? createBackupRecoveryApi(), [options.api]);
  const authToken = options.token;
  const authRole = options.role;
  const routePlanId = options.planId;
  const routeChanged = options.onRouteChange;
  const pollIntervalMs = options.pollIntervalMs;
  const ensureStepUpProof = options.ensureStepUpProof;
  const authTransitioningRef = useRef(options.authTransitioning === true);
  authTransitioningRef.current = options.authTransitioning === true;
  const sensitiveRuntime = useCallback(() => backupSensitiveRuntime(
    options.token,
    options.totpEnabled,
    options.authTransitioning,
  ), [options.authTransitioning, options.token, options.totpEnabled]);
  const noteSensitiveDenial = useCallback((denial: BackupSensitiveDenial) => {
    update((value) => ({ ...value, error: denial }));
  }, [update]);
  const openSensitive = useCallback((): number | null => {
    const runtime = sensitiveRuntime();
    const denial = backupSensitiveBlock(runtime);
    if (denial) {
      noteSensitiveDenial(denial);
      return null;
    }
    try {
      return beginBackupSensitiveAction(runtime);
    } catch (error) {
      const classified = backupSensitiveDenialFromError(error);
      if (classified) {
        noteSensitiveDenial(classified);
        return null;
      }
      throw error;
    }
  }, [noteSensitiveDenial, sensitiveRuntime]);
  const keyFactory = options.newIdempotencyKey;
  const cryptoSource = options.cryptoSource;
  const newKey = useCallback((endpoint: string) => {
    const value = keyFactory?.(endpoint) ?? `${endpoint}-${generateRecoveryGrantSecret(cryptoSource)}`;
    if (value.length < 16 || value.length > 256) throw new Error("invalid recovery idempotency key");
    return value;
  }, [cryptoSource, keyFactory]);

  const reconcileUnknown = useCallback(async (planId: string) => {
    if (authToken === null || authRole !== "admin" || authTransitioningRef.current) return;
    const generation = backupAuthGeneration();
    const { controller, operation } = begin();
    update((value) => ({ ...value, phase: "submission_unknown", error: null, writeGrant: null }));
    try {
      const lookup = await getApi().getControlledJob(authToken, planId, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (lookup.status !== "available" || lookup.value.jobId === null) return;
      const jobId = lookup.value.jobId;
      routeChanged({ planId, jobId }, { replace: true });
      const product = await getApi().getJob(authToken, jobId, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || product.value.id !== jobId || product.value.planId !== planId) return;
      update((value) => ({ ...value, phase: nextPhaseForJob(product.value), job: product.value, error: null,
        announcement: `job:${product.value.outcome}` }));
    } catch {
      // An unavailable or absent lookup never proves the original submission had no effect.
    }
  }, [authRole, authToken, begin, current, getApi, routeChanged, update]);

  const reconcileAuthorityUnknown = useCallback(async (planId: string) => {
    const previous = stateRef.current.plan;
    if (authToken === null || authRole !== "admin" || authTransitioningRef.current || previous?.id !== planId) return;
    const generation = backupAuthGeneration();
    const { controller, operation } = begin();
    try {
      const product = await getApi().getPlan(authToken, planId, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || !samePlanIntent(previous, product.value)) throw new Error("unavailable");
      const lookup = await getApi().getControlledJob(authToken, planId, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (lookup.status !== "available") throw new Error("unavailable");
      if (lookup.value.jobId !== null) {
        routeChanged({ planId, jobId: lookup.value.jobId }, { replace: true });
        update((value) => ({ ...value, phase: "submission_unknown", plan: product.value, error: null }));
        return;
      }
      if (product.value.state === "executed") {
        update((value) => ({ ...value, phase: "submission_unknown", plan: product.value, error: null }));
        return;
      }
      const attempt = unknownAuthorityRef.current;
      const recorded = attempt?.kind === "write" ? product.value.state === "authorized" :
        attempt?.kind === "override" && product.value.securityDecision === "admin_override" &&
          BigInt(product.value.revision) > BigInt(attempt.revision);
      update((value) => ({ ...value, plan: product.value,
        announcement: recorded ? "authority_recorded" : "authority_unconfirmed", error: null }));
    } catch {
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      update((value) => ({ ...value, announcement: null, error: "unavailable" }));
    }
  }, [authRole, authToken, begin, current, getApi, routeChanged, update]);

  const reconcileDeleteUnknown = useCallback(async (job: RecoveryJob) => {
    if (authToken === null || authRole !== "admin" || authTransitioningRef.current) return;
    const generation = backupAuthGeneration();
    const { controller, operation } = begin();
    update((value) => ({ ...value, phase: "authority_unknown", error: null }));
    try {
      const product = await getApi().getJob(authToken, job.id, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || product.value.id !== job.id || product.value.planId !== job.planId) return;
      const sameCheckpoint = product.value.deleteCheckpoint?.id === job.deleteCheckpoint?.id &&
        product.value.deleteCheckpoint?.attemptId === job.deleteCheckpoint?.attemptId;
      update((value) => ({ ...value, job: product.value,
        phase: sameCheckpoint ? "authority_unknown" : nextPhaseForJob(product.value), error: null }));
    } catch {
      // A failed read cannot resolve whether the authorization took effect.
    }
  }, [authRole, authToken, begin, current, getApi, update]);

  const reconcilePlan = useCallback(async (planId: string) => {
    if (authToken === null || authRole !== "admin" || !/^[0-9a-f]{32}$/.test(planId) || !pageVisible() || authTransitioningRef.current ||
      (["authority_unknown", "plan_stale", "replan_ready"].includes(stateRef.current.phase) && stateRef.current.plan?.id === planId) ||
      (["creating", "planning_unknown", "target"].includes(stateRef.current.phase) && stateRef.current.plan === null && stateRef.current.selection.length > 0)) return;
    const generation = backupAuthGeneration();
    const { controller, operation } = begin();
    try {
      const product = await getApi().getPlan(authToken, planId, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || product.value.id !== planId) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      try {
        const lookup = await getApi().getControlledJob(authToken, planId, controller.signal);
        if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
        if (lookup.status !== "available") {
          update((value) => ({ ...value, phase: "submission_unknown", plan: product.value, error: null }));
          return;
        }
        if (lookup.value.jobId !== null) {
          routeChanged({ planId, jobId: lookup.value.jobId }, { replace: true });
          update((value) => ({ ...value, phase: "submission_unknown", plan: product.value, error: null }));
          return;
        }
        update((value) => ({ ...value, phase: ["authorized", "executed"].includes(product.value.state)
          ? "submission_unknown" : ["canceled", "expired", "superseded"].includes(product.value.state)
            ? "replan_ready" : "target", plan: product.value, error: null }));
      } catch {
        if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
        update((value) => ({ ...value, phase: "submission_unknown", plan: product.value, error: null }));
      }
    } catch (error) {
      if (!current(operation) || (error instanceof Error && error.name === "AbortError")) return;
      const classified = classifyError(error);
      update((value) => ({ ...value, phase: classified === "not_found" ? "unavailable" : "error", error: classified }));
      if (classified === "not_found") routeChanged({ planId: null, jobId: null }, { replace: true });
    }
  }, [authRole, authToken, begin, current, getApi, routeChanged, update]);

  const reconcileJob = useCallback(async (jobId: string) => {
    if (authToken === null || authRole !== "admin" || !/^[0-9a-f]{32}$/.test(jobId) || !pageVisible() || authTransitioningRef.current) return;
    const generation = backupAuthGeneration();
    const { controller, operation } = begin();
    try {
      const product = await getApi().getJob(authToken, jobId, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available") {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      if (product.value.id !== jobId || (routePlanId !== undefined && product.value.planId !== routePlanId)) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      let recoveredPlan = stateRef.current.plan;
      if (recoveredPlan?.id !== product.value.planId) {
        const planProduct = await getApi().getPlan(authToken, product.value.planId, controller.signal);
        if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
        if (planProduct.status !== "available" || planProduct.value.id !== product.value.planId) {
          update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
          return;
        }
        recoveredPlan = planProduct.value;
      }
      update((value) => ({
        ...value,
        phase: value.phase === "authority_unknown" && value.job?.deleteCheckpoint?.id === product.value.deleteCheckpoint?.id &&
          value.job?.deleteCheckpoint?.attemptId === product.value.deleteCheckpoint?.attemptId
          ? "authority_unknown" : nextPhaseForJob(product.value),
        plan: recoveredPlan,
        job: product.value,
        error: null,
        announcement: value.job?.outcome === product.value.outcome ? value.announcement : `job:${product.value.outcome}`,
      }));
      if (shouldPoll(product.value) && pageVisible()) {
        timerRef.current = setTimeout(() => {
          timerRef.current = null;
          if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
          void reconcileJob(product.value.id);
        }, pollIntervalMs ?? 2_000);
      }
    } catch (error) {
      if (!current(operation) || (error instanceof Error && error.name === "AbortError")) return;
      const classified = classifyError(error);
      update((value) => ({ ...value, phase: classified === "not_found" ? "unavailable" : "error", error: classified }));
      if (classified === "not_found") routeChanged({ planId: null, jobId: null }, { replace: true });
    }
  }, [authRole, authToken, begin, current, getApi, pollIntervalMs, routeChanged, routePlanId, update]);

  const open = useCallback((refs: readonly AssetRef[], source: RecoverySourceContext, target: RecoveryTargetDraft | null = null) => {
    const selection = snapshotSelection(refs);
    if (!/^[0-9a-f]{32}$/.test(source.repositoryId) || !/^[0-9a-f]{32}$/.test(source.catalogGenerationId)) {
      throw new Error("invalid recovery source");
    }
    reset();
    update({ ...initialState(), phase: "target", selection, source: { ...source }, target });
  }, [reset, update]);

  const setTarget = useCallback((target: RecoveryTargetDraft) => {
    if (stateRef.current.phase !== "target" || !Number.isSafeInteger(target.targetNodeId) || target.targetNodeId <= 0 ||
      target.targetRootId.length === 0 || target.targetRootId.length > 32 ||
      (target.conflictPolicy === "exact_mirror" && target.targetMode !== "in_place")) {
      throw new Error("invalid recovery target");
    }
    // The wizard submits the selected target in the same event as this update.
    stateRef.current = { ...stateRef.current, target: { ...target }, error: null };
    update(stateRef.current);
  }, [update]);

  const createPlan = useCallback(async () => {
    const before = stateRef.current;
    if (creatingRef.current || authTransitioningRef.current) return;
    if (options.token === null || options.role !== "admin" || before.phase !== "target" || before.plan !== null ||
      before.source === null || before.target === null || before.selection.length === 0) throw new Error("recovery unavailable");
    const owner = Number(options.sessionKey);
    const recoveryPointId = before.selection[0]!.recoveryPointId;
    const previous = pendingPlan(owner, "controlled", recoveryPointId);
    if (previous) {
      update((value) => ({ ...value, phase: "planning_unknown", creation: previous, error: null }));
      return;
    }
    const generation = backupAuthGeneration();
    const creation = rememberPlan(owner, "controlled", newKey("create"), { ...before.source, recoveryPointId });
    creatingRef.current = true;
    const { controller, operation } = begin();
    const live = () => current(operation) && backupSensitiveCurrent(generation) && !authTransitioningRef.current;
    update((value) => ({ ...value, phase: "creating", creation, error: null }));
    let durablePlanId: string | null = null;
    try {
      const receipt = await getApi().createPlan(options.token, {
        repositoryId: before.source.repositoryId,
        recoveryPointId: before.selection[0]!.recoveryPointId,
        catalogGenerationId: before.source.catalogGenerationId,
        entryIds: before.selection.map((ref) => ref.entryId),
        ...before.target,
        idempotencyKey: creation.key,
        signal: controller.signal,
      });
      if (!live()) return;
      if (receipt.status !== "available") {
        update((value) => ({ ...value, phase: "planning_unknown", error: null }));
        return;
      }
      durablePlanId = receipt.value.planId;
      options.onRouteChange({ planId: durablePlanId, jobId: null }, { replace: false });
      forgetPlan(creation);
      const product = await getApi().getPlan(options.token, durablePlanId, controller.signal);
      if (!live()) return;
      if (product.status !== "available" || product.value.id !== durablePlanId || product.value.recoveryPointId !== recoveryPointId) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({ ...value, phase: "target", plan: product.value, announcement: "plan_created" }));
    } catch (error) {
      if (!live()) return;
      const unknown = durablePlanId === null && planCreationUncertain(error);
      if (!unknown) forgetPlan(creation);
      update((value) => ({ ...value, phase: unknown ? "planning_unknown" : "error",
        error: unknown ? null : classifyError(error) }));
    } finally {
      if (current(operation)) creatingRef.current = false;
    }
  }, [begin, current, getApi, newKey, options, update]);

  const runPreflight = useCallback(async () => {
    const before = stateRef.current;
    if (options.token === null || before.plan === null || !["target", "preflight_blocked"].includes(before.phase)) {
      throw new Error("recovery plan unavailable");
    }
    const { controller, operation } = begin();
    update((value) => ({ ...value, phase: "preflighting", error: null }));
    try {
      const product = await getApi().preflight(options.token, {
        planId: before.plan.id, expectedRevision: before.plan.revision, signal: controller.signal,
      });
      if (!current(operation)) return;
      if (product.status !== "available" || product.value.planId !== before.plan.id) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({
        ...value,
        phase: !product.value.persisted || (product.value.security.decision !== "block" && !product.value.eligible)
          ? "preflight_blocked" : product.value.security.decision === "block" ? "security" : "impact",
        plan: value.plan === null || product.value.planRevision === null ? value.plan : { ...value.plan, revision: product.value.planRevision },
        preflight: product.value,
        announcement: "preflight_complete",
      }));
    } catch (error) {
      if (!current(operation)) return;
      if (!isAmbiguous(error)) {
        if (error instanceof ApiError && error.status === 409) {
          update((value) => ({ ...value, phase: "plan_stale", error: null }));
        } else {
          update((value) => ({ ...value, phase: "error", error: classifyError(error) }));
        }
        return;
      }
      try {
        const reconciled = await getApi().getPlan(options.token, before.plan.id, controller.signal);
        if (!current(operation)) return;
        if (reconciled.status !== "available" || !samePlanIntent(before.plan, reconciled.value) ||
          reconciled.value.state !== "draft" || reconciled.value.revision !== before.plan.revision) {
          update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
          return;
        }
        update((value) => ({
          ...value,
          phase: "target",
          plan: reconciled.value,
          error: "unavailable",
          announcement: "preflight_retry_available",
        }));
      } catch {
        if (!current(operation)) return;
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
      }
    }
  }, [begin, current, getApi, options.token, update]);

  const retirePlanForRecheck = useCallback(async () => {
    const before = stateRef.current;
    if (authToken === null || authRole !== "admin" || authTransitioningRef.current || before.plan === null || retiringRef.current ||
      !["plan_stale", "authority_unknown", "submission_unknown"].includes(before.phase) || before.job !== null ||
      (before.phase === "submission_unknown" && before.plan.state !== "authorized")) return;
    retiringRef.current = true;
    const generation = backupAuthGeneration();
    const { controller, operation } = begin();
    let cancellationAttempted = false;
    try {
      const product = await getApi().getPlan(authToken, before.plan.id, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || !samePlanIntent(before.plan, product.value)) throw new Error("unavailable");
      const original = product.value;
      const lookup = await getApi().getControlledJob(authToken, original.id, controller.signal);
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (lookup.status !== "available") throw new Error("unavailable");
      if (lookup.value.jobId !== null) {
        routeChanged({ planId: original.id, jobId: lookup.value.jobId }, { replace: true });
        update((value) => ({ ...value, phase: "submission_unknown", plan: original, error: null }));
        return;
      }
      if (original.state === "executed" || (before.phase === "plan_stale" && original.state === "authorized")) {
        update((value) => ({ ...value, phase: "submission_unknown", plan: original, error: null }));
        return;
      }
      let retired = original;
      if (["draft", "preflight_ready", "authorized"].includes(original.state)) {
        cancellationAttempted = true;
        const canceled = await getApi().cancelPlan(authToken, {
          planId: original.id, expectedRevision: original.revision, signal: controller.signal,
        });
        if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
        if (canceled.status !== "available" || !samePlanIntent(original, canceled.value) || canceled.value.state !== "canceled") {
          throw new Error("unavailable");
        }
        retired = canceled.value;
      } else if (!["canceled", "expired", "superseded"].includes(original.state)) {
        throw new Error("unavailable");
      }
      clearSensitive();
      update((value) => ({ ...value, phase: "replan_ready", plan: retired, preflight: null, writeGrant: null,
        announcement: null, error: null }));
    } catch {
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (!cancellationAttempted) {
        update((value) => ({ ...value, error: "unavailable" }));
        return;
      }
      // Cancellation can race execution or its response can be lost. Only a durable canceled
      // plan permits replacement; an existing job always keeps its original handle.
      try {
        const product = await getApi().getPlan(authToken, before.plan.id, controller.signal);
        const lookup = await getApi().getControlledJob(authToken, before.plan.id, controller.signal);
        if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
        if (product.status !== "available" || !samePlanIntent(before.plan, product.value) || lookup.status !== "available") throw new Error("unavailable");
        if (lookup.value.jobId !== null) {
          routeChanged({ planId: before.plan.id, jobId: lookup.value.jobId }, { replace: true });
          update((value) => ({ ...value, phase: "submission_unknown", plan: product.value, error: null }));
        } else if (product.value.state === "canceled") {
          clearSensitive();
          update((value) => ({ ...value, phase: "replan_ready", plan: product.value, preflight: null, writeGrant: null,
            announcement: null, error: null }));
        } else {
          update((value) => ({ ...value, phase: "submission_unknown", plan: product.value, error: "unavailable" }));
        }
      } catch {
        if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
        update((value) => ({ ...value, error: "unavailable" }));
      }
    } finally {
      retiringRef.current = false;
    }
  }, [authRole, authToken, begin, clearSensitive, current, getApi, routeChanged, update]);

  const beginReplacement = useCallback(() => {
    const before = stateRef.current;
    if (before.phase !== "replan_ready" || before.selection.length === 0 || before.source === null || before.target === null) return;
    update((value) => ({ ...value, phase: "target", plan: null, preflight: null, error: null, announcement: null }));
  }, [update]);

  const authorizeWrite = useCallback(async (reason: string) => {
    const before = stateRef.current;
    const preflight = before.preflight;
    if (options.token === null || options.ensureStepUpProof === undefined || before.plan === null ||
      preflight?.preflightId === null || preflight?.preflightId === undefined || preflight.planRevision === null ||
      !preflight.eligible || before.phase !== "impact") {
      throw new Error("recovery preflight unavailable");
    }
    const generation = openSensitive();
    if (generation === null) return;
    let pending = pendingWriteRef.current;
    if (pending === null || pending.planId !== before.plan.id || pending.preflightId !== preflight.preflightId ||
      pending.expectedRevision !== before.plan.revision || pending.reason !== reason || pending.grant !== null) {
      const proofOperation = ++authorityProofRef.current;
      const proof = await options.ensureStepUpProof(STEP_UP_ACTIONS.assetRecover, { persist: false, reuseCached: false });
      if (!mountedRef.current || proofOperation !== authorityProofRef.current) return;
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      pending = {
        planId: before.plan.id,
        preflightId: preflight.preflightId,
        expectedRevision: before.plan.revision,
        reason,
        proof,
        idempotencyKey: newKey("write"),
        grantSecret: generateRecoveryGrantSecret(options.cryptoSource),
        grant: null,
      };
      pendingWriteRef.current = pending;
    }
    if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
    const { controller, operation } = begin();
    update((value) => ({ ...value, phase: "authorizing_write", error: null }));
    try {
      const product = await getApi().authorizeWrite(options.token, { ...pending, signal: controller.signal });
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || product.value.planId !== before.plan.id ||
          product.value.grant === null || product.value.operation !== "write_authorize") {
        clearSensitive();
        unknownAuthorityRef.current = { kind: "write", revision: before.plan.revision };
        update((value) => ({ ...value, phase: "authority_unknown", announcement: null, error: null }));
        return;
      }
      pending.grant = { ...product.value.grant };
      pendingWriteRef.current = pending;
      update((value) => ({
        ...value,
        phase: "impact",
        plan: value.plan === null ? null : { ...value.plan, revision: product.value.planRevision },
        writeGrant: { ...product.value.grant! },
        announcement: "write_authorized",
      }));
    } catch (error) {
      if (!current(operation)) return;
      const denial = backupSensitiveDenialFromError(error);
      if (denial) {
        noteSensitiveDenial(denial);
        return;
      }
      const ambiguous = isAmbiguous(error);
      clearSensitive();
      if (ambiguous) unknownAuthorityRef.current = { kind: "write", revision: before.plan.revision };
      update((value) => ({ ...value, phase: ambiguous ? "authority_unknown" : "error", announcement: null, error: ambiguous ? null : classifyError(error) }));
    }
  }, [begin, clearSensitive, current, getApi, newKey, noteSensitiveDenial, openSensitive, options, update]);

  const overrideSecurity = useCallback(async (
    findingCategory: RecoverySecurityFindingCategory,
    reason: string,
    confirmed: boolean,
  ) => {
    const before = stateRef.current;
    const preflight = before.preflight;
    if (!confirmed) throw new Error("security override confirmation required");
    if (options.token === null || options.ensureStepUpProof === undefined || before.plan === null || before.phase !== "security" ||
      preflight?.persisted !== true || preflight.preflightId === null || preflight.planRevision === null ||
      preflight.security.decision !== "block" ||
      !preflight.security.overridableCategories.includes(findingCategory)) {
      throw new Error("security finding is not overridable");
    }
    const generation = openSensitive();
    if (generation === null) return;
    let pending = pendingOverrideRef.current;
    if (pending === null || pending.planId !== before.plan.id || pending.preflightId !== preflight.preflightId ||
      pending.expectedRevision !== before.plan.revision || pending.findingCategory !== findingCategory ||
      pending.reason !== reason) {
      const proofOperation = ++authorityProofRef.current;
      const proof = await options.ensureStepUpProof(STEP_UP_ACTIONS.assetRecover, { persist: false, reuseCached: false });
      if (!mountedRef.current || proofOperation !== authorityProofRef.current) return;
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      pending = {
        planId: before.plan.id,
        preflightId: preflight.preflightId,
        expectedRevision: before.plan.revision,
        findingCategory,
        reason,
        proof,
        idempotencyKey: newKey("override"),
      };
      pendingOverrideRef.current = pending;
    }
    if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
    const { controller, operation } = begin();
    update((value) => ({ ...value, phase: "security", error: null }));
    try {
      const product = await getApi().overrideSecurity(options.token, { ...pending, signal: controller.signal });
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || product.value.operation !== "security_override" ||
        product.value.planId !== before.plan.id || product.value.grant !== null) {
        pendingOverrideRef.current = null;
        unknownAuthorityRef.current = { kind: "override", revision: before.plan.revision };
        update((value) => ({ ...value, phase: "authority_unknown", announcement: null, error: null }));
        return;
      }
      pendingOverrideRef.current = null;
      const remainingReasons = preflight.reasons.filter((item) => item !== "security_blocked");
      const eligible = remainingReasons.length === 0;
      update((value) => ({
        ...value,
        phase: eligible ? "impact" : "preflight_blocked",
        plan: value.plan === null ? null : {
          ...value.plan, revision: product.value.planRevision, securityDecision: "admin_override",
        },
        preflight: value.preflight === null ? null : {
          ...value.preflight,
          eligible,
          reasons: remainingReasons,
          security: { ...value.preflight.security, decision: "admin_override" },
        },
        announcement: "security_overridden",
      }));
    } catch (error) {
      if (!current(operation)) return;
      const denial = backupSensitiveDenialFromError(error);
      if (denial) {
        noteSensitiveDenial(denial);
        return;
      }
      const ambiguous = isAmbiguous(error);
      pendingOverrideRef.current = null;
      if (ambiguous) unknownAuthorityRef.current = { kind: "override", revision: before.plan.revision };
      update((value) => ({ ...value, phase: ambiguous ? "authority_unknown" : "error", announcement: null, error: ambiguous ? null : classifyError(error) }));
    }
  }, [begin, current, getApi, newKey, noteSensitiveDenial, openSensitive, options, update]);

  const execute = useCallback(async () => {
    const before = stateRef.current;
    const pending = pendingWriteRef.current;
    if (options.token === null || options.ensureStepUpProof === undefined || before.plan === null || before.phase !== "impact" ||
      before.preflight?.preflightId === null || before.preflight?.preflightId === undefined || pending?.grant === null ||
      pending === null) throw new Error("write authority unavailable");
    const generation = openSensitive();
    if (generation === null) return;
    const lookupRun = begin();
    update((value) => ({ ...value, phase: "executing", error: null }));
    try {
      const lookup = await getApi().getControlledJob(options.token, before.plan.id, lookupRun.controller.signal);
      if (!current(lookupRun.operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (lookup.status !== "available") {
        update((value) => ({ ...value, phase: "impact", error: "unavailable" }));
        return;
      }
      if (lookup.value.jobId !== null) {
        clearSensitive();
        options.onRouteChange({ planId: before.plan.id, jobId: lookup.value.jobId }, { replace: true });
        update((value) => ({ ...value, phase: "submission_unknown", writeGrant: null }));
        return;
      }
    } catch {
      if (current(lookupRun.operation) && backupSensitiveCurrent(generation) && !authTransitioningRef.current) {
        update((value) => ({ ...value, phase: "impact", error: "unavailable" }));
      }
      return;
    }
    let executePending = pendingExecuteRef.current;
    if (executePending === null || executePending.planId !== before.plan.id ||
      executePending.preflightId !== before.preflight.preflightId ||
      executePending.expectedRevision !== before.plan.revision || executePending.grantId !== pending.grant.id) {
      const proofOperation = ++authorityProofRef.current;
      let proof: string;
      try {
        proof = await options.ensureStepUpProof(STEP_UP_ACTIONS.assetRecover, { persist: false, reuseCached: false });
      } catch (error) {
        if (current(lookupRun.operation) && backupSensitiveCurrent(generation) && !authTransitioningRef.current) {
          update((value) => ({ ...value, phase: "impact" }));
        }
        throw error;
      }
      if (!mountedRef.current || proofOperation !== authorityProofRef.current) return;
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      executePending = {
        planId: before.plan.id,
        preflightId: before.preflight.preflightId,
        expectedRevision: before.plan.revision,
        grantId: pending.grant.id,
        proof,
        idempotencyKey: newKey("execute"),
      };
      pendingExecuteRef.current = executePending;
    }
    if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
    const { controller, operation } = begin();
    update((value) => ({ ...value, phase: "executing", error: null }));
    let durableJobId: string | null = null;
    try {
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      const product = await getApi().execute(options.token, {
        planId: executePending.planId,
        expectedRevision: executePending.expectedRevision,
        preflightId: executePending.preflightId,
        grantId: executePending.grantId,
        grantSecret: pending.grantSecret,
        proof: executePending.proof,
        idempotencyKey: executePending.idempotencyKey,
        signal: controller.signal,
      });
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || product.value.planId !== before.plan.id ||
          product.value.operation !== "execute" || product.value.jobId === null) {
        clearSensitive();
        await reconcileUnknown(before.plan.id);
        return;
      }
      durableJobId = product.value.jobId;
      options.onRouteChange({ planId: before.plan.id, jobId: durableJobId }, { replace: false });
      clearSensitive();
      update((value) => ({ ...value, phase: "progress", writeGrant: null, announcement: "job_created" }));
      const loaded = await getApi().getJob(options.token, durableJobId, controller.signal);
      if (!current(operation)) return;
      if (loaded.status !== "available" || loaded.value.id !== durableJobId || loaded.value.planId !== before.plan.id) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({
        ...value, phase: nextPhaseForJob(loaded.value), job: loaded.value, writeGrant: null,
        announcement: `job:${loaded.value.outcome}`,
      }));
    } catch (error) {
      if (!current(operation)) return;
      const denial = backupSensitiveDenialFromError(error);
      if (denial) {
        noteSensitiveDenial(denial);
        return;
      }
      if (durableJobId !== null) {
        clearSensitive();
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable", writeGrant: null }));
        return;
      }
      const ambiguous = isAmbiguous(error);
      clearSensitive();
      if (ambiguous) await reconcileUnknown(before.plan.id);
      else update((value) => ({ ...value, phase: "error", error: classifyError(error), writeGrant: null }));
    }
  }, [begin, clearSensitive, current, getApi, newKey, noteSensitiveDenial, openSensitive, options, reconcileUnknown, update]);

  const authorizeExactMirrorDelete = useCallback(async (reason: string, confirmed: boolean) => {
    const before = stateRef.current;
    const checkpoint = before.job?.deleteCheckpoint;
    if (!confirmed || options.token === null || options.ensureStepUpProof === undefined || before.job === null ||
      before.plan === null || before.phase !== "delete_authorization" || checkpoint == null || before.job.targetMode !== "in_place") {
      throw new Error("delete confirmation unavailable");
    }
    const generation = openSensitive();
    if (generation === null) return;
    let pending = pendingDeleteRef.current;
    if (pending === null || pending.jobId !== before.job.id || pending.planId !== before.plan.id ||
      pending.checkpointId !== checkpoint.id || pending.attemptId !== checkpoint.attemptId ||
      pending.expectedRevision !== checkpoint.expectedPlanRevision || pending.reason !== reason) {
      const proofOperation = ++authorityProofRef.current;
      const proof = await options.ensureStepUpProof(STEP_UP_ACTIONS.assetRecover, { persist: false, reuseCached: false });
      if (!mountedRef.current || proofOperation !== authorityProofRef.current) return;
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      pending = {
        jobId: before.job.id,
        planId: before.plan.id,
        checkpointId: checkpoint.id,
        attemptId: checkpoint.attemptId,
        expectedRevision: checkpoint.expectedPlanRevision,
        reason,
        proof,
        idempotencyKey: newKey("delete"),
        grantSecret: generateRecoveryGrantSecret(options.cryptoSource),
      };
      pendingDeleteRef.current = pending;
    }
    if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
    const { controller, operation } = begin();
    update((value) => ({ ...value, phase: "delete_authorization", error: null }));
    try {
      const product = await getApi().authorizeExactMirrorDelete(options.token, { ...pending, signal: controller.signal });
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || product.value.operation !== "exact_mirror_delete_authorize" ||
        product.value.jobId !== before.job.id) {
        pendingDeleteRef.current = null;
        await reconcileDeleteUnknown(before.job);
        return;
      }
      pendingDeleteRef.current = null;
      update((value) => ({
        ...value,
        phase: "progress",
        job: value.job === null ? null : { ...value.job, deleteCheckpoint: null },
        announcement: "delete_authorized",
      }));
    } catch (error) {
      if (!current(operation)) return;
      const denial = backupSensitiveDenialFromError(error);
      if (denial) {
        noteSensitiveDenial(denial);
        return;
      }
      const ambiguous = isAmbiguous(error);
      pendingDeleteRef.current = null;
      if (ambiguous) await reconcileDeleteUnknown(before.job);
      else update((value) => ({ ...value, phase: "error", error: classifyError(error) }));
    }
  }, [begin, current, getApi, newKey, noteSensitiveDenial, openSensitive, options, reconcileDeleteUnknown, update]);

  const loadJobItems = useCallback(async (page: number, pageSize = 25) => {
    const job = stateRef.current.job;
    if (options.token === null || job === null) throw new Error("recovery job unavailable");
    const { controller, operation } = beginPage();
    try {
      const product = await getApi().getJobItems(options.token, { jobId: job.id, page, pageSize, signal: controller.signal });
      if (!currentPage(operation)) return;
      if (product.status !== "available" || product.value.jobId !== job.id) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({ ...value, itemPage: product.value, error: null }));
    } catch (error) {
      if (!currentPage(operation) || (error instanceof Error && error.name === "AbortError")) return;
      update((value) => ({ ...value, error: classifyError(error) }));
    }
  }, [beginPage, currentPage, getApi, options.token, update]);

  const loadJobResults = useCallback(async (page: number, pageSize = 25) => {
    const job = stateRef.current.job;
    if (options.token === null || job === null || job.targetMode !== "isolated" || job.resultSet?.lifecycle !== "ready") {
      throw new Error("recovery results unavailable");
    }
    const { controller, operation } = beginPage();
    try {
      const product = await getApi().getJobResults(options.token, { jobId: job.id, page, pageSize, signal: controller.signal });
      if (!currentPage(operation)) return;
      if (product.status !== "available" || product.value.jobId !== job.id ||
        product.value.resultSet.id !== job.resultSet.id) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({ ...value, resultPage: product.value, error: null }));
    } catch (error) {
      if (!currentPage(operation) || (error instanceof Error && error.name === "AbortError")) return;
      update((value) => ({ ...value, error: classifyError(error) }));
    }
  }, [beginPage, currentPage, getApi, options.token, update]);

  const retainResults = useCallback(async (requestedDeadline: string) => {
    const job = stateRef.current.job;
    if (authToken === null || ensureStepUpProof === undefined || job === null ||
      job.targetMode !== "isolated" || job.resultSet?.lifecycle !== "ready") {
      throw new Error("recovery results unavailable");
    }
    const generation = openSensitive();
    if (generation === null) return;
    const proofOperation = ++authorityProofRef.current;
    const proof = await ensureStepUpProof(STEP_UP_ACTIONS.recoveryResultRetain, {
      persist: false, reuseCached: false,
    });
    if (!mountedRef.current || proofOperation !== authorityProofRef.current) return;
    if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
    const { controller, operation } = begin();
    try {
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      const product = await getApi().retainResults(authToken, {
        jobId: job.id, expectedRevision: job.revision, requestedDeadline, proof, signal: controller.signal,
      });
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available" || product.value.jobId !== job.id ||
        product.value.resultSetId !== job.resultSet.id) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({
        ...value,
        job: value.job === null || value.job.resultSet === null ? value.job : {
          ...value.job,
          revision: product.value.jobRevision,
          plaintextDeadline: product.value.plaintextDeadline,
          resultSet: {
            ...value.job.resultSet,
            plaintextDeadline: product.value.plaintextDeadline,
            hardDeadline: product.value.hardDeadline,
          },
        },
        error: null,
        announcement: "results_retained",
      }));
    } catch (error) {
      if (!current(operation)) return;
      const denial = backupSensitiveDenialFromError(error);
      if (denial) {
        noteSensitiveDenial(denial);
        return;
      }
      if (!isAmbiguous(error)) {
        update((value) => ({ ...value, error: classifyError(error) }));
        return;
      }
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      try {
        const reconciled = await getApi().getJob(authToken, job.id, controller.signal);
        if (!current(operation)) return;
        if (reconciled.status !== "available" || reconciled.value.id !== job.id ||
          reconciled.value.resultSet?.id !== job.resultSet.id) throw new Error("recovery unavailable");
        update((value) => ({
          ...value,
          job: reconciled.value,
          phase: nextPhaseForJob(reconciled.value),
          error: null,
          announcement: "results_reconciled",
        }));
      } catch {
        if (!current(operation)) return;
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
      }
    }
  }, [authToken, begin, current, ensureStepUpProof, getApi, noteSensitiveDenial, openSensitive, update]);

  const downloadResult = useCallback(async (resultId: string) => {
    const before = stateRef.current;
    const job = before.job;
    if (options.token === null || options.ensureStepUpProof === undefined || job === null ||
      job.targetMode !== "isolated" || job.resultSet?.lifecycle !== "ready" ||
      before.resultPage?.items.some((item) => item.id === resultId) !== true) {
      throw new Error("recovery result unavailable");
    }
    const generation = openSensitive();
    if (generation === null) return;
    const proofOperation = ++authorityProofRef.current;
    const proof = await options.ensureStepUpProof(STEP_UP_ACTIONS.recoveryResultDownload, {
      persist: false, reuseCached: false,
    });
    if (!mountedRef.current || proofOperation !== authorityProofRef.current) return;
    if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
    const { controller, operation } = begin();
    try {
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      const product = await getApi().issueResultDownloadTicket(options.token, {
        jobId: job.id, resultId, proof, signal: controller.signal,
      });
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (product.status !== "available") {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({ ...value, ticket: product.value, error: null }));
      if (options.onDownloadTicket) {
        options.onDownloadTicket(product.value);
        update((value) => ({ ...value, announcement: "download_handoff" }));
      }
    } catch (error) {
      if (!current(operation) || !backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      const denial = backupSensitiveDenialFromError(error);
      update((value) => ({ ...value, error: denial ?? classifyError(error) }));
    } finally {
      if (current(operation) && backupSensitiveCurrent(generation) && !authTransitioningRef.current) {
        update((value) => ({ ...value, ticket: null }));
      }
    }
  }, [begin, current, getApi, openSensitive, options, update]);

  const cleanupResults = useCallback(async () => {
    const job = stateRef.current.job;
    if (options.token === null || job === null || job.targetMode !== "isolated" || job.resultSet === null ||
      (job.resultSet.lifecycle !== "ready" && job.resultSet.lifecycle !== "cleanup_failed")) {
      throw new Error("recovery results unavailable");
    }
    const { controller, operation } = begin();
    try {
      const product = await getApi().cleanupResults(options.token, {
        jobId: job.id, expectedRevision: job.revision, signal: controller.signal,
      });
      if (!current(operation)) return;
      if (product.status !== "available" || product.value.jobId !== job.id ||
        product.value.resultSetId !== job.resultSet.id) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({
        ...value,
        job: value.job === null || value.job.resultSet === null ? value.job : {
          ...value.job,
          resultSet: { ...value.job.resultSet, lifecycle: product.value.lifecycle },
        },
        resultPage: null,
        phase: "result",
        error: null,
        announcement: "cleanup_scheduled",
      }));
    } catch (error) {
      if (!current(operation)) return;
      if (!isAmbiguous(error)) {
        update((value) => ({ ...value, error: classifyError(error) }));
        return;
      }
      try {
        const reconciled = await getApi().getJob(options.token, job.id, controller.signal);
        if (!current(operation)) return;
        if (reconciled.status !== "available" || reconciled.value.id !== job.id ||
          reconciled.value.resultSet?.id !== job.resultSet.id) throw new Error("recovery unavailable");
        update((value) => ({
          ...value,
          job: reconciled.value,
          resultPage: reconciled.value.resultSet?.lifecycle === "ready" ? value.resultPage : null,
          phase: nextPhaseForJob(reconciled.value),
          error: null,
          announcement: "cleanup_reconciled",
        }));
      } catch {
        if (!current(operation)) return;
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
      }
    }
  }, [begin, current, getApi, options.token, update]);

  const cancelRecovery = useCallback(async () => {
    const before = stateRef.current;
    if (options.token === null || (before.job === null && before.plan === null)) {
      throw new Error("recovery cancellation unavailable");
    }
    clearSensitive();
    const { controller, operation } = begin();
    try {
      if (before.job !== null) {
        const product = await getApi().cancelJob(options.token, {
          jobId: before.job.id, expectedRevision: before.job.revision, signal: controller.signal,
        });
        if (!current(operation)) return;
        if (product.status !== "available" || product.value.id !== before.job.id) {
          update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
          return;
        }
        update((value) => ({
          ...value,
          phase: nextPhaseForJob(product.value),
          job: product.value,
          error: null,
          announcement: `job:${product.value.outcome}`,
        }));
        return;
      }
      const plan = before.plan!;
      const product = await getApi().cancelPlan(options.token, {
        planId: plan.id, expectedRevision: plan.revision, signal: controller.signal,
      });
      if (!current(operation)) return;
      if (product.status !== "available" || product.value.id !== plan.id) {
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
        return;
      }
      update((value) => ({ ...value, phase: "verification", plan: product.value, error: null, announcement: "plan_canceled" }));
    } catch (error) {
      if (!current(operation)) return;
      if (!isAmbiguous(error)) {
        update((value) => ({ ...value, phase: "error", error: classifyError(error) }));
        return;
      }
      try {
        if (before.job !== null) {
          const reconciled = await getApi().getJob(options.token, before.job.id, controller.signal);
          if (!current(operation)) return;
          if (reconciled.status !== "available") throw new Error("recovery unavailable");
          update((value) => ({
            ...value,
            phase: nextPhaseForJob(reconciled.value),
            job: reconciled.value,
            error: null,
            announcement: `job:${reconciled.value.outcome}`,
          }));
          return;
        }
        const reconciled = await getApi().getPlan(options.token, before.plan!.id, controller.signal);
        if (!current(operation)) return;
        if (reconciled.status !== "available") throw new Error("recovery unavailable");
        update((value) => ({
          ...value, phase: reconciled.value.state === "canceled" ? "verification" : "target",
          plan: reconciled.value, error: null,
        }));
      } catch {
        if (!current(operation)) return;
        update((value) => ({ ...value, phase: "unavailable", error: "unavailable" }));
      }
    }
  }, [begin, clearSensitive, current, getApi, options.token, update]);

  const routeContextBinding = JSON.stringify([
    options.token, backupAuthGeneration(),
    options.sessionKey ?? "",
    options.contextKey ?? "",
    options.role ?? "",
    options.planId ?? "",
    options.jobId ?? "",
  ]);
  const priorRouteContextRef = useRef(routeContextBinding);
  useEffect(() => {
    if (priorRouteContextRef.current === routeContextBinding) return;
    priorRouteContextRef.current = routeContextBinding;
    reset();
  }, [reset, routeContextBinding]);

  useEffect(() => {
    if (options.authTransitioning) {
      clearWork();
      return;
    }
    const planId = options.planId;
    if (planId === undefined || options.jobId !== undefined) return;
    if (pageVisible()) void reconcilePlan(planId);
    const visibilityChanged = () => {
      if (stateRef.current.phase === "creating" || stateRef.current.phase === "planning_unknown") return;
      if (!pageVisible() || authTransitioningRef.current) {
        clearWork();
        operationRef.current += 1;
        return;
      }
      void reconcilePlan(planId);
    };
    document.addEventListener("visibilitychange", visibilityChanged);
    return () => document.removeEventListener("visibilitychange", visibilityChanged);
  }, [clearWork, options.authTransitioning, options.jobId, options.planId, reconcilePlan, routeContextBinding]);

  useEffect(() => {
    if (options.authTransitioning) {
      clearWork();
      return;
    }
    const jobId = options.jobId;
    if (jobId === undefined) return;
    if (pageVisible()) void reconcileJob(jobId);
    const visibilityChanged = () => {
      if (!pageVisible() || authTransitioningRef.current) {
        clearWork();
        operationRef.current += 1;
        return;
      }
      const job = stateRef.current.job;
      if (job?.id === jobId && job.workspaceCleanup) return;
      void reconcileJob(jobId);
    };
    document.addEventListener("visibilitychange", visibilityChanged);
    return () => document.removeEventListener("visibilitychange", visibilityChanged);
  }, [clearWork, options.authTransitioning, options.jobId, reconcileJob, routeContextBinding]);

  const cleanupJobId = state.job?.workspaceCleanup &&
    state.job.workspaceCleanup.status !== "cleaned" &&
    state.job.workspaceCleanup.status !== "stopped"
    ? state.job.id : null;
  useEffect(() => {
    const job = stateRef.current.job;
    if (!job || job.id !== cleanupJobId || job.id !== options.jobId || authRole !== "admin" ||
      authToken === null || options.authTransitioning) return;
    return observeWorkspaceCleanup(job, authToken, getApi(), (workspaceCleanup) => {
      update((value) => value.job?.id === job.id && value.job.planId === job.planId
        ? { ...value, job: { ...value.job, workspaceCleanup } } : value);
    });
  }, [authRole, authToken, cleanupJobId, getApi, options.authTransitioning, options.jobId, routeContextBinding, update]);

  useEffect(() => {
    // StrictMode runs cleanup then setup again on the same instance; setup must restore the flag
    // or every later result guard (`current`, `currentPage`, authority proofs) stays closed.
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      operationRef.current += 1;
      clearWork();
      clearSensitive();
    };
  }, [clearSensitive, clearWork]);

  return {
    state,
    open,
    setTarget,
    createPlan,
    runPreflight,
    retirePlanForRecheck,
    beginReplacement,
    overrideSecurity,
    authorizeWrite,
    execute,
    checkSubmission: () => {
      if (stateRef.current.phase === "submission_unknown" && stateRef.current.plan !== null) {
        void reconcileUnknown(stateRef.current.plan.id);
      } else if (stateRef.current.phase === "authority_unknown" && stateRef.current.job?.deleteCheckpoint) {
        void reconcileDeleteUnknown(stateRef.current.job);
      } else if (stateRef.current.phase === "authority_unknown" && stateRef.current.plan !== null) {
        void reconcileAuthorityUnknown(stateRef.current.plan.id);
      }
    },
    authorizeExactMirrorDelete,
    loadJobItems,
    loadJobResults,
    retainResults,
    downloadResult,
    cleanupResults,
    cancelRecovery,
    dismiss: () => {
      if (stateRef.current.phase !== "creating") return reset();
      operationRef.current += 1;
      clearWork();
      creatingRef.current = false;
      update((value) => ({ ...value, phase: "planning_unknown" }));
    },
  };
}
