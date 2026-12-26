import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { rawBackupGaReadiness as raw } from "@/test/mocks/backup-ga-readiness";

import { createBackupGaApi, mapBackupGaReadiness } from "./backup-ga-api";
import { request } from "./core";

vi.mock("./core", async (importOriginal) => ({ ...await importOriginal<typeof import("./core")>(), request: vi.fn() }));

const requestMock = vi.mocked(request);

describe("backup GA API boundary", () => {
  beforeEach(() => {
    requestMock.mockReset();
  });

  it("maps the schema 2 state and drops everything it does not know", () => {
    const mapped = mapBackupGaReadiness(raw({
      state: "partial",
      source: "env",
      retrying: true,
      issues: [{ code: "backup_blocked", task_ids: [9, 4, 9, 0, "x"], action: "tasks" }],
      conflicts: [{ kind: "task_repository_mismatch", task_ids: [4], repository_id: "/private/path", stable_reason_code: "x" }],
      acknowledged_digest: "a".repeat(64),
      can_enable: true,
      snapshot_path: "/var/backups/private",
      grant_secret: "PRIVATE GRANT",
    }));
    expect(mapped).toMatchObject({
      schemaVersion: 2, requested: true, state: "partial", source: "env", retrying: true,
      lastCheckedAt: "2026-12-26T08:00:00Z", actions: ["disable", "retry"],
      issues: [{ code: "backup_blocked", taskIds: [4, 9], action: "tasks" }],
      conflicts: [{ kind: "task_repository_mismatch", taskIds: [4], repositoryId: "" }],
    });
    expect(JSON.stringify(mapped)).not.toMatch(/private|acknowledged|canEnable/i);
  });

  it.each([
    ["the retired schema", { schema_version: 1 }],
    ["an unknown state", { state: "ready" }],
    ["an unknown source", { source: "file" }],
    ["a non-boolean request", { requested: "true" }],
  ])("rejects %s instead of guessing", (_label, overrides) => {
    expect(() => mapBackupGaReadiness(raw(overrides))).toThrow();
  });

  it("treats unreported capabilities as unavailable and unknown actions as not offered", () => {
    const mapped = mapBackupGaReadiness(raw({
      capabilities: { browse: true, search: "true", content: 1 },
      actions: ["enable", "acknowledge", null],
      last_checked_at: "not a time",
    }));
    expect(mapped.capabilities).toEqual({
      browse: true, search: false, content: false, publication: false, recovery: false, export: false, retention: false,
    });
    expect(mapped.actions).toEqual(["enable"]);
    expect(mapped.lastCheckedAt).toBeNull();
  });

  it("reads which optional features are configured off and accepts no other name", () => {
    expect(mapBackupGaReadiness(raw({ optional_disabled: ["export", "browse", 1, "recovery"] })).optionalDisabled)
      .toEqual(["export", "recovery"]);
    expect(mapBackupGaReadiness(raw({ optional_disabled: undefined })).optionalDisabled).toEqual([]);
  });

  it("keeps an issue with an unknown code visible without inventing an action", () => {
    expect(mapBackupGaReadiness(raw({ issues: [{ code: "future_problem", task_ids: [3], action: "delete" }, null] })).issues)
      .toEqual([{ code: "unknown", taskIds: [3], action: "none" }]);
  });

  it("writes the switch through the settings endpoint", async () => {
    requestMock.mockResolvedValue(null);
    await createBackupGaApi().setEnabled("admin-token", false);
    expect(requestMock).toHaveBeenCalledWith("/settings", expect.objectContaining({
      method: "PUT", token: "admin-token", body: { "backup_assets.enabled": "false" },
    }));
  });

  it("keeps backup_assets out of System settings CATEGORY_ORDER", () => {
    const source = readFileSync(
      path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../pages/settings-page.system.tsx"),
      "utf8",
    );
    expect(source).toContain(
      'const CATEGORY_ORDER = ["security", "node_monitor", "retention", "storage", "alert", "anomaly"]',
    );
  });
});
