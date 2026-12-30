import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { InventoryRetryAlert } from "@/components/ui/inventory-retry-alert";
import { Pagination } from "@/components/ui/pagination";
import { useReadScope } from "@/hooks/use-read-scope";
import { apiClient } from "@/lib/api/client";
import { formatTime } from "@/lib/date-utils";
import { getSeverityMeta } from "@/lib/status";
import type { AlertRecord, AlertStatus } from "@/types/domain";
import type { NodeDetailTabProps } from "./types";

const PAGE_SIZE = 20;
const FILTERS: AlertStatus[] = ["open", "acked", "resolved"];

export default function AlertsTab({ nodeId, token, demoAlerts, initialFilter = "open" }: NodeDetailTabProps & {
  demoAlerts?: AlertRecord[];
  initialFilter?: AlertStatus;
}) {
  const { t } = useTranslation();
  const { key, transitioning } = useReadScope(token);
  const [filter, setFilter] = useState<AlertStatus>(initialFilter);
  const [page, setPage] = useState(1);
  const [attempt, setAttempt] = useState(0);
  const [scope, setScope] = useState(`${key}:${nodeId}`);
  if (scope !== `${key}:${nodeId}`) {
    setScope(`${key}:${nodeId}`);
    setPage(1);
  }
  const filterLabels: Record<AlertStatus, string> = {
    open: t("nodes.nodeDetail.alertsFilterOpen"),
    acked: t("nodes.nodeDetail.alertsFilterAcked"),
    resolved: t("nodes.nodeDetail.alertsFilterResolved"),
  };
  const demoRows = demoAlerts?.filter((alert) => alert.nodeId === nodeId && alert.status === filter);

  return (
    <div className="flex flex-col gap-4" data-testid="alerts-tab">
      <div className="flex flex-wrap items-center gap-2">
        {FILTERS.map((status) => (
          <button
            key={status}
            type="button"
            data-testid={`alerts-filter-${status}`}
            onClick={() => {
              setFilter(status);
              setPage(1);
            }}
            aria-pressed={filter === status}
            data-state={filter === status ? "active" : "inactive"}
            className={
              "rounded-full border px-3 py-1 text-xs font-medium transition-colors " +
              (filter === status
                ? "border-border bg-accent text-foreground"
                : "border-transparent bg-muted text-muted-foreground hover:text-foreground")
            }
          >
            {filterLabels[status]}
          </button>
        ))}
      </div>
      {demoRows ? (
        <AlertRows rows={demoRows} statusLabel={filterLabels[filter]} />
      ) : token && nodeId > 0 && !transitioning ? (
        // Another identity, node, filter or page starts without the rows of the previous one.
        <NodeAlertPage
          key={`${scope}:${filter}:${page}:${attempt}`}
          nodeId={nodeId}
          token={token}
          status={filter}
          statusLabel={filterLabels[filter]}
          page={page}
          onPageChange={setPage}
          onRetry={() => setAttempt((value) => value + 1)}
        />
      ) : null}
    </div>
  );
}

function NodeAlertPage({ nodeId, token, status, statusLabel, page, onPageChange, onRetry }: {
  nodeId: number;
  token: string;
  status: AlertStatus;
  statusLabel: string;
  page: number;
  onPageChange: (page: number) => void;
  onRetry: () => void;
}) {
  const { t } = useTranslation();
  const [result, setResult] = useState<{ items: AlertRecord[]; total: number } | "failed" | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    void apiClient.getAlertsPaginated(token, {
      nodeId, status, page, pageSize: PAGE_SIZE, sortBy: "triggered_at", sortOrder: "desc", signal,
    }).then(
      (loaded) => { if (!signal.aborted) setResult(loaded); },
      () => { if (!signal.aborted) setResult("failed"); },
    );
    return () => controller.abort();
  }, [nodeId, token, status, page]);

  if (!result) return <p role="status" className="text-sm text-muted-foreground">{t("nodes.nodeDetail.loading")}</p>;
  if (result === "failed") return <InventoryRetryAlert error={t("nodes.nodeDetail.alertsError")} onRetry={onRetry} />;
  return (
    <>
      {/* Alerts resolved meanwhile can leave a later page empty while the total is not. */}
      {result.items.length > 0 || result.total === 0
        ? <AlertRows rows={result.items} statusLabel={statusLabel} />
        : <p className="text-sm text-muted-foreground">{t("nodes.nodeDetail.alertsPageEmpty")}</p>}
      <Pagination page={page} pageSize={PAGE_SIZE} total={result.total} onPageChange={onPageChange} />
    </>
  );
}

function AlertRows({ rows, statusLabel }: { rows: AlertRecord[]; statusLabel: string }) {
  const { t } = useTranslation();
  if (rows.length === 0) {
    return <p className="text-sm text-muted-foreground">{t("nodes.nodeDetail.alertsEmpty", { status: statusLabel })}</p>;
  }
  return (
    <ul className="flex flex-col gap-2">
      {rows.map((alert) => {
        const id = /^alert-([1-9]\d*)$/.exec(alert.id)?.[1];
        const message = alert.message || alert.errorCode || t("nodes.nodeDetail.alertsUnnamed");
        return (
          <li key={alert.id} className="rounded-md border border-border bg-card p-3">
            <div className="flex flex-wrap items-center gap-2">
              <span className="rounded bg-muted px-1.5 py-0.5 text-xs">{getSeverityMeta(alert.severity).label}</span>
              <span className="text-xs text-muted-foreground tabular-nums">{formatTime(alert.triggeredAt)}</span>
            </div>
            <p className="mt-1 text-sm [overflow-wrap:anywhere]">{message}</p>
            {id ? (
              <Link
                to={`/app/notifications?alert=${id}`}
                aria-label={t("nodes.nodeDetail.alertsOpenAriaLabel", { id })}
                className="mt-1 inline-block text-sm text-primary underline-offset-4 hover:underline"
              >
                {t("nodes.nodeDetail.alertsOpen")}
              </Link>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}
