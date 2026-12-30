import { useCallback, useEffect, useRef, useState } from "react";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { useReadScope } from "@/hooks/use-read-scope";
import { useVisibilityPolling } from "@/hooks/use-visibility-polling";

function readCount(token: string, signal: AbortSignal) {
  return apiClient.getAlertUnreadCount(token, { signal });
}

function readRecent(token: string, signal: AbortSignal) {
  return apiClient.getRecentAlerts(token, { limit: 10, signal });
}

type Result<T> = { key: string; status: "success"; data: T } | { key: string; status: "error" };

// Counts and rows can fail independently. A response belongs to one read and
// one login, even when two logins have the same token or a client ignores abort.
function useBellRead<T>(
  token: string | null,
  key: string,
  read: (token: string, signal: AbortSignal) => Promise<T>,
) {
  const [result, setResult] = useState<Result<T> | null>(null);
  const controller = useRef<AbortController | null>(null);
  useEffect(() => () => controller.current?.abort(), [key]);
  const reload = useCallback(async () => {
    if (!token || isAuthTransitionActive()) return;
    controller.current?.abort();
    const next = new AbortController();
    controller.current = next;
    const generation = getAuthSessionGeneration();
    const current = () => !next.signal.aborted && !isAuthTransitionActive() && generation === getAuthSessionGeneration();
    // A slow read must not leave the previous answer looking current.
    setResult(null);
    try {
      const data = await read(token, next.signal);
      if (current()) setResult({ key, status: "success", data });
    } catch {
      if (current()) setResult({ key, status: "error" });
    }
  }, [key, token, read]);
  return { result: result?.key === key && token ? result : null, reload };
}

export function useAlertBell(token: string | null) {
  const scope = useReadScope(token);
  const activeToken = scope.transitioning ? null : token;
  const count = useBellRead(activeToken, scope.key, readCount);
  const recent = useBellRead(activeToken, scope.key, readRecent);
  const refresh = count.reload;
  useEffect(() => { void refresh(); }, [refresh]);
  useVisibilityPolling(() => { void refresh(); }, 30_000, { enabled: !!activeToken, immediate: false });
  return {
    unreadCount: count.result?.status === "success" ? count.result.data : null,
    countLoading: !!activeToken && !count.result,
    countError: count.result?.status === "error",
    recentAlerts: recent.result?.status === "success" ? recent.result.data : [],
    recentError: recent.result?.status === "error",
    loading: !recent.result,
    fetchRecent: recent.reload,
    refresh,
  };
}
