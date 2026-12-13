import { describe, expect, it } from "vitest";
import {
  GuidedRecoveryNotificationsUnavailableError,
  guidedRecoveryNotificationHref,
  mapGuidedRecoveryNotifications,
} from "./guided-recovery-notifications-api";

const planId = "e".repeat(32);
const jobId = "f".repeat(32);
const item = { job_id: jobId, plan_id: planId, outcome: "canceled", created_at: "2026-12-01T08:00:00Z" };

describe("guided recovery notifications product", () => {
  it("maps the closed v1 list", () => {
    expect(mapGuidedRecoveryNotifications({ schema_version: 1, unread_count: 1, items: [item] })).toEqual({
      unreadCount: 1,
      items: [{ jobId, planId, outcome: "canceled", createdAt: Date.parse("2026-12-01T08:00:00Z") }],
    });
  });

  it.each([
    ["an added field", { schema_version: 1, unread_count: 1, items: [{ ...item, path: "/srv" }] }],
    ["a repeated job", { schema_version: 1, unread_count: 2, items: [item, item] }],
    ["a non-UTC time", { schema_version: 1, unread_count: 1, items: [{ ...item, created_at: "2026-12-01 08:00:00" }] }],
    ["a non-opaque plan", { schema_version: 1, unread_count: 1, items: [{ ...item, plan_id: "../x" }] }],
    ["another schema", { schema_version: 2, unread_count: 0, items: [] }],
  ])("rejects %s as a read failure", (_name, value) => {
    expect(() => mapGuidedRecoveryNotifications(value)).toThrow(GuidedRecoveryNotificationsUnavailableError);
  });

  it("links to the exact guided recovery job", () => {
    expect(guidedRecoveryNotificationHref({ planId, jobId }))
      .toBe(`/app/backups/recovery?planId=${planId}&jobId=${jobId}&guided=1`);
  });
});
