import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { channelNumber, failedDeliveriesHref, fetchFailedDeliveries, parseFailedDeliveries } from "./failed-deliveries";

const row = {
  id: 12, alert_id: 5, integration_id: 3, integration_name: "Ops mail",
  created_at: "2026-12-30T01:00:00Z", attempt_count: 4, next_retry_at: null,
};

describe("failed delivery links", () => {
  it("round-trips the window and channel", () => {
    expect(failedDeliveriesHref()).toBe("/app/notifications?delivery=failed&hours=24");
    const href = failedDeliveriesHref(168, 3);
    expect(href).toBe("/app/notifications?delivery=failed&hours=168&integration_id=3");
    expect(parseFailedDeliveries(new URL(href, "http://x").searchParams)).toEqual({ hours: 168, integrationId: 3 });
  });

  it("treats a missing window as 24 hours and other queries as no filter", () => {
    expect(parseFailedDeliveries(new URLSearchParams("delivery=failed"))).toEqual({ hours: 24 });
    expect(parseFailedDeliveries(new URLSearchParams("alert=alert-5&hours=72"))).toBeNull();
  });

  it.each([
    "delivery=sent", "delivery=failed&delivery=failed", "delivery=failed&hours=25", "delivery=failed&hours=24&hours=72",
    "delivery=failed&integration_id=0", "delivery=failed&integration_id=03", "delivery=failed&integration_id=int-3",
    "delivery=failed&integration_id=9007199254740993", "delivery=failed&integration_id=1&integration_id=2",
  ])("rejects %s instead of widening the list", (query) => {
    expect(parseFailedDeliveries(new URLSearchParams(query))).toBe("invalid");
  });

  it.each([["int-3", 3], ["int-0", undefined], ["int-03", undefined], ["3", undefined], ["int-9007199254740993", undefined]])(
    "reads the channel number of %s", (id, expected) => expect(channelNumber(id)).toBe(expected),
  );
});

describe("fetchFailedDeliveries", () => {
  const fetchMock = vi.fn();
  const respond = (data: unknown) => fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ code: 200, message: "ok", data })));
  beforeEach(() => { fetchMock.mockReset(); vi.stubGlobal("fetch", fetchMock); });
  afterEach(() => { vi.unstubAllGlobals(); });

  it("sends the filter with the untouched cursor and maps rows", async () => {
    respond({ window_hours: 72, items: [row, { ...row, id: 11, alert_id: null }], next_cursor: "a+b/c=" });
    const page = await fetchFailedDeliveries("token", { hours: 72, integrationId: 3, cursor: "x+y/z=" });
    const url = new URL(String(fetchMock.mock.calls[0][0]), "http://x");
    expect(url.pathname).toBe("/api/v1/alerts/failed-deliveries");
    expect(Object.fromEntries(url.searchParams)).toEqual({ hours: "72", integration_id: "3", cursor: "x+y/z=" });
    expect(page.nextCursor).toBe("a+b/c=");
    expect(page.items[0]).toEqual({
      id: 12, alertId: 5, integrationId: 3, integrationName: "Ops mail",
      createdAt: "2026-12-30T01:00:00Z", attemptCount: 4, nextRetryAt: null,
    });
    expect(page.items[1].alertId).toBeNull();
  });

  it.each([
    ["no items", { window_hours: 24, next_cursor: null }],
    ["another window", { window_hours: 72, items: [], next_cursor: null }],
    ["no cursor field", { window_hours: 24, items: [] }],
    ["another channel's row", { window_hours: 24, items: [{ ...row, integration_id: 4 }], next_cursor: null }],
    ["a missing parent id", { window_hours: 24, items: [{ ...row, alert_id: undefined }], next_cursor: null }],
    ["an unreadable time", { window_hours: 24, items: [{ ...row, created_at: "soon" }], next_cursor: null }],
  ])("rejects a page with %s instead of showing it as empty", async (_label, data) => {
    respond(data);
    await expect(fetchFailedDeliveries("token", { hours: 24, integrationId: 3 })).rejects.toThrow();
  });
});
