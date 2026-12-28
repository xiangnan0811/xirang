import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { apiClient } from "@/lib/api/client";
import { ApiError } from "@/lib/api/core";
import { taskRefusalSummary, taskRunErrorSummary } from "@/lib/task-error-summary";
import type { TaskRecord, TaskRunRecord } from "@/types/domain";

import type { TaskReceipt } from "@/context/tasks-context.shared";

type Props = {
  token: string;
  rows: readonly TaskReceipt[];
  tasks: readonly TaskRecord[];
  onDismiss: () => void;
  onHistory: (task: TaskRecord, run?: TaskRunRecord, opener?: HTMLElement) => void;
  onRefresh: () => void;
};

type ReadState =
  | { kind: "submitted"; readUnavailable?: boolean; latest?: TaskRunRecord; historyFailed?: boolean }
  | { kind: "run"; run: TaskRunRecord }
  | { kind: "missing" }
  | { kind: "unknown"; latest?: TaskRunRecord; historyFailed?: boolean };

const POLL_INTERVAL = 5000;

function runStatus(run: TaskRunRecord): string {
  switch (run.status) {
    case "pending":
    case "running":
    case "retrying": return "waiting";
    case "success": return "success";
    case "failed":
    case "canceled": return "failed";
    case "warning": return "warning";
    case "skipped": return "skipped";
    default: return "unknown";
  }
}

function ReceiptRow({ token, row, task, refresh, onHistory }: {
  token: string;
  row: TaskReceipt;
  task?: TaskRecord;
  refresh: number;
  onHistory: (task: TaskRecord, run?: TaskRunRecord, opener?: HTMLElement) => void;
}) {
  const { t } = useTranslation();
  const { taskId, runId, error, skipped } = row;
  const [state, setState] = useState<ReadState>({ kind: runId ? "submitted" : "unknown" });

  useEffect(() => {
    if (error || skipped) return;
    const controller = new AbortController();
    let current = true;
    let timer: number | undefined;
    const readHistory = async () => {
      if (runId !== undefined) setState({ kind: "submitted", readUnavailable: true });
      try {
        const history = await apiClient.getTaskRuns(token, taskId, { page: 1, pageSize: 1, signal: controller.signal });
        if (!current) return;
        const latest = history.items[0];
        const matchedLatest = latest?.taskId === taskId ? latest : undefined;
        setState(runId !== undefined
          ? { kind: "submitted", readUnavailable: true, latest: matchedLatest }
          : { kind: "unknown", latest: matchedLatest });
      } catch {
        if (current) setState(runId !== undefined
          ? { kind: "submitted", readUnavailable: true, historyFailed: true }
          : { kind: "unknown", historyFailed: true });
      }
    };
    const read = async () => {
      try {
        if (runId !== undefined) {
          const run = await apiClient.getTaskRun(token, runId, { signal: controller.signal });
          if (!current) return;
          if (run.id !== runId || run.taskId !== taskId) {
            await readHistory();
            return;
          }
          setState({ kind: "run", run });
          if (run.status === "pending" || run.status === "running" || run.status === "retrying") {
            timer = window.setTimeout(read, POLL_INTERVAL);
          }
        } else {
          await readHistory();
        }
      } catch (err) {
        if (!current) return;
        if (runId !== undefined && err instanceof ApiError && err.status === 404) {
          setState({ kind: "missing" });
        } else {
          await readHistory();
        }
      }
    };
    void read();
    return () => {
      current = false;
      controller.abort();
      clearTimeout(timer);
    };
  }, [token, taskId, runId, error, skipped, refresh, row]);

  let status: string;
  if (skipped) status = "skipped";
  else if (error) status = "refused";
  else if (state.kind === "run") status = runStatus(state.run);
  else status = state.kind;

  const problem = error ? taskRefusalSummary(error) : state.kind === "run" ? taskRunErrorSummary(state.run) : null;
  return (
    <li className="min-w-0 rounded-md border border-border p-3 text-sm space-y-2 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium">{task?.name || task?.policyName || t("tasks.runReceipts.taskNumber", { id: taskId })}</span>
        <span role="status">{t(`tasks.runReceipts.status.${status}`)}</span>
      </div>
      {runId !== undefined && <p>{t("tasks.runReceipts.runNumber", { id: runId })}</p>}
      {task && state.kind === "run" ? (
        <Button variant="outline" size="sm" onClick={(event) => onHistory(task, state.run, event.currentTarget)}>
          {t("tasks.storageReview.logs")}
        </Button>
      ) : null}
      {skipped && <p>{skipped}</p>}
      {problem && <p className="break-words">{problem}</p>}
      {!error && !skipped && (state.kind === "unknown" || (state.kind === "submitted" && state.readUnavailable)) && (
        <>
          <p>{t(state.kind === "unknown" ? "tasks.runReceipts.unknownGuidance" : "tasks.runReceipts.readUnavailable")}</p>
          {state.latest && (
            <p>{t("tasks.runReceipts.latestContext", { id: state.latest.id, status: t(`tasks.runReceipts.status.${runStatus(state.latest)}`) })}</p>
          )}
          {state.historyFailed && <p>{t("tasks.runReceipts.historyUnavailable")}</p>}
        </>
      )}
      {!error && !skipped && state.kind === "missing" && <p>{t("tasks.runReceipts.missingGuidance")}</p>}
      {task && state.kind !== "run" && <Button variant="outline" size="sm" onClick={(event) => onHistory(task, undefined, event.currentTarget)}>{t("tasks.runReceipts.history")}</Button>}
    </li>
  );
}

export function TaskReceipts({ token, rows, tasks, onDismiss, onHistory, onRefresh }: Props) {
  const { t } = useTranslation();
  const [refresh, setRefresh] = useState(0);
  if (rows.length === 0) return null;
  return (
    <section aria-label={t("tasks.runReceipts.title")} className="rounded-lg border border-border bg-card p-4 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="font-semibold">{t("tasks.runReceipts.title")}</h2>
        <div className="flex gap-2">
          <Button variant="outline" size="sm" onClick={() => { setRefresh((value) => value + 1); onRefresh(); }}>{t("tasks.runReceipts.recheck")}</Button>
          <Button variant="ghost" size="sm" onClick={onDismiss}>{t("tasks.runReceipts.dismiss")}</Button>
        </div>
      </div>
      <ul className="space-y-2">
        {rows.map((row, index) => (
          <ReceiptRow key={JSON.stringify([token, row.taskId, row.runId, row.error, row.skipped, index])} token={token} row={row} task={tasks.find((task) => task.id === row.taskId)} refresh={refresh} onHistory={onHistory} />
        ))}
      </ul>
    </section>
  );
}
