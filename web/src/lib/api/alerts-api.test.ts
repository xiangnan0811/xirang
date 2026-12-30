import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createAlertsApi, mapAlertDelivery, mapAlertDeliveryStatus } from "./alerts-api";

describe("alerts-api delivery status mapping", () => {
  it("preserves exact known delivery states", () => {
    expect(mapAlertDeliveryStatus("pending")).toBe("pending");
    expect(mapAlertDeliveryStatus("sending")).toBe("sending");
    expect(mapAlertDeliveryStatus("retrying")).toBe("retrying");
    expect(mapAlertDeliveryStatus("sent")).toBe("sent");
    expect(mapAlertDeliveryStatus("failed")).toBe("failed");
  });

  it("never maps pending to sent", () => {
    const status = mapAlertDeliveryStatus("pending");
    expect(status).not.toBe("sent");
    expect(status).toBe("pending");

    const record = mapAlertDelivery({
      id: 101,
      alert_id: 42,
      integration_id: 3,
      status: "pending",
      created_at: "2026-09-10T10:00:00Z",
    });
    expect(record.status).not.toBe("sent");
    expect(record.status).toBe("pending");
  });

  it("never maps unknown status to sent", () => {
    expect(mapAlertDeliveryStatus(null)).toBe("unknown");
    expect(mapAlertDeliveryStatus(undefined)).toBe("unknown");
    expect(mapAlertDeliveryStatus("")).toBe("unknown");
    expect(mapAlertDeliveryStatus("unexpected_future_status")).toBe("unknown");

    const record = mapAlertDelivery({
      id: 102,
      alert_id: 42,
      integration_id: 3,
      status: "unexpected_status",
      created_at: "2026-09-10T10:00:00Z",
    });
    expect(record.status).not.toBe("sent");
    expect(record.status).toBe("unknown");
  });

  it("maps fields correctly for retrying and failed delivery records", () => {
    const retryingRecord = mapAlertDelivery({
      id: 103,
      alert_id: 42,
      integration_id: 5,
      status: "retrying",
      created_at: "2026-09-10T10:00:00Z",
      attempt_count: 2,
      next_retry_at: "2026-09-10T10:05:00Z",
      last_error: "connection timeout",
    });
    expect(retryingRecord).toMatchObject({
      id: "delivery-103",
      alertId: "alert-42",
      integrationId: "int-5",
      status: "retrying",
      attemptCount: 2,
      nextRetryAt: "2026-09-10T10:05:00Z",
      lastError: "connection timeout",
    });

    const failedRecord = mapAlertDelivery({
      id: 104,
      alert_id: 42,
      integration_id: 5,
      status: "failed",
      created_at: "2026-09-10T10:00:00Z",
      attempt_count: 4,
      last_error: "max retries exceeded",
    });
    expect(failedRecord).toMatchObject({
      id: "delivery-104",
      alertId: "alert-42",
      integrationId: "int-5",
      status: "failed",
      attemptCount: 4,
      lastError: "max retries exceeded",
    });
  });
});


function unreadCountResponse(data: unknown, status = 200) {
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: { get: vi.fn().mockReturnValue(null) },
    text: vi.fn().mockResolvedValue(JSON.stringify({
      code: status === 200 ? 0 : status,
      message: status === 200 ? "ok" : "unavailable",
      data,
    })),
  } as unknown as Response;
}

describe("getAlertUnreadCount", () => {
  const fetchMock = vi.fn();
  const api = createAlertsApi();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("maps a valid all-zero unread count as success", async () => {
    fetchMock.mockResolvedValueOnce(unreadCountResponse({ total: 0, critical: 0, warning: 0 }));

    await expect(api.getAlertUnreadCount("token")).resolves.toEqual({
      total: 0,
      critical: 0,
      warning: 0,
    });
  });

  it("rejects HTTP 500 instead of inventing a zero success", async () => {
    fetchMock.mockResolvedValueOnce(unreadCountResponse({ total: 1, critical: 1, warning: 0 }, 500));

    await expect(api.getAlertUnreadCount("token")).rejects.toMatchObject({ status: 500 });
  });

  it("rejects when a pending unread request is aborted", async () => {
    const controller = new AbortController();
    fetchMock.mockImplementation((_url: string, init?: RequestInit) => {
      let rejectPromise: (error: unknown) => void = () => {};
      const promise = new Promise<Response>((_resolve, reject) => {
        rejectPromise = reject;
      });
      const fail = () => {
        rejectPromise(Object.assign(new Error("The operation was aborted"), { name: "AbortError" }));
      };
      if (init?.signal?.aborted) {
        fail();
        return promise;
      }
      init?.signal?.addEventListener("abort", fail, { once: true });
      return promise;
    });

    const pending = api.getAlertUnreadCount("token", { signal: controller.signal });
    controller.abort();

    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
  });
});

describe("incomplete alert responses", () => {
  const fetchMock = vi.fn();
  const api = createAlertsApi();
  const respond = (payload: Record<string, unknown>) =>
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ code: 0, message: "ok", ...payload })));
  beforeEach(() => { fetchMock.mockReset(); vi.stubGlobal("fetch", fetchMock); });
  afterEach(() => { vi.unstubAllGlobals(); });

  it.each([
    ["rows", { total: 3, page: 1, page_size: 20 }],
    ["a usable total", { data: [], total: -1, page: 1, page_size: 20 }],
    ["as many matches as rows", { data: [{ id: 1 }], total: 0, page: 1, page_size: 20 }],
  ])("rejects a page without %s rather than reporting an empty list", async (_label, payload) => {
    respond(payload);
    await expect(api.getAlertsPaginated("token", { page: 1, pageSize: 20 })).rejects.toThrow();
  });

  it("rejects missing unread counts rather than reporting zero", async () => {
    respond({ data: { total: 2, critical: 1 } });
    await expect(api.getAlertUnreadCount("token")).rejects.toThrow();
  });

  it.each([
    ["the failed total", { window_hours: 24, total_sent: 1, success_rate: 100, by_integration: [] }],
    ["the channel breakdown", { window_hours: 24, total_sent: 1, total_failed: 0, success_rate: 100 }],
    ["the requested window", { window_hours: 72, total_sent: 1, total_failed: 0, success_rate: 100, by_integration: [] }],
    ["a channel's failure count", { window_hours: 24, total_sent: 1, total_failed: 0, success_rate: 100, by_integration: [{ integration_id: 1, name: "A", type: "email", sent: 1 }] }],
    ["by_integration on all-zero stats", { window_hours: 24, total_sent: 0, total_failed: 0, success_rate: 0 }],
    ["matching window on null by_integration", { window_hours: 72, total_sent: 0, total_failed: 0, success_rate: 0, by_integration: null }],
    ["zero total_sent on null by_integration", { window_hours: 24, total_sent: 1, total_failed: 0, success_rate: 0, by_integration: null }],
    ["zero total_failed on null by_integration", { window_hours: 24, total_sent: 0, total_failed: 1, success_rate: 0, by_integration: null }],
    ["zero success_rate on null by_integration", { window_hours: 24, total_sent: 0, total_failed: 0, success_rate: 1, by_integration: null }],
    ["numeric zeros on null by_integration", { window_hours: 24, total_sent: "0", total_failed: 0, success_rate: 0, by_integration: null }],
    ["numeric window on null by_integration", { window_hours: "24", total_sent: 0, total_failed: 0, success_rate: 0, by_integration: null }],
    ["numeric success_rate on null by_integration", { window_hours: 24, total_sent: 0, total_failed: 0, success_rate: "0", by_integration: null }],
    ["object entry in by_integration array", { window_hours: 24, total_sent: 0, total_failed: 0, success_rate: 0, by_integration: [null] }],
  ])("rejects delivery statistics without %s", async (_label, data) => {
    respond({ data });
    await expect(api.getAlertDeliveryStats("token", { hours: 24 })).rejects.toThrow();
  });

  it("normalizes explicit null by_integration to [] only when window matches and all three totals are exact numeric zero", async () => {
    respond({ data: { window_hours: 24, total_sent: 0, total_failed: 0, success_rate: 0, by_integration: null } });
    await expect(api.getAlertDeliveryStats("token", { hours: 24 })).resolves.toEqual({
      windowHours: 24,
      totalSent: 0,
      totalFailed: 0,
      successRate: 0,
      byIntegration: [],
    });

    respond({ data: { window_hours: 72, total_sent: 0, total_failed: 0, success_rate: 0, by_integration: null } });
    await expect(api.getAlertDeliveryStats("token", { hours: 72 })).resolves.toEqual({
      windowHours: 72,
      totalSent: 0,
      totalFailed: 0,
      successRate: 0,
      byIntegration: [],
    });

    respond({
      data: {
        window_hours: 24,
        total_sent: 3,
        total_failed: 1,
        success_rate: 75,
        by_integration: [{ integration_id: 2, name: "Ops", type: "webhook", sent: 3, failed: 1 }],
      },
    });
    await expect(api.getAlertDeliveryStats("token", { hours: 24 })).resolves.toEqual({
      windowHours: 24,
      totalSent: 3,
      totalFailed: 1,
      successRate: 75,
      byIntegration: [{ integrationId: "int-2", name: "Ops", type: "webhook", sent: 3, failed: 1, successRate: 75 }],
    });
  });

  it("rejects HTTP 500 delivery statistics even when body contains empty all-zero null breakdown", async () => {
    fetchMock.mockResolvedValueOnce(unreadCountResponse(
      { window_hours: 24, total_sent: 0, total_failed: 0, success_rate: 0, by_integration: null },
      500,
    ));
    await expect(api.getAlertDeliveryStats("token", { hours: 24 })).rejects.toMatchObject({ status: 500 });
  });

  it("rejects delivery records that belong to another alert and keeps the policy decision", async () => {
    const delivery = { id: 9, alert_id: 5, integration_id: 1, status: "failed", decision: "suppressed", created_at: "2026-12-30T01:00:00Z" };
    respond({ data: [{ ...delivery, alert_id: 6 }] });
    await expect(api.getAlertDeliveries("token", "alert-5")).rejects.toThrow();
    respond({ data: null });
    await expect(api.getAlertDeliveries("token", "alert-5")).rejects.toThrow();
    respond({ data: [delivery] });
    await expect(api.getAlertDeliveries("token", "alert-5")).resolves.toMatchObject([{ id: "delivery-9", decision: "suppressed" }]);
  });

  it("localizes wrapped composed source failures at mapAlert without exposing raw details and preserves unrelated alerts", async () => {
    const baseRow = {
      node_id: 1,
      node_name: "node-1",
      severity: "critical",
      status: "open",
      error_code: "XR-EXEC-2",
      retryable: true,
      triggered_at: "2026-12-30T01:00:00Z",
    };
    respond({
      data: [
        {
          ...baseRow,
          id: 1,
          message: 'composed source "db\\"primary": invalid database source frame header /var/lib/secret/db.sqlite',
        },
        {
          ...baseRow,
          id: 2,
          message: 'composed source "app-db": invalid frame\ntoken=super-secret-value /root/.ssh/id_rsa',
        },
        {
          ...baseRow,
          id: 3,
          message: "备份目标磁盘空间不足",
        },
        {
          ...baseRow,
          id: 4,
          message: 'composed source "incomplete": ',
        },
        {
          ...baseRow,
          id: 5,
          message: 'composed source "pg-main": database source SSH action failed: remote database cleanup unconfirmed',
        },
        {
          ...baseRow,
          id: 6,
          message: 'composed source "sqlite-local": local database cleanup unconfirmed',
        },
        {
          ...baseRow,
          id: 7,
          message: 'composed source "pg-local": context deadline exceeded: local database cleanup unconfirmed: local database cleanup unconfirmed',
        },
        {
          ...baseRow,
          id: 8,
          message: 'composed source "db": invalid frame (note: remote database cleanup unconfirmed later)',
        },
      ],
      total: 8,
      page: 1,
      page_size: 20,
    });

    const result = await api.getAlertsPaginated("token", { page: 1, pageSize: 20 });
    expect(result.items[0]?.message).toBe("多来源备份未完成。请核对来源和执行记录。");
    expect(result.items[0]?.message).not.toContain("db");
    expect(result.items[0]?.message).not.toContain("frame header");
    expect(result.items[0]?.message).not.toContain("/var/lib/secret");
    expect(result.items[1]?.message).toBe("多来源备份未完成。请核对来源和执行记录。");
    expect(result.items[1]?.message).not.toContain("super-secret-value");
    expect(result.items[1]?.message).not.toContain(".ssh");
    expect(result.items[2]?.message).toBe("备份目标磁盘空间不足");
    expect(result.items[3]?.message).toBe('composed source "incomplete": ');
    expect(result.items[4]?.message).toBe("多来源备份未完成，数据库清理结果未确认。请先确认清理完成后再重试。");
    expect(result.items[4]?.message).not.toContain("pg-main");
    expect(result.items[4]?.message).not.toContain("SSH");
    expect(result.items[4]?.message).not.toContain("cleanup unconfirmed");
    expect(result.items[5]?.message).toBe("多来源备份未完成，数据库清理结果未确认。请先确认清理完成后再重试。");
    expect(result.items[5]?.message).not.toContain("sqlite-local");
    expect(result.items[6]?.message).toBe("多来源备份未完成，数据库清理结果未确认。请先确认清理完成后再重试。");
    expect(result.items[6]?.message).not.toContain("context deadline");
    expect(result.items[7]?.message).toBe("多来源备份未完成。请核对来源和执行记录。");
  });
});
