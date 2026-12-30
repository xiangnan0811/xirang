import "@testing-library/jest-dom/vitest";

import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { ApiError } from "@/lib/api/core";
import type {
  AssetRef,
  BackupAssetProcessingState,
  BackupProcessingProduct,
} from "@/types/domain";

import {
  useBackupAssetProcessing,
  type BackupAssetProcessingClient,
} from "./use-backup-asset-processing";

const firstRef: AssetRef = { recoveryPointId: "1".repeat(32), entryId: "2".repeat(64) };
const secondRef: AssetRef = { recoveryPointId: "3".repeat(32), entryId: "4".repeat(64) };
const pollMaxAttempts = 30;
const pollMaxDurationMs = 120_000;

function product(overrides: Partial<BackupProcessingProduct> = {}): BackupProcessingProduct {
  return {
    schemaVersion: 1,
    jobId: "5".repeat(32),
    state: "queued",
    representation: "thumbnail",
    capability: "image.thumbnail",
    profile: "raster_thumbnail_v1",
    coverage: null,
    freshness: "current",
    scanStatus: null,
    sensitivityStatus: null,
    reason: null,
    retryable: false,
    fallbackActions: ["native_preview", "download"],
    pollAfterSeconds: 2,
    terminal: false,
    ...overrides,
  };
}

function processingState(products: BackupProcessingProduct[]): BackupAssetProcessingState {
  return { schemaVersion: 1, representations: products };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}

function client(overrides: Partial<BackupAssetProcessingClient> = {}): BackupAssetProcessingClient {
  return {
    getState: vi.fn(async () => processingState([])),
    createPreview: vi.fn(async () => product()),
    pollPreview: vi.fn(async () => product({ state: "derived", terminal: true, pollAfterSeconds: 0 })),
    cancelPreview: vi.fn(async () => undefined),
    ...overrides,
  };
}

function setDocumentHidden(hidden: boolean, notify = true) {
  Object.defineProperty(document, "hidden", {
    configurable: true,
    get: () => hidden,
  });
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => (hidden ? "hidden" : "visible"),
  });
  if (notify) document.dispatchEvent(new Event("visibilitychange"));
}

function setOnline(online: boolean, notify = true) {
  Object.defineProperty(navigator, "onLine", {
    configurable: true,
    get: () => online,
  });
  if (notify) window.dispatchEvent(new Event(online ? "online" : "offline"));
}

function VisibleProcessingHarness({ api }: { api: BackupAssetProcessingClient }) {
  const { state, request, cancel } = useBackupAssetProcessing({
    token: "token",
    ref: firstRef,
    loadApi: async () => api,
  });
  const current = state.products.find((item) => item.representation === "thumbnail") ?? null;

  return (
    <div>
      <p role="status">{current?.state ?? "unavailable"}</p>
      <button type="button" onClick={() => void request("thumbnail")}>request</button>
      <button type="button" onClick={() => void cancel()}>cancel</button>
    </div>
  );
}

describe("useBackupAssetProcessing", () => {
  afterEach(() => {
    setDocumentHidden(false, false);
    setOnline(true, false);
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("removes a canceled queued product from the visible state", async () => {
    const user = userEvent.setup();
    const api = client({ createPreview: vi.fn(async () => product({ pollAfterSeconds: 30 })) });
    render(<VisibleProcessingHarness api={api} />);

    await user.click(screen.getByRole("button", { name: "request" }));
    expect(await screen.findByRole("status")).toHaveTextContent("queued");
    await user.click(screen.getByRole("button", { name: "cancel" }));

    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("unavailable"));
    expect(screen.getByRole("status")).not.toHaveTextContent("queued");
  });

  it("aborts and ignores an earlier AssetRef response after switching assets", async () => {
    const first = deferred<BackupAssetProcessingState>();
    const second = deferred<BackupAssetProcessingState>();
    const signals: AbortSignal[] = [];
    const api = client({
      getState: vi.fn((_token, ref, signal) => {
        if (signal) signals.push(signal);
        return ref.entryId === firstRef.entryId ? first.promise : second.promise;
      }),
    });
    const { result, rerender } = renderHook(
      ({ ref }) => useBackupAssetProcessing({ token: "token", ref, loadApi: async () => api }),
      { initialProps: { ref: firstRef } }
    );

    await act(async () => Promise.resolve());
    rerender({ ref: secondRef });
    expect(signals[0]?.aborted).toBe(true);
    await act(async () => first.resolve(processingState([product({ representation: "text" })])));
    expect(result.current.state.products).toEqual([]);
    await act(async () => second.resolve(processingState([product({ representation: "media_preview" })])));
    await waitFor(() => expect(result.current.state.products[0]?.representation).toBe("media_preview"));
  });

  it("keeps the newer same-asset create and poll when an earlier create resolves last", async () => {
    vi.useFakeTimers();
    const firstCreate = deferred<BackupProcessingProduct>();
    const secondCreate = deferred<BackupProcessingProduct>();
    const createSignals: AbortSignal[] = [];
    const firstJobId = "6".repeat(32);
    const secondJobId = "7".repeat(32);
    const pollPreview = vi.fn(async (_token, _ref, jobId) => product({
      jobId,
      state: "derived",
      terminal: true,
      pollAfterSeconds: 0,
    }));
    const api = client({
      createPreview: vi.fn((_token, _ref, _representation, _profile, signal) => {
        if (signal) createSignals.push(signal);
        return createSignals.length === 1 ? firstCreate.promise : secondCreate.promise;
      }),
      pollPreview,
    });
    const { result } = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());

    let firstRequest!: Promise<void>;
    act(() => {
      firstRequest = result.current.request("thumbnail");
    });
    await act(async () => Promise.resolve());
    let secondRequest!: Promise<void>;
    act(() => {
      secondRequest = result.current.request("thumbnail");
    });
    await act(async () => Promise.resolve());

    expect(createSignals).toHaveLength(2);
    expect(createSignals[0]?.aborted).toBe(true);
    expect(createSignals[1]?.aborted).toBe(false);

    await act(async () => {
      secondCreate.resolve(product({ jobId: secondJobId, pollAfterSeconds: 1 }));
      await secondRequest;
    });
    expect(result.current.state.active?.jobId).toBe(secondJobId);

    await act(async () => {
      firstCreate.resolve(product({ jobId: firstJobId, pollAfterSeconds: 1 }));
      await firstRequest;
    });
    expect(result.current.state.active?.jobId).toBe(secondJobId);

    await act(async () => vi.advanceTimersByTimeAsync(1_000));
    expect(pollPreview).toHaveBeenCalledTimes(1);
    expect(pollPreview).toHaveBeenCalledWith(
      "token",
      firstRef,
      secondJobId,
      expect.any(AbortSignal)
    );
    expect(result.current.state.active).toMatchObject({ jobId: secondJobId, state: "derived" });
  });

  it("aborts and invalidates a pending create when canceled before a handle exists", async () => {
    vi.useFakeTimers();
    const pendingCreate = deferred<BackupProcessingProduct>();
    let createSignal: AbortSignal | undefined;
    const api = client({
      createPreview: vi.fn((_token, _ref, _representation, _profile, signal) => {
        createSignal = signal;
        return pendingCreate.promise;
      }),
    });
    const { result } = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());

    let requestPromise!: Promise<void>;
    act(() => {
      requestPromise = result.current.request("thumbnail");
    });
    await act(async () => Promise.resolve());
    expect(result.current.state.status).toBe("loading");

    await act(async () => result.current.cancel());
    expect(createSignal?.aborted).toBe(true);
    expect(api.cancelPreview).not.toHaveBeenCalled();
    expect(result.current.state).toMatchObject({ status: "ready", products: [], active: null });

    await act(async () => {
      pendingCreate.resolve(product({ pollAfterSeconds: 1 }));
      await requestPromise;
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(api.pollPreview).not.toHaveBeenCalled();
    expect(result.current.state).toMatchObject({ status: "ready", products: [], active: null });
  });

  it("coalesces queued work and polls at the mapped server interval", async () => {
    vi.useFakeTimers();
    const queued = product();
    const derived = product({ state: "derived", terminal: true, pollAfterSeconds: 0 });
    const api = client({
      createPreview: vi.fn(async () => queued),
      pollPreview: vi.fn(async () => derived),
    });
    const { result } = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());
    await act(async () => result.current.request("thumbnail"));
    expect(api.pollPreview).not.toHaveBeenCalled();

    await act(async () => vi.advanceTimersByTimeAsync(1_999));
    expect(api.pollPreview).not.toHaveBeenCalled();
    await act(async () => vi.advanceTimersByTimeAsync(1));
    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    expect(result.current.state.active?.state).toBe("derived");
  });

  it("uses bounded Retry-After for temporary poll failures", async () => {
    vi.useFakeTimers();
    const api = client({
      createPreview: vi.fn(async () => product({ pollAfterSeconds: 1 })),
      pollPreview: vi
        .fn()
        .mockRejectedValueOnce(new ApiError(503, "temporarily unavailable", undefined, 4))
        .mockResolvedValueOnce(product({ state: "derived", terminal: true, pollAfterSeconds: 0 })),
    });
    const { result } = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());
    await act(async () => result.current.request("thumbnail"));
    await act(async () => vi.advanceTimersByTimeAsync(1_000));
    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    await act(async () => vi.advanceTimersByTimeAsync(3_999));
    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    await act(async () => vi.advanceTimersByTimeAsync(1));
    expect(api.pollPreview).toHaveBeenCalledTimes(2);
    expect(result.current.state.active?.state).toBe("derived");
  });

  it("pauses while hidden and resumes immediately when visible", async () => {
    vi.useFakeTimers();
    setDocumentHidden(true, false);
    const api = client({
      createPreview: vi.fn(async () => product({ pollAfterSeconds: 1 })),
      pollPreview: vi.fn(async () => product({ state: "derived", terminal: true, pollAfterSeconds: 0 })),
    });
    const { result } = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());
    await act(async () => result.current.request("thumbnail"));

    await act(async () => vi.advanceTimersByTimeAsync(10_000));
    expect(api.pollPreview).not.toHaveBeenCalled();
    await act(async () => setDocumentHidden(false));
    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    expect(result.current.state.active?.state).toBe("derived");
  });

  it("pauses while offline and resumes immediately when online", async () => {
    vi.useFakeTimers();
    setOnline(false, false);
    const api = client({
      createPreview: vi.fn(async () => product({ pollAfterSeconds: 1 })),
      pollPreview: vi.fn(async () => product({ state: "derived", terminal: true, pollAfterSeconds: 0 })),
    });
    const { result } = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());
    await act(async () => result.current.request("thumbnail"));

    await act(async () => vi.advanceTimersByTimeAsync(10_000));
    expect(api.pollPreview).not.toHaveBeenCalled();
    await act(async () => setOnline(true));
    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    expect(result.current.state.active?.state).toBe("derived");
  });

  it("expires at the absolute polling deadline even while paused", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(0);
    setDocumentHidden(true, false);
    const api = client({ createPreview: vi.fn(async () => product({ pollAfterSeconds: 30 })) });
    const { result } = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());
    await act(async () => result.current.request("thumbnail"));

    await act(async () => vi.advanceTimersByTimeAsync(pollMaxDurationMs + 1));
    await act(async () => setDocumentHidden(false));

    expect(api.pollPreview).not.toHaveBeenCalled();
    expect(result.current.state.status).toBe("error");
  });

  it("stops after the bounded polling attempt limit", async () => {
    vi.useFakeTimers();
    const api = client({
      createPreview: vi.fn(async () => product({ pollAfterSeconds: 1 })),
      pollPreview: vi.fn(async () => product({ pollAfterSeconds: 1 })),
    });
    const { result } = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());
    await act(async () => result.current.request("thumbnail"));

    for (let attempt = 0; attempt < pollMaxAttempts; attempt += 1) {
      await act(async () => vi.advanceTimersByTimeAsync(1_000));
    }

    expect(api.pollPreview).toHaveBeenCalledTimes(pollMaxAttempts);
    expect(result.current.state.status).toBe("error");
    expect(result.current.state.products).toEqual([]);
    expect(result.current.state.active).toBeNull();
    await act(async () => vi.advanceTimersByTimeAsync(60_000));
    expect(api.pollPreview).toHaveBeenCalledTimes(pollMaxAttempts);
  });

  it("cleans polling timers and the old controller when the asset changes", async () => {
    vi.useFakeTimers();
    const pollPreview = vi.fn(async () => product({ state: "derived", terminal: true, pollAfterSeconds: 0 }));
    const api = client({ pollPreview });
    const removeDocumentListener = vi.spyOn(document, "removeEventListener");
    const removeWindowListener = vi.spyOn(window, "removeEventListener");
    const { result, rerender } = renderHook(
      ({ ref }) => useBackupAssetProcessing({ token: "token", ref, loadApi: async () => api }),
      { initialProps: { ref: firstRef } }
    );
    await act(async () => Promise.resolve());
    await act(async () => result.current.request("thumbnail"));

    rerender({ ref: secondRef });
    await act(async () => vi.advanceTimersByTimeAsync(10_000));

    expect(pollPreview).not.toHaveBeenCalled();
    expect(removeDocumentListener).toHaveBeenCalledWith("visibilitychange", expect.any(Function));
    expect(removeWindowListener).toHaveBeenCalledWith("online", expect.any(Function));
    expect(removeWindowListener).toHaveBeenCalledWith("offline", expect.any(Function));
  });

  it("aborts in-flight polling and removes environment listeners on unmount", async () => {
    vi.useFakeTimers();
    const pending = deferred<BackupAssetProcessingState>();
    let stateSignal: AbortSignal | undefined;
    let pollSignal: AbortSignal | undefined;
    const pollPending = deferred<BackupProcessingProduct>();
    const removeDocumentListener = vi.spyOn(document, "removeEventListener");
    const removeWindowListener = vi.spyOn(window, "removeEventListener");
    const api = client({
      getState: vi.fn((_token, _ref, signal) => {
        stateSignal = signal;
        return pending.promise;
      }),
      createPreview: vi.fn(async () => product({ pollAfterSeconds: 1 })),
      pollPreview: vi.fn((_token, _ref, _jobId, signal) => {
        pollSignal = signal;
        return pollPending.promise;
      }),
    });
    const rendered = renderHook(() =>
      useBackupAssetProcessing({ token: "token", ref: firstRef, loadApi: async () => api })
    );
    await act(async () => Promise.resolve());
    await act(async () => rendered.result.current.request("thumbnail"));
    await act(async () => vi.advanceTimersByTimeAsync(1_000));
    expect(pollSignal?.aborted).toBe(false);

    rendered.unmount();
    expect(stateSignal?.aborted).toBe(true);
    expect(pollSignal?.aborted).toBe(true);
    expect(removeDocumentListener).toHaveBeenCalledWith("visibilitychange", expect.any(Function));
    expect(removeWindowListener).toHaveBeenCalledWith("online", expect.any(Function));
    expect(removeWindowListener).toHaveBeenCalledWith("offline", expect.any(Function));

    await act(async () => {
      setDocumentHidden(false);
      setOnline(true);
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(api.pollPreview).toHaveBeenCalledTimes(1);
  });
});

describe("scan before a thumbnail", () => {
  const scanId = "8".repeat(32);
  const thumbnailId = "9".repeat(32);
  const offered = product({
    jobId: null, state: "native", scanStatus: "not_scanned", terminal: true, pollAfterSeconds: 0,
  });
  const scanQueued = product({
    jobId: scanId, capability: "malware.scan", profile: "signature_scan_v1", scanStatus: "not_scanned", pollAfterSeconds: 1,
  });
  const scanClean = product({ ...scanQueued, state: "native", scanStatus: "no_finding", terminal: true, pollAfterSeconds: 0 });
  const thumbnailQueued = product({ jobId: thumbnailId, pollAfterSeconds: 1 });
  const thumbnailReady = product({
    jobId: thumbnailId, state: "derived", scanStatus: "no_finding", terminal: true, pollAfterSeconds: 0,
  });

  function mount(api: BackupAssetProcessingClient) {
    return renderHook(
      ({ ref, canContinue }) => useBackupAssetProcessing({ token: "token", ref, canContinue, loadApi: async () => api }),
      { initialProps: { ref: firstRef, canContinue: true } }
    );
  }

  async function startScan(api: BackupAssetProcessingClient) {
    vi.useFakeTimers();
    const view = mount(api);
    await act(async () => Promise.resolve());
    await act(async () => view.result.current.request("thumbnail"));
    return view;
  }

  const tick = (ms = 1_000) => act(async () => vi.advanceTimersByTimeAsync(ms));

  afterEach(() => {
    setDocumentHidden(false, false);
    vi.useRealTimers();
  });

  it("continues one clean scan to its thumbnail with the scan's own handle", async () => {
    const api = client({
      getState: vi.fn(async () => processingState([offered])),
      createPreview: vi.fn().mockResolvedValueOnce(scanQueued).mockResolvedValueOnce(thumbnailQueued),
      pollPreview: vi.fn()
        .mockResolvedValueOnce(scanQueued)
        .mockResolvedValueOnce(scanClean)
        .mockResolvedValueOnce(thumbnailReady),
    });
    const { result } = await startScan(api);

    await tick();
    expect(api.createPreview).toHaveBeenCalledTimes(1);
    await tick();
    expect(api.createPreview).toHaveBeenCalledTimes(2);
    expect(vi.mocked(api.createPreview).mock.calls[1]).toEqual([
      "token", firstRef, "thumbnail", undefined, expect.any(AbortSignal), scanId,
    ]);
    expect(result.current.state.active?.jobId).toBe(thumbnailId);
    await tick();
    expect(vi.mocked(api.pollPreview).mock.calls.map((call) => call[2])).toEqual([scanId, scanId, thumbnailId]);
    expect(result.current.state).toMatchObject({ status: "ready", active: { state: "derived" } });
    await tick(60_000);
    expect(api.createPreview).toHaveBeenCalledTimes(2);
  });

  it.each([
    ["a finding", { state: "unsupported", scanStatus: "finding" }],
    ["a failed scan", { state: "failed", scanStatus: null, retryable: true }],
    ["an unproven result", { scanStatus: "stale" }],
    ["another handle", { jobId: "7".repeat(32) }],
    ["another capability", { capability: "image.thumbnail", profile: "raster_thumbnail_v1" }],
  ] satisfies Array<[string, Partial<BackupProcessingProduct>]>)("stops after %s", async (_label, override) => {
    const api = client({
      createPreview: vi.fn(async () => scanQueued),
      pollPreview: vi.fn(async () => ({ ...scanClean, ...override })),
    });
    const { result } = await startScan(api);
    await tick(60_000);

    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    expect(api.createPreview).toHaveBeenCalledTimes(1);
    expect(result.current.state).toMatchObject({ status: "ready", active: override });
  });

  it("never continues a scan this page did not start", async () => {
    vi.useFakeTimers();
    const api = client({
      getState: vi.fn(async () => processingState([scanQueued])),
      pollPreview: vi.fn(async () => scanClean),
    });
    mount(api);
    await act(async () => Promise.resolve());
    await tick(60_000);

    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    expect(api.createPreview).not.toHaveBeenCalled();
  });

  it("does not continue a second scan returned by the continuation", async () => {
    const secondScan = product({ ...scanQueued, jobId: thumbnailId });
    const api = client({
      createPreview: vi.fn().mockResolvedValueOnce(scanQueued).mockResolvedValue(secondScan),
      pollPreview: vi.fn(async (_token, _ref, jobId) => product({ ...scanClean, jobId })),
    });
    await startScan(api);
    await tick(60_000);

    expect(api.createPreview).toHaveBeenCalledTimes(2);
  });

  it("drops a clean scan that arrives after cancel and re-reads the offered thumbnail", async () => {
    const latePoll = deferred<BackupProcessingProduct>();
    const api = client({
      getState: vi.fn(async () => processingState([offered])),
      createPreview: vi.fn(async () => scanQueued),
      pollPreview: vi.fn(() => latePoll.promise),
    });
    const { result } = await startScan(api);
    await tick();
    await act(async () => result.current.cancel());
    await act(async () => latePoll.resolve(scanClean));
    await tick(60_000);

    expect(api.cancelPreview).toHaveBeenCalledWith("token", firstRef, scanId, expect.any(AbortSignal));
    expect(api.createPreview).toHaveBeenCalledTimes(1);
    expect(result.current.state).toMatchObject({ status: "ready", products: [offered], active: null });
  });

  function lateContinuation(overrides: Partial<BackupAssetProcessingClient> = {}) {
    const reply = deferred<BackupProcessingProduct>();
    const api = client({
      getState: vi.fn(async () => processingState([offered])),
      createPreview: vi.fn().mockResolvedValueOnce(scanQueued).mockReturnValueOnce(reply.promise),
      pollPreview: vi.fn(async () => scanClean),
      ...overrides,
    });
    return { api, reply };
  }

  it("keeps a canceled continuation open and cancels only the handle it returns", async () => {
    const { api, reply } = lateContinuation();
    const { result } = await startScan(api);
    await tick();
    expect(result.current.state).toMatchObject({ status: "loading", continuing: true });
    await act(async () => {
      await result.current.cancel();
      await result.current.cancel();
    });
    expect(vi.mocked(api.createPreview).mock.calls[1][4]?.aborted).toBe(false);
    expect(api.cancelPreview).not.toHaveBeenCalled();
    expect(result.current.state).toMatchObject({ cancel: "pending", continuing: true });

    await act(async () => reply.resolve(thumbnailQueued));
    await tick(60_000);
    expect(vi.mocked(api.cancelPreview).mock.calls.map((call) => call[2])).toEqual([thumbnailId]);
    expect(api.createPreview).toHaveBeenCalledTimes(2);
    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    expect(result.current.state).toMatchObject({ status: "ready", cancel: "idle", products: [offered], active: null });
  });

  it("keeps the accepted cancellation in flight when the inspector closes before persistence", async () => {
    const persisted = deferred<void>();
    const { api, reply } = lateContinuation({ cancelPreview: vi.fn(() => persisted.promise) });
    const { result, unmount } = await startScan(api);
    await tick();
    await act(async () => result.current.cancel());
    await act(async () => reply.resolve(thumbnailQueued));
    expect(api.cancelPreview).toHaveBeenCalledWith("token", firstRef, thumbnailId, expect.any(AbortSignal));
    const signal = vi.mocked(api.cancelPreview).mock.calls[0][3];
    unmount();
    expect(signal?.aborted).toBe(false);
    await act(async () => persisted.resolve());
    expect(api.cancelPreview).toHaveBeenCalledTimes(1);
    expect(api.getState).toHaveBeenCalledTimes(1);
  });

  it("releases the late handle even after the user leaves the canceled file", async () => {
    const { api, reply } = lateContinuation();
    const { result, unmount } = await startScan(api);
    await tick();
    await act(async () => result.current.cancel());
    unmount();
    expect(vi.mocked(api.createPreview).mock.calls[1][4]?.aborted).toBe(false);
    await act(async () => reply.resolve(thumbnailQueued));

    expect(vi.mocked(api.cancelPreview).mock.calls.map((call) => [call[1], call[2]])).toEqual([[firstRef, thumbnailId]]);
  });

  it.each([
    ["a refused continuation", new ApiError(409, "conflict"), { status: "ready", cancel: "idle", products: [offered] }],
    ["an unknown outcome", new ApiError(503, "unavailable", undefined, 1), { status: "error", cancel: "unknown" }],
    ["a lost connection", new TypeError("Failed to fetch"), { status: "error", cancel: "unknown" }],
  ])("reports the cancel after %s without resending", async (_label, failure, expected) => {
    const { api, reply } = lateContinuation();
    const { result } = await startScan(api);
    await tick();
    await act(async () => result.current.cancel());
    await act(async () => reply.reject(failure));
    await tick(60_000);

    expect(api.createPreview).toHaveBeenCalledTimes(2);
    expect(api.cancelPreview).not.toHaveBeenCalled();
    expect(result.current.state).toMatchObject(expected);
    await act(async () => result.current.refresh());
    expect(result.current.state).toMatchObject({ status: "ready", cancel: "idle", products: [offered] });
  });

  it("bounds the wait for a canceled continuation", async () => {
    const { api } = lateContinuation();
    const { result } = await startScan(api);
    await tick();
    await act(async () => result.current.cancel());
    await tick(pollMaxDurationMs);

    expect(vi.mocked(api.createPreview).mock.calls[1][4]?.aborted).toBe(true);
    expect(result.current.state).toMatchObject({ status: "error", cancel: "unknown" });
  });

  it.each(["scan", "thumbnail"])("keeps the known %s handle for another try when canceling fails", async (phase) => {
    const { api, reply } = lateContinuation({
      cancelPreview: vi.fn().mockRejectedValueOnce(new ApiError(503, "unavailable")).mockResolvedValue(undefined),
      ...(phase === "scan" ? { pollPreview: vi.fn(async () => scanQueued) } : {}),
    });
    const { result } = await startScan(api);
    await tick();
    await act(async () => result.current.cancel());
    if (phase === "thumbnail") await act(async () => reply.resolve(thumbnailQueued));
    const handle = phase === "scan" ? scanId : thumbnailId;
    expect(result.current.state).toMatchObject({ status: "ready", cancel: "failed", active: { jobId: handle } });
    await tick(60_000);
    expect(api.pollPreview).toHaveBeenCalledTimes(1);

    await act(async () => result.current.cancel());
    expect(vi.mocked(api.cancelPreview).mock.calls.map((call) => call[2])).toEqual([handle, handle]);
    expect(result.current.state).toMatchObject({ status: "ready", cancel: "idle", products: [offered], active: null });
  });

  it("sends one cancel for repeated clicks and starts nothing until it settles", async () => {
    const pending = deferred<void>();
    const api = client({
      getState: vi.fn(async () => processingState([offered])),
      createPreview: vi.fn(async () => scanQueued),
      cancelPreview: vi.fn(() => pending.promise),
    });
    const { result } = await startScan(api);
    let first!: Promise<void>;
    act(() => { first = result.current.cancel(); });
    await act(async () => {
      await result.current.cancel();
      await result.current.request("thumbnail");
    });
    expect(result.current.state.cancel).toBe("pending");
    await act(async () => {
      pending.resolve();
      await first;
    });

    expect(api.cancelPreview).toHaveBeenCalledTimes(1);
    expect(api.createPreview).toHaveBeenCalledTimes(1);
    expect(result.current.state).toMatchObject({ cancel: "idle", products: [offered] });
  });

  it.each([
    ["finished", offered, { cancel: "idle", active: null }],
    ["is no longer accessible", product({ state: "unsupported", capability: null, profile: null, jobId: null }),
      { cancel: "failed", active: { jobId: scanId } }],
  ] as const)("tells apart a missing handle whose work %s", async (_label, current, expected) => {
    const api = client({
      getState: vi.fn(async () => processingState([current])),
      createPreview: vi.fn(async () => scanQueued),
      cancelPreview: vi.fn(async () => { throw new ApiError(404, "not found"); }),
    });
    const { result } = await startScan(api);
    await act(async () => result.current.cancel());

    expect(result.current.state).toMatchObject({ status: "ready", ...expected });
  });

  it.each(["asset", "permission"])("does not continue after the %s changes", async (change) => {
    const latePoll = deferred<BackupProcessingProduct>();
    const api = client({
      createPreview: vi.fn(async () => scanQueued),
      pollPreview: vi.fn(() => latePoll.promise),
    });
    const { rerender } = await startScan(api);
    await tick();
    rerender(change === "asset"
      ? { ref: secondRef, canContinue: true }
      : { ref: firstRef, canContinue: false });
    await act(async () => latePoll.resolve(scanClean));
    await tick(60_000);

    expect(api.createPreview).toHaveBeenCalledTimes(1);
  });

  it("does not resend a continuation with an unknown outcome and recovers by re-reading", async () => {
    const api = client({
      getState: vi.fn(async () => processingState([offered])),
      createPreview: vi.fn()
        .mockResolvedValueOnce(scanQueued)
        .mockRejectedValueOnce(new ApiError(503, "temporarily unavailable", undefined, 1)),
      pollPreview: vi.fn(async () => scanClean),
    });
    const { result } = await startScan(api);
    await tick(60_000);

    expect(api.createPreview).toHaveBeenCalledTimes(2);
    expect(api.pollPreview).toHaveBeenCalledTimes(1);
    expect(result.current.state.status).toBe("error");
    await act(async () => result.current.refresh());
    expect(result.current.state).toMatchObject({ status: "ready", products: [offered], active: null });
  });

  it("keeps a sent continuation while hidden and polls its thumbnail once visible", async () => {
    const thumbnail = deferred<BackupProcessingProduct>();
    const api = client({
      createPreview: vi.fn().mockResolvedValueOnce(scanQueued).mockReturnValueOnce(thumbnail.promise),
      pollPreview: vi.fn().mockResolvedValueOnce(scanClean).mockResolvedValueOnce(thumbnailReady),
    });
    const { result } = await startScan(api);
    await tick();
    await act(async () => setDocumentHidden(true));
    expect(vi.mocked(api.createPreview).mock.calls[1][4]?.aborted).toBe(false);
    await act(async () => thumbnail.resolve(thumbnailQueued));
    await tick(10_000);
    expect(api.pollPreview).toHaveBeenCalledTimes(1);

    await act(async () => setDocumentHidden(false));
    expect(result.current.state.active).toMatchObject({ jobId: thumbnailId, state: "derived" });
    expect(api.createPreview).toHaveBeenCalledTimes(2);
  });

  it("bounds the scan and its continuation with one deadline", async () => {
    const api = client({
      createPreview: vi.fn().mockResolvedValueOnce(scanQueued).mockReturnValueOnce(new Promise(() => undefined)),
      pollPreview: vi.fn(async () => scanClean),
    });
    const { result } = await startScan(api);
    await tick(pollMaxDurationMs - 1);
    expect(result.current.state.status).toBe("loading");
    await tick(1);

    expect(vi.mocked(api.createPreview).mock.calls[1][4]?.aborted).toBe(true);
    expect(result.current.state.status).toBe("error");
  });

  it("shares one polling attempt limit across the scan and the thumbnail", async () => {
    let polls = 0;
    const api = client({
      createPreview: vi.fn().mockResolvedValueOnce(scanQueued).mockResolvedValueOnce(thumbnailQueued),
      pollPreview: vi.fn(async () => {
        polls += 1;
        return polls < 20 ? scanQueued : polls === 20 ? scanClean : thumbnailQueued;
      }),
    });
    const { result } = await startScan(api);
    for (let second = 0; second < 40; second += 1) await tick();

    expect(api.pollPreview).toHaveBeenCalledTimes(pollMaxAttempts);
    expect(result.current.state.status).toBe("error");
  });

  it("lets a newer re-read replace a slower first read", async () => {
    const first = deferred<BackupAssetProcessingState>();
    const api = client({
      getState: vi.fn().mockReturnValueOnce(first.promise).mockResolvedValueOnce(processingState([offered])),
    });
    const { result } = mount(api);
    await act(async () => Promise.resolve());
    await act(async () => result.current.refresh());
    await act(async () => first.reject(new Error("late")));

    expect(result.current.state).toMatchObject({ status: "ready", products: [offered] });
  });
});
