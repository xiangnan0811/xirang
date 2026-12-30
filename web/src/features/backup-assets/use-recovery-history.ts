import { useCallback, useEffect, useRef, useState } from "react";

import { ApiError, getAuthSessionGeneration } from "@/lib/api/core";
import {
  createGuidedRecoveryHistoryApi,
  type GuidedHistoryFilter,
  type GuidedHistoryItem,
  type GuidedHistoryNode,
  type GuidedHistoryPage,
} from "@/lib/api/guided-recovery-history-api";

export const RECOVERY_HISTORY_PAGE_SIZE = 25;
export const RECOVERY_HISTORY_REFRESH_MS = 15_000;
export const RECOVERY_HISTORY_SLOW_MS = 6_000;

export type RecoveryHistoryError =
  | "forbidden"
  | "rate_limited"
  | "unavailable"
  | "invalid_response"
  | "invalid_request"
  | "generic";

export interface RecoveryHistoryFailure {
  error: RecoveryHistoryError;
  retryAfterSeconds: number | null;
}

interface HistoryView {
  scope: string;
  activeCount: number;
  items: GuidedHistoryItem[];
  nextCursor: string | null;
  loadedAt: number;
  pages: number;
}

type Settled = { key: string } & ({ ok: true } | { ok: false; failure: RecoveryHistoryFailure });

type MoreState =
  | { scope: string; cursor: string; status: "loading" }
  | { scope: string; cursor: string; status: "error"; failure: RecoveryHistoryFailure };

export interface RecoveryHistoryState {
  /** The last list read for the current filters; kept while a refresh runs or after a refresh fails. */
  view: Omit<HistoryView, "scope"> | null;
  loading: boolean;
  /** The first-page read has been running for longer than usual. */
  slow: boolean;
  failure: RecoveryHistoryFailure | null;
  moreLoading: boolean;
  moreFailure: RecoveryHistoryFailure | null;
  /** Polling continues only while restores run and no further pages are loaded. */
  autoRefreshing: boolean;
  refresh(): void;
  loadMore(): void;
}

class InvalidHistoryProductError extends Error {
  constructor() {
    super("invalid guided recovery history");
    this.name = "InvalidHistoryProductError";
  }
}

function classifyFailure(error: unknown): RecoveryHistoryFailure {
  if (error instanceof InvalidHistoryProductError) return { error: "invalid_response", retryAfterSeconds: null };
  if (!(error instanceof ApiError)) return { error: "generic", retryAfterSeconds: null };
  const status = error.httpStatus ?? error.status;
  if (status === 401 || status === 403) return { error: "forbidden", retryAfterSeconds: null };
  if (status === 429) {
    const after = error.retryAfter;
    return {
      error: "rate_limited",
      retryAfterSeconds: typeof after === "number" && Number.isFinite(after) && after > 0 ? Math.ceil(after) : null,
    };
  }
  if (status === 400) return { error: "invalid_request", retryAfterSeconds: null };
  if (status === 503) return { error: "unavailable", retryAfterSeconds: null };
  return { error: "generic", retryAfterSeconds: null };
}

async function readPage(
  token: string,
  filter: GuidedHistoryFilter,
  limit: number,
  cursor: string | undefined,
  signal?: AbortSignal,
): Promise<GuidedHistoryPage> {
  const product = await createGuidedRecoveryHistoryApi().listJobs(token, { ...filter, limit, cursor, signal });
  if (product.status !== "available") throw new InvalidHistoryProductError();
  return product.value;
}

/**
 * The signed-in admin's own guided restores for `filter`. `filterKey` must identify `filter` exactly: a page is
 * shown only for the token and filters it was read with, and "load more" repeats exactly that query with the
 * server's cursor. A refresh reloads the first page and keeps the previous list visible until it answers.
 */
export function useRecoveryHistory({
  token,
  enabled,
  filter,
  filterKey,
  pageSize = RECOVERY_HISTORY_PAGE_SIZE,
  refreshMs = RECOVERY_HISTORY_REFRESH_MS,
}: {
  token: string | null;
  enabled: boolean;
  filter: GuidedHistoryFilter | null;
  filterKey: string;
  pageSize?: number;
  refreshMs?: number;
}): RecoveryHistoryState {
  const [nonce, setNonce] = useState(0);
  const [settled, setSettled] = useState<Settled | null>(null);
  const [view, setView] = useState<HistoryView | null>(null);
  const [more, setMore] = useState<MoreState | null>(null);
  const [slowKey, setSlowKey] = useState<string | null>(null);

  const active = enabled && token !== null && filter !== null;
  const scope = active ? JSON.stringify([token, filterKey, pageSize]) : null;
  const requestKey = scope === null ? null : JSON.stringify([scope, nonce]);
  const moreControllerRef = useRef<AbortController | null>(null);

  useEffect(() => {
    moreControllerRef.current?.abort();
    moreControllerRef.current = null;
    if (requestKey === null || scope === null || token === null || filter === null) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const live = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    const slowTimer = window.setTimeout(() => {
      if (live()) setSlowKey(requestKey);
    }, RECOVERY_HISTORY_SLOW_MS);
    readPage(token, filter, pageSize, undefined, controller.signal).then(
      (page) => {
        if (!live()) return;
        setView({
          scope,
          activeCount: page.activeCount,
          items: page.items,
          nextCursor: page.nextCursor,
          loadedAt: Date.now(),
          pages: 1,
        });
        setMore(null);
        setSettled({ key: requestKey, ok: true });
      },
      (error: unknown) => {
        if (!live()) return;
        const classified = classifyFailure(error);
        const forbidden = classified.error === "forbidden";
        if (forbidden) setView((current) => current !== null && current.scope === scope ? null : current);
        // A next page this refresh aborted never settles by itself.
        setMore((current) => current !== null && current.scope === scope && (forbidden || current.status === "loading")
          ? null
          : current);
        setSettled({ key: requestKey, ok: false, failure: classified });
      },
    ).finally(() => window.clearTimeout(slowTimer));
    return () => {
      window.clearTimeout(slowTimer);
      controller.abort();
      moreControllerRef.current?.abort();
      moreControllerRef.current = null;
    };
    // `filter`, `token` and `pageSize` are identified by `scope`, which is part of `requestKey`.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [requestKey]);

  const shown = view !== null && view.scope === scope ? view : null;
  const loading = requestKey !== null && settled?.key !== requestKey;
  const failure = requestKey !== null && settled?.key === requestKey && !settled.ok ? settled.failure : null;
  const autoRefreshing = shown !== null && shown.activeCount > 0 && shown.pages === 1 && refreshMs > 0;

  useEffect(() => {
    if (!autoRefreshing || loading || failure !== null) return;
    const onVisible = () => {
      if (document.visibilityState !== "visible") return;
      document.removeEventListener("visibilitychange", onVisible);
      setNonce((value) => value + 1);
    };
    const timer = window.setTimeout(() => {
      if (document.visibilityState === "visible") {
        setNonce((value) => value + 1);
      } else {
        document.addEventListener("visibilitychange", onVisible);
      }
    }, refreshMs);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [autoRefreshing, failure, loading, refreshMs, requestKey]);

  const moreScoped = more !== null && shown !== null && more.scope === shown.scope && more.cursor === shown.nextCursor
    ? more
    : null;

  const refresh = useCallback(() => setNonce((value) => value + 1), []);

  const loadMore = useCallback(() => {
    if (shown === null || shown.nextCursor === null || token === null || filter === null || requestKey === null) return;
    if (moreScoped?.status === "loading" || loading) return;
    const cursor = shown.nextCursor;
    const pageScope = shown.scope;
    const generation = getAuthSessionGeneration();
    const controller = new AbortController();
    moreControllerRef.current?.abort();
    moreControllerRef.current = controller;
    setMore({ scope: pageScope, cursor, status: "loading" });
    readPage(token, filter, pageSize, cursor, controller.signal).then(
      (page) => {
        if (controller.signal.aborted || generation !== getAuthSessionGeneration()) return;
        setView((current) => {
          if (current === null || current.scope !== pageScope || current.nextCursor !== cursor) return current;
          const seen = new Set(current.items.map((item) => item.jobId));
          return {
            ...current,
            activeCount: page.activeCount,
            items: [...current.items, ...page.items.filter((item) => !seen.has(item.jobId))],
            nextCursor: page.nextCursor,
            pages: current.pages + 1,
          };
        });
        setMore((current) => current !== null && current.scope === pageScope && current.cursor === cursor ? null : current);
      },
      (error: unknown) => {
        if (controller.signal.aborted || generation !== getAuthSessionGeneration()) return;
        const classified = classifyFailure(error);
        if (classified.error === "forbidden") {
          setView((current) => current !== null && current.scope === pageScope ? null : current);
          setMore((current) => current !== null && current.scope === pageScope ? null : current);
          setSettled({ key: requestKey, ok: false, failure: classified });
          return;
        }
        setMore((current) => current !== null && current.scope === pageScope && current.cursor === cursor
          ? { scope: pageScope, cursor, status: "error", failure: classified }
          : current);
      },
    ).finally(() => {
      if (moreControllerRef.current === controller) moreControllerRef.current = null;
    });
  }, [filter, loading, moreScoped?.status, pageSize, requestKey, shown, token]);

  return {
    view: shown === null ? null : {
      activeCount: shown.activeCount,
      items: shown.items,
      nextCursor: shown.nextCursor,
      loadedAt: shown.loadedAt,
      pages: shown.pages,
    },
    loading,
    slow: loading && slowKey === requestKey,
    failure,
    moreLoading: moreScoped?.status === "loading",
    moreFailure: moreScoped?.status === "error" ? moreScoped.failure : null,
    autoRefreshing,
    refresh,
    loadMore,
  };
}

export interface RecoveryActiveSummary {
  count: number;
  /** The single in-progress restore when exactly one runs, so an entry point can open it directly. */
  only: GuidedHistoryItem | null;
}

/** In-progress restores for an entry point; null until known or when they cannot be read. */
export function useRecoveryActiveSummary(token: string | null, enabled: boolean): RecoveryActiveSummary | null {
  const key = enabled && token !== null ? token : null;
  const [settled, setSettled] = useState<{ key: string; summary: RecoveryActiveSummary | null } | null>(null);

  useEffect(() => {
    if (key === null) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const live = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    readPage(key, { status: "active" }, 1, undefined, controller.signal).then(
      (page) => {
        if (!live()) return;
        const only = page.activeCount === 1 && page.items.length === 1 ? page.items[0] : null;
        setSettled({ key, summary: { count: page.activeCount, only } });
      },
      () => {
        if (live()) setSettled({ key, summary: null });
      },
    );
    return () => controller.abort();
  }, [key]);

  return key !== null && settled?.key === key ? settled.summary : null;
}

export type RecoveryHistoryNodes =
  | { status: "idle" | "loading" | "error" }
  | { status: "ready"; items: GuidedHistoryNode[] };

/** Choices for the target-node filter; a failure only removes the choice, never the list. */
export function useRecoveryHistoryNodes(token: string | null, enabled: boolean): RecoveryHistoryNodes {
  const key = enabled && token !== null ? token : null;
  const [settled, setSettled] = useState<
    { key: string; status: "ready"; items: GuidedHistoryNode[] } | { key: string; status: "error" } | null
  >(null);

  useEffect(() => {
    if (key === null) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const live = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    createGuidedRecoveryHistoryApi().listNodes(key, controller.signal).then(
      (items) => {
        if (live()) setSettled({ key, status: "ready", items });
      },
      () => {
        if (live()) setSettled({ key, status: "error" });
      },
    );
    return () => controller.abort();
  }, [key]);

  if (key === null) return { status: "idle" };
  if (settled === null || settled.key !== key) return { status: "loading" };
  return settled.status === "ready" ? { status: "ready", items: settled.items } : { status: "error" };
}
