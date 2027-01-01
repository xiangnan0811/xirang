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

  const tokenA = "a".repeat(64);
  const tokenB = "b".repeat(64);
  const overMaxTokens = Array.from({ length: 129 }, (_, index) => index.toString(16).padStart(64, "0"));

  it("maps and round-trips v2 backup_sources with sorted pause_targets and preserves legacy pause_writers", () => {
    const rawV2 = {
      version: 2,
      sources: [
        {
          id: "app",
          kind: "files",
          node_id: 1,
          path: "/srv/app",
          output: "app",
          excludes: ["*.tmp"],
          pause_writers: true,
          pause_targets: [tokenB, tokenA],
        },
        { id: "legacy", kind: "files", node_id: 1, path: "/srv/legacy", output: "legacy", pause_writers: true },
        { id: "assets", kind: "files", node_id: 3, path: "/srv/assets", output: "assets" },
        { id: "db", kind: "postgres", node_id: 2, credential_id: 4, database: "app", output: "db.dump" },
      ],
    };
    const configV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        {
          id: "app",
          kind: "files",
          nodeId: 1,
          path: "/srv/app",
          output: "app",
          excludes: ["*.tmp"],
          pauseWriters: true,
          pauseTargets: [tokenA, tokenB],
        },
        { id: "legacy", kind: "files", nodeId: 1, path: "/srv/legacy", output: "legacy", excludes: [], pauseWriters: true },
        { id: "assets", kind: "files", nodeId: 3, path: "/srv/assets", output: "assets", excludes: [] },
        { id: "db", kind: "postgres", nodeId: 2, credentialId: 4, database: "app", output: "db.dump" },
      ],
    };
    expect(mapBackupSourcesConfig(rawV2)).toEqual(configV2);
    expect(wireBackupSourcesConfig(configV2)).toEqual({
      ...rawV2,
      sources: [
        { ...rawV2.sources[0], pause_targets: [tokenA, tokenB] },
        rawV2.sources[1],
        rawV2.sources[2],
        rawV2.sources[3],
      ],
    });
    expect(wireBackupSourcesConfig({
      version: 2,
      sources: [{ id: "app", kind: "files", nodeId: 1, path: "/srv/app", output: "app", excludes: [], pauseWriters: false }],
    }).sources[0]).toEqual({ id: "app", kind: "files", node_id: 1, path: "/srv/app", output: "app" });
  });

  it.each([
    ["unknown version", { ...rawSources, version: 3 }],
    ["unknown top-level field", { ...rawSources, extra: true }],
    ["empty sources", { version: 1, sources: [] }],
    ["v1 with node_id", { version: 1, sources: [{ id: "files-1", kind: "files", node_id: 1, path: "/a", output: "a" }] }],
    ["v1 with pause_writers", { version: 1, sources: [{ id: "files-1", kind: "files", path: "/a", output: "a", pause_writers: true }] }],
    ["v1 with pause_targets", { version: 1, sources: [{ id: "files-1", kind: "files", path: "/a", output: "a", pause_targets: [tokenA] }] }],
    ["v2 missing node_id", { version: 2, sources: [{ id: "files-1", kind: "files", path: "/a", output: "a" }] }],
    ["v2 non-positive node_id", { version: 2, sources: [{ id: "files-1", kind: "files", node_id: 0, path: "/a", output: "a" }] }],
    ["v2 pause_writers on postgres", { version: 2, sources: [{ id: "pg-1", kind: "postgres", node_id: 2, credential_id: 4, database: "app", output: "pg", pause_writers: true }] }],
    ["v2 pause_targets on postgres", { version: 2, sources: [{ id: "pg-1", kind: "postgres", node_id: 2, credential_id: 4, database: "app", output: "pg", pause_targets: [tokenA] }] }],
    ["v2 non-boolean pause_writers", { version: 2, sources: [{ id: "files-1", kind: "files", node_id: 1, path: "/a", output: "a", pause_writers: "yes" }] }],
    ["v2 empty pause_targets", { version: 2, sources: [{ id: "files-1", kind: "files", node_id: 1, path: "/a", output: "a", pause_writers: true, pause_targets: [] }] }],
    ["v2 pause_targets without pause_writers", { version: 2, sources: [{ id: "files-1", kind: "files", node_id: 1, path: "/a", output: "a", pause_targets: [tokenA] }] }],
    ["v2 invalid pause_targets token", { version: 2, sources: [{ id: "files-1", kind: "files", node_id: 1, path: "/a", output: "a", pause_writers: true, pause_targets: ["A".repeat(64)] }] }],
    ["v2 duplicate pause_targets", { version: 2, sources: [{ id: "files-1", kind: "files", node_id: 1, path: "/a", output: "a", pause_writers: true, pause_targets: [tokenA, tokenA] }] }],
    ["v2 too many pause_targets", { version: 2, sources: [{ id: "files-1", kind: "files", node_id: 1, path: "/a", output: "a", pause_writers: true, pause_targets: overMaxTokens }] }],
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

  it("maps Compose discovery summaries, planned preservation fields, and application_incomplete", () => {
    expect(mapComposedPreflightResult({
      ready: false,
      sources: [
        {
          id: "app",
          status: "blocked",
          code: "application_incomplete",
          compose: {
            projects: 1,
            services: 3,
            named_volumes: 2,
            images: 2,
            ready: false,
            image_bytes: 900712,
            image_bytes_scope: "project_images",
            image_status: "download_required",
            config_files: 2,
            secret_files: 1,
            encryption_available: true,
            config_status: "seal_planned",
            missing: ["config", "secret", "mount", "image", "architecture", "dependency", "encryption", "project", "future_item", "mount"],
          },
        },
        {
          id: "planned",
          status: "ready",
          compose: {
            projects: 1,
            services: 2,
            named_volumes: 1,
            images: 1,
            ready: true,
            image_bytes_scope: "future_scope",
            image_status: "future_image_status",
            config_status: "future_config_status",
            missing: [],
          },
        },
        {
          id: "web",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            named_volumes: 0,
            images: 1,
            ready: true,
          },
        },
      ],
    }, ["app", "planned", "web"])).toEqual({
      ready: false,
      sources: [
        {
          id: "app",
          status: "blocked",
          code: "application_incomplete",
          compose: {
            projects: 1,
            services: 3,
            namedVolumes: 2,
            images: 2,
            ready: false,
            imageBytes: 900712,
            imageBytesScope: "project_images",
            imageStatus: "download_required",
            configFiles: 2,
            secretFiles: 1,
            encryptionAvailable: true,
            configStatus: "seal_planned",
            missing: ["config", "secret", "mount", "image", "architecture", "dependency", "encryption", "project", "unknown"],
          },
        },
        {
          id: "planned",
          status: "ready",
          compose: {
            projects: 1,
            services: 2,
            namedVolumes: 1,
            images: 1,
            ready: true,
            imageBytesScope: "unknown",
            imageStatus: "unknown",
            configStatus: "unknown",
            missing: [],
          },
        },
        {
          id: "web",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            namedVolumes: 0,
            images: 1,
            ready: true,
          },
        },
      ],
    });
  });

  it("ignores legacy encrypted field instead of surfacing misleading evidence", () => {
    const result = mapComposedPreflightResult({
      ready: true,
      sources: [{
        id: "app",
        status: "ready",
        compose: {
          projects: 1,
          services: 1,
          named_volumes: 0,
          images: 1,
          ready: true,
          encrypted: true,
        },
      }],
    }, ["app"]);
    expect(result.sources[0].compose).toEqual({
      projects: 1,
      services: 1,
      namedVolumes: 0,
      images: 1,
      ready: true,
    });
    expect(result.sources[0].compose).not.toHaveProperty("encrypted");
  });

  it.each([
    ["missing source", { ready: true, sources: [{ id: "a", status: "ready" }] }, ["a", "b"]],
    ["extra source", { ready: true, sources: [{ id: "a", status: "ready" }, { id: "c", status: "ready" }] }, ["a"]],
    ["duplicate source", { ready: true, sources: [{ id: "a", status: "ready" }, { id: "a", status: "ready" }] }, ["a", "b"]],
    ["ready contradicts blocked", { ready: true, sources: [{ id: "a", status: "blocked", code: "unsupported" }] }, ["a"]],
    ["ready contradicts incomplete compose", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: false } }] }, ["a"]],
    ["malformed compose", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: -1, services: 1, named_volumes: 0, images: 1, ready: true } }] }, ["a"]],
    ["null compose", { ready: true, sources: [{ id: "a", status: "ready", compose: null }] }, ["a"]],
    ["non-string compose image_bytes_scope", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, image_bytes_scope: 1 } }] }, ["a"]],
    ["non-string compose image_status", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, image_status: true } }] }, ["a"]],
    ["non-string compose config_status", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, config_status: 1 } }] }, ["a"]],
    ["non-boolean compose encryption_available", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, encryption_available: "yes" } }] }, ["a"]],
    ["secret_files exceeds config_files", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, config_files: 1, secret_files: 2 } }] }, ["a"]],
    ["non-array compose missing", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, missing: "mount" } }] }, ["a"]],
    ["non-array compose pause_candidates", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, pause_candidates: "web" } }] }, ["a"]],
    ["duplicate pause_candidates service", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, pause_candidates: [{ service: "web", token: "a".repeat(64) }, { service: "web", token: "b".repeat(64) }] } }] }, ["a"]],
    ["duplicate pause_candidates token", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, pause_candidates: [{ service: "web", token: "a".repeat(64) }, { service: "worker", token: "a".repeat(64) }] } }] }, ["a"]],
    ["invalid pause_candidates token", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, pause_candidates: [{ service: "web", token: "BAD" }] } }] }, ["a"]],
    ["extra pause_candidates field", { ready: true, sources: [{ id: "a", status: "ready", compose: { projects: 1, services: 1, named_volumes: 0, images: 1, ready: true, pause_candidates: [{ service: "web", token: "a".repeat(64), container_id: "secret" }] } }] }, ["a"]],
    ["unknown status", { ready: false, sources: [{ id: "a", status: "pending" }] }, ["a"]],
    ["non-boolean ready", { ready: "yes", sources: [] }, []],
  ])("rejects a preflight answer with %s", (_label, raw, ids) => {
    expect(() => mapComposedPreflightResult(raw, ids)).toThrow(ComposedPreflightPayloadError);
  });

  it("maps valid unique pause_candidates and omits empty arrays", () => {
    const tokenA = "a".repeat(64);
    const tokenB = "b".repeat(64);
    expect(mapComposedPreflightResult({
      ready: true,
      sources: [
        {
          id: "app",
          status: "ready",
          compose: {
            projects: 1,
            services: 2,
            named_volumes: 0,
            images: 1,
            ready: true,
            pause_candidates: [{ service: "web", token: tokenB }, { service: "worker", token: tokenA }],
          },
        },
        {
          id: "empty",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            named_volumes: 0,
            images: 1,
            ready: true,
            pause_candidates: [],
          },
        },
      ],
    }, ["app", "empty"])).toEqual({
      ready: true,
      sources: [
        {
          id: "app",
          status: "ready",
          compose: {
            projects: 1,
            services: 2,
            namedVolumes: 0,
            images: 1,
            ready: true,
            pauseCandidates: [{ service: "web", token: tokenB }, { service: "worker", token: tokenA }],
          },
        },
        {
          id: "empty",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            namedVolumes: 0,
            images: 1,
            ready: true,
          },
        },
      ],
    });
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
