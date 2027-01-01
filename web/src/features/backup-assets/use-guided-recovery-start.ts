import { useCallback, useEffect, useRef, useState } from "react";

import { useAuth } from "@/context/auth-context.hooks";
import {
  createBackupRecoveryApi,
  generateRecoveryGrantSecret,
  sameDatabaseTarget,
  type RecoveryDatabaseTarget,
  type RecoveryPlan,
  type RecoveryPreflight,
  type RecoveryProduct,
} from "@/lib/api/backup-recovery-api";
import { ApiError, getAuthSessionGeneration, type SessionExpiryReturn } from "@/lib/api/core";
import { guidedAbsoluteLeaf, isGuidedAbsoluteDestination } from "@/lib/api/guided-destination";
import {
  createGuidedRecoveryApi,
  readGuidedPreflight,
  type GuidedDatabaseScope,
  type GuidedIntentInput,
  type GuidedLaunchOptions,
  type GuidedPlanTarget,
  type GuidedStartReceipt,
} from "@/lib/api/guided-recovery-api";
import { createGuidedLaunchPreviewApi, type GuidedLaunchPreview } from "@/lib/api/guided-launch-preview-api";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import {
  canCheckCancellation,
  forgetPlan,
  markSplitRefused,
  matchesPlanTargets,
  pendingPlan,
  planCreationUncertain,
  rememberPlan,
  type PlanRequest,
} from "./recovery-plan-requests";
import type { GuidedResume } from "./plan-receipt";
import { reconcilePlanReceipt } from "./plan-receipt-read";

import {
  backupSensitiveBlock,
  backupSensitiveCurrent,
  backupSensitiveDenialFromError,
  backupSensitiveRuntime,
  beginBackupSensitiveAction,
  type BackupSensitiveDenial,
} from "./backup-sensitive-runtime";
import {
  guidedPreflightBlock,
  guidedSourceKey,
  type GuidedBlockReason,
  type GuidedRecoveryRoute,
  type GuidedRecoverySource,
} from "./guided-recovery-model";

export type GuidedLaunchLoad =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ready"; options: GuidedLaunchOptions }
  | { status: "empty_recovery_tree" }
  | { status: "error" };

type SettledLaunch = { key: string; load: Extract<GuidedLaunchLoad, { status: "ready" | "empty_recovery_tree" | "error" }> };

/**
 * Asks the server whether this exact source selection can be started automatically. Source-only and
 * read-only: it never touches the target. Re-reads for every new source, session or retry.
 */
export function useGuidedLaunchOptions(source: GuidedRecoverySource, enabled: boolean) {
  const { token } = useAuth();
  const [attempt, setAttempt] = useState(0);
  const generation = getAuthSessionGeneration();
  const key = enabled && token !== null
    ? JSON.stringify([generation, token, guidedSourceKey(source), attempt])
    : null;
  const [settled, setSettled] = useState<SettledLaunch | null>(null);

  useEffect(() => {
    if (key === null || token === null) return;
    const controller = new AbortController();
    const live = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    createGuidedRecoveryApi().getLaunchOptions(token, { ...source, signal: controller.signal }).then(
      (product) => {
        if (!live()) return;
        setSettled({
          key,
          load: product.status === "available" ? { status: "ready", options: product.value } : { status: "error" },
        });
      },
      (error) => {
        if (!live()) return;
        setSettled({
          key,
          load: error instanceof ApiError && error.status === 409 && classifyConflict(error) === "empty_recovery_tree"
            ? { status: "empty_recovery_tree" }
            : { status: "error" },
        });
      },
    );
    return () => controller.abort();
    // `token` and `generation` are part of `key`.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  const retry = useCallback(() => setAttempt((value) => value + 1), []);
  let load: GuidedLaunchLoad = { status: "idle" };
  if (key !== null) load = settled?.key === key ? settled.load : { status: "loading" };
  return { load, retry };
}

/**
 * `scanning`: plan creation is waiting for the selection's malware scan; it continues on its own until the server
 * answers with a plan, a terminal outcome or an error, or the owner cancels. `previewing`: reading what the target
 * reports about starting the application; read-only.
 */
export type GuidedStartStep = "planning" | "scanning" | "checking" | "previewing" | "verifying" | "starting";

/** How the restore finishes: files only, or files then the application started by the chosen manager. */
export type GuidedFinish = "files" | "engine" | "compose";

/**
 * `skipped`: the selection cannot be started automatically, so nothing was asked. `not_checked`: whether it can be
 * started could not be read, so nothing was asked either. `unknown`: the preview failed or was unusable; nothing is
 * inferred from it and starting is not offered until a retry succeeds.
 */
export type GuidedPreviewLoad =
  | { status: "skipped" }
  | { status: "not_checked" }
  | { status: "loading" }
  | { status: "ready"; preview: GuidedLaunchPreview }
  | { status: "unknown" };

/** The checked, not yet authorized request the owner confirms. Nothing has been written to the target. */
export interface GuidedReview {
  planId: string;
  /** Exact items and bytes the checked plan writes. */
  estimatedItems: number;
  estimatedBytes: number;
  /**
   * Local epoch ms until which this check holds, from the server's own check window (so independent of clock skew);
   * null when the server did not report one.
   */
  validUntil: number | null;
  preview: GuidedPreviewLoad;
  clusterOnly?: boolean;
  /** Present only for a split restore whose database target was confirmed by the server plan and preflight. */
  databaseTarget?: RecoveryDatabaseTarget;
  /** Present only for a split restore whose application absolute path was confirmed by the server plan and preflight. */
  applicationAbsoluteDestination?: string;
}

/**
 * What the owner may choose. Split restores allow only Compose with database import and start once the preview
 * confirms Compose without port or architecture issues (never downgrading to Engine or files only). For single-
 * machine restores, a confirmed port conflict or target architecture mismatch allows no start at all.
 */
export function guidedFinishOptions(review: GuidedReview): GuidedFinish[] {
  const { preview } = review;
  if (review.databaseTarget !== undefined) {
    if (preview.status !== "ready") return [];
    if (
      !preview.preview.composeAvailable ||
      preview.preview.portsAvailable === false ||
      preview.preview.platformCompatible === false ||
      preview.preview.applicationPorts === undefined
    ) {
      return [];
    }
    return ["compose"];
  }
  switch (preview.status) {
    case "ready":
      if (preview.preview.portsAvailable === false || preview.preview.platformCompatible === false) return ["files"];
      return preview.preview.composeAvailable ? ["compose", "engine", "files"] : ["engine", "files"];
    case "unknown":
    case "loading":
      return ["engine", "files"];
    case "skipped":
    case "not_checked":
      return ["files"];
  }
}

/** Compose where confirmed, else Engine on a clean preview; anything uncertain defaults to files only. */
export function guidedDefaultFinish(review: GuidedReview): GuidedFinish | null {
  if (review.databaseTarget !== undefined) return guidedFinishOptions(review)[0] ?? null;
  return review.preview.status === "ready" ? guidedFinishOptions(review)[0]! : "files";
}

export type GuidedStartError =
  | "forbidden"
  | "not_found"
  | "invalid"
  | "conflict"
  | "rate_limited"
  | "unavailable"
  | "invalid_response"
  | "verification_incomplete"
  | "preflight_unavailable"
  /** The recovery point was committed without the source proof guided restore requires; terminal for it. */
  | "source_proof_missing"
  | "guided_scan_failed"
  | "pg_role_blocked"
  | "target_permission"
  | "target_protected"
  | "empty_recovery_tree"
  | "selection_limit"
  | "guided_scan_limit"
  | "split_target_unavailable"
  | BackupSensitiveDenial;

export type GuidedStartState =
  | { status: "idle"; retirement?: "offered" | "checking" | "not_sent" | "unknown" | "retired" }
  /** `review`/`finish`: the confirmed summary while that confirmation is being verified and sent. */
  | { status: "running"; step: GuidedStartStep; review?: GuidedReview; finish?: GuidedFinish; databaseScope?: GuidedDatabaseScope }
  | { status: "blocked"; reasons: GuidedBlockReason[] }
  | { status: "planning_unknown"; reason?: "split_target_drift" }
  /** Checked and waiting for the owner's explicit choice; `expired` once the check window has passed. */
  | { status: "review"; review: GuidedReview; expired: boolean }
  /** `retryInSeconds` (rate limited only): Start stays unavailable until it passes, then the state returns to idle. */
  | {
      status: "error";
      error: GuidedStartError;
      retryInSeconds?: number;
      retirement?: "offered" | "checking" | "not_sent" | "unknown";
    }
  /**
   * Start was sent but no job is confirmed: `noJobYet` means the last read found none, which still does not
   * prove the Start had no effect. Only ever resolved by reading the guided job; never resent.
   */
  | { status: "unknown"; planId: string; checking: boolean; noJobYet: boolean }
  | { status: "accepted"; planId: string; jobId: string };

/**
 * How the owner learns about one Start. Post-send callbacks keep firing for the same session even after the
 * owner unmounted (the Start itself is never cancelled), so owners must ignore handles they no longer own.
 */
export interface GuidedStartRouting {
  /**
   * Called after Start was sent: `{ planId, jobId }` once accepted, or `{ planId, jobId: null }` when the
   * outcome could not be confirmed (read it back through the plan's guided job only).
   */
  onRouteChange: (route: GuidedRecoveryRoute) => void;
  /**
   * Called synchronously right before the one Start request is issued, so the owner can persist the opaque
   * plan handle first. Throwing cancels the Start. The returned login return applies only if that Start's 401
   * expires the session.
   */
  onBeforeDispatch?: (planId: string) => SessionExpiryReturn | void;
  /** The sent Start provably created nothing (400/401/403/429); the handle from `onBeforeDispatch` is void. */
  onDispatchRejected?: (planId: string) => void;
}

/**
 * Where to restore: a folder under a registered root, or (on a node without registered roots) one absolute
 * path whose last component is the new folder. The plan binds the path; intent and Start carry its leaf.
 */
export type GuidedStartTarget =
  | { kind: "root"; rootId: string; destination: string }
  | { kind: "path"; absoluteDestination: string };

export interface GuidedStartRequest {
  source: GuidedRecoverySource;
  targetNodeId: number;
  target: GuidedStartTarget;
  /** Optional separate PostgreSQL node and absolute destination; omitted for single-machine recovery. */
  databaseTarget?: RecoveryDatabaseTarget;
  /** What the source's launch options said; only `supported` reads the launch preview. */
  launch: "supported" | "unsupported" | "unknown" | "postgres_cluster";
}

/** What the review binds: the exact checked plan revision and preflight, and the destination leaf to send. */
interface PendingConfirmation {
  planId: string;
  planRevision: string;
  preflightId: string;
  destination: string;
  databaseTarget?: RecoveryDatabaseTarget;
}

interface PlanCache {
  binding: string;
  receipt?: PlanRequest;
  idempotencyKey: string;
  plan: RecoveryPlan | null;
}

/** Only an exact closed 409 reason with no parameters gets a specialized message. */
export function classifyConflict(error: ApiError): GuidedStartError {
  if (error.httpStatus !== undefined && error.httpStatus !== 409) return "conflict";
  const reason: unknown = (error.detail as { data?: { reason?: unknown } | null } | null | undefined)?.data?.reason;
  if (typeof reason !== "object" || reason === null || Array.isArray(reason)) return "conflict";
  const { code, params, ...rest } = reason as { code?: unknown; params?: unknown };
  if (Object.keys(rest).length > 0 || (params !== undefined &&
    (typeof params !== "object" || params === null || Array.isArray(params) || Object.keys(params).length > 0))) {
    return "conflict";
  }
  switch (code) {
    case "composed_source_namespace_missing":
    case "rsync_source_namespace_missing":
      return "source_proof_missing";
    case "pg_role_blocked":
    case "guided_scan_limit":
    case "target_permission":
    case "target_protected":
    case "empty_recovery_tree":
    case "split_target_unavailable":
      return code;
    case "guided_scan_failed":
      return "guided_scan_failed";
    default:
      return "conflict";
  }
}

function classify(error: unknown): GuidedStartError {
  const denial = backupSensitiveDenialFromError(error);
  if (denial) return denial;
  if (error instanceof ApiError) {
    if (error.status === 400) return "invalid";
    if (error.status === 401 || error.status === 403) return "forbidden";
    if (error.status === 404) return "not_found";
    if (error.status === 409) return classifyConflict(error);
    if (error.status === 413) return "selection_limit";
    if (error.status === 429) return "rate_limited";
  }
  return "unavailable";
}

/** A rate-limited request without a usable Retry-After waits this long; a server hint is honoured up to the cap. */
const RATE_LIMIT_DEFAULT_SECONDS = 10;
const RATE_LIMIT_MAX_SECONDS = 60;

function errorState(error: unknown): Extract<GuidedStartState, { status: "error" }> {
  const kind = classify(error);
  if (kind !== "rate_limited") return { status: "error", error: kind };
  const hint = error instanceof ApiError ? error.retryAfter : undefined;
  const seconds = typeof hint === "number" && Number.isFinite(hint) && hint > 0
    ? Math.min(Math.ceil(hint), RATE_LIMIT_MAX_SECONDS)
    : RATE_LIMIT_DEFAULT_SECONDS;
  return { status: "error", error: kind, retryInSeconds: seconds };
}

function isAmbiguous(error: unknown): boolean {
  if (error instanceof ApiError) return error.status === 408 || error.status >= 500;
  return error instanceof TypeError || (error instanceof Error && error.name === "AbortError");
}

/**
 * A rejected Start with one of these statuses provably created nothing; anything else is looked up. The
 * Start handler never answers 429 itself: that comes from the shared router limiter before it runs.
 */
function startDefinitelyRejected(error: unknown): boolean {
  return error instanceof ApiError &&
    (error.status === 400 || error.status === 401 || error.status === 403 || error.status === 429);
}

function isSplitTargetUnavailable(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && classifyConflict(error) === "split_target_unavailable";
}

function splitApplicationPathMatches(
  planPath: string | undefined,
  expectedPath: string | undefined,
  isSplit: boolean,
): boolean {
  if (!isSplit) return true;
  return isGuidedAbsoluteDestination(planPath) && (expectedPath === undefined || planPath === expectedPath);
}

/**
 * Server-hinted pending polls never run sooner than this, then back off up to the cap (below the router limiter).
 * There is no client-side deadline: the server answers pending only while admitted scan work is live and enforces
 * that work's deadline itself.
 */
const SCAN_POLL_MIN_SECONDS = 5;
const SCAN_POLL_MAX_SECONDS = 30;

/** Resolves after `ms`, or immediately once `signal` aborts; the caller re-checks liveness either way. */
function pause(ms: number, signal: AbortSignal): Promise<void> {
  // Executor form: the web lib target (ES2022) has no Promise.withResolvers.
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve();
      return;
    }
    const done = () => {
      window.clearTimeout(timer);
      signal.removeEventListener("abort", done);
      resolve();
    };
    const timer = window.setTimeout(done, ms);
    signal.addEventListener("abort", done, { once: true });
  });
}

const newKey = (prefix: string) => `${prefix}-${generateRecoveryGrantSecret()}`;

/** Longest single timer the browser honours. */
const MAX_TIMER_MS = 2_147_483_647;

/** Never throws: any failure or unusable answer is `unknown`. */
async function loadLaunchPreview(token: string, planId: string, signal: AbortSignal): Promise<GuidedPreviewLoad> {
  try {
    const product = await createGuidedLaunchPreviewApi().getLaunchPreview(token, planId, signal);
    return product.status === "available" ? { status: "ready", preview: product.value } : { status: "unknown" };
  } catch {
    return { status: "unknown" };
  }
}

/** The server's check window applied to the local receipt time; null without a usable window. */
function reviewValidUntil(preflight: RecoveryPreflight, receivedAt: number): number | null {
  if (preflight.observedAt === null || preflight.expiresAt === null) return null;
  const span = Date.parse(preflight.expiresAt) - Date.parse(preflight.observedAt);
  return Number.isFinite(span) && span > 0 ? receivedAt + span : null;
}

/**
 * Two explicit steps. `check`: create (or idempotently replay) the exact isolated plan, run the existing preflight
 * and, for a launchable source, read the target's launch preview; it stops at `review` without writing anything.
 * `confirm`: with the owner's explicit finish, bind the intent, ask for one intent-bound proof, then Start with that
 * same request and key. While the selection is still being scanned, plan creation is repeated with the identical
 * request and key until the plan exists. Nothing else mutating is retried; an uncertain Start is only ever resolved
 * by reading the plan's guided job.
 */
export function useGuidedRecoveryStart(source: GuidedRecoverySource, routing: GuidedStartRouting) {
  const { token, role, userId, totpEnabled, authTransitioning, ensureStepUpProof } = useAuth();
  const [state, setState] = useState<GuidedStartState>({ status: "idle" });
  const runRef = useRef<{ id: number; controller: AbortController } | null>(null);
  const runIdRef = useRef(0);
  const planCacheRef = useRef<PlanCache | null>(null);
  const pendingRef = useRef<PendingConfirmation | null>(null);
  const splitRefusalRef = useRef<{ planId: string; planRevision: string } | null>(null);
  const routingRef = useRef(routing);
  useEffect(() => {
    routingRef.current = routing;
  });

  // A different source or session never inherits a run, a cached plan, a review or an outcome.
  const identity = JSON.stringify([guidedSourceKey(source), userId, role, authTransitioning, token, getAuthSessionGeneration()]);
  const [seenIdentity, setSeenIdentity] = useState(identity);
  if (seenIdentity !== identity) {
    setSeenIdentity(identity);
    setState({ status: "idle" });
  }
  useEffect(() => () => {
    runIdRef.current += 1;
    runRef.current?.controller.abort();
    runRef.current = null;
    planCacheRef.current = null;
    pendingRef.current = null;
    splitRefusalRef.current = null;
  }, [identity]);

  // A rate-limited request re-enables Start only once the wait has passed; nothing is resent automatically.
  useEffect(() => {
    if (state.status !== "error" || state.retryInSeconds === undefined) return;
    const waiting = state;
    const timer = window.setTimeout(() => {
      setState((current) => (current === waiting ? { status: "idle" } : current));
    }, state.retryInSeconds * 1000);
    return () => window.clearTimeout(timer);
  }, [state]);

  // A review stops being confirmable once its check window passes; the owner checks again.
  const reviewPlanId = state.status === "review" && !state.expired ? state.review.planId : null;
  const reviewValidUntilMs = state.status === "review" ? state.review.validUntil : null;
  useEffect(() => {
    if (reviewPlanId === null || reviewValidUntilMs === null) return;
    const timer = window.setTimeout(() => setState((current) => (
      current.status === "review" && current.review.planId === reviewPlanId ? { ...current, expired: true } : current
    )), Math.min(MAX_TIMER_MS, Math.max(0, reviewValidUntilMs - Date.now())));
    return () => window.clearTimeout(timer);
  }, [reviewPlanId, reviewValidUntilMs]);

  const accept = useCallback((route: { planId: string; jobId: string }) => {
    const cache = planCacheRef.current;
    if (cache?.plan?.id === route.planId && cache.receipt) forgetPlan(cache.receipt);
    planCacheRef.current = null;
    splitRefusalRef.current = null;
    setState({ status: "accepted", ...route });
    routingRef.current.onRouteChange(route);
  }, []);

  /** Read-only: which job, if any, the plan's guided Start created. */
  const lookUp = useCallback(async (
    planId: string,
    live: () => boolean,
    signal: AbortSignal,
    options?: { splitRefusal?: { planId: string; planRevision: string } },
  ) => {
    if (token === null) return;
    const splitRefusal = options?.splitRefusal ??
      (splitRefusalRef.current?.planId === planId ? splitRefusalRef.current : null);
    setState((current) => ({
      status: "unknown", planId, checking: true, noJobYet: current.status === "unknown" && current.noJobYet,
    }));
    try {
      const product = await createGuidedRecoveryApi().getGuidedJob(token, planId, signal);
      if (!live()) return;
      if (product.status === "available" && product.value.jobId !== null) {
        accept({ planId, jobId: product.value.jobId });
        return;
      }
      if (product.status === "available") {
        if (splitRefusal !== null &&
          planCacheRef.current?.plan?.id === splitRefusal.planId &&
          planCacheRef.current.plan.revision === splitRefusal.planRevision) {
          routingRef.current.onDispatchRejected?.(planId);
          setState({ status: "error", error: "split_target_unavailable", retirement: "offered" });
          return;
        }
        setState({ status: "unknown", planId, checking: false, noJobYet: true });
        if (splitRefusal === null) routingRef.current.onRouteChange({ planId, jobId: null });
        return;
      }
    } catch {
      if (!live()) return;
    }
    setState((current) => ({
      status: "unknown", planId, checking: false, noJobYet: current.status === "unknown" && current.noJobYet,
    }));
    if (splitRefusal === null) routingRef.current.onRouteChange({ planId, jobId: null });
  }, [accept, token]);

  /**
   * Opens one sensitive run, or reports why it cannot. `live` turns false once the run is superseded or aborted,
   * or the step-up session changes.
   */
  const openRun = useCallback(() => {
    if (token === null || role !== "admin") {
      setState({ status: "error", error: "forbidden" });
      return null;
    }
    const runtime = backupSensitiveRuntime(token, totpEnabled, authTransitioning);
    const denial = backupSensitiveBlock(runtime);
    if (denial) {
      setState({ status: "error", error: denial });
      return null;
    }
    let generation: number;
    try {
      generation = beginBackupSensitiveAction(runtime);
    } catch (error) {
      setState({ status: "error", error: classify(error) });
      return null;
    }
    const controller = new AbortController();
    const id = ++runIdRef.current;
    runRef.current = { id, controller };
    const { signal } = controller;
    const live = () => !signal.aborted && runIdRef.current === id && backupSensitiveCurrent(generation);
    const close = () => {
      if (runRef.current?.id === id) runRef.current = null;
    };
    return { token, generation, signal, live, close };
  }, [authTransitioning, role, token, totpEnabled]);

  /** Read-only up to the review: plans, preflights and previews; never authorizes or starts anything. */
  const check = useCallback(async (request: GuidedStartRequest, resume?: GuidedResume) => {
    if (runRef.current !== null || state.status === "planning_unknown" || state.status === "unknown" || state.status === "accepted" ||
      (state.status === "error" && state.error === "empty_recovery_tree")) return;
    if ((state.status === "idle" || state.status === "error") &&
      (state.retirement === "checking" || state.retirement === "not_sent" || state.retirement === "unknown")) return;
    if (state.status === "error" && state.retirement === "offered") return;
    pendingRef.current = null;
    const run = openRun();
    if (run === null) return;
    const { token: runToken, signal, live } = run;
    const guided = createGuidedRecoveryApi();
    const recovery = createBackupRecoveryApi();

    try {
      setState({ status: "running", step: "planning" });
      const { target, databaseTarget } = request;
      const planTarget: GuidedPlanTarget = target.kind === "root"
        ? { targetRootId: target.rootId }
        : { absoluteDestination: target.absoluteDestination };
      const destination = target.kind === "root" ? target.destination : guidedAbsoluteLeaf(target.absoluteDestination);
      const binding = JSON.stringify([
        guidedSourceKey(request.source), request.targetNodeId,
        target.kind, target.kind === "root" ? target.rootId : target.absoluteDestination,
        databaseTarget ? [databaseTarget.targetNodeId, databaseTarget.absoluteDestination] : null,
      ]);
      const expectedAppPath = databaseTarget !== undefined && target.kind === "path"
        ? target.absoluteDestination
        : undefined;
      const previous = pendingPlan(Number(userId), "guided", request.source.recoveryPointId);
      if (previous && (previous.cancelPlanId || previous.splitRefusedPlanId ||
        (previous !== resume?.request && previous !== planCacheRef.current?.receipt))) {
        setState({ status: "planning_unknown" });
        return;
      }
      let cache = planCacheRef.current;
      if (resume) {
        const { plan, request: original } = resume;
        const isSplit = plan.databaseTarget !== undefined;
        const splitAppMatches = !isSplit || (
          isGuidedAbsoluteDestination(plan.absoluteDestination) &&
          target.kind === "path" &&
          target.absoluteDestination === plan.absoluteDestination
        );
        const targetMatches = isSplit
          ? original.direct === true && plan.targetNodeId === request.targetNodeId && splitAppMatches
          : target.kind === "root" && target.rootId === plan.targetRootId && plan.targetNodeId === request.targetNodeId;
        if (previous !== original || original.owner !== userId || guidedSourceKey(original) !== guidedSourceKey(request.source) ||
          plan.repositoryId !== original.repositoryId || plan.recoveryPointId !== original.recoveryPointId ||
          plan.targetMode !== "isolated" || plan.conflictPolicy !== "fail_on_conflict" ||
          !matchesPlanTargets(original, plan) || !sameDatabaseTarget(plan.databaseTarget, databaseTarget) ||
          !targetMatches) {
          setState({
            status: "planning_unknown",
            ...(!sameDatabaseTarget(plan.databaseTarget, databaseTarget) || !splitAppMatches
              ? { reason: "split_target_drift" as const }
              : {}),
          });
          return;
        }
        if (cache?.plan?.id !== plan.id) cache = { binding, idempotencyKey: original.key, plan, receipt: original };
      }
      if (cache === null || cache.binding !== binding) {
        if (previous || resume || cache?.plan) {
          setState({ status: "planning_unknown" });
          return;
        }
        cache = { binding, idempotencyKey: newKey("guided-plan"), plan: null };
        planCacheRef.current = cache;
      }

      let plan = cache.plan;
      let ready: { preflightId: string; validUntil: number | null } | undefined;
      if (plan !== null) {
        // A lost response can leave a committed preflight. The old draft and the
        // browser clock cannot establish that a second POST is safe or useful.
        const fresh = await recovery.getPlan(runToken, plan.id, signal);
        if (!live()) return;
        if (fresh.status !== "available") {
          setState({ status: "planning_unknown" });
          return;
        }
        const splitAppMatches = databaseTarget === undefined
          ? fresh.value.databaseTarget === undefined
          : splitApplicationPathMatches(fresh.value.absoluteDestination, expectedAppPath, true) &&
            (plan.absoluteDestination === undefined || fresh.value.absoluteDestination === plan.absoluteDestination);
        const splitMatches = sameDatabaseTarget(fresh.value.databaseTarget, plan.databaseTarget) &&
          sameDatabaseTarget(fresh.value.databaseTarget, databaseTarget) &&
          splitAppMatches;
        if (fresh.value.id !== plan.id || fresh.value.repositoryId !== plan.repositoryId ||
          fresh.value.recoveryPointId !== plan.recoveryPointId || fresh.value.targetNodeId !== plan.targetNodeId ||
          fresh.value.targetRootId !== plan.targetRootId || !splitMatches ||
          !["draft", "preflight_ready"].includes(fresh.value.state)) {
          setState({
            status: "planning_unknown",
            ...(!splitMatches ? { reason: "split_target_drift" as const } : {}),
          });
          return;
        }
        plan = fresh.value;
        const status = await readGuidedPreflight(runToken, plan, signal);
        if (!live()) return;
        if (!status || status.status === "expired" || status.status === "blocked" ||
          (status.status === "draft" && plan.revision !== cache.plan?.revision)) {
          setState({ status: "planning_unknown" });
          return;
        }
        if (status.status === "ready") ready = status;
      } else {
        const planInput = {
          ...request.source,
          ...planTarget,
          targetNodeId: request.targetNodeId,
          ...(databaseTarget !== undefined ? { databaseTarget } : {}),
          idempotencyKey: cache.idempotencyKey,
          signal,
        };
        let delaySeconds = 0;
        while (true) {
          const creation = rememberPlan(
            Number(userId),
            "guided",
            planInput.idempotencyKey,
            request.source,
            target.kind === "path",
            databaseTarget,
            expectedAppPath,
          );
          let created;
          try {
            created = await guided.createPlan(runToken, planInput);
          } catch (error) {
            if (!live()) return;
            if (!planCreationUncertain(error)) {
              forgetPlan(creation);
              throw error;
            }
            setState({ status: "planning_unknown" });
            return;
          }
          if (!live()) return;
          if (created.status === "unavailable") {
            setState({ status: "planning_unknown", ...(databaseTarget ? { reason: "split_target_drift" as const } : {}) });
            return;
          }
          if (created.status === "available") {
            plan = created.value;
            cache = { ...cache, plan, receipt: creation };
            planCacheRef.current = cache;
            if (plan.state !== "draft") {
              setState({ status: "planning_unknown" });
              return;
            }
            const splitMatches = sameDatabaseTarget(plan.databaseTarget, databaseTarget) &&
              splitApplicationPathMatches(plan.absoluteDestination, expectedAppPath, databaseTarget !== undefined);
            if (plan.targetNodeId !== request.targetNodeId || !splitMatches) {
              setState({
                status: "planning_unknown",
                ...(!splitMatches ? { reason: "split_target_drift" as const } : {}),
              });
              return;
            }
            break;
          }
          // Only an explicit scan_pending response permits another same-key poll.
          forgetPlan(creation);
          delaySeconds = Math.min(SCAN_POLL_MAX_SECONDS,
            Math.max(SCAN_POLL_MIN_SECONDS, created.pollAfterSeconds, delaySeconds * 2));
          setState({ status: "running", step: "scanning" });
          await pause(delaySeconds * 1000, signal);
          if (!live()) return;
        }
      }
      planCacheRef.current = { ...cache, plan };
      if (!ready) {
        setState({ status: "running", step: "checking" });
        try {
          const product = await recovery.preflight(runToken, { planId: plan.id, expectedRevision: plan.revision, signal });
          if (!live()) return;
          if (product.status !== "available" || product.value.planId !== plan.id) {
            setState({ status: "error", error: "invalid_response" });
            return;
          }
          const preflight = product.value;
          const isSplit = databaseTarget !== undefined || plan.databaseTarget !== undefined;
          const splitAppMatches = splitApplicationPathMatches(preflight.absoluteDestination, expectedAppPath, isSplit) &&
            (!isSplit || preflight.absoluteDestination === plan.absoluteDestination);
          const splitMatches = sameDatabaseTarget(preflight.databaseTarget, plan.databaseTarget) &&
            sameDatabaseTarget(preflight.databaseTarget, databaseTarget) &&
            splitAppMatches;
          if (!splitMatches) {
            setState({ status: "planning_unknown", reason: "split_target_drift" });
            return;
          }
          const block = guidedPreflightBlock(preflight);
          if (block !== null) {
            setState({ status: "blocked", reasons: block });
            return;
          }
          plan = {
            ...plan,
            state: "preflight_ready",
            revision: preflight.planRevision!,
            estimatedItems: preflight.impact.estimatedItems,
            estimatedBytes: preflight.impact.estimatedBytes,
            ...(preflight.databaseTarget !== undefined ? { databaseTarget: preflight.databaseTarget } : {}),
            ...(preflight.absoluteDestination !== undefined ? { absoluteDestination: preflight.absoluteDestination } : {}),
          };
          planCacheRef.current = { ...cache, plan };
          ready = { preflightId: preflight.preflightId!, validUntil: reviewValidUntil(preflight, Date.now()) };
        } catch (error) {
          if (!live()) return;
          if (isAmbiguous(error)) {
            setState({ status: "error", error: "preflight_unavailable" });
            return;
          }
          if (error instanceof ApiError && error.status === 409) {
            const kind = classifyConflict(error);
            if (kind === "split_target_unavailable") {
              setState({ status: "error", error: "split_target_unavailable", retirement: "offered" });
              return;
            }
            if (kind === "conflict") {
              setState({ status: "planning_unknown" });
              return;
            }
          }
          throw error;
        }
      }

      let preview: GuidedPreviewLoad = { status: request.launch === "unknown" ? "not_checked" : "skipped" };
      if (request.launch === "supported") {
        setState({ status: "running", step: "previewing" });
        preview = await loadLaunchPreview(runToken, plan.id, signal);
        if (!live()) return;
      }
      pendingRef.current = {
        planId: plan.id,
        planRevision: plan.revision,
        preflightId: ready.preflightId,
        destination,
        ...(plan.databaseTarget !== undefined ? { databaseTarget: plan.databaseTarget } : {}),
      };
      setState({
        status: "review",
        expired: ready.validUntil !== null && Date.now() >= ready.validUntil,
        review: {
          planId: plan.id,
          estimatedItems: plan.estimatedItems,
          estimatedBytes: plan.estimatedBytes,
          validUntil: ready.validUntil,
          preview,
          clusterOnly: request.launch === "postgres_cluster",
          ...(plan.databaseTarget !== undefined ? { databaseTarget: plan.databaseTarget } : {}),
          ...(plan.databaseTarget !== undefined && plan.absoluteDestination !== undefined
            ? { applicationAbsoluteDestination: plan.absoluteDestination }
            : {}),
        },
      });
    } catch (error) {
      if (!live()) return;
      // A 429 comes from the shared router limiter before any handler runs: keep the plan key so a retry
      // resumes the same pending scan.
      const rateLimited = error instanceof ApiError && error.status === 429;
      if (!planCacheRef.current?.plan && !rateLimited && !isAmbiguous(error)) planCacheRef.current = null;
      setState(errorState(error));
    } finally {
      run.close();
    }
  }, [openRun, state, userId]);

  /** Re-reads an unknown (or split port-missing) launch preview for the current review. Read-only. */
  const retryPreview = useCallback(async () => {
    const previewRetryable = state.status === "review" && (
      state.review.preview.status === "unknown" ||
      (state.review.databaseTarget !== undefined &&
        state.review.preview.status === "ready" &&
        state.review.preview.preview.applicationPorts === undefined)
    );
    if (state.status !== "review" || state.expired || !previewRetryable ||
      runRef.current !== null || token === null) return;
    const { planId } = state.review;
    const controller = new AbortController();
    const id = ++runIdRef.current;
    runRef.current = { id, controller };
    const generation = getAuthSessionGeneration();
    const showPreview = (preview: GuidedPreviewLoad) => setState((current) => (
      current.status === "review" && current.review.planId === planId
        ? { ...current, review: { ...current.review, preview } }
        : current
    ));
    try {
      showPreview({ status: "loading" });
      const preview = await loadLaunchPreview(token, planId, controller.signal);
      if (!controller.signal.aborted && runIdRef.current === id && generation === getAuthSessionGeneration()) {
        showPreview(preview);
      }
    } finally {
      if (runRef.current?.id === id) runRef.current = null;
    }
  }, [state, token]);

  /**
   * Sends the reviewed request with the owner's explicit finish. Starting needs a ready preview and Compose needs
   * that preview to have found it; an expired review must be checked again.
   */
  const confirm = useCallback(async (
    finish: GuidedFinish,
    returnFocus?: HTMLElement,
    databaseScope?: GuidedDatabaseScope,
  ) => {
    if (runRef.current !== null || state.status !== "review" || state.expired) return;
    const { review } = state;
    const pending = pendingRef.current;
    const isSplit = review.databaseTarget !== undefined;
    if (pending === null || pending.planId !== review.planId || !guidedFinishOptions(review).includes(finish)) return;
    if (isSplit && (finish !== "compose" || databaseScope !== "database" || !sameDatabaseTarget(pending.databaseTarget, review.databaseTarget))) {
      return;
    }
    if (review.validUntil !== null && Date.now() >= review.validUntil) {
      setState({ ...state, expired: true });
      return;
    }
    const run = openRun();
    if (run === null) return;
    pendingRef.current = null;
    const { token: runToken, generation, signal, live } = run;
    const guided = createGuidedRecoveryApi();
    const creation = planCacheRef.current?.receipt;
    const effectiveDatabaseScope = isSplit
      ? "database"
      : finish === "compose" || (review.clusterOnly && finish === "files" && databaseScope === "cluster")
        ? databaseScope : undefined;

    try {
      setState({
        status: "running",
        step: "verifying",
        review,
        finish,
        ...(effectiveDatabaseScope !== undefined ? { databaseScope: effectiveDatabaseScope } : {}),
      });
      const intentInput: GuidedIntentInput = {
        planId: pending.planId,
        expectedPlanRevision: pending.planRevision,
        preflightId: pending.preflightId,
        destination: pending.destination,
        startAfterRestore: finish !== "files",
        ...(finish === "files" ? {} : { management: finish }),
        ...(effectiveDatabaseScope !== undefined ? { databaseScope: effectiveDatabaseScope } : {}),
        idempotencyKey: newKey("guided-start"),
      };
      const intent = await guided.requestIntent(runToken, { ...intentInput, signal });
      if (!live()) return;
      if (intent.status !== "available") {
        setState({ status: "error", error: "invalid_response" });
        return;
      }

      let proof: string;
      try {
        proof = await ensureStepUpProof(STEP_UP_ACTIONS.assetGuidedRecover, {
          intentDigest: intent.value.intentDigest,
          signal,
          ...(returnFocus ? { returnFocus } : {}),
        });
      } catch (error) {
        if (!live()) return;
        setState({ status: "error", error: backupSensitiveDenialFromError(error) ?? "verification_incomplete" });
        return;
      }
      if (!live()) return;

      if (review.validUntil !== null && Date.now() >= review.validUntil) {
        setState({ ...state, expired: true });
        return;
      }
      // The owner persists the opaque plan handle first; if it cannot, nothing is sent.
      const sessionExpiryReturn = routingRef.current.onBeforeDispatch?.(pending.planId);
      setState({
        status: "running",
        step: "starting",
        review,
        finish,
        ...(effectiveDatabaseScope !== undefined ? { databaseScope: effectiveDatabaseScope } : {}),
      });
      // Unsignalled on purpose: once sent, letting the request finish keeps its outcome knowable, even when
      // the owner unmounts meanwhile.
      let receipt: RecoveryProduct<GuidedStartReceipt> | null = null;
      let startError: unknown = null;
      try {
        receipt = await guided.start(runToken, {
          ...intentInput, proof, ...(sessionExpiryReturn ? { sessionExpiryReturn } : {}),
        });
      } catch (error) {
        startError = error;
      }
      const splitRefused = receipt?.status !== "available" && startError !== null && isSplitTargetUnavailable(startError);
      if (receipt?.status !== "available" && startError !== null && startDefinitelyRejected(startError)) {
        routingRef.current.onDispatchRejected?.(pending.planId);
        if (live()) setState(errorState(startError));
        return;
      }
      // A sent Start belongs to this session, not to the mounted form: report it while the session lasts.
      if (!backupSensitiveCurrent(generation)) return;
      // The previous route is restored on definite rejection, so retain the
      // creation handle through that branch, including a rejected step-up.
      // An explicit 409 split_target_unavailable also keeps the handle until a
      // read-only job lookup settles it, regardless of sessionExpiryReturn.
      if (creation && !splitRefused && (sessionExpiryReturn || receipt?.status === "available")) {
        forgetPlan(creation);
      }
      if (receipt?.status === "available") {
        accept({ planId: receipt.value.planId, jobId: receipt.value.jobId });
        return;
      }
      if (splitRefused) {
        // Persist the refusal, not a negative lookup. Every reopening must still check the original job.
        if (creation) markSplitRefused(creation, pending.planId, pending.planRevision);
        const splitRefusal = { planId: pending.planId, planRevision: pending.planRevision };
        splitRefusalRef.current = splitRefusal;
        if (live()) await lookUp(pending.planId, live, signal, { splitRefusal });
        else routingRef.current.onRouteChange({ planId: pending.planId, jobId: null });
        return;
      }
      if (live()) await lookUp(pending.planId, live, signal);
      else routingRef.current.onRouteChange({ planId: pending.planId, jobId: null });
    } catch (error) {
      if (!live()) return;
      const kind = classify(error);
      if (kind === "split_target_unavailable") {
        setState({
          status: "error",
          error: kind,
          ...(planCacheRef.current?.plan ? { retirement: "offered" as const } : {}),
        });
        return;
      }
      setState(errorState(error));
    } finally {
      run.close();
    }
  }, [accept, ensureStepUpProof, lookUp, openRun, state]);

  /** Re-reads the guided job for an uncertain Start. Never resends Start. */
  const checkOutcome = useCallback(async () => {
    if (state.status !== "unknown" || state.checking || runRef.current !== null) return;
    const controller = new AbortController();
    const id = ++runIdRef.current;
    runRef.current = { id, controller };
    const generation = getAuthSessionGeneration();
    const live = () => !controller.signal.aborted && runIdRef.current === id && generation === getAuthSessionGeneration();
    try {
      await lookUp(state.planId, live, controller.signal);
    } finally {
      if (runRef.current?.id === id) runRef.current = null;
    }
  }, [lookUp, state]);

  /** Leaves an unconfirmed review to change the request; stops only its read-only preview retry. Nothing was sent. */
  const edit = useCallback(() => {
    if (state.status !== "review") return;
    if (runRef.current !== null) {
      runIdRef.current += 1;
      runRef.current.controller.abort();
      runRef.current = null;
    }
    pendingRef.current = null;
    setState({ status: "idle", retirement: "offered" });
  }, [state.status]);

  const retireForEdit = useCallback(async (onRetired: () => void) => {
    const canRetire =
      (state.status === "idle" || (state.status === "error" && state.error === "split_target_unavailable")) &&
      (state.retirement === "offered" || state.retirement === "not_sent" || state.retirement === "unknown");
    if (runRef.current || !canRetire) return;
    const cache = planCacheRef.current;
    if (!cache?.plan || !cache.receipt || cache.receipt.owner !== userId ||
      pendingPlan(userId, "guided", source.recoveryPointId) !== cache.receipt) return;
    const { plan, receipt } = cache;
    const keepError = state.status === "error" && state.error === "split_target_unavailable";
    if (!canCheckCancellation(receipt, plan)) return;
    const run = openRun();
    if (!run) return;
    const live = () => run.live() && pendingPlan(userId, "guided", source.recoveryPointId) === receipt;
    setState(keepError
      ? { status: "error", error: "split_target_unavailable", retirement: "checking" }
      : { status: "idle", retirement: "checking" });
    try {
      // A rejected split preflight may already have advanced the draft. Never rebase a reviewed plan or a retry.
      let retirePlan = plan;
      if (keepError && plan.databaseTarget && plan.state === "draft" && state.retirement === "offered") {
        const fresh = await createBackupRecoveryApi().getPlan(run.token, plan.id, run.signal);
        if (!live()) return;
        if (fresh.status === "available" && fresh.value.id === plan.id &&
          fresh.value.repositoryId === plan.repositoryId && fresh.value.recoveryPointId === plan.recoveryPointId &&
          fresh.value.targetNodeId === plan.targetNodeId && fresh.value.targetRootId === plan.targetRootId &&
          sameDatabaseTarget(fresh.value.databaseTarget, plan.databaseTarget) &&
          fresh.value.absoluteDestination === plan.absoluteDestination) {
          retirePlan = fresh.value;
          planCacheRef.current = { ...cache, plan: retirePlan };
        } else {
          setState({ status: "error", error: "split_target_unavailable", retirement: "not_sent" });
          return;
        }
      }
      const result = await reconcilePlanReceipt(run.token, receipt, plan.id, run.signal, live, retirePlan);
      if (!live()) return;
      if (result?.status === "job") {
        accept({ planId: plan.id, jobId: result.jobId });
        return;
      }
      if (result?.status === "retired") {
        planCacheRef.current = null;
        splitRefusalRef.current = null;
        forgetPlan(receipt);
        onRetired();
        setState({ status: "idle", retirement: "retired" });
        return;
      }
    } catch {
      // A failed read cannot release the old plan or permit another cancellation.
    } finally {
      run.close();
    }
    if (live()) {
      const nextRetirement = receipt.cancelPlanId ? "unknown" : "not_sent";
      setState(keepError
        ? { status: "error", error: "split_target_unavailable", retirement: nextRetirement }
        : { status: "idle", retirement: nextRetirement });
    }
  }, [accept, openRun, source.recoveryPointId, state, userId]);

  /** Clears a settled message after the user edits the request; never interrupts a run or a rate-limit wait. */
  const dismiss = useCallback(() => {
    if (runRef.current !== null) return;
    setState((current) => (
      current.status === "blocked" ||
      (current.status === "error" && current.retryInSeconds === undefined &&
        current.error !== "empty_recovery_tree" && current.retirement === undefined)
        ? { status: "idle" }
        : current
    ));
  }, []);

  return { state, check, confirm, retryPreview, edit, retireForEdit, checkOutcome, dismiss };
}
