import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { ListChecks } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { DataSurface, DataSurfaceContent, DataSurfaceHeader } from "@/components/ui/data-surface";
import { EmptyState } from "@/components/ui/empty-state";
import { formatTaskDuration, formatTime } from "@/lib/date-utils";
import { getTaskStatusMeta } from "@/lib/status";
import type { BackupHealthRecentRun } from "@/types/domain";

export function BackupHealthRecentRuns({ runs }: { runs: BackupHealthRecentRun[] }) {
  const { t } = useTranslation();

  const triggerLabel = (trigger: BackupHealthRecentRun["triggerType"]) => {
    if (trigger === null) return "—";
    return trigger === "auto" ? t("backupHealth.triggerAutomation") : t(`tasks.triggerType.${trigger}`);
  };

  return (
    <DataSurface>
      <DataSurfaceHeader
        title={
          <span className="inline-flex items-center gap-2">
            <ListChecks className="size-4 text-primary" aria-hidden />
            {t("backupHealth.recentRunsTitle")}
          </span>
        }
        description={t("backupHealth.recentRunsDescription")}
      />
      <DataSurfaceContent className="p-0">
        {runs.length === 0 ? (
          <EmptyState
            icon={<ListChecks className="size-5" aria-hidden />}
            title={t("backupHealth.recentRunsEmpty")}
            className="rounded-none bg-transparent py-8 shadow-none dark:border-0"
          />
        ) : (
          <div
            role="region"
            // Keyboard focus enables native horizontal scrolling.
            // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
            tabIndex={0}
            aria-label={t("backupHealth.recentRunsTitle")}
            className="overflow-x-auto focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
          >
            <table className="w-full text-left text-sm">
              <thead className="border-b border-border bg-secondary/40 text-mini uppercase tracking-wide text-muted-foreground">
                <tr>
                  {["colTask", "colNode", "colStatus", "colTrigger", "colStarted", "colFinished", "colDuration"].map((key) => (
                    <th key={key} scope="col" className="px-4 py-2 font-medium whitespace-nowrap">
                      {t(`backupHealth.${key}`)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody className="divide-y divide-border">
                {runs.map((run) => {
                  const statusMeta = getTaskStatusMeta(run.status);
                  return (
                    <tr key={run.id} className="transition-colors hover:bg-muted/30">
                      <td className="max-w-[280px] px-4 py-2.5">
                        <Link
                          to={`/app/logs?task=${run.taskId}&run=${run.id}`}
                          title={run.taskName}
                          className="inline-flex max-w-full items-baseline gap-1.5 rounded-sm font-medium text-foreground hover:text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2"
                        >
                          <span className="truncate">{run.taskName}</span>{" "}
                          <span className="shrink-0 text-xs font-normal tabular-nums text-muted-foreground">#{run.id}</span>
                        </Link>
                      </td>
                      <td className="max-w-[180px] truncate px-4 py-2.5" title={run.nodeName}>
                        {run.nodeName || "—"}
                      </td>
                      <td className="px-4 py-2.5 whitespace-nowrap">
                        <Badge tone={statusMeta.variant}>
                          {run.status === "warning" ? t("taskRunHistory.statusCompletedWithWarnings") : statusMeta.label}
                        </Badge>
                      </td>
                      <td className="px-4 py-2.5 text-xs text-muted-foreground whitespace-nowrap">
                        {triggerLabel(run.triggerType)}
                      </td>
                      <td className="px-4 py-2.5 text-xs tabular-nums text-muted-foreground whitespace-nowrap">
                        {run.startedAt ? formatTime(run.startedAt) : "—"}
                      </td>
                      <td className="px-4 py-2.5 text-xs tabular-nums text-muted-foreground whitespace-nowrap">
                        {run.finishedAt ? formatTime(run.finishedAt) : "—"}
                      </td>
                      <td className="px-4 py-2.5 font-mono text-xs tabular-nums text-muted-foreground whitespace-nowrap">
                        {formatTaskDuration(run.durationMs ?? undefined)}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </DataSurfaceContent>
    </DataSurface>
  );
}
