import type { TFunction } from "i18next";
import type { LogEvent, TaskStatus } from "@/types/domain";
import { ApiError, formatTime, getAuthIdentitySnapshot } from "@/lib/api/core";

export const selectedNodeStorageKey = "xirang.logs.selected-node";
export const selectedTaskStorageKey = "xirang.logs.selected-task";
export const keywordStorageKey = "xirang.logs.keyword";

const splitByErrorCodeRegex = /(XR-[A-Z]+-\d+)/g;
const singleErrorCodeRegex = /^XR-[A-Z]+-\d+$/;

export function isTerminalTaskStatus(status?: TaskStatus) {
  return status === "success" || status === "failed" || status === "canceled" || status === "warning";
}

export function isActiveTaskStatus(status?: TaskStatus) {
  return status === "running" || status === "retrying";
}

export function highlightErrorCode(message: string) {
  const parts = message.split(splitByErrorCodeRegex);
  return parts.map((part, idx) =>
    singleErrorCodeRegex.test(part) ? (
      <span
        key={`${part}-${idx}`}
        className="rounded border border-destructive/35 bg-destructive/20 px-1 text-[hsl(var(--terminal-level-error))]"
      >
        {part}
      </span>
    ) : (
      <span key={`${part}-${idx}`}>{part}</span>
    ),
  );
}

export function getLevelClass(level: "info" | "warn" | "error") {
  if (level === "error") {
    return "text-[hsl(var(--terminal-level-error))]";
  }
  if (level === "warn") {
    return "text-[hsl(var(--terminal-level-warning))]";
  }
  return "text-[hsl(var(--terminal-level-info))]";
}

/** A task row whose node is not known is not a system row. */
export function logNodeLabel(log: LogEvent, t: TFunction): string {
  return log.nodeName || t(log.taskId ? "logs.unknownNode" : "logs.system");
}

export function parseToMillis(log: LogEvent) {
  if (Number.isFinite(log.timestampMs)) return log.timestampMs as number;
  const timestamp = log.timestamp;
  const parsed = Date.parse(timestamp);
  if (Number.isNaN(parsed)) {
    return 0;
  }
  return parsed;
}

export const formatLogTime = formatTime;

export type HistoryFailureKind = "forbidden" | "unavailable" | "mismatch" | "failed";

export function classifyHistoryFailure(error: unknown): HistoryFailureKind {
  if (error instanceof ApiError) {
    const status = error.httpStatus ?? error.status;
    if (status === 403) return "forbidden";
    if (status === 404) return "unavailable";
  }
  return "failed";
}

export function authIdentityMatches(token: string | null, role: unknown): boolean {
  const snapshot = getAuthIdentitySnapshot();
  return snapshot.token === token && snapshot.role === role;
}

export function downloadTextFile(content: string, filename: string) {
  const url = URL.createObjectURL(new Blob([content], { type: "text/plain;charset=utf-8" }));
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  document.body.appendChild(anchor);
  try {
    anchor.click();
  } finally {
    document.body.removeChild(anchor);
    URL.revokeObjectURL(url);
  }
}

export function minLogId(logs: LogEvent[]) {
  let min = Number.MAX_SAFE_INTEGER;
  for (const log of logs) {
    if (log.logId && log.logId < min) {
      min = log.logId;
    }
  }
  return min === Number.MAX_SAFE_INTEGER ? null : min;
}

export type LogsRunScope =
  | { kind: "task" }
  | { kind: "invalid-run" }
  | { kind: "run"; taskId: number; runId: number };

const canonicalPositiveIdRegex = /^[1-9]\d*$/;

function parseCanonicalPositiveId(values: string[]): number | null {
  if (values.length !== 1) return null;
  const raw = values[0];
  if (!canonicalPositiveIdRegex.test(raw)) return null;
  const value = Number(raw);
  return Number.isSafeInteger(value) && value > 0 ? value : null;
}

/**
 * 解析日志页的精确 Run 范围。没有 run 键时保持任务级行为；
 * 一旦出现 run 键，必须恰好各一个显式、规范十进制的安全正整数 task/run，
 * 否则一律视为非法链接，调用方不得回退到持久化任务或最新运行。
 */
export function parseLogsRunScope(params: URLSearchParams): LogsRunScope {
  if (!params.has("run")) return { kind: "task" };
  const taskId = parseCanonicalPositiveId(params.getAll("task"));
  const runId = parseCanonicalPositiveId(params.getAll("run"));
  if (taskId === null || runId === null) return { kind: "invalid-run" };
  return { kind: "run", taskId, runId };
}
