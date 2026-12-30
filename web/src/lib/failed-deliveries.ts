import { request } from "@/lib/api/core";

export type FailedDeliveryHours = 24 | 72 | 168;
export type FailedDeliveryFilter = { hours: FailedDeliveryHours; integrationId?: number };

export function failedDeliveriesHref(hours: FailedDeliveryHours = 24, integrationId?: number): string {
  const query = new URLSearchParams({ delivery: "failed", hours: String(hours) });
  if (integrationId !== undefined) query.set("integration_id", String(integrationId));
  return `/app/notifications?${query}`;
}

/** Channel records carry "int-<n>" ids; the failed list filters by the number. */
export function channelNumber(integrationId: string): number | undefined {
  const digits = /^int-([1-9]\d*)$/.exec(integrationId)?.[1];
  return digits !== undefined && Number.isSafeInteger(Number(digits)) ? Number(digits) : undefined;
}

export function parseFailedDeliveries(search: URLSearchParams): FailedDeliveryFilter | "invalid" | null {
  if (!search.has("delivery")) return null;
  const hours = search.get("hours") ?? "24";
  if (search.get("delivery") !== "failed" || search.getAll("delivery").length !== 1
    || search.getAll("hours").length > 1 || !["24", "72", "168"].includes(hours)
    || search.getAll("integration_id").length > 1) return "invalid";
  const raw = search.get("integration_id");
  const filter: FailedDeliveryFilter = { hours: Number(hours) as FailedDeliveryHours };
  if (raw === null) return filter;
  if (!/^[1-9]\d*$/.test(raw) || !Number.isSafeInteger(Number(raw))) return "invalid";
  return { ...filter, integrationId: Number(raw) };
}

export type FailedDelivery = {
  id: number;
  /** Null when the parent alert has been deleted. */
  alertId: number | null;
  integrationId: number;
  integrationName: string;
  createdAt: string;
  attemptCount: number;
  nextRetryAt: string | null;
};

export type FailedDeliveryPage = { items: FailedDelivery[]; nextCursor: string | null };

type FailureResponse = {
  id: number;
  alert_id: number | null;
  integration_id: number;
  integration_name: string;
  created_at: string;
  attempt_count: number;
  next_retry_at: string | null;
};

export async function fetchFailedDeliveries(
  token: string,
  options: FailedDeliveryFilter & { cursor?: string; signal?: AbortSignal },
): Promise<FailedDeliveryPage> {
  const { hours, integrationId, cursor, signal } = options;
  const query = new URLSearchParams({ hours: String(hours) });
  if (integrationId !== undefined) query.set("integration_id", String(integrationId));
  if (cursor) query.set("cursor", cursor);
  const page = await request<{ window_hours: number; items: FailureResponse[]; next_cursor: string | null }>(
    `/alerts/failed-deliveries?${query}`, { token, signal },
  );
  if (page?.window_hours !== hours || !Array.isArray(page.items)
    || !(page.next_cursor === null || (typeof page.next_cursor === "string" && page.next_cursor.length > 0))) {
    throw new Error("Invalid failed delivery page");
  }
  const items = page.items.map(row => {
    if (!Number.isSafeInteger(row.id) || row.id <= 0
      || (row.alert_id !== null && (!Number.isSafeInteger(row.alert_id) || row.alert_id <= 0))
      || !Number.isSafeInteger(row.integration_id) || row.integration_id < 0
      || (integrationId !== undefined && row.integration_id !== integrationId)
      || typeof row.integration_name !== "string" || !Number.isSafeInteger(row.attempt_count) || row.attempt_count < 0
      || typeof row.created_at !== "string" || !Number.isFinite(Date.parse(row.created_at))
      || (row.next_retry_at !== null && (typeof row.next_retry_at !== "string" || !Number.isFinite(Date.parse(row.next_retry_at))))) {
      throw new Error("Invalid failed delivery");
    }
    return {
      id: row.id, alertId: row.alert_id, integrationId: row.integration_id,
      integrationName: row.integration_name, createdAt: row.created_at,
      attemptCount: row.attempt_count, nextRetryAt: row.next_retry_at,
    };
  });
  return { items, nextCursor: page.next_cursor };
}
