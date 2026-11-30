import { useTranslation } from "react-i18next";
import { formatTaskDuration } from "@/lib/date-utils";
import type { TaskRecord } from "@/types/domain";

type TaskLatestCompletionProps = Pick<
  TaskRecord,
  "lastFinishedAt" | "lastFinishedAtIso" | "lastDurationMs" | "startedAt" | "hasActiveRun"
>;

/**
 * Latest ordinary terminal run on the task's current node, shared by the list and card layouts.
 * `lastFinishedAt` is already formatted by the API mapper; duration only belongs to that run,
 * so it is unavailable whenever the completion timestamp is.
 */
export function TaskLatestCompletion({
  lastFinishedAt,
  lastFinishedAtIso,
  lastDurationMs,
  startedAt,
  hasActiveRun,
}: TaskLatestCompletionProps) {
  const { t } = useTranslation();
  const finishedAt = lastFinishedAt && lastFinishedAt !== "-" && lastFinishedAt !== "—" ? lastFinishedAt : undefined;
  const duration = finishedAt ? formatTaskDuration(lastDurationMs) : "—";
  const hasStarted = Boolean(startedAt && startedAt !== "-" && startedAt !== "—");

  return (
    <>
      <p className="whitespace-nowrap tabular-nums">
        {t("tasks.lastFinishedPrefix")}
        {finishedAt && lastFinishedAtIso ? (
          <time dateTime={lastFinishedAtIso} title={lastFinishedAtIso}>
            {finishedAt}
          </time>
        ) : (
          finishedAt ?? "—"
        )}
      </p>
      <p className="whitespace-nowrap tabular-nums">{t("tasks.lastDurationLabel", { duration })}</p>
      {!finishedAt && !hasStarted && !hasActiveRun ? (
        <p className="text-xs text-muted-foreground">{t("tasks.neverRun")}</p>
      ) : null}
    </>
  );
}
