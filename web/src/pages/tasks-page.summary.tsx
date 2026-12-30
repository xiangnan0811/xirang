import { useTranslation } from "react-i18next";
import { Badge, type BadgeProps } from "@/components/ui/badge";
import type { DatabaseRepairLookup } from "@/hooks/use-database-repair-previews";
import { describeCron, scheduleDisplayZone, splitCronZone } from "@/lib/cron-utils";
import { formatTaskDuration, formatUtcOffset } from "@/lib/date-utils";
import { getTaskStatusMeta } from "@/lib/status";
import { taskErrorSummary, wasWriteProtected } from "@/lib/task-error-summary";
import { cn } from "@/lib/utils";
import { resolveTaskDisplayState, taskCopies, type TaskDisplayState } from "@/pages/tasks-page.actions-menu.utils";
import {
  currentTaskStatus,
  distinctVerifyStatus,
  hasCurrentTaskError,
  isLatestRunBeforeRepair,
  isTaskActivelyRunning,
  isTaskPausedStat,
  linkedWriteRefusal,
  rclonePublicationStateTone,
  taskActivity,
} from "@/pages/tasks-page.utils";
import type { TaskRecord, TaskStatus } from "@/types/domain";

type TaskSummaryProps = {
  task: TaskRecord;
  databaseRepair?: DatabaseRepairLookup;
};

const STATE_BADGES: Record<Exclude<TaskDisplayState, "result">, { labelKey: string; tone: BadgeProps["tone"] }> = {
  queued: { labelKey: "tasks.stateQueued", tone: "neutral" },
  running: { labelKey: "tasks.statusRunning", tone: "info" },
  retrying: { labelKey: "tasks.stateRetrying", tone: "warning" },
  setup_required: { labelKey: "composedSources.setup.requiredBadge", tone: "warning" },
  repair_required: { labelKey: "tasks.stateRepairRequired", tone: "warning" },
  repair_incomplete: { labelKey: "tasks.stateRepairIncomplete", tone: "warning" },
  repair_blocked: { labelKey: "tasks.stateRepairBlocked", tone: "warning" },
  policy_disabled: { labelKey: "tasks.statePolicyDisabled", tone: "neutral" },
  paused: { labelKey: "tasks.paused", tone: "neutral" },
  awaiting_backup: { labelKey: "tasks.stateAwaitingBackup", tone: "info" },
};

const OUTCOME_TEXT: Partial<Record<TaskStatus, string>> = {
  success: "text-[hsl(var(--success-text))]",
  warning: "text-[hsl(var(--warning-text))]",
  failed: "text-[hsl(var(--destructive-text))]",
};

function displayable(value: string | undefined): string | undefined {
  return value && value !== "-" && value !== "—" ? value : undefined;
}

/** Local time with the offset that applied on that date, so it never reads as the schedule's UTC time. */
function LocalTime({ value, iso }: { value: string; iso?: string }) {
  return (
    <>
      <time dateTime={iso} title={iso}>{value}</time>
      {iso ? <span className="ml-1">{formatUtcOffset(new Date(iso))}</span> : null}
    </>
  );
}

function useStatusLabel() {
  const { t } = useTranslation();
  return (status: TaskStatus) => {
    if (status === "warning") return t("tasks.statusCompletedWithWarnings");
    // An idle pending task waits for its schedule or a manual run; nothing is queued.
    if (status === "pending") return t("tasks.statusPending");
    return getTaskStatusMeta(status).label;
  };
}

/** One leading status, then only the facts it does not already state. */
export function TaskStatusSummary({ task, databaseRepair }: TaskSummaryProps) {
  const { t } = useTranslation();
  const statusLabel = useStatusLabel();
  const state = resolveTaskDisplayState(task, databaseRepair);
  const status = currentTaskStatus(task);
  const lead: { label: string; tone: BadgeProps["tone"] } = state !== "result"
    ? { label: t(STATE_BADGES[state].labelKey), tone: STATE_BADGES[state].tone }
    : linkedWriteRefusal(task)
      ? { label: t("tasks.storageReview.previousFailure"), tone: "neutral" }
      : { label: statusLabel(status), tone: getTaskStatusMeta(status).variant };
  // A verification result describes the previous run, not the one now queued or running.
  const verifyStatus = state === "queued" || state === "running" ? null : distinctVerifyStatus(task);
  const publication = task.executorType === "rclone" ? task.rclonePublication : undefined;
  const secondaryClass = "text-micro whitespace-nowrap shrink-0 px-1.5 py-0";

  return (
    <div className="flex flex-wrap items-center gap-1.5">
      <Badge tone={lead.tone} className="whitespace-nowrap shrink-0">{lead.label}</Badge>
      {task.enabled === false && state !== "paused" && state !== "policy_disabled" && state !== "setup_required" ? (
        <Badge tone="neutral" className={secondaryClass}>{t("tasks.paused")}</Badge>
      ) : null}
      {verifyStatus ? (
        <Badge tone={verifyStatus === "passed" ? "success" : "warning"} className={secondaryClass}>
          {verifyStatus === "passed"
            ? t("tasks.verifyPassed")
            : verifyStatus === "warning"
              ? t("tasks.verifyWarning")
              : t("tasks.verifyFailed")}
        </Badge>
      ) : null}
      {publication && publication.state !== "legacy" ? (
        <Badge
          tone={rclonePublicationStateTone(publication.state)}
          className={secondaryClass}
          title={t(`rcloneVersioning.reason.${publication.reasonCode}`)}
        >
          {t(`rcloneVersioning.state.${publication.state}`)}
        </Badge>
      ) : null}
    </div>
  );
}

/** The current problem and what a completed repair changed; nothing when neither applies. */
export function TaskStatusNote({ task }: { task: TaskRecord }) {
  const { t } = useTranslation();
  const active = isTaskActivelyRunning(task);
  const ready = task.databaseRepair?.state === "ready" && !active;
  const status = currentTaskStatus(task);
  // When the order cannot be proven, the recorded failure stays and the user is sent to the history.
  const unproven = ready && task.databaseRepair?.lastFinishedRelation === "unknown" && status !== "success";
  const repairNote = ready && isLatestRunBeforeRepair(task)
    ? t("tasks.repairReady")
    : unproven
      ? t("tasks.repairReadyUnknownOrder")
      : null;
  const linkedRefusal = linkedWriteRefusal(task);
  const error = !linkedRefusal && hasCurrentTaskError(task) ? taskErrorSummary(task.lastError) : null;
  if (!error && !repairNote && !linkedRefusal) return null;

  return (
    <div className="space-y-0.5 text-xs">
      {error ? (
        <p
          className={cn(
            "break-words",
            status === "failed" ? "text-[hsl(var(--destructive-text))]" : "text-[hsl(var(--warning-text))]",
          )}
        >
          {error}
        </p>
      ) : null}
      {linkedRefusal ? (
        <p className="break-words text-muted-foreground">{t("tasks.storageReview.linkedHistory")}</p>
      ) : null}
      {error && wasWriteProtected(task.lastError) && !task.rsyncPublication?.previewRecoveryPointId ? (
        <p className="break-words text-muted-foreground">{t("tasks.storageReview.protectedHistory")}</p>
      ) : null}
      {repairNote ? <p className="break-words text-muted-foreground">{repairNote}</p> : null}
    </div>
  );
}

/**
 * Latest ordinary finished run on the task's current node. Completion time, duration, run ID and
 * outcome all come from that one run; duration is unavailable whenever its completion time is.
 */
export function TaskLatestRun({ task, databaseRepair }: TaskSummaryProps) {
  const { t } = useTranslation();
  const statusLabel = useStatusLabel();
  const active = isTaskActivelyRunning(task);
  const started = displayable(task.startedAt);
  // The task's own start time stays with the previous run until the active one starts. Servers that omit
  // the active run's status leave it usable only once the task itself is running.
  const taskStarted = !task.activeRunStatus && (task.status === "running" || task.status === "retrying");
  const activeStarted = displayable(task.activeStartedAt) ?? (taskStarted ? started : undefined);
  const activeStartedIso = displayable(task.activeStartedAt) ? task.activeStartedAtIso : task.lastRunAtIso;
  const finished = displayable(task.lastFinishedAt);
  const beforeRepair = isLatestRunBeforeRepair(task);
  // An older server omits the outcome; an idle task's own status is then the only record of it.
  const idleOutcome = !active && task.status !== "pending" ? task.status : undefined;
  const outcome = (finished ? task.lastFinishedStatus : undefined) ?? idleOutcome;
  // The leading badge already states this outcome when it shows the task's result.
  const outcomeStated = resolveTaskDisplayState(task, databaseRepair) === "result" && outcome === task.status;
  const showOutcome = outcome !== undefined && !outcomeStated;
  const runId = finished ? task.lastFinishedRunId : undefined;
  const neverRun = !finished && !started && !active && !outcome;

  if (neverRun) {
    return (
      <div className="space-y-0.5 text-xs tabular-nums text-muted-foreground">
        <p>{t("tasks.neverRun")}</p>
      </div>
    );
  }

  return (
    <div className="space-y-0.5 text-xs tabular-nums text-muted-foreground">
      {active && activeStarted ? (
        <p>
          {t("tasks.startedAtLabel", { time: activeStartedIso ? "" : activeStarted })}
          {activeStartedIso ? <LocalTime value={activeStarted} iso={activeStartedIso} /> : null}
        </p>
      ) : null}
      {runId || showOutcome ? (
        <p className="flex flex-wrap items-center gap-x-2">
          <span>
            {t(beforeRepair ? "tasks.latestRunBeforeRepair" : active ? "tasks.previousRun" : "tasks.latestRun")}
          </span>
          {runId ? <span>#{runId}</span> : null}
          {showOutcome ? (
            <span className={cn("font-medium", !beforeRepair && !active && !linkedWriteRefusal(task) && OUTCOME_TEXT[outcome])}>
              {statusLabel(outcome)}
            </span>
          ) : null}
        </p>
      ) : null}
      <div className="flex flex-wrap gap-x-3">
        <p>
          {t("tasks.lastFinishedPrefix")}
          {finished && task.lastFinishedAtIso
            ? <LocalTime value={finished} iso={task.lastFinishedAtIso} />
            : finished ?? "—"}
        </p>
        <p>{t("tasks.lastDurationLabel", { duration: finished ? formatTaskDuration(task.lastDurationMs) : "—" })}</p>
      </div>
    </div>
  );
}

/** Plan in words with its timezone where it can be explained, the expression exactly once, then the server's next run. */
export function TaskScheduleSummary({ task, databaseRepair }: TaskSummaryProps) {
  const { t } = useTranslation();
  const paused = isTaskPausedStat(task) && resolveTaskDisplayState(task, databaseRepair) !== "setup_required";
  const nextRun = displayable(task.nextRunAt);
  const policyHint = task.policyEnabled === false ? t("tasks.policyDisabledHint") : null;

  if (!task.cronSpec) {
    return (
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
        <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
          {t("tasks.typeManual")}
        </Badge>
        {policyHint ? (
          <span>{policyHint}</span>
        ) : task.dependsOnTaskId ? (
          <span>{t(paused ? "tasks.pausedChainHint" : "tasks.chainHint", { id: task.dependsOnTaskId })}</span>
        ) : paused ? (
          <span>{t("tasks.pausedManualHint")}</span>
        ) : null}
      </div>
    );
  }

  const description = describeCron(task.cronSpec);
  return (
    <div className="space-y-0.5 text-xs text-muted-foreground">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
        <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
          {t("tasks.typeCron")}
        </Badge>
        {description ? (
          <span className="text-foreground/90">
            {t("cron.inZone", { schedule: description, zone: scheduleDisplayZone(task.cronSpec) })}
          </span>
        ) : null}
        <span className="break-all font-mono">{task.cronSpec}</span>
        {/* An expression with its own zone already states it. */}
        {!description && splitCronZone(task.cronSpec).zone === null ? <span>UTC</span> : null}
      </div>
      {paused ? (
        <p>{policyHint ?? t("tasks.pausedScheduleHint")}</p>
      ) : (
        <div className="flex flex-wrap items-center gap-x-2 tabular-nums">
          <p>
            {t("tasks.nextRunPrefix")}
            {nextRun ? <LocalTime value={nextRun} iso={task.nextRunAtIso} /> : "—"}
          </p>
          {task.skipNext ? (
            <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
              {t("tasks.skipNextBadge")}
            </Badge>
          ) : null}
        </div>
      )}
    </div>
  );
}

export function TaskActiveProgress({ task, name }: { task: TaskRecord; name: string }) {
  const { t } = useTranslation();
  const activity = taskActivity(task);
  // A queued run has nothing to measure yet.
  if (!task.hasActiveRun || activity === "queued") return null;
  if (task.activeProgress === undefined) {
    return (
      <div
        className="h-1.5 overflow-hidden rounded-full bg-muted"
        role="progressbar"
        aria-label={t("tasks.progressIndeterminateAriaLabel", { name })}
      >
        <div className="h-1.5 w-1/2 animate-pulse rounded-full bg-info" />
      </div>
    );
  }
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between text-xs tabular-nums text-muted-foreground">
        <span>{t("tasks.columnProgress")}</span>
        <span>{task.activeProgress}%</span>
      </div>
      <div
        className="h-1.5 overflow-hidden rounded-full bg-muted"
        role="progressbar"
        aria-valuenow={task.activeProgress}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-label={t("tasks.progressAriaLabel", { name, progress: task.activeProgress })}
      >
        <div
          className={cn("h-1.5 rounded-full transition-[width]", activity === "retrying" ? "bg-warning" : "bg-info")}
          style={{ width: `${task.activeProgress}%` }}
        />
      </div>
    </div>
  );
}

/** Identity line shared by both layouts; the node is passed only where no column names it. */
export function TaskIdentity({ task, title, executorLabel, nodeLabel }: {
  task: TaskRecord;
  title: string;
  executorLabel: string;
  nodeLabel?: string;
}) {
  const { t } = useTranslation();
  const copies = taskCopies(task);
  return (
    <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
      <span className="tabular-nums">{t("tasks.taskIdShort", { id: task.id })}</span>
      {nodeLabel ? <span className="min-w-0 break-words">{nodeLabel}</span> : null}
      <span>{executorLabel}</span>
      {copies ? <span>{t(copies === "versions" ? "tasks.copiesVersions" : "tasks.copiesLatest")}</span> : null}
      {task.policyName && task.policyName !== title ? (
        <span className="max-w-[160px] truncate" title={task.policyName}>{task.policyName}</span>
      ) : null}
      {task.dependsOnTaskId ? <span>{t("tasks.dependsOnBadge", { id: task.dependsOnTaskId })}</span> : null}
    </div>
  );
}
