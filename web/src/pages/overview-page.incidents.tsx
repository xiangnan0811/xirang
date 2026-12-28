import { useState } from "react";
import { useTasksContext } from "@/context/tasks-context.hooks";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { ArrowRight, Loader2, ShieldAlert } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DataSurface, DataSurfaceContent, DataSurfaceHeader } from "@/components/ui/data-surface";
import { InlineAlert } from "@/components/ui/inline-alert";
import { formatTime } from "@/lib/date-utils";
import { backupAssetsTasksHref } from "@/features/backup-assets/backup-assets-status-model";
import type { HealthIncidentTimelineData } from "@/types/domain";
import {
  healthIncidentActionLabel,
  healthIncidentCauseSummary,
  positiveIncidentID,
  relativeIncidentTime,
  resolveHealthIncidentAction,
  resourceLabel,
  severityLabel,
  severityTone,
} from "@/pages/overview-page.incidents.utils";

const INCIDENT_PREVIEW_LIMIT = 3;

export type OverviewHealthIncidentsProps = {
  timeline: HealthIncidentTimelineData | null;
  loading: boolean;
  error: string | null;
  onRetry: () => void;
};

export function OverviewHealthIncidents({
  timeline,
  loading,
  error,
  onRetry,
}: OverviewHealthIncidentsProps) {
  const { t } = useTranslation();

  const { tasks, tasksLoaded, tasksError, tasksLoading } = useTasksContext();
  const groups = timeline?.groups ?? [];
  const windowHours = timeline?.windowHours ?? 72;
  const summary = timeline?.summary ?? { total: 0, critical: 0, warning: 0, info: 0 };
  const isRefreshing = loading && timeline !== null;
  const [expanded, setExpanded] = useState(false);
  const visibleGroups = expanded ? groups : groups.slice(0, INCIDENT_PREVIEW_LIMIT);
  const truncated = !error && timeline?.truncated === true;

  return (
    <DataSurface className="flex h-full flex-col">
      <DataSurfaceHeader
        title={
          <span className="inline-flex flex-wrap items-center gap-1.5">
            <ShieldAlert className="size-4 text-primary" aria-hidden />
            <span>{t("overview.healthIncidentTitle")}</span>
            <Badge tone="neutral" dot={false}>
              {t("overview.healthIncidentWindowBadge", { hours: windowHours })}
            </Badge>
            {timeline && !error && summary.critical > 0 ? (
              <Badge tone="destructive">
                {t("overview.healthIncidentSummaryCritical", { count: summary.critical })}
              </Badge>
            ) : null}
            {timeline && !error && summary.warning > 0 ? (
              <Badge tone="warning">
                {t("overview.healthIncidentSummaryWarning", { count: summary.warning })}
              </Badge>
            ) : null}
            {timeline && !error && summary.info > 0 ? (
              <Badge tone="info">
                {t("overview.healthIncidentSummaryInfo", { count: summary.info })}
              </Badge>
            ) : null}
            {isRefreshing ? (
              <span
                className="inline-flex items-center gap-1 text-xs font-normal text-muted-foreground"
                role="status"
                aria-live="polite"
              >
                <Loader2 className="size-3 animate-spin" aria-hidden />
                {t("overview.impact.previous")}
              </span>
            ) : null}
          </span>
        }
        actions={
          <Button asChild variant="ghost" size="sm">
            <Link to="/app/notifications">
              {t("overview.healthIncidentViewMore")}
              <ArrowRight className="size-3.5" aria-hidden />
            </Link>
          </Button>
        }
      />
      <DataSurfaceContent className="flex-1 p-0">
        {error ? (
          <div className="p-4">
            <InlineAlert tone="warning" title={t("overview.healthIncidentErrorTitle")}>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span>{error} {t("overview.impact.timelineError")}</span>
                <Button type="button" size="sm" variant="outline" onClick={onRetry} disabled={loading}>
                  {t("common.refresh")}
                </Button>
              </div>
            </InlineAlert>
          </div>
        ) : null}

        {truncated ? (
          <div className={groups.length > 0 ? "px-4 pt-4" : "p-4"}>
            <InlineAlert tone="warning" title={t("overview.healthIncidentTruncatedTitle")}>
              {groups.length > 0
                ? t("overview.healthIncidentTruncatedPartial")
                : t("overview.healthIncidentTruncatedEmpty")}
            </InlineAlert>
          </div>
        ) : null}

        {!error && groups.length > 0 ? (
          <>
          <p className="px-4 pt-3 text-xs text-muted-foreground">{t("overview.impact.history")}</p>
          <div className="divide-y divide-border" role="list" aria-label={t("overview.healthIncidentListAriaLabel")}>
            {visibleGroups.map((group) => {
              const primaryAction = resolveHealthIncidentAction(group);
              const resourceTitle = resourceLabel(t, group);
              const taskId = group.resource.type === "task" && tasksLoaded && !tasksLoading && !tasksError &&
                group.nextActions.some((action) => action.code === "view_tasks" && action.href === "/app/tasks") &&
                tasks.some((task) => task.id === group.resource.id) ? group.resource.id : undefined;
              const policyId = group.resource.type === "policy" && positiveIncidentID(group.resource.id)
                && (primaryAction.href === "/app/policies" || group.nextActions.some((action) => action.code === "view_policies" && action.href === "/app/policies"))
                ? group.resource.id : undefined;
              const target = primaryAction.href === "/app/policies" && policyId ? `/app/policies?policyId=${policyId}`
                : primaryAction.href === "/app/tasks" && positiveIncidentID(taskId) ? backupAssetsTasksHref([taskId])
                : primaryAction.href;
              const alerts = new Set(group.nextActions.flatMap(({ code, href }) => {
                const match = code === "view_alert" && href !== primaryAction.href && /^\/app\/notifications\?alert=alert-(\d+)$/.exec(href);
                return match && positiveIncidentID(Number(match[1])) ? [Number(match[1])] : [];
              }));
              return (
                <div key={group.id} role="listitem" className="space-y-1.5 px-4 py-3">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                      <Badge tone={severityTone(group.severity)}>
                        {severityLabel(t, group.severity)}
                      </Badge>
                      <span className="text-xs text-muted-foreground tabular-nums">
                        {t("overview.healthIncidentEvents", { count: group.eventCount })}
                      </span>
                      <time
                        dateTime={group.lastSeenAt}
                        className="text-xs text-muted-foreground tabular-nums"
                        title={formatTime(group.lastSeenAt)}
                      >
                        {relativeIncidentTime(group.lastSeenAt)}
                      </time>
                    </div>
                    <Link
                      to={target}
                      className="inline-flex shrink-0 items-center gap-1 rounded-sm text-xs font-medium text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2"
                    >
                      <span>{healthIncidentActionLabel(primaryAction, t)}</span>
                      <ArrowRight className="size-3" aria-hidden />
                    </Link>
                  </div>
                  <h3 className="truncate text-sm font-medium text-foreground" title={resourceTitle}>
                    {resourceTitle}
                  </h3>
                  <p className="text-xs leading-relaxed text-muted-foreground">
                    {healthIncidentCauseSummary(group, t)}
                  </p>
                  {group.retryingDeliveries && <p className="text-xs">{t("overview.impact.retrying", { count: group.retryingDeliveries })}</p>}
                  {group.failedDeliveries && <p className="text-xs">{t("overview.impact.failed", { count: group.failedDeliveries })}</p>}
                  {((positiveIncidentID(taskId) && primaryAction.href !== "/app/tasks") || (policyId && primaryAction.href !== "/app/policies") || alerts.size > 0) && (
                    <div className="flex flex-wrap gap-2 text-xs text-primary">
                      {positiveIncidentID(taskId) && primaryAction.href !== "/app/tasks" && <Link className="hover:underline" to={backupAssetsTasksHref([taskId])}>{t("overview.impact.task", { id: taskId })}</Link>}
                      {policyId && primaryAction.href !== "/app/policies" && <Link className="hover:underline" to={`/app/policies?policyId=${policyId}`}>{t("tasks.viewPolicy")} #{policyId}</Link>}
                      {alerts.size > 0 && (
                        <details open={alerts.size <= 2}>
                          <summary className="cursor-pointer">{t("overview.impact.otherAlerts", { count: alerts.size })}</summary>
                          <div className="mt-1 flex flex-wrap gap-2">
                            {Array.from(alerts, (id) => <Link className="hover:underline" key={id} to={`/app/notifications?alert=alert-${id}`}>{t("overview.impact.alert", { id })}</Link>)}
                          </div>
                        </details>
                      )}
                    </div>
                  )}
                  {group.likelyCause.trim() ? (
                    <details className="text-xs text-muted-foreground">
                      <summary className="cursor-pointer hover:text-foreground">
                        {t("overview.healthIncidentSourceDiagnostic")}
                      </summary>
                      <p className="mt-1.5 whitespace-pre-wrap break-words rounded bg-secondary/40 p-2 font-mono text-[11px]">
                        {group.likelyCause}
                      </p>
                    </details>
                  ) : null}
                </div>
              );
            })}
          </div>
          {groups.length > INCIDENT_PREVIEW_LIMIT && (
            <Button className="mx-3 mb-2" variant="ghost" size="sm" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
              {expanded ? t("overview.impact.collapse") : t("overview.impact.expand", { count: groups.length })}
            </Button>
          )}
          </>
        ) : null}
      </DataSurfaceContent>
    </DataSurface>
  );
}
