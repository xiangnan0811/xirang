import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { apiClient } from "@/lib/api/client";
import { ApiError } from "@/lib/api/core";
import { useReadScope } from "@/hooks/use-read-scope";
import { InventoryRetryAlert } from "@/components/ui/inventory-retry-alert";
import { LoadingState } from "@/components/ui/loading-state";
import AnomalyEventRow from "@/components/anomaly-event-row";
import type { AnomalyEvent } from "@/types/domain";
import type { NodeDetailTabProps } from "./types";

export default function AnomalyTab({ nodeId, token }: NodeDetailTabProps) {
  const { t } = useTranslation();
  const { key, transitioning } = useReadScope(token);
  const [attempt, setAttempt] = useState(0);
  if (transitioning) return <LoadingState />;
  if (!token || nodeId <= 0) return <p role="status">{t("anomaly.errors.unavailable")}</p>;
  return <NodeEvents key={`${key}:${nodeId}:${attempt}`} token={token} nodeId={nodeId} retry={() => setAttempt(n => n + 1)} />;
}

function NodeEvents({ nodeId, token, retry }: { nodeId: number; token: string; retry: () => void }) {
  const { t } = useTranslation();
  const [result, setResult] = useState<AnomalyEvent[] | "forbidden" | "loadFailed" | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    void apiClient.listNodeAnomalyEvents(token, nodeId, { limit: 50 }, { signal }).then(
      events => { if (!signal.aborted) setResult(events); },
      (err: unknown) => {
        if (!signal.aborted) setResult(err instanceof ApiError && err.status === 403 ? "forbidden" : "loadFailed");
      },
    );
    return () => controller.abort();
  }, [token, nodeId]);

  if (!result) return <div data-testid="anomaly-tab-loading"><LoadingState /></div>;
  if (typeof result === "string") return <InventoryRetryAlert error={t(`anomaly.errors.${result}`)} onRetry={retry} />;
  const events = result;
  if (events.length === 0) {
    return (
      <p
        data-testid="anomaly-tab-empty"
        className="py-6 text-sm text-muted-foreground"
      >
        {t("anomaly.tab.empty")}
      </p>
    );
  }

  return (
    <div
      role="region"
      // Keyboard focus enables native horizontal scrolling.
      // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
      tabIndex={0}
      aria-label={t("anomaly.tab.title")}
      data-testid="anomaly-tab"
      className="overflow-x-auto rounded-md border border-border focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
    >
      <table className="min-w-full text-sm">
        <thead className="bg-muted">
          <tr>
            <th className="px-3 py-2 text-left font-medium">{t("anomaly.table.firedAt")}</th>
            <th className="px-3 py-2 text-left font-medium">{t("anomaly.table.detector")}</th>
            <th className="px-3 py-2 text-left font-medium">{t("anomaly.table.metric")}</th>
            <th className="px-3 py-2 text-left font-medium">{t("anomaly.table.severity")}</th>
            <th className="px-3 py-2 text-left font-medium">{t("anomaly.table.baselineObserved")}</th>
            <th className="px-3 py-2 text-left font-medium">{t("anomaly.table.extra")}</th>
            <th className="px-3 py-2 text-left font-medium">{t("anomaly.table.alert")}</th>
          </tr>
        </thead>
        <tbody>
          {events.map((event) => (
            <AnomalyEventRow key={event.id} event={event} />
          ))}
        </tbody>
      </table>
    </div>
  );
}
