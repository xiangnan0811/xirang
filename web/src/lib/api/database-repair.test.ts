import { beforeEach, describe, expect, it, vi } from "vitest";
import { createDatabaseRepairApi } from "./database-repair";

const { requestMock } = vi.hoisted(() => ({ requestMock: vi.fn() }));
vi.mock("./core", () => ({ request: requestMock }));

const api = createDatabaseRepairApi();
const artifactId = "a".repeat(32);

function rawPreview(overrides: Record<string, unknown> = {}) {
  return {
    task_id: 2,
    revision: "rev-hash",
    state: "available",
    reason: "legacy_export_source",
    backup_scope: "",
    source_type: "single_file",
    target_type: "file",
    old_copy: { status: "present", size: 90674951, run_id: 6, location: "/backup/old", integrity: "unchecked" },
    affected_task_ids: [2],
    new_location: "/backup/new",
    can_repair: true,
    can_resume: true,
    ...overrides,
  };
}

function rawTicket(overrides: Record<string, unknown> = {}) {
  return {
    schema_version: 1,
    content_url: `/api/v1/asset-content/${"d".repeat(32)}`,
    action: "download",
    renderer: "attachment",
    profile: "original_v1",
    content_type: "application/octet-stream",
    content_length: 90674951,
    truncated: false,
    etag: `"${"e".repeat(64)}"`,
    last_modified: null,
    range: "single",
    classification: "unknown",
    expires_at: new Date(Date.now() + 120_000).toISOString(),
    idle_expires_at: new Date(Date.now() + 60_000).toISOString(),
    capability_reason: null,
    fallback_actions: [],
    ...overrides,
  };
}

function rawReady() {
  return {
    state: "ready",
    ticket: rawTicket(),
    max_request_bytes: 67108864,
    max_cumulative_bytes: 536870912,
    max_requests: 256,
    filename: "database-backup.sql",
  };
}

describe("database repair API", () => {
  beforeEach(() => requestMock.mockReset());

  it("maps the preview and leaves an unsaved legacy scope unknown", async () => {
    requestMock.mockResolvedValue(rawPreview());
    await expect(api.getDatabaseRepair("token", 2)).resolves.toEqual({
      taskId: 2,
      revision: "rev-hash",
      state: "available",
      reason: "legacy_export_source",
      backupScope: undefined,
      oldCopy: {
        status: "present", size: 90674951, runId: 6, location: "/backup/old", checkedAt: undefined, integrity: "unchecked",
        configurationChanged: false,
      },
      affectedTaskIds: [2],
      newLocation: "/backup/new",
      configurationChanged: false,
      canRepair: true,
      canResume: true,
    });
  });

  it("keeps a repair available when the configuration changed after the old backup", async () => {
    const raw = rawPreview();
    requestMock.mockResolvedValue({
      ...raw, configuration_changed: true, old_copy: { ...raw.old_copy, configuration_changed: true },
    });
    await expect(api.getDatabaseRepair("token", 2)).resolves.toMatchObject({
      canRepair: true, configurationChanged: true, oldCopy: { runId: 6, configurationChanged: true },
    });
  });

  it.each(["evidence_missing", "evidence_conflict", "copy_unavailable"])("keeps the blocked reason %s", async (reason) => {
    requestMock.mockResolvedValue(rawPreview({ state: "blocked", reason }));
    await expect(api.getDatabaseRepair("token", 2)).resolves.toMatchObject({ state: "blocked", reason, canRepair: false });
  });

  it.each<[string, Record<string, unknown>]>([
    ["an unknown state", { state: "future_state" }],
    ["an unknown reason", { reason: "future_reason" }],
    ["a missing revision", { revision: "" }],
    ["a finished repair", { state: "ready", reason: "" }],
  ])("never offers a repair for %s", async (_name, overrides) => {
    requestMock.mockResolvedValue(rawPreview(overrides));
    expect((await api.getDatabaseRepair("token", 2)).canRepair).toBe(false);
  });

  it("keeps the resumable tasks of the policy, and an omitted list apart from an empty one", async () => {
    requestMock.mockResolvedValue(rawPreview({ resumable_task_ids: [2, "3", 0], app_profile: "docker-postgres" }));
    await expect(api.getDatabaseRepair("token", 2)).resolves.toMatchObject({
      resumableTaskIds: [2], appProfile: "docker-postgres",
    });
    requestMock.mockResolvedValue(rawPreview());
    expect((await api.getDatabaseRepair("token", 2)).resumableTaskIds).toBeUndefined();
  });

  it("rejects a preview belonging to another task", async () => {
    requestMock.mockResolvedValue(rawPreview({ task_id: 9 }));
    await expect(api.getDatabaseRepair("token", 2)).rejects.toThrow();
  });

  it("does not report unknown old-file values as present or verified", async () => {
    requestMock.mockResolvedValue(rawPreview({ old_copy: { status: "ok", integrity: "good", size: -1 } }));
    expect((await api.getDatabaseRepair("token", 2)).oldCopy).toMatchObject({
      status: "unchecked", integrity: "unchecked", size: 0,
    });
  });

  it("sends the previewed revision and the explicit schedule choice", async () => {
    requestMock.mockResolvedValue(rawPreview({ state: "ready", reason: "" }));
    await api.repairDatabaseBackup("token", 2, { revision: "rev-hash", resumeSchedule: false });
    expect(requestMock).toHaveBeenCalledWith("/tasks/2/database-repair", {
      method: "POST", token: "token", body: { revision: "rev-hash", resume_schedule: false },
    });
  });

  it("rejects a malformed artifact ID instead of building a ticket path from it", async () => {
    requestMock.mockResolvedValue({ artifact_id: "../tasks/2" });
    await expect(api.registerDatabaseOldCopy("token", 2)).rejects.toThrow();
  });

  it("keeps a pending scan separate from a usable ticket", async () => {
    requestMock.mockResolvedValueOnce({ state: "pending" });
    await expect(api.issueDatabaseOldCopyTicket("token", artifactId, "proof")).resolves.toEqual({ state: "pending" });

    requestMock.mockResolvedValueOnce(rawReady());
    const ready = await api.issueDatabaseOldCopyTicket("token", artifactId, "proof");
    expect(ready).toMatchObject({
      state: "ready",
      ticket: { contentUrl: `/api/v1/asset-content/${"d".repeat(32)}` },
      limits: { maxRequestBytes: 67108864, maxCumulativeBytes: 536870912, maxRequests: 256 },
      filename: "database-backup.sql",
    });
    expect(requestMock).toHaveBeenLastCalledWith(
      `/database-backup-artifacts/${artifactId}/delivery-ticket`,
      expect.objectContaining({ method: "POST", stepUpProof: "proof", body: { schema_version: 1 } }),
    );
  });

  it.each<[string, Record<string, unknown>]>([
    ["a URL outside the content route", { ticket: rawTicket({ content_url: "https://evil.example/file" }) }],
    ["a missing request limit", { max_request_bytes: undefined }],
    ["a zero request count", { max_requests: 0 }],
    ["a limit that is not a number", { max_cumulative_bytes: "536870912" }],
    ["a filename outside the closed set", { filename: "../database-backup.sql" }],
  ])("rejects a ready ticket with %s", async (_name, overrides) => {
    requestMock.mockResolvedValue({ ...rawReady(), ...overrides });
    await expect(api.issueDatabaseOldCopyTicket("token", artifactId, "proof")).rejects.toThrow();
  });
});
