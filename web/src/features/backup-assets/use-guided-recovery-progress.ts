import { useCallback, useEffect, useRef, useState } from "react";

import { useAuth } from "@/context/auth-context.hooks";
import { announceGuidedRecoveryChange } from "@/hooks/use-guided-recovery-notifications";
import { createBackupRecoveryApi, type RecoveryJob } from "@/lib/api/backup-recovery-api";
import { ApiError, getAuthSessionGeneration } from "@/lib/api/core";
import { createGuidedRecoveryApi, type GuidedCheckResult, type GuidedDelivery } from "@/lib/api/guided-recovery-api";

import {
  guidedFilesProgress,
  guidedProgressView,
  isGuidedOpaqueId,
  type GuidedRecoveryRoute,
} from "./guided-recovery-model";
import { observeWorkspaceCleanup } from "./use-backup-recovery";

export type GuidedProgressError = "forbidden" | "not_found" | "invalid_response" | "unavailable";

/**
 * Outcome of the latest Cancel request. `sending` is in flight; `conflict` means the job changed first;
 * `unconfirmed` means the request's effect is unknown until the next read. A confirmed cancel shows as the job.
 */
export type GuidedCancelState = "idle" | "sending" | "conflict" | "forbidden" | "not_found" | "unconfirmed";

/**
 * The latest readiness recheck asked from this page. `done` carries the server's answer; `conflict` means the
 * restore changed or is not eligible; `unconfirmed` means no answer was confirmed. Never sent again on its own;
 * after `done`, `conflict` or `unconfirmed` the job and delivery are read once more.
 */
export type GuidedRecheckState =
  | { status: "idle" | "sending" | "conflict" | "forbidden" | "not_found" | "rate_limited" | "unconfirmed" }
  | { status: "done"; result: GuidedCheckResult };

export interface GuidedProgressState {
  /** Plan and session this view belongs to; a new one never shows the previous view. */
  scope: string;
  /** The job being followed; null while a plan-only route has no confirmed job. */
  jobId: string | null;
  /** The plan's guided-job read found no job yet; this does not prove an uncertain Start had no effect. */
  noJobYet: boolean;
  job: RecoveryJob | null;
  delivery: GuidedDelivery | null;
  /** A job-detail outage must not hide a separately authenticated split receipt or enable actions. */
  partialDelivery?: GuidedDelivery;
  /** Latest read failure. `unavailable` keeps retrying with backoff; the others stop until `retry`. */
  error: GuidedProgressError | null;
  stopped: boolean;
  /** Browser time of the last successful read; while reads fail, the view shown is from this moment. */
  observedAt: number | null;
  cancel: GuidedCancelState;
  recheck: GuidedRecheckState;
  /**
   * Highest files byte count shown for this worker attempt, so a later read on the other side of an item being
   * committed never moves the bar back. Kept only when the server names the attempt; applies only while the
   * files are still being received.
   */
  bytesFloor: { key: string; bytes: number } | null;
}

/**
 * Each poll sends two reads that share the recovery routes' per-IP budget (30 per minute) with setup calls
 * and every other recovery request, so the default cadence spends at most 20 per minute.
 */
const DEFAULT_POLL_INTERVAL_MS = 6_000;
const MAX_BACKOFF_MS = 30_000;
/** A server-requested wait beyond this is treated as this; the limiter's own window is one minute. */
const MAX_RATE_LIMIT_WAIT_MS = 60_000;

function classify(error: unknown): GuidedProgressError {
  if (error instanceof ApiError) {
    if (error.status === 401 || error.status === 403) return "forbidden";
    if (error.status === 404) return "not_found";
  }
  return "unavailable";
}

/** The wait a 429 asked for, bounded; null when the failure was not rate limiting or named no wait. */
function rateLimitWaitMs(error: unknown): number | null {
  if (!(error instanceof ApiError) || error.status !== 429) return null;
  const seconds = error.retryAfter;
  if (typeof seconds !== "number" || !Number.isFinite(seconds) || seconds <= 0) return null;
  return Math.min(seconds * 1_000, MAX_RATE_LIMIT_WAIT_MS);
}

/** Resolves after `ms` while the page is visible; a hidden page waits until it is shown again. */
function waitVisible(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const finish = () => {
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisible);
      signal.removeEventListener("abort", finish);
      resolve();
    };
    const onVisible = () => {
      if (document.visibilityState !== "hidden") finish();
    };
    const timer = setTimeout(() => {
      if (document.visibilityState === "hidden") document.addEventListener("visibilitychange", onVisible);
      else finish();
    }, ms);
    signal.addEventListener("abort", finish, { once: true });
  });
}

const initial = (scope: string, jobId: string | null): GuidedProgressState => ({
  scope, jobId, noJobYet: false, job: null, delivery: null, error: null, stopped: false, observedAt: null, cancel: "idle",
  recheck: { status: "idle" }, bytesFloor: null,
});

/**
 * Identity of one worker attempt's files progress; a takeover starts a new attempt and a new count. Without a
 * reported attempt there is none, so no earlier unconfirmed upload is carried over.
 */
export function guidedBytesFloorKey(jobId: string, attemptId: string | null): string | null {
  return attemptId === null ? null : `${jobId}:${attemptId}`;
}

function classifyRecheck(error: unknown): Exclude<GuidedRecheckState["status"], "done"> {
  if (error instanceof ApiError) {
    if (error.status === 409) return "conflict";
    if (error.status === 401 || error.status === 403) return "forbidden";
    if (error.status === 404) return "not_found";
    if (error.status === 429) return "rate_limited";
  }
  return "unconfirmed";
}

function classifyCancel(error: unknown): GuidedCancelState {
  if (error instanceof ApiError) {
    if (error.status === 409) return "conflict";
    if (error.status === 401 || error.status === 403) return "forbidden";
    if (error.status === 404) return "not_found";
  }
  return "unconfirmed";
}

/**
 * Follows one guided restore read-only: a plan-only route first reads the plan's guided job once, then
 * the exact job and its delivery are polled together until the persisted delivery is terminal.
 */
export function useGuidedRecoveryProgress(
  planId: string,
  jobId: string | null,
  onRouteChange: ((route: GuidedRecoveryRoute) => void) | undefined,
  pollIntervalMs = DEFAULT_POLL_INTERVAL_MS,
) {
  const { token, role, userId, authTransitioning } = useAuth();
  const [attempt, setAttempt] = useState(0);
  const generation = getAuthSessionGeneration();
  const enabled = token !== null && role === "admin" && !authTransitioning && isGuidedOpaqueId(planId) &&
    (jobId === null || isGuidedOpaqueId(jobId));
  const scope = JSON.stringify([planId, enabled ? token : null, userId, generation]);
  const key = JSON.stringify([scope, jobId, attempt]);
  const [state, setState] = useState<GuidedProgressState>(() => initial(scope, jobId));
  const [seenKey, setSeenKey] = useState(key);
  if (seenKey !== key) {
    setSeenKey(key);
    // A retry or a resolved job keeps the last persisted view; another plan or session never does.
    setState((current) => (current.scope === scope && (jobId === null || current.jobId === jobId)
      ? { ...current, noJobYet: false, error: null, stopped: false }
      : initial(scope, jobId)));
  }
  const onRouteRef = useRef(onRouteChange);
  const stateRef = useRef(state);
  const mountedRef = useRef(true);
  /** Bumped by every read that shows the job canceling or finished; a cancel answer from before it is stale. */
  const settledReadsRef = useRef(0);
  /** Set by a recheck answer; the next successful read tells the history and notifications to refresh. */
  const announceRef = useRef(false);
  useEffect(() => {
    onRouteRef.current = onRouteChange;
    stateRef.current = state;
  });
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (!enabled || token === null) return;
    const controller = new AbortController();
    const { signal } = controller;
    const live = () => !signal.aborted && generation === getAuthSessionGeneration();
    const guided = createGuidedRecoveryApi();
    const recovery = createBackupRecoveryApi();
    let stopCleanup: (() => void) | undefined;

    const fail = (error: GuidedProgressError, partialDelivery?: GuidedDelivery) => {
      setState((current) => ({ ...current, error, stopped: error !== "unavailable", partialDelivery }));
    };

    void (async () => {
      let followed = jobId;
      if (followed === null) {
        try {
          const lookup = await guided.getGuidedJob(token, planId, signal);
          if (!live()) return;
          if (lookup.status !== "available") return fail("invalid_response");
          if (lookup.value.jobId === null) {
            setState((current) => ({ ...current, noJobYet: true, error: null, stopped: true }));
            return;
          }
          followed = lookup.value.jobId;
          setState((current) => ({ ...current, jobId: followed, noJobYet: false }));
          onRouteRef.current?.({ planId, jobId: followed });
        } catch (error) {
          if (!live()) return;
          // One read-only lookup per attempt; the user decides when to look again.
          setState((current) => ({ ...current, error: classify(error), stopped: true }));
          return;
        }
      }

      const followedJobId: string = followed;
      let delay = pollIntervalMs;
      for (;;) {
        const [jobResult, deliveryResult] = await Promise.allSettled([
          recovery.getJob(token, followedJobId, signal),
          guided.getDelivery(token, followedJobId, signal),
        ]);
        if (!live()) return;
        const failures = [jobResult, deliveryResult].flatMap((result) => (result.status === "rejected" ? [result.reason] : []));
        if (failures.length > 0) {
          const errors = failures.map(classify);
          const error = errors.find((value) => value !== "unavailable") ?? "unavailable";
          const partial = error === "unavailable" && jobResult.status === "rejected" &&
            deliveryResult.status === "fulfilled" && deliveryResult.value.status === "available"
            ? deliveryResult.value.value : undefined;
          fail(error, partial?.databaseTarget && partial.jobId === followedJobId ? partial : undefined);
          if (error !== "unavailable") return;
          // A rate-limited read waits as long as the server asked before the next read; the last view stays.
          const waits = failures.map(rateLimitWaitMs).filter((value): value is number => value !== null);
          delay = waits.length > 0
            ? Math.max(pollIntervalMs, ...waits)
            : Math.min(delay * 2, MAX_BACKOFF_MS);
        } else if (jobResult.status === "fulfilled" && deliveryResult.status === "fulfilled") {
          const job = jobResult.value;
          const delivery = deliveryResult.value;
          if (job.status !== "available" || job.value.planId !== planId || job.value.id !== followedJobId ||
            job.value.targetMode !== "isolated" || delivery.status !== "available") {
            return fail("invalid_response");
          }
          const { terminal } = guidedProgressView(job.value, delivery.value);
          // Once a fresh read shows the job canceling or finished, an earlier cancel answer no longer applies.
          const settled = terminal || job.value.outcome === "cancel_requested";
          if (settled) settledReadsRef.current += 1;
          const floorKey = guidedBytesFloorKey(followedJobId, delivery.value.progress?.attemptId ?? null);
          const { bytes } = guidedFilesProgress(job.value, delivery.value);
          setState((current) => ({
            ...current, jobId: followedJobId, job: job.value, delivery: delivery.value, partialDelivery: undefined, error: null, stopped: false,
            observedAt: Date.now(), cancel: settled ? "idle" : current.cancel,
            bytesFloor: floorKey === null ? null : {
              key: floorKey,
              bytes: current.bytesFloor?.key === floorKey ? Math.max(current.bytesFloor.bytes, bytes) : bytes,
            },
          }));
          if (announceRef.current) {
            announceRef.current = false;
            announceGuidedRecoveryChange();
          }
          if (terminal) {
            stopCleanup = observeWorkspaceCleanup(job.value, token, recovery, (workspaceCleanup) => {
              setState((current) => current.scope === scope && current.job?.id === followedJobId
                ? { ...current, job: { ...current.job, workspaceCleanup } } : current);
            });
            return;
          }
          delay = pollIntervalMs;
        }
        await waitVisible(delay, signal);
        if (!live()) return;
      }
    })();
    return () => {
      controller.abort();
      stopCleanup?.();
    };
    // `token`, `generation` and `attempt` are part of `key`.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, enabled, pollIntervalMs]);

  const retry = useCallback(() => setAttempt((value) => value + 1), []);

  /**
   * Requests cancellation of the followed job at its last read revision, once. Whatever the answer, the job
   * and delivery are read again immediately so the confirmed outcome replaces any assumption. If a read has
   * already shown the job canceling or finished, the late answer and its job product are older than that
   * read and are dropped, so neither can replace it, even when the next read fails.
   */
  const cancel = useCallback(async () => {
    const before = stateRef.current;
    const job = before.job;
    if (!enabled || token === null || job === null || before.partialDelivery || before.scope !== scope || before.cancel === "sending") return;
    setState((current) => (current.scope === scope && current.job?.id === job.id
      ? { ...current, cancel: "sending" }
      : current));
    const settledReads = settledReadsRef.current;
    let outcome: GuidedCancelState = "idle";
    let canceled: RecoveryJob | null = null;
    try {
      const product = await createBackupRecoveryApi().cancelJob(token, { jobId: job.id, expectedRevision: job.revision });
      if (product.status === "available" && product.value.id === job.id && product.value.planId === planId) {
        canceled = product.value;
      } else {
        outcome = "unconfirmed";
      }
    } catch (error) {
      outcome = classifyCancel(error);
    }
    if (!mountedRef.current || generation !== getAuthSessionGeneration() ||
      settledReadsRef.current !== settledReads) return;
    setState((current) => (current.scope === scope && current.job?.id === job.id
      ? { ...current, cancel: outcome, ...(canceled !== null ? { job: canceled } : {}) }
      : current));
    retry();
  }, [enabled, generation, planId, retry, scope, token]);

  /**
   * Asks the server once to check the started app's readiness again. A confirmed answer, a conflict or an
   * unconfirmed result is followed by one read of the job and delivery, never by another request; the answer
   * counts as the current state only where the page can confirm the restore qualifies, and a newer persisted
   * result replaces it.
   */
  const recheck = useCallback(async () => {
    const before = stateRef.current;
    const jobIdToCheck = before.job?.id ?? null;
    if (!enabled || token === null || jobIdToCheck === null || before.partialDelivery || before.scope !== scope ||
      before.recheck.status === "sending") return;
    const sameJob = (current: GuidedProgressState) => current.scope === scope && current.job?.id === jobIdToCheck;
    setState((current) => (sameJob(current) ? { ...current, recheck: { status: "sending" } } : current));
    let next: GuidedRecheckState;
    try {
      const product = await createGuidedRecoveryApi().recheck(token, jobIdToCheck);
      next = product.status === "available" ? { status: "done", result: product.value } : { status: "unconfirmed" };
    } catch (error) {
      next = { status: classifyRecheck(error) };
    }
    if (!mountedRef.current || generation !== getAuthSessionGeneration()) return;
    // An answer for a job this page no longer shows is dropped.
    if (!sameJob(stateRef.current)) return;
    setState((current) => (sameJob(current) ? { ...current, recheck: next } : current));
    if (next.status === "done" || next.status === "conflict" || next.status === "unconfirmed") {
      announceRef.current = true;
      retry();
    }
  }, [enabled, generation, retry, scope, token]);

  return { state, enabled, retry, cancel, recheck };
}
