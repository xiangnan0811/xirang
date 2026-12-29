import { afterEach, describe, expect, it, vi } from "vitest";
import { http, HttpResponse } from "msw";
import { lookupRecoveryPlan } from "@/lib/api/backup-recovery-api";
import { bumpAuthSessionGeneration, RECOVERY_PLAN_REQUESTS_KEY } from "@/lib/api/core";
import { server } from "@/test/mocks/server";
import { forgetPlan, pendingPlan, rememberPlan } from "./recovery-plan-requests";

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
