import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { apiClient } from "@/lib/api/client";
import { formatTime } from "@/lib/date-utils";
import { getTaskStatusMeta } from "@/lib/status";
import { Button } from "@/components/ui/button";
import { HorizontalScrollRegion } from "@/components/ui/horizontal-scroll-region";
import type { TaskRecord } from "@/types/domain";
import type { NodeDetailTabProps, TasksFilter as Filter } from "./types";

function currentDisplayStatus(row: TaskRecord): TaskRecord["status"] | null {
  if (row.hasActiveRun === true && row.activeRunStatus) {
    return row.activeRunStatus;
  }
  if (row.hasActiveRun === false && (row.status === "running" || row.status === "retrying")) {
    return row.lastFinishedStatus ?? null;
  }
  return row.status;
}

function matchesFilter(row: TaskRecord, filter: Filter): boolean {
  if (filter === "all") return true;
  const current = currentDisplayStatus(row);
  if (filter === "running") return current === "running";
  return current === "failed";
}

function taskStatusLabel(row: TaskRecord, t: (key: string) => string): string {
  if (row.hasActiveRun === true && row.activeRunStatus === "pending") {
    return t("nodes.nodeDetail.tasksStatusQueued");
  }
  if (row.hasActiveRun === false && row.status === "pending") {
    return t("nodes.nodeDetail.tasksStatusPendingIdle");
  }
  const current = currentDisplayStatus(row);
  return current ? getTaskStatusMeta(current).label : t("status.task.unknown");
}

type TasksTabProps = NodeDetailTabProps & {
  demoTasks?: TaskRecord[];
  initialFilter?: Filter;
  /** Omitted for roles that cannot create tasks. */
  onCreateBackup?: () => void;
};

export default function TasksTab({ nodeId, token, demoTasks, initialFilter = "all", onCreateBackup }: TasksTabProps) {
  const { t } = useTranslation();
  const [tasks, setTasks] = useState<TaskRecord[]>([]);
  // First paint must show loading (not empty) when a fetch is expected.
  const [loading, setLoading] = useState(() => Boolean(token && nodeId > 0));
  const [error, setError] = useState(false);
  const [scope, setScope] = useState({ nodeId, token });
  if (scope.nodeId !== nodeId || scope.token !== token) {
    setScope({ nodeId, token });
    setTasks([]);
    setError(false);
    setLoading(Boolean(token && nodeId > 0));
  }
  const [filter, setFilter] = useState<Filter>(initialFilter);
  const [attempt, setAttempt] = useState(0);

  const filterLabels: Record<Filter, string> = {
    all: t("nodes.nodeDetail.tasksFilterAll"),
    running: t("nodes.nodeDetail.tasksFilterRunning"),
    failed: t("nodes.nodeDetail.tasksFilterFailed"),
  };

  const fetchTasks = useCallback((signal: AbortSignal) => {
    if (!token || nodeId <= 0) return;
    return apiClient.getTasks(token, { signal }).then((rows) => {
      if (!signal.aborted) {
        setTasks(rows.filter((row) => row.nodeId === nodeId));
      }
    }).catch(() => {
      if (!signal.aborted) {
        setTasks([]);
        setError(true);
      }
    }).finally(() => {
      if (!signal.aborted) setLoading(false);
    });
  }, [nodeId, token]);

  useEffect(() => {
    const controller = new AbortController();
    void fetchTasks(controller.signal);
    return () => controller.abort();
  }, [fetchTasks, token, nodeId, attempt]);

  const filtered = (demoTasks ?? tasks).filter((row) => matchesFilter(row, filter));

  return (
    <div className="flex flex-col gap-4" data-testid="tasks-tab">
      <div className="flex flex-wrap items-center gap-2">
        {(["all", "running", "failed"] as Filter[]).map((f) => (
          <button
            key={f}
            type="button"
            data-testid={`filter-${f}`}
            onClick={() => setFilter(f)}
            aria-pressed={filter === f}
            data-state={filter === f ? "active" : "inactive"}
            className={
              "rounded-full border px-3 py-1 text-xs font-medium transition-colors " +
              (filter === f
                ? "border-border bg-accent text-foreground"
                : "border-transparent bg-muted text-muted-foreground hover:text-foreground")
            }
          >
            {filterLabels[f]}
          </button>
        ))}
        {onCreateBackup ? (
          <Button size="sm" className="ml-auto" onClick={onCreateBackup}>{t("nodes.createBackup")}</Button>
        ) : null}
      </div>

      {loading && <p className="text-sm text-muted-foreground">{t("nodes.nodeDetail.loading")}</p>}
      {error && (
        <div className="flex flex-wrap items-center gap-3">
          <p className="text-sm text-destructive" role="alert">
            {t("nodes.nodeDetail.tasksError")}
          </p>
          <Button size="sm" variant="outline" onClick={() => { setError(false); setLoading(true); setAttempt((value) => value + 1); }}>
            {t("common.retry")}
          </Button>
        </div>
      )}
      {!loading && !error && filtered.length === 0 && (
        <p className="text-sm text-muted-foreground">
          {t(filter === "all" ? "nodes.nodeDetail.tasksEmpty" : "nodes.nodeDetail.tasksNoMatch")}
        </p>
      )}
      {filtered.length > 0 && (
        <HorizontalScrollRegion
          aria-label={t("nodes.nodeDetail.tabTasks")}
          surface="background"
          frameClassName="overflow-hidden rounded-md border border-border"
        >
          <table className="min-w-full text-sm">
            <thead className="bg-muted">
              <tr>
                <th className="px-3 py-2 text-left font-medium">{t("nodes.nodeDetail.tasksColName")}</th>
                <th className="px-3 py-2 text-left font-medium">{t("nodes.nodeDetail.tasksColStatus")}</th>
                <th className="px-3 py-2 text-left font-medium">{t("nodes.nodeDetail.tasksColLastRun")}</th>
                <th className="px-3 py-2 text-left font-medium">{t("nodes.nodeDetail.tasksColNextRun")}</th>
                <th className="px-3 py-2 text-left font-medium">{t("nodes.nodeDetail.tasksColLogs")}</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((row) => (
                <tr key={row.id} className="border-t border-border hover:bg-muted/40">
                  <td className="px-3 py-2">
                    <Link to={`/app/tasks?taskIds=${row.id}`} className="hover:underline">
                      {row.name}
                    </Link>
                  </td>
                  <td className="px-3 py-2">
                    <span className="rounded bg-muted px-1.5 py-0.5 text-xs">{taskStatusLabel(row, t)}</span>
                  </td>
                  <td className="px-3 py-2 text-muted-foreground tabular-nums">
                    {formatTime(row.startedAt)}
                  </td>
                  <td className="px-3 py-2 text-muted-foreground tabular-nums">
                    {formatTime(row.nextRunAt)}
                  </td>
                  <td className="whitespace-nowrap px-3 py-2">
                    <Link
                      to={`/app/logs?task=${row.id}${row.lastFinishedRunId ? `&run=${row.lastFinishedRunId}` : ""}`}
                      className="text-primary hover:underline"
                    >
                      {t(row.lastFinishedRunId ? "nodes.nodeDetail.tasksLastRunLog" : "nodes.nodeDetail.tasksLog")}
                    </Link>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </HorizontalScrollRegion>
      )}
    </div>
  );
}
