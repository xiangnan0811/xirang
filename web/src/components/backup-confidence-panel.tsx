import { useEffect, useId, useMemo, useRef, useState, type MouseEvent, type ReactNode } from "react";
import { AlertTriangle, CheckCircle2, DatabaseBackup, HelpCircle, RefreshCw, ShieldCheck, ShieldQuestion, Terminal } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { DatabaseRepairDialog } from "@/components/database-repair-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceHeader,
} from "@/components/ui/data-surface";
import { restoreConnectedDialogOpener } from "@/components/ui/dialog-opener";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { useAuth } from "@/context/auth-context.hooks";
import { useTasksContextOptional } from "@/context/tasks-context.hooks";
import { useDatabaseRepairPreviews, type DatabaseRepairLookup } from "@/hooks/use-database-repair-previews";
import { apiClient } from "@/lib/api/client";
import { formatTime } from "@/lib/date-utils";
import { cn, getErrorMessage } from "@/lib/utils";
import type {
  BackupConfidenceData,
  BackupConfidenceEvidence,
  BackupConfidenceItem,
  BackupConfidenceStatus,
  TaskRecord,
} from "@/types/domain";

const CONFIDENCE_INITIAL_LIMIT = 6;

const statusTone: Record<BackupConfidenceStatus, "success" | "warning" | "destructive" | "info"> = {
  healthy: "success",
  warning: "warning",
  at_risk: "destructive",
  insufficient: "info",
};

const statusPriority: Record<BackupConfidenceStatus, number> = {
  at_risk: 0,
  warning: 1,
  insufficient: 2,
  healthy: 3,
};

function StatusIcon({ status }: { status: BackupConfidenceStatus }) {
  switch (status) {
    case "healthy":
      return <CheckCircle2 className="size-4" aria-hidden="true" />;
    case "warning":
      return <AlertTriangle className="size-4" aria-hidden="true" />;
    case "at_risk":
      return <ShieldQuestion className="size-4" aria-hidden="true" />;
    case "insufficient":
      return <HelpCircle className="size-4" aria-hidden="true" />;
  }
}

function itemTitle(item: BackupConfidenceItem): string {
  if (item.policyName && item.nodeName) return `${item.policyName} · ${item.nodeName}`;
  return item.policyName || item.nodeName || item.id;
}

function attemptStatusKey(status: string): string {
  switch (status) {
    case "running":
    case "pending":
    case "retrying":
    case "success":
    case "failed":
    case "canceled":
    case "skipped":
      return `status.task.${status}`;
    default:
      return "status.task.unknown";
  }
}

function attemptStatusClass(status: string): string {
  if (status === "failed" || status === "canceled") return "text-[hsl(var(--destructive-text))]";
  if (status === "success") return "text-[hsl(var(--success-text))]";
  return "text-foreground";
}

function failedAttempts(item: BackupConfidenceItem): BackupConfidenceEvidence[] {
  return item.evidence.filter((evidence) =>
    evidence.type === "backup_attempt" && (evidence.status === "failed" || evidence.status === "canceled"));
}

/**
 * Only structured `recent_backup_failed` reasons mark a failure as current; pre-repair historical attempts
 * never carry that reason. When several failed attempts exist on one policy, none can be singled out here.
 */
function currentFailedAttempt(item: BackupConfidenceItem): BackupConfidenceEvidence | undefined {
  if (!item.reasons.some((reason) => reason.code === "recent_backup_failed")) return undefined;
  const failed = failedAttempts(item);
  return failed.length === 1 ? failed[0] : undefined;
}

/** Keeps repair preview lookups available when a single task owns the failed evidence, even for pre-repair history. */
function repairCandidateAttempt(item: BackupConfidenceItem): BackupConfidenceEvidence | undefined {
  const current = currentFailedAttempt(item);
  if (current?.taskId) return current;
  const failed = failedAttempts(item);
  const taskIds = new Set(failed.map((entry) => entry.taskId).filter((id): id is number => Boolean(id)));
  if (taskIds.size !== 1) return undefined;
  return failed.find((entry) => entry.taskId);
}

/**
 * The API lists one attempt per task first and puts the current summary first within each type.
 * Several attempts would fill the preview, so only then do completion and drill evidence get reserved rows.
 * A task attempt listed ahead of the completion is history and goes last; one listed after it can be a current failure.
 */
function previewEvidence(evidence: BackupConfidenceEvidence[]): BackupConfidenceEvidence[] {
  const completionIndex = evidence.findIndex(({ type }) => type === "backup");
  const history = evidence.filter(({ type }, index) => type === "task_attempt" && index < completionIndex);
  const reserved = evidence.filter(({ type }) => type === "backup_attempt").length < 2
    ? []
    : ["backup_attempt", "backup", "drill"].flatMap((type) => evidence.find((entry) => entry.type === type) ?? []);
  const rest = evidence.filter((entry) => !reserved.includes(entry) && !history.includes(entry));
  return [...reserved, ...rest, ...history].slice(0, 3);
}

export function BackupConfidencePanel() {
  const { token } = useAuth();
  const { i18n } = useTranslation();
  return <BackupConfidencePanelContent key={`${token ?? ""}:${i18n.language}`} />;
}

function BackupConfidencePanelContent() {
  const { t } = useTranslation();
  const { token, role } = useAuth();
  const context = useTasksContextOptional();
  const operations = role === "admin" || role === "operator" ? context : null;
  const canRetry = Boolean(token) || import.meta.env.VITE_ENABLE_DEMO_MODE === "true";
  const [revision, setRevision] = useState(0);
  const [data, setData] = useState<BackupConfidenceData | null>(null);
  const [loading, setLoading] = useState(canRetry);
  const [retrying, setRetrying] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [showAll, setShowAll] = useState(false);
  const listId = useId();

  useEffect(() => {
    if (!token) {
      if (import.meta.env.VITE_ENABLE_DEMO_MODE === "true") {
        let cancelled = false;
        import("@/data/mock")
          .then((mocks) => {
            if (!cancelled) {
              setError(null);
              setData(mocks.buildMockBackupConfidence());
            }
          })
          .catch((err) => {
            if (!cancelled) {
              setError(getErrorMessage(err, t("backupConfidence.loadFailed")));
            }
          })
          .finally(() => {
            if (!cancelled) {
              setLoading(false);
              setRetrying(false);
            }
          });
        return () => {
          cancelled = true;
        };
      }
      return;
    }
    const controller = new AbortController();
    apiClient
      .getBackupConfidence(token, { signal: controller.signal })
      .then((result) => {
        if (!controller.signal.aborted) {
          setError(null);
          setData(result);
        }
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setError(getErrorMessage(err, t("backupConfidence.loadFailed")));
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoading(false);
          setRetrying(false);
        }
      });
    return () => controller.abort();
  }, [token, t, revision]);

  const sortedItems = useMemo(
    () => [...(data?.items ?? [])].sort(
      (a, b) => (statusPriority[a.status] - statusPriority[b.status]) || (a.score - b.score),
    ),
    [data?.items],
  );
  const hasOverflow = sortedItems.length > CONFIDENCE_INITIAL_LIMIT;
  const visibleItems = useMemo(
    () => (showAll ? sortedItems : sortedItems.slice(0, CONFIDENCE_INITIAL_LIMIT)),
    [showAll, sortedItems],
  );
  const { previews, refreshPreviews } = useDatabaseRepairPreviews(token, visibleItems.flatMap((item) => {
    const candidate = repairCandidateAttempt(item);
    return candidate?.taskId ? [{ taskId: candidate.taskId, version: String(candidate.taskRunId ?? "") }] : [];
  }));
  const [repairTarget, setRepairTarget] = useState<{ taskId: number; name: string } | null>(null);
  const repairOpenerRef = useRef<HTMLElement | null>(null);

  const handleRetry = () => {
    if (!canRetry || retrying) return;
    setRetrying(true);
    setRevision((value) => value + 1);
  };

  const panelTitle = (
    <span className="inline-flex flex-wrap items-center gap-2">
      <ShieldCheck className="size-4 text-primary" aria-hidden="true" />
      {t("backupConfidence.title")}
      <Badge dot={false} tone="neutral">{t("backupConfidence.scopeLabel")}</Badge>
    </span>
  );

  const renderErrorAlert = (message: string) => (
    <InlineAlert tone="warning">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <span>{message}</span>
        {canRetry ? (
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="touch-target min-h-11 shrink-0 lg:min-h-8"
            aria-busy={retrying || undefined}
            aria-disabled={retrying || undefined}
            onClick={handleRetry}
          >
            <RefreshCw className={cn("size-3.5", retrying && "animate-spin motion-reduce:animate-none")} aria-hidden="true" />
            {t("backupConfidence.retry")}
          </Button>
        ) : null}
      </div>
    </InlineAlert>
  );

  if (loading && !data) {
    return (
      <DataSurface>
        <DataSurfaceHeader title={panelTitle} />
        <DataSurfaceContent>
          <LoadingState title={t("backupConfidence.loadingTitle")} rows={3} />
        </DataSurfaceContent>
      </DataSurface>
    );
  }

  if (!data) {
    return (
      <DataSurface>
        <DataSurfaceHeader title={panelTitle} />
        <DataSurfaceContent>
          {renderErrorAlert(error ?? t("common.noData"))}
        </DataSurfaceContent>
      </DataSurface>
    );
  }

  return (
    <DataSurface>
      <DataSurfaceHeader
        title={panelTitle}
        description={t("backupConfidence.description")}
        className="md:flex-col md:items-stretch md:justify-start lg:flex-row lg:items-center lg:justify-between"
        actions={
          <div role="group" className="grid grid-cols-2 gap-2 sm:grid-cols-4" aria-label={t("backupConfidence.summaryAriaLabel")}>
            <SummaryBadge label={t("backupConfidence.status.healthy")} value={data.summary.healthy} tone="success" />
            <SummaryBadge label={t("backupConfidence.status.warning")} value={data.summary.warning} tone="warning" />
            <SummaryBadge label={t("backupConfidence.status.at_risk")} value={data.summary.atRisk} tone="destructive" />
            <SummaryBadge label={t("backupConfidence.status.insufficient")} value={data.summary.insufficient} tone="info" />
          </div>
        }
      />
      <DataSurfaceContent>
        {error && !repairTarget ? (
          <div className="mb-3">{renderErrorAlert(error)}</div>
        ) : null}
        {visibleItems.length > 0 ? (
          <>
            <div id={listId} className="grid grid-cols-1 gap-3 xl:grid-cols-2">
              {visibleItems.map((item) => {
                const attempt = currentFailedAttempt(item);
                const taskId = repairCandidateAttempt(item)?.taskId;
                return (
                  <ConfidenceItemCard
                    key={item.id}
                    item={item}
                    attempt={attempt}
                    tasks={context?.tasks}
                    repair={taskId ? previews.get(taskId) : undefined}
                    onOpenRepair={taskId ? (event) => {
                      repairOpenerRef.current = event.currentTarget;
                      setRepairTarget({ taskId, name: itemTitle(item) });
                    } : undefined}
                  />
                );
              })}
            </div>
            {hasOverflow ? (
              <div className="mt-4 flex flex-wrap items-center justify-between gap-2 border-t border-border/60 pt-3">
                <span className="text-xs tabular-nums text-muted-foreground">
                  {t("backupConfidence.showingCount", { shown: visibleItems.length, total: sortedItems.length })}
                </span>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="touch-target min-h-11 lg:min-h-8"
                  aria-expanded={showAll}
                  aria-controls={listId}
                  onClick={() => setShowAll((current) => !current)}
                >
                  {showAll
                    ? t("backupConfidence.showLess")
                    : t("backupConfidence.showAll", { count: sortedItems.length })}
                </Button>
              </div>
            ) : null}
          </>
        ) : (
          <div className="flex min-h-[120px] flex-col items-center justify-center gap-2 text-center text-muted-foreground">
            <CheckCircle2 className="size-8 text-success" aria-hidden="true" />
            <p className="text-sm font-medium text-[hsl(var(--success-text))]">{t("backupConfidence.empty")}</p>
          </div>
        )}
      </DataSurfaceContent>
      {repairTarget ? (
        <DatabaseRepairDialog
          open
          onOpenChange={(open) => {
            if (!open) setRepairTarget(null);
          }}
          taskId={repairTarget.taskId}
          taskName={repairTarget.name}
          token={token}
          onEnableTask={operations?.resumeTask}
          onBackupNow={operations ? async (id) => (await operations.triggerTask(id)) || undefined : undefined}
          onUpdated={(affected) => {
            refreshPreviews(affected);
            void context?.refreshTasks({ force: true });
            setRetrying(true);
            setRevision((value) => value + 1);
          }}
          onCloseAutoFocus={(event) => restoreConnectedDialogOpener(event, repairOpenerRef.current)}
        />
      ) : null}
    </DataSurface>
  );
}

function SummaryBadge({ label, value, tone }: { label: string; value: number; tone: "success" | "warning" | "destructive" | "info" }) {
  return (
    <div className="min-w-20 rounded-lg border border-border bg-muted/20 px-3 py-2 text-center">
      <div className="text-lg font-semibold leading-none">{value}</div>
      <Badge tone={tone} className="mt-1 justify-center" dot={false}>{label}</Badge>
    </div>
  );
}

function AttemptFact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid gap-x-3 gap-y-0.5 sm:grid-cols-[8rem_minmax(0,1fr)]">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-foreground/90">{children}</dd>
    </div>
  );
}

function ConfidenceItemCard({ item, attempt, tasks, repair, onOpenRepair }: {
  item: BackupConfidenceItem;
  attempt?: BackupConfidenceEvidence;
  tasks?: readonly TaskRecord[];
  repair?: DatabaseRepairLookup;
  onOpenRepair?: (event: MouseEvent<HTMLButtonElement>) => void;
}) {
  const { t } = useTranslation();
  const { role } = useAuth();
  const mainReason = item.reasons[0];
  const primaryNextStep = item.nextSteps[0];
  // The API lists the newest-created backup attempt first; preserve that order without re-sorting.
  const latest = item.evidence.find((evidence) => evidence.type === "backup_attempt");
  const hasDistinctLatest = Boolean(
    latest && attempt && latest !== attempt && !(latest.taskRunId && attempt.taskRunId && latest.taskRunId === attempt.taskRunId),
  );
  const mainReasonMessage = mainReason
    ? mainReason.code === "recent_backup_failed" && latest && latest.status !== "failed" && latest.status !== "canceled"
      ? t("backupConfidence.taskLatestBackupFailed")
      : mainReason.message
    : null;
  const hasBackupAggregate = item.evidence.some((evidence) => evidence.type === "backup");
  const hasBackupFact = item.evidence.some((evidence) => evidence.type === "backup" && Boolean(evidence.observedAt));
  const matchingLastSuccess = attempt?.taskId
    ? item.evidence.find((evidence) =>
        evidence.type === "backup"
        && Boolean(evidence.observedAt)
        && Boolean(evidence.taskId)
        && evidence.taskId === attempt.taskId)
    : undefined;
  const drill = item.evidence.find((evidence) => evidence.type === "drill");
  // These facts have their own rows when a current failed attempt is shown, so the list does not repeat them.
  const listedEvidence = attempt
    ? item.evidence.filter(({ type }) => type !== "backup_attempt" && type !== "backup" && type !== "drill")
    : item.evidence;
  const preview = typeof repair === "object" && repair.state !== "not_applicable" ? repair : null;
  const actionable = preview?.state === "available" || preview?.state === "preparing";

  const taskLabel = (taskId?: number): string | undefined => {
    if (!taskId) return undefined;
    const name = tasks?.find((task) => task.id === taskId)?.name?.trim();
    return name ? `${name} (#${taskId})` : t("backupConfidence.taskFallback", { id: taskId });
  };

  const renderAttemptMeta = (entry: BackupConfidenceEvidence) => {
    const label = taskLabel(entry.taskId);
    return (
      <>
        {label ? <span className="font-medium text-foreground">{label}</span> : null}
        <span className={cn("font-medium", attemptStatusClass(entry.status))}>
          {t(attemptStatusKey(entry.status))}
        </span>
        {entry.observedAt ? <span className="tabular-nums">{formatTime(entry.observedAt)}</span> : null}
        {entry.taskId && entry.taskRunId ? (
          <Link
            to={`/app/logs?task=${entry.taskId}&run=${entry.taskRunId}`}
            aria-label={label ? t("backupConfidence.viewLogsForTask", { task: label }) : t("databaseRepair.confidence.viewLogs")}
            className="inline-flex items-center gap-1 rounded-sm font-medium text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <Terminal className="size-3.5" aria-hidden="true" />
            {t("databaseRepair.confidence.viewLogs")}
          </Link>
        ) : null}
      </>
    );
  };

  return (
    <article className="rounded-lg border border-border bg-card p-4 shadow-sm">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0 space-y-1">
          <h3 className="truncate text-sm font-semibold text-foreground">{itemTitle(item)}</h3>
          <p className="text-xs text-muted-foreground">
            {t("backupConfidence.score", { score: item.score })}
            {item.targets.length > 0 ? ` · ${t("backupConfidence.targets", { count: item.targets.length })}` : ""}
          </p>
        </div>
        <Badge tone={statusTone[item.status]} className="shrink-0">
          <StatusIcon status={item.status} />
          {t(`backupConfidence.status.${item.status}`)}
        </Badge>
      </div>

      <div className="mt-3 space-y-2">
        {mainReason && mainReasonMessage ? (
          <InlineAlert tone={mainReason.severity === "critical" ? "critical" : "warning"}>
            {mainReasonMessage}
          </InlineAlert>
        ) : (
          <InlineAlert tone="success">{t("backupConfidence.noIssues")}</InlineAlert>
        )}

        {attempt ? (
          <dl className="space-y-1.5 text-xs">
            {hasDistinctLatest && latest ? (
              <AttemptFact label={t("databaseRepair.confidence.latest")}>
                {renderAttemptMeta(latest)}
              </AttemptFact>
            ) : null}
            <AttemptFact label={t(hasDistinctLatest ? "backupConfidence.failedTask" : "databaseRepair.confidence.latest")}>
              {renderAttemptMeta(attempt)}
            </AttemptFact>
            <AttemptFact label={t("databaseRepair.confidence.lastSuccess")}>
              {matchingLastSuccess?.observedAt
                ? <span className="tabular-nums">{formatTime(matchingLastSuccess.observedAt)}</span>
                : hasBackupFact
                  ? t("backupConfidence.policyLevelSuccessUnknown")
                  : t("databaseRepair.confidence.noSuccess")}
            </AttemptFact>
            {preview?.oldCopy ? (
              <AttemptFact label={t("databaseRepair.oldCopy.title")}>
                {t(`databaseRepair.oldCopy.status.${preview.oldCopy.status}`)}
              </AttemptFact>
            ) : null}
            <AttemptFact label={t("databaseRepair.confidence.restore")}>
              {t(drill?.status === "success" && !item.reasons.some(({ code }) => code === "drill_not_confident")
                ? "databaseRepair.confidence.restoreVerified"
                : "databaseRepair.confidence.restoreUnverified")}
            </AttemptFact>
          </dl>
        ) : latest && !hasBackupAggregate ? (
          <dl className="space-y-1.5 text-xs">
            <AttemptFact label={t("backupConfidence.evidence.backup")}>
              {t("backupConfidence.coverageIncomplete")}
            </AttemptFact>
          </dl>
        ) : null}

        {listedEvidence.length > 0 ? (
          <div role="group" className="space-y-1.5" aria-label={t("backupConfidence.evidenceLabel")}>
            {previewEvidence(listedEvidence).map((evidence, index) => (
              <div key={`${evidence.type}-${evidence.taskRunId ?? evidence.alertId ?? index}`} className="flex items-start gap-2 text-xs text-muted-foreground">
                <span className="mt-1 size-1.5 rounded-full bg-primary/70" aria-hidden="true" />
                <span className="line-clamp-2">
                  <span className="font-medium text-foreground/80">{t(`backupConfidence.evidence.${evidence.type}`, { defaultValue: evidence.type })}</span>
                  {" · "}{evidence.message}
                </span>
              </div>
            ))}
          </div>
        ) : null}

        {preview && onOpenRepair ? (
          <Button type="button" size="sm" className="touch-target min-h-11 lg:min-h-8" onClick={onOpenRepair}>
            <DatabaseBackup className="mr-1 size-3.5" aria-hidden="true" />
            {t(actionable && role === "admin"
              ? "databaseRepair.action.repair"
              : actionable || preview.state === "blocked" ? "databaseRepair.action.reason" : "databaseRepair.action.details")}
            <span className="sr-only">{itemTitle(item)}</span>
          </Button>
        ) : primaryNextStep && repair !== "loading" ? (
          <div className="rounded-lg border border-dashed border-border bg-muted/20 px-3 py-2 text-xs">
            <span className="font-medium text-foreground">{t("backupConfidence.nextStep")}</span>
            <span className="ml-1 text-muted-foreground">{primaryNextStep.label}</span>
          </div>
        ) : null}
      </div>
    </article>
  );
}
