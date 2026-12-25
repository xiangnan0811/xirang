import { Blob as NodeBlob } from "node:buffer";
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from "vitest";

import type { DatabaseOldCopyTicket } from "@/lib/api/database-repair";
import { downloadDatabaseBackup } from "./database-backup-download";

const REPORTED_SIZE = 90_674_951;
const MIB = 1024 * 1024;
const ETAG = `W/"${"e".repeat(64)}"`;

const fetchMock = vi.fn<(url: string, init: RequestInit) => Promise<Response>>();
const createObjectURL = vi.fn<(blob: Blob) => string>(() => "blob:database-backup");
let click: MockInstance<HTMLAnchorElement["click"]>;

function grant(size: number, limits: Partial<DatabaseOldCopyTicket["limits"]> = {}): DatabaseOldCopyTicket {
  return {
    ticket: {
      schemaVersion: 1,
      contentUrl: `/api/v1/asset-content/${"d".repeat(32)}`,
      action: "download",
      renderer: "attachment",
      profile: "original_v1",
      contentType: "application/octet-stream",
      contentLength: size,
      truncated: false,
      etag: ETAG,
      lastModified: null,
      range: "single",
      classification: "unknown",
      expiresAt: new Date(Date.now() + 120_000).toISOString(),
      idleExpiresAt: new Date(Date.now() + 60_000).toISOString(),
      capabilityReason: null,
      fallbackActions: [],
    },
    limits: { maxRequestBytes: 64 * MIB, maxCumulativeBytes: 512 * MIB, maxRequests: 256, ...limits },
    filename: "database-backup.sql",
  };
}

function start(input: DatabaseOldCopyTicket, assertCurrent: () => void = () => undefined) {
  const controller = new AbortController();
  const onProgress = vi.fn();
  return { controller, onProgress, result: downloadDatabaseBackup(input, { signal: controller.signal, assertCurrent, onProgress }) };
}

function requestedRange(init: RequestInit): [start: number, end: number] {
  const match = /^bytes=(\d+)-(\d+)$/.exec(new Headers(init.headers).get("range") ?? "");
  if (!match) throw new Error("expected one closed byte range");
  return [Number(match[1]), Number(match[2])];
}

/** Answers like the content gateway; `headers` and `status` override one response. */
function part(source: Uint8Array<ArrayBuffer>, init: RequestInit, overrides: { status?: number; headers?: Record<string, string>; body?: BodyInit } = {}): Response {
  const [first, last] = requestedRange(init);
  let offset = first;
  const stream = new ReadableStream<Uint8Array<ArrayBuffer>>({
    pull(controller) {
      if (offset > last) {
        controller.close();
        return;
      }
      const next = Math.min(offset + MIB, last + 1);
      controller.enqueue(source.subarray(offset, next));
      offset = next;
    },
  });
  return new Response(overrides.body ?? stream, {
    status: overrides.status ?? 206,
    headers: {
      "Content-Type": "application/octet-stream",
      "Content-Encoding": "identity",
      "Content-Length": String(last - first + 1),
      "Content-Range": `bytes ${first}-${last}/${source.byteLength}`,
      ETag: ETAG,
      ...overrides.headers,
    },
  });
}

describe("downloadDatabaseBackup", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal("Blob", NodeBlob);
    Object.defineProperty(URL, "createObjectURL", { configurable: true, writable: true, value: createObjectURL });
    Object.defineProperty(URL, "revokeObjectURL", { configurable: true, writable: true, value: vi.fn() });
    click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
  });

  afterEach(() => {
    click.mockRestore();
    vi.unstubAllGlobals();
  });

  it("saves the reported 90,674,951-byte file unchanged without exceeding the request limit", async () => {
    const source = new Uint8Array(REPORTED_SIZE);
    // Every 64 KiB differs from its neighbours, so a lost, repeated or reordered chunk changes the result.
    for (let offset = 0, block = 1; offset < source.length; offset += 65_536, block += 1) {
      source.fill(block % 251, offset, offset + 65_536);
    }
    fetchMock.mockImplementation(async (_url, init) => part(source, init));

    const { onProgress, result } = start(grant(REPORTED_SIZE));
    await result;

    expect(fetchMock.mock.calls.map(([, init]) => requestedRange(init))).toEqual([
      [0, 67_108_863],
      [67_108_864, 90_674_950],
    ]);
    for (const [url, init] of fetchMock.mock.calls) {
      expect(url).toBe(`/api/v1/asset-content/${"d".repeat(32)}`);
      expect(init).toMatchObject({ mode: "same-origin", credentials: "same-origin", redirect: "error" });
      expect(new Headers(init.headers).has("authorization")).toBe(false);
    }
    expect(onProgress).toHaveBeenLastCalledWith(REPORTED_SIZE, REPORTED_SIZE);
    const saved = Buffer.from(await createObjectURL.mock.calls[0][0].arrayBuffer());
    expect(saved.length).toBe(REPORTED_SIZE);
    expect(saved.equals(source)).toBe(true);
    expect((click.mock.contexts[0] as HTMLAnchorElement).download).toBe("database-backup.sql");
  }, 20_000);

  it.each<[string, Partial<DatabaseOldCopyTicket["limits"]>]>([
    ["the total byte limit", { maxCumulativeBytes: REPORTED_SIZE - 1, maxRequestBytes: MIB }],
    ["the request count", { maxRequestBytes: MIB, maxRequests: 86 }],
  ])("refuses a file beyond %s before requesting anything", async (_name, limits) => {
    await expect(start(grant(REPORTED_SIZE, limits)).result).rejects.toMatchObject({ code: "too_large" });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("saves nothing when the file changes between parts", async () => {
    const source = new Uint8Array(30);
    fetchMock
      .mockImplementationOnce(async (_url, init) => part(source, init))
      .mockImplementationOnce(async (_url, init) => part(source, init, { headers: { ETag: `W/"${"f".repeat(64)}"` } }));

    await expect(start(grant(30, { maxRequestBytes: 10 })).result).rejects.toMatchObject({ code: "changed" });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(click).not.toHaveBeenCalled();
  });

  it.each<[string, { status?: number; headers?: Record<string, string>; body?: BodyInit }, string]>([
    ["a full response", { status: 200 }, "invalid_response"],
    ["another range", { headers: { "Content-Range": "bytes 0-9/31" } }, "invalid_response"],
    ["another length", { headers: { "Content-Length": "9" } }, "invalid_response"],
    ["another type", { headers: { "Content-Type": "text/html" } }, "invalid_response"],
    ["an encoded body", { headers: { "Content-Encoding": "gzip" } }, "invalid_response"],
    ["more bytes than declared", { body: new Uint8Array(11) }, "invalid_response"],
    ["fewer bytes than declared", { body: new Uint8Array(9) }, "transfer_failed"],
    ["an expired ticket", { status: 404 }, "denied"],
    ["a changed representation", { status: 412 }, "changed"],
    ["a server-side size refusal", { status: 413 }, "too_large"],
    ["an exhausted budget", { status: 429 }, "unavailable"],
    ["a stopped service", { status: 503 }, "unavailable"],
  ])("stops without a retry or a saved file on %s", async (_name, overrides, code) => {
    fetchMock.mockImplementation(async (_url, init) => part(new Uint8Array(30), init, overrides));
    await expect(start(grant(30, { maxRequestBytes: 10 })).result).rejects.toMatchObject({ code });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(click).not.toHaveBeenCalled();
  });

  it("reports a dropped connection as an incomplete transfer", async () => {
    fetchMock.mockRejectedValue(new TypeError("network down"));
    await expect(start(grant(30)).result).rejects.toMatchObject({ code: "transfer_failed" });
    expect(click).not.toHaveBeenCalled();
  });

  it("stops reading and requesting when aborted mid-transfer", async () => {
    fetchMock.mockImplementation(async (_url, init) => part(new Uint8Array(30), init, {
      body: new ReadableStream<Uint8Array<ArrayBuffer>>({
        start(stream) {
          stream.enqueue(new Uint8Array(4));
          // As in a browser, aborting the request errors the read that is still waiting for bytes.
          init.signal?.addEventListener("abort", () => stream.error(new TypeError("aborted")));
        },
      }),
    }));
    const { controller, onProgress, result } = start(grant(30, { maxRequestBytes: 10 }));
    onProgress.mockImplementation(() => controller.abort());

    await expect(result).rejects.toMatchObject({ name: "AbortError" });
    expect(onProgress).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(click).not.toHaveBeenCalled();
  });

  it("does not save a complete file for a session that ended", async () => {
    let current = true;
    fetchMock.mockImplementation(async (_url, init) => part(new Uint8Array(30), init));
    const { onProgress, result } = start(grant(30), () => {
      if (!current) throw new Error("session ended");
    });
    onProgress.mockImplementation(() => { current = false; });
    await expect(result).rejects.toThrow("session ended");
    expect(click).not.toHaveBeenCalled();
  });
});
