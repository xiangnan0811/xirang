import { useCallback, useEffect, useLayoutEffect, useReducer, useRef } from "react";

import { ApiError } from "@/lib/api/core";
import type {
  AssetRef,
  BackupAssetProcessingState,
  BackupProcessingProduct,
  BackupProcessingRepresentation,
} from "@/types/domain";

import {
  createBackupAssetsProcessingState,
  isThumbnailScan,
  processingStateReducer,
  type BackupAssetsProcessingState,
} from "./backup-assets-processing-state";

export type BackupAssetProcessingClient = {
  getState(token: string, ref: AssetRef, signal?: AbortSignal): Promise<BackupAssetProcessingState>;
  createPreview(
    token: string,
    ref: AssetRef,
    representation: BackupProcessingRepresentation,
    profile?: string,
    signal?: AbortSignal,
    scanInterestId?: string
  ): Promise<BackupProcessingProduct>;
  pollPreview(
    token: string,
    ref: AssetRef,
    jobId: string,
    signal?: AbortSignal
  ): Promise<BackupProcessingProduct>;
  cancelPreview(token: string, ref: AssetRef, jobId: string, signal?: AbortSignal): Promise<void>;
};

type LoadProcessingApi = () => Promise<BackupAssetProcessingClient>;

type UseBackupAssetProcessingInput = {
  token: string | null;
  ref: AssetRef;
  /** Read again right before a clean scan continues to its thumbnail. */
  canContinue?: boolean;
  loadApi?: LoadProcessingApi;
};

type UseBackupAssetProcessingResult = {
  state: BackupAssetsProcessingState;
  request(representation: BackupProcessingRepresentation, profile?: string): Promise<void>;
  cancel(): Promise<void>;
  /** Re-reads the server state unless a request or poll already owns it. */
  refresh(): Promise<void>;
};

type AssetScope = {
  revision: number;
  controller: AbortController;
  client: BackupAssetProcessingClient | null;
};

type PreviewAction = {
  scope: AssetScope;
  revision: number;
  controller: AbortController;
};

type PollSession = {
  scope: AssetScope;
  token: string;
  ref: AssetRef;
  product: BackupProcessingProduct;
  deadlineAt: number;
  attempts: number;
  paused: boolean;
  controller: AbortController | null;
  /** Set only when the user's own thumbnail request started with a scan. */
  scan: {
    interestId: string;
    continuation: "pending" | "sending" | "done";
    /** The user canceled while the continuation was unanswered; its handle is canceled once it arrives. */
    cancelRequested: boolean;
  } | null;
};

const pollMaxAttempts = 30;
const pollMaxDurationMs = 120_000;
const pollTimeoutError = new Error("backup asset processing polling timed out");

let defaultApiPromise: Promise<BackupAssetProcessingClient> | null = null;

function loadDefaultApi(): Promise<BackupAssetProcessingClient> {
  defaultApiPromise ??= import("@/lib/api/backup-asset-processing-api").then((module) =>
    module.createBackupAssetProcessingApi()
  );
  return defaultApiPromise;
}

function asError(error: unknown): Error {
  return error instanceof Error ? error : new Error("backup asset processing failed");
}

function mergeProduct(
  products: BackupProcessingProduct[],
  product: BackupProcessingProduct
): BackupProcessingProduct[] {
  const existing = products.findIndex((item) => item.representation === product.representation);
  if (existing < 0) return [...products, product];
  return products.map((item, index) => (index === existing ? product : item));
}

function boundedRetrySeconds(error: unknown): number | null {
  if (!(error instanceof ApiError) || (error.status !== 429 && error.status !== 503)) return null;
  const value = error.retryAfter;
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 1 && value <= 30
    ? value
    : null;
}

/** A client-error reply means the server accepted nothing. Any other failure leaves the outcome unknown. */
function isRefusal(error: unknown): boolean {
  return error instanceof ApiError && error.status >= 400 && error.status < 500;
}

// A user-requested cancellation belongs to its accepted handle, even when
// the inspector switches files. Bound the request separately from view reads.
async function cancelAcceptedPreview(
  client: BackupAssetProcessingClient,
  token: string,
  ref: AssetRef,
  jobId: string
) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), pollMaxDurationMs);
  try {
    await client.cancelPreview(token, ref, jobId, controller.signal);
  } finally {
    clearTimeout(timer);
  }
}

function canPollNow(): boolean {
  if (typeof document !== "undefined" && document.hidden) return false;
  return typeof navigator === "undefined" || navigator.onLine !== false;
}

export function useBackupAssetProcessing({
  token,
  ref,
  canContinue = true,
  loadApi = loadDefaultApi,
}: UseBackupAssetProcessingInput): UseBackupAssetProcessingResult {
  const [state, dispatch] = useReducer(processingStateReducer, undefined, () =>
    createBackupAssetsProcessingState()
  );
  const revisionRef = useRef(0);
  const actionRevisionRef = useRef(0);
  const scopeRef = useRef<AssetScope | null>(null);
  const actionRef = useRef<PreviewAction | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const pollRef = useRef<PollSession | null>(null);
  const productsRef = useRef<BackupProcessingProduct[]>([]);
  const activeRef = useRef<BackupProcessingProduct | null>(null);
  const cancelingRef = useRef<AssetScope | null>(null);
  /** Set once a scan replaced the product that offered the thumbnail, so a cancel must read it back. */
  const scannedRef = useRef<AssetScope | null>(null);
  const loadApiRef = useRef(loadApi);
  const canContinueRef = useRef(canContinue);
  const recoveryPointId = ref.recoveryPointId;
  const entryId = ref.entryId;
  useLayoutEffect(() => { loadApiRef.current = loadApi; }, [loadApi]);
  useLayoutEffect(() => { canContinueRef.current = canContinue; }, [canContinue]);

  const loadClient = useCallback(() => loadApiRef.current(), []);

  const clearPoll = useCallback(() => {
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  const clearPollTimer = useCallback((timer: ReturnType<typeof setTimeout>) => {
    if (timerRef.current !== timer) return;
    clearTimeout(timer);
    timerRef.current = null;
  }, []);

  const stopPoll = useCallback((scope?: AssetScope) => {
    const session = pollRef.current;
    if (scope && session?.scope !== scope) return;
    if (session?.scan?.cancelRequested) {
      // The pending cancel still needs this request's handle. Its own deadline timer keeps it bounded.
      timerRef.current = null;
      pollRef.current = null;
      return;
    }
    clearPoll();
    if (session) {
      session.controller?.abort();
      session.controller = null;
    }
    pollRef.current = null;
  }, [clearPoll]);

  const pausePoll = useCallback((scope: AssetScope) => {
    const session = pollRef.current;
    if (session?.scope !== scope) return;
    // Aborting the one continuation request would leave its outcome unknown with no safe way to resend it.
    if (session.scan?.continuation === "sending") return;
    session.paused = true;
    clearPoll();
    session.controller?.abort();
    session.controller = null;
  }, [clearPoll]);

  const isCurrent = useCallback((scope: AssetScope) =>
    scopeRef.current === scope && !scope.controller.signal.aborted, []);

  const invalidateAction = useCallback((scope?: AssetScope) => {
    const action = actionRef.current;
    if (scope && action?.scope !== scope) return false;
    if (!action) return false;
    action.controller.abort();
    actionRef.current = null;
    return true;
  }, []);

  const beginAction = useCallback((scope: AssetScope): PreviewAction => {
    invalidateAction();
    const revision = actionRevisionRef.current + 1;
    actionRevisionRef.current = revision;
    const action = { scope, revision, controller: new AbortController() };
    actionRef.current = action;
    return action;
  }, [invalidateAction]);

  const isCurrentAction = useCallback((action: PreviewAction) =>
    actionRef.current === action
      && actionRef.current.revision === action.revision
      && !action.controller.signal.aborted
      && isCurrent(action.scope), [isCurrent]);

  const finishAction = useCallback((action: PreviewAction) => {
    if (actionRef.current === action && actionRef.current.revision === action.revision) {
      actionRef.current = null;
    }
  }, []);

  const resolveProduct = useCallback((scope: AssetScope, product: BackupProcessingProduct) => {
    if (!isCurrent(scope)) return;
    productsRef.current = mergeProduct(productsRef.current, product);
    activeRef.current = product;
    dispatch({
      type: "resolved",
      revision: scope.revision,
      products: productsRef.current,
      active: product,
    });
  }, [isCurrent]);

  const failPoll = useCallback((scope: AssetScope, session: PollSession, error: Error) => {
    if (!isCurrent(scope) || pollRef.current !== session) return;
    stopPoll(scope);
    const cancelUnknown = session.scan?.cancelRequested === true;
    if (cancelUnknown) cancelingRef.current = null;
    productsRef.current = productsRef.current.filter(
      (item) => item.jobId !== session.product.jobId || item.state !== "queued"
    );
    activeRef.current = null;
    dispatch({
      type: "resolved",
      revision: scope.revision,
      products: productsRef.current,
      active: null,
    });
    dispatch({
      type: "failed",
      revision: scope.revision,
      error,
      ...(cancelUnknown ? { cancel: "unknown" as const } : {}),
    });
  }, [isCurrent, stopPoll]);

  /** Cancels one accepted product, or only reads the state back when nothing was accepted. */
  const finishCancel = useCallback(async (
    scope: AssetScope,
    currentToken: string,
    currentRef: AssetRef,
    product: BackupProcessingProduct | null
  ) => {
    const action = beginAction(scope);
    const jobId = product?.jobId ?? null;
    let canceled = jobId === null;
    try {
      const client = scope.client ?? await loadClient();
      if (!isCurrentAction(action)) return;
      scope.client = client;
      let fresh: BackupAssetProcessingState | null = null;
      if (jobId !== null) {
        try {
          await cancelAcceptedPreview(client, currentToken, currentRef, jobId);
        } catch (error) {
          if (!isCurrentAction(action)) return;
          if (!(error instanceof ApiError) || error.status !== 404) throw error;
          // Either the work already ended, or this session lost access to it. The server still
          // recognizing the file tells the two apart.
          fresh = await client.getState(currentToken, currentRef, action.controller.signal);
          if (!fresh.representations.some((item) =>
            item.representation === product?.representation && item.capability !== null
          )) throw error;
        }
        if (!isCurrentAction(action)) return;
        canceled = true;
        productsRef.current = productsRef.current.filter(
          (item) => item.jobId !== jobId || item.state !== "queued"
        );
      }
      activeRef.current = null;
      if (scannedRef.current === scope) {
        fresh ??= await client.getState(currentToken, currentRef, action.controller.signal);
        if (!isCurrentAction(action)) return;
      }
      if (fresh) productsRef.current = [...fresh.representations];
      dispatch({ type: "resolved", revision: scope.revision, products: productsRef.current, active: null });
    } catch (error) {
      if (!isCurrentAction(action)) return;
      if (canceled) {
        dispatch({ type: "failed", revision: scope.revision, error: asError(error) });
        return;
      }
      dispatch({
        type: "resolved",
        revision: scope.revision,
        products: productsRef.current,
        active: product,
        cancel: "failed",
      });
    } finally {
      finishAction(action);
      if (cancelingRef.current === scope) cancelingRef.current = null;
    }
  }, [beginAction, finishAction, isCurrentAction, loadClient]);

  /** The continuation the user canceled has been answered: `thumbnail` is its reply, or null if it failed. */
  const settleCanceledContinuation = useCallback(async (
    scope: AssetScope,
    session: PollSession,
    client: BackupAssetProcessingClient,
    thumbnail: BackupProcessingProduct | null,
    error: unknown
  ) => {
    const accepted = thumbnail?.state === "queued" && thumbnail.jobId !== null ? thumbnail : null;
    if (!isCurrent(scope)) {
      // The user canceled and then left. Release that work; there is no view left to report to.
      if (accepted?.jobId) {
        await cancelAcceptedPreview(client, session.token, session.ref, accepted.jobId).catch(() => undefined);
      }
      return;
    }
    if (pollRef.current !== session) return;
    if (thumbnail === null && !isRefusal(error)) {
      failPoll(scope, session, asError(error));
      return;
    }
    stopPoll(scope);
    if (thumbnail) productsRef.current = mergeProduct(productsRef.current, thumbnail);
    activeRef.current = accepted;
    await finishCancel(scope, session.token, session.ref, accepted);
  }, [failPoll, finishCancel, isCurrent, stopPoll]);

  const schedulePoll = useCallback(function schedulePoll(
    scope: AssetScope,
    session: PollSession,
    delaySeconds = session.product.pollAfterSeconds
  ) {
    clearPoll();
    if (pollRef.current !== session || session.scope !== scope || !isCurrent(scope)) return;
    if (session.product.state !== "queued" || session.product.jobId === null) {
      stopPoll(scope);
      return;
    }
    if (Date.now() >= session.deadlineAt || session.attempts >= pollMaxAttempts) {
      failPoll(scope, session, pollTimeoutError);
      return;
    }
    if (!canPollNow()) {
      session.paused = true;
      return;
    }

    session.paused = false;
    const remainingMs = session.deadlineAt - Date.now();
    const requestedDelayMs = Math.max(0, delaySeconds * 1_000);
    const delayMs = Math.min(requestedDelayMs, remainingMs);
    const runPoll = () => {
      void (async () => {
        if (pollRef.current !== session || !isCurrent(scope)) return;
        if (!canPollNow()) {
          pausePoll(scope);
          return;
        }
        if (Date.now() >= session.deadlineAt || session.attempts >= pollMaxAttempts) {
          failPoll(scope, session, pollTimeoutError);
          return;
        }

        const controller = new AbortController();
        session.controller = controller;
        session.attempts += 1;
        const deadlineTimer = setTimeout(() => {
          clearPollTimer(deadlineTimer);
          controller.abort();
          failPoll(scope, session, pollTimeoutError);
        }, session.deadlineAt - Date.now());
        timerRef.current = deadlineTimer;
        try {
          const client = scope.client ?? await loadClient();
          scope.client = client;
          const next = await client.pollPreview(
            session.token,
            session.ref,
            session.product.jobId ?? "",
            controller.signal
          );
          if (controller.signal.aborted || pollRef.current !== session || !isCurrent(scope)) return;
          session.product = next;
          resolveProduct(scope, next);
          const scan = session.scan;
          if (
            scan?.continuation === "pending" &&
            canContinueRef.current &&
            next.state === "native" &&
            next.scanStatus === "no_finding" &&
            next.jobId === scan.interestId &&
            isThumbnailScan(next)
          ) {
            scan.continuation = "sending";
            dispatch({ type: "loading", revision: scope.revision, continuing: true });
            let thumbnail: BackupProcessingProduct;
            try {
              thumbnail = await client.createPreview(
                session.token,
                session.ref,
                "thumbnail",
                undefined,
                controller.signal,
                scan.interestId
              );
            } catch (error) {
              if (!scan.cancelRequested) throw error;
              clearTimeout(deadlineTimer);
              await settleCanceledContinuation(scope, session, client, null, error);
              return;
            }
            if (scan.cancelRequested) {
              clearTimeout(deadlineTimer);
              await settleCanceledContinuation(scope, session, client, thumbnail, null);
              return;
            }
            if (controller.signal.aborted || pollRef.current !== session || !isCurrent(scope)) return;
            scan.continuation = "done";
            session.product = thumbnail;
            resolveProduct(scope, thumbnail);
          }
          clearPollTimer(deadlineTimer);
          session.controller = null;
          schedulePoll(scope, session);
        } catch (error) {
          clearPollTimer(deadlineTimer);
          if (session.controller === controller) session.controller = null;
          if (controller.signal.aborted || pollRef.current !== session || !isCurrent(scope)) return;
          const retrySeconds = session.scan?.continuation === "sending" ? null : boundedRetrySeconds(error);
          if (retrySeconds !== null) {
            schedulePoll(scope, session, retrySeconds);
            return;
          }
          failPoll(scope, session, asError(error));
        }
      })();
    };

    if (delayMs === 0) {
      runPoll();
      return;
    }
    timerRef.current = setTimeout(() => {
      timerRef.current = null;
      runPoll();
    }, delayMs);
  }, [clearPoll, clearPollTimer, failPoll, isCurrent, loadClient, pausePoll, resolveProduct, settleCanceledContinuation, stopPoll]);

  const startPoll = useCallback((
    scope: AssetScope,
    currentToken: string,
    currentRef: AssetRef,
    product: BackupProcessingProduct,
    continueAfterScan = false
  ) => {
    stopPoll();
    if (product.state !== "queued" || product.jobId === null || !isCurrent(scope)) return;
    const session: PollSession = {
      scope,
      token: currentToken,
      ref: currentRef,
      product,
      deadlineAt: Date.now() + pollMaxDurationMs,
      attempts: 0,
      paused: false,
      controller: null,
      scan: continueAfterScan && isThumbnailScan(product)
        ? { interestId: product.jobId, continuation: "pending", cancelRequested: false }
        : null,
    };
    if (session.scan) scannedRef.current = scope;
    pollRef.current = session;
    schedulePoll(scope, session);
  }, [isCurrent, schedulePoll, stopPoll]);

  useEffect(() => {
    const previousScope = scopeRef.current;
    invalidateAction(previousScope ?? undefined);
    stopPoll(previousScope ?? undefined);
    previousScope?.controller.abort();
    const revision = revisionRef.current + 1;
    revisionRef.current = revision;
    productsRef.current = [];
    activeRef.current = null;
    dispatch({ type: "reset", revision });

    if (!token) {
      scopeRef.current = null;
      return undefined;
    }

    const scope: AssetScope = { revision, controller: new AbortController(), client: null };
    const currentRef: AssetRef = { recoveryPointId, entryId };
    const initialActionRevision = actionRevisionRef.current;
    scopeRef.current = scope;
    const handleEnvironmentChange = () => {
      const session = pollRef.current;
      if (session?.scope !== scope || !isCurrent(scope)) return;
      if (!canPollNow()) {
        pausePoll(scope);
        return;
      }
      if (session.paused && session.controller === null && timerRef.current === null) {
        schedulePoll(scope, session, 0);
      }
    };
    document.addEventListener("visibilitychange", handleEnvironmentChange);
    window.addEventListener("online", handleEnvironmentChange);
    window.addEventListener("offline", handleEnvironmentChange);
    dispatch({ type: "loading", revision });
    void (async () => {
      try {
        const client = await loadClient();
        scope.client = client;
        const initial = await client.getState(token, currentRef, scope.controller.signal);
        if (!isCurrent(scope) || actionRevisionRef.current !== initialActionRevision) return;
        productsRef.current = [...initial.representations];
        const queued = productsRef.current.find(
          (product) => product.state === "queued" && product.jobId !== null
        ) ?? null;
        activeRef.current = queued;
        dispatch({ type: "resolved", revision, products: productsRef.current, active: queued });
        if (queued) startPoll(scope, token, currentRef, queued);
      } catch (error) {
        if (!isCurrent(scope) || actionRevisionRef.current !== initialActionRevision) return;
        dispatch({ type: "failed", revision, error: asError(error) });
      }
    })();

    return () => {
      document.removeEventListener("visibilitychange", handleEnvironmentChange);
      window.removeEventListener("online", handleEnvironmentChange);
      window.removeEventListener("offline", handleEnvironmentChange);
      invalidateAction(scope);
      stopPoll(scope);
      if (scopeRef.current === scope) scopeRef.current = null;
      scope.controller.abort();
    };
  }, [entryId, invalidateAction, isCurrent, loadClient, pausePoll, recoveryPointId, schedulePoll, startPoll, stopPoll, token]);

  const request = useCallback(async (
    representation: BackupProcessingRepresentation,
    profile?: string
  ) => {
    const scope = scopeRef.current;
    if (!scope || !token || cancelingRef.current === scope) return;
    const action = beginAction(scope);
    stopPoll(scope);
    dispatch({ type: "loading", revision: scope.revision });
    try {
      const client = scope.client ?? await loadClient();
      if (!isCurrentAction(action)) return;
      scope.client = client;
      const product = await client.createPreview(
        token,
        ref,
        representation,
        profile,
        action.controller.signal
      );
      if (!isCurrentAction(action)) return;
      resolveProduct(scope, product);
      startPoll(scope, token, ref, product, representation === "thumbnail" && profile === undefined);
    } catch (error) {
      if (!isCurrentAction(action)) return;
      dispatch({ type: "failed", revision: scope.revision, error: asError(error) });
    } finally {
      finishAction(action);
    }
  }, [beginAction, finishAction, isCurrentAction, loadClient, ref, resolveProduct, startPoll, stopPoll, token]);

  const cancel = useCallback(async () => {
    const scope = scopeRef.current;
    if (!scope || !token || cancelingRef.current === scope) return;
    const session = pollRef.current?.scope === scope ? pollRef.current : null;
    if (session?.scan?.continuation === "sending") {
      // The server may already have accepted the thumbnail, so wait for its handle instead of dropping it.
      cancelingRef.current = scope;
      session.scan.cancelRequested = true;
      dispatch({ type: "canceling", revision: scope.revision });
      return;
    }
    const active = (activeRef.current?.state === "queued" ? activeRef.current : null) ?? productsRef.current.find(
      (product) => product.state === "queued" && product.jobId !== null
    ) ?? null;
    stopPoll(scope);
    if (active === null && scannedRef.current !== scope) {
      invalidateAction(scope);
      dispatch({
        type: "resolved",
        revision: scope.revision,
        products: productsRef.current,
        active: activeRef.current,
      });
      return;
    }
    cancelingRef.current = scope;
    dispatch({ type: "canceling", revision: scope.revision });
    await finishCancel(scope, token, ref, active);
  }, [finishCancel, invalidateAction, ref, stopPoll, token]);

  const refresh = useCallback(async () => {
    const scope = scopeRef.current;
    if (!scope || !token || actionRef.current || pollRef.current) return;
    const action = beginAction(scope);
    dispatch({ type: "loading", revision: scope.revision });
    try {
      const client = scope.client ?? await loadClient();
      if (!isCurrentAction(action)) return;
      scope.client = client;
      const fresh = await client.getState(token, ref, action.controller.signal);
      if (!isCurrentAction(action)) return;
      productsRef.current = [...fresh.representations];
      activeRef.current = null;
      dispatch({ type: "resolved", revision: scope.revision, products: productsRef.current, active: null });
    } catch (error) {
      if (!isCurrentAction(action)) return;
      dispatch({ type: "failed", revision: scope.revision, error: asError(error) });
    } finally {
      finishAction(action);
    }
  }, [beginAction, finishAction, isCurrentAction, loadClient, ref, token]);

  return { state, request, cancel, refresh };
}
