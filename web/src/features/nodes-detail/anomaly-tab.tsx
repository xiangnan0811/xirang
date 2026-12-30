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
    <ul aria-label={t("anomaly.tab.title")} data-testid="anomaly-tab" className="space-y-2">
      {events.map((event) => (
        <AnomalyEventRow key={event.id} event={event} />
      ))}
    </ul>
  );
}
