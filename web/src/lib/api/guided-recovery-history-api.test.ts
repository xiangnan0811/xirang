import { describe, expect, it } from "vitest";

import type { RequestOptions } from "./core";
import {
  createGuidedRecoveryHistoryApi,
  guidedHistorySearch,
  mapGuidedHistoryPage,
} from "./guided-recovery-history-api";

const jobId = "6".repeat(32);
const planId = "1".repeat(32);
const pointId = "3".repeat(32);

function rawItem(overrides: Record<string, unknown> = {}) {
  return {
    job_id: jobId, plan_id: planId, recovery_point_id: pointId, target_node_id: 9, state: "needs_attention",
    phase: "failed", created_at: "2026-12-12T15:20:52Z", updated_at: "2026-12-12T15:46:00.250Z",
    estimated_bytes: 4096, total_items: 7, completed_items: 7, bytes_written: 4096, files_published: true,
    start_requested: true, destination: "kuma-restored", task_id: 4, task_name: "Kuma", node_name: "nas-east",
    failure_code: "execution_timeout", ...overrides,
  };
}

function rawPage(items: unknown[], extra: Record<string, unknown> = {}) {
  return { schema_version: 1, active_count: 1, items, ...extra };
}

describe("guided recovery history wire", () => {
  it("maps a cross-device page with optional context, absolute destination and a continuation cursor", () => {
    const product = mapGuidedHistoryPage(rawPage(
      [rawItem({ absolute_destination: "/srv/apps/kuma-restored", added_by_newer_server: true })],
      { next_cursor: "eyJvIjoxfQ.c2ln" },
    ));
    expect(product).toEqual({
      status: "available",
      value: {
        activeCount: 1,
        nextCursor: "eyJvIjoxfQ.c2ln",
        items: [expect.objectContaining({
          jobId, planId, recoveryPointId: pointId, targetNodeId: 9, state: "needs_attention", phase: "failed",
          createdAt: Date.parse("2026-12-12T15:20:52Z"), updatedAt: Date.parse("2026-12-12T15:46:00.250Z"),
          filesPublished: true, startRequested: true, destination: "kuma-restored",
          absoluteDestination: "/srv/apps/kuma-restored", taskId: 4, taskName: "Kuma", nodeName: "nas-east",
          failureCode: "execution_timeout",
        })],
      },
    });
  });

  it("treats absent optional fields as unknown context, not as failures", () => {
    const { task_id: _task, task_name: _name, node_name: _node, failure_code: _code, ...bare } = rawItem({
      state: "running", phase: "awaiting_files", files_published: false, completed_items: 2,
    });
    const product = mapGuidedHistoryPage(rawPage([bare]));
    expect(product.status).toBe("available");
    if (product.status !== "available") return;
    expect(product.value.nextCursor).toBeNull();
    expect(product.value.items[0]).toMatchObject({
      taskId: null, taskName: null, nodeName: null,
      databaseTargetNodeId: null, databaseNodeName: null, failureCode: null,
    });
  });

  it("maps split target node fields with both name and ID-only fallback", () => {
    const secondJobId = "7".repeat(32);
    const product = mapGuidedHistoryPage(rawPage([
      rawItem({ database_target_node_id: 12, database_node_name: "pg-west" }),
      rawItem({ job_id: secondJobId, database_target_node_id: 15 }),
    ]));
    expect(product.status).toBe("available");
    if (product.status !== "available") return;
    expect(product.value.items[0]).toMatchObject({
      targetNodeId: 9, nodeName: "nas-east", databaseTargetNodeId: 12, databaseNodeName: "pg-west",
    });
    expect(product.value.items[1]).toMatchObject({
      targetNodeId: 9, nodeName: "nas-east", databaseTargetNodeId: 15, databaseNodeName: null,
    });
  });

  it("maps the latest readiness check beside the recorded failure", () => {
    const product = mapGuidedHistoryPage(rawPage([rawItem({
      failure_code: "readiness_timeout", guided_readiness: { status: "ready", checked_at: "2026-12-12T15:50:50Z" },
    })]));
    expect(product).toMatchObject({
      status: "available",
      value: { items: [{
        failureCode: "readiness_timeout",
        guidedReadiness: { status: "ready", checkedAt: Date.parse("2026-12-12T15:50:50Z") },
      }] },
    });
  });

  it.each([
    ["a non-opaque job id", { job_id: "../x" }],
    ["an unknown job state", { state: "exploded" }],
    ["an unknown delivery phase", { phase: "teleported" }],
    ["a local-offset timestamp", { created_at: "2026-12-12T15:20:52+08:00" }],
    ["an update before creation", { updated_at: "2026-12-12T15:00:00Z" }],
    ["more completed than total items", { completed_items: 8 }],
    ["an absolute destination naming another folder", { absolute_destination: "/srv/apps/other" }],
    ["a control character in a label", { node_name: "nas\u0007" }],
    ["a malformed failure code", { failure_code: "Timeout!" }],
    ["a non-positive node", { target_node_id: 0 }],
    ["a database target equal to the app target", { database_target_node_id: 9, database_node_name: "nas-east" }],
    ["a database node name without an id", { database_node_name: "pg-west" }],
    ["a database node name with a null id", { database_target_node_id: null, database_node_name: "pg-west" }],
    ["a non-positive database node id", { database_target_node_id: 0 }],
    ["a negative database node id", { database_target_node_id: -3 }],
    ["a string database node id", { database_target_node_id: "12" }],
    ["a fractional database node id", { database_target_node_id: 12.5 }],
    ["an empty database node name", { database_target_node_id: 12, database_node_name: "" }],
    ["a control character in database node name", { database_target_node_id: 12, database_node_name: "pg\u0007west" }],
    ["an unknown readiness status", { guided_readiness: { status: "healthy", checked_at: "2026-12-12T15:50:50Z" } }],
    ["a readiness check before the restore", { guided_readiness: { status: "ready", checked_at: "2026-12-12T15:00:00Z" } }],
    ["a readiness check of undelivered files", {
      files_published: false, guided_readiness: { status: "ready", checked_at: "2026-12-12T15:50:50Z" },
    }],
  ])("rejects the whole page for %s", (_label, overrides) => {
    expect(mapGuidedHistoryPage(rawPage([rawItem(overrides)])).status).toBe("unavailable");
  });

  it("rejects duplicate rows, other schema versions and malformed cursors", () => {
    expect(mapGuidedHistoryPage(rawPage([rawItem(), rawItem()])).status).toBe("unavailable");
    expect(mapGuidedHistoryPage({ ...rawPage([]), schema_version: 2 }).status).toBe("unavailable");
    expect(mapGuidedHistoryPage(rawPage([], { next_cursor: "a b" })).status).toBe("unavailable");
    expect(mapGuidedHistoryPage(rawPage([], { active_count: -1 })).status).toBe("unavailable");
  });

  it("loads archived nodes, preserves duplicate names ordered by id and drops malformed rows", async () => {
    const calls: string[] = [];
    const api = createGuidedRecoveryHistoryApi(async (path) => {
      calls.push(path);
      return [
        { id: 12, name: "shared", archived: true },
        { id: 9, name: "shared", archived: false },
        { id: 9, name: "shared", archived: true },
        { id: 3, name: "alpha" },
        { id: 0, name: "bad-id" },
        { id: 4, name: "bad\u0000name" },
        { id: 5, name: "bad-archived", archived: "yes" },
      ];
    });
    const nodes = await api.listNodes("session-token");
    expect(calls).toEqual(["/nodes?include_archived=true"]);
    expect(nodes).toEqual([
      { id: 3, name: "alpha" },
      { id: 9, name: "shared" },
      { id: 12, name: "shared", archived: true },
    ]);

    const broken = createGuidedRecoveryHistoryApi(async () => ({ items: [] }));
    await expect(broken.listNodes("session-token")).rejects.toThrow("invalid nodes response");
  });

  it("encodes every filter, sends UTC instants and repeats the identical query with the cursor", async () => {
    const calls: Array<{ path: string; options?: RequestOptions }> = [];
    const api = createGuidedRecoveryHistoryApi(async (path, options) => {
      calls.push({ path, options });
      return rawPage([]);
    });
    const query = {
      status: "history" as const, targetNodeId: 9, recoveryPointId: pointId, taskId: 4,
      from: new Date(Date.UTC(2026, 11, 1, 0, 0, 0, 500)), to: new Date(Date.UTC(2026, 11, 12, 23, 59, 59)),
      q: "  kuma 恢复 ", limit: 25,
    };
    await api.listJobs("session-token", query);
    await api.listJobs("session-token", { ...query, cursor: "abc.def" });

    const first = new URLSearchParams(calls[0].path.split("?")[1]);
    expect(calls[0].path.startsWith("/recovery-jobs?")).toBe(true);
    expect(calls[0].options?.token).toBe("session-token");
    expect(calls[0].options?.method).toBeUndefined();
    expect(Object.fromEntries(first)).toEqual({
      status: "history", limit: "25", target_node_id: "9", recovery_point_id: pointId, task_id: "4",
      from: "2026-12-01T00:00:00Z", to: "2026-12-12T23:59:59Z", q: "kuma 恢复",
    });
    const second = new URLSearchParams(calls[1].path.split("?")[1]);
    expect(second.get("cursor")).toBe("abc.def");
    second.delete("cursor");
    expect(second.toString()).toBe(first.toString());
  });

  it.each([
    ["an inverted range", { from: new Date(Date.UTC(2026, 11, 2)), to: new Date(Date.UTC(2026, 11, 1)) }],
    ["an over-long search", { q: "恢".repeat(43) }],
    ["a non-opaque point", { recoveryPointId: "../etc" }],
    ["an out-of-range page size", { limit: 101 }],
  ])("refuses to send %s", (_label, overrides) => {
    expect(() => guidedHistorySearch({ status: "all", ...overrides })).toThrow();
  });
});
