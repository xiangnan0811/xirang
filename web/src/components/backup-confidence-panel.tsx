import { useEffect, useMemo, useRef, useState, type MouseEvent, type ReactNode } from "react";
import { AlertTriangle, CheckCircle2, DatabaseBackup, HelpCircle, ShieldCheck, ShieldQuestion, Terminal } from "lucide-react";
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
import { getErrorMessage } from "@/lib/utils";
import type {
  BackupConfidenceData,
  BackupConfidenceEvidence,
  BackupConfidenceItem,
  BackupConfidenceStatus,
} from "@/types/domain";

const statusTone: Record<BackupConfidenceStatus, "success" | "warning" | "destructive" | "info"> = {
  healthy: "success",
  warning: "warning",
  at_risk: "destructive",
  insufficient: "info",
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

/** The latest backup attempt when it did not succeed; a separate fact from the last verified success. */
function failedAttempt(item: BackupConfidenceItem): BackupConfidenceEvidence | undefined {
  return item.evidence.find((evidence) =>
    evidence.type === "backup_attempt" && (evidence.status === "failed" || evidence.status === "canceled"));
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
  const [revision, setRevision] = useState(0);
  const [data, setData] = useState<BackupConfidenceData | null>(null);
  const [loading, setLoading] = useState(Boolean(token) || import.meta.env.VITE_ENABLE_DEMO_MODE === "true");
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!token) {
      if (import.meta.env.VITE_ENABLE_DEMO_MODE === "true") {
        let cancelled = false;
        import("@/data/mock")
          .then((mocks) => {
            if (!cancelled) {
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
        }
      });
    return () => controller.abort();
  }, [token, t, revision]);

  const visibleItems = useMemo(() => data?.items.slice(0, 6) ?? [], [data?.items]);
  const { previews, refreshPreviews } = useDatabaseRepairPreviews(token, visibleItems.flatMap((item) => {
    const attempt = failedAttempt(item);
    return attempt?.taskId ? [{ taskId: attempt.taskId, version: String(attempt.taskRunId ?? "") }] : [];
  }));
  const [repairTarget, setRepairTarget] = useState<{ taskId: number; name: string } | null>(null);
  const repairOpenerRef = useRef<HTMLElement | null>(null);

  if (loading) {
    return (
      <DataSurface>
        <DataSurfaceHeader
          title={
            <span className="inline-flex items-center gap-2">
              <ShieldCheck className="size-4 text-primary" aria-hidden="true" />
              {t("backupConfidence.title")}
            </span>
          }
        />
        <DataSurfaceContent>
          <LoadingState title={t("backupConfidence.loadingTitle")} rows={3} />
        </DataSurfaceContent>
      </DataSurface>
    );
  }

  if ((error && !repairTarget) || !data) {
    return (
      <DataSurface>
        <DataSurfaceHeader
          title={
            <span className="inline-flex items-center gap-2">
              <ShieldCheck className="size-4 text-primary" aria-hidden="true" />
              {t("backupConfidence.title")}
            </span>
          }
        />
        <DataSurfaceContent>
          <InlineAlert tone="warning">{error ?? t("common.noData")}</InlineAlert>
        </DataSurfaceContent>
      </DataSurface>
    );
  }

  return (
    <DataSurface>
      <DataSurfaceHeader
        title={
          <span className="inline-flex items-center gap-2">
            <ShieldCheck className="size-4 text-primary" aria-hidden="true" />
            {t("backupConfidence.title")}
          </span>
        }
        description={t("backupConfidence.description")}
        className="md:flex-col md:items-stretch md:justify-start lg:flex-row lg:items-center lg:justify-between"
        actions={
          <div className="grid grid-cols-2 gap-2 sm:grid-cols-4" aria-label={t("backupConfidence.summaryAriaLabel")}>
            <SummaryBadge label={t("backupConfidence.status.healthy")} value={data.summary.healthy} tone="success" />
            <SummaryBadge label={t("backupConfidence.status.warning")} value={data.summary.warning} tone="warning" />
            <SummaryBadge label={t("backupConfidence.status.at_risk")} value={data.summary.atRisk} tone="destructive" />
            <SummaryBadge label={t("backupConfidence.status.insufficient")} value={data.summary.insufficient} tone="info" />
          </div>
        }
      />
      <DataSurfaceContent>
        {visibleItems.length > 0 ? (
          <div className="grid grid-cols-1 gap-3 xl:grid-cols-2">
            {visibleItems.map((item) => {
              const attempt = failedAttempt(item);
              const taskId = attempt?.taskId;
              return (
                <ConfidenceItemCard
                  key={item.id}
                  item={item}
                  attempt={attempt}
                  repair={taskId ? previews.get(taskId) : undefined}
                  onOpenRepair={taskId ? (event) => {
                    repairOpenerRef.current = event.currentTarget;
                    setRepairTarget({ taskId, name: itemTitle(item) });
                  } : undefined}
                />
              );
            })}
          </div>
        ) : (
          <div className="flex min-h-[120px] flex-col items-center justify-center gap-2 text-center text-muted-foreground">
            <CheckCircle2 className="size-8 text-success" aria-hidden="true" />
            <p className="text-sm font-medium text-success">{t("backupConfidence.empty")}</p>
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

function ConfidenceItemCard({ item, attempt, repair, onOpenRepair }: {
  item: BackupConfidenceItem;
  attempt?: BackupConfidenceEvidence;
  repair?: DatabaseRepairLookup;
  onOpenRepair?: (event: MouseEvent<HTMLButtonElement>) => void;
}) {
  const { t } = useTranslation();
  const { role } = useAuth();
  const mainReason = item.reasons[0];
  const primaryNextStep = item.nextSteps[0];
  const lastSuccess = item.evidence.find((evidence) => evidence.type === "backup" && evidence.observedAt);
  const drill = item.evidence.find((evidence) => evidence.type === "drill");
  // These facts have their own rows when the latest attempt failed, so the list does not repeat them.
  const listedEvidence = attempt
    ? item.evidence.filter(({ type }) => type !== "backup_attempt" && type !== "backup" && type !== "drill")
    : item.evidence;
  const preview = typeof repair === "object" && repair.state !== "not_applicable" ? repair : null;
  const actionable = preview?.state === "available" || preview?.state === "preparing";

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
        {mainReason ? (
          <InlineAlert tone={mainReason.severity === "critical" ? "critical" : "warning"}>
            {mainReason.message}
          </InlineAlert>
        ) : (
          <InlineAlert tone="success">{t("backupConfidence.noIssues")}</InlineAlert>
        )}

        {attempt ? (
          <dl className="space-y-1.5 text-xs">
            <AttemptFact label={t("databaseRepair.confidence.latest")}>
              <span className="font-medium text-destructive">
                {t(attempt.status === "canceled" ? "status.task.canceled" : "status.task.failed")}
              </span>
              {attempt.observedAt ? <span className="tabular-nums">{formatTime(attempt.observedAt)}</span> : null}
              {attempt.taskId && attempt.taskRunId ? (
                <Link
                  to={`/app/logs?task=${attempt.taskId}&run=${attempt.taskRunId}`}
                  className="inline-flex items-center gap-1 rounded-sm font-medium text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                >
                  <Terminal className="size-3.5" aria-hidden="true" />
                  {t("databaseRepair.confidence.viewLogs")}
                </Link>
              ) : null}
            </AttemptFact>
            <AttemptFact label={t("databaseRepair.confidence.lastSuccess")}>
              {lastSuccess?.observedAt
                ? <span className="tabular-nums">{formatTime(lastSuccess.observedAt)}</span>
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
        ) : null}

        {listedEvidence.length > 0 ? (
          <div className="space-y-1.5" aria-label={t("backupConfidence.evidenceLabel")}>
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
