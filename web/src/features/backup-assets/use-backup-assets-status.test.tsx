import { act, renderHook, waitFor } from "@testing-library/react";
import type { PropsWithChildren } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { SharedContext, type SharedContextValue } from "@/context/shared-context.shared";
import type { BackupGaReadiness } from "@/lib/api/backup-ga-api";
import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import { backupGaReadiness } from "@/test/backup-ga-fixtures";
import { NO_CAPABILITIES } from "@/test/mocks/backup-ga-readiness";

import {
  BACKUP_ASSETS_STATUS_IDLE_POLL_MS,
  BACKUP_ASSETS_STATUS_POLL_MS,
  useBackupAssetsStatus,
} from "./use-backup-assets-status";

const api = vi.hoisted(() => ({ getReadiness: vi.fn(), runInventory: vi.fn(), setEnabled: vi.fn() }));
vi.mock("@/lib/api/backup-ga-api", async (importOriginal) => ({
  ...await importOriginal<typeof import("@/lib/api/backup-ga-api")>(),
  createBackupGaApi: () => api,
}));

const running = backupGaReadiness();
const disabled = backupGaReadiness({ state: "disabled", requested: false, capabilities: NO_CAPABILITIES, actions: ["enable"] });

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

describe("useBackupAssetsStatus", () => {
  beforeEach(() => {
    for (const mock of Object.values(api)) mock.mockReset();
    api.getReadiness.mockResolvedValue(running);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("requests nothing without an administrator token", () => {
    const { result } = renderHook(() => useBackupAssetsStatus(null));
    act(() => result.current.run("disable"));
    expect(api.getReadiness).not.toHaveBeenCalled();
    expect(api.setEnabled).not.toHaveBeenCalled();
    expect(result.current).toMatchObject({ value: null, loading: false });
  });

  it("drops the previous session's state and its late answers when the token changes", async () => {
    const first = deferred<BackupGaReadiness>();
    api.getReadiness.mockReturnValueOnce(first.promise).mockResolvedValueOnce(disabled);
    const { result, rerender } = renderHook(({ token }) => useBackupAssetsStatus(token), { initialProps: { token: "a" as string | null } });
    const signal = api.getReadiness.mock.calls[0][1] as AbortSignal;

    rerender({ token: "b" });
    expect(signal.aborted).toBe(true);
    await waitFor(() => expect(result.current.value?.state).toBe("disabled"));
    await act(async () => first.resolve(running));
    expect(result.current.value?.state).toBe("disabled");

    rerender({ token: null });
    expect(result.current.value).toBeNull();
  });

  it("ignores an answer that arrives after the session ended under the same token", async () => {
    const late = deferred<BackupGaReadiness>();
    api.getReadiness.mockReturnValueOnce(late.promise);
    const { result } = renderHook(() => useBackupAssetsStatus("a"));
    bumpAuthSessionGeneration();
    await act(async () => late.resolve(running));
    expect(result.current.value).toBeNull();
  });

  it("reads again on a page refresh and keeps the last state when that read fails", async () => {
    let refreshVersion = 0;
    const wrapper = ({ children }: PropsWithChildren) => (
      <SharedContext.Provider value={{ refreshVersion } as SharedContextValue}>{children}</SharedContext.Provider>
    );
    const { result, rerender } = renderHook(() => useBackupAssetsStatus("a"), { wrapper });
    await waitFor(() => expect(result.current.value?.state).toBe("running"));

    api.getReadiness.mockRejectedValueOnce(new ApiError(503, "unavailable"));
    refreshVersion = 1;
    rerender();
    await waitFor(() => expect(result.current.failed).toBe(true));
    expect(result.current.value?.state).toBe("running");

    act(() => result.current.refresh());
    await waitFor(() => expect(result.current.failed).toBe(false));
    expect(api.getReadiness).toHaveBeenCalledTimes(3);
  });

  it("sends one request per operation and never keeps a read that started before it", async () => {
    const { result } = renderHook(() => useBackupAssetsStatus("a"));
    await waitFor(() => expect(result.current.value).not.toBeNull());
    const stale = deferred<BackupGaReadiness>();
    api.getReadiness.mockReturnValueOnce(stale.promise).mockResolvedValue(disabled);
    act(() => result.current.refresh());
    const write = deferred<void>();
    api.setEnabled.mockReturnValue(write.promise);
    act(() => {
      result.current.run("disable");
      result.current.run("disable");
      result.current.run("recheck");
    });
    expect(result.current.pending).toBe("disable");
    await act(async () => write.resolve());
    await waitFor(() => expect(result.current.value?.state).toBe("disabled"));
    await act(async () => stale.resolve(running));

    expect(result.current.value?.state).toBe("disabled");
    expect(result.current).toMatchObject({ pending: null, outcome: { operation: "disable", result: "done" } });
    expect(api.setEnabled).toHaveBeenCalledTimes(1);
    expect(api.setEnabled).toHaveBeenCalledWith("a", false);
    expect(api.runInventory).not.toHaveBeenCalled();
  });

  it.each([
    [new ApiError(409, "conflict"), "conflict"],
    [new ApiError(403, "forbidden"), "rejected"],
    [new ApiError(500, "failed"), "unconfirmed"],
    [new TypeError("Failed to fetch"), "unconfirmed"],
  ] as const)("reads the actual state again after %s", async (error, expected) => {
    api.getReadiness.mockResolvedValue(disabled);
    api.setEnabled.mockRejectedValue(error);
    const { result } = renderHook(() => useBackupAssetsStatus("a"));
    await waitFor(() => expect(result.current.value).not.toBeNull());
    act(() => result.current.run("enable"));
    await waitFor(() => expect(result.current.outcome).toEqual({ operation: "enable", result: expected }));
    await waitFor(() => expect(api.getReadiness).toHaveBeenCalledTimes(2));
    expect(result.current.value?.requested).toBe(false);
  });

  it("allows a new operation after the token returns while an old one never answered", async () => {
    api.setEnabled.mockReturnValue(new Promise(() => undefined));
    const { result, rerender } = renderHook(({ token }) => useBackupAssetsStatus(token), { initialProps: { token: "a" } });
    act(() => result.current.run("disable"));
    rerender({ token: "b" });
    rerender({ token: "a" });
    expect(result.current.pending).toBeNull();
    act(() => result.current.run("disable"));
    expect(api.setEnabled).toHaveBeenCalledTimes(2);
    await waitFor(() => expect(result.current.value).toEqual(running));
  });

  it("polls often only while the server is still working, without overlapping reads", async () => {
    vi.useFakeTimers();
    api.getReadiness.mockResolvedValueOnce(backupGaReadiness({ state: "checking" }));
    const { result } = renderHook(() => useBackupAssetsStatus("a"));
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(result.current.value?.state).toBe("checking");

    const slow = deferred<BackupGaReadiness>();
    api.getReadiness.mockReturnValueOnce(slow.promise);
    await act(async () => vi.advanceTimersByTimeAsync(BACKUP_ASSETS_STATUS_POLL_MS * 3));
    expect(api.getReadiness).toHaveBeenCalledTimes(2);

    await act(async () => slow.resolve(running));
    await act(async () => vi.advanceTimersByTimeAsync(BACKUP_ASSETS_STATUS_POLL_MS * 3));
    expect(api.getReadiness).toHaveBeenCalledTimes(2);
  });

  it.each([
    ["running", running, disabled],
    ["partial", backupGaReadiness({ state: "partial" }), backupGaReadiness({ state: "blocked", capabilities: NO_CAPABILITIES })],
    ["disabled", disabled, running],
  ])("notices a change made elsewhere while showing %s", async (_label, first, next) => {
    vi.useFakeTimers();
    api.getReadiness.mockResolvedValueOnce(first).mockResolvedValue(next);
    const { result } = renderHook(() => useBackupAssetsStatus("a"));
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(result.current.value).toEqual(first);
    await act(async () => vi.advanceTimersByTimeAsync(BACKUP_ASSETS_STATUS_IDLE_POLL_MS));
    expect(result.current.value).toEqual(next);
    expect(api.getReadiness).toHaveBeenCalledTimes(2);
  });

  it("reads nothing in a hidden tab and catches up as soon as it is shown again", async () => {
    vi.useFakeTimers();
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    api.getReadiness.mockResolvedValueOnce(running).mockResolvedValue(disabled);
    const { result } = renderHook(() => useBackupAssetsStatus("a"));
    await act(async () => vi.advanceTimersByTimeAsync(BACKUP_ASSETS_STATUS_IDLE_POLL_MS * 3));
    expect(api.getReadiness).toHaveBeenCalledTimes(1);

    hidden.mockReturnValue(false);
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(result.current.value?.state).toBe("disabled");
    expect(api.getReadiness).toHaveBeenCalledTimes(2);
  });

  it("keeps the outdated mark until a read succeeds, and recovers from a failed first read by itself", async () => {
    vi.useFakeTimers();
    api.getReadiness.mockRejectedValueOnce(new ApiError(503, "unavailable"));
    const { result } = renderHook(() => useBackupAssetsStatus("a"));
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(result.current).toMatchObject({ value: null, failed: true });

    const next = deferred<BackupGaReadiness>();
    api.getReadiness.mockReturnValueOnce(next.promise);
    await act(async () => vi.advanceTimersByTimeAsync(BACKUP_ASSETS_STATUS_IDLE_POLL_MS));
    expect(result.current).toMatchObject({ loading: true, failed: true });
    await act(async () => next.resolve(running));
    expect(result.current).toMatchObject({ loading: false, failed: false, value: { state: "running" } });
  });
});
