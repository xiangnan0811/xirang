import { useMemo } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { AlertTriangle, PlugZap, Terminal } from "lucide-react";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { backupAssetsTasksHref } from "@/features/backup-assets/backup-assets-status-model";
import { nodeAccessLink } from "@/lib/access-links";
import { taskErrorSummary } from "@/lib/task-error-summary";
import { currentFailureLogsHref, selectCurrentFailedTasks } from "@/pages/overview-page.failures.utils";
import type { TaskRecord } from "@/types/domain";

export type OverviewFailuresProps = {
  tasks: readonly TaskRecord[];
  loading: boolean;
  error?: string | null;
  canHandle?: boolean;
};

export function OverviewFailures({ tasks, loading, error, canHandle = false }: OverviewFailuresProps) {
  const { t } = useTranslation();
  const failedTasks = useMemo(() => selectCurrentFailedTasks(tasks), [tasks]);

  if (loading && tasks.length === 0 && !error) {
    return null;
  }

  if (failedTasks.length === 0) {
    if (!error) return null;
    return (
      <InlineAlert tone="warning" title={t("overview.failures.loadErrorTitle")}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span>{t("overview.failures.loadError")}</span>
          <Button asChild size="sm" variant="outline">
            <Link to="/app/tasks">{t("overview.failures.viewTasks")}</Link>
          </Button>
        </div>
      </InlineAlert>
    );
  }

  const first = failedTasks[0];
  const firstTitle = first.name || first.policyName;
  const failedIds = failedTasks.map((task) => task.id);
  const summary = taskErrorSummary(first.lastError);
  // The stored text is only ever classified by that summary, so the next step follows what the reader is told.
  const checkNode = canHandle && first.nodeId > 0
    && (summary === t("taskErrors.connection") || summary === t("taskErrors.authentication"));
  const handleFirst = canHandle && !checkNode && summary !== t("taskErrors.unknown");
  const taskLink = (
    <Button asChild size="sm" variant={handleFirst ? "default" : "outline"} className="h-11 sm:h-8">
      <Link to={backupAssetsTasksHref([first.id])}>
        {t(canHandle ? "overview.failures.handle" : "overview.failures.viewTask")}
      </Link>
    </Button>
  );

  return (
    <section
      aria-label={t("overview.failures.regionLabel")}
      className="rounded-lg border border-destructive/35 bg-destructive/5 px-3.5 py-2.5"
    >
      <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
        <div className="min-w-0 flex-1 space-y-0.5">
          <p className="inline-flex items-center gap-1.5 text-sm font-medium text-[hsl(var(--destructive-text))]">
            <AlertTriangle className="size-4 shrink-0 text-destructive" aria-hidden />
            <span>
              {failedTasks.length === 1
                ? t("overview.failures.countSingle")
                : t("overview.failures.countMultiple", { count: failedTasks.length })}
            </span>
          </p>
          <p className="break-words text-xs text-muted-foreground">
            <span className="font-medium text-foreground">
              {firstTitle} (#{first.id})
            </span>
            {first.nodeName ? (
              <>
                <span aria-hidden> · </span>
                <span>{first.nodeName}</span>
              </>
            ) : null}
            <span aria-hidden> · </span>
            <span>{summary}</span>
          </p>
          {error ? (
            <p role="alert" className="text-xs text-[hsl(var(--warning-text))]">
              {t("overview.failures.refreshError")}
            </p>
          ) : null}
        </div>

        <div className="flex shrink-0 flex-wrap items-center gap-2">
          {checkNode ? (
            <Button asChild size="sm" className="h-11 sm:h-8">
              <Link to={nodeAccessLink(first.nodeId, first.id)}>
                <PlugZap className="size-3.5" aria-hidden />
                {t("overview.failures.checkNode")}
              </Link>
            </Button>
          ) : null}
          {handleFirst ? taskLink : null}
          <Button asChild size="sm" variant={checkNode || handleFirst ? "outline" : "default"} className="h-11 sm:h-8">
            <Link to={currentFailureLogsHref(first)}>
              <Terminal className="size-3.5" aria-hidden />
              {t("overview.failures.viewLogs")}
            </Link>
          </Button>
          {/* A node problem already has its two steps; the task stays reachable from the node page and the list. */}
          {handleFirst || checkNode ? null : taskLink}
          {failedTasks.length > 1 ? (
            <Button asChild size="sm" variant="ghost" className="h-11 sm:h-8">
              <Link to={backupAssetsTasksHref(failedIds)}>
                {t("overview.failures.viewAll", { count: failedTasks.length })}
              </Link>
            </Button>
          ) : null}
        </div>
      </div>
    </section>
  );
}
