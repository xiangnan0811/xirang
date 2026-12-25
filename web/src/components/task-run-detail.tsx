import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { redisBackupError } from "@/lib/redis-backup-error";
import { Link, useInRouterContext } from "react-router-dom";
import { ArrowLeft, ArrowRightLeft, Clock, ExternalLink, FileText, GitBranch, Play, RotateCcw, ShieldCheck, Timer } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { apiClient } from "@/lib/api/client";
import { formatTaskDuration } from "@/lib/date-utils";
import { getTaskStatusMeta } from "@/lib/status";
import type { LogEvent, RestoreDrillStatus, TaskRunDiagnostic, TaskRunRecord } from "@/types/domain";
import { BackupAssetsTaskContextLink } from "@/features/backup-assets/backup-assets-task-context-link";

function getTriggerIcon(type: TaskRunRecord["triggerType"]) {
  switch (type) {
    case "cron":
      return <Clock className="size-4" aria-hidden="true" />;
    case "retry":
      return <RotateCcw className="size-4" aria-hidden="true" />;
    case "restore":
      return <Timer className="size-4" aria-hidden="true" />;
    case "chain":
      return <GitBranch className="size-4" aria-hidden="true" />;
    case "migration":
      return <ArrowRightLeft className="size-4" aria-hidden="true" />;
    case "drill":
      return <ShieldCheck className="size-4" aria-hidden="true" />;
    default:
      return <Play className="size-4" aria-hidden="true" />;
  }
}

function getTriggerDetailKey(type: TaskRunRecord["triggerType"]): string {
  switch (type) {
    case "cron":
    case "retry":
    case "restore":
    case "chain":
    case "migration":
    case "drill":
      return `tasks.triggerTypeDetail.${type}`;
    default:
      return "tasks.triggerTypeDetail.manual";
  }
}

function drillStatusTone(status: RestoreDrillStatus): "success" | "destructive" | "warning" | "neutral" {
  if (status === "success") return "success";
  if (status === "failed") return "destructive";
  if (status === "running" || status === "pending") return "warning";
  return "neutral";
}

function logLevelClass(level: LogEvent["level"]) {
  switch (level) {
    case "error":
      return "text-destructive";
    case "warn":
      return "text-warning";
    default:
      return "text-muted-foreground";
  }
}

type Props = {
  run: TaskRunRecord;
  token: string;
  onBack: () => void;
};

export function TaskRunDetail(props: Props) {
  const { i18n } = useTranslation();
  return <TaskRunDetailContent key={JSON.stringify([props.run.id, props.token, i18n.language])} {...props} />;
}

function RunPointEvidence({ token, pointId, runId, taskId }: { token: string; pointId: string; runId: number; taskId: number }) {
  const { t } = useTranslation();
  const [proof, setProof] = useState<boolean>();
  useEffect(() => {
    const controller = new AbortController();
    void apiClient.getRecoveryPoint(token, pointId, controller.signal).then((result) => {
      if (controller.signal.aborted || result.status !== "available") return;
      const point = result.value;
      if (point.id === pointId && point.semantics === "xirang_manifest" && point.lineage.producingTaskId === taskId &&
          point.lineage.producingTaskRunId === runId) setProof(point.sourceProofStored);
    }, () => {
      if (!controller.signal.aborted) setProof(undefined);
    });
    return () => controller.abort();
  }, [token, pointId, taskId, runId]);
  return <p className={proof === false ? "text-sm text-warning" : "text-sm text-muted-foreground"}>
    {t(proof === undefined ? "backupAssets.pointFacts.unknown" : proof ? "backupAssets.pointFacts.stored" : "backupAssets.pointFacts.missing")}
  </p>;
}

/** Facts recorded by this run. A missing fact is shown as not recorded, never as a negative result. */
function RunDiagnostic({ diagnostic }: { diagnostic: TaskRunDiagnostic }) {
  const { t } = useTranslation();
  const facts: [label: string, value: string | undefined][] = [
    ["stageLabel", diagnostic.stage && `stage.${diagnostic.stage}`],
    ["reasonLabel", diagnostic.reason && `reason.${diagnostic.reason}`],
    ["writeLabel", diagnostic.writeStarted === undefined
      ? undefined
      : diagnostic.writeStarted ? "writeStarted" : "writeNotStarted"],
    ["verifiedLabel", diagnostic.verified === undefined ? undefined : diagnostic.verified ? "verified" : "notVerified"],
  ];
  if (diagnostic.protectionReason) facts.push(["protectionLabel", `protection.${diagnostic.protectionReason}`]);
  return (
    <section className="rounded border border-border p-3">
      <h4 className="text-sm font-medium">{t("databaseRepair.diagnostic.title")}</h4>
      <dl className="mt-2 grid grid-cols-1 gap-x-4 gap-y-2 text-sm sm:grid-cols-2">
        {facts.map(([label, value]) => (
          <div key={label}>
            <dt className="text-muted-foreground">{t(`databaseRepair.diagnostic.${label}`)}</dt>
            <dd>{t(`databaseRepair.diagnostic.${value ?? "notRecorded"}`)}</dd>
          </div>
        ))}
        {diagnostic.backupScope ? (
          <div>
            <dt className="text-muted-foreground">{t("databaseRepair.diagnostic.scopeLabel")}</dt>
            <dd>{t(`databaseRepair.scope.${diagnostic.backupScope}`)}</dd>
          </div>
        ) : null}
      </dl>
    </section>
  );
}

function TaskRunDetailContent({ run, token, onBack }: Props) {
  const { t } = useTranslation();
  const inRouter = useInRouterContext();
  const [detailRun, setDetailRun] = useState<TaskRunRecord>(run);
  const [detailError, setDetailError] = useState<string | null>(null);
  const [detailRetryNonce, setDetailRetryNonce] = useState(0);
  const [logs, setLogs] = useState<LogEvent[]>([]);
  const [logsLoading, setLogsLoading] = useState(true);
  const [logsError, setLogsError] = useState<string | null>(null);
  const [logsRetryNonce, setLogsRetryNonce] = useState(0);

  const [previousRun, setPreviousRun] = useState(run);
  if (previousRun !== run) {
    setPreviousRun(run);
    setDetailRun(run);
    setDetailError(null);
  }

  const fetchDetail = useCallback((signal?: AbortSignal) => {
    return apiClient.getTaskRun(token, run.id, { signal }).then((result) => {
      if (!signal?.aborted) {
        setDetailRun(result);
        setDetailError(null);
      }
    }).catch((err) => {
      if (!signal?.aborted) {
        setDetailError(err instanceof Error ? err.message : t('taskRunDetail.loadDetailFailed'));
      }
    });
  }, [token, run.id, t]);

  const fetchLogs = useCallback((signal?: AbortSignal) => {
    return apiClient.getTaskRunLogs(token, run.id, { limit: 500, signal }).then((result) => {
      if (!signal?.aborted) {
        setLogs(result);
        setLogsError(null);
      }
    }).catch((err) => {
      if (!signal?.aborted) setLogsError(err instanceof Error ? err.message : t('tasks.fetchLogsFailed'));
    }).finally(() => {
      if (!signal?.aborted) setLogsLoading(false);
    });
  }, [token, run.id, t]);

  useEffect(() => {
    const controller = new AbortController();
    void fetchDetail(controller.signal);
    return () => controller.abort();
  }, [fetchDetail, detailRetryNonce]);

  useEffect(() => {
    const controller = new AbortController();
    void fetchLogs(controller.signal);
    return () => controller.abort();
  }, [fetchLogs, logsRetryNonce]);

  const statusMeta = getTaskStatusMeta(detailRun.status);
  const statusLabel = detailRun.status === "warning"
    ? t('taskRunHistory.statusCompletedWithWarnings')
    : statusMeta.label;
  const fullLogsHref = `/app/logs?task=${detailRun.taskId}&run=${detailRun.id}`;
  const fullLogsLabel = t('taskRunDetail.viewFullRunLogs');
  const pointId = detailRun.composedRecoveryPointId ?? detailRun.rsyncRecoveryPointId;
  const drillEvidence = detailRun.drillEvidence;
  const drillPhases = drillEvidence ? [
    {
      key: "restore",
      status: drillEvidence.restoreStatus,
      startedAt: drillEvidence.restoreStartedAt,
      finishedAt: drillEvidence.restoreFinishedAt,
      error: drillEvidence.restoreError,
    },
    {
      key: "verify",
      status: drillEvidence.verifyStatus,
      startedAt: drillEvidence.verifyStartedAt,
      finishedAt: drillEvidence.verifyFinishedAt,
      error: drillEvidence.verifyError,
    },
    {
      key: "postVerify",
      status: drillEvidence.postVerifyStatus,
      finishedAt: drillEvidence.postVerifyFinishedAt,
      error: drillEvidence.postVerifyError,
    },
    {
      key: "cleanup",
      status: drillEvidence.cleanupStatus,
      startedAt: drillEvidence.cleanupStartedAt,
      finishedAt: drillEvidence.cleanupFinishedAt,
      error: drillEvidence.cleanupError,
    },
  ] : [];

  return (
    <div className="space-y-4">
      <div className="flex items-center gap-2">
        <Button type="button" variant="ghost" size="icon" className="size-7" onClick={onBack} aria-label={t('taskRunDetail.backAriaLabel')}>
          <ArrowLeft className="size-4" aria-hidden="true" />
        </Button>
        <span className="text-sm font-medium">{t('taskRunDetail.recordTitle', { id: detailRun.id })}</span>
        <BackupAssetsTaskContextLink
          taskId={detailRun.taskId}
          recoveryPointId={pointId}
          className="ml-auto"
        />
      </div>

      {detailRun.status === "success" && !["restore", "drill", "migration"].includes(detailRun.triggerType) ? (
        <div className="space-y-1">
          <p className="text-sm text-muted-foreground">{t("taskRunDetail.checkPoint")}</p>
          {pointId ? (
            <RunPointEvidence key={pointId} token={token} pointId={pointId}
              runId={detailRun.id} taskId={detailRun.taskId} />
          ) : <p className="text-sm">{t("taskRunDetail.noPoint")}</p>}
          {!detailRun.composedRecoveryPointId ? <p className="text-xs text-muted-foreground">{t("taskRunDetail.exportProof")}</p> : null}
        </div>
      ) : null}

      {detailError ? (
        <InlineAlert tone="warning" title={t('taskRunDetail.loadDetailFailed')}>
          <p>{detailError}</p>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="mt-2"
            onClick={() => {
              setDetailError(null);
              setDetailRetryNonce((n) => n + 1);
            }}
          >
            {t('common.retry')}
          </Button>
        </InlineAlert>
      ) : null}

      <div className="glass-panel p-5 space-y-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="flex items-center gap-1.5 text-sm">
            {getTriggerIcon(detailRun.triggerType)}
            {t(getTriggerDetailKey(detailRun.triggerType))}
          </span>
          <Badge tone={statusMeta.variant}>{statusLabel}</Badge>
          {detailRun.verifyStatus !== "none" && !(detailRun.status === "warning" && detailRun.verifyStatus === "warning") && (
            <Badge tone={detailRun.verifyStatus === "passed" ? "success" : "warning"}>
              {detailRun.verifyStatus === "passed" ? t('taskRunHistory.verifyPassed') : detailRun.verifyStatus === "warning" ? t('taskRunHistory.verifyWarning') : t('taskRunHistory.verifyFailed')}
            </Badge>
          )}
        </div>

        <div className="grid grid-cols-2 gap-x-4 gap-y-2 text-sm">
          <div>
            <span className="text-muted-foreground">{t('taskRunDetail.createdAt')}</span>
            <p>{detailRun.createdAt}</p>
          </div>
          <div>
            <span className="text-muted-foreground">{t('taskRunDetail.startedAt')}</span>
            <p>{detailRun.startedAt}</p>
          </div>
          <div>
            <span className="text-muted-foreground">{t('taskRunDetail.finishedAt')}</span>
            <p>{detailRun.finishedAt}</p>
          </div>
          <div>
            <span className="text-muted-foreground">{t('taskRunDetail.duration')}</span>
            <p>{detailRun.durationMs > 0 || (detailRun.finishedAt && detailRun.finishedAt !== "-") ? formatTaskDuration(detailRun.durationMs) : "—"}</p>
          </div>
          {detailRun.throughputMbps > 0 && (
            <div>
              <span className="text-muted-foreground">{t('taskRunDetail.avgSpeed')}</span>
              <p>{detailRun.throughputMbps.toFixed(2)} Mbps</p>
            </div>
          )}
        </div>

        {detailRun.lastError && (
          <div className="rounded border border-destructive/30 bg-destructive/5 p-2">
            <p className="text-xs font-medium text-destructive">{t('taskRunDetail.errorInfo')}</p>
            <p className="mt-1 text-sm text-destructive/90 break-all">{redisBackupError(detailRun.lastError, t)}</p>
          </div>
        )}

        {!detailRun.diagnostic && detailRun.legacyReason ? (
          <p className="text-sm text-muted-foreground">
            {t(`databaseRepair.diagnostic.legacy.${detailRun.legacyReason}`)}
          </p>
        ) : null}
        {detailRun.diagnostic && ["failed", "canceled", "warning"].includes(detailRun.status) ? (
          <RunDiagnostic diagnostic={detailRun.diagnostic} />
        ) : null}
      </div>

      {drillEvidence ? (
        <div className="glass-panel p-5 space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h4 className="text-sm font-medium">{t('taskRunDetail.drillEvidence.title')}</h4>
              <p className="mt-1 text-xs text-muted-foreground">{t('taskRunDetail.drillEvidence.description')}</p>
            </div>
            <Badge tone={drillStatusTone(drillEvidence.status)}>
              {t(`taskRunDetail.drillEvidence.status.${drillEvidence.status}`)}
            </Badge>
          </div>

          <div className="grid gap-3 text-sm sm:grid-cols-2">
            <div>
              <span className="text-muted-foreground">{t('taskRunDetail.drillEvidence.sandboxNode')}</span>
              <p>{drillEvidence.sandboxNodeName || `#${drillEvidence.sandboxNodeId}`}</p>
            </div>
            <div>
              <span className="text-muted-foreground">{t('taskRunDetail.drillEvidence.sandboxPath')}</span>
              <p className="break-all font-mono text-xs">{drillEvidence.sandboxPath}</p>
            </div>
            <div>
              <span className="text-muted-foreground">{t('taskRunDetail.drillEvidence.sourceTaskRun')}</span>
              <p>{drillEvidence.sourceTaskRunId ? `#${drillEvidence.sourceTaskRunId}` : "-"}</p>
            </div>
            <div>
              <span className="text-muted-foreground">{t('taskRunDetail.drillEvidence.snapshotRef')}</span>
              <p className="break-all font-mono text-xs">{drillEvidence.snapshotRef || "-"}</p>
            </div>
            <div>
              <span className="text-muted-foreground">{t('taskRunDetail.drillEvidence.failedStep')}</span>
              <p>{drillEvidence.failedStep ? t(`taskRunDetail.drillEvidence.failedSteps.${drillEvidence.failedStep}`, { defaultValue: drillEvidence.failedStep }) : "-"}</p>
            </div>
            <div>
              <span className="text-muted-foreground">{t('taskRunDetail.drillEvidence.confidenceEligible')}</span>
              <p>{drillEvidence.confidenceEligible ? t('common.success') : t('common.failed')}</p>
            </div>
          </div>

          <div className="grid gap-2 sm:grid-cols-2">
            {drillPhases.map((phase) => (
              <div key={phase.key} className="rounded-md border border-border/70 bg-secondary/40 p-3 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-medium text-foreground">{t(`taskRunDetail.drillEvidence.phases.${phase.key}`)}</span>
                  <Badge tone={drillStatusTone(phase.status)} className="text-micro px-1.5 py-0">
                    {t(`taskRunDetail.drillEvidence.status.${phase.status}`)}
                  </Badge>
                </div>
                <div className="mt-2 space-y-1 text-muted-foreground">
                  {phase.startedAt ? <p>{t('taskRunDetail.startedAt')}: {phase.startedAt}</p> : null}
                  {phase.finishedAt ? <p>{t('taskRunDetail.finishedAt')}: {phase.finishedAt}</p> : null}
                  {phase.error ? <p className="break-all text-destructive">{phase.error}</p> : null}
                </div>
              </div>
            ))}
          </div>
        </div>
      ) : null}

      <div>
        <div className="mb-2 flex items-center justify-between gap-2">
          <h4 className="text-sm font-medium">{t('taskRunDetail.executionLogs')}</h4>
          <Button asChild variant="ghost" size="sm" className="h-7 px-2 text-xs">
            {inRouter ? (
              <Link to={fullLogsHref}>
                <ExternalLink className="size-3.5" aria-hidden="true" />
                {fullLogsLabel}
              </Link>
            ) : (
              <a href={fullLogsHref}>
                <ExternalLink className="size-3.5" aria-hidden="true" />
                {fullLogsLabel}
              </a>
            )}
          </Button>
        </div>
        {logsLoading ? (
          <LoadingState title={t('taskRunDetail.loadingLogs')} description={t('taskRunDetail.loadingLogsDesc')} rows={3} />
        ) : logsError ? (
          <InlineAlert tone="critical" title={t('tasks.fetchLogsFailed')}>
            <p>{logsError}</p>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="mt-2"
              onClick={() => {
                setLogsLoading(true);
                setLogsError(null);
                setLogsRetryNonce((n) => n + 1);
              }}
            >
              {t('common.retry')}
            </Button>
          </InlineAlert>
        ) : logs.length === 0 ? (
          <EmptyState icon={FileText} title={t('taskRunDetail.noLogs')} />
        ) : (
          <div className="max-h-80 overflow-y-auto rounded-lg border border-border/60 bg-card/30 p-3 thin-scrollbar">
            {logs.map((log) => (
              <div key={log.id} className="flex gap-2 py-0.5 text-xs font-mono">
                <span className="shrink-0 text-muted-foreground">{log.timestamp}</span>
                <span className={logLevelClass(log.level)}>{log.message}</span>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
