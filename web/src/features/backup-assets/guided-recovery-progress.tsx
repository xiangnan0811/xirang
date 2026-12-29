import { Check, CircleDashed, CircleDot, HelpCircle, Link2, Loader2, X } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";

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
import { toast } from "@/components/ui/toast-sonner";
import type { GuidedCheckResult } from "@/lib/api/guided-recovery-api";
import { cn, formatBytes, getLocale } from "@/lib/utils";

import { defaultBackupAssetsRouteState, serializeBackupAssetsRoute } from "./backup-assets-route-state";
import {
  GUIDED_DL,
  GuidedAccessRows,
  GuidedDetails,
  GuidedElapsedRow,
  GuidedManagementSection,
  GuidedRecheck,
} from "./guided-recovery-detail";
import {
  formatGuidedInstant,
  guidedAppReady,
  guidedAppStartConfirmed,
  guidedCancelable,
  guidedCurrentReadiness,
  guidedFailureKey,
  guidedFilesProgress,
  guidedProgressView,
  guidedRecheckable,
  guidedServerNow,
  guidedStageOperation,
  guidedStageSince,
  guidedTiming,
  type GuidedProgressSummary,
  type GuidedRecoveryRoute,
  type GuidedStepStatus,
} from "./guided-recovery-model";
import { guidedBytesFloorKey, useGuidedRecoveryProgress } from "./use-guided-recovery-progress";
import { WorkspaceCleanupNotice } from "./workspace-cleanup-notice";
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
  startedUnconfirmed: "warning",
  notReady: "warning",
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
  if (status === "partial") return <CircleDot aria-hidden className={cn(base, "text-info")} />;
  if (status === "failed") return <X aria-hidden className={cn(base, "text-destructive")} />;
  if (status === "unknown") return <HelpCircle aria-hidden className={cn(base, "text-warning")} />;
  if (status === "active") {
    return <Loader2 aria-hidden className={cn(base, "text-info", !still && "animate-spin motion-reduce:animate-none")} />;
  }
  return <CircleDashed aria-hidden className={cn(base, "text-muted-foreground")} />;
}

/**
 * Browser clock for elapsed and remaining time; ticks only while the restore is still running.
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
 * Detail of one guided restore. The first screen holds the status, where the files go, the files progress
 * with the item being worked on, the total time, the app and the actions; diagnostics, the execution record
 * and management commands stay closed. A later readiness check replaces the readiness outcome shown, while
 * the original result and its times stay in the execution record.
 */
export function GuidedRecoveryProgress({
  planId,
  jobId,
  onRouteChange,
  pollIntervalMs,
}: GuidedRecoveryProgressProps) {
  const { t } = useTranslation();
  const headingId = useId();
  const [confirmingCancel, setConfirmingCancel] = useState(false);
  const { state, enabled, retry, cancel, recheck } = useGuidedRecoveryProgress(
    planId, jobId, onRouteChange, pollIntervalMs,
  );
  const { job, delivery } = state;
  const targets = useRecoveryTargetOptions(job?.targetNodeId ?? null);
  const answered: GuidedCheckResult | null = state.recheck.status === "done" ? state.recheck.result : null;
  const view = job !== null && delivery !== null
    ? guidedProgressView(job, delivery, guidedCurrentReadiness(job, delivery, answered))
    : null;
  const progress = delivery?.progress ?? null;
  const tick = useTick(view !== null && !view.terminal);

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
          ? t(`${P}.stale`, { time: formatGuidedInstant(state.observedAt, state.observedAt) })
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

  const targetNode = targets.nodes.status === "ready"
    ? targets.nodes.items.find((node) => node.id === job.targetNodeId) ?? null
    : null;
  const nodeName = targetNode?.name ?? null;
  // A restore planned by path has no registered root to name; its full path already says where.
  const rootLabel = delivery.absoluteDestination === null && targets.roots.status === "ready"
    ? targets.roots.items.find((root) => root.rootId === job.targetRootId)?.label ?? null
    : null;
  const folderPath = delivery.absoluteDestination ?? delivery.destination;
  const folderPrefix = [nodeName, rootLabel].filter((part) => part !== null).join(" · ");
  const settled = delivery.phase === "failed" || delivery.phase === "unknown";
  // A later readiness check replaces the original readiness outcome; that outcome stays in the execution record.
  const failureKey = view.readiness !== null
    ? null
    : settled
      ? guidedFailureKey(delivery.failureCode)
      : view.summary === "failed"
        ? job.failureCategory !== null
          ? `backupAssets.recovery.job.failure.${job.failureCategory}`
          : `${P}.failure.generic`
        : null;

  // Only a fresh read of a job the worker is running describes what happens now; otherwise the observation
  // is the last one recorded (a stale page, a queued takeover, a pending cancel).
  const fresh = state.error === null;
  const running = !view.terminal && (job.outcome === "running" || job.outcome === "verifying");
  const current = fresh && running;
  const now = guidedServerNow(
    Math.max(tick, state.observedAt ?? 0), state.observedAt,
    Math.max(progress?.updatedAt ?? 0, progress?.heartbeatAt ?? 0, delivery.finishedAt ?? 0, Date.parse(job.updatedAt)),
  );
  // Acceptance starts the execution limit's clock; `started_at` is that instant, the job row's creation the fallback.
  // The total runs to the recorded finish; a later readiness check never extends it.
  const timing = guidedTiming({
    acceptedAt: progress?.startedAt ?? Date.parse(job.createdAt),
    progress,
    finishedAt: view.terminal ? delivery.finishedAt : null,
    now,
    terminal: view.terminal,
  });
  const clock = (epoch: number) => formatGuidedInstant(epoch, now);
  // While running, the live stage; once stopped, only a recorded stopping stage of an unresolved failure.
  const shownStage = view.terminal
    ? settled && view.readiness === null ? delivery.stoppedStage : null
    : progress?.stage ?? null;
  const operation = progress !== null && !view.terminal ? guidedStageOperation(progress) : null;
  const cancelable = guidedCancelable(job, delivery, view);
  const number = new Intl.NumberFormat(getLocale());
  const issue = progress?.networkIssue ?? null;
  // A slow link only matters while the restore can still progress; after it stops, only a drop or timeout
  // remains useful evidence, worded in the past, and a success needs no record of past connection trouble.
  const shownIssue = (issue === "slow_connection" && (view.terminal || view.summary === "canceling")) ||
    (view.terminal && SUMMARY_TONE[view.summary] === "success")
    ? null
    : issue;
  const sending = state.cancel === "sending";
  const recheckable = guidedRecheckable(delivery, view);

  // One source for the bar, its text and its accessible value; the floor keeps it from moving back across reads.
  const files = guidedFilesProgress(job, delivery);
  const floor = state.bytesFloor;
  const receiving = running && !view.filesPublished;
  const shownBytes = receiving && floor !== null &&
    floor.key === guidedBytesFloorKey(job.id, progress?.attemptId ?? null)
    ? Math.min(files.estimatedBytes, Math.max(files.bytes, floor.bytes))
    : files.bytes;
  const itemCounts = { completed: number.format(files.completedItems), items: number.format(files.totalItems) };
  // Without a byte estimate (only empty items) the count alone is shown, never "0 B / 0 B".
  const filesText = files.estimatedBytes > 0
    ? t(`${P}.transfer.value`, { done: formatBytes(shownBytes), total: formatBytes(files.estimatedBytes), ...itemCounts })
    : t(`${P}.transfer.items`, itemCounts);
  let currentText: string | null = null;
  if (current && files.item !== null) {
    const { stage, index, size, transferred } = files.item;
    const position = index <= files.totalItems
      ? `${number.format(index)}/${number.format(files.totalItems)}`
      : number.format(index);
    const amount = size === null || size === 0 || stage === "preparing"
      ? null
      : stage === "uploading" && transferred !== null ? `${formatBytes(transferred)} / ${formatBytes(size)}` : formatBytes(size);
    currentText = [t(`${P}.current.${stage}`, { position }), amount].filter((part) => part !== null).join(" · ");
  } else if (current && operation !== null && view.filesPublished) {
    currentText = t(`${P}.live.operations.${operation}`);
  }

  // Newest readiness check known here: persisted, this page's answer, or the current readiness.
  let latestCheck: GuidedCheckResult | null = delivery.lastCheck;
  for (const candidate of [answered, view.readiness]) {
    if (candidate !== null && (latestCheck === null || candidate.checkedAt > latestCheck.checkedAt)) latestCheck = candidate;
  }
  const original = view.readiness !== null ? guidedProgressView(job, delivery, null) : view;
  const finishedOutcome = settled && delivery.failureCode !== null
    ? t(guidedFailureKey(delivery.failureCode))
    : t(`${P}.badge.${original.summary}`);
  const appReady = guidedAppReady(delivery, view.readiness);

  const copyLink = async () => {
    const path = serializeBackupAssetsRoute({
      ...defaultBackupAssetsRouteState("recovery"), guided: true, planId, jobId: job.id,
    });
    try {
      await navigator.clipboard.writeText(new URL(path, window.location.origin).href);
      toast.success(t(`${P}.linkCopied`));
    } catch {
      toast.error(t(`${P}.linkCopyFailed`));
    }
  };

  const showRecheck = recheckable || latestCheck !== null || state.recheck.status !== "idle";
  const showCancel = !view.terminal && (cancelable || sending);

  return (
    <section aria-labelledby={headingId} className="grid min-w-0 gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <h3 id={headingId} className="text-sm font-semibold">{t(`${P}.title`)}</h3>
          <span role="status">
            <Badge tone={SUMMARY_TONE[view.summary]}>{t(`${P}.badge.${view.summary}`)}</Badge>
          </span>
        </div>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          className="touch-target min-h-11 lg:min-h-8"
          onClick={() => void copyLink()}
        >
          <Link2 aria-hidden className="size-4" />
          {t(`${P}.copyLink`)}
        </Button>
      </div>

      <WorkspaceCleanupNotice cleanup={job.workspaceCleanup} />

      {/* Beside the status so a phone reaches it without scrolling. */}
      {showRecheck ? (
        <GuidedRecheck
          available={recheckable}
          latest={latestCheck}
          recheck={state.recheck}
          onRecheck={() => void recheck()}
          now={now}
        />
      ) : null}

      {view.filesPublished && view.terminal ? (
        <InlineAlert tone="info" live={false}>
          <p>{t(`${P}.verifyBusiness`)}</p>
          <details className="mt-2">
            <summary className="cursor-pointer">{t(`${P}.takeoverTitle`)}</summary>
            <p>{t(`${P}.handover`)}</p>
            <p>{t(`${P}.accessHelp`)}</p>
          </details>
        </InlineAlert>
      ) : null}
      {failureKey !== null ? (
        <InlineAlert tone={view.summary === "failed" ? "critical" : "warning"}>
          <span className="block">{t(failureKey)}</span>
          {/* A started app already shows its files are there; otherwise say they are kept. */}
          {view.filesPublished && !guidedAppStartConfirmed(delivery) ? (
            <span className="mt-1 block">{t(`${P}.filesKept`)}</span>
          ) : null}
        </InlineAlert>
      ) : null}
      {errorAlert}
      {progress !== null && shownIssue !== null ? (
        <InlineAlert
          tone={shownIssue === "slow_connection" || view.terminal ? "info" : "warning"}
          live={view.terminal ? false : undefined}
        >
          {t(view.terminal ? `${P}.networkStopped.${shownIssue}` : `${P}.network.${shownIssue}`, {
            time: clock(progress.updatedAt),
          })}
        </InlineAlert>
      ) : current && timing.quietSince !== null ? (
        <InlineAlert tone="info">
          {t(timing.heartbeatFresh ? `${P}.quietAlive` : `${P}.quiet`, { time: clock(timing.quietSince) })}
        </InlineAlert>
      ) : null}

      <dl className={GUIDED_DL}>
        <dt className="text-muted-foreground">{t(`${P}.folder`)}</dt>
        <dd className="min-w-0 font-mono [overflow-wrap:anywhere]">
          {folderPrefix}
          {folderPrefix !== "" ? (delivery.absoluteDestination === null ? " / " : " · ") : null}
          {/* Break after each path separator first; overflow-wrap still splits a segment too long for a line. */}
          {folderPath.split("/").flatMap((segment, index) => (
            index === 0 ? [segment] : ["/", <wbr key={index} />, segment]
          ))}
        </dd>
        <GuidedElapsedRow timing={timing} />
        {/* Only what the status badge does not already say. */}
        {view.app === "not_started" || view.app === "unconfirmed" ? (
          <>
            <dt className="text-muted-foreground">{t(`${P}.app`)}</dt>
            <dd>{t(`${P}.appState.${view.app}`)}</dd>
          </>
        ) : null}
        {delivery.management !== null && view.filesPublished ? (
          <GuidedAccessRows info={delivery.management} nodeHost={targetNode?.host ?? null} ready={appReady} />
        ) : null}
      </dl>

      {files.totalItems > 0 ? (
        <div className="grid min-w-0 gap-1.5">
          <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 text-xs">
            <span className="text-muted-foreground">{t(`${P}.transfer.label`)}</span>
            <span className="font-mono tabular-nums">{filesText}</span>
          </div>
          {receiving && files.estimatedBytes > 0 ? (
            <span
              role="progressbar"
              aria-label={t(`${P}.transfer.label`)}
              aria-valuemin={0}
              aria-valuemax={files.estimatedBytes}
              aria-valuenow={shownBytes}
              aria-valuetext={filesText}
              className="block h-1.5 overflow-hidden rounded-full bg-muted"
            >
              <span
                aria-hidden
                className="block h-full bg-info"
                style={{ width: `${(shownBytes / files.estimatedBytes) * 100}%` }}
              />
            </span>
          ) : null}
          {currentText !== null ? <p className="break-words text-xs tabular-nums">{currentText}</p> : null}
        </div>
      ) : null}

      <ol aria-label={t(`${P}.stepsLabel`)} className="grid gap-2">
        {view.steps.map(({ key, status }) => (
          <li key={key} className="flex min-w-0 items-start gap-2">
            <span className="mt-0.5"><StepIcon status={status} still={!fresh} /></span>
            <span className={cn("min-w-0 text-sm", status === "pending" && "text-muted-foreground")}>
              {t(`${P}.step.${key}`)}
              <span className="sr-only">{` — ${t(`${P}.stepStatus.${status}`)}`}</span>
            </span>
          </li>
        ))}
      </ol>

      {state.cancel !== "idle" && state.cancel !== "sending" ? (
        <InlineAlert tone={state.cancel === "conflict" ? "info" : "warning"}>
          {t(`${P}.cancel.${state.cancel}`)}
        </InlineAlert>
      ) : null}

      {showCancel ? (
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

      <GuidedDetails
        timing={timing}
        progress={progress}
        finishedAt={view.terminal ? delivery.finishedAt : null}
        stage={shownStage}
        stageSince={progress !== null && shownStage !== null ? guidedStageSince(progress, shownStage) : null}
        operation={operation}
        current={current}
        observedAt={state.observedAt}
        now={now}
        terminal={view.terminal}
        log={{
          acceptedAt: timing.acceptedAt,
          events: progress?.events ?? [],
          finished: view.terminal && delivery.finishedAt !== null
            ? { at: delivery.finishedAt, outcome: finishedOutcome }
            : null,
          check: view.terminal ? latestCheck : null,
          now,
        }}
      />

      {delivery.management !== null && view.filesPublished ? (
        <GuidedManagementSection
          jobId={job.id}
          info={delivery.management}
          folder={[folderPrefix, folderPath].filter((part) => part !== "").join(
            delivery.absoluteDestination === null ? " / " : " · ",
          )}
          absoluteFolder={delivery.absoluteDestination}
        />
      ) : null}
    </section>
  );
}
