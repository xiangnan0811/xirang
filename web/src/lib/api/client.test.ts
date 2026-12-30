import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { apiClient } from "./client";
import { ApiError, AuthTransitionRejectedError, beginAuthTransitionBarrier, buildLoginRedirectPath, bumpAuthSessionGeneration, clearAuthTransitionBarrier, clearSessionExpiredNotice, dismissTOTPActivationFailure, fetchWithFallback, isCredentialGrantRequiredError, isStepUpRequiredError, normalizeRedirectTarget, publishTOTPActivationFailure, readSessionExpiredNotice, releaseAuthTransitionBarrier, request, requestStream } from "./core";
import { saveStepUpProof, STEP_UP_ACTIONS } from "@/lib/step-up-storage";
import type * as TaskRunsModule from "./task-runs-api";

function createMockResponse(status = 200, body = "") {
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: { get: vi.fn().mockReturnValue(null) },
    text: vi.fn().mockResolvedValue(body)
  } as unknown as Response;
}

describe("apiClient ID 解析", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    fetchMock.mockResolvedValue(createMockResponse(200, ""));
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    fetchMock.mockReset();
  });

  it("deleteIntegration 支持带前缀的 integration ID", async () => {
    await apiClient.deleteIntegration("token-1", "int-42");

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];

    expect(url).toBe("/api/v1/integrations/42");
    expect(init.method).toBe("DELETE");
    expect(init.headers).toMatchObject({
      Authorization: "Bearer token-1"
    });
  });

  it("deleteIntegration 支持纯数字字符串 ID", async () => {
    await apiClient.deleteIntegration("token-2", "7");

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/integrations/7");
  });

  it("deleteIntegration 对非法 ID 直接报错且不发请求", async () => {
    await expect(apiClient.deleteIntegration("token-3", "int-abc")).rejects.toThrow(
      "无效的 int ID"
    );
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("deferred anomaly reads", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it.each([
    ["event list", () => apiClient.listAnomalyEvents("old-token")],
    ["node list", () => apiClient.listNodeAnomalyEvents("old-token", 7)],
  ] as const)("does not dispatch a stale %s after the session changes", async (_name, start) => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    const pending = start();
    bumpAuthSessionGeneration();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("does not dispatch an aborted anomaly read", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    const controller = new AbortController();
    const pending = apiClient.listAnomalyEvents("token", {}, { signal: controller.signal });
    controller.abort();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("deferred task run reads", () => {
  afterEach(() => {
    vi.doUnmock("./task-runs-api");
    vi.resetModules();
    vi.unstubAllGlobals();
    sessionStorage.clear();
  });

  it.each(["session change", "same-token ABA", "transition", "abort"] as const)(
    "does not dispatch any read after %s while the module is loading",
    async (scenario) => {
      vi.resetModules();
      // Node 20 lacks Promise.withResolvers; hold the real dynamic import open explicitly.
      let releaseModule!: () => void;
      let moduleStarted!: () => void;
      const moduleGate = new Promise<void>((resolve) => { releaseModule = resolve; });
      const started = new Promise<void>((resolve) => { moduleStarted = resolve; });
      vi.doMock("./task-runs-api", async (importOriginal) => {
        moduleStarted();
        await moduleGate;
        return importOriginal<typeof TaskRunsModule>();
      });
      // Fresh imports are required to exercise the real proxy's lazy module boundary.
      const { apiClient: client } = await import("./client");
      const auth = await import("./core");
      const fetchMock = vi.fn().mockResolvedValue(createMockResponse(401, '{"code":401,"message":"expired"}'));
      vi.stubGlobal("fetch", fetchMock);
      sessionStorage.setItem("xirang-auth-token", "token-a");
      const controller = new AbortController();
      const options = { signal: controller.signal };
      const reads = Promise.allSettled([
        client.getTaskRuns("token-a", 7, options),
        client.getTaskRun("token-a", 8, options),
        client.getTaskRunLogs("token-a", 8, options),
      ]);
      await started;
      if (scenario === "session change" || scenario === "same-token ABA") {
        sessionStorage.setItem("xirang-auth-token", "token-b");
        auth.bumpAuthSessionGeneration();
        if (scenario === "same-token ABA") {
          sessionStorage.setItem("xirang-auth-token", "token-a");
          auth.bumpAuthSessionGeneration();
        }
      } else if (scenario === "transition") {
        auth.beginAuthTransitionBarrier();
      } else {
        controller.abort();
      }
      releaseModule();
      const results = await reads;
      for (const result of results) {
        expect(result.status).toBe("rejected");
        if (result.status === "rejected") {
          expect(result.reason).toMatchObject({ name: scenario === "transition" ? "AuthTransitionRejectedError" : "AbortError" });
        }
      }
      expect(fetchMock).not.toHaveBeenCalled();
      expect(sessionStorage.getItem("xirang-auth-token")).toBe(scenario === "session change" ? "token-b" : "token-a");
      auth.clearAuthTransitionBarrier();
    },
  );

  it("dispatches current reads through the shared lazy module with their options", async () => {
    vi.resetModules();
    const moduleFactory = vi.fn(async (importOriginal: () => Promise<typeof TaskRunsModule>) => importOriginal());
    vi.doMock("./task-runs-api", moduleFactory);
    // A fresh client is needed to observe its production lazy-load latch.
    const { apiClient: client } = await import("./client");
    const fetchMock = vi.fn(async (url: string) => {
      const data = url.includes("/tasks/7/runs")
        ? { code: 0, message: "ok", data: [], total: 0, page: 2, page_size: 10 }
        : url.includes("/logs")
          ? { code: 0, message: "ok", data: [] }
          : { code: 0, message: "ok", data: { id: 8, task_id: 7, trigger_type: "manual", status: "pending" } };
      return createMockResponse(200, JSON.stringify(data));
    });
    vi.stubGlobal("fetch", fetchMock);
    const controller = new AbortController();
    const [runs, run, logs] = await Promise.all([
      client.getTaskRuns("token-a", 7, { page: 2, pageSize: 10, status: "pending", signal: controller.signal }),
      client.getTaskRun("token-a", 8, { signal: controller.signal }),
      client.getTaskRunLogs("token-a", 8, { beforeId: 4, limit: 3, level: "warn", signal: controller.signal }),
    ]);
    expect(runs).toEqual({ items: [], total: 0, page: 2, pageSize: 10 });
    expect(run).toMatchObject({ id: 8, taskId: 7 });
    expect(logs).toEqual([]);
    expect(moduleFactory).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      "/api/v1/tasks/7/runs?page=2&page_size=10&status=pending",
      "/api/v1/task-runs/8",
      "/api/v1/task-runs/8/logs?before_id=4&limit=3&level=warn",
    ]);
    for (const [, init] of fetchMock.mock.calls as unknown as [string, RequestInit][]) {
      expect(init.signal).toBe(controller.signal);
      expect(init.headers).toMatchObject({ Authorization: "Bearer token-a" });
    }
  });

  it("rejects an active transition and an already aborted signal before loading", async () => {
    vi.resetModules();
    const moduleFactory = vi.fn();
    vi.doMock("./task-runs-api", moduleFactory);
    // Fresh imports isolate the lazy module and its auth state for this boundary test.
    const { apiClient: client } = await import("./client");
    const auth = await import("./core");
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    auth.beginAuthTransitionBarrier();
    const transitionReads = await Promise.allSettled([
      client.getTaskRuns("token", 7), client.getTaskRun("token", 8), client.getTaskRunLogs("token", 8),
    ]);
    expect(transitionReads.every((result) => result.status === "rejected" && result.reason.name === "AuthTransitionRejectedError")).toBe(true);
    auth.clearAuthTransitionBarrier();
    const controller = new AbortController();
    controller.abort();
    const options = { signal: controller.signal };
    const abortedReads = await Promise.allSettled([
      client.getTaskRuns("token", 7, options), client.getTaskRun("token", 8, options), client.getTaskRunLogs("token", 8, options),
    ]);
    expect(abortedReads.every((result) => result.status === "rejected" && result.reason.name === "AbortError")).toBe(true);
    expect(moduleFactory).not.toHaveBeenCalled();
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("deferred credential grant requests", () => {
  afterEach(() => {
    vi.doUnmock("./credential-access-grants-api");
    vi.resetModules();
    vi.unstubAllGlobals();
    sessionStorage.clear();
  });

  it("keeps an old session's grant request from dispatching while loading the module", async () => {
    vi.resetModules();
    // CI still runs this suite on Node 20, which lacks Promise.withResolvers.
    let releaseModule!: () => void;
    let moduleStarted!: () => void;
    const moduleGate = new Promise<void>((resolve) => { releaseModule = resolve; });
    const started = new Promise<void>((resolve) => { moduleStarted = resolve; });
    vi.doMock("./credential-access-grants-api", async (importOriginal) => {
      moduleStarted();
      await moduleGate;
      return importOriginal();
    });
    const { apiClient: client } = await import("./client");
    const auth = await import("./core");
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);

    const pending = client.requestConfigImportCredentialGrant("old-session", { reason: "Import backup settings" }, "old-proof");
    await started;
    auth.bumpAuthSessionGeneration();
    releaseModule();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("deferred page-only writes", () => {
  afterEach(() => {
    vi.doUnmock("./batch-api");
    vi.doUnmock("./config-api");
    vi.doUnmock("./silences");
    vi.resetModules();
    vi.unstubAllGlobals();
  });

  async function holdModule(modulePath: "./batch-api" | "./config-api" | "./silences") {
    vi.resetModules();
    // CI still runs this suite on Node 20, which lacks Promise.withResolvers.
    let releaseModule!: () => void;
    let moduleStarted!: () => void;
    const moduleGate = new Promise<void>((resolve) => { releaseModule = resolve; });
    const started = new Promise<void>((resolve) => { moduleStarted = resolve; });
    vi.doMock(modulePath, async (importOriginal) => {
      moduleStarted();
      await moduleGate;
      return importOriginal();
    });
    // A fresh client is needed to exercise the real proxy's lazy module boundary.
    const { apiClient: client } = await import("./client");
    const auth = await import("./core");
    return { client, auth, started, releaseModule };
  }

  const silenceInput = { name: "maint", matchNodeId: 1, matchCategory: "", matchTags: [], startsAt: "", endsAt: "" };

  it.each([
    ["./batch-api", (client: typeof apiClient) => client.createBatchCommand("old-session", [1], "uptime", undefined, false, "old-proof", "batch-idem-key-0001")],
    ["./config-api", (client: typeof apiClient) => client.importConfig("old-session", {}, "skip", "old-proof")],
    ["./silences", (client: typeof apiClient) => client.createSilence("old-session", silenceInput)],
  ] as const)("does not dispatch an old session's %s write while loading the module", async (modulePath, start) => {
    const { client, auth, started, releaseModule } = await holdModule(modulePath);
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);

    const pending = start(client);
    await started;
    auth.bumpAuthSessionGeneration();
    releaseModule();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it.each([
    ["./batch-api", (client: typeof apiClient, isCurrent: () => boolean) => client.createBatchCommand("token-a", [1], "uptime", undefined, false, "proof-a", "batch-idem-key-0001", { isCurrent })],
    ["./silences", (client: typeof apiClient, isCurrent: () => boolean) => client.createSilence("token-a", silenceInput, { isCurrent })],
  ] as const)("does not dispatch a %s create dismissed while loading the module", async (modulePath, start) => {
    const { client, started, releaseModule } = await holdModule(modulePath);
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    let dialogOpen = true;

    const pending = start(client, () => dialogOpen);
    await started;
    dialogOpen = false;
    releaseModule();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("does not dispatch a config import aborted while loading the module", async () => {
    const { client, started, releaseModule } = await holdModule("./config-api");
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    const controller = new AbortController();

    const pending = client.importConfig("token-a", {}, "skip", "proof-a", { signal: controller.signal });
    await started;
    controller.abort();
    releaseModule();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("sends current creates once after the module loads", async () => {
    const batch = await holdModule("./batch-api");
    const fetchMock = vi.fn(async (url: string) => createMockResponse(200, JSON.stringify({
      code: 0,
      message: "ok",
      data: url.endsWith("/batch-commands")
        ? { batch_id: "batch-1", task_ids: [3], run_ids: [4], retain: false }
        : { id: 9, name: "maint", match_node_id: 1 },
    })));
    vi.stubGlobal("fetch", fetchMock);
    const pendingBatch = batch.client.createBatchCommand("token-a", [1], "uptime", undefined, false, "proof-a", "batch-idem-key-0001", { isCurrent: () => true });
    await batch.started;
    batch.releaseModule();
    await expect(pendingBatch).resolves.toEqual({ batchId: "batch-1", taskIds: [3], runIds: [4], retain: false });

    const silences = await holdModule("./silences");
    const pendingSilence = silences.client.createSilence("token-a", silenceInput, { isCurrent: () => true });
    await silences.started;
    silences.releaseModule();
    await expect(pendingSilence).resolves.toMatchObject({ id: 9, name: "maint", matchNodeId: 1 });

    const calls = fetchMock.mock.calls as unknown as [string, RequestInit][];
    expect(calls.map(([url, init]) => [url, init.method])).toEqual([
      ["/api/v1/batch-commands", "POST"],
      ["/api/v1/silences", "POST"],
    ]);
    expect(calls[0][1].headers).toMatchObject({ Authorization: "Bearer token-a", "X-Xirang-Step-Up": "proof-a", "Idempotency-Key": "batch-idem-key-0001" });
    expect(calls[1][1].headers).toMatchObject({ Authorization: "Bearer token-a" });
  });
});

describe("request envelope handling", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("unwraps successful HTTP status envelope codes from backend helpers", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        201,
        JSON.stringify({ code: 201, message: "ok", data: { id: 7 } })
      )
    );

    await expect(request<{ id: number }>("/created", { method: "POST" })).resolves.toEqual({ id: 7 });
  });

  it("exposes retryAfter from error envelope data", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        429,
        JSON.stringify({ code: 429, message: "请求过于频繁", data: { retry_after: 12 } })
      )
    );

    let captured: unknown;
    try {
      await request<void>("/limited");
    } catch (error) {
      captured = error;
    }

    expect(captured).toBeInstanceOf(ApiError);
    expect((captured as ApiError).retryAfter).toBe(12);
  });

  it.each([
    [400, "无效的资源 ID"],
    [403, "权限不足"],
    [500, "内部服务错误"],
    [503, "服务暂不可用"],
  ])("preserves safe middleware envelope messages for HTTP %i", async (status, message) => {
    const payload = { code: status, message, data: null };
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(payload), { status }));

    await expect(request("/protected", { token: "test-token" })).rejects.toMatchObject({
      name: "ApiError", status, message, detail: payload,
    });
  });

  it.each([
    [429, "12", 12, true], [429, "13", 12, false], [429, "", 12, false],
    [429, "12", "12", false], [429, "1.5", 1.5, false], [429, "0", 0, false],
    [429, "1e1", 10, false], [503, "12", 12, false], [200, "12", 12, false],
  ] as const)("checks middleware refusal independently of retry hints (%s, %s, %s)", async (status, header, seconds, matches) => {
    const headers = header ? { "Retry-After": header } : undefined;
    fetchMock.mockResolvedValueOnce(Response.json({ code: 429, message: "Please wait", data: { retry_after: seconds } }, { status, headers }));
    const error = await request("/limited").catch((cause: unknown) => cause);
    expect(error).toBeInstanceOf(ApiError);
    expect(error instanceof ApiError && error.middlewareRateLimit === true).toBe(matches);
  });

  it("preserves the middleware 429 message and prefers the Retry-After header", async () => {
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({
      code: 429, message: "请求过于频繁", data: { retry_after: 12 },
    }), { status: 429, headers: { "Retry-After": "15" } }));

    await expect(request("/limited")).rejects.toMatchObject({
      status: 429, message: "请求过于频繁", retryAfter: 15,
    });
  });
  describe("challenge error classifiers (STEP_UP_REQUIRED and CREDENTIAL_GRANT_REQUIRED)", () => {
    it("recognizes 403 STEP_UP_REQUIRED only in isStepUpRequiredError", async () => {
      fetchMock.mockResolvedValueOnce(
        createMockResponse(
          403,
          JSON.stringify({
            code: 403,
            message: "需要二次验证",
            data: { error_code: "STEP_UP_REQUIRED", proof_ttl_seconds: 300 },
          })
        )
      );

      let captured: unknown;
      try {
        await request("/protected-action");
      } catch (error) {
        captured = error;
      }

      expect(captured).toBeInstanceOf(ApiError);
      expect((captured as ApiError).status).toBe(403);
      expect(isStepUpRequiredError(captured)).toBe(true);
      expect(isCredentialGrantRequiredError(captured)).toBe(false);
    });

    it("recognizes 403 CREDENTIAL_GRANT_REQUIRED only in isCredentialGrantRequiredError", async () => {
      fetchMock.mockResolvedValueOnce(
        createMockResponse(
          403,
          JSON.stringify({
            code: 403,
            message: "需要凭据授权",
            data: { error_code: "CREDENTIAL_GRANT_REQUIRED", grant_scope: "ssh" },
          })
        )
      );

      let captured: unknown;
      try {
        await request("/protected-action");
      } catch (error) {
        captured = error;
      }

      expect(captured).toBeInstanceOf(ApiError);
      expect((captured as ApiError).status).toBe(403);
      expect(isCredentialGrantRequiredError(captured)).toBe(true);
      expect(isStepUpRequiredError(captured)).toBe(false);
    });

    it.each([
      ["generic error_code", { code: 403, message: "权限不足", data: { error_code: "FORBIDDEN" } }],
      ["empty data object", { code: 403, message: "权限不足", data: {} }],
      ["null data object", { code: 403, message: "权限不足", data: null }],
    ])("rejects ordinary 403 with %s in both classifiers", async (_, payload) => {
      fetchMock.mockResolvedValueOnce(createMockResponse(403, JSON.stringify(payload)));

      let captured: unknown;
      try {
        await request("/protected-action");
      } catch (error) {
        captured = error;
      }

      expect(captured).toBeInstanceOf(ApiError);
      expect((captured as ApiError).status).toBe(403);
      expect(isStepUpRequiredError(captured)).toBe(false);
      expect(isCredentialGrantRequiredError(captured)).toBe(false);
    });

    it.each(["STEP_UP_REQUIRED", "CREDENTIAL_GRANT_REQUIRED"])(
      "preserves HTTP-success/code=403 compatibility for %s",
      async (errorCode) => {
        fetchMock.mockResolvedValueOnce(
          createMockResponse(200, JSON.stringify({
            code: 403, message: "challenge", data: { error_code: errorCode },
          }))
        );
        let captured: unknown;
        try {
          await request("/protected-action");
        } catch (error) {
          captured = error;
        }
        expect(captured).toBeInstanceOf(ApiError);
        if (!(captured instanceof ApiError)) {
          throw new Error("expected ApiError");
        }
        expect(captured.status).toBe(403);
        expect(captured.httpStatus).toBe(200);
        expect(isStepUpRequiredError(captured)).toBe(errorCode === "STEP_UP_REQUIRED");
        expect(isCredentialGrantRequiredError(captured)).toBe(errorCode === "CREDENTIAL_GRANT_REQUIRED");
      }
    );

    it.each([null, "400"])("records HTTP 200 provenance for envelope code %s", async (code) => {
      fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
        code, message: "bad", data: null,
      })));
      let captured: unknown;
      try {
        await request("/protected-action");
      } catch (error) {
        captured = error;
      }
      if (!(captured instanceof ApiError)) {
        throw new Error("expected ApiError");
      }
      const envelopeStatus: unknown = captured.status;
      expect(envelopeStatus).toBe(code);
      expect(captured.httpStatus).toBe(200);
      expect(isStepUpRequiredError(captured)).toBe(false);
    });

    it("records the same HTTP status for a real 400 envelope", async () => {
      fetchMock.mockResolvedValueOnce(createMockResponse(400, JSON.stringify({
        code: 400, message: "nope", data: null,
      })));
      await expect(request("/protected-action")).rejects.toMatchObject({
        status: 400,
        httpStatus: 400,
      });
    });

    it.each([
      [400, "STEP_UP_REQUIRED"],
      [400, "CREDENTIAL_GRANT_REQUIRED"],
    ])("rejects non-403 HTTP failure status %i carrying %s in both classifiers", async (status, errorCode) => {
      fetchMock.mockResolvedValueOnce(
        createMockResponse(
          status,
          JSON.stringify({
            code: status,
            message: "error",
            data: { error_code: errorCode },
          })
        )
      );

      let captured: unknown;
      try {
        await request("/auth/login");
      } catch (error) {
        captured = error;
      }

      expect(captured).toBeInstanceOf(ApiError);
      expect((captured as ApiError).status).toBe(status);
      expect(isStepUpRequiredError(captured)).toBe(false);
      expect(isCredentialGrantRequiredError(captured)).toBe(false);
    });

    it.each([
      ["missing data field", JSON.stringify({ code: 403, message: "forbidden" })],
      ["string data field", JSON.stringify({ code: 403, message: "forbidden", data: "STEP_UP_REQUIRED" })],
      ["array data field", JSON.stringify({ code: 403, message: "forbidden", data: ["STEP_UP_REQUIRED"] })],
    ])("rejects 403 response with missing or non-object data (%s) in both classifiers", async (_, body) => {
      fetchMock.mockResolvedValueOnce(createMockResponse(403, body));

      let captured: unknown;
      try {
        await request("/protected-action");
      } catch (error) {
        captured = error;
      }

      expect(captured).toBeInstanceOf(ApiError);
      expect((captured as ApiError).status).toBe(403);
      expect(isStepUpRequiredError(captured)).toBe(false);
      expect(isCredentialGrantRequiredError(captured)).toBe(false);
    });

  });

  it("sets Idempotency-Key only when the typed request option is supplied", async () => {
    fetchMock.mockResolvedValue(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: null })));

    await request("/overlay", { method: "POST", idempotencyKey: "overlay-key-0001" });
    await request("/read");

    const [, mutation] = fetchMock.mock.calls[0] as [string, RequestInit];
    const [, read] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(mutation.headers).toMatchObject({ "Idempotency-Key": "overlay-key-0001" });
    expect(read.headers).not.toHaveProperty("Idempotency-Key");
  });

  it("composes backup asset search and forwards proof plus AbortSignal", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {} }))
    );
    const controller = new AbortController();

    await apiClient.search("token-assets", {
      query: {
        schemaVersion: 1,
        root: { op: "term", field: "name", text: "synthetic" },
        scope: { mode: "current", repositoryIds: [], taskIds: [7], recoveryPointIds: [] },
        sort: "relevance",
        limit: 50,
        cursor: null,
      },
      secretRevealProof: "proof-assets",
      signal: controller.signal,
    });

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/asset-search");
    expect(init.method).toBe("POST");
    expect(init.signal).toBe(controller.signal);
    expect(init.headers).toMatchObject({
      Authorization: "Bearer token-assets",
      "X-Xirang-Step-Up": "proof-assets",
    });
  });

  it("composes backup overlays and forwards idempotency plus AbortSignal", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {} }))
    );
    const controller = new AbortController();

    await apiClient.createTag("token-assets", "synthetic-tag", "attempt-0001", controller.signal);

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/asset-tags");
    expect(init.signal).toBe(controller.signal);
    expect(init.headers).toMatchObject({ "Idempotency-Key": "attempt-0001" });
    expect(JSON.parse(String(init.body))).toEqual({ name: "synthetic-tag" });
  });

  it("composes backup content and forwards only the closed ticket product", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {} }))
    );
    const controller = new AbortController();

    await apiClient.issueTicket(
      "token-assets",
      { recoveryPointId: "a".repeat(32), entryId: "b".repeat(64) },
      {
        schemaVersion: 1,
        action: "preview",
        renderer: "metadata_hex",
        profile: "hex_v1",
        signal: controller.signal,
      }
    );

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe(
      `/api/v1/recovery-points/${"a".repeat(32)}/entries/${"b".repeat(64)}/delivery-tickets`
    );
    expect(init.signal).toBe(controller.signal);
    expect(JSON.parse(String(init.body))).toEqual({
      schema_version: 1,
      action: "preview",
      renderer: "metadata_hex",
      profile: "hex_v1",
    });
  });

  it("composes preview-source preparation and reuses CatalogStatus decoding", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          generation: null,
          latest_build: null,
          coverage: {
            status: "building",
            indexed_entries: 0,
            expected_entries: null,
            manifest_digest: "",
            observed_at: "2026-07-19T00:00:00Z",
          },
          staleness: { status: "fresh", observed_at: "2026-07-19T00:00:00Z", reason: null },
          content_availability: { available: false, reason: null },
          permissions: { list: true, preview: true, download: false },
        },
      }))
    );
    const controller = new AbortController();
    const ref = { recoveryPointId: "a".repeat(32), entryId: "b".repeat(64) };

    const mapped = await apiClient.preparePreviewSource("token-assets", ref, controller.signal);

    expect(mapped.status).toBe("available");
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe(
      `/api/v1/recovery-points/${ref.recoveryPointId}/entries/${ref.entryId}/preview-source`
    );
    expect(init.method).toBe("POST");
    expect(init.signal).toBe(controller.signal);
    expect(JSON.parse(String(init.body))).toEqual({ schema_version: 1 });
  });

  it("composes page-only audit, credential-audit and SLO APIs and forwards their requests", async () => {
    fetchMock.mockImplementation(async () =>
      createMockResponse(
        200,
        JSON.stringify({ code: 0, message: "ok", data: [], total: 0, page: 1, page_size: 20 })
      )
    );
    const controller = new AbortController();

    await expect(apiClient.getAuditLogs("token-audit", { username: "synthetic" })).resolves.toMatchObject({ items: [] });
    await expect(apiClient.getCredentialAuditEvents("token-credential-audit")).resolves.toMatchObject({ items: [] });
    await apiClient.getSLOSummary("token-slo", { signal: controller.signal });

    const calls = fetchMock.mock.calls as [string, RequestInit][];
    expect(calls.map(([url]) => url)).toEqual([
      "/api/v1/audit-logs?username=synthetic",
      "/api/v1/credential-audit-events",
      "/api/v1/slos/compliance-summary",
    ]);
    expect(calls[0][1].headers).toMatchObject({ Authorization: "Bearer token-audit" });
    expect(calls[1][1].headers).toMatchObject({ Authorization: "Bearer token-credential-audit" });
    expect(calls[2][1].signal).toBe(controller.signal);
  });
});

describe("apiClient 任务请求约束", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    fetchMock.mockResolvedValue(
      createMockResponse(
        200,
        JSON.stringify({
          data: {
            id: 101,
            name: "demo-task",
            status: "pending",
            node_id: 9
          }
        })
      )
    );
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    fetchMock.mockReset();
  });

  it("createTask 仅发送 rsync 相关字段且不包含 command", async () => {
    await apiClient.createTask("token-task", {
      name: "demo-task",
      nodeId: 9,
      executorType: "rsync",
      rsyncSource: "/data/source",
      rsyncTarget: "/data/target"
    });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    const body = JSON.parse(String(init.body));

    expect(url).toBe("/api/v1/tasks");
    expect(init.method).toBe("POST");
    expect(body).toMatchObject({
      name: "demo-task",
      node_id: 9,
      policy_id: null,
      rsync_source: "/data/source",
      rsync_target: "/data/target",
      executor_type: "rsync"
    });
    expect(body).not.toHaveProperty("command");
  });

  it("apiClient 不再暴露 execNodeCommand", () => {
    const raw = apiClient as Record<string, unknown>;
    expect(raw.execNodeCommand).toBeUndefined();
    expect("execNodeCommand" in raw).toBe(false);
  });

  it("apiClient 不暴露自动化规则页面专用的通用 CRUD 名称", () => {
    const raw = apiClient as Record<string, unknown>;
    for (const name of ["list", "listLogs", "create", "update", "delete"]) {
      expect(name in raw).toBe(false);
    }
  });

  it("getNodes 会禁用浏览器缓存，避免刷新拿到旧节点列表", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        200,
        JSON.stringify({
          code: 0,
          message: "ok",
          data: [],
        })
      )
    );

    await apiClient.getNodes("token-task");

    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(init.cache).toBe("no-cache");
  });

  it("高风险任务请求会附加 step-up proof header", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        200,
        JSON.stringify({ code: 0, message: "ok", data: { message: "triggered", run_id: 88 } })
      )
    );

    await apiClient.triggerTask("token-task", 101, "proof-1");

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/tasks/101/trigger");
    expect(init.headers).toMatchObject({
      Authorization: "Bearer token-task",
      "X-Xirang-Step-Up": "proof-1",
    });
  });

  it("Tasks 页普通备份触发使用 mode=backup 且不附加 step-up proof", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        202,
        JSON.stringify({ code: 0, message: "ok", data: { message: "triggered", run_id: 89 } })
      )
    );

    await expect(apiClient.triggerTaskBackup("token-task", 101)).resolves.toEqual({ runId: 89 });

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/tasks/101/trigger?mode=backup");
    expect(init.method).toBe("POST");
    expect(init.headers).toMatchObject({ Authorization: "Bearer token-task" });
    expect(init.headers).not.toHaveProperty("X-Xirang-Step-Up");
  });

  it("step-up proof 请求提交 TOTP code 和精确 action", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        200,
        JSON.stringify({ code: 0, message: "ok", data: { proof: "proof-1", expires_at: "2026-05-20T00:00:00Z", proof_ttl_seconds: 300 } })
      )
    );

    await apiClient.requestStepUpProof("token-task", "123456", "task.manual_trigger");

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/auth/step-up");
    expect(init.method).toBe("POST");
    expect(init.headers).toMatchObject({ Authorization: "Bearer token-task" });
    expect(JSON.parse(String(init.body))).toEqual({
      code: "123456",
      step_up_action: "task.manual_trigger",
    });
  });

  it("batch command 请求会附加 step-up proof header", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        200,
        JSON.stringify({ code: 0, message: "ok", data: { batch_id: "batch-1", task_ids: [], run_ids: [], retain: false } })
      )
    );

    await apiClient.createBatchCommand("token-task", [1], "uptime", undefined, false, "proof-2", "batch-idem-key-0001");

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/batch-commands");
    expect(init.headers).toMatchObject({
      Authorization: "Bearer token-task",
      "X-Xirang-Step-Up": "proof-2",
      "Idempotency-Key": "batch-idem-key-0001",
    });
  });

  it("forwards isolated step-up proofs for hold release and repository purge", async () => {
    fetchMock
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {} })))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: {} })));

    const recoveryPointId = "c".repeat(32);
    const holdId = "d".repeat(32);
    const repositoryId = "e".repeat(32);
    await apiClient.releaseRecoveryPointHold("token-lifecycle", recoveryPointId, holdId, {
      reason: "case-closed",
      stepUpProof: "hold-proof",
    });
    await apiClient.executeRepositoryPurge("token-lifecycle", repositoryId, {
      planId: "f".repeat(32),
      expectedRevision: 1,
      expectedImpactRevision: 11,
      reason: "approved-purge",
      stepUpProof: "purge-proof",
    });

    const [holdUrl, holdInit] = fetchMock.mock.calls[0] as [string, RequestInit];
    const [purgeUrl, purgeInit] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(holdUrl).toBe(`/api/v1/recovery-points/${recoveryPointId}/holds/${holdId}/release`);
    expect(purgeUrl).toBe(`/api/v1/backup-repositories/${repositoryId}/purges`);
    expect(holdInit.headers).toMatchObject({
      Authorization: "Bearer token-lifecycle",
      "X-Xirang-Step-Up": "hold-proof",
    });
    expect(purgeInit.headers).toMatchObject({
      Authorization: "Bearer token-lifecycle",
      "X-Xirang-Step-Up": "purge-proof",
    });
    expect(holdInit.headers).not.toMatchObject({ "X-Xirang-Step-Up": "purge-proof" });
    expect(purgeInit.headers).not.toMatchObject({ "X-Xirang-Step-Up": "hold-proof" });
  });
});

describe("apiClient 会话跳转", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    sessionStorage.clear();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("会保留当前完整相对路径作为登录返回地址", () => {
    expect(
      buildLoginRedirectPath({
        pathname: "/app/logs",
        search: "?task=7&level=error",
        hash: "#tail",
      })
    ).toBe("/login?redirect=%2Fapp%2Flogs%3Ftask%3D7%26level%3Derror%23tail");
  });

  it("登录页本身不会再附加 redirect 参数", () => {
    expect(
      buildLoginRedirectPath({
        pathname: "/login",
        search: "?redirect=%2Fapp%2Foverview",
        hash: "",
      })
    ).toBe("/login");
  });

  it("会拒绝站外 redirect 参数", () => {
    expect(normalizeRedirectTarget("https://evil.example/phish")).toBe("/app/overview");
    expect(normalizeRedirectTarget("//evil.example/phish")).toBe("/app/overview");
    expect(normalizeRedirectTarget("/\\evil.example/phish")).toBe("/app/overview");
  });

  it("STEP_UP_REQUIRED 可被识别且不会触发会话过期跳转", async () => {
    sessionStorage.setItem("xirang-auth-token", "token-1");
    sessionStorage.setItem("xirang-step-up-proof", "proof-1");
    sessionStorage.setItem("xirang-step-up-expires-at", String(Date.now() + 60_000));
    const originalHref = window.location.href;
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        403,
        JSON.stringify({
          code: 403,
          message: "需要二次验证",
          data: { error_code: "STEP_UP_REQUIRED", proof_ttl_seconds: 300 },
        })
      )
    );

    let captured: unknown;
    try {
      await apiClient.triggerTask("token-task", 101);
    } catch (error) {
      captured = error;
    }

    expect(captured).toBeInstanceOf(ApiError);
    expect(isStepUpRequiredError(captured)).toBe(true);
    expect(isCredentialGrantRequiredError(captured)).toBe(false);
    expect(sessionStorage.getItem("xirang-auth-token")).toBe("token-1");
    expect(sessionStorage.getItem("xirang-step-up-proof")).toBe("proof-1");
    expect(window.location.href).toBe(originalHref);
  });

  it("CREDENTIAL_GRANT_REQUIRED 可被识别且不会触发会话过期跳转", async () => {
    sessionStorage.setItem("xirang-auth-token", "token-1");
    sessionStorage.setItem("xirang-step-up-proof", "proof-1");
    sessionStorage.setItem("xirang-step-up-expires-at", String(Date.now() + 60_000));
    const originalHref = window.location.href;
    fetchMock.mockResolvedValueOnce(
      createMockResponse(
        403,
        JSON.stringify({
          code: 403,
          message: "需要凭据授权",
          data: { error_code: "CREDENTIAL_GRANT_REQUIRED", grant_scope: "ssh" },
        })
      )
    );

    let captured: unknown;
    try {
      await apiClient.triggerTask("token-task", 101);
    } catch (error) {
      captured = error;
    }

    expect(captured).toBeInstanceOf(ApiError);
    expect(isCredentialGrantRequiredError(captured)).toBe(true);
    expect(isStepUpRequiredError(captured)).toBe(false);
    expect(sessionStorage.getItem("xirang-auth-token")).toBe("token-1");
    expect(sessionStorage.getItem("xirang-step-up-proof")).toBe("proof-1");
    expect(window.location.href).toBe(originalHref);
  });

  it("401 会清除全部 action 级 step-up proof", async () => {
    const location = {
      href: "http://localhost/app/backups/data",
      hostname: "localhost",
      pathname: "/app/backups/data",
      search: "",
      hash: "",
    };
    vi.stubGlobal("window", { location, sessionStorage });
    sessionStorage.setItem("xirang-auth-token", "expired-token");
    saveStepUpProof(
      STEP_UP_ACTIONS.assetSecretReveal,
      "secret-proof-before-401",
      Date.now() + 45 * 60_000,
    );
    saveStepUpProof(
      STEP_UP_ACTIONS.taskManualTrigger,
      "task-proof-before-401",
      Date.now() + 60_000,
    );
    fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired", data: null })));

    await expect(request("/protected", { token: "expired-token" })).rejects.toMatchObject({ status: 401 });

    expect(sessionStorage.getItem("xirang-auth-token")).toBeNull();
    expect(sessionStorage.getItem("xirang-step-up-proofs-v2")).toBeNull();
    expect(location.href).toContain("/login?redirect=");
  });

  it("当前世代且无新 token 时，请求 token 的 401 仍会跳转登录", async () => {
    const location = {
      href: "http://localhost/app/backups/data",
      hostname: "localhost",
      pathname: "/app/backups/data",
      search: "?exportJobId=job-1&layout=table",
      hash: "",
    };
    vi.stubGlobal("window", { location, sessionStorage });
    fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })));

    await expect(request("/protected", { token: "request-token" })).rejects.toMatchObject({ status: 401 });

    expect(location.href).toContain("/login?redirect=");
    expect(location.href).not.toContain("exportJobId");
    expect(location.href).toContain("layout%3Dtable");
  });

  describe("sessionExpiryReturn", () => {
    const planHref = "/app/backups/recovery?recoveryPointId=rp-1&planId=plan-1&guided=1";
    const filesHref = "/app/backups/data?recoveryPointId=rp-1&exportJobId=job-1&layout=table#entry";

    function stubLocation(pathname: string, search = "", hash = "") {
      const location = { href: `http://localhost${pathname}${search}${hash}`, hostname: "localhost", pathname, search, hash };
      vi.stubGlobal("window", { location, sessionStorage });
      return location;
    }

    function redirectOf(href: string): string | null {
      return new URL(href, "http://localhost").searchParams.get("redirect");
    }

    it("returns the login to the named route while the browser still shows exactly `at`", async () => {
      const location = stubLocation("/app/backups/recovery", "?recoveryPointId=rp-1&planId=plan-1&guided=1");
      fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })));

      await expect(request("/protected", {
        method: "POST", token: "request-token", sessionExpiryReturn: { at: planHref, path: filesHref },
      })).rejects.toMatchObject({ status: 401 });

      expect(redirectOf(location.href)).toBe("/app/backups/data?recoveryPointId=rp-1&layout=table#entry");
    });

    it("uses the current location once the browser moved away from `at`", async () => {
      const location = stubLocation("/app/backups/overview", "?tab=health");
      fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })));

      await expect(request("/protected", {
        method: "POST", token: "request-token", sessionExpiryReturn: { at: planHref, path: filesHref },
      })).rejects.toMatchObject({ status: 401 });

      expect(redirectOf(location.href)).toBe("/app/backups/overview?tab=health");
    });

    it("matches `at` exactly, including the hash", async () => {
      const location = stubLocation("/app/backups/recovery", "?recoveryPointId=rp-1&planId=plan-1&guided=1", "#later");
      fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })));

      await expect(request("/protected", {
        method: "POST", token: "request-token", sessionExpiryReturn: { at: planHref, path: filesHref },
      })).rejects.toMatchObject({ status: 401 });

      expect(redirectOf(location.href)).toBe(`${planHref}#later`);
    });

    it.each([
      ["an absolute URL", "https://evil.example/app/backups/data"],
      ["a protocol-relative URL", "//evil.example/app/backups/data"],
      ["a backslash", "/app\\evil"],
      ["a non-app route", "/login?redirect=%2Fapp"],
      ["surrounding whitespace", " /app/backups/data"],
    ])("ignores %s as the return route", async (_label, path) => {
      const location = stubLocation("/app/backups/recovery", "?recoveryPointId=rp-1&planId=plan-1&guided=1");
      fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })));

      await expect(request("/protected", {
        method: "POST", token: "request-token", sessionExpiryReturn: { at: planHref, path },
      })).rejects.toMatchObject({ status: 401 });

      expect(redirectOf(location.href)).toBe(planHref);
    });

    it("leaves requests without it on the current location", async () => {
      const location = stubLocation("/app/backups/recovery", "?recoveryPointId=rp-1&planId=plan-1&guided=1");
      fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })));

      await expect(request("/protected", { token: "request-token" })).rejects.toMatchObject({ status: 401 });

      expect(redirectOf(location.href)).toBe(planHref);
    });

    it("never redirects for a stale session's 401 or a non-401 failure", async () => {
      const location = stubLocation("/app/backups/recovery", "?recoveryPointId=rp-1&planId=plan-1&guided=1");
      const originalHref = location.href;
      sessionStorage.setItem("xirang-auth-token", "new-token");
      fetchMock
        .mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })))
        .mockResolvedValueOnce(createMockResponse(403, JSON.stringify({ code: 403, message: "denied" })));
      const options = {
        method: "POST" as const, token: "old-token", sessionExpiryReturn: { at: planHref, path: filesHref },
      };

      await expect(request("/protected", options)).rejects.toMatchObject({ status: 401 });
      await expect(request("/protected", { ...options, token: "new-token" })).rejects.toMatchObject({ status: 403 });

      expect(location.href).toBe(originalHref);
      expect(sessionStorage.getItem("xirang-auth-token")).toBe("new-token");
    });

    it("is never sent with the request", async () => {
      stubLocation("/app/backups/recovery");
      fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: null })));

      await request("/protected", {
        method: "POST", token: "request-token", body: { a: 1 }, sessionExpiryReturn: { at: planHref, path: filesHref },
      });

      const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
      const sent = `${url}${JSON.stringify(init.headers)}${String(init.body)}`;
      expect(sent).not.toContain("backups/data");
      expect(sent).not.toContain("guided");
    });
  });

  it("延迟到达的旧 401 不会清掉新会话或跳转", async () => {
    const location = {
      href: "http://localhost/app/overview",
      hostname: "localhost",
      pathname: "/app/overview",
      search: "",
      hash: "",
    };
    vi.stubGlobal("window", { location, sessionStorage });
    sessionStorage.setItem("xirang-auth-token", "old-token");
    saveStepUpProof(STEP_UP_ACTIONS.taskManualTrigger, "old-proof", Date.now() + 60_000);

    let resolveBody!: (value: string) => void;
    const body = new Promise<string>((resolve) => {
      resolveBody = resolve;
    });
    fetchMock.mockResolvedValueOnce({
      status: 401,
      ok: false,
      headers: { get: vi.fn().mockReturnValue(null) },
      text: vi.fn(() => body),
    } as unknown as Response);

    const pending = request("/protected", { token: "old-token" });
    await Promise.resolve();

    sessionStorage.setItem("xirang-auth-token", "new-token");
    saveStepUpProof(STEP_UP_ACTIONS.taskManualTrigger, "new-proof", Date.now() + 60_000);
    bumpAuthSessionGeneration();

    resolveBody(JSON.stringify({ code: 401, message: "expired" }));
    await expect(pending).rejects.toMatchObject({ status: 401 });

    expect(sessionStorage.getItem("xirang-auth-token")).toBe("new-token");
    expect(sessionStorage.getItem("xirang-step-up-proofs-v2")).toContain("new-proof");
    expect(location.href).toBe("http://localhost/app/overview");
  });

  it("同一用户退出再登录后，旧 401 不能清掉新会话", async () => {
    const location = {
      href: "http://localhost/app/overview",
      hostname: "localhost",
      pathname: "/app/overview",
      search: "",
      hash: "",
    };
    vi.stubGlobal("window", { location, sessionStorage });
    sessionStorage.setItem("xirang-auth-token", "same-user-token");
    bumpAuthSessionGeneration();

    let resolveBody!: (value: string) => void;
    const body = new Promise<string>((resolve) => {
      resolveBody = resolve;
    });
    fetchMock.mockResolvedValueOnce({
      status: 401,
      ok: false,
      headers: { get: vi.fn().mockReturnValue(null) },
      text: vi.fn(() => body),
    } as unknown as Response);

    const pending = request("/protected", { token: "same-user-token" });
    await Promise.resolve();

    sessionStorage.removeItem("xirang-auth-token");
    bumpAuthSessionGeneration();
    sessionStorage.setItem("xirang-auth-token", "same-user-token");
    saveStepUpProof(STEP_UP_ACTIONS.assetSecretReveal, "relogin-proof", Date.now() + 60_000);
    bumpAuthSessionGeneration();

    resolveBody(JSON.stringify({ code: 401, message: "expired" }));
    await expect(pending).rejects.toMatchObject({ status: 401 });

    expect(sessionStorage.getItem("xirang-auth-token")).toBe("same-user-token");
    expect(sessionStorage.getItem("xirang-step-up-proofs-v2")).toContain("relogin-proof");
    expect(location.href).toBe("http://localhost/app/overview");
  });
});

describe("dev direct API fallback", () => {
  const fetchMock = vi.fn();
  const directBase = "http://127.0.0.1:8080/api/v1";

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    vi.unstubAllEnvs();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
  });

  it("未显式直连时 localhost 网络错误和 404 都不会 fallback", async () => {
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(request("/health")).rejects.toThrow("Failed to fetch");
    expect(fetchMock).toHaveBeenCalledTimes(1);

    fetchMock.mockReset();
    fetchMock.mockResolvedValueOnce(createMockResponse(404, "missing"));
    await expect(request("/health")).rejects.toMatchObject({ status: 404 });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(String(fetchMock.mock.calls[0]?.[0])).toBe("/api/v1/health");

    fetchMock.mockReset();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(fetchWithFallback("/audit-logs/export", { method: "GET" })).rejects.toThrow("Failed to fetch");
    expect(fetchMock).toHaveBeenCalledTimes(1);

    fetchMock.mockReset();
    fetchMock.mockResolvedValueOnce(createMockResponse(404, "missing"));
    const notFound = await fetchWithFallback("/audit-logs/export", { method: "GET" });
    expect(notFound.status).toBe(404);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });


  it("开发显式直连仅对未认证 GET 重试，且不复制 Authorization 或 step-up", async () => {
    vi.stubEnv("VITE_DEV_API_DIRECT_URL", directBase);

    fetchMock
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: { ok: true } })));
    await expect(request("/health")).resolves.toEqual({ ok: true });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(String(fetchMock.mock.calls[1]?.[0])).toBe(`${directBase}/health`);
    expect(fetchMock.mock.calls[1]?.[1]).not.toMatchObject({
      headers: expect.objectContaining({
        Authorization: expect.anything(),
      }),
    });

    fetchMock.mockReset();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(request("/protected", { token: "secret-token", stepUpProof: "step-proof" })).rejects.toThrow("Failed to fetch");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(String(fetchMock.mock.calls[0]?.[0])).toBe("/api/v1/protected");

    fetchMock.mockReset();
    fetchMock
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockResolvedValueOnce(createMockResponse(200, "csv"));
    const exported = await fetchWithFallback("/audit-logs/export", { method: "GET" });
    expect(exported.status).toBe(200);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(String(fetchMock.mock.calls[1]?.[0])).toBe(`${directBase}/audit-logs/export`);

    fetchMock.mockReset();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(fetchWithFallback("/audit-logs/export", {
      method: "GET",
      headers: {
        Authorization: "Bearer secret-token",
        "X-Xirang-Step-Up": "step-proof",
      },
    })).rejects.toThrow("Failed to fetch");
    expect(fetchMock).toHaveBeenCalledTimes(1);

    fetchMock.mockReset();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(request("/batch/create", { method: "POST", body: { name: "n" } })).rejects.toThrow("Failed to fetch");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls[0]?.[1]).toMatchObject({ method: "POST" });

    fetchMock.mockReset();
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(fetchWithFallback("/batch/create", { method: "POST" })).rejects.toThrow("Failed to fetch");
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("开发显式直连对未认证 GET 的 404 会再试一次", async () => {
    vi.stubEnv("VITE_DEV_API_DIRECT_URL", directBase);
    fetchMock
      .mockResolvedValueOnce(createMockResponse(404, "missing"))
      .mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, message: "ok", data: { ok: true } })));
    await expect(request("/health")).resolves.toEqual({ ok: true });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(String(fetchMock.mock.calls[1]?.[0])).toBe(`${directBase}/health`);
  });
});

describe("auth transition barrier", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    sessionStorage.clear();
    clearAuthTransitionBarrier();
    dismissTOTPActivationFailure();
  });

  afterEach(() => {
    clearAuthTransitionBarrier();
    dismissTOTPActivationFailure();
    vi.unstubAllGlobals();
  });

  it("阻断期间在发起请求前拒绝不匹配的调用", async () => {
    const id = beginAuthTransitionBarrier();
    await expect(request("/nodes", { token: "old-token" })).rejects.toBeInstanceOf(AuthTransitionRejectedError);
    await expect(fetchWithFallback("/exports", { method: "GET" })).rejects.toBeInstanceOf(AuthTransitionRejectedError);
    expect(fetchMock).not.toHaveBeenCalled();
    releaseAuthTransitionBarrier(id);
  });

  it("只放行匹配 authTransitionId 的 verify，并仍处理它自己的 401", async () => {
    const location = {
      href: "http://localhost/app/settings",
      hostname: "localhost",
      pathname: "/app/settings",
      search: "",
      hash: "",
    };
    vi.stubGlobal("window", { location, sessionStorage });
    sessionStorage.setItem("xirang-auth-token", "old-token");

    let resolveOld!: (value: string) => void;
    const oldBody = new Promise<string>((resolve) => {
      resolveOld = resolve;
    });
    fetchMock.mockResolvedValueOnce({
      status: 401,
      ok: false,
      headers: { get: vi.fn().mockReturnValue(null) },
      text: vi.fn(() => oldBody),
    } as unknown as Response);
    const stale = request("/protected", { token: "old-token" });
    await Promise.resolve();

    const id = beginAuthTransitionBarrier();
    bumpAuthSessionGeneration();
    resolveOld(JSON.stringify({ code: 401, message: "expired" }));
    await expect(stale).rejects.toMatchObject({ status: 401 });
    expect(sessionStorage.getItem("xirang-auth-token")).toBe("old-token");
    expect(location.href).toBe("http://localhost/app/settings");

    fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired", data: null })));
    await expect(request("/auth/2fa/verify", {
      method: "POST",
      token: "old-token",
      authTransitionId: id,
      body: { code: "123456", enrollment_id: "enrollment" },
    })).rejects.toMatchObject({ status: 401 });
    expect(sessionStorage.getItem("xirang-auth-token")).toBeNull();
    expect(location.href).toContain("/login?redirect=");
  });
});

describe("requestStream", () => {
  const fetchMock = vi.fn();
  const streamPath = "/system/backups/web/xirang-20261017-010203.db/download";
  const digest = "a".repeat(64);

  function countingBody(totalBytes: number, chunkBytes: number) {
    const state = { pulled: 0, cancelled: false };
    const stream = new ReadableStream<Uint8Array>({
      pull(controller) {
        if (state.pulled >= totalBytes) {
          controller.close();
          return;
        }
        const size = Math.min(chunkBytes, totalBytes - state.pulled);
        state.pulled += size;
        controller.enqueue(new Uint8Array(size).fill(0x61));
      },
      cancel() {
        state.cancelled = true;
      },
    }, { highWaterMark: 0 });
    return { stream, state };
  }

  function stubLocation() {
    const location = {
      href: "http://localhost/app/settings?tab=maintenance",
      hostname: "localhost",
      pathname: "/app/settings",
      search: "?tab=maintenance",
      hash: "",
    };
    vi.stubGlobal("window", { location, sessionStorage });
    return location;
  }

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    vi.unstubAllEnvs();
    sessionStorage.clear();
    clearAuthTransitionBarrier();
  });

  afterEach(() => {
    clearAuthTransitionBarrier();
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
    sessionStorage.clear();
  });

  it("sends auth, proof and strong If-Match without caching or redirects and leaves a tar body unread", async () => {
    const { stream, state } = countingBody(4096, 512);
    const tar = new Response(stream, { status: 200, headers: { "Content-Type": "application/x-tar" } });
    fetchMock.mockResolvedValueOnce(tar);

    const response = await requestStream(streamPath, { token: "token-1", stepUpProof: "proof-1", ifMatch: `"${digest}"` });

    expect(response).toBe(tar);
    expect(response.bodyUsed).toBe(false);
    expect(state.pulled).toBe(0);
    expect(state.cancelled).toBe(false);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe(`/api/v1${streamPath}`);
    expect(init).toMatchObject({ method: "GET", cache: "no-store", redirect: "error", body: undefined });
    expect(init.headers).toEqual({
      Authorization: "Bearer token-1",
      "X-Xirang-Step-Up": "proof-1",
      "If-Match": `"${digest}"`,
    });
  });

  it("never retries or falls back to the dev direct API", async () => {
    vi.stubEnv("VITE_DEV_API_DIRECT_URL", "http://127.0.0.1:8080/api/v1");
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(requestStream(streamPath, { token: "token-1" })).rejects.toThrow("Failed to fetch");
    expect(fetchMock).toHaveBeenCalledTimes(1);

    fetchMock.mockReset();
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ code: 404, message: "missing", data: { error_code: "BACKUP_NOT_FOUND" } }), { status: 404 }));
    await expect(requestStream(streamPath)).rejects.toMatchObject({ status: 404, httpStatus: 404 });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(String(fetchMock.mock.calls[0]?.[0])).toBe(`/api/v1${streamPath}`);
  });

  it("rejects before fetching while an unrelated auth transition is active", async () => {
    const id = beginAuthTransitionBarrier();
    await expect(requestStream(streamPath, { token: "token-1" })).rejects.toBeInstanceOf(AuthTransitionRejectedError);
    expect(fetchMock).not.toHaveBeenCalled();
    releaseAuthTransitionBarrier(id);
  });

  it("reads at most 64 KiB of an error body and cancels the rest", async () => {
    const { stream, state } = countingBody(1024 * 1024, 16 * 1024);
    fetchMock.mockResolvedValueOnce(new Response(stream, { status: 503, headers: { "Content-Type": "text/plain" } }));

    const error = await requestStream(streamPath, { token: "token-1" }).catch((caught: unknown) => caught);

    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 503, httpStatus: 503 });
    expect((error as ApiError).detail).toHaveLength(64 * 1024);
    expect(state.pulled).toBeLessThanOrEqual(64 * 1024 + 16 * 1024);
    expect(state.cancelled).toBe(true);
  });

  it("treats an unbounded non-tar 200 as a protocol error without buffering it", async () => {
    const { stream, state } = countingBody(8 * 1024 * 1024, 32 * 1024);
    fetchMock.mockResolvedValueOnce(new Response(stream, { status: 200, headers: { "Content-Type": "application/octet-stream" } }));

    await expect(requestStream(streamPath, { token: "token-1" })).rejects.toMatchObject({ status: 502, httpStatus: 200, detail: undefined });
    expect(state.pulled).toBeLessThanOrEqual(64 * 1024 + 32 * 1024);
    expect(state.cancelled).toBe(true);
  });

  it("raises a 200 JSON error envelope by its code and a 200 success envelope as a protocol error", async () => {
    const changed = { code: 412, message: "备份已变化", data: { error_code: "BACKUP_CHANGED" } };
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(changed), { status: 200, headers: { "Content-Type": "application/json" } }));
    await expect(requestStream(streamPath, { token: "token-1" })).rejects.toMatchObject({
      status: 412,
      httpStatus: 200,
      message: "备份已变化",
      detail: changed,
    });

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ code: 0, message: "ok", data: {} }), { status: 200, headers: { "Content-Type": "application/json" } }));
    await expect(requestStream(streamPath, { token: "token-1" })).rejects.toMatchObject({ status: 502, httpStatus: 200 });
  });

  it("keeps the request error envelope, detail and Retry-After for stream errors", async () => {
    const busy = { code: 429, message: "下载繁忙", data: { error_code: "BACKUP_DOWNLOAD_BUSY" } };
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(busy), { status: 429, headers: { "Retry-After": "5" } }));
    await expect(requestStream(streamPath, { token: "token-1" })).rejects.toMatchObject({
      status: 429,
      httpStatus: 429,
      message: "下载繁忙",
      detail: busy,
      retryAfter: 5,
    });

    const grant = { code: 403, message: "需要授权", data: { error_code: "CREDENTIAL_GRANT_REQUIRED" } };
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(grant), { status: 403 }));
    const denied = await requestStream(streamPath, { token: "token-1" }).catch((caught: unknown) => caught);
    expect(isCredentialGrantRequiredError(denied)).toBe(true);
  });

  it("invalidates the current session on its own 401", async () => {
    const location = stubLocation();
    sessionStorage.setItem("xirang-auth-token", "token-1");
    saveStepUpProof(STEP_UP_ACTIONS.taskManualTrigger, "proof-before-401", Date.now() + 60_000);
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ code: 401, message: "expired", data: null }), { status: 401 }));

    await expect(requestStream(streamPath, { token: "token-1" })).rejects.toMatchObject({ status: 401 });

    expect(sessionStorage.getItem("xirang-auth-token")).toBeNull();
    expect(sessionStorage.getItem("xirang-step-up-proofs-v2")).toBeNull();
    expect(location.href).toContain("/login?redirect=");
  });

  it("does not clear a newer session when a stale 401 body finishes after A→B→A", async () => {
    const location = stubLocation();
    sessionStorage.setItem("xirang-auth-token", "token-a");
    let controller!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({
      start(streamController) {
        controller = streamController;
      },
    });
    fetchMock.mockResolvedValueOnce(new Response(body, { status: 401 }));

    const pending = requestStream(streamPath, { token: "token-a" });
    await Promise.resolve();

    sessionStorage.removeItem("xirang-auth-token");
    bumpAuthSessionGeneration();
    sessionStorage.setItem("xirang-auth-token", "token-b");
    bumpAuthSessionGeneration();
    sessionStorage.setItem("xirang-auth-token", "token-a");
    saveStepUpProof(STEP_UP_ACTIONS.taskManualTrigger, "relogin-proof", Date.now() + 60_000);
    bumpAuthSessionGeneration();

    controller.enqueue(new TextEncoder().encode(JSON.stringify({ code: 401, message: "expired" })));
    controller.close();
    await expect(pending).rejects.toMatchObject({ status: 401 });

    expect(sessionStorage.getItem("xirang-auth-token")).toBe("token-a");
    expect(sessionStorage.getItem("xirang-step-up-proofs-v2")).toContain("relogin-proof");
    expect(location.href).toBe("http://localhost/app/settings?tab=maintenance");
    expect(readSessionExpiredNotice()).toBe(false);
  });
});

describe("session expired notice", () => {
  const fetchMock = vi.fn();

  function stubLocation(pathname = "/app/tasks", search = "", hash = "") {
    const location = {
      href: `http://localhost${pathname}${search}${hash}`,
      hostname: "localhost",
      pathname,
      search,
      hash,
    };
    vi.stubGlobal("window", { location, sessionStorage });
    return location;
  }

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    sessionStorage.clear();
    clearAuthTransitionBarrier();
    dismissTOTPActivationFailure();
    clearSessionExpiredNotice();
  });

  afterEach(() => {
    clearAuthTransitionBarrier();
    dismissTOTPActivationFailure();
    clearSessionExpiredNotice();
    sessionStorage.clear();
    vi.unstubAllGlobals();
  });

  it("sets a non-sensitive one-shot marker on a current protected 401 and keeps exportJobId stripped", async () => {
    const location = stubLocation("/app/backups/data", "?exportJobId=job-1&layout=table");
    sessionStorage.setItem("xirang-auth-token", "secret-token-value");
    fetchMock.mockResolvedValueOnce(
      createMockResponse(401, JSON.stringify({ code: 401, message: "expired for admin@example.com" })),
    );

    await expect(request("/protected", { token: "secret-token-value" })).rejects.toMatchObject({ status: 401 });

    expect(readSessionExpiredNotice()).toBe(true);
    expect(sessionStorage.getItem("xirang-session-expired-notice")).toBe("1");
    expect(sessionStorage.getItem("xirang-auth-token")).toBeNull();
    expect(location.href).toBe("/login?redirect=%2Fapp%2Fbackups%2Fdata%3Flayout%3Dtable");

    clearSessionExpiredNotice();
    expect(readSessionExpiredNotice()).toBe(false);
  });

  it("sets the notice on a current protected requestStream 401", async () => {
    const location = stubLocation("/app/settings", "?tab=maintenance");
    sessionStorage.setItem("xirang-auth-token", "token-1");
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ code: 401, message: "expired" }), { status: 401 }),
    );

    await expect(requestStream("/system/backups/web/a.db/download", { token: "token-1" })).rejects.toMatchObject({
      status: 401,
    });

    expect(readSessionExpiredNotice()).toBe(true);
    expect(location.href).toContain("/login?redirect=");
  });

  it.each([
    "/auth/logout",
    "/auth/login",
    "/auth/captcha",
    "/auth/2fa/login",
    "/auth/recovery/enrollment/verify",
  ])("does not publish a session expired notice or redirect for %s 401", async (path) => {
    const location = stubLocation("/app/tasks");
    const originalHref = location.href;
    sessionStorage.setItem("xirang-auth-token", "token-1");
    fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "unauthorized" })));

    await expect(request(path, { method: "POST", token: "token-1" })).rejects.toMatchObject({ status: 401 });

    expect(readSessionExpiredNotice()).toBe(false);
    expect(sessionStorage.getItem("xirang-auth-token")).toBe("token-1");
    expect(location.href).toBe(originalHref);
  });

  it("does not publish the notice for a stale 401 or a post-logout /auth/logout 401", async () => {
    const location = stubLocation("/app/tasks");
    const originalHref = location.href;
    sessionStorage.setItem("xirang-auth-token", "old-token");

    let resolveBody!: (value: string) => void;
    const body = new Promise<string>((resolve) => {
      resolveBody = resolve;
    });
    fetchMock.mockResolvedValueOnce({
      status: 401,
      ok: false,
      headers: { get: vi.fn().mockReturnValue(null) },
      text: vi.fn(() => body),
    } as unknown as Response);

    const stale = request("/tasks", { token: "old-token" });
    await Promise.resolve();
    sessionStorage.removeItem("xirang-auth-token");
    bumpAuthSessionGeneration();
    resolveBody(JSON.stringify({ code: 401, message: "expired" }));
    await expect(stale).rejects.toMatchObject({ status: 401 });

    fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "revoked" })));
    await expect(request("/auth/logout", { method: "POST", token: "old-token" })).rejects.toMatchObject({
      status: 401,
    });

    expect(readSessionExpiredNotice()).toBe(false);
    expect(location.href).toBe(originalHref);
  });

  it("clears any leftover notice on auth generation bump and activation failure notice", async () => {
    const location = stubLocation("/app/settings");
    sessionStorage.setItem("xirang-session-expired-notice", "1");
    bumpAuthSessionGeneration();
    expect(readSessionExpiredNotice()).toBe(false);

    publishTOTPActivationFailure("install-failed");
    fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })));
    await expect(request("/protected", { token: "token-1" })).rejects.toMatchObject({ status: 401 });

    expect(readSessionExpiredNotice()).toBe(false);
    expect(location.href).toContain("/login?redirect=");

    sessionStorage.setItem("xirang-session-expired-notice", "1");
    publishTOTPActivationFailure("uncertain");
    expect(readSessionExpiredNotice()).toBe(false);
  });

  it("tolerates throwing sessionStorage during 401 expiry and notice helpers", async () => {
    const throwingStorage = {
      getItem: vi.fn(() => {
        throw new Error("blocked");
      }),
      setItem: vi.fn(() => {
        throw new Error("quota");
      }),
      removeItem: vi.fn(() => {
        throw new Error("blocked");
      }),
    } as unknown as Storage;
    const location = {
      href: "http://localhost/app/tasks",
      hostname: "localhost",
      pathname: "/app/tasks",
      search: "",
      hash: "",
    };
    vi.stubGlobal("window", { location, sessionStorage: throwingStorage });
    fetchMock.mockResolvedValueOnce(createMockResponse(401, JSON.stringify({ code: 401, message: "expired" })));

    await expect(request("/protected", { token: "token-1" })).rejects.toMatchObject({ status: 401 });
    expect(location.href).toBe("/login?redirect=%2Fapp%2Ftasks");
    expect(readSessionExpiredNotice()).toBe(false);
    expect(() => clearSessionExpiredNotice()).not.toThrow();
  });
});
