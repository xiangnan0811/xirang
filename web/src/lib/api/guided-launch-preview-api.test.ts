import { describe, expect, it, vi } from "vitest";

import { createGuidedLaunchPreviewApi, mapGuidedLaunchPreview } from "./guided-launch-preview-api";

const planId = "1".repeat(32);
const unavailable = { status: "unavailable", reason: "invalid_product" };

describe("guided launch preview", () => {
  it("posts an empty body for the exact plan and maps every reported fact", async () => {
    const requester = vi.fn(async () => ({
      schema_version: 1, compose_available: true, ports_available: false, images_cached: true,
      available_bytes: 4096, services: ["kuma", "db"], added_later: { ignored: true },
    }));

    const product = await createGuidedLaunchPreviewApi(requester).getLaunchPreview("token", planId);

    expect(requester).toHaveBeenCalledWith(`/recovery-plans/${planId}/launch-preview`, {
      method: "POST", token: "token", signal: undefined, body: {},
    });
    expect(product).toEqual({
      status: "available",
      value: { composeAvailable: true, portsAvailable: false, imagesCached: true, availableBytes: 4096, services: ["kuma", "db"] },
    });
  });

  it("keeps facts the target did not establish unknown instead of guessing", () => {
    expect(mapGuidedLaunchPreview({ schema_version: 1, compose_available: false, ports_available: null })).toEqual({
      status: "available",
      value: { composeAvailable: false, portsAvailable: null, imagesCached: null, availableBytes: null, services: null },
    });
  });

  it.each([
    ["a missing Compose answer", { schema_version: 1 }],
    ["another schema", { schema_version: 2, compose_available: true }],
    ["a non-boolean port fact", { schema_version: 1, compose_available: true, ports_available: "yes" }],
    ["negative free space", { schema_version: 1, compose_available: true, available_bytes: -1 }],
    ["an unsafe service name", { schema_version: 1, compose_available: true, services: ["kuma\u001b[31m"] }],
    ["duplicate services", { schema_version: 1, compose_available: true, services: ["kuma", "kuma"] }],
    ["a non-object", null],
  ])("treats %s as unusable", (_label, raw) => {
    expect(mapGuidedLaunchPreview(raw)).toEqual(unavailable);
  });

  it("refuses to ask about anything but an opaque plan id", async () => {
    const requester = vi.fn();
    await expect(createGuidedLaunchPreviewApi(requester).getLaunchPreview("token", "../plans")).rejects.toThrow();
    expect(requester).not.toHaveBeenCalled();
  });
});
