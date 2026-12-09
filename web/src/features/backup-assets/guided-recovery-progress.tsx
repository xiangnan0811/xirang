import { Check, CircleDashed, HelpCircle, Loader2, X } from "lucide-react";
import { useId } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { cn, formatBytes } from "@/lib/utils";

import {
  guidedFailureKey,
  guidedProgressView,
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

function StepIcon({ status }: { status: GuidedStepStatus }) {
  const base = "size-4 shrink-0";
  if (status === "done") return <Check aria-hidden className={cn(base, "text-success")} />;
  if (status === "failed") return <X aria-hidden className={cn(base, "text-destructive")} />;
  if (status === "unknown") return <HelpCircle aria-hidden className={cn(base, "text-warning")} />;
  if (status === "active") return <Loader2 aria-hidden className={cn(base, "animate-spin text-info motion-reduce:animate-none")} />;
  return <CircleDashed aria-hidden className={cn(base, "text-muted-foreground")} />;
}

/**
 * Read-only progress of one guided restore: the exact job for preparing/receiving/verifying, then the
 * persisted delivery for publication and, only when a start was requested, the app start and readiness.
 */
export function GuidedRecoveryProgress({
  planId,
  jobId,
  onRouteChange,
  pollIntervalMs,
}: GuidedRecoveryProgressProps) {
  const { t } = useTranslation();
  const headingId = useId();
  const { state, enabled, retry } = useGuidedRecoveryProgress(planId, jobId, onRouteChange, pollIntervalMs);
  const { job, delivery } = state;
  const targets = useRecoveryTargetOptions(job?.targetNodeId ?? null);

  if (!enabled) {
    return <InlineAlert tone="warning">{t("backupAssets.guided.progress.unavailable")}</InlineAlert>;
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
      <span className="block">{t(`backupAssets.guided.progress.error.${state.error}`)}</span>
      {state.stopped ? (
        <Button type="button" size="sm" variant="outline" className="mt-2" onClick={retry}>
          {t("common.retry")}
        </Button>
      ) : null}
    </InlineAlert>
  );

  if (job === null || delivery === null) {
    return errorAlert ?? (
      <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
        <Loader2 aria-hidden className="size-4 shrink-0 animate-spin motion-reduce:animate-none" />
        {t(state.jobId === null ? "backupAssets.guided.progress.resolving" : "backupAssets.guided.progress.loading")}
      </p>
    );
  }

  const view = guidedProgressView(job, delivery);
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
        : "backupAssets.guided.progress.failure.generic"
    : null;

  return (
    <section aria-labelledby={headingId} className="grid min-w-0 gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id={headingId} className="text-sm font-semibold">{t("backupAssets.guided.progress.title")}</h3>
        <Badge tone={SUMMARY_TONE[view.summary]}>{t(`backupAssets.guided.progress.badge.${view.summary}`)}</Badge>
      </div>
      <p role="status" className="break-words text-sm">{t(`backupAssets.guided.progress.summary.${view.summary}`)}</p>

      <dl className="grid min-w-0 gap-x-4 gap-y-2 text-xs sm:grid-cols-[auto_1fr]">
        <dt className="text-muted-foreground">{t("backupAssets.guided.progress.folder")}</dt>
        <dd className="min-w-0 font-mono [overflow-wrap:anywhere]">
          {folderPrefix}
          {folderPrefix !== "" ? (delivery.absoluteDestination === null ? " / " : " · ") : null}
          {/* Break after each path separator first; overflow-wrap still splits a segment too long for a line. */}
          {folderPath.split("/").flatMap((segment, index) => (
            index === 0 ? [segment] : ["/", <wbr key={index} />, segment]
          ))}
        </dd>
        <dt className="text-muted-foreground">{t("backupAssets.guided.progress.files")}</dt>
        <dd>{t(view.filesPublished ? "backupAssets.guided.progress.filesPublished" : "backupAssets.guided.progress.filesPending")}</dd>
        {view.appReadiness !== null ? (
          <>
            <dt className="text-muted-foreground">{t("backupAssets.guided.progress.app")}</dt>
            <dd>{t(`backupAssets.guided.progress.appReadiness.${view.appReadiness}`)}</dd>
          </>
        ) : null}
      </dl>

      <ol className="grid gap-2">
        {view.steps.map(({ key, status }) => (
          <li key={key} className="grid min-w-0 grid-cols-[auto_1fr] items-start gap-x-2 gap-y-1">
            <span className="mt-0.5"><StepIcon status={status} /></span>
            <span className={cn("min-w-0 text-sm", status === "pending" && "text-muted-foreground")}>
              {t(`backupAssets.guided.progress.step.${key}`)}
              <span className="sr-only">{` — ${t(`backupAssets.guided.progress.stepStatus.${status}`)}`}</span>
            </span>
            {key === "receive" && (status === "active" || status === "done") ? (
              <span className="col-start-2 grid gap-1 text-xs text-muted-foreground">
                <span className="font-mono tabular-nums">
                  {t("backupAssets.recovery.job.itemsProcessed", { completed: completedItems, total: totalItems })}
                </span>
                <span className="font-mono tabular-nums">
                  {t("backupAssets.guided.progress.bytes", {
                    written: formatBytes(bytesWritten), total: formatBytes(job.estimatedBytes),
                  })}
                </span>
                {status === "active" && job.estimatedBytes > 0 ? (
                  <span
                    role="progressbar"
                    aria-label={t("backupAssets.guided.progress.step.receive")}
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

      {failureKey !== null ? (
        <InlineAlert tone={view.summary === "failed" ? "critical" : "warning"}>
          <span className="block">{t(failureKey)}</span>
          {view.filesPublished ? (
            <span className="mt-1 block">{t("backupAssets.guided.progress.filesKept")}</span>
          ) : null}
        </InlineAlert>
      ) : null}
      {errorAlert}
    </section>
  );
}
