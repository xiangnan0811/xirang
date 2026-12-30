import type {
  AlertBulkResolveResult,
  AlertBulkRetryResult,
  AlertDeliveryRecord,
  AlertDeliveryRetryResult,
  AlertDeliveryStats,
  AlertDeliveryStatus,
  AlertRecord
} from "@/types/domain";
import i18n from "@/i18n";
import { composedSourceErrorSummary } from "@/lib/composed-source-error";
import { formatTime, parseNumericId, request, type PaginatedEnvelope, unwrapPaginated } from "./core";

type AlertResponse = {
  id: number;
  node_id: number;
  node_name: string;
  task_id?: number | null;
  task_run_id?: number | null;
  slo_id?: number | null;
  policy_name?: string;
  severity: AlertRecord["severity"];
  status: AlertRecord["status"];
  error_code: string;
  message: string;
  retryable: boolean;
  triggered_at: string;
};

type AlertDeliveryResponse = {
  decision?: string;
  id: number;
  alert_id: number;
  integration_id: number;
  status: string;
  created_at: string;
  attempt_count?: number;
  next_retry_at?: string | null;
  last_error?: string | null;
};

type RetryAlertDeliveryResponse = {
  ok: boolean;
  message: string;
  delivery: AlertDeliveryResponse;
};

type RetryFailedDeliveriesResponse = {
  ok: boolean;
  message: string;
  total_failed: number;
  success_count: number;
  failed_count: number;
  new_deliveries: AlertDeliveryResponse[];
};

type BulkResolveAlertsResponse = {
  resolved_count: number;
  skipped_count: number;
};

type DeliveryStatsIntegrationResponse = {
  integration_id: number;
  name: string;
  type: string;
  sent: number;
  failed: number;
};

type DeliveryStatsResponse = {
  window_hours: number;
  total_sent: number;
  total_failed: number;
  success_rate: number;
  by_integration: DeliveryStatsIntegrationResponse[] | null;
};

function mapAlert(row: AlertResponse): AlertRecord {
  return {
    id: `alert-${row.id}`,
    nodeName: row.node_name,
    nodeId: row.node_id,
    taskId: row.task_id ?? null,
    taskRunId: row.task_run_id ?? null,
    sloId: row.slo_id ?? null,
    policyName: row.policy_name ?? i18n.t("notifications.nodeProbe"),
    severity: row.severity,
    status: row.status,
    errorCode: row.error_code,
    message: composedSourceErrorSummary(row.message) ?? row.message,
    triggeredAt: formatTime(row.triggered_at),
    retryable: row.retryable
  };
}

export function mapAlertDeliveryStatus(rawStatus?: string | null): AlertDeliveryStatus {
  switch (rawStatus) {
    case "pending":
      return "pending";
    case "sending":
      return "sending";
    case "retrying":
      return "retrying";
    case "sent":
      return "sent";
    case "failed":
      return "failed";
    default:
      return "unknown";
  }
}

export function mapAlertDelivery(row: AlertDeliveryResponse): AlertDeliveryRecord {
  return {
    id: `delivery-${row.id}`,
    alertId: `alert-${row.alert_id}`,
    integrationId: `int-${row.integration_id}`,
    status: mapAlertDeliveryStatus(row.status),
    decision: row.decision,
    createdAt: formatTime(row.created_at),
    attemptCount: row.attempt_count,
    nextRetryAt: row.next_retry_at ?? null,
    lastError: row.last_error ?? null,
  };
}

function isCount(value: number): boolean {
  return Number.isSafeInteger(value) && value >= 0;
}

function readAlertPage(payload: PaginatedEnvelope<AlertResponse[]>) {
  if (!Array.isArray(payload?.data) || !isCount(payload.total) || payload.total < payload.data.length) {
    throw new Error(i18n.t("notifications.alertStatsLoadFailed"));
  }
  return unwrapPaginated(payload);
}

function mapDeliveryStats(payload: DeliveryStatsResponse, hours: number): AlertDeliveryStats {
  const hasValidTotals = payload?.window_hours === hours
    && isCount(payload.total_sent)
    && isCount(payload.total_failed)
    && Number.isFinite(payload.success_rate)
    && payload.success_rate >= 0
    && payload.success_rate <= 100;
  const isEmptyNullBreakdown = hasValidTotals
    && Object.hasOwn(payload, "by_integration")
    && payload.by_integration === null
    && payload.total_sent === 0
    && payload.total_failed === 0
    && payload.success_rate === 0;
  if (!hasValidTotals || (!Array.isArray(payload.by_integration) && !isEmptyNullBreakdown)) {
    throw new Error(i18n.t("notifications.deliveryStatsLoadFailed"));
  }
  return {
    windowHours: payload.window_hours,
    totalSent: payload.total_sent,
    totalFailed: payload.total_failed,
    successRate: payload.success_rate,
    byIntegration: payload.by_integration === null
      ? []
      : payload.by_integration.map((item) => {
        if (item === null || typeof item !== "object") {
          throw new Error(i18n.t("notifications.deliveryStatsLoadFailed"));
        }
        const { sent, failed } = item;
        if (!isCount(sent) || !isCount(failed) || !isCount(item.integration_id)) {
          throw new Error(i18n.t("notifications.deliveryStatsLoadFailed"));
        }
        const total = sent + failed;
        return {
          integrationId: `int-${item.integration_id}`,
          name: item.name || `integration-${item.integration_id}`,
          type: item.type,
          sent,
          failed,
          successRate: total > 0 ? Number(((sent / total) * 100).toFixed(1)) : 0,
        };
      }),
  };
}

export function createAlertsApi() {
  return {
    async getAlerts(token: string, options?: { signal?: AbortSignal }): Promise<AlertRecord[]> {
      // 后端 /alerts 返回 paginated envelope（含 total/page/page_size），
      // core.ts 的 request() 会把带 total 字段的响应整体透传，所以这里需要 unwrapPaginated 拆出 items。
      const payload = await request<PaginatedEnvelope<AlertResponse[]>>("/alerts", { token, signal: options?.signal });
      const { items } = readAlertPage(payload);
      return items.map((row) => mapAlert(row));
    },

    async getAlertsPaginated(
      token: string,
      options?: {
        page?: number;
        pageSize?: number;
        nodeId?: number;
        sortBy?: "triggered_at" | "severity" | "status" | "node_name";
        sortOrder?: "asc" | "desc";
        status?: string;
        severity?: string;
        keyword?: string;
        signal?: AbortSignal;
      },
    ): Promise<{ items: AlertRecord[]; total: number; page: number; pageSize: number }> {
      const query = new URLSearchParams();
      if (options?.page) query.set("page", String(options.page));
      if (options?.pageSize) query.set("page_size", String(options.pageSize));
      if (options?.nodeId) query.set("node_id", String(options.nodeId));
      if (options?.sortBy) query.set("sort_by", options.sortBy);
      if (options?.sortOrder) query.set("sort_order", options.sortOrder);
      if (options?.status) query.set("status", options.status);
      if (options?.severity) query.set("severity", options.severity);
      if (options?.keyword) query.set("keyword", options.keyword);
      const suffix = query.toString() ? `?${query.toString()}` : "";
      const payload = await request<PaginatedEnvelope<AlertResponse[]>>(`/alerts${suffix}`, {
        token,
        signal: options?.signal,
      });
      const result = readAlertPage(payload);
      return { items: result.items.map(mapAlert), total: result.total, page: result.page, pageSize: result.pageSize };
    },

    async getAlert(token: string, alertId: string, options?: { signal?: AbortSignal }): Promise<AlertRecord> {
      const numericId = parseNumericId(alertId, "alert");
      const row = await request<AlertResponse>(`/alerts/${numericId}`, { token, signal: options?.signal });
      return mapAlert(row);
    },

    /**
     * Fetch the in-memory grouping window counter from
     * GET /alerts/:id/group-info. `count > 1` means the in-memory dispatcher
     * has seen ≥2 alerts sharing the same (error_code, node, tags) key within
     * the dedup window, and the UI should render a "+N 条同类" badge so
     * operators know they're looking at one symptom of a cluster, not a
     * single event.
     */
    async getAlertGroupInfo(
      token: string,
      alertId: string,
      options?: { signal?: AbortSignal },
    ): Promise<{ count: number; siblingNodeIds: number[] }> {
      const numericId = parseNumericId(alertId, "alert");
      const gi = await request<{ count?: number; sibling_node_ids?: number[] }>(
        `/alerts/${numericId}/group-info`,
        { token, signal: options?.signal },
      );
      return { count: gi.count ?? 1, siblingNodeIds: gi.sibling_node_ids ?? [] };
    },

    async getAlertDeliveries(token: string, alertId: string, options?: { signal?: AbortSignal }): Promise<AlertDeliveryRecord[]> {
      const numericId = parseNumericId(alertId, "alert");
      const rows = await request<AlertDeliveryResponse[]>(`/alerts/${numericId}/deliveries`, { token, signal: options?.signal });
      if (!Array.isArray(rows) || rows.some(row => row.alert_id !== numericId || !Number.isSafeInteger(row.id) || row.id <= 0)) {
        throw new Error(i18n.t("notifications.deliveryLoadFailed"));
      }
      return rows.map((row) => mapAlertDelivery(row));
    },

    async getAlertDeliveryStats(token: string, options?: { hours?: number }): Promise<AlertDeliveryStats> {
      const query = new URLSearchParams();
      if (options?.hours && Number.isFinite(options.hours) && options.hours > 0) {
        query.set("hours", String(Math.floor(options.hours)));
      }
      const suffix = query.toString() ? `?${query.toString()}` : "";
      const data = await request<DeliveryStatsResponse>(`/alerts/delivery-stats${suffix}`, { token });
      const hours = Number(query.get("hours"));
      return mapDeliveryStats(data, hours > 0 ? Math.min(hours, 720) : 24);
    },

    async ackAlert(token: string, alertId: string): Promise<AlertRecord> {
      const numericId = parseNumericId(alertId, "alert");
      const row = await request<AlertResponse>(`/alerts/${numericId}/ack`, {
        method: "POST",
        token
      });
      return mapAlert(row);
    },

    async resolveAlert(token: string, alertId: string): Promise<AlertRecord> {
      const numericId = parseNumericId(alertId, "alert");
      const row = await request<AlertResponse>(`/alerts/${numericId}/resolve`, {
        method: "POST",
        token
      });
      return mapAlert(row);
    },

    async resolveAlertsBulk(
      token: string,
      target: { alertIds: string[] } | { nodeId: number },
    ): Promise<AlertBulkResolveResult> {
      const body = "alertIds" in target
        ? { alert_ids: target.alertIds.map((alertId) => parseNumericId(alertId, "alert")) }
        : { node_id: target.nodeId };
      const data = await request<BulkResolveAlertsResponse>("/alerts/bulk-resolve", {
        method: "POST",
        token,
        body,
      });
      return {
        resolvedCount: Number(data?.resolved_count ?? 0),
        skippedCount: Number(data?.skipped_count ?? 0),
      };
    },

    async retryAlertDelivery(token: string, alertId: string, integrationId: string): Promise<AlertDeliveryRetryResult> {
      const numericAlertID = parseNumericId(alertId, "alert");
      const numericIntegrationID = parseNumericId(integrationId, "int");
      const data = await request<RetryAlertDeliveryResponse>(`/alerts/${numericAlertID}/retry-delivery`, {
        method: "POST",
        token,
        body: {
          integration_id: numericIntegrationID
        }
      });
      return {
        ok: Boolean(data?.ok),
        message: data?.message ?? i18n.t("common.resendComplete"),
        delivery: mapAlertDelivery(data.delivery)
      };
    },

    async getAlertUnreadCount(token: string, options?: { signal?: AbortSignal }): Promise<{ total: number; critical: number; warning: number }> {
      const data = await request<{ total: number; critical: number; warning: number }>("/alerts/unread-count", {
        token,
        signal: options?.signal,
      });
      if (!isCount(data?.total) || !isCount(data.critical) || !isCount(data.warning) || data.critical + data.warning > data.total) {
        throw new Error(i18n.t("notifications.alertStatsLoadFailed"));
      }
      return data;
    },

    async getRecentAlerts(token: string, options?: { limit?: number; signal?: AbortSignal }): Promise<AlertRecord[]> {
      const query = new URLSearchParams();
      query.set("status", "open");
      if (options?.limit) {
        query.set("page_size", String(options.limit));
      }
      // 同 getAlerts：后端返回 paginated envelope。
      const payload = await request<PaginatedEnvelope<AlertResponse[]>>(`/alerts?${query.toString()}`, { token, signal: options?.signal });
      const { items } = readAlertPage(payload);
      return items.map((row) => mapAlert(row));
    },

    async retryFailedDeliveries(token: string, alertId: string): Promise<AlertBulkRetryResult> {
      const numericAlertID = parseNumericId(alertId, "alert");
      const data = await request<RetryFailedDeliveriesResponse>(`/alerts/${numericAlertID}/retry-failed-deliveries`, {
        method: "POST",
        token
      });
      return {
        ok: Boolean(data?.ok),
        message: data?.message ?? i18n.t("common.batchResendComplete"),
        totalFailed: Number(data?.total_failed ?? 0),
        successCount: Number(data?.success_count ?? 0),
        failedCount: Number(data?.failed_count ?? 0),
        newDeliveries: Array.isArray(data?.new_deliveries)
          ? data.new_deliveries.map((one) => mapAlertDelivery(one))
          : []
      };
    }
  };
}
