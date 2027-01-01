import type { GuidedHistoryItem } from "@/lib/api/guided-recovery-history-api";

import { defaultBackupAssetsRouteState, serializeBackupAssetsRoute } from "./backup-assets-route-state";

export type RecoveryHistoryStatusKey =
  | "queued"
  | "restoring"
  | "verifying"
  | "publishing"
  | "canceling"
  | "starting"
  | "checking"
  | "ready"
  | "delivered"
  | "appFailed"
  | "deliveredAttention"
  | "deliveredUnknown"
  | "readinessTimeout"
  | "readinessFailed"
  | "failed"
  | "canceled"
  | "unknown";

export type RecoveryHistoryTone = "info" | "success" | "warning" | "destructive" | "neutral";

export interface RecoveryHistoryStatus {
  key: RecoveryHistoryStatusKey;
  tone: RecoveryHistoryTone;
  /** Still moving: the job runs, or the delivered app is still being started or checked. */
  inProgress: boolean;
}

const RUNNING_JOB: Partial<Record<GuidedHistoryItem["state"], true>> = {
  queued: true, running: true, verifying: true, cancel_requested: true,
};
const STOPPED_JOB: Partial<Record<GuidedHistoryItem["state"], true>> = {
  failed: true, needs_attention: true, canceled: true,
};
/** Failures after delivery whose cause the row can name; the files stay delivered in every case. */
const DELIVERED_FAILURE = new Map<string, RecoveryHistoryStatusKey>([
  ["readiness_timeout", "readinessTimeout"],
  ["readiness_failed", "readinessFailed"],
  ["execution_timeout", "deliveredUnknown"],
]);

/** Whether a durable readiness recheck applies to this job's current status. */
export function recoveryHistoryHasReadiness(item: GuidedHistoryItem): boolean {
  return item.guidedReadiness !== null && !RUNNING_JOB[item.state] && item.state !== "canceled" && item.startRequested;
}

/**
 * One label per row from the persisted job state and delivery phase. Delivered files are never shown as a
 * plain failure: a later app start, check or timeout problem keeps the delivery visible as a warning.
 * A later readiness check of a stopped job replaces the recorded app result: `ready` is a success,
 * `not_ready` and `unknown` withdraw any earlier success.
 */
export function recoveryHistoryStatus(item: GuidedHistoryItem): RecoveryHistoryStatus {
  if (item.state === "cancel_requested") return { key: "canceling", tone: "info", inProgress: true };
  if (RUNNING_JOB[item.state]) {
    const key = item.state === "queued"
      ? "queued"
      : item.state === "verifying"
        ? "verifying"
        : item.phase === "publishing" ? "publishing" : "restoring";
    return { key, tone: "info", inProgress: true };
  }
  if (recoveryHistoryHasReadiness(item)) {
    switch (item.guidedReadiness?.status) {
      case "ready":
        return { key: "ready", tone: "success", inProgress: false };
      case "not_ready":
        return { key: "readinessFailed", tone: "warning", inProgress: false };
      case "unknown":
        return { key: "deliveredUnknown", tone: "warning", inProgress: false };
    }
  }
  const delivered = item.filesPublished && item.phase !== "succeeded" && item.failureCode !== null
    ? DELIVERED_FAILURE.get(item.failureCode)
    : undefined;
  if (delivered !== undefined) return { key: delivered, tone: "warning", inProgress: false };
  switch (item.phase) {
    case "succeeded":
      return { key: item.startRequested ? "ready" : "delivered", tone: "success", inProgress: false };
    case "published":
      return item.startRequested && !STOPPED_JOB[item.state]
        ? { key: "starting", tone: "info", inProgress: true }
        : { key: "delivered", tone: "success", inProgress: false };
    case "starting":
    case "checking":
      // A job that ended while the app was still being started or checked leaves the app unconfirmed.
      return STOPPED_JOB[item.state]
        ? { key: "deliveredUnknown", tone: "warning", inProgress: false }
        : { key: item.phase, tone: "info", inProgress: true };
    case "failed":
      if (item.filesPublished) {
        return { key: item.startRequested ? "appFailed" : "deliveredAttention", tone: "warning", inProgress: false };
      }
      return item.state === "canceled"
        ? { key: "canceled", tone: "neutral", inProgress: false }
        : { key: "failed", tone: "destructive", inProgress: false };
    case "unknown":
      return { key: item.filesPublished ? "deliveredUnknown" : "unknown", tone: "warning", inProgress: false };
    case "awaiting_files":
    case "publishing":
      if (item.state === "canceled") return { key: "canceled", tone: "neutral", inProgress: false };
      if (!STOPPED_JOB[item.state]) {
        return { key: "publishing", tone: "info", inProgress: true };
      }
      return { key: "failed", tone: "destructive", inProgress: false };
  }
}

/** Opens the Recovery page's history on its in-progress tab; a hash keeps it out of the route query. */
export const RECOVERY_HISTORY_ACTIVE_HASH = "#recovery-active";
export const recoveryHistoryActiveHref = `${serializeBackupAssetsRoute(defaultBackupAssetsRouteState("recovery"))}${RECOVERY_HISTORY_ACTIVE_HASH}`;

/** Detail of one restore; the guided job route reattaches to it by its opaque plan and job handles. */
export function recoveryHistoryDetailHref(item: Pick<GuidedHistoryItem, "planId" | "jobId">): string {
  return serializeBackupAssetsRoute({
    ...defaultBackupAssetsRouteState("recovery"),
    planId: item.planId,
    jobId: item.jobId,
    guided: true,
  });
}

const DAY_PATTERN = /^(\d{4})-(\d{2})-(\d{2})$/;

/**
 * Local calendar day of an `<input type="date">` value, or null when it is empty or not a real date.
 * `end` selects the last whole second of that day, so a one-day range includes the whole day.
 */
export function localDayBound(value: string, end: boolean): Date | null {
  const match = DAY_PATTERN.exec(value);
  if (match === null) return null;
  const year = Number(match[1]);
  const month = Number(match[2]) - 1;
  const day = Number(match[3]);
  const date = end ? new Date(year, month, day, 23, 59, 59) : new Date(year, month, day, 0, 0, 0);
  return date.getFullYear() === year && date.getMonth() === month && date.getDate() === day ? date : null;
}

export function recoveryHistoryDurationParts(ms: number): { hours: number; minutes: number; seconds: number } {
  const total = Math.max(0, Math.floor(ms / 1000));
  return { hours: Math.floor(total / 3600), minutes: Math.floor((total % 3600) / 60), seconds: total % 60 };
}
