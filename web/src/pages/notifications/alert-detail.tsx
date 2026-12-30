import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Skeleton } from "@/components/ui/skeleton";
import { apiClient } from "@/lib/api/client";
import { createEscalationApi } from "@/lib/api/escalation";
import { formatTime } from "@/lib/date-utils";
import { getSeverityMeta } from "@/lib/status";
import type { AnomalyDetector, AnomalyEvent, EscalationEvent } from "@/types/domain";

const escalationApi = createEscalationApi();

function severityLabel(severity: string): string {
  if (severity === "info" || severity === "warning" || severity === "critical") {
    return getSeverityMeta(severity).label;
  }
  return severity;
}

/** A detail section reads on its own: its failure and retry never touch the alert or its siblings. */
function RecordReadFailure({ title, failedAt, repeated, onRetry }: {
  title: string;
  failedAt: string;
  repeated: boolean;
  onRetry: () => void;
}) {
  const { t } = useTranslation();
  return (
    <InlineAlert tone="warning" title={title}>
      <p className="tabular-nums">
        {t(repeated ? "notifications.recordFailedAgainAt" : "notifications.recordFailedAt", { time: failedAt })}
      </p>
      <Button size="sm" variant="outline" className="mt-2" onClick={onRetry}>{t("common.retry")}</Button>
    </InlineAlert>
  );
}

type AlertEscalationTimelineProps = {
  token: string;
  alertId: number;
  /** Channel names keyed by "int-<n>"; ids stand in while the channel list is unknown. */
  integrationNameMap?: ReadonlyMap<string, string>;
};

function EscalationEventItem({
  event,
  integrationNameMap,
}: {
  event: EscalationEvent;
  integrationNameMap?: ReadonlyMap<string, string>;
}) {
  const { t } = useTranslation();
  const levelLabel = t("escalation.timeline.levelLabel", { n: event.levelIndex + 1 });
  const firedAt = formatTime(event.firedAt);
  const silenced = event.integrationIds.length === 0;

  return (
    <li className="rounded-md border border-border bg-card px-3 py-2 text-sm">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{levelLabel}</span>
        <span className="text-xs text-muted-foreground">{firedAt}</span>
        {silenced && (
          <Badge tone="neutral">{t("escalation.timeline.silencedSkip")}</Badge>
        )}
      </div>
      {!silenced && (
        <p className="mt-1 text-xs text-muted-foreground">
          {t("escalation.timeline.integrations")}:{" "}
          {event.integrationIds
            .map((id) => integrationNameMap?.get(`int-${id}`) ?? `#${id}`)
            .join(", ")}
        </p>
      )}
      {event.severityBefore !== event.severityAfter && (
        <p className="mt-0.5 text-xs">
          {t("escalation.timeline.severityChange", {
            before: severityLabel(event.severityBefore),
            after: severityLabel(event.severityAfter),
          })}
        </p>
      )}
      {event.tagsAdded.length > 0 && (
        <p className="mt-0.5 text-xs text-muted-foreground">
          {t("escalation.timeline.tagsAdded", {
            tags: event.tagsAdded.join(", "),
          })}
        </p>
      )}
    </li>
  );
}

export function AlertEscalationTimeline({
  token,
  alertId,
  integrationNameMap,
}: AlertEscalationTimelineProps) {
  const { t } = useTranslation();
  const [attempt, setAttempt] = useState(0);
  const request = useMemo(() => ({ token, alertId, attempt }), [token, alertId, attempt]);
  const [result, setResult] = useState<
    | { request: typeof request; events: EscalationEvent[] }
    | { request: typeof request; events: null; failedAt: string }
    | null
  >(null);

  useEffect(() => {
    const controller = new AbortController();
    escalationApi.listAlertEscalationEvents(request.token, request.alertId, { signal: controller.signal }).then(
      (events) => { if (!controller.signal.aborted) setResult({ request, events }); },
      () => {
        if (!controller.signal.aborted) setResult({ request, events: null, failedAt: formatTime(new Date().toISOString()) });
      },
    );
    return () => controller.abort();
  }, [request]);

  const settled = result?.request === request ? result : null;

  return (
    <section className="mt-3 space-y-2">
      <h3 className="text-sm font-medium">{t("escalation.timeline.header")}</h3>
      {!settled ? (
        <Skeleton className="h-10 w-full" />
      ) : settled.events === null ? (
        <RecordReadFailure
          title={t("notifications.recordEscalationLoadFailed")}
          failedAt={settled.failedAt}
          repeated={attempt > 0}
          onRetry={() => setAttempt((value) => value + 1)}
        />
      ) : settled.events.length === 0 ? (
        <p className="text-sm text-muted-foreground">{t("escalation.timeline.empty")}</p>
      ) : (
        <ol className="space-y-2">
          {settled.events.map((e) => (
            <EscalationEventItem
              key={e.id}
              event={e}
              integrationNameMap={integrationNameMap}
            />
          ))}
        </ol>
      )}
    </section>
  );
}

// ── Anomaly alert context ─────────────────────────────────────────────────────

type AnomalyAlertContextProps = {
  token: string;
  errorCode: string;
  nodeId: number;
};

function detectAnomalyDetector(errorCode: string): AnomalyDetector | null {
  if (errorCode.startsWith("XR-SNAPSHOT-")) return "snapshot_diff";
  return null;
}

export function AnomalyAlertContext({
  token,
  errorCode,
  nodeId,
}: AnomalyAlertContextProps) {
  const { t } = useTranslation();
  const detector = detectAnomalyDetector(errorCode);
  const [attempt, setAttempt] = useState(0);
  const request = useMemo(() => ({ token, detector, nodeId, attempt }), [token, detector, nodeId, attempt]);
  const [result, setResult] = useState<
    | { request: typeof request; event: AnomalyEvent | null }
    | { request: typeof request; failedAt: string }
    | null
  >(null);

  useEffect(() => {
    if (!request.detector || !request.nodeId) return;
    let cancelled = false;
    apiClient.listAnomalyEvents(request.token, { nodeId: request.nodeId, detector: request.detector, pageSize: 1 }).then(
      (res) => { if (!cancelled) setResult({ request, event: res.data[0] ?? null }); },
      () => { if (!cancelled) setResult({ request, failedAt: formatTime(new Date().toISOString()) }); },
    );
    return () => { cancelled = true; };
  }, [request]);

  const settled = result?.request === request ? result : null;
  const event = settled && "event" in settled ? settled.event : null;

  if (!detector) return null;

  const badge = t("anomaly.detector.snapshot_diff");

  return (
    <section
      data-testid="anomaly-alert-context"
      className="mt-3 rounded-md border border-border bg-muted/25 p-3 space-y-2"
    >
      <div className="flex items-center gap-2">
        <h3 className="text-sm font-medium">{t("anomaly.alertDetail.header")}</h3>
        <Badge tone="neutral">{badge}</Badge>
      </div>

      {!settled && nodeId > 0 ? (
        <Skeleton className="h-8 w-full" />
      ) : settled && "failedAt" in settled ? (
        <RecordReadFailure
          title={t("notifications.recordAnomalyLoadFailed")}
          failedAt={settled.failedAt}
          repeated={attempt > 0}
          onRetry={() => setAttempt((value) => value + 1)}
        />
      ) : event == null ? (
        <p className="text-xs text-muted-foreground">{t("anomaly.alertDetail.noEvent")}</p>
      ) : (
        <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-xs">
          <dt className="text-muted-foreground">{t("anomaly.alertDetail.baseline")}</dt>
          <dd>{event.baselineValue.toFixed(2)}</dd>

          <dt className="text-muted-foreground">{t("anomaly.alertDetail.observed")}</dt>
          <dd>{event.observedValue.toFixed(2)}</dd>

          {event.sigma != null && (
            <>
              <dt className="text-muted-foreground">{t("anomaly.alertDetail.sigma")}</dt>
              <dd>{event.sigma.toFixed(2)}σ</dd>
            </>
          )}
        </dl>
      )}
    </section>
  );
}
