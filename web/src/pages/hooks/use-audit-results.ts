import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { ApiError } from "@/lib/api/client";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { toast } from "@/components/ui/toast-sonner";

import { resolveTimeRange, type TimeRange } from "@/lib/time-range";

type Bounds = ReturnType<typeof resolveTimeRange>;
type Page<T> = { items: T[]; page: number; total: number };
type Query<T> = {
  domain: "audit" | "credentialAudit";
  filterKey: string;
  token: string | null;
  timeRange: TimeRange;
  read: (token: string, page: number, bounds: Bounds) => Promise<Page<T>>;
  download: (token: string, bounds: Bounds) => Promise<Blob>;
};

export function useAuditResults<T>({ domain, filterKey, timeRange, token, read, download }: Query<T>) {
  const { t } = useTranslation();
  const [query, setQuery] = useState(() => ({ filterKey, page: 1, bounds: resolveTimeRange(timeRange) }));
  const [result, setResult] = useState<Page<T> | "errorForbidden" | "errorNotLoggedIn" | "loadError" | null>(null);
  const [exportState, setExportState] = useState<"loading" | "errorExportForbidden" | "errorExportNotLoggedIn" | "exportError" | null>(null);
  const [selected, setSelected] = useState<T | null>(null);
  const revision = useRef(0);
  const load = (page: number, refresh = false) => {
    setQuery({ filterKey, page, bounds: refresh ? resolveTimeRange(timeRange) : query.bounds });
    setResult(null);
    setExportState(null);
    setSelected(null);
  };
  if (filterKey !== query.filterKey) load(1, true);

  // Invalidate downloads before the browser can dispatch events for another query.
  useLayoutEffect(() => () => { revision.current += 1; }, [query]);
  useEffect(() => {
    if (!token) return;
    const attempt = revision.current;
    const generation = getAuthSessionGeneration();
    const current = () => revision.current === attempt && generation === getAuthSessionGeneration() && !isAuthTransitionActive();
    void read(token, query.page, query.bounds).then(data => {
      if (current()) setResult(data);
    }, (error: unknown) => {
      if (!current()) return;
      setResult(error instanceof ApiError && error.status === 403 ? "errorForbidden"
        : error instanceof ApiError && error.status === 401 ? "errorNotLoggedIn" : "loadError");
    });
    // The query owns all filter values. Inline request builders change on unrelated renders.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [query, token]);

  const data = typeof result === "object" ? result : null;
  const errorKey = !token ? "errorNotLoggedIn" : typeof result === "string" ? result : null;
  const exporting = exportState === "loading";
  const exportCSV = async () => {
    if (!token || !data || exporting) return;
    const attempt = ++revision.current;
    const generation = getAuthSessionGeneration();
    const current = () => revision.current === attempt && generation === getAuthSessionGeneration() && !isAuthTransitionActive();
    setExportState("loading");
    try {
      const blob = await download(token, query.bounds);
      if (!current()) return;
      const link = document.createElement("a");
      link.href = URL.createObjectURL(blob);
      const prefix = domain === "audit" ? "audit-logs" : "credential-audit-events";
      link.download = `${prefix}-${new Date().toISOString().slice(0, 19).replace(/[T:]/g, "-")}.csv`;
      try { link.click(); } finally { URL.revokeObjectURL(link.href); }
      setExportState(null);
      toast.success(t(`${domain}.exportSuccess`));
    } catch (error) {
      if (!current()) return;
      const forbidden = error instanceof ApiError && error.status === 403;
      const unauthorized = error instanceof ApiError && error.status === 401;
      const key = forbidden ? "errorExportForbidden" : unauthorized ? "errorExportNotLoggedIn" : "exportError";
      setExportState(key);
      if (forbidden || unauthorized) {
        setSelected(null);
        setResult(forbidden ? "errorForbidden" : "errorNotLoggedIn");
      }
      toast.error(t(`${domain}.${key}`));
    }
  };
  return {
    rows: data?.items ?? [], total: data?.total ?? 0, page: data?.page ?? query.page,
    loading: !data && !errorKey, ready: Boolean(data), load, selected, setSelected,
    loadError: errorKey && t(`${domain}.${errorKey}`),
    exportError: exportState && exportState !== "loading" && t(`${domain}.${exportState}`),
    exporting, exportCSV,
  };
}
