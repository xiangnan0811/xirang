import { afterEach, describe, expect, it, vi } from "vitest";
import { http, HttpResponse } from "msw";
import { lookupRecoveryPlan } from "@/lib/api/backup-recovery-api";
import { bumpAuthSessionGeneration, RECOVERY_PLAN_REQUESTS_KEY } from "@/lib/api/core";
import { server } from "@/test/mocks/server";
import { forgetPlan, markSplitRefused, matchesSplitRefusal, pendingPlan, rememberPlan } from "./recovery-plan-requests";
import { readReceipt } from "./plan-receipt-read";

const source = { recoveryPointId: "1".repeat(32), repositoryId: "2".repeat(32), catalogGenerationId: "3".repeat(32) };
const key = "original-plan-request-key";

describe("recovery plan requests", () => {
  afterEach(() => { vi.useRealTimers(); bumpAuthSessionGeneration(); });

  it("isolates concurrent requests and does not let a late response erase a newer request", () => {
    const first = rememberPlan(7, "guided", key, source);
    const second = rememberPlan(7, "controlled", key, source);
    const other = rememberPlan(7, "guided", key + "-2", { ...source, recoveryPointId: "4".repeat(32) });
    expect(pendingPlan(8, "guided", source.recoveryPointId)).toBeUndefined();
    forgetPlan(first);
    const replacement = rememberPlan(7, "guided", key + "-3", source);
    forgetPlan(first);
    expect(pendingPlan(7, "controlled", source.recoveryPointId)).toBe(second);
    expect(pendingPlan(7, "guided", other.recoveryPointId)).toBe(other);
    expect(pendingPlan(7, "guided", source.recoveryPointId)).toBe(replacement);
    bumpAuthSessionGeneration();
    bumpAuthSessionGeneration();
    expect(pendingPlan(7, "guided", source.recoveryPointId)).toBeUndefined();
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
  });

  it.each(["matching", "omitted", "node", "directory", "app-omitted", "app-parent", "preflight", "preflight-app"])(
    "binds a lost split plan to its original targets without storing paths (%s)",
    async (mode) => {
      const appPath = "/srv/old/shop";
      const databaseTarget = { targetNodeId: 42, absoluteDestination: "/srv/private/postgres" };
      const handle = rememberPlan(7, "guided", key, source, true, databaseTarget, appPath);
      const stored = JSON.parse(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY) ?? "[]");
      expect(stored).toEqual([{ ...source, key, owner: 7, kind: "guided", direct: true, split: true, expires: handle.expires }]);
      expect(JSON.stringify(stored)).not.toContain(appPath);
      expect(JSON.stringify(stored)).not.toContain(databaseTarget.absoluteDestination);
      const id = "5".repeat(32);
      const targetFields = {
        absolute_destination: appPath,
        database_target_node_id: databaseTarget.targetNodeId,
        database_absolute_destination: databaseTarget.absoluteDestination,
      };
      const ok = (data: unknown) => HttpResponse.json({ code: 200, message: "ok", data });
      const writes = vi.fn();
      server.use(
        http.get("/api/v1/recovery-plan-receipts/guided/:point", () => ok({
          schema_version: 1, kind: "guided", recovery_point_id: source.recoveryPointId, plan_id: id,
        })),
        http.get(`/api/v1/recovery-plans/${id}`, () => ok({
          schema_version: 1, id, state: "draft", revision: "1", repository_id: source.repositoryId,
          recovery_point_id: source.recoveryPointId, target_mode: "isolated", target_node_id: 9, target_root_id: "g-root",
          conflict_policy: "fail_on_conflict", security_decision: "allow_clean", selection_digest: "a".repeat(64),
          operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64), estimated_items: 3, estimated_bytes: 2048,
          created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:00:00Z",
          ...(mode === "omitted" ? {} : targetFields),
          ...(mode === "node" ? { database_target_node_id: 43 } : {}),
          ...(mode === "directory" ? { database_absolute_destination: "/srv/different" } : {}),
          ...(mode === "app-omitted" ? { absolute_destination: undefined } : {}),
          ...(mode === "app-parent" ? { absolute_destination: "/srv/new/shop" } : {}),
        })),
        http.get(`/api/v1/recovery-plans/${id}/guided-job`, () => ok({ schema_version: 1, plan_id: id, job_id: null })),
        http.get(`/api/v1/recovery-plans/${id}/guided-preflight`, () => ok({
          schema_version: 1, plan_id: id, plan_revision: "1", status: "draft", remaining_ms: 120000,
          ...(mode === "preflight" ? {} : targetFields),
          ...(mode === "preflight-app" ? { absolute_destination: "/srv/new/shop" } : {}),
        })),
        http.post("/api/v1/recovery-plans/*", () => { writes(); return HttpResponse.error(); }),
      );
      const receipt = await readReceipt("token", handle, new AbortController().signal, () => true);
      if (mode === "matching") {
        expect(receipt).toMatchObject({ status: "resume", plan: { id, absoluteDestination: appPath, databaseTarget } });
      } else {
        expect(receipt).toBeNull();
      }
      expect(writes).not.toHaveBeenCalled();
      expect(pendingPlan(7, "guided", source.recoveryPointId)).toBe(handle);
    },
  );

  it("persists only opaque split refusal identity without paths and blocks cross-plan reconciliation", async () => {
    const appPath = "/srv/old/shop";
    const databaseTarget = { targetNodeId: 42, absoluteDestination: "/srv/private/postgres" };
    const refusedPlanId = "5".repeat(32);
    const otherPlanId = "6".repeat(32);
    const handle = rememberPlan(7, "guided", key, source, true, databaseTarget, appPath);
    expect(markSplitRefused(handle, "/srv/bad", "2")).toBe(false);
    expect(markSplitRefused(handle, refusedPlanId, "0")).toBe(false);
    expect(markSplitRefused(handle, refusedPlanId, "2")).toBe(true);
    const stored = JSON.parse(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY) ?? "[]");
    expect(stored).toEqual([{
      ...source, key, owner: 7, kind: "guided", direct: true, split: true, expires: handle.expires,
      splitRefusedPlanId: refusedPlanId, splitRefusedRevision: "2",
    }]);
    expect(JSON.stringify(stored)).not.toContain(appPath);
    expect(JSON.stringify(stored)).not.toContain(databaseTarget.absoluteDestination);
    expect(matchesSplitRefusal(handle, { id: refusedPlanId, revision: "2" } as never)).toBe(true);
    expect(matchesSplitRefusal(handle, { id: refusedPlanId, revision: "3" } as never)).toBe(false);

    server.use(
      http.get("/api/v1/recovery-plan-receipts/guided/:point", () => HttpResponse.json({
        code: 200, message: "ok", data: {
          schema_version: 1, kind: "guided", recovery_point_id: source.recoveryPointId, plan_id: otherPlanId,
        },
      })),
    );
    expect(await readReceipt("token", handle, new AbortController().signal, () => true)).toBeNull();
  });

  it("drops malformed or path-bearing split refusal handles when loading storage", async () => {
    const expires = Date.now() + 60_000;
    const base = { ...source, key, owner: 7, kind: "guided", direct: true, split: true, expires };
    for (const bad of [
      { ...base, splitRefusedPlanId: "5".repeat(32) },
      { ...base, splitRefusedRevision: "2" },
      { ...base, splitRefusedPlanId: "/srv/old/shop", splitRefusedRevision: "2" },
      { ...base, split: undefined, splitRefusedPlanId: "5".repeat(32), splitRefusedRevision: "2" },
    ]) {
      sessionStorage.setItem(RECOVERY_PLAN_REQUESTS_KEY, JSON.stringify([bad]));
      // Re-import after resetModules to exercise module-load parsing of sessionStorage.
      vi.resetModules();
      const reloaded = await import("./recovery-plan-requests");
      expect(reloaded.pendingPlan(7, "guided", source.recoveryPointId)).toBeUndefined();
      expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBe("[]");
    }
  });

  it.each(["present", "missing"])("reconstructs split paths only from authoritative GET after refresh (%s)", async (mode) => {
    const appPath = "/srv/old/shop";
    const dbPath = "/srv/db/orders";
    const id = "5".repeat(32);
    const expires = Date.now() + 60_000;
    sessionStorage.setItem(RECOVERY_PLAN_REQUESTS_KEY, JSON.stringify([{
      ...source, key, owner: 7, kind: "guided", direct: true, split: true, expires,
    }]));
    // Re-import after resetModules so in-memory WeakMaps are empty, matching a browser reload.
    vi.resetModules();
    const reloaded = await import("./recovery-plan-requests");
    const reader = await import("./plan-receipt-read");
    const handle = reloaded.pendingPlan(7, "guided", source.recoveryPointId)!;
    expect(handle).toBeDefined();
    const ok = (data: unknown) => HttpResponse.json({ code: 200, message: "ok", data });
    server.use(
      http.get("/api/v1/recovery-plan-receipts/guided/:point", () => ok({
        schema_version: 1, kind: "guided", recovery_point_id: source.recoveryPointId, plan_id: id,
      })),
      http.get(`/api/v1/recovery-plans/${id}`, () => ok({
        schema_version: 1, id, state: "preflight_ready", revision: "2", repository_id: source.repositoryId,
        recovery_point_id: source.recoveryPointId, target_mode: "isolated", target_node_id: 9, target_root_id: "g-root",
        conflict_policy: "fail_on_conflict", security_decision: "allow_clean", selection_digest: "a".repeat(64),
        operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64), estimated_items: 3, estimated_bytes: 2048,
        created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:00:00Z",
        ...(mode === "present" ? { absolute_destination: appPath } : {}),
        database_target_node_id: 12,
        database_absolute_destination: dbPath,
      })),
      http.get(`/api/v1/recovery-plans/${id}/guided-job`, () => ok({ schema_version: 1, plan_id: id, job_id: null })),
      http.get(`/api/v1/recovery-plans/${id}/guided-preflight`, () => ok({
        schema_version: 1, plan_id: id, plan_revision: "2", status: "ready", preflight_id: id, remaining_ms: 120_000,
        ...(mode === "present" ? { absolute_destination: appPath } : {}),
        database_target_node_id: 12,
        database_absolute_destination: dbPath,
      })),
    );
    const receipt = await reader.readReceipt("token", handle, new AbortController().signal, () => true);
    if (mode === "present") {
      expect(receipt).toMatchObject({
        status: "resume",
        plan: { id, absoluteDestination: appPath, databaseTarget: { targetNodeId: 12, absoluteDestination: dbPath } },
      });
    } else {
      expect(receipt).toBeNull();
    }
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).not.toContain(appPath);
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).not.toContain(dbPath);
  });

  it("does not extend expiry on a read", () => {
    vi.useFakeTimers();
    const item = rememberPlan(7, "controlled", key, source);
    vi.setSystemTime(item.expires - 1);
    expect(pendingPlan(7, "controlled", source.recoveryPointId)).toBe(item);
    vi.setSystemTime(item.expires);
    expect(pendingPlan(7, "controlled", source.recoveryPointId)).toBeUndefined();
  });

  it.each([{ kind: "controlled" }, { recovery_point_id: "4".repeat(32) }, { plan_id: "invalid" }, { extra: true }])(
    "rejects unbound receipt %o", async (change) => {
      server.use(http.get("/api/v1/recovery-plan-receipts/guided/:id", () => HttpResponse.json({
        schema_version: 1, kind: "guided", recovery_point_id: source.recoveryPointId, plan_id: "5".repeat(32), ...change,
      })));
      expect(await lookupRecoveryPlan("token", "guided", source.recoveryPointId, key, new AbortController().signal)).toBeNull();
    });
});
