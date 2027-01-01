import { useState } from "react";
import { Download, ShieldCheck, Trash2 } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Pagination } from "@/components/ui/pagination";
import {
  currentRecoveryJobOutcome,
  type RecoveryJob,
  type RecoveryJobItem,
  type RecoveryPage,
  type RecoveryResultPage,
} from "@/lib/api/backup-recovery-api";
import { formatTime } from "@/lib/date-utils";
import { cn, formatBytes } from "@/lib/utils";

import { WorkspaceCleanupNotice } from "./workspace-cleanup-notice";

export interface RecoveryJobPanelProps {
  job: RecoveryJob;
  itemPage: RecoveryPage<RecoveryJobItem> | null;
  resultPage: RecoveryResultPage | null;
  onLoadItems: (page: number, pageSize: number) => void;
  onLoadResults: (page: number, pageSize: number) => void;
  onDownloadResult: (resultId: string) => void;
  onRetainResults: (deadline: string) => void;
  onCleanupResults: () => void;
}

const PAGE_SIZE = 25;

function toLocalDateTimeInput(utc: string): string {
  const date = new Date(utc);
  return new Date(date.getTime() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
}

function badgeTone(outcome: RecoveryJob["outcome"]): "info" | "success" | "warning" | "destructive" {
  if (outcome === "succeeded") return "success";
  if (outcome === "degraded" || outcome === "needs_attention" || outcome === "cancel_requested") return "warning";
  if (outcome === "failed" || outcome === "canceled") return "destructive";
  return "info";
}

/** Visual-only segments: each width is a persisted item count over the persisted total, never a derived estimate. */
const PROGRESS_SEGMENTS = [
  { key: "succeeded", fill: "bg-success" },
  { key: "skipped", fill: "bg-muted-foreground opacity-50" },
  { key: "failed", fill: "bg-destructive" },
] as const;

function ProgressSummary({ job }: { job: RecoveryJob }) {
  const { t } = useTranslation();
  const { totalItems, succeededItems, skippedItems, failedItems, bytesWritten } = job.progress;
  const completed = Math.min(totalItems, job.progress.completedItems);
  const counts = { succeeded: succeededItems, skipped: skippedItems, failed: failedItems };
  const processed = t("backupAssets.recovery.job.itemsProcessed", { completed, total: totalItems });

  return (
    <div data-testid="recovery-job-progress" className="space-y-3 rounded-lg border border-border p-3">
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
        {/* Not a heading: the wizard's phase heading already names this step. */}
        <span id="recovery-job-progress-label" className="text-xs font-semibold">{t("backupAssets.recovery.job.progress")}</span>
        <span className="font-mono text-xs tabular-nums text-foreground">{processed}</span>
      </div>
      <div
        role="progressbar"
        aria-labelledby="recovery-job-progress-label"
        aria-valuemin={0}
        aria-valuemax={totalItems}
        aria-valuenow={completed}
        aria-valuetext={processed}
        className="flex h-2 overflow-hidden rounded-full bg-muted"
      >
        {PROGRESS_SEGMENTS.map(({ key, fill }) => (
          counts[key] > 0 && totalItems > 0 ? (
            <span
              key={key}
              aria-hidden
              className={cn("block h-full", fill)}
              style={{ width: `${(Math.min(counts[key], totalItems) / totalItems) * 100}%` }}
            />
          ) : null
        ))}
      </div>
      <dl className="grid grid-cols-2 gap-x-4 gap-y-2 text-xs sm:grid-cols-3">
        {PROGRESS_SEGMENTS.map(({ key, fill }) => (
          <div key={key} className="min-w-0">
            <dt className="flex items-center gap-1.5 text-muted-foreground">
              <span aria-hidden className={cn("size-2 shrink-0 rounded-full", fill)} />
              {t(`backupAssets.recovery.job.itemOutcome.${key}`)}
            </dt>
            <dd className="mt-0.5 font-mono tabular-nums">{counts[key]}</dd>
          </div>
        ))}
        <div className="min-w-0">
          <dt className="flex items-center gap-1.5 text-muted-foreground">
            <span aria-hidden className="size-2 shrink-0 rounded-full border border-border bg-muted" />
            {t("backupAssets.recovery.job.itemOutcome.pending")}
          </dt>
          <dd className="mt-0.5 font-mono tabular-nums">{totalItems - completed}</dd>
        </div>
        <div className="min-w-0">
          <dt className="text-muted-foreground">{t("backupAssets.recovery.job.bytesWritten")}</dt>
          <dd className="mt-0.5 font-mono tabular-nums">{formatBytes(job.progress.transferConfirmedBytes ?? bytesWritten)}</dd>
        </div>
        <div className="min-w-0">
          <dt className="text-muted-foreground">{t(job.progress.transferTotalBytes == null ? "backupAssets.recovery.impact.estimatedBytes" : "backupAssets.recovery.job.transferTotal")}</dt>
          <dd className="mt-0.5 font-mono tabular-nums">{formatBytes(job.progress.transferTotalBytes ?? job.estimatedBytes)}</dd>
        </div>
      </dl>
    </div>
  );
}

export function RecoveryJobPanel({
  job,
  itemPage,
  resultPage,
  onLoadItems,
  onLoadResults,
  onDownloadResult,
  onRetainResults,
  onCleanupResults,
}: RecoveryJobPanelProps) {
  const { t } = useTranslation();
  const resultSet = job.resultSet;
  const completeReadyResults = job.targetMode === "isolated" &&
    (job.outcome === "succeeded" || job.outcome === "degraded") &&
    job.failureCategory === null && job.progress.completedItems === job.progress.totalItems &&
    job.progress.failedItems === 0 && resultSet?.lifecycle === "ready";
  // Before a result set exists, the isolated workspace's own plaintext deadline is the only expiry to show.
  const workspaceDeadline = resultSet === null ? job.plaintextDeadline : null;
  // The badge follows the latest readiness check; result and cleanup eligibility stay on the recorded outcome.
  const outcome = currentRecoveryJobOutcome(job);

  return (
    <section aria-labelledby="recovery-job-title" className="space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <h3 id="recovery-job-title" className="text-sm font-semibold">{t("backupAssets.recovery.job.title")}</h3>
          <p className="mt-1 break-all font-mono text-[11px] text-muted-foreground">{job.id}</p>
        </div>
        <Badge tone={badgeTone(outcome)} data-testid="recovery-job-outcome">
          {t(`backupAssets.recovery.job.outcome.${outcome}`)}
        </Badge>
      </div>

      <dl className="grid gap-x-4 gap-y-2 text-xs sm:grid-cols-[repeat(auto-fit,minmax(10rem,1fr))]">
        <div className="min-w-0">
          <dt className="text-muted-foreground">{t("backupAssets.recovery.target.mode")}</dt>
          <dd className="mt-0.5">
            {t(job.targetMode === "isolated" ? "backupAssets.recovery.target.isolated" : "backupAssets.recovery.target.inPlace")}
          </dd>
        </div>
        <div className="min-w-0">
          <dt className="text-muted-foreground">{t("backupAssets.recovery.job.updatedAt")}</dt>
          <dd className="mt-0.5">
            <time dateTime={job.updatedAt} className="font-mono tabular-nums">
              {formatTime(job.updatedAt)}
            </time>
          </dd>
        </div>
        {workspaceDeadline !== null ? (
          <div className="min-w-0" data-testid="recovery-job-deadline">
            <dt className="text-muted-foreground">{t("backupAssets.recovery.results.plaintextDeadline")}</dt>
            <dd className="mt-0.5">
              <time dateTime={workspaceDeadline} className="font-mono tabular-nums">
                {formatTime(workspaceDeadline)}
              </time>
            </dd>
          </div>
        ) : null}
      </dl>

      <ProgressSummary job={job} />

      {job.guidedReadiness !== null ? (
        <div className="space-y-1 rounded-lg border border-border bg-muted/30 p-3 text-xs" data-testid="recovery-job-readiness">
          <p className="font-medium text-foreground">
            {t("backupAssets.guided.progress.recheck.last", {
              status: t(`backupAssets.guided.progress.recheck.status.${job.guidedReadiness.status}`),
              time: formatTime(new Date(job.guidedReadiness.checkedAt).toISOString()),
            })}
          </p>
          {job.failureCategory !== null ? (
            <p className="text-muted-foreground">
              {t("backupAssets.recovery.job.historicalOutcome", {
                outcome: t(`backupAssets.recovery.job.outcome.${job.outcome}`),
              })}
            </p>
          ) : null}
          {job.guidedReadiness.status === "ready" ? (
            <p className="text-muted-foreground">
              {t("backupAssets.recovery.job.businessUnverified")}
            </p>
          ) : null}
        </div>
      ) : null}

      {job.failureCategory !== null && job.guidedReadiness?.status !== "ready" ? (
        <InlineAlert tone="warning" live={false} title={t("backupAssets.recovery.job.attention")}>
          {t(`backupAssets.recovery.job.failure.${job.failureCategory}`)}
        </InlineAlert>
      ) : null}

      <WorkspaceCleanupNotice cleanup={job.workspaceCleanup} />

      <section aria-labelledby="recovery-job-items-title" className="space-y-2">
        <div className="flex items-center justify-between gap-2">
          <h4 id="recovery-job-items-title" className="text-xs font-semibold">{t("backupAssets.recovery.job.items")}</h4>
          {itemPage === null ? (
            <Button type="button" size="sm" variant="outline" onClick={() => onLoadItems(1, PAGE_SIZE)}>
              {t("backupAssets.recovery.job.loadItems")}
            </Button>
          ) : null}
        </div>
        {itemPage !== null ? (
          <div data-testid="recovery-item-page" className="space-y-2">
            <ul
              // The bounded scroll viewport must accept keyboard focus so arrow/page scrolling does not require a pointer.
              // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
              tabIndex={0}
              aria-label={t("backupAssets.recovery.job.items")}
              className="max-h-64 divide-y divide-border overflow-y-auto rounded-md border border-border focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
            >
              {itemPage.items.map((item) => (
                <li key={item.id} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-3 px-3 py-2 text-xs">
                  <span className="min-w-0 [overflow-wrap:anywhere]">
                    <span className="mr-2 font-mono text-muted-foreground">{item.ordinal + 1}</span>
                    <span className="block">{t(`backupAssets.recovery.job.operation.${item.operation}`)}</span>
                    {item.placement ? <span className="block">{t(`backupAssets.recovery.job.placement.${item.placement}`)}</span> : null}
                    <span className="block text-[11px] text-muted-foreground">
                      {t(`backupAssets.recovery.job.itemOutcome.${item.outcome}`)}
                      {item.failureCategory ? ` · ${t(`backupAssets.recovery.job.failure.${item.failureCategory}`)}` : ""}
                    </span>
                  </span>
                  <span className="font-mono tabular-nums text-muted-foreground">
                    {item.placement === "both" && item.bytesWritten > 0 ? "2 × " : null}{formatBytes(item.bytesWritten)}
                  </span>
                </li>
              ))}
            </ul>
            <Pagination
              page={itemPage.page}
              pageSize={itemPage.pageSize}
              total={itemPage.total}
              onPageChange={(page) => onLoadItems(page, itemPage.pageSize)}
            />
          </div>
        ) : null}
      </section>

      {resultSet !== null ? (
        <section aria-labelledby="recovery-results-title" className="space-y-3 rounded-lg border border-border bg-muted/30 p-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h4 id="recovery-results-title" className="text-xs font-semibold">{t("backupAssets.recovery.results.title")}</h4>
              <p className="mt-1 text-[11px] text-muted-foreground">{t("backupAssets.recovery.results.separateLifecycle")}</p>
            </div>
            <Badge
              tone={resultSet.lifecycle === "ready" ? "success" : resultSet.lifecycle === "cleanup_failed" ? "destructive" : "info"}
              data-testid="recovery-result-lifecycle"
            >
              {t(`backupAssets.recovery.results.lifecycle.${resultSet.lifecycle}`)}
            </Badge>
          </div>

          <div data-testid="recovery-result-deadline" className="space-y-0.5 text-xs text-muted-foreground">
            <p>
              {t("backupAssets.recovery.results.plaintextDeadline")}{" "}
              <time dateTime={resultSet.plaintextDeadline} className="font-mono tabular-nums text-foreground">
                {formatTime(resultSet.plaintextDeadline)}
              </time>
            </p>
            {resultSet.lifecycle === "ready" ? <p>{t("backupAssets.recovery.results.temporaryNote")}</p> : null}
          </div>

          {completeReadyResults ? (
            <ReadyRecoveryResults
              key={JSON.stringify([resultSet.id, resultSet.plaintextDeadline])}
              plaintextDeadline={resultSet.plaintextDeadline}
              resultPage={resultPage}
              onLoadResults={onLoadResults}
              onDownloadResult={onDownloadResult}
              onRetainResults={onRetainResults}
            />
          ) : null}

          {(resultSet.lifecycle === "ready" || resultSet.lifecycle === "cleanup_failed") ? (
            <Button type="button" size="sm" variant="destructive" onClick={onCleanupResults}>
              <Trash2 className="size-4" aria-hidden />
              {t("backupAssets.recovery.results.cleanup")}
            </Button>
          ) : null}
        </section>
      ) : null}
    </section>
  );
}

function ReadyRecoveryResults({
  plaintextDeadline,
  resultPage,
  onLoadResults,
  onDownloadResult,
  onRetainResults,
}: Pick<
  RecoveryJobPanelProps,
  "resultPage" | "onLoadResults" | "onDownloadResult" | "onRetainResults"
> & { plaintextDeadline: string }) {
  const { t } = useTranslation();
  const [retainUntil, setRetainUntil] = useState(toLocalDateTimeInput(plaintextDeadline));

  return (
    <>
      {resultPage === null ? (
        <Button type="button" size="sm" variant="outline" onClick={() => onLoadResults(1, PAGE_SIZE)}>
          {t("backupAssets.recovery.results.load")}
        </Button>
      ) : (
        <div data-testid="recovery-result-page" className="space-y-2">
          <ul className="max-h-64 divide-y divide-border overflow-y-auto rounded-md border border-border">
            {resultPage.items.map((item) => (
              <li key={item.id} className="flex items-center gap-3 px-3 py-2 text-xs">
                <ShieldCheck className="size-4 shrink-0 text-success" aria-hidden />
                <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                  <span className="block">{t(`backupAssets.recovery.results.kind.${item.kind}`)}</span>
                  <span className="font-mono text-[11px] text-muted-foreground">{formatBytes(item.size)}</span>
                </span>
                <Button type="button" size="sm" variant="ghost" onClick={() => onDownloadResult(item.id)}>
                  <Download className="size-4" aria-hidden />
                  {t("backupAssets.recovery.results.download")}
                </Button>
              </li>
            ))}
          </ul>
          <Pagination
            page={resultPage.page}
            pageSize={resultPage.pageSize}
            total={resultPage.total}
            onPageChange={(page) => onLoadResults(page, resultPage.pageSize)}
          />
        </div>
      )}

      <div className="flex flex-wrap items-end gap-2">
        <label className="grid min-w-0 flex-1 basis-48 gap-1 text-xs font-medium">
          {t("backupAssets.recovery.results.retainUntil")}
          <input
            type="datetime-local"
            value={retainUntil}
            onChange={(event) => setRetainUntil(event.target.value)}
            className="h-9 w-full min-w-0 rounded-md border border-input bg-background px-2 text-sm"
          />
        </label>
        <Button
          type="button"
          size="sm"
          variant="outline"
          className="self-end"
          disabled={retainUntil === ""}
          onClick={() => onRetainResults(new Date(retainUntil).toISOString())}
        >
          {t("backupAssets.recovery.results.retain")}
        </Button>
      </div>
    </>
  );
}
