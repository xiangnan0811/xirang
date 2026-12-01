import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./core";
import { mapBackupSourcesConfig, wireBackupSourcesConfig } from "./backup-sources";
import {
  ComposedPreflightPayloadError,
  createComposedTaskApi,
  isComposedServiceUnavailable,
  mapComposedPreflightResult,
} from "./composed-task-api";
import { createTasksApi } from "./tasks-api";
import type { BackupSourcesConfig } from "@/types/domain";

function createMockResponse(status = 200, body = "") {
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: { get: vi.fn().mockReturnValue(null) },
    text: vi.fn().mockResolvedValue(body),
  } as unknown as Response;
}

function envelope(data: unknown, code = 0) {
  return JSON.stringify({ code, message: "ok", data });
}

const rawSources = {
  version: 1,
  sources: [
    { id: "files-1", kind: "files", path: "/srv/app", output: "files/app", excludes: ["*.tmp", "cache/"] },
    { id: "sqlite-1", kind: "sqlite", path: "/srv/app/app.db", output: "files/app/app.db" },
    { id: "postgres-1", kind: "postgres", credential_id: 4, database: "app", output: "postgres/app.sql" },
  ],
};

const config: BackupSourcesConfig = {
  version: 1,
  sources: [
    { id: "files-1", kind: "files", path: "/srv/app", output: "files/app", excludes: ["*.tmp", "cache/"] },
    { id: "sqlite-1", kind: "sqlite", path: "/srv/app/app.db", output: "files/app/app.db" },
    { id: "postgres-1", kind: "postgres", credentialId: 4, database: "app", output: "postgres/app.sql" },
  ],
};

describe("backup sources mapping", () => {
  it("maps the closed config and round-trips the exact wire keys", () => {
    expect(mapBackupSourcesConfig(rawSources)).toEqual(config);
    expect(wireBackupSourcesConfig(config)).toEqual(rawSources);
  });

  it("omits empty excludes and kind-foreign fields on the wire", () => {
    const wired = wireBackupSourcesConfig({
      version: 1,
      sources: [{ id: "files-1", kind: "files", path: "/", output: "root", excludes: [] }],
    });
    expect(wired.sources[0]).toEqual({ id: "files-1", kind: "files", path: "/", output: "root" });
  });

  it.each([
    ["unknown version", { ...rawSources, version: 2 }],
    ["unknown top-level field", { ...rawSources, extra: true }],
    ["unknown kind", { version: 1, sources: [{ id: "x-1", kind: "mysql", output: "db" }] }],
    ["kind-foreign field", { version: 1, sources: [{ id: "files-1", kind: "files", path: "/a", output: "a", database: "x" }] }],
    ["duplicate id", { version: 1, sources: [rawSources.sources[1], rawSources.sources[1]] }],
    ["bad id", { version: 1, sources: [{ id: "Files_1", kind: "sqlite", path: "/a.db", output: "a" }] }],
    ["non-positive credential", { version: 1, sources: [{ ...rawSources.sources[2], credential_id: 0 }] }],
    ["empty exclude", { version: 1, sources: [{ ...rawSources.sources[0], excludes: [""] }] }],
    ["missing sources", { version: 1 }],
    ["null", null],
  ])("rejects the whole config for %s", (_label, raw) => {
    expect(mapBackupSourcesConfig(raw)).toBeNull();
  });
});

describe("composed task API", () => {
  const fetchMock = vi.fn();
  const tasksApi = createTasksApi();
  const composedApi = createComposedTaskApi();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  const bodyOf = (call: number) => JSON.parse(String((fetchMock.mock.calls[call][1] as RequestInit).body));

  it("creates a composed task with backup_sources and no executor config or rsync source", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(201, envelope({
      id: 90, name: "app", status: "pending", node_id: 3, executor_type: "composed",
      enabled: false, revision: "1", backup_sources: rawSources,
    }, 201)));

    const task = await tasksApi.createTask("token", {
      name: "app",
      nodeId: 3,
      executorType: "composed",
      backupSources: config,
      cronSpec: "",
    });

    const body = bodyOf(0);
    expect(body.executor_type).toBe("composed");
    expect(body.backup_sources).toEqual(rawSources);
    expect(body).not.toHaveProperty("enabled");
    expect(body.executor_config).toBeUndefined();
    expect(task.executorType).toBe("composed");
    expect(task.backupSources).toEqual(config);
    expect(task.enabled).toBe(false);
  });

  it("maps an unreadable composed config to null and leaves the managed summary optional", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, envelope({
      id: 91, name: "app", status: "pending", node_id: 3, executor_type: "composed",
      backup_sources: { version: 9, sources: [] },
    })));
    const task = await tasksApi.getTask("token", 91);
    expect(task.backupSources).toBeNull();
    expect(task.rsyncPublication).toBeUndefined();
  });

  it("reuses the Rsync publication summary for composed tasks when present", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, envelope({
      id: 92, name: "app", status: "pending", node_id: 3, executor_type: "composed",
      backup_sources: rawSources,
      rsync_publication: { mode: "versioned_full_copy", state: "preflight_required", reason_code: "preflight_required" },
    })));
    const task = await tasksApi.getTask("token", 92);
    expect(task.rsyncPublication).toMatchObject({ mode: "versioned_full_copy", state: "preflight_required" });
  });

  it("sends the full source list on a revisioned update only when provided", async () => {
    fetchMock.mockResolvedValue(createMockResponse(200, envelope({
      id: 93, name: "app", status: "pending", node_id: 3, executor_type: "composed", backup_sources: rawSources,
    })));
    await tasksApi.updateTask("token", 93, { expectedRevision: "4", backupSources: config });
    await tasksApi.updateTask("token", 93, { expectedRevision: "5", name: "renamed" });
    expect(bodyOf(0)).toEqual({ expected_revision: "4", backup_sources: rawSources });
    expect(bodyOf(1)).toEqual({ expected_revision: "5", name: "renamed" });
  });

  it("posts the draft preflight and maps per-source codes", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, envelope({
      ready: false,
      sources: [
        { id: "files-1", status: "ready" },
        { id: "sqlite-1", status: "blocked", code: "tool_unavailable" },
        { id: "postgres-1", status: "blocked", code: "future_code" },
      ],
    })));

    const result = await composedApi.preflight("token", { nodeId: 3, backupSources: config });

    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toContain("/tasks/composed/preflight");
    expect(init.method).toBe("POST");
    expect(bodyOf(0)).toEqual({ node_id: 3, backup_sources: rawSources });
    expect(result).toEqual({
      ready: false,
      sources: [
        { id: "files-1", status: "ready" },
        { id: "sqlite-1", status: "blocked", code: "tool_unavailable" },
        { id: "postgres-1", status: "blocked", code: "unknown" },
      ],
    });
  });

  it.each([
    ["missing source", { ready: true, sources: [{ id: "a", status: "ready" }] }, ["a", "b"]],
    ["extra source", { ready: true, sources: [{ id: "a", status: "ready" }, { id: "c", status: "ready" }] }, ["a"]],
    ["duplicate source", { ready: true, sources: [{ id: "a", status: "ready" }, { id: "a", status: "ready" }] }, ["a", "b"]],
    ["ready contradicts blocked", { ready: true, sources: [{ id: "a", status: "blocked", code: "unsupported" }] }, ["a"]],
    ["unknown status", { ready: false, sources: [{ id: "a", status: "pending" }] }, ["a"]],
    ["non-boolean ready", { ready: "yes", sources: [] }, []],
  ])("rejects a preflight answer with %s", (_label, raw, ids) => {
    expect(() => mapComposedPreflightResult(raw, ids)).toThrow(ComposedPreflightPayloadError);
  });

  it("activates with the string revision and maps the returned task", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, envelope({
      id: 94, name: "app", status: "pending", node_id: 3, executor_type: "composed",
      enabled: false, revision: "18446744073709551615", backup_sources: rawSources,
    })));

    const task = await composedApi.activate("token", 94, { expectedRevision: "18446744073709551614" });

    expect((fetchMock.mock.calls[0] as [string])[0]).toContain("/tasks/94/composed/activate");
    expect(bodyOf(0)).toEqual({ expected_revision: "18446744073709551614" });
    expect(task.revision).toBe("18446744073709551615");
    expect(task.enabled).toBe(false);
  });

  it("treats 501-504 as setup service unavailable", () => {
    const unavailable = new ApiError(503, "unavailable");
    unavailable.httpStatus = 503;
    const rejected = new ApiError(400, "bad");
    rejected.httpStatus = 400;
    expect(isComposedServiceUnavailable(unavailable)).toBe(true);
    expect(isComposedServiceUnavailable(rejected)).toBe(false);
    expect(isComposedServiceUnavailable(new Error("x"))).toBe(false);
  });
});
