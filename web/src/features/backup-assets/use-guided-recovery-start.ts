import { useCallback, useEffect, useRef, useState } from "react";

import { useAuth } from "@/context/auth-context.hooks";
import {
  createBackupRecoveryApi,
  generateRecoveryGrantSecret,
  type RecoveryPlan,
  type RecoveryPreflight,
  type RecoveryProduct,
} from "@/lib/api/backup-recovery-api";
import { ApiError, getAuthSessionGeneration, type SessionExpiryReturn } from "@/lib/api/core";
import {
  createGuidedRecoveryApi,
  guidedAbsoluteLeaf,
  type GuidedIntentInput,
  type GuidedLaunchOptions,
  type GuidedPlanTarget,
  type GuidedStartReceipt,
} from "@/lib/api/guided-recovery-api";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";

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
  | { status: "error" };

type SettledLaunch = { key: string; load: Extract<GuidedLaunchLoad, { status: "ready" | "error" }> };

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
      () => {
        if (live()) setSettled({ key, load: { status: "error" } });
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
 * answers with a plan, a terminal outcome or an error, or the owner cancels.
 */
export type GuidedStartStep = "planning" | "scanning" | "checking" | "verifying" | "starting";

export type GuidedStartError =
  | "forbidden"
  | "not_found"
  | "invalid"
  | "conflict"
  | "rate_limited"
  | "unavailable"
  | "invalid_response"
  | "verification_incomplete"
  /** The recovery point was committed without the source proof guided restore requires; terminal for it. */
  | "source_proof_missing"
  | "guided_scan_failed"
  | BackupSensitiveDenial;

export type GuidedStartState =
  | { status: "idle" }
  | { status: "running"; step: GuidedStartStep }
  | { status: "blocked"; reasons: GuidedBlockReason[] }
  /** `retryInSeconds` (rate limited only): Start stays unavailable until it passes, then the state returns to idle. */
  | { status: "error"; error: GuidedStartError; retryInSeconds?: number }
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
  startAfterRestore: boolean;
}

interface PlanCache {
  binding: string;
  idempotencyKey: string;
  plan: RecoveryPlan | null;
}

/** Only an exact closed 409 reason with no parameters gets a specialized message. */
function isClosedConflictReason(error: unknown, expectedCode: string): boolean {
  if (!(error instanceof ApiError) || error.status !== 409) return false;
  if (error.httpStatus !== undefined && error.httpStatus !== 409) return false;
  const reason: unknown = (error.detail as { data?: { reason?: unknown } | null } | null | undefined)?.data?.reason;
  if (typeof reason !== "object" || reason === null || Array.isArray(reason)) return false;
  const { code, params, ...rest } = reason as { code?: unknown; params?: unknown };
  if (code !== expectedCode || Object.keys(rest).length > 0) return false;
  return params === undefined ||
    (typeof params === "object" && params !== null && !Array.isArray(params) && Object.keys(params).length === 0);
}

function classify(error: unknown): GuidedStartError {
  const denial = backupSensitiveDenialFromError(error);
  if (denial) return denial;
  if (error instanceof ApiError) {
    if (error.status === 400) return "invalid";
    if (error.status === 401 || error.status === 403) return "forbidden";
    if (error.status === 404) return "not_found";
    if (isClosedConflictReason(error, "composed_source_namespace_missing")) return "source_proof_missing";
    if (isClosedConflictReason(error, "guided_scan_failed")) return "guided_scan_failed";
    if (error.status === 409) return "conflict";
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
  if (error instanceof ApiError) return error.status >= 500;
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

/**
 * One explicit Start: create (or idempotently replay) the exact isolated plan, run the existing preflight,
 * bind the intent, ask for one intent-bound proof, then Start with that same request and key. While the
 * selection is still being scanned, plan creation is repeated with the identical request and key until the
 * plan exists. Nothing else mutating is retried; an uncertain Start is only ever resolved by reading the
 * plan's guided job.
 */
export function useGuidedRecoveryStart(source: GuidedRecoverySource, routing: GuidedStartRouting) {
  const { token, role, totpEnabled, authTransitioning, ensureStepUpProof } = useAuth();
  const [state, setState] = useState<GuidedStartState>({ status: "idle" });
  const runRef = useRef<{ id: number; controller: AbortController } | null>(null);
  const runIdRef = useRef(0);
  const planCacheRef = useRef<PlanCache | null>(null);
  const routingRef = useRef(routing);
  useEffect(() => {
    routingRef.current = routing;
  });

  // A different source or session never inherits a run, a cached plan or an outcome.
  const identity = JSON.stringify([guidedSourceKey(source), token, getAuthSessionGeneration()]);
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

  const accept = useCallback((route: { planId: string; jobId: string }) => {
    planCacheRef.current = null;
    setState({ status: "accepted", ...route });
    routingRef.current.onRouteChange(route);
  }, []);

  /** Read-only: which job, if any, the plan's guided Start created. */
  const lookUp = useCallback(async (planId: string, live: () => boolean, signal: AbortSignal) => {
    if (token === null) return;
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
        setState({ status: "unknown", planId, checking: false, noJobYet: true });
        routingRef.current.onRouteChange({ planId, jobId: null });
        return;
      }
    } catch {
      if (!live()) return;
    }
    setState((current) => ({
      status: "unknown", planId, checking: false, noJobYet: current.status === "unknown" && current.noJobYet,
    }));
    routingRef.current.onRouteChange({ planId, jobId: null });
  }, [accept, token]);

  /** `returnFocus` (captured by the owner before Start disables its controls) is where the verification prompt returns focus. */
  const start = useCallback(async (request: GuidedStartRequest, returnFocus?: HTMLElement) => {
    if (runRef.current !== null) return;
    if (token === null || role !== "admin") {
      setState({ status: "error", error: "forbidden" });
      return;
    }
    const runtime = backupSensitiveRuntime(token, totpEnabled, authTransitioning);
    const denial = backupSensitiveBlock(runtime);
    if (denial) {
      setState({ status: "error", error: denial });
      return;
    }
    let generation: number;
    try {
      generation = beginBackupSensitiveAction(runtime);
    } catch (error) {
      setState({ status: "error", error: classify(error) });
      return;
    }
    const controller = new AbortController();
    const id = ++runIdRef.current;
    runRef.current = { id, controller };
    const { signal } = controller;
    const live = () => !signal.aborted && runIdRef.current === id && backupSensitiveCurrent(generation);
    const guided = createGuidedRecoveryApi();
    const recovery = createBackupRecoveryApi();
    let startSent = false;

    try {
      setState({ status: "running", step: "planning" });
      const { target } = request;
      const planTarget: GuidedPlanTarget = target.kind === "root"
        ? { targetRootId: target.rootId }
        : { absoluteDestination: target.absoluteDestination };
      const destination = target.kind === "root" ? target.destination : guidedAbsoluteLeaf(target.absoluteDestination);
      const binding = JSON.stringify([
        guidedSourceKey(request.source), request.targetNodeId,
        target.kind, target.kind === "root" ? target.rootId : target.absoluteDestination,
      ]);
      let cache = planCacheRef.current;
      if (cache === null || cache.binding !== binding) {
        cache = { binding, idempotencyKey: newKey("guided-plan"), plan: null };
        planCacheRef.current = cache;
      }

      let plan: RecoveryPlan | null = null;
      let preflight: RecoveryPreflight | null = null;
      // A reused plan may have expired or moved on; replace it once with a fresh one.
      for (let attempt = 0; attempt < 2 && preflight === null; attempt += 1) {
        const reused = cache.plan !== null;
        let current: RecoveryPlan | null = cache.plan;
        if (current === null) {
          setState({ status: "running", step: "planning" });
          // The identical request and key on every poll: the server coalesces it onto the same scan work.
          const planInput = {
            ...request.source,
            ...planTarget,
            targetNodeId: request.targetNodeId,
            idempotencyKey: cache.idempotencyKey,
            signal,
          };
          let delaySeconds = 0;
          let created = await guided.createPlan(token, planInput);
          while (created.status === "scan_pending") {
            if (!live()) return;
            delaySeconds = Math.min(SCAN_POLL_MAX_SECONDS,
              Math.max(SCAN_POLL_MIN_SECONDS, created.pollAfterSeconds, delaySeconds * 2));
            setState({ status: "running", step: "scanning" });
            await pause(delaySeconds * 1000, signal);
            if (!live()) return;
            created = await guided.createPlan(token, planInput);
          }
          if (!live()) return;
          if (created.status !== "available") {
            planCacheRef.current = null;
            setState({ status: "error", error: "invalid_response" });
            return;
          }
          current = created.value;
          cache = { ...cache, plan: current };
          planCacheRef.current = cache;
        }
        const checked: RecoveryPlan = current;
        plan = checked;
        setState({ status: "running", step: "checking" });
        try {
          const product = await recovery.preflight(token, { planId: checked.id, expectedRevision: checked.revision, signal });
          if (!live()) return;
          if (product.status !== "available" || product.value.planId !== checked.id) {
            planCacheRef.current = null;
            setState({ status: "error", error: "invalid_response" });
            return;
          }
          preflight = product.value;
        } catch (error) {
          // A missing source proof is a property of the recovery point: a fresh plan would only fail again.
          if (!reused || !(error instanceof ApiError) || (error.status !== 404 && error.status !== 409) ||
            isClosedConflictReason(error, "composed_source_namespace_missing")) throw error;
          if (!live()) return;
          cache = { binding, idempotencyKey: newKey("guided-plan"), plan: null };
          planCacheRef.current = cache;
        }
      }
      if (plan === null || preflight === null) throw new ApiError(409, "guided plan changed");

      const block = guidedPreflightBlock(preflight);
      if (block !== null) {
        setState({ status: "blocked", reasons: block });
        return;
      }
      planCacheRef.current = { ...cache, plan: { ...plan, revision: preflight.planRevision! } };

      setState({ status: "running", step: "verifying" });
      const intentInput: GuidedIntentInput = {
        planId: plan.id,
        expectedPlanRevision: preflight.planRevision!,
        preflightId: preflight.preflightId!,
        destination,
        startAfterRestore: request.startAfterRestore,
        idempotencyKey: newKey("guided-start"),
      };
      const intent = await guided.requestIntent(token, { ...intentInput, signal });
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

      // The owner persists the opaque plan handle first; if it cannot, nothing is sent.
      const sessionExpiryReturn = routingRef.current.onBeforeDispatch?.(plan.id);
      setState({ status: "running", step: "starting" });
      startSent = true;
      // Unsignalled on purpose: once sent, letting the request finish keeps its outcome knowable, even when
      // the owner unmounts meanwhile.
      let receipt: RecoveryProduct<GuidedStartReceipt> | null = null;
      let startError: unknown = null;
      try {
        receipt = await guided.start(token, {
          ...intentInput, proof, ...(sessionExpiryReturn ? { sessionExpiryReturn } : {}),
        });
      } catch (error) {
        startError = error;
      }
      if (receipt?.status !== "available" && startError !== null && startDefinitelyRejected(startError)) {
        routingRef.current.onDispatchRejected?.(plan.id);
        if (live()) setState(errorState(startError));
        return;
      }
      // A sent Start belongs to this session, not to the mounted form: report it while the session lasts.
      if (!backupSensitiveCurrent(generation)) return;
      if (receipt?.status === "available") {
        accept({ planId: receipt.value.planId, jobId: receipt.value.jobId });
        return;
      }
      if (live()) await lookUp(plan.id, live, signal);
      else routingRef.current.onRouteChange({ planId: plan.id, jobId: null });
    } catch (error) {
      if (!live()) return;
      // A 429 comes from the shared router limiter before any handler runs: keep the plan key so a retry
      // resumes the same pending scan.
      const rateLimited = error instanceof ApiError && error.status === 429;
      if (!startSent && !rateLimited && !isAmbiguous(error)) planCacheRef.current = null;
      setState(errorState(error));
    } finally {
      if (runRef.current?.id === id) runRef.current = null;
    }
  }, [accept, authTransitioning, ensureStepUpProof, lookUp, role, token, totpEnabled]);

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

  /** Clears a settled message after the user edits the request; never interrupts a run or a rate-limit wait. */
  const dismiss = useCallback(() => {
    if (runRef.current !== null) return;
    setState((current) => (
      current.status === "blocked" ||
      (current.status === "error" && current.retryInSeconds === undefined)
        ? { status: "idle" }
        : current
    ));
  }, []);

  return { state, start, checkOutcome, dismiss };
}
