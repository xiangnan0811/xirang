import { useCallback, useEffect, useRef, useState } from "react";

import { useAuth } from "@/context/auth-context.hooks";
import { createBackupRecoveryApi, type RecoveryJob } from "@/lib/api/backup-recovery-api";
import { ApiError, getAuthSessionGeneration } from "@/lib/api/core";
import { createGuidedRecoveryApi, type GuidedDelivery } from "@/lib/api/guided-recovery-api";

import { guidedProgressView, isGuidedOpaqueId, type GuidedRecoveryRoute } from "./guided-recovery-model";

export type GuidedProgressError = "forbidden" | "not_found" | "invalid_response" | "unavailable";

export interface GuidedProgressState {
  /** Plan and session this view belongs to; a new one never shows the previous view. */
  scope: string;
  /** The job being followed; null while a plan-only route has no confirmed job. */
  jobId: string | null;
  /** The plan's guided-job read found no job yet; this does not prove an uncertain Start had no effect. */
  noJobYet: boolean;
  job: RecoveryJob | null;
  delivery: GuidedDelivery | null;
  /** Latest read failure. `unavailable` keeps retrying with backoff; the others stop until `retry`. */
  error: GuidedProgressError | null;
  stopped: boolean;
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
  scope, jobId, noJobYet: false, job: null, delivery: null, error: null, stopped: false,
});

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
  const { token, role, authTransitioning } = useAuth();
  const [attempt, setAttempt] = useState(0);
  const generation = getAuthSessionGeneration();
  const enabled = token !== null && role === "admin" && !authTransitioning && isGuidedOpaqueId(planId) &&
    (jobId === null || isGuidedOpaqueId(jobId));
  const scope = JSON.stringify([planId, enabled ? token : null, generation]);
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
  useEffect(() => {
    onRouteRef.current = onRouteChange;
  });

  useEffect(() => {
    if (!enabled || token === null) return;
    const controller = new AbortController();
    const { signal } = controller;
    const live = () => !signal.aborted && generation === getAuthSessionGeneration();
    const guided = createGuidedRecoveryApi();
    const recovery = createBackupRecoveryApi();

    const fail = (error: GuidedProgressError) => {
      setState((current) => ({ ...current, error, stopped: error !== "unavailable" }));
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
          fail(error);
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
          setState((current) => ({
            ...current, jobId: followedJobId, job: job.value, delivery: delivery.value, error: null, stopped: false,
          }));
          if (guidedProgressView(job.value, delivery.value).terminal) return;
          delay = pollIntervalMs;
        }
        await waitVisible(delay, signal);
        if (!live()) return;
      }
    })();
    return () => controller.abort();
    // `token`, `generation` and `attempt` are part of `key`.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, enabled, pollIntervalMs]);

  const retry = useCallback(() => setAttempt((value) => value + 1), []);
  return { state, enabled, retry };
}
