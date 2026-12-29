import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { apiClient } from "@/lib/api/client";
import { getSeverityMeta } from "@/lib/status";
import type { AlertRecord, AlertStatus } from "@/types/domain";
import type { NodeDetailTabProps } from "./types";

type Filter = AlertStatus; // "open" | "acked" | "resolved"

export default function AlertsTab({ nodeId, token, demoAlerts }: NodeDetailTabProps & { demoAlerts?: AlertRecord[] }) {
  const { t } = useTranslation();
  const [alerts, setAlerts] = useState<AlertRecord[]>([]);
  // First paint must show loading (not empty) when a fetch is expected.
  const [loading, setLoading] = useState(() => Boolean(token && nodeId > 0));
  const [error, setError] = useState(false);
  const [scope, setScope] = useState({ nodeId, token });
  if (scope.nodeId !== nodeId || scope.token !== token) {
    setScope({ nodeId, token });
    setAlerts([]);
    setError(false);
    setLoading(Boolean(token && nodeId > 0));
  }
  const [filter, setFilter] = useState<Filter>("open");

  const filterLabels: Record<Filter, string> = {
    open: t("nodes.nodeDetail.alertsFilterOpen"),
    acked: t("nodes.nodeDetail.alertsFilterAcked"),
    resolved: t("nodes.nodeDetail.alertsFilterResolved"),
  };

  const fetchAlerts = useCallback((signal: AbortSignal) => {
    if (!token || nodeId <= 0) return;
    return apiClient.getAlerts(token, { signal }).then((rows) => {
      if (!signal.aborted) {
        setAlerts(rows ?? []);
      }
    }).catch(() => {
      if (!signal.aborted) {
        setAlerts([]);
        setError(true);
      }
    }).finally(() => {
      if (!signal.aborted) setLoading(false);
    });
  }, [nodeId, token]);

  useEffect(() => {
    const controller = new AbortController();
    void fetchAlerts(controller.signal);
    return () => controller.abort();
  }, [fetchAlerts, token, nodeId]);

  const filtered = (demoAlerts ?? alerts).filter((a) => a.nodeId === nodeId && a.status === filter);

  return (
    <div className="flex flex-col gap-4" data-testid="alerts-tab">
      <div className="flex items-center gap-2">
        {(["open", "acked", "resolved"] as Filter[]).map((f) => (
          <button
            key={f}
            type="button"
            data-testid={`alerts-filter-${f}`}
            onClick={() => setFilter(f)}
            data-state={filter === f ? "active" : "inactive"}
            className={
              "rounded-full px-3 py-1 text-xs font-medium " +
              (filter === f
                ? "bg-primary text-primary-foreground"
                : "bg-muted text-muted-foreground")
            }
          >
            {filterLabels[f]}
          </button>
        ))}
      </div>

      {loading && <p className="text-sm text-muted-foreground">{t("nodes.nodeDetail.loading")}</p>}
      {error && (
        <p className="text-sm text-destructive" role="alert">
          {t("nodes.nodeDetail.alertsError")}
        </p>
      )}
      {!loading && !error && filtered.length === 0 && (
        <p className="text-sm text-muted-foreground">
          {t("nodes.nodeDetail.alertsEmpty", { status: filterLabels[filter] })}
        </p>
      )}
      {filtered.length > 0 && (
        <ul className="flex flex-col gap-2">
          {filtered.map((a) => (
            <li
              key={a.id}
              className="rounded-md border border-border bg-card p-3 flex items-start justify-between gap-3"
            >
              <div className="flex-1 min-w-0">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="rounded bg-muted px-1.5 py-0.5 text-xs">{getSeverityMeta(a.severity).label}</span>
                  <span className="text-xs text-muted-foreground">
                    {a.triggeredAt ? new Date(a.triggeredAt).toLocaleString() : "-"}
                  </span>
                </div>
                <p className="mt-1 text-sm [overflow-wrap:anywhere]">
                  {a.message || a.errorCode || t("nodes.nodeDetail.alertsUnnamed")}
                </p>
              </div>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
