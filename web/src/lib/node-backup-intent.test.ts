import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  beginAuthTransitionBarrier,
  bumpAuthSessionGeneration,
  clearAuthTransitionBarrier,
  rememberAuthIdentity,
} from "@/lib/api/core";
import { consumeNodeBackupIntent, createNodeBackupIntent } from "./node-backup-intent";

describe("node backup intent", () => {
  beforeEach(() => {
    rememberAuthIdentity("token-1", "admin");
  });

  afterEach(() => {
    vi.useRealTimers();
    clearAuthTransitionBarrier();
    rememberAuthIdentity(null, null);
  });

  it("hands the prefill over exactly once and keeps node and path out of router state", () => {
    const state = createNodeBackupIntent(42, "/srv/private data", "sqlite");

    expect(state).toEqual({ openCreateTask: true, nodeBackupIntent: expect.any(String) });
    expect(JSON.stringify(state)).not.toContain("private");
    expect(consumeNodeBackupIntent(state.nodeBackupIntent)).toEqual({
      nodeId: 42,
      sourcePath: "/srv/private data",
      source: "sqlite",
    });
    expect(consumeNodeBackupIntent(state.nodeBackupIntent)).toBeNull();
  });

  it("omits absent and blank optional fields", () => {
    expect(consumeNodeBackupIntent(createNodeBackupIntent(1).nodeBackupIntent)).toEqual({ nodeId: 1 });
    expect(consumeNodeBackupIntent(createNodeBackupIntent(1, "  ").nodeBackupIntent)).toEqual({ nodeId: 1 });
    expect(consumeNodeBackupIntent(createNodeBackupIntent(1, "  ", "files", "docker").nodeBackupIntent)).toEqual({ nodeId: 1, source: "files" });
  });

  it("carries explicit docker origin only when paired with a source path", () => {
    const dockerState = createNodeBackupIntent(42, "/var/lib/docker/volumes/app/_data", "files", "docker");
    expect(consumeNodeBackupIntent(dockerState.nodeBackupIntent)).toEqual({
      nodeId: 42,
      sourcePath: "/var/lib/docker/volumes/app/_data",
      source: "files",
      origin: "docker",
    });

    const manualState = createNodeBackupIntent(42, "/var/lib/docker/volumes/app/_data", "files");
    expect(consumeNodeBackupIntent(manualState.nodeBackupIntent)).toEqual({
      nodeId: 42,
      sourcePath: "/var/lib/docker/volumes/app/_data",
      source: "files",
    });
  });

  it.each([0, -1, 1.5, Number.NaN, Number.MAX_SAFE_INTEGER + 1])("never prefills invalid node id %s", (nodeId) => {
    expect(consumeNodeBackupIntent(createNodeBackupIntent(nodeId, "/srv").nodeBackupIntent)).toBeNull();
  });

  it("ignores malformed and unknown ids without spending the pending intent", () => {
    const { nodeBackupIntent } = createNodeBackupIntent(7);

    for (const id of [undefined, null, 7, {}, "", "node-backup-unknown"]) {
      expect(consumeNodeBackupIntent(id)).toBeNull();
    }
    expect(consumeNodeBackupIntent(nodeBackupIntent)).toEqual({ nodeId: 7 });
  });

  it("replaces an abandoned intent with the newest one", () => {
    const abandoned = createNodeBackupIntent(1);
    const latest = createNodeBackupIntent(2);

    expect(consumeNodeBackupIntent(abandoned.nodeBackupIntent)).toBeNull();
    expect(consumeNodeBackupIntent(latest.nodeBackupIntent)).toEqual({ nodeId: 2 });
  });

  it("rejects an intent from an earlier session even when the same identity returns", () => {
    const { nodeBackupIntent } = createNodeBackupIntent(7, "/srv");
    bumpAuthSessionGeneration();

    expect(consumeNodeBackupIntent(nodeBackupIntent)).toBeNull();
  });

  it("rejects an intent once the token or role changed", () => {
    const byToken = createNodeBackupIntent(7);
    rememberAuthIdentity("token-2", "admin");
    expect(consumeNodeBackupIntent(byToken.nodeBackupIntent)).toBeNull();

    const byRole = createNodeBackupIntent(7);
    rememberAuthIdentity("token-2", "operator");
    expect(consumeNodeBackupIntent(byRole.nodeBackupIntent)).toBeNull();
  });

  it("rejects an intent while authentication is being replaced", () => {
    const { nodeBackupIntent } = createNodeBackupIntent(7);
    beginAuthTransitionBarrier();

    expect(consumeNodeBackupIntent(nodeBackupIntent)).toBeNull();
  });

  it("rejects an expired intent", () => {
    vi.useFakeTimers();
    const { nodeBackupIntent } = createNodeBackupIntent(7);
    vi.advanceTimersByTime(5 * 60 * 1000);

    expect(consumeNodeBackupIntent(nodeBackupIntent)).toBeNull();
  });
});
