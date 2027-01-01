import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";

import { server } from "@/test/mocks/server";

import { ApiError, isStepUpRequiredError, type RequestOptions } from "./core";
import type { RecoveryPlan } from "./backup-recovery-api";
import { guidedAbsoluteDestinationProblem, isGuidedDestination } from "./guided-destination";
import {
  createGuidedRecoveryApi,
  mapGuidedDelivery,
  mapGuidedLaunchOptions,
  readGuidedPreflight,
  type GuidedIntentInput,
} from "./guided-recovery-api";

const API = "/api/v1";
const token = "session-token";
const planId = "1".repeat(32);
const repositoryId = "2".repeat(32);
const recoveryPointId = "3".repeat(32);
const catalogGenerationId = "4".repeat(32);
const preflightId = "5".repeat(32);
const jobId = "6".repeat(32);
const entryId = "7".repeat(64);
const intentDigest = "8".repeat(64);
const idempotencyKey = "guided-key-0001-abcdef";
const proof = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl";

const source = { repositoryId, recoveryPointId, catalogGenerationId };
const intentInput: GuidedIntentInput = {
  planId, expectedPlanRevision: "3", preflightId, destination: "restored/uptime-kuma",
  startAfterRestore: true, idempotencyKey,
};
const ok = (data: unknown, status = 200) => HttpResponse.json({ code: status, message: "ok", data }, { status });

interface Captured {
  method: string;
  path: string;
  headers: Headers;
  body: unknown;
}

/** Serves one route and records every request it receives, including headers and parsed JSON. */
function serve(method: "get" | "post", path: string, respond: () => Response | Promise<Response>) {
  const calls: Captured[] = [];
  server.use(http[method](`${API}${path}`, async ({ request }) => {
    const text = await request.text();
    calls.push({
      method: request.method, path: new URL(request.url).pathname, headers: request.headers,
      body: text ? JSON.parse(text) : undefined,
    });
    return respond();
  }));
  return calls;
}

function rawPlan(overrides: Record<string, unknown> = {}) {
  return {
    schema_version: 1, id: planId, state: "draft", revision: "1", repository_id: repositoryId,
    recovery_point_id: recoveryPointId, target_mode: "isolated", target_node_id: 9, target_root_id: "restore-root",
    conflict_policy: "fail_on_conflict", security_decision: "allow_clean", selection_digest: "a".repeat(64),
    operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64), estimated_items: 3,
    estimated_bytes: 2048, created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:00:00Z",
    ...overrides,
  };
}

function rawDelivery(overrides: Record<string, unknown> = {}) {
  return {
    schema_version: 1, job_id: jobId, phase: "checking", files_published: true, start_requested: true,
    destination: "restored/uptime-kuma", ...overrides,
  };
}

describe("guided launch options", () => {
  it("omits entry_ids for a whole point and sends exactly the chosen entries otherwise", async () => {
    const calls = serve("post", "/recovery-plans/guided/launch-options",
      () => ok({ schema_version: 1, status: "supported", method: "docker_compose" }));
    const api = createGuidedRecoveryApi();

    await expect(api.getLaunchOptions(token, source)).resolves.toEqual({
      status: "available", value: { status: "supported", method: "docker_compose" },
    });
    await api.getLaunchOptions(token, { ...source, entryIds: [entryId] });

    expect(calls.map((call) => call.body)).toEqual([
      { schema_version: 1, repository_id: repositoryId, recovery_point_id: recoveryPointId, catalog_generation_id: catalogGenerationId },
      {
        schema_version: 1, repository_id: repositoryId, recovery_point_id: recoveryPointId,
        catalog_generation_id: catalogGenerationId, entry_ids: [entryId],
      },
    ]);
    expect(calls[0].headers.get("authorization")).toBe(`Bearer ${token}`);
    expect(calls[0].headers.get("idempotency-key")).toBeNull();
    expect(calls[0].headers.get("x-xirang-step-up")).toBeNull();
  });

  it("rejects empty, duplicate or non-canonical sources before sending", async () => {
    const calls = serve("post", "/recovery-plans/guided/launch-options", () => ok({}));
    const api = createGuidedRecoveryApi();
    for (const input of [
      { ...source, entryIds: [] },
      { ...source, entryIds: [entryId, entryId] },
      { ...source, entryIds: [entryId.toUpperCase().replace(/7/g, "A")] },
      { ...source, repositoryId: repositoryId.replace(/2/g, "A") },
      { ...source, catalogGenerationId: "" },
    ]) {
      await expect(api.getLaunchOptions(token, input)).rejects.toThrow("invalid guided recovery request");
    }
    expect(calls).toHaveLength(0);
  });

  it("only accepts the closed status/method combinations", () => {
    expect(mapGuidedLaunchOptions({ schema_version: 1, status: "unrecognized" }))
      .toEqual({ status: "available", value: { status: "unrecognized" } });
    expect(mapGuidedLaunchOptions({ schema_version: 1, status: "unsupported" }))
      .toEqual({ status: "available", value: { status: "unsupported", method: null } });
    expect(mapGuidedLaunchOptions({ schema_version: 1, status: "supported", method: "postgres_cluster" }))
      .toEqual({ status: "available", value: { status: "supported", method: "postgres_cluster" } });
    expect(mapGuidedLaunchOptions({ schema_version: 1, status: "unsupported", method: "docker_compose" }))
      .toEqual({ status: "available", value: { status: "unsupported", method: "docker_compose" } });
    for (const raw of [
      { schema_version: 1, status: "supported" },
      { schema_version: 1, status: "unsupported", method: "postgres_cluster" },
      { schema_version: 1, status: "unrecognized", method: "docker_compose" },
      { schema_version: 1, status: "unrecognized", method: "postgres_cluster" },
      { schema_version: 1, status: "supported", method: "podman" },
      { schema_version: 1, status: "supported", method: "postgres_cluster", reason: "manifest" },
      { schema_version: 1, status: "maybe" },
      { schema_version: 2, status: "unrecognized" },
      { schema_version: 1, status: "supported", method: "docker_compose", reason: "manifest" },
      null,
    ]) {
      expect(mapGuidedLaunchOptions(raw)).toEqual({ status: "unavailable", reason: "invalid_product" });
    }
  });
});

describe("guided plan creation", () => {
  const input = { ...source, targetNodeId: 9, targetRootId: "restore-root", idempotencyKey };

  it("sends source plus target with the idempotency key and maps the plan view", async () => {
    const calls = serve("post", "/recovery-plans/guided", () => ok(rawPlan(), 201));
    const result = await createGuidedRecoveryApi().createPlan(token, input);

    expect(result.status === "available" && result.value).toMatchObject({
      id: planId, targetMode: "isolated", conflictPolicy: "fail_on_conflict", targetRootId: "restore-root",
    });
    expect(calls).toHaveLength(1);
    expect(calls[0].body).toEqual({
      schema_version: 1, repository_id: repositoryId, recovery_point_id: recoveryPointId,
      catalog_generation_id: catalogGenerationId, target_node_id: 9, target_root_id: "restore-root",
    });
    expect(calls[0].headers.get("idempotency-key")).toBe(idempotencyKey);
    expect(calls[0].headers.get("x-xirang-step-up")).toBeNull();
  });

  it.each([
    ["another repository", { repository_id: "9".repeat(32) }],
    ["another target root", { target_root_id: "other-root" }],
    ["another node", { target_node_id: 10 }],
    ["in-place mode", { target_mode: "in_place" }],
    ["a leaked field", { destination_path: "/srv/data" }],
  ])("treats a plan for %s as unavailable", async (_label, overrides) => {
    serve("post", "/recovery-plans/guided", () => ok(rawPlan(overrides), 201));
    await expect(createGuidedRecoveryApi().createPlan(token, input))
      .resolves.toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("rejects invalid targets and keys before sending", async () => {
    const calls = serve("post", "/recovery-plans/guided", () => ok(rawPlan(), 201));
    const api = createGuidedRecoveryApi();
    for (const bad of [
      { targetNodeId: 0 }, { targetNodeId: 1.5 }, { targetRootId: " root" }, { targetRootId: "r".repeat(33) },
      { idempotencyKey: "short" }, { idempotencyKey: "has space in it 123" }, { idempotencyKey: "slash/key/0123456789" },
    ]) {
      await expect(api.createPlan(token, { ...input, ...bad })).rejects.toThrow("invalid guided recovery request");
    }
    expect(calls).toHaveLength(0);
  });

  it("plans by path with only the absolute destination and accepts the server-issued opaque root", async () => {
    const calls = serve("post", "/recovery-plans/guided", () => ok(rawPlan({ target_root_id: "g-5f1c2a" }), 201));
    const result = await createGuidedRecoveryApi().createPlan(token, {
      ...source, targetNodeId: 9, absoluteDestination: "/opt/kuma-restored", idempotencyKey,
    });

    expect(result.status === "available" && result.value).toMatchObject({ id: planId, targetRootId: "g-5f1c2a" });
    expect(calls[0].body).toEqual({
      schema_version: 1, repository_id: repositoryId, recovery_point_id: recoveryPointId,
      catalog_generation_id: catalogGenerationId, target_node_id: 9, absolute_destination: "/opt/kuma-restored",
    });
  });

  it("never sends both targets, neither, or a path the server would have to clean", async () => {
    const calls = serve("post", "/recovery-plans/guided", () => ok(rawPlan(), 201));
    const api = createGuidedRecoveryApi();
    const base = { ...source, targetNodeId: 9, idempotencyKey };
    const bad = [
      { ...base, targetRootId: "restore-root", absoluteDestination: "/opt/kuma-restored" },
      base,
      ...["/kuma-restored", "/opt/kuma-restored/", "/opt//kuma", "/opt/./kuma", "opt/kuma", "/opt/jobs"]
        .map((absoluteDestination) => ({ ...base, absoluteDestination })),
    ];
    for (const input of bad) {
      await expect(api.createPlan(token, input as never)).rejects.toThrow("invalid guided recovery request");
    }
    expect(calls).toHaveLength(0);
  });

  it("decodes the closed scan-pending product and sends the same request and key each time", async () => {
    let reads = 0;
    const calls = serve("post", "/recovery-plans/guided", () => {
      reads += 1;
      return reads === 1
        ? HttpResponse.json(
          { code: 202, message: "ok", data: { schema_version: 1, status: "scan_pending", poll_after_seconds: 5 } },
          { status: 202, headers: { "Retry-After": "5" } },
        )
        : ok(rawPlan(), 201);
    });
    const api = createGuidedRecoveryApi();

    await expect(api.createPlan(token, input)).resolves.toEqual({ status: "scan_pending", pollAfterSeconds: 5 });
    const created = await api.createPlan(token, input);

    expect(created.status === "available" && created.value.id).toBe(planId);
    expect(calls).toHaveLength(2);
    expect(calls[1]!.body).toEqual(calls[0]!.body);
    expect(calls.map((call) => call.headers.get("idempotency-key"))).toEqual([idempotencyKey, idempotencyKey]);
  });

  it.each([
    ["a zero interval", { poll_after_seconds: 0 }],
    ["an interval above 30 seconds", { poll_after_seconds: 31 }],
    ["a fractional interval", { poll_after_seconds: 5.5 }],
    ["a string interval", { poll_after_seconds: "5" }],
    ["a missing interval", { poll_after_seconds: undefined }],
    ["another schema version", { schema_version: 2 }],
    ["a leaked identifier", { job_id: jobId }],
    ["plan fields", rawPlan()],
  ])("treats a scan-pending product with %s as unavailable", async (_label, overrides) => {
    serve("post", "/recovery-plans/guided", () =>
      ok({ schema_version: 1, status: "scan_pending", poll_after_seconds: 5, ...overrides }, 202));
    await expect(createGuidedRecoveryApi().createPlan(token, input))
      .resolves.toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("never reads a legacy 503 as a pending scan", async () => {
    serve("post", "/recovery-plans/guided", () =>
      HttpResponse.json({ code: 503, message: "unavailable" }, { status: 503, headers: { "Retry-After": "5" } }));
    await expect(createGuidedRecoveryApi().createPlan(token, input)).rejects.toMatchObject({ status: 503 });
  });
});

describe("guided absolute destination", () => {
  it.each([
    ["/opt/kuma-restored", null],
    ["/srv/apps/uptime kuma", null],
    ["", "empty"],
    ["opt/kuma-restored", "relative"],
    [" /opt/kuma", "relative"],
    ["/opt\\kuma", "characters"],
    ["/opt/ku\u0007ma", "characters"],
    ["/opt/ku\u0085ma", "characters"],
    ["/opt/kuma\uD800", "characters"],
    ["/opt/kuma-restored/", "trailing"],
    ["/", "top_level"],
    ["/kuma-restored", "top_level"],
    ["/opt//kuma", "segments"],
    ["/opt/./kuma", "segments"],
    ["/opt/../kuma", "segments"],
    [`/opt/${"a".repeat(256)}`, "too_long"],
    [`/${"a/".repeat(2100)}kuma`, "too_long"],
    ["/opt/jobs", "reserved"],
    ["/opt/.xirang-guided-jobs", "reserved"],
    ["/opt/.xirang-guided-jobs/kuma", "workspace"],
    ["/.xirang-guided-jobs/kuma", "workspace"],
    ["/srv/.xirang-guided-jobs/0123456789abcdef0123456789abcdef/kuma", "workspace"],
    ["/srv/jobs/kuma", null],
    ["/srv/.xirang-guided-jobs-old/kuma", null],
    ["/opt/C:kuma", "invalid"],
  ] as const)("classifies %j as %s", (value, problem) => {
    expect(guidedAbsoluteDestinationProblem(value)).toBe(problem);
  });
});

describe("guided readiness recheck", () => {
  it("posts an empty body once without idempotency or step-up and maps the result", async () => {
    const calls = serve("post", `/recovery-jobs/${jobId}/recheck`,
      () => ok({ schema_version: 1, checked_at: "2026-12-13T08:00:00Z", status: "ready" }));
    await expect(createGuidedRecoveryApi().recheck(token, jobId)).resolves.toEqual({
      status: "available", value: { checkedAt: Date.parse("2026-12-13T08:00:00Z"), status: "ready" },
    });
    expect(calls).toHaveLength(1);
    expect(calls[0].body).toEqual({});
    expect(calls[0].headers.get("idempotency-key")).toBeNull();
    expect(calls[0].headers.get("x-xirang-step-up")).toBeNull();
  });

  it.each([
    ["an unknown status", { schema_version: 1, checked_at: "2026-12-13T08:00:00Z", status: "healthy" }],
    ["a local time", { schema_version: 1, checked_at: "2026-12-13T08:00:00+08:00", status: "ready" }],
    ["an extra key", { schema_version: 1, checked_at: "2026-12-13T08:00:00Z", status: "ready", output: "ok" }],
  ])("treats a recheck with %s as unconfirmed", async (_label, data) => {
    serve("post", `/recovery-jobs/${jobId}/recheck`, () => ok(data));
    await expect(createGuidedRecoveryApi().recheck(token, jobId))
      .resolves.toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("surfaces an ineligible recheck as an ApiError without retrying", async () => {
    const calls = serve("post", `/recovery-jobs/${jobId}/recheck`,
      () => HttpResponse.json({ code: 409, message: "conflict" }, { status: 409 }));
    await expect(createGuidedRecoveryApi().recheck(token, jobId)).rejects.toMatchObject({ status: 409 });
    expect(calls).toHaveLength(1);
  });
});

describe("guided intent and start", () => {
  it("sends an explicit management choice on both Intent and Start, and omits it by default", async () => {
    const intentCalls = serve("post", `/recovery-plans/${planId}/guided-intent`,
      () => ok({ schema_version: 1, intent_digest: intentDigest }));
    const startCalls = serve("post", `/recovery-plans/${planId}/guided-start`,
      () => ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 201));
    const api = createGuidedRecoveryApi();

    await api.requestIntent(token, { ...intentInput, management: "compose" });
    await api.start(token, { ...intentInput, management: "compose", proof });
    await api.requestIntent(token, intentInput);

    expect(intentCalls[0].body).toMatchObject({ management: "compose" });
    expect(startCalls[0].body).toEqual(intentCalls[0].body);
    expect(intentCalls[1].body).not.toHaveProperty("management");
  });

  it("rejects Compose management without a start, or an unknown management, before sending", async () => {
    const calls = serve("post", `/recovery-plans/${planId}/guided-intent`, () => ok({}));
    const api = createGuidedRecoveryApi();
    await expect(api.requestIntent(token, { ...intentInput, startAfterRestore: false, management: "compose" }))
      .rejects.toThrow("invalid guided recovery request");
    await expect(api.requestIntent(token, { ...intentInput, management: "podman" as never }))
      .rejects.toThrow("invalid guided recovery request");
    expect(calls).toHaveLength(0);
  });

  it("sends database_scope identically on Intent and Start for compose starts and omits it by default", async () => {
    const intentCalls = serve("post", `/recovery-plans/${planId}/guided-intent`,
      () => ok({ schema_version: 1, intent_digest: intentDigest }));
    const startCalls = serve("post", `/recovery-plans/${planId}/guided-start`,
      () => ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 201));
    const api = createGuidedRecoveryApi();

    for (const databaseScope of ["database", "cluster"] as const) {
      await api.requestIntent(token, { ...intentInput, management: "compose", databaseScope });
      await api.start(token, { ...intentInput, management: "compose", databaseScope, proof });
    }
    await api.requestIntent(token, { ...intentInput, management: "compose" });

    expect(intentCalls[0].body).toMatchObject({ management: "compose", database_scope: "database" });
    expect(startCalls[0].body).toEqual(intentCalls[0].body);
    expect(intentCalls[1].body).toMatchObject({ management: "compose", database_scope: "cluster" });
    expect(startCalls[1].body).toEqual(intentCalls[1].body);
    expect(intentCalls[2].body).not.toHaveProperty("database_scope");
  });

  it("sends legacy cluster import identically on Intent and Start without starting or setting management", async () => {
    const intentCalls = serve("post", `/recovery-plans/${planId}/guided-intent`,
      () => ok({ schema_version: 1, intent_digest: intentDigest }));
    const startCalls = serve("post", `/recovery-plans/${planId}/guided-start`,
      () => ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 201));
    const api = createGuidedRecoveryApi();

    const clusterOnly = { ...intentInput, startAfterRestore: false, databaseScope: "cluster" as const };
    await api.requestIntent(token, clusterOnly);
    await api.start(token, { ...clusterOnly, proof });

    expect(intentCalls[0].body).toEqual({
      schema_version: 1,
      expected_plan_revision: intentInput.expectedPlanRevision,
      preflight_id: preflightId,
      destination: intentInput.destination,
      start_after_restore: false,
      database_scope: "cluster",
    });
    expect(intentCalls[0].body).not.toHaveProperty("management");
    expect(startCalls[0].body).toEqual(intentCalls[0].body);
  });

  it("rejects invalid databaseScope, startAfterRestore and management combinations", async () => {
    const intentCalls = serve("post", `/recovery-plans/${planId}/guided-intent`, () => ok({}));
    const startCalls = serve("post", `/recovery-plans/${planId}/guided-start`, () => ok({}));
    const api = createGuidedRecoveryApi();
    for (const bad of [
      { ...intentInput, databaseScope: "database" as const },
      { ...intentInput, databaseScope: "cluster" as const },
      { ...intentInput, management: "engine" as const, databaseScope: "database" as const },
      { ...intentInput, management: "engine" as const, databaseScope: "cluster" as const },
      { ...intentInput, startAfterRestore: false, databaseScope: "database" as const },
      { ...intentInput, startAfterRestore: false, management: "engine" as const, databaseScope: "cluster" as const },
      { ...intentInput, startAfterRestore: false, management: "compose" as const, databaseScope: "cluster" as const },
      { ...intentInput, startAfterRestore: false, management: "compose" as const, databaseScope: "database" as const },
      { ...intentInput, management: "compose" as const, databaseScope: "schema" as never },
      { ...intentInput, startAfterRestore: false, databaseScope: "schema" as never },
    ]) {
      await expect(api.requestIntent(token, bad)).rejects.toThrow("invalid guided recovery request");
      await expect(api.start(token, { ...bad, proof })).rejects.toThrow("invalid guided recovery request");
    }
    expect(intentCalls).toHaveLength(0);
    expect(startCalls).toHaveLength(0);
  });

  it("binds Start to the identical body and key as Intent and sends the proof only on Start", async () => {
    const intentCalls = serve("post", `/recovery-plans/${planId}/guided-intent`,
      () => ok({ schema_version: 1, intent_digest: intentDigest }));
    const startCalls = serve("post", `/recovery-plans/${planId}/guided-start`,
      () => ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 201));
    const api = createGuidedRecoveryApi();

    await expect(api.requestIntent(token, intentInput))
      .resolves.toEqual({ status: "available", value: { intentDigest } });
    await expect(api.start(token, { ...intentInput, proof }))
      .resolves.toEqual({ status: "available", value: { planId, jobId, replay: false } });

    expect(intentCalls[0].body).toEqual({
      schema_version: 1, expected_plan_revision: "3", preflight_id: preflightId,
      destination: "restored/uptime-kuma", start_after_restore: true,
    });
    expect(startCalls[0].body).toEqual(intentCalls[0].body);
    expect(intentCalls[0].headers.get("idempotency-key")).toBe(idempotencyKey);
    expect(startCalls[0].headers.get("idempotency-key")).toBe(idempotencyKey);
    expect(intentCalls[0].headers.get("x-xirang-step-up")).toBeNull();
    expect(startCalls[0].headers.get("x-xirang-step-up")).toBe(proof);
  });

  it("sends start_after_restore=false verbatim", async () => {
    const calls = serve("post", `/recovery-plans/${planId}/guided-intent`,
      () => ok({ schema_version: 1, intent_digest: intentDigest }));
    await createGuidedRecoveryApi().requestIntent(token, { ...intentInput, startAfterRestore: false });
    expect(calls[0].body).toMatchObject({ start_after_restore: false });
  });

  it("hands the session-expiry return to the requester for Start only, never on the wire", async () => {
    const sessionExpiryReturn = { at: `/app/backups/recovery?planId=${planId}&guided=1`, path: "/app/backups/data" };
    const seen: Array<{ path: string; options: RequestOptions | undefined }> = [];
    const api = createGuidedRecoveryApi(async (path, options) => {
      seen.push({ path, options });
      return path.endsWith("/guided-intent")
        ? { schema_version: 1, intent_digest: intentDigest }
        : { schema_version: 1, plan_id: planId, job_id: jobId, replay: false };
    });
    const startInput = { ...intentInput, proof, sessionExpiryReturn };

    await api.requestIntent(token, startInput);
    await api.start(token, startInput);
    await api.start(token, { ...intentInput, proof });

    expect(seen.map(({ options }) => options?.sessionExpiryReturn)).toEqual([undefined, sessionExpiryReturn, undefined]);
    expect(seen[0].options).not.toHaveProperty("sessionExpiryReturn");
    expect(seen[2].options).not.toHaveProperty("sessionExpiryReturn");
    expect(seen[1].options?.body).toEqual(seen[0].options?.body);

    const startCalls = serve("post", `/recovery-plans/${planId}/guided-start`,
      () => ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 201));
    await createGuidedRecoveryApi().start(token, startInput);
    const wire = `${startCalls[0].path}${JSON.stringify([...startCalls[0].headers])}${JSON.stringify(startCalls[0].body)}`;
    expect(wire).not.toContain("backups");
    expect(wire).not.toContain("guided=1");
  });

  it.each([
    ["absolute path", "/srv/app"],
    ["parent traversal", "app/../../etc"],
    ["dot component", "./app"],
    ["empty component", "app//data"],
    ["trailing slash", "app/"],
    ["backslash", "app\\data"],
    ["windows volume", "C:app"],
    ["workspace directory", "jobs/app"],
    ["bare workspace directory", "jobs"],
    ["NUL", "app\u0000x"],
    ["newline", "app\nx"],
    ["lone surrogate", "app\ud800"],
    ["over 4096 bytes", "é".repeat(2049)],
    ["empty", ""],
  ])("rejects a %s destination before Intent or Start", async (_label, destination) => {
    const calls = serve("post", `/recovery-plans/${planId}/guided-intent`, () => ok({}));
    const api = createGuidedRecoveryApi();
    await expect(api.requestIntent(token, { ...intentInput, destination })).rejects.toThrow();
    await expect(api.start(token, { ...intentInput, destination, proof })).rejects.toThrow();
    expect(calls).toHaveLength(0);
    expect(isGuidedDestination(destination)).toBe(false);
  });

  it("accepts nested and unicode root-relative destinations", () => {
    expect(isGuidedDestination("恢复/uptime-kuma 2")).toBe(true);
    expect(isGuidedDestination("jobsite/app")).toBe(true);
  });

  it("rejects stale or non-canonical revisions, keys and proofs before Start", async () => {
    const calls = serve("post", `/recovery-plans/${planId}/guided-start`, () => ok({}));
    const api = createGuidedRecoveryApi();
    for (const bad of [
      { expectedPlanRevision: "0" }, { expectedPlanRevision: "03" }, { expectedPlanRevision: "18446744073709551616" },
      { preflightId: preflightId.toUpperCase().replace(/5/g, "F") }, { idempotencyKey: " guided-key-0001-abcdef" },
      { proof: "" }, { proof: ` ${proof}` }, { proof: "not-a-jws" }, { proof: `${proof}.extra` },
    ]) {
      await expect(api.start(token, { ...intentInput, proof, ...bad })).rejects.toThrow("invalid guided recovery request");
    }
    await expect(api.start(token, { ...intentInput, expectedPlanRevision: "18446744073709551615", proof }))
      .resolves.toEqual({ status: "unavailable", reason: "invalid_product" });
    expect(calls).toHaveLength(1);
  });

  it.each([
    ["uppercase digest", { schema_version: 1, intent_digest: intentDigest.toUpperCase().replace(/8/g, "A") }],
    ["short digest", { schema_version: 1, intent_digest: "8".repeat(63) }],
    ["leaked proof", { schema_version: 1, intent_digest: intentDigest, proof }],
  ])("treats an Intent with %s as unavailable", async (_label, raw) => {
    serve("post", `/recovery-plans/${planId}/guided-intent`, () => ok(raw));
    await expect(createGuidedRecoveryApi().requestIntent(token, intentInput))
      .resolves.toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it.each([
    ["another plan", { plan_id: "9".repeat(32) }],
    ["a malformed job", { job_id: "job-1" }],
    ["a non-boolean replay", { replay: "true" }],
    ["a leaked grant", { grant_secret: "x".repeat(43) }],
  ])("treats a Start receipt for %s as an unknown outcome", async (_label, overrides) => {
    serve("post", `/recovery-plans/${planId}/guided-start`,
      () => ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: true, ...overrides }));
    await expect(createGuidedRecoveryApi().start(token, { ...intentInput, proof }))
      .resolves.toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("reports a replayed Start without resending", async () => {
    const calls = serve("post", `/recovery-plans/${planId}/guided-start`,
      () => ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: true }));
    await expect(createGuidedRecoveryApi().start(token, { ...intentInput, proof }))
      .resolves.toEqual({ status: "available", value: { planId, jobId, replay: true } });
    expect(calls).toHaveLength(1);
  });

  it("surfaces step-up, conflict and server failures as ApiError without retrying", async () => {
    const api = createGuidedRecoveryApi();
    const failures = [
      HttpResponse.json({ code: 403, message: "step-up required", data: { error_code: "STEP_UP_REQUIRED" } }, { status: 403 }),
      HttpResponse.json({ code: 409, message: "plan changed", data: null }, { status: 409 }),
      new HttpResponse("upstream down", { status: 502 }),
    ];
    let next = 0;
    const calls = serve("post", `/recovery-plans/${planId}/guided-start`, () => failures[next++]);

    const stepUp = await api.start(token, { ...intentInput, proof }).catch((error: unknown) => error);
    expect(isStepUpRequiredError(stepUp)).toBe(true);
    const conflict = await api.start(token, { ...intentInput, proof }).catch((error: unknown) => error);
    expect(conflict).toBeInstanceOf(ApiError);
    expect((conflict as ApiError).httpStatus).toBe(409);
    expect(isStepUpRequiredError(conflict)).toBe(false);
    const upstream = await api.start(token, { ...intentInput, proof }).catch((error: unknown) => error);
    expect((upstream as ApiError).httpStatus).toBe(502);
    expect(calls).toHaveLength(3);
  });

  it("does not retry Start after a network failure", async () => {
    const calls = serve("post", `/recovery-plans/${planId}/guided-start`, () => HttpResponse.error());
    await expect(createGuidedRecoveryApi().start(token, { ...intentInput, proof })).rejects.toThrow();
    expect(calls).toHaveLength(1);
  });

  it("propagates abort of an in-flight Start", async () => {
    let release: () => void = () => {};
    const arrived = new Promise<void>((resolve) => { release = resolve; });
    serve("post", `/recovery-plans/${planId}/guided-start`, async () => {
      release();
      await new Promise(() => {});
      return ok({});
    });
    const controller = new AbortController();
    const pending = createGuidedRecoveryApi().start(token, { ...intentInput, proof, signal: controller.signal });
    await arrived;
    controller.abort();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
  });
});

describe("guided job lookup", () => {
  it("resolves an unknown Start to no job or the plan's job", async () => {
    const bodies = [
      { schema_version: 1, plan_id: planId, job_id: null },
      { schema_version: 1, plan_id: planId, job_id: jobId },
    ];
    let next = 0;
    const calls = serve("get", `/recovery-plans/${planId}/guided-job`, () => ok(bodies[next++]));
    const api = createGuidedRecoveryApi();

    await expect(api.getGuidedJob(token, planId)).resolves.toEqual({ status: "available", value: { planId, jobId: null } });
    await expect(api.getGuidedJob(token, planId)).resolves.toEqual({ status: "available", value: { planId, jobId } });
    expect(calls.map((call) => [call.method, call.body])).toEqual([["GET", undefined], ["GET", undefined]]);
    expect(calls[0].headers.get("authorization")).toBe(`Bearer ${token}`);
  });

  it.each([
    ["another plan", { schema_version: 1, plan_id: "9".repeat(32), job_id: null }],
    ["a missing job field", { schema_version: 1, plan_id: planId }],
    ["an uppercase job", { schema_version: 1, plan_id: planId, job_id: "A".repeat(32) }],
  ])("treats %s as unavailable", async (_label, raw) => {
    serve("get", `/recovery-plans/${planId}/guided-job`, () => ok(raw));
    await expect(createGuidedRecoveryApi().getGuidedJob(token, planId))
      .resolves.toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("rejects a malformed plan id before sending", async () => {
    await expect(createGuidedRecoveryApi().getGuidedJob(token, "../plans")).rejects.toThrow();
  });
});

describe("guided delivery", () => {
  it("maps a running delivery from the job route", async () => {
    const calls = serve("get", `/recovery-jobs/${jobId}/delivery`, () => ok(rawDelivery()));
    await expect(createGuidedRecoveryApi().getDelivery(token, jobId)).resolves.toEqual({
      status: "available",
      value: {
        jobId, phase: "checking", filesPublished: true,
        databaseStatus: null, businessStatus: "unverified", fidelityLimited: false,
        startRequested: true,
        destination: "restored/uptime-kuma", absoluteDestination: null, failureCode: null, progress: null,
        finishedAt: null, stoppedStage: null, appStarted: null, management: null, lastCheck: null, guidedReadiness: null,
        recheckAvailable: false,
      },
    });
    expect(calls).toHaveLength(1);
  });

  it("keeps the safe reason when database role dependencies block an import", () => {
    const receipt = mapGuidedDelivery(rawDelivery({
      phase: "failed", failure_code: "launch_failed", database_status: "failed", database_reason: "pg_role_blocked",
    }), jobId);
    expect(receipt).toMatchObject({ status: "available", value: { databaseReason: "pg_role_blocked" } });
  });

  it("maps deduplicated 64-char lowercase database_container_ids for historical whole-package and failed-launch receipts", () => {
    const pgId = "a".repeat(64);
    const pgId2 = "b".repeat(64);

    const historical = mapGuidedDelivery(rawDelivery({
      phase: "succeeded",
      files_published: true,
      start_requested: false,
      database_status: "imported",
      database_container_ids: [pgId],
    }), jobId);
    expect(historical.status === "available" && historical.value).toMatchObject({
      startRequested: false,
      management: null,
      databaseStatus: "imported",
      databaseContainerIds: [pgId],
    });

    const launchFailed = mapGuidedDelivery(rawDelivery({
      phase: "failed",
      failure_code: "launch_failed",
      files_published: true,
      start_requested: true,
      app_started: false,
      database_status: "imported",
      database_container_ids: [pgId, pgId2],
    }), jobId);
    expect(launchFailed.status === "available" && launchFailed.value).toMatchObject({
      databaseStatus: "imported",
      databaseContainerIds: [pgId, pgId2],
    });

    const empty = mapGuidedDelivery(rawDelivery({
      phase: "succeeded",
      files_published: true,
      database_status: "imported",
      database_container_ids: [],
    }), jobId);
    expect(empty.status).toBe("available");
    expect(empty.status === "available" && empty.value.databaseContainerIds).toBeUndefined();
  });

  it.each([
    ["a null database_container_ids", { database_status: "imported", database_container_ids: null }],
    ["a non-array database_container_ids", { database_status: "imported", database_container_ids: "a".repeat(64) }],
    ["a short database container id", { database_status: "imported", database_container_ids: ["a".repeat(12)] }],
    ["an uppercase database container id", { database_status: "imported", database_container_ids: ["A".repeat(64)] }],
    ["a non-hex database container id", { database_status: "imported", database_container_ids: [`${"a".repeat(63)};`] }],
    ["duplicate database container ids", { database_status: "imported", database_container_ids: ["a".repeat(64), "a".repeat(64)] }],
    ["more than 128 database container ids", {
      database_status: "imported",
      database_container_ids: Array.from({ length: 129 }, (_, index) => index.toString(16).padStart(64, "0")),
    }],
    ["database_container_ids without database_status=imported", {
      phase: "failed", failure_code: "launch_failed", database_status: "failed", database_container_ids: ["a".repeat(64)],
    }],
    ["database_container_ids when database_status is unknown", {
      phase: "unknown", failure_code: "dispatch_unknown", database_status: "unknown", database_container_ids: ["a".repeat(64)],
    }],
    ["database_container_ids without published files", {
      phase: "failed", failure_code: "conflict", files_published: false, database_status: "failed", database_container_ids: ["a".repeat(64)],
    }],
  ])("rejects %s", (_label, overrides) => {
    expect(mapGuidedDelivery(rawDelivery(overrides), jobId))
      .toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it.each(["published", "succeeded"] as const)(
    "accepts database_status=imported in phase=%s when files are published and start is not requested",
    (phase) => {
      const product = mapGuidedDelivery(rawDelivery({
        phase,
        files_published: true,
        start_requested: false,
        database_status: "imported",
        business_status: "unverified",
      }), jobId);
      expect(product.status === "available" && product.value).toMatchObject({
        phase,
        filesPublished: true,
        startRequested: false,
        appStarted: null,
        databaseStatus: "imported",
        businessStatus: "unverified",
      });
    },
  );

  it.each(["not_requested", "pending", "imported", "failed", "unknown"] as const)(
    "maps database_status=%s, business_status=unverified and fidelity_limited strictly",
    (databaseStatus) => {
      const product = mapGuidedDelivery(rawDelivery({
        phase: databaseStatus === "failed" ? "failed" : "checking",
        ...(databaseStatus === "failed" ? { failure_code: "launch_failed" } : {}),
        database_status: databaseStatus,
        business_status: "unverified",
        fidelity_limited: true,
      }), jobId);
      expect(product.status === "available" && product.value).toMatchObject({
        databaseStatus, businessStatus: "unverified", fidelityLimited: true,
      });
    },
  );

  it.each([
    ["an unknown database_status", { database_status: "completed" }],
    ["an unrecognized database reason", { database_reason: "raw_role" }],
    ["a null database_status", { database_status: null }],
    ["imported without delivered files", { phase: "failed", failure_code: "conflict", files_published: false, database_status: "imported" }],
    ["imported without delivered files or start", {
      phase: "failed", failure_code: "conflict", files_published: false, start_requested: false, database_status: "imported",
    }],
    ["imported without start claiming app started", {
      phase: "succeeded", files_published: true, start_requested: false, app_started: true, database_status: "imported",
    }],
    ["imported without start while checking", {
      phase: "checking", files_published: true, start_requested: false, database_status: "imported",
    }],
    ["a verified business_status", { business_status: "verified" }],
    ["a null business_status", { business_status: null }],
    ["a string fidelity_limited", { fidelity_limited: "true" }],
    ["a null fidelity_limited", { fidelity_limited: null }],
    ["fidelity_limited without delivered files", { phase: "awaiting_files", files_published: false, fidelity_limited: true }],
  ])("rejects %s", (_label, overrides) => {
    expect(mapGuidedDelivery(rawDelivery(overrides), jobId))
      .toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("maps the current readiness of a finished, started restore", () => {
    const product = mapGuidedDelivery(rawDelivery({
      phase: "failed", failure_code: "readiness_timeout", app_started: true,
      guided_readiness: { status: "ready", checked_at: "2026-12-12T09:50:50Z" },
    }), jobId);
    expect(product.status === "available" && product.value.guidedReadiness)
      .toEqual({ status: "ready", checkedAt: Date.parse("2026-12-12T09:50:50Z") });
  });

  it.each([
    ["a malformed readiness", { phase: "succeeded", guided_readiness: { status: "green", checked_at: "2026-12-12T09:50:50Z" } }],
    ["a readiness on a running delivery", { phase: "checking", guided_readiness: { status: "ready", checked_at: "2026-12-12T09:50:50Z" } }],
    ["a readiness without a requested start", {
      phase: "succeeded", start_requested: false, guided_readiness: { status: "ready", checked_at: "2026-12-12T09:50:50Z" },
    }],
    ["a string recheck availability", { phase: "failed", failure_code: "readiness_timeout", recheck_available: "true" }],
  ])("rejects %s", (_label, overrides) => {
    expect(mapGuidedDelivery(rawDelivery(overrides), jobId)).toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it.each([
    ["awaiting_files", { phase: "awaiting_files", files_published: false, start_requested: false }],
    ["publishing", { phase: "publishing", files_published: false }],
    ["published", { phase: "published", start_requested: false }],
    ["starting", { phase: "starting" }],
    ["succeeded", { phase: "succeeded", start_requested: false }],
    ["failed before publish", { phase: "failed", files_published: false, failure_code: "conflict" }],
    ["failed after publish", { phase: "failed", failure_code: "launch_failed" }],
    ["execution timeout before publish", { phase: "failed", files_published: false, failure_code: "execution_timeout" }],
    ["execution timeout after publish", { phase: "failed", failure_code: "execution_timeout" }],
    ["unknown", { phase: "unknown", files_published: false, failure_code: "dispatch_unknown" }],
  ])("accepts the coherent %s state", (_label, overrides) => {
    expect(mapGuidedDelivery(rawDelivery(overrides), jobId).status).toBe("available");
  });

  it("keeps the failure category", () => {
    const product = mapGuidedDelivery(rawDelivery({ phase: "failed", failure_code: "source_drift" }), jobId);
    expect(product.status === "available" && product.value.failureCode).toBe("source_drift");
  });

  it("keeps the actual folder of a restore planned by path", () => {
    const product = mapGuidedDelivery(
      rawDelivery({ destination: "kuma-restored", absolute_destination: "/opt/kuma-restored" }), jobId,
    );
    expect(product.status === "available" && product.value).toMatchObject({
      destination: "kuma-restored", absoluteDestination: "/opt/kuma-restored",
    });
  });

  it.each([
    ["another job", { job_id: "9".repeat(32) }],
    ["an unknown phase", { phase: "paused" }],
    ["published files while awaiting", { phase: "awaiting_files", files_published: true }],
    ["succeeded without files", { phase: "succeeded", files_published: false }],
    ["checking without a start request", { phase: "checking", start_requested: false }],
    ["a failure code on success", { phase: "succeeded", failure_code: "conflict" }],
    ["a null failure code", { phase: "failed", failure_code: null }],
    ["a free-text failure code", { phase: "failed", failure_code: "Permission denied: /srv" }],
    ["an absolute destination", { destination: "/srv/restore/app" }],
    ["a traversing destination", { destination: "../app" }],
    ["a workspace destination", { destination: "jobs/1/payload" }],
    ["a leaked host path", { host_path: "/srv/restore" }],
    ["a string boolean", { files_published: "true" }],
    ["a new schema", { schema_version: 2 }],
    ["an absolute folder for another leaf", { destination: "kuma", absolute_destination: "/opt/kuma-restored" }],
    ["a relative absolute folder", { destination: "kuma", absolute_destination: "opt/kuma" }],
    ["an absolute folder under /", { destination: "kuma", absolute_destination: "/kuma" }],
    ["an uncleaned absolute folder", { destination: "kuma", absolute_destination: "/opt//kuma" }],
    ["a null absolute folder", { absolute_destination: null }],
  ])("treats %s as unavailable", (_label, overrides) => {
    expect(mapGuidedDelivery(rawDelivery(overrides), jobId))
      .toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  const rawProgress = {
    stage: "uploading", started_at: "2026-12-12T08:00:00Z", deadline_at: "2026-12-12T10:00:00Z",
    updated_at: "2026-12-12T08:08:17.250Z", item_index: 3, item_bytes: 4_000_000, transferred_bytes: 1_250_000,
    bytes_per_second: 52_000, ssh_connect_ms: 1_840, network_issue: "slow_connection",
  };

  it("keeps the server's recheck availability and the attempt of an observation", () => {
    const product = mapGuidedDelivery(rawDelivery({
      phase: "failed", failure_code: "readiness_timeout", recheck_available: true,
      progress: { ...rawProgress, attempt_id: "a".repeat(32) },
    }), jobId);
    expect(product.status === "available" && product.value).toMatchObject({
      recheckAvailable: true, progress: { attemptId: "a".repeat(32) },
    });
    const malformed = mapGuidedDelivery(rawDelivery({ progress: { ...rawProgress, attempt_id: "attempt-2" } }), jobId);
    expect(malformed.status === "available" && malformed.value.progress?.attemptId).toBeNull();
  });

  it("maps the observed progress of a running delivery", () => {
    const product = mapGuidedDelivery(rawDelivery({ phase: "awaiting_files", files_published: false, progress: rawProgress }), jobId);
    expect(product.status === "available" && product.value.progress).toEqual({
      attemptId: null,
      stage: "uploading",
      startedAt: Date.parse("2026-12-12T08:00:00Z"),
      deadlineAt: Date.parse("2026-12-12T10:00:00Z"),
      updatedAt: Date.parse("2026-12-12T08:08:17.250Z"),
      itemIndex: 3, itemBytes: 4_000_000, transferredBytes: 1_250_000, bytesPerSecond: 52_000, sshConnectMs: 1_840,
      networkIssue: "slow_connection", heartbeatAt: null, verifiedBytes: null, operation: null, checks: null, events: [],
    });
    expect(product.status === "available" && product.value.progress !== null &&
      Object.hasOwn(product.value.progress, "transferConfirmedBytes")).toBe(false);

    const zeroConfirmed = mapGuidedDelivery(rawDelivery({
      phase: "awaiting_files", files_published: false,
      progress: { ...rawProgress, transfer_confirmed_bytes: 0 },
    }), jobId);
    expect(zeroConfirmed.status === "available" && zeroConfirmed.value.progress?.transferConfirmedBytes).toBe(0);

    const nonZeroConfirmed = mapGuidedDelivery(rawDelivery({
      phase: "awaiting_files", files_published: false,
      progress: { ...rawProgress, transfer_confirmed_bytes: 2_500_000 },
    }), jobId);
    expect(nonZeroConfirmed.status === "available" && nonZeroConfirmed.value.progress?.transferConfirmedBytes).toBe(2_500_000);
  });

  it("maps the settlement evidence, management detail and last check of a finished restore", () => {
    const containerId = "c".repeat(64);
    const product = mapGuidedDelivery(rawDelivery({
      phase: "failed", failure_code: "execution_timeout", finished_at: "2026-12-12T10:00:14Z", stopped_stage: "checking",
      app_started: true, management: "compose", project_name: `xirang-${jobId}`,
      services: [{
        name: "kuma", container_id: containerId, image: "louislam/uptime-kuma:1",
        ports: [{ host_port: 3001, container_port: 3001, host_ip: "127.0.0.1" }], restart: "unless-stopped",
        mounts: [{ source: "data", target: "/app/data" }],
      }],
      last_check: { checked_at: "2026-12-12T11:00:00Z", status: "not_ready" },
      progress: {
        ...rawProgress, stage: "checking", heartbeat_at: "2026-12-12T09:59:58Z", verified_bytes: 9_000, operation: "check",
        checks: 4, events: [{ stage: "starting", at: "2026-12-12T09:00:00Z" }, { stage: "checking", at: "2026-12-12T09:00:20Z" }],
      },
    }), jobId);
    expect(product.status === "available" && product.value).toMatchObject({
      finishedAt: Date.parse("2026-12-12T10:00:14Z"), stoppedStage: "checking", appStarted: true,
      management: {
        management: "compose", projectName: `xirang-${jobId}`,
        services: [{
          name: "kuma", containerId, image: "louislam/uptime-kuma:1",
          ports: [{ hostPort: 3001, containerPort: 3001, hostIp: "127.0.0.1" }], restart: "unless-stopped",
          mounts: [{ source: "data", target: "/app/data" }],
        }],
      },
      lastCheck: { checkedAt: Date.parse("2026-12-12T11:00:00Z"), status: "not_ready" },
      progress: {
        heartbeatAt: Date.parse("2026-12-12T09:59:58Z"), verifiedBytes: 9_000, operation: "check", checks: 4,
        events: [
          { stage: "starting", at: Date.parse("2026-12-12T09:00:00Z") },
          { stage: "checking", at: Date.parse("2026-12-12T09:00:20Z") },
        ],
      },
    });
  });

  const timedOut = { phase: "failed", failure_code: "execution_timeout" };
  it.each([
    ["a local finish time", { ...timedOut, finished_at: "2026-12-12T10:00:14+08:00" }],
    ["an unknown stopping stage", { ...timedOut, stopped_stage: "downloading" }],
    ["a string start receipt", { ...timedOut, app_started: "true" }],
    ["a start receipt without delivered files", { phase: "failed", failure_code: "conflict", files_published: false, app_started: true }],
    ["a start receipt for a files-only restore", { phase: "succeeded", start_requested: false, app_started: true }],
  ])("rejects settlement evidence with %s", (_label, overrides) => {
    expect(mapGuidedDelivery(rawDelivery(overrides), jobId))
      .toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it.each([
    ["a shell-unsafe project", { project_name: "kuma; rm -rf /" }],
    ["a short container id", { services: [{ name: "kuma", container_id: "abc" }] }],
    ["a control character in an image", { services: [{ name: "kuma", container_id: "d".repeat(64), image: "kuma\nx" }] }],
    ["an out-of-range port", { services: [{ name: "kuma", container_id: "d".repeat(64), ports: [{ host_port: 0, container_port: 80 }] }] }],
    ["an unknown management kind", { management: "podman" }],
  ])("drops management detail with %s but keeps the delivery", (_label, overrides) => {
    const product = mapGuidedDelivery(rawDelivery({ management: "compose", ...overrides }), jobId);
    expect(product.status).toBe("available");
    expect(product.status === "available" && product.value.management).toBeNull();
  });

  it("drops malformed observation additions one by one, never the delivery", () => {
    const product = mapGuidedDelivery(rawDelivery({
      last_check: { checked_at: "yesterday", status: "ready" },
      progress: {
        ...rawProgress, heartbeat_at: "soon", operation: "rm_rf", checks: -1,
        events: [{ stage: "starting", at: "2026-12-12T09:00:00Z" }, { stage: "launching", at: "2026-12-12T09:00:01Z" }],
      },
    }), jobId);
    expect(product.status === "available" && product.value).toMatchObject({
      lastCheck: null,
      progress: { stage: "uploading", heartbeatAt: null, operation: null, checks: null, events: [] },
    });
  });

  it("keeps a progress with only the required fields and ignores keys added later", () => {
    const { stage, started_at, deadline_at, updated_at } = rawProgress;
    const product = mapGuidedDelivery(rawDelivery({
      phase: "failed", failure_code: "execution_timeout", progress: { stage, started_at, deadline_at, updated_at, attempt_hint: 2 },
    }), jobId);
    expect(product.status === "available" && product.value.progress).toMatchObject({
      stage: "uploading", itemIndex: null, transferredBytes: null, bytesPerSecond: null, sshConnectMs: null, networkIssue: null,
    });
  });

  it.each([
    ["an unknown stage", { stage: "downloading" }],
    ["a local time", { started_at: "2026-12-12T08:00:00+08:00" }],
    ["a deadline before the start", { deadline_at: "2026-12-12T07:59:59Z" }],
    ["an update before the start", { updated_at: "2026-12-12T07:00:00Z" }],
    ["a zero item index", { item_index: 0 }],
    ["a negative rate", { bytes_per_second: -1 }],
    ["a negative confirmed transfer count", { transfer_confirmed_bytes: -1 }],
    ["a fractional connect time", { ssh_connect_ms: 12.5 }],
    ["more uploaded than the item", { transferred_bytes: 4_000_001 }],
    ["an unknown network issue", { network_issue: "packet_loss" }],
  ])("drops a progress with %s but keeps the confirmed delivery", (_label, overrides) => {
    const product = mapGuidedDelivery(rawDelivery({ progress: { ...rawProgress, ...overrides } }), jobId);
    expect(product.status).toBe("available");
    expect(product.status === "available" && product.value.progress).toBeNull();
  });

  it("treats a delivery missing its destination as unavailable", () => {
    const { destination: _destination, ...raw } = rawDelivery();
    expect(mapGuidedDelivery(raw, jobId)).toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("does not send a poll with an already aborted signal", async () => {
    const calls = serve("get", `/recovery-jobs/${jobId}/delivery`, () => ok(rawDelivery()));
    const controller = new AbortController();
    controller.abort();
    await expect(createGuidedRecoveryApi().getDelivery(token, jobId, controller.signal))
      .rejects.toMatchObject({ name: "AbortError" });
    expect(calls).toHaveLength(0);
  });
});

describe("split database target guided flow", () => {
  const databaseTarget = { targetNodeId: 12, absoluteDestination: "/srv/app-db" };
  const splitInput = {
    ...source,
    targetNodeId: 9,
    absoluteDestination: "/srv/app",
    databaseTarget,
    idempotencyKey,
  };
  const splitPlanWire = (overrides: Record<string, unknown> = {}) => rawPlan({
    target_root_id: "guided-5f1c2a",
    absolute_destination: "/srv/app",
    database_target_node_id: 12,
    database_absolute_destination: "/srv/app-db",
    ...overrides,
  });
  const splitPlanModel = (overrides: Partial<RecoveryPlan> = {}): RecoveryPlan => ({
    id: planId,
    state: "preflight_ready",
    revision: "1",
    repositoryId,
    recoveryPointId,
    targetMode: "isolated",
    targetNodeId: 9,
    targetRootId: "guided-5f1c2a",
    absoluteDestination: "/srv/app",
    databaseTarget,
    conflictPolicy: "fail_on_conflict",
    securityDecision: "allow_clean",
    estimatedItems: 3,
    estimatedBytes: 2048,
    createdAt: "2026-12-07T01:00:00.000Z",
    updatedAt: "2026-12-07T01:00:00.000Z",
    ...overrides,
  });
  const splitDeliveryWire = (overrides: Record<string, unknown> = {}) => rawDelivery({
    phase: "succeeded",
    files_published: true,
    start_requested: true,
    app_started: true,
    database_status: "imported",
    database_target_node_id: 12,
    database_absolute_destination: "/srv/app-db",
    database_files_published: true,
    database_phase: "succeeded",
    database_connection_verified: true,
    ...overrides,
  });

  it("sends database_target only on createPlan and validates matching X/Y on response", async () => {
    const calls = serve("post", "/recovery-plans/guided", () => ok(splitPlanWire(), 201));
    const intentCalls = serve("post", `/recovery-plans/${planId}/guided-intent`,
      () => ok({ schema_version: 1, intent_digest: intentDigest }));
    const startCalls = serve("post", `/recovery-plans/${planId}/guided-start`,
      () => ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 201));
    const api = createGuidedRecoveryApi();

    const created = await api.createPlan(token, splitInput);
    expect(created).toEqual({
      status: "available",
      value: expect.objectContaining({ targetNodeId: 9, absoluteDestination: "/srv/app", databaseTarget }),
    });
    expect(calls[0].body).toEqual({
      schema_version: 1,
      repository_id: repositoryId,
      recovery_point_id: recoveryPointId,
      catalog_generation_id: catalogGenerationId,
      target_node_id: 9,
      absolute_destination: "/srv/app",
      database_target: {
        target_node_id: 12,
        absolute_destination: "/srv/app-db",
      },
    });

    await api.requestIntent(token, { ...intentInput, management: "compose", databaseScope: "database" });
    await api.start(token, { ...intentInput, management: "compose", databaseScope: "database", proof });
    expect(intentCalls[0].body).not.toHaveProperty("database_target");
    expect(startCalls[0].body).not.toHaveProperty("database_target");
  });

  it("rejects split createPlan with entryIds, non-absolute X, same X/Y node, or invalid Y before sending", async () => {
    const calls = serve("post", "/recovery-plans/guided", () => ok(splitPlanWire(), 201));
    const api = createGuidedRecoveryApi();
    for (const invalid of [
      { ...splitInput, entryIds: [entryId] },
      { ...source, targetNodeId: 9, targetRootId: "restore-root", databaseTarget, idempotencyKey },
      { ...splitInput, databaseTarget: { targetNodeId: 9, absoluteDestination: "/srv/app-db" } },
      { ...splitInput, databaseTarget: { targetNodeId: 0, absoluteDestination: "/srv/app-db" } },
      { ...splitInput, databaseTarget: { targetNodeId: 12, absoluteDestination: "srv/app-db" } },
      { ...splitInput, databaseTarget: { targetNodeId: 12, absoluteDestination: "/srv/jobs" } },
    ]) {
      await expect(api.createPlan(token, invalid as never)).rejects.toThrow("invalid guided recovery request");
    }
    expect(calls).toHaveLength(0);
  });

  it.each([
    ["missing Y fields on split create", splitInput, rawPlan({ target_root_id: "guided-5f1c2a" })],
    ["missing X absolute_destination on split create", splitInput, (() => {
      const wire = splitPlanWire();
      delete (wire as Record<string, unknown>).absolute_destination;
      return wire;
    })()],
    ["mismatched X absolute_destination on split create", splitInput, splitPlanWire({ absolute_destination: "/srv/other-app" })],
    ["half-pair Y on split create", splitInput, rawPlan({ target_root_id: "guided-5f1c2a", database_target_node_id: 12 })],
    ["mismatched Y node", splitInput, splitPlanWire({ database_target_node_id: 13 })],
    ["mismatched Y path", splitInput, splitPlanWire({ database_absolute_destination: "/srv/other-db" })],
    ["mismatched X node", splitInput, splitPlanWire({ target_node_id: 10 })],
    [
      "unexpected Y on single-node create",
      { ...source, targetNodeId: 9, absoluteDestination: "/srv/app", idempotencyKey },
      splitPlanWire(),
    ],
    [
      "unexpected X absolute_destination on single-node create",
      { ...source, targetNodeId: 9, absoluteDestination: "/srv/app", idempotencyKey },
      rawPlan({ target_root_id: "guided-5f1c2a", absolute_destination: "/srv/app" }),
    ],
  ])("treats %s as unavailable", async (_label, input, response) => {
    serve("post", "/recovery-plans/guided", () => ok(response, 201));
    await expect(createGuidedRecoveryApi().createPlan(token, input as never))
      .resolves.toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it("validates guided-preflight Y fields strictly against the plan", async () => {
    const controller = new AbortController();
    const basePreflight = {
      schema_version: 1,
      plan_id: planId,
      plan_revision: "1",
      status: "ready",
      preflight_id: preflightId,
      remaining_ms: 60_000,
    };

    const { preflight_id: _preflightId, ...expiredBase } = basePreflight;
    const matchingResponses = [
      { ...basePreflight, absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" },
      { ...expiredBase, status: "expired", remaining_ms: 0, absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" },
      basePreflight,
    ];
    let index = 0;
    serve("get", `/recovery-plans/${planId}/guided-preflight`, () => ok(matchingResponses[index++]));

    await expect(readGuidedPreflight(token, splitPlanModel(), controller.signal))
      .resolves.toMatchObject({ status: "ready", preflightId });
    await expect(readGuidedPreflight(token, splitPlanModel(), controller.signal))
      .resolves.toEqual({ status: "expired" });
    await expect(readGuidedPreflight(token, splitPlanModel({ absoluteDestination: undefined, databaseTarget: undefined }), controller.signal))
      .resolves.toMatchObject({ status: "ready", preflightId });

    for (const bad of [
      basePreflight,
      { ...basePreflight, database_target_node_id: 12 },
      { ...basePreflight, database_target_node_id: 12, database_absolute_destination: "/srv/app-db" },
      { ...basePreflight, absolute_destination: "/srv/other-app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" },
      { ...basePreflight, absolute_destination: "/srv/app", database_target_node_id: 13, database_absolute_destination: "/srv/app-db" },
      { ...basePreflight, absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/other-db" },
      { ...basePreflight, absolute_destination: "/srv/app", database_target_node_id: 9, database_absolute_destination: "/srv/app-db" },
    ]) {
      serve("get", `/recovery-plans/${planId}/guided-preflight`, () => ok(bad));
      await expect(readGuidedPreflight(token, splitPlanModel(), controller.signal)).resolves.toBeNull();
    }

    serve("get", `/recovery-plans/${planId}/guided-preflight`, () =>
      ok({ ...basePreflight, absolute_destination: "/srv/app", database_target_node_id: 12, database_absolute_destination: "/srv/app-db" }));
    await expect(readGuidedPreflight(token, splitPlanModel({ absoluteDestination: undefined, databaseTarget: undefined }), controller.signal))
      .resolves.toBeNull();
    serve("get", `/recovery-plans/${planId}/guided-preflight`, () =>
      ok({ ...basePreflight, absolute_destination: "/srv/app" }));
    await expect(readGuidedPreflight(token, splitPlanModel({ absoluteDestination: undefined, databaseTarget: undefined }), controller.signal))
      .resolves.toBeNull();
  });

  it.each([
    { phase: "awaiting_files", database_phase: "awaiting_files", database_status: "pending" },
    { phase: "failed", database_phase: "failed", database_status: "failed", failure_code: "launch_failed" },
    { phase: "unknown", database_phase: "unknown", database_status: "unknown", failure_code: "dispatch_unknown" },
  ])("accepts explicit full fidelity before publication during $phase but rejects a contradictory limitation", (outcome) => {
    const wire = splitDeliveryWire({
      ...outcome, files_published: false, database_files_published: false, database_connection_verified: false,
      app_started: false, business_status: "unverified", fidelity_limited: false, recheck_available: false,
    });
    expect(mapGuidedDelivery(wire, jobId)).toMatchObject({
      status: "available", value: { phase: outcome.phase, filesPublished: false, databaseFilesPublished: false,
        fidelityLimited: false, databasePhase: outcome.database_phase, databaseStatus: outcome.database_status },
    });
    expect(mapGuidedDelivery({ ...wire, fidelity_limited: true }, jobId)).toEqual({ status: "unavailable", reason: "invalid_product" });
  });

  it.each([false, true])("retains the fidelity of Y when only the database files are published (%s)", (limited) => {
    const wire = splitDeliveryWire({
      phase: "awaiting_files", files_published: false, database_files_published: true, database_phase: "published",
      database_status: "pending", database_connection_verified: false, app_started: null, fidelity_limited: limited,
    });
    expect(mapGuidedDelivery(wire, jobId)).toMatchObject({ status: "available", value: {
      filesPublished: false, databaseFilesPublished: true, databaseStatus: "pending", fidelityLimited: limited,
    } });
  });

  it("maps complete split deliveries, preserves false booleans, and allows Y imported while X is unpublished", () => {
    const pgId = "a".repeat(64);
    const succeeded = mapGuidedDelivery(splitDeliveryWire({ database_container_ids: [pgId] }), jobId);
    expect(succeeded).toEqual({
      status: "available",
      value: expect.objectContaining({
        phase: "succeeded",
        filesPublished: true,
        databaseTarget,
        databaseFilesPublished: true,
        databasePhase: "succeeded",
        databaseConnectionVerified: true,
        databaseStatus: "imported",
        databaseContainerIds: [pgId],
        appStarted: true,
      }),
    });

    const awaiting = mapGuidedDelivery(splitDeliveryWire({
      phase: "awaiting_files",
      files_published: false,
      app_started: null,
      database_status: "pending",
      database_files_published: false,
      database_phase: "awaiting_files",
      database_connection_verified: false,
    }), jobId);
    expect(awaiting.status === "available" && awaiting.value).toMatchObject({
      databaseFilesPublished: false,
      databasePhase: "awaiting_files",
      databaseConnectionVerified: false,
    });

    const yImportedXUnpublished = mapGuidedDelivery(splitDeliveryWire({
      phase: "failed",
      failure_code: "conflict",
      files_published: false,
      app_started: false,
      fidelity_limited: true,
      database_status: "imported",
      database_container_ids: [pgId],
      database_files_published: true,
      database_phase: "succeeded",
      database_connection_verified: false,
    }), jobId);
    expect(yImportedXUnpublished.status === "available" && yImportedXUnpublished.value).toMatchObject({
      phase: "failed",
      filesPublished: false,
      databaseFilesPublished: true,
      databasePhase: "succeeded",
      databaseConnectionVerified: false,
      databaseStatus: "imported",
      databaseContainerIds: [pgId],
      fidelityLimited: true,
    });

    const singleNode = mapGuidedDelivery(rawDelivery({ phase: "succeeded", database_status: "imported" }), jobId);
    expect(singleNode.status).toBe("available");
    if (singleNode.status === "available") {
      expect(Object.hasOwn(singleNode.value, "databaseTarget")).toBe(false);
      expect(Object.hasOwn(singleNode.value, "databaseFilesPublished")).toBe(false);
      expect(Object.hasOwn(singleNode.value, "databasePhase")).toBe(false);
      expect(Object.hasOwn(singleNode.value, "databaseConnectionVerified")).toBe(false);
      expect(singleNode.value.fidelityLimited).toBe(false);
    }

    const rawUnknown = splitDeliveryWire();
    delete (rawUnknown as Record<string, unknown>).fidelity_limited;
    expect(mapGuidedDelivery(rawUnknown, jobId)).toMatchObject({
      status: "available",
      value: { fidelityLimited: null },
    });
    expect(mapGuidedDelivery(splitDeliveryWire({ fidelity_limited: null }), jobId)).toEqual({
      status: "unavailable",
      reason: "invalid_product",
    });
    expect(mapGuidedDelivery(splitDeliveryWire({ fidelity_limited: undefined }), jobId)).toEqual({
      status: "unavailable",
      reason: "invalid_product",
    });

    const splitExplicitFalse = mapGuidedDelivery(splitDeliveryWire({ fidelity_limited: false }), jobId);
    expect(splitExplicitFalse).toMatchObject({
      status: "available",
      value: { fidelityLimited: false },
    });
  });

  it.each([
    ["missing database_target_node_id", { database_target_node_id: undefined }],
    ["missing database_absolute_destination", { database_absolute_destination: undefined }],
    ["missing database_files_published", { database_files_published: undefined }],
    ["missing database_phase", { database_phase: undefined }],
    ["missing database_connection_verified", { database_connection_verified: undefined }],
    ["only database_files_published present", {
      database_target_node_id: undefined,
      database_absolute_destination: undefined,
      database_phase: undefined,
      database_connection_verified: undefined,
    }],
    ["invalid database_phase", { database_phase: "imported" }],
    ["non-boolean database_files_published", { database_files_published: "true" }],
    ["non-boolean database_connection_verified", { database_connection_verified: null }],
    ["fake X success without connection verification", { database_connection_verified: false, app_started: false }],
    ["fake X success with database_phase=published", { database_phase: "published" }],
    ["fake X success with database_status=pending", { database_status: "pending" }],
    ["fake X success with database_files_published=false", { database_files_published: false, database_phase: "awaiting_files" }],
    ["database_phase=succeeded without imported status", {
      phase: "failed", failure_code: "launch_failed", app_started: false, database_status: "pending", database_connection_verified: false,
    }],
    ["database_connection_verified=true without imported status", {
      phase: "checking", app_started: null, database_status: "pending", database_phase: "published",
    }],
    ["app_started=true without verified connection", {
      phase: "failed", failure_code: "launch_failed", app_started: true, database_connection_verified: false,
    }],
    ["app_started=true without imported database", {
      phase: "failed", failure_code: "launch_failed", app_started: true, database_status: "pending",
    }],
    ["database_container_ids without Y files published", {
      phase: "failed", failure_code: "conflict", files_published: true, database_files_published: false,
      database_phase: "awaiting_files", database_connection_verified: false, database_container_ids: ["a".repeat(64)],
    }],
  ])("rejects split delivery with %s", (_label, overrides) => {
    const raw: Record<string, unknown> = splitDeliveryWire(overrides);
    for (const [key, val] of Object.entries(overrides)) {
      if (val === undefined) delete raw[key];
    }
    expect(mapGuidedDelivery(raw, jobId)).toEqual({ status: "unavailable", reason: "invalid_product" });
  });
});
