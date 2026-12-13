import { request, type RequestOptions } from "./core";

/**
 * Unread guided-restore result notices of the signed-in admin (schema_version 1). Small and route-independent so
 * the app shell can poll it without loading the guided restore client. A malformed product is a read failure,
 * never an empty list.
 */

export type GuidedRecoveryOutcome = "success" | "files_success" | "partial" | "unknown" | "failed" | "canceled";

export interface GuidedRecoveryNotification {
  jobId: string;
  planId: string;
  outcome: GuidedRecoveryOutcome;
  /** Epoch milliseconds. */
  createdAt: number;
}

export interface GuidedRecoveryNotifications {
  unreadCount: number;
  items: GuidedRecoveryNotification[];
}

type Requester = (path: string, options?: RequestOptions) => Promise<unknown>;

const outcomes: readonly GuidedRecoveryOutcome[] = ["success", "files_success", "partial", "unknown", "failed", "canceled"];
const listKeys = ["schema_version", "unread_count", "items"] as const;
const itemKeys = ["job_id", "plan_id", "outcome", "created_at"] as const;
const readKeys = ["schema_version"] as const;

export class GuidedRecoveryNotificationsUnavailableError extends Error {
  constructor() {
    super("invalid guided recovery notifications product");
    this.name = "GuidedRecoveryNotificationsUnavailableError";
  }
}

/** A plain JSON object carrying exactly these keys (closed v1 products reject additions). */
function hasExactKeys<K extends string>(value: unknown, keys: readonly K[]): value is Record<K, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
  const own = Object.keys(value);
  return own.length === keys.length && keys.every((key) => Object.hasOwn(value, key));
}

function isOpaqueId(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{32}$/.test(value);
}

function utcEpoch(value: unknown): number | null {
  if (typeof value !== "string" || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/.test(value)) return null;
  const epoch = Date.parse(value);
  return Number.isFinite(epoch) ? epoch : null;
}

function mapItem(value: unknown): GuidedRecoveryNotification | null {
  if (!hasExactKeys(value, itemKeys) || !isOpaqueId(value.job_id) || !isOpaqueId(value.plan_id)) {
    return null;
  }
  const outcome = outcomes.find((candidate) => candidate === value.outcome);
  const createdAt = utcEpoch(value.created_at);
  if (outcome === undefined || createdAt === null) return null;
  return { jobId: value.job_id, planId: value.plan_id, outcome, createdAt };
}

export function mapGuidedRecoveryNotifications(value: unknown): GuidedRecoveryNotifications {
  if (!hasExactKeys(value, listKeys) || value.schema_version !== 1 ||
    !Array.isArray(value.items) || value.unread_count !== value.items.length) {
    throw new GuidedRecoveryNotificationsUnavailableError();
  }
  const items: GuidedRecoveryNotification[] = [];
  const seen = new Set<string>();
  for (const raw of value.items) {
    const item = mapItem(raw);
    if (!item || seen.has(item.jobId)) throw new GuidedRecoveryNotificationsUnavailableError();
    seen.add(item.jobId);
    items.push(item);
  }
  return { unreadCount: items.length, items };
}

/** The exact guided recovery view this notice refers to; reopening it only reads the recorded job. */
export function guidedRecoveryNotificationHref(item: Pick<GuidedRecoveryNotification, "planId" | "jobId">): string {
  const params = new URLSearchParams({ planId: item.planId, jobId: item.jobId, guided: "1" });
  return `/app/backups/recovery?${params.toString()}`;
}

export function createGuidedRecoveryNotificationsApi(requester: Requester = (path, options) => request<unknown>(path, options)) {
  return {
    async list(token: string, signal?: AbortSignal): Promise<GuidedRecoveryNotifications> {
      return mapGuidedRecoveryNotifications(await requester("/recovery-jobs/notifications", { token, signal }));
    },
    async markRead(token: string, jobId: string): Promise<void> {
      if (!isOpaqueId(jobId)) throw new Error("invalid guided recovery notification");
      const value = await requester(`/recovery-jobs/${jobId}/notification-read`, {
        method: "POST", token, body: {},
      });
      if (!hasExactKeys(value, readKeys) || value.schema_version !== 1) {
        throw new GuidedRecoveryNotificationsUnavailableError();
      }
    },
  };
}

export const guidedRecoveryNotificationsApi = createGuidedRecoveryNotificationsApi();
