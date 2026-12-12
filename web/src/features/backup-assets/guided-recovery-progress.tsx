import { Check, CircleDashed, HelpCircle, Info, Loader2, X } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/confirm-dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { formatTimeOnly } from "@/lib/date-utils";
import { cn, formatBytes, getLocale } from "@/lib/utils";

import {
  guidedCancelable,
  guidedDurationParts,
  guidedFailureKey,
  guidedProgressView,
  guidedServerNow,
  guidedTiming,
  type GuidedProgressSummary,
  type GuidedRecoveryRoute,
  type GuidedStepStatus,
} from "./guided-recovery-model";
import { useGuidedRecoveryProgress } from "./use-guided-recovery-progress";
import { useRecoveryTargetOptions } from "./use-recovery-target-options";

export interface GuidedRecoveryProgressProps {
  planId: string;
  /**
   * Null reattaches an uncertain Start: a read-only guided-job lookup by plan, repeated only when the user
   * asks. Never resends Start.
   */
  jobId: string | null;
  /** Called once with `{ planId, jobId }` when a plan-only route resolves to its job. */
  onRouteChange?: (route: GuidedRecoveryRoute) => void;
  pollIntervalMs?: number;
}

const SUMMARY_TONE: Record<GuidedProgressSummary, "info" | "success" | "warning" | "destructive"> = {
  preparing: "info",
  receiving: "info",
  verifying: "info",
  publishing: "info",
  published: "success",
  starting: "info",
  checking: "info",
  running: "success",
  canceling: "warning",
  canceled: "warning",
  failed: "destructive",
  unknown: "warning",
};

const P = "backupAssets.guided.progress";

/** `still`: the view is the last successful read, so an active step is not animated as if seen live. */
function StepIcon({ status, still }: { status: GuidedStepStatus; still: boolean }) {
  const base = "size-4 shrink-0";
  if (status === "done") return <Check aria-hidden className={cn(base, "text-success")} />;
  if (status === "failed") return <X aria-hidden className={cn(base, "text-destructive")} />;
  if (status === "unknown") return <HelpCircle aria-hidden className={cn(base, "text-warning")} />;
  if (status === "active") {
    return <Loader2 aria-hidden className={cn(base, "text-info", !still && "animate-spin motion-reduce:animate-none")} />;
  }
  return <CircleDashed aria-hidden className={cn(base, "text-muted-foreground")} />;
}

function formatDuration(t: TFunction, ms: number): string {
  const { hours, minutes, seconds } = guidedDurationParts(ms);
  if (hours > 0) return t(`${P}.live.duration.hours`, { hours, minutes });
  if (minutes > 0) return t(`${P}.live.duration.minutes`, { minutes, seconds });
  return t(`${P}.live.duration.seconds`, { seconds });
}

/**
 * Browser clock for elapsed and remaining time; ticks only while a running job has a progress observation.
 * Callers floor it at the last read time, so a value from before activation is never used as current.
 */
function useTick(active: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    const timer = setInterval(() => setNow(Date.now()), 1_000);
    return () => clearInterval(timer);
  }, [active]);
  return now;
}

/**
 * Read-only progress of one guided restore: the exact job for preparing/receiving/verifying, then the
 * persisted delivery for publication and, only when a start was requested, the app start and readiness.
 * The optional live observation adds stage, item, rate and time detail; it never replaces those outcomes.
 */
export function GuidedRecoveryProgress({
  planId,
  jobId,
  onRouteChange,
  pollIntervalMs,
}: GuidedRecoveryProgressProps) {
  const { t } = useTranslation();
  const headingId = useId();
  const liveId = useId();
  const [confirmingCancel, setConfirmingCancel] = useState(false);
  const { state, enabled, retry, cancel } = useGuidedRecoveryProgress(planId, jobId, onRouteChange, pollIntervalMs);
  const { job, delivery } = state;
  const targets = useRecoveryTargetOptions(job?.targetNodeId ?? null);
  const view = job !== null && delivery !== null ? guidedProgressView(job, delivery) : null;
  const progress = delivery?.progress ?? null;
  const tick = useTick(progress !== null && view !== null && !view.terminal);

  if (!enabled) {
    return <InlineAlert tone="warning">{t(`${P}.unavailable`)}</InlineAlert>;
  }
  if (state.noJobYet) {
    // No job found yet is not proof that Start had no effect, so offer only another read.
    return (
      <InlineAlert tone="warning">
        <span className="block">{t("backupAssets.guided.unknown.noJobYet")}</span>
        <Button type="button" size="sm" variant="outline" className="mt-2" onClick={retry}>
          {t("backupAssets.guided.unknown.check")}
        </Button>
      </InlineAlert>
    );
  }

  const errorAlert = state.error === null ? null : (
    <InlineAlert tone={state.stopped ? "critical" : "warning"}>
      <span className="block">
        {state.error === "unavailable" && state.observedAt !== null
          // Reads from this browser failed; that says nothing about the target node or the job on the server.
          ? t(`${P}.stale`, { time: formatTimeOnly(new Date(state.observedAt).toISOString()) })
          : t(`${P}.error.${state.error}`)}
      </span>
      {state.stopped ? (
        <Button type="button" size="sm" variant="outline" className="mt-2" onClick={retry}>
          {t("common.retry")}
        </Button>
      ) : null}
    </InlineAlert>
  );

  if (job === null || delivery === null || view === null) {
    return errorAlert ?? (
      <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
        <Loader2 aria-hidden className="size-4 shrink-0 animate-spin motion-reduce:animate-none" />
        {t(state.jobId === null ? `${P}.resolving` : `${P}.loading`)}
      </p>
    );
  }

  const nodeName = targets.nodes.status === "ready"
    ? targets.nodes.items.find((node) => node.id === job.targetNodeId)?.name ?? null
    : null;
  // A restore planned by path has no registered root to name; its full path already says where.
  const rootLabel = delivery.absoluteDestination === null && targets.roots.status === "ready"
    ? targets.roots.items.find((root) => root.rootId === job.targetRootId)?.label ?? null
    : null;
  const folderPath = delivery.absoluteDestination ?? delivery.destination;
  const folderPrefix = [nodeName, rootLabel].filter((part) => part !== null).join(" · ");
  const { completedItems, totalItems, bytesWritten } = job.progress;
  const failureKey = view.summary === "failed" || view.summary === "unknown"
    ? delivery.phase === "failed" || delivery.phase === "unknown"
      ? guidedFailureKey(delivery.failureCode)
      : job.failureCategory !== null
        ? `backupAssets.recovery.job.failure.${job.failureCategory}`
        : `${P}.failure.generic`
    : null;

  const stopped = view.summary === "failed" || view.summary === "unknown" || view.summary === "canceled";
  // Only a fresh read of a job the worker is running describes what happens now; otherwise the observation
  // is the last one recorded (a stale page, a queued takeover, a pending cancel) and is labelled as such.
  const fresh = state.error === null;
  const current = fresh && !view.terminal && (job.outcome === "running" || job.outcome === "verifying");
  const now = guidedServerNow(
    Math.max(tick, state.observedAt ?? 0), state.observedAt,
    progress === null ? null : Math.max(progress.updatedAt, Date.parse(job.updatedAt)),
  );
  const timing = progress === null ? null : guidedTiming(progress, now, view.terminal);
  const clock = (epoch: number) => formatTimeOnly(new Date(epoch).toISOString());
  const uploading = current && progress?.stage === "uploading";
  const cancelable = guidedCancelable(job, delivery, view);
  const number = new Intl.NumberFormat(getLocale());
  const issue = progress?.networkIssue ?? null;
  // A slow link only matters while the restore can still progress; after it stops, only a drop or timeout
  // remains useful evidence, worded in the past.
  const shownIssue = issue === "slow_connection" && (view.terminal || view.summary === "canceling") ? null : issue;
  // Item positions describe per-item work; delivery and app stages act on the whole folder.
  const itemStage = progress !== null && (progress.stage === "preparing" || progress.stage === "uploading" ||
    progress.stage === "verifying");
  const sending = state.cancel === "sending";

  return (
    <section aria-labelledby={headingId} className="grid min-w-0 gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id={headingId} className="text-sm font-semibold">{t(`${P}.title`)}</h3>
        <Badge tone={SUMMARY_TONE[view.summary]}>{t(`${P}.badge.${view.summary}`)}</Badge>
      </div>
      <p role="status" className="break-words text-sm">
        {!fresh && !view.terminal && state.observedAt !== null
          // Without a fresh read the page can only say what was true when it last read.
          ? t(`${P}.summaryAsOf`, { time: clock(state.observedAt), summary: t(`${P}.summary.${view.summary}`) })
          : t(`${P}.summary.${view.summary}`)}
      </p>

      <dl className="grid min-w-0 gap-x-4 gap-y-2 text-xs sm:grid-cols-[auto_1fr]">
        <dt className="text-muted-foreground">{t(`${P}.folder`)}</dt>
        <dd className="min-w-0 font-mono [overflow-wrap:anywhere]">
          {folderPrefix}
          {folderPrefix !== "" ? (delivery.absoluteDestination === null ? " / " : " · ") : null}
          {/* Break after each path separator first; overflow-wrap still splits a segment too long for a line. */}
          {folderPath.split("/").flatMap((segment, index) => (
            index === 0 ? [segment] : ["/", <wbr key={index} />, segment]
          ))}
        </dd>
        <dt className="text-muted-foreground">{t(`${P}.files`)}</dt>
        <dd>{t(view.filesPublished ? `${P}.filesPublished` : `${P}.filesPending`)}</dd>
        {view.appReadiness !== null ? (
          <>
            <dt className="text-muted-foreground">{t(`${P}.app`)}</dt>
            <dd>{t(`${P}.appReadiness.${view.appReadiness}`)}</dd>
          </>
        ) : null}
      </dl>

      <ol className="grid gap-2">
        {view.steps.map(({ key, status }) => (
          <li key={key} className="grid min-w-0 grid-cols-[auto_1fr] items-start gap-x-2 gap-y-1">
            <span className="mt-0.5"><StepIcon status={status} still={!fresh} /></span>
            <span className={cn("min-w-0 text-sm", status === "pending" && "text-muted-foreground")}>
              {t(`${P}.step.${key}`)}
              <span className="sr-only">{` — ${t(`${P}.stepStatus.${status}`)}`}</span>
            </span>
            {key === "receive" && (status === "active" || status === "done") ? (
              <span className="col-start-2 grid gap-1 text-xs text-muted-foreground">
                <span className="font-mono tabular-nums">
                  {t("backupAssets.recovery.job.itemsProcessed", { completed: completedItems, total: totalItems })}
                </span>
                <span className="font-mono tabular-nums">
                  {t(`${P}.bytes`, { written: formatBytes(bytesWritten), total: formatBytes(job.estimatedBytes) })}
                </span>
                {status === "active" && job.estimatedBytes > 0 ? (
                  <span
                    role="progressbar"
                    aria-label={t(`${P}.step.receive`)}
                    aria-valuemin={0}
                    aria-valuemax={job.estimatedBytes}
                    aria-valuenow={bytesWritten}
                    aria-valuetext={formatBytes(bytesWritten)}
                    className="block h-1.5 overflow-hidden rounded-full bg-muted"
                  >
                    <span
                      aria-hidden
                      className="block h-full bg-info"
                      style={{ width: `${(bytesWritten / job.estimatedBytes) * 100}%` }}
                    />
                  </span>
                ) : null}
              </span>
            ) : null}
          </li>
        ))}
      </ol>

      {progress !== null && timing !== null ? (
        <section
          aria-labelledby={liveId}
          className="grid min-w-0 gap-3 rounded-lg border border-border bg-muted/30 p-3"
        >
          <div className="grid gap-0.5">
            <h4 id={liveId} className="text-xs font-semibold">{t(`${P}.live.title`)}</h4>
            <p className="text-xs text-muted-foreground">{t(`${P}.live.note`)}</p>
          </div>
          <dl className="grid min-w-0 gap-x-4 gap-y-1 text-xs sm:grid-cols-[auto_minmax(0,1fr)] sm:gap-y-1.5">
            <dt className="text-muted-foreground">
              {t(stopped ? `${P}.live.stoppedDuring` : current ? `${P}.live.stage` : `${P}.live.lastStage`)}
            </dt>
            <dd className="min-w-0 break-words">
              {t(`${P}.live.stages.${progress.stage}`)}
              {itemStage && progress.itemIndex !== null ? (
                <span className="tabular-nums">
                  {` · ${progress.itemIndex <= totalItems
                    ? t(`${P}.live.itemOf`, { index: number.format(progress.itemIndex), total: number.format(totalItems) })
                    : t(`${P}.live.item`, { index: number.format(progress.itemIndex) })}`}
                </span>
              ) : null}
            </dd>
            {progress.transferredBytes !== null || progress.itemBytes !== null ? (
              <>
                <dt className="text-muted-foreground">{t(uploading ? `${P}.live.currentItem` : `${P}.live.lastItem`)}</dt>
                <dd className="grid min-w-0 gap-1">
                  <span className="font-mono tabular-nums">
                    {progress.transferredBytes !== null && progress.itemBytes !== null
                      ? t(`${P}.live.uploaded`, {
                        transferred: formatBytes(progress.transferredBytes), size: formatBytes(progress.itemBytes),
                      })
                      : progress.transferredBytes !== null
                        ? t(`${P}.live.uploadedOnly`, { transferred: formatBytes(progress.transferredBytes) })
                        : t(`${P}.live.sizeOnly`, { size: formatBytes(progress.itemBytes ?? 0) })}
                  </span>
                  {uploading && progress.itemBytes !== null && progress.itemBytes > 0 &&
                    progress.transferredBytes !== null ? (
                      <span
                        role="progressbar"
                        aria-label={t(`${P}.live.currentItem`)}
                        aria-valuemin={0}
                        aria-valuemax={progress.itemBytes}
                        aria-valuenow={progress.transferredBytes}
                        aria-valuetext={formatBytes(progress.transferredBytes)}
                        className="block h-1 max-w-xs overflow-hidden rounded-full bg-muted"
                      >
                        <span
                          aria-hidden
                          className="block h-full bg-info/70"
                          style={{ width: `${(progress.transferredBytes / progress.itemBytes) * 100}%` }}
                        />
                      </span>
                    ) : null}
                </dd>
              </>
            ) : null}
            {progress.bytesPerSecond !== null ? (
              <>
                <dt className="text-muted-foreground">{t(uploading ? `${P}.live.rate` : `${P}.live.lastRate`)}</dt>
                <dd className="font-mono tabular-nums">
                  {t(`${P}.live.rateValue`, { rate: formatBytes(progress.bytesPerSecond) })}
                </dd>
              </>
            ) : null}
            {progress.sshConnectMs !== null ? (
              <>
                <dt className="text-muted-foreground">{t(`${P}.live.ssh`)}</dt>
                <dd className="min-w-0">
                  <span className="font-mono tabular-nums">
                    {t(`${P}.live.sshValue`, { ms: number.format(progress.sshConnectMs) })}
                  </span>
                  <span className="block text-muted-foreground">{t(`${P}.live.sshHint`)}</span>
                </dd>
              </>
            ) : null}
            <dt className="text-muted-foreground">{t(`${P}.live.elapsed`)}</dt>
            <dd className="font-mono tabular-nums">{formatDuration(t, timing.elapsedMs)}</dd>
            <dt className="text-muted-foreground">{t(`${P}.live.timeLimit`)}</dt>
            <dd className="min-w-0 break-words">
              {view.terminal
                ? t(`${P}.live.limitAt`, { time: clock(progress.deadlineAt) })
                : timing.deadlinePassed
                  ? t(`${P}.live.limitReached`, { time: clock(progress.deadlineAt) })
                  : t(`${P}.live.limitLeft`, {
                    time: clock(progress.deadlineAt), left: formatDuration(t, timing.remainingMs),
                  })}
            </dd>
            <dt className="text-muted-foreground">{t(`${P}.live.lastUpdate`)}</dt>
            <dd className="font-mono tabular-nums">{clock(progress.updatedAt)}</dd>
          </dl>
        </section>
      ) : null}

      {progress !== null && shownIssue !== null ? (
        <InlineAlert
          tone={shownIssue === "slow_connection" || view.terminal ? "info" : "warning"}
          live={view.terminal ? false : undefined}
        >
          {t(view.terminal ? `${P}.networkStopped.${shownIssue}` : `${P}.network.${shownIssue}`, {
            time: clock(progress.updatedAt),
          })}
        </InlineAlert>
      ) : current && timing !== null && timing.quietSince !== null ? (
        <InlineAlert tone="info">{t(`${P}.quiet`, { time: clock(timing.quietSince) })}</InlineAlert>
      ) : null}

      {failureKey !== null ? (
        <InlineAlert tone={view.summary === "failed" ? "critical" : "warning"}>
          <span className="block">{t(failureKey)}</span>
          {view.filesPublished ? (
            <span className="mt-1 block">{t(`${P}.filesKept`)}</span>
          ) : null}
        </InlineAlert>
      ) : null}
      {errorAlert}

      {state.cancel !== "idle" && state.cancel !== "sending" ? (
        <InlineAlert tone={state.cancel === "conflict" ? "info" : "warning"}>
          {t(`${P}.cancel.${state.cancel}`)}
        </InlineAlert>
      ) : null}

      {!view.terminal ? (
        <div className="flex flex-col gap-3 border-t border-border pt-3 sm:flex-row sm:items-start sm:justify-between">
          <p className="flex min-w-0 items-start gap-2 text-xs text-muted-foreground">
            <Info aria-hidden className="mt-px size-4 shrink-0" />
            <span className="min-w-0 break-words">
              {progress !== null
                ? t(`${P}.background.limit`, { time: clock(progress.deadlineAt) })
                : t(`${P}.background.plain`)}
            </span>
          </p>
          {cancelable || sending ? (
            // As the dialog's trigger this button gets focus back on close. While sending it stays focusable
            // (aria-disabled, not disabled), so a keyboard user keeps their place if the request fails.
            <AlertDialog open={confirmingCancel} onOpenChange={(open) => setConfirmingCancel(open && !sending)}>
              <AlertDialogTrigger asChild>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className={cn("touch-target min-h-11 shrink-0 self-start lg:min-h-8", sending && "cursor-not-allowed opacity-50")}
                  aria-disabled={sending}
                >
                  {sending ? <Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" /> : null}
                  {t(sending ? `${P}.cancel.sending` : `${P}.cancel.action`)}
                </Button>
              </AlertDialogTrigger>
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>{t(`${P}.cancel.confirmTitle`)}</AlertDialogTitle>
                  <AlertDialogDescription>{t(`${P}.cancel.confirmBody`)}</AlertDialogDescription>
                </AlertDialogHeader>
                <AlertDialogFooter>
                  <AlertDialogCancel>{t(`${P}.cancel.keep`)}</AlertDialogCancel>
                  <AlertDialogAction onClick={() => void cancel()}>{t(`${P}.cancel.confirm`)}</AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}
