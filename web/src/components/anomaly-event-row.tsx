import { Link } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { formatTime } from "@/lib/date-utils";
import type { AnomalyEvent } from "@/types/domain";

/** One event of the node's anomaly list; every part wraps, so nothing is reached only by scrolling sideways. */
export default function AnomalyEventRow({ event }: { event: AnomalyEvent }) {
  const { t } = useTranslation();
  const ransomware = event.metric === "ransomware_pattern";
  const title = ransomware
    ? t("anomaly.event.ransomware")
    : event.metric === "snapshot_churn"
      ? t("anomaly.event.churn")
      : t("anomaly.event.other");

  return (
    <li
      data-testid={`anomaly-event-row-${event.id}`}
      className="space-y-1 rounded-md border border-border bg-card p-3 text-sm [overflow-wrap:anywhere]"
    >
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span
          className={`rounded px-1.5 py-0.5 text-xs font-medium ${event.severity === "critical"
            ? "bg-destructive/10 text-[hsl(var(--destructive-text))]"
            : "bg-warning/10 text-[hsl(var(--warning-text))]"}`}
        >
          {t(`anomaly.severity.${event.severity}`)}
        </span>
        <h3 className="font-medium">{title}</h3>
        <code className="font-mono text-xs text-muted-foreground">{event.metric}</code>
        <time className="text-xs tabular-nums text-muted-foreground">{formatTime(event.firedAt)}</time>
      </div>
      <p>
        {ransomware
          ? t("anomaly.event.ransomwareDetail", { observed: event.observedValue })
          : t("anomaly.event.comparison", {
            observed: Number(event.observedValue.toFixed(2)),
            baseline: Number(event.baselineValue.toFixed(2)),
          })}
      </p>
      {event.sigma != null ? (
        <p className="text-xs text-muted-foreground">
          {t("anomaly.event.deviation", { sigma: Number(event.sigma.toFixed(2)) })}
        </p>
      ) : null}
      {ransomware ? <p className="text-xs text-muted-foreground">{t("anomaly.event.ransomwareHint")}</p> : null}
      {event.alertId != null ? (
        <Link
          to={`/app/notifications?alert=${event.alertId}`}
          data-testid={`anomaly-alert-link-${event.id}`}
          className="inline-block text-primary underline-offset-4 hover:underline"
        >
          {t("anomaly.event.openAlert", { id: event.alertId })}
        </Link>
      ) : (
        <p className="text-xs text-muted-foreground">{t("anomaly.event.noAlert")}</p>
      )}
    </li>
  );
}
