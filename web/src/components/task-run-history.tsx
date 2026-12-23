import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { redisBackupError } from "@/lib/redis-backup-error";
import { ArrowRightLeft, Clock, GitBranch, History, Play, RotateCcw, Timer, ChevronLeft, ChevronRight, ShieldCheck } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { apiClient } from "@/lib/api/client";
import { formatTaskDuration } from "@/lib/date-utils";
import { getTaskStatusMeta } from "@/lib/status";
import { cn } from "@/lib/utils";
import type { TaskRunRecord } from "@/types/domain";
import { TaskRunDetail } from "@/components/task-run-detail";

const PAGE_SIZE = 10;

function getTriggerIcon(type: TaskRunRecord["triggerType"]) {
  switch (type) {
    case "cron":
      return <Clock className="size-3.5" aria-hidden="true" />;
    case "retry":
      return <RotateCcw className="size-3.5" aria-hidden="true" />;
    case "restore":
      return <Timer className="size-3.5" aria-hidden="true" />;
    case "chain":
      return <GitBranch className="size-3.5" aria-hidden="true" />;
    case "migration":
      return <ArrowRightLeft className="size-3.5" aria-hidden="true" />;
    case "drill":
      return <ShieldCheck className="size-3.5" aria-hidden="true" />;
    default:
      return <Play className="size-3.5" aria-hidden="true" />;
  }
}

function getTriggerLabelKey(type: TaskRunRecord["triggerType"]): string {
  switch (type) {
    case "cron":
    case "retry":
    case "restore":
    case "chain":
    case "migration":
    case "drill":
      return `tasks.triggerType.${type}`;
    default:
      return "tasks.triggerType.manual";
  }
}

type Props = {
  taskId: number;
  token: string;
  onSelectRun?: (run: TaskRunRecord) => void;
  page?: number;
  onPageChange?: (page: number) => void;
  returnFocusRunId?: number | null;
  initialFocusRunId?: number | null;
};

export function TaskRunHistory(props: Props) {
  const { i18n } = useTranslation();
  return <TaskRunHistoryContent key={JSON.stringify([props.taskId, props.token, i18n.language])} {...props} />;
}

function TaskRunHistoryContent({
  taskId,
  token,
  onSelectRun,
  page: controlledPage,
  onPageChange,
  returnFocusRunId,
  initialFocusRunId,
}: Props) {
  const { t } = useTranslation();
  const focusRunId = returnFocusRunId ?? initialFocusRunId ?? null;

  const [runs, setRuns] = useState<TaskRunRecord[]>([]);
  const [total, setTotal] = useState(0);
  const [uncontrolledPage, setUncontrolledPage] = useState(1);
  const [selectedRun, setSelectedRun] = useState<TaskRunRecord | null>(null);
  const [loadedPage, setLoadedPage] = useState<number | null>(null);
  const [settledRequest, setSettledRequest] = useState<{ page: number; nonce: number; error: string | null } | null>(null);
  const [reloadNonce, setReloadNonce] = useState(0);
  const pendingFocusRunIdRef = useRef<number | null>(focusRunId);

  const page = controlledPage ?? uncontrolledPage;
  const runButtonsRef = useRef<Map<number, HTMLButtonElement>>(new Map());
  const listRef = useRef<HTMLDivElement>(null);
  const controlledPageRef = useRef(controlledPage);
  const onPageChangeRef = useRef(onPageChange);
  useLayoutEffect(() => {
    controlledPageRef.current = controlledPage;
    onPageChangeRef.current = onPageChange;
  }, [controlledPage, onPageChange]);
  const loading = settledRequest === null || settledRequest.page !== page || settledRequest.nonce !== reloadNonce;
  const error = loading ? null : settledRequest?.error ?? null;

  useEffect(() => {
    if (focusRunId !== null) {
      pendingFocusRunIdRef.current = focusRunId;
    }
  }, [focusRunId]);

  const fetchRuns = useCallback((currentPage: number, nonce: number, signal: AbortSignal) => {
    return apiClient.getTaskRuns(token, taskId, {
      pageSize: PAGE_SIZE,
      page: currentPage,
      signal,
    }).then((result) => {
      if (signal.aborted) return;
      setTotal(result.total);
      const lastPage = Math.max(1, Math.ceil(result.total / PAGE_SIZE));
      if (currentPage > lastPage) {
        if (controlledPageRef.current === undefined) setUncontrolledPage(lastPage);
        onPageChangeRef.current?.(lastPage);
      } else {
        setRuns(result.items);
        setLoadedPage(currentPage);
      }
      setSettledRequest({ page: currentPage, nonce, error: null });
    }).catch((err) => {
      if (!signal.aborted) {
        setSettledRequest({ page: currentPage, nonce, error: err instanceof Error ? err.message : t('taskRunHistory.loadFailed') });
      }
    });
  }, [token, taskId, t]);

  useLayoutEffect(() => {
    const controller = new AbortController();
    void fetchRuns(page, reloadNonce, controller.signal);
    return () => controller.abort();
  }, [fetchRuns, page, reloadNonce]);

  useEffect(() => {
    if (loading || loadedPage !== page || selectedRun || pendingFocusRunIdRef.current === null) return;
    const button = runButtonsRef.current.get(pendingFocusRunIdRef.current);
    if (button && button.isConnected) button.focus();
    else listRef.current?.focus();
    pendingFocusRunIdRef.current = null;
  }, [loading, loadedPage, page, runs, selectedRun]);

  const changePage = (nextPage: number) => {
    pendingFocusRunIdRef.current = null;
    if (controlledPage === undefined) {
      setUncontrolledPage(nextPage);
    }
    onPageChange?.(nextPage);
  };

  const handleSelectRun = (run: TaskRunRecord) => {
    if (onSelectRun) {
      onSelectRun(run);
      return;
    }
    setSelectedRun(run);
  };

  if (selectedRun && !onSelectRun) {
    return (
      <TaskRunDetail
        run={selectedRun}
        token={token}
        onBack={() => {
          pendingFocusRunIdRef.current = selectedRun.id;
          setSelectedRun(null);
        }}
      />
    );
  }

  const totalPages = Math.ceil(total / PAGE_SIZE);
  const currentPage = page;

  if (loading && loadedPage === null) {
    return <LoadingState title={t('taskRunHistory.loadingTitle')} description={t('taskRunHistory.loadingDesc')} rows={3} />;
  }

  if (error) {
    return (
      <InlineAlert tone="critical" title={t('taskRunHistory.loadFailed')}>
        <p>{error}</p>
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="mt-2"
          onClick={() => {
            setReloadNonce((n) => n + 1);
          }}
        >
          {t('common.retry')}
        </Button>
      </InlineAlert>
    );
  }

  if (!runs.length && !loading && loadedPage === page && page === 1) {
    return (
      <div ref={listRef} tabIndex={-1}>
        <EmptyState icon={History} title={t('taskRunHistory.noRecords')} />
      </div>
    );
  }

  return (
    <div ref={listRef} tabIndex={-1} className="space-y-3">
      {loading ? <LoadingState title={t('taskRunHistory.loadingTitle')} description={t('taskRunHistory.loadingDesc')} rows={3} /> : null}
      <div className="space-y-2">
        {runs.map((run) => {
          const statusMeta = getTaskStatusMeta(run.status);
          const statusLabel = run.status === "warning"
            ? t('taskRunHistory.statusCompletedWithWarnings')
            : statusMeta.label;
          return (
            <button
              key={run.id}
              ref={(node) => {
                if (node) {
                  runButtonsRef.current.set(run.id, node);
                } else {
                  runButtonsRef.current.delete(run.id);
                }
              }}
              type="button"
              disabled={loading}
              className={cn(
                "w-full rounded-lg border border-border/60 bg-card/50 p-3 text-left transition-colors hover:bg-accent/50",
                "focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              )}
              onClick={() => handleSelectRun(run)}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="flex items-center gap-1 text-xs text-muted-foreground">
                    {getTriggerIcon(run.triggerType)}
                    {t(getTriggerLabelKey(run.triggerType))}
                  </span>
                  <Badge tone={statusMeta.variant} className="text-micro px-1.5 py-0">
                    {statusLabel}
                  </Badge>
                  {run.verifyStatus !== "none" && !(run.status === "warning" && run.verifyStatus === "warning") && (
                    <Badge
                      tone={run.verifyStatus === "passed" ? "success" : "warning"}
                      className="text-micro px-1.5 py-0"
                    >
                      {run.verifyStatus === "passed" ? t('taskRunHistory.verifyPassed') : run.verifyStatus === "warning" ? t('taskRunHistory.verifyWarning') : t('taskRunHistory.verifyFailed')}
                    </Badge>
                  )}
                </div>
                <span className="text-xs text-muted-foreground">#{run.id}</span>
              </div>
              <div className="mt-1.5 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
                <span>{t('taskRunHistory.startedAt', { time: run.startedAt })}</span>
                {run.durationMs > 0 && <span>{t('taskRunHistory.duration', { value: formatTaskDuration(run.durationMs) })}</span>}
                {run.throughputMbps > 0 && <span>{t('taskRunHistory.speed', { value: run.throughputMbps.toFixed(1) })}</span>}
              </div>
              {run.lastError && (
                <p className="mt-1 truncate text-xs text-destructive">{redisBackupError(run.lastError, t)}</p>
              )}
            </button>
          );
        })}
      </div>

      {(totalPages > 1 || page > 1) && (
        <div className="flex items-center justify-between pt-1">
          <span className="text-xs text-muted-foreground">
            {t('taskRunHistory.pagination', { total, current: currentPage, pages: totalPages })}
          </span>
          <div className="flex items-center gap-1">
            <Button
              type="button"
              variant="outline"
              size="icon"
              className="size-7"
              aria-disabled={page <= 1 || loading}
              onClick={() => { if (page > 1 && !loading) changePage(page - 1); }}
              aria-label={t('taskRunHistory.prevPage')}
            >
              <ChevronLeft className="size-3.5" aria-hidden="true" />
            </Button>
            <Button
              type="button"
              variant="outline"
              size="icon"
              className="size-7"
              aria-disabled={page >= totalPages || loading}
              onClick={() => { if (page < totalPages && !loading) changePage(page + 1); }}
              aria-label={t('taskRunHistory.nextPage')}
            >
              <ChevronRight className="size-3.5" aria-hidden="true" />
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}
