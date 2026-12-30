import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { beginAuthTransitionBarrier, clearAuthTransitionBarrier } from "@/lib/api/core";
import { useAlertBell } from "./use-alert-bell";

const api = vi.hoisted(() => ({
  getAlertUnreadCount: vi.fn(),
  getRecentAlerts: vi.fn(),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: api,
}));

describe("useAlertBell", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    api.getAlertUnreadCount.mockReset();
    api.getRecentAlerts.mockReset();
    clearAuthTransitionBarrier();
  });

  afterEach(() => {
    clearAuthTransitionBarrier();
    vi.useRealTimers();
  });

  it("drops in-flight unread results and does not poll during an auth transition", async () => {
    let resolveUnread!: (value: { total: number; critical: number; warning: number }) => void;
    api.getAlertUnreadCount.mockReturnValue(new Promise((resolve) => {
      resolveUnread = resolve;
    }));
    const { result } = renderHook(() => useAlertBell("token-1"));
    await act(async () => {
      await Promise.resolve();
    });
    expect(api.getAlertUnreadCount).toHaveBeenCalledTimes(1);

    act(() => {
      beginAuthTransitionBarrier();
    });
    await act(async () => {
      resolveUnread({ total: 4, critical: 1, warning: 0 });
    });
    expect(result.current.unreadCount).toBeNull();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(api.getAlertUnreadCount).toHaveBeenCalledTimes(1);

    api.getAlertUnreadCount.mockResolvedValue({ total: 2, critical: 0, warning: 1 });
    act(() => {
      clearAuthTransitionBarrier();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(api.getAlertUnreadCount.mock.calls.length).toBeGreaterThan(1);
  });

  it("withdraws the previous count as soon as a reread starts, and marks it as loading", async () => {
    api.getAlertUnreadCount.mockResolvedValueOnce({ total: 2, critical: 1, warning: 1 });
    const { result } = renderHook(() => useAlertBell("token-1"));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(result.current.unreadCount?.total).toBe(2);
    expect(result.current.countLoading).toBe(false);
    let finish!: (value: { total: number; critical: number; warning: number }) => void;
    api.getAlertUnreadCount.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(result.current).toMatchObject({ unreadCount: null, countLoading: true, countError: false });
    await act(async () => { finish({ total: 5, critical: 5, warning: 0 }); });
    expect(result.current).toMatchObject({ unreadCount: { total: 5 }, countLoading: false });
  });

  it("ignores a slower recent read that was replaced by a newer one", async () => {
    api.getAlertUnreadCount.mockResolvedValue({ total: 0, critical: 0, warning: 0 });
    let finishFirst!: (rows: unknown[]) => void;
    api.getRecentAlerts.mockReturnValueOnce(new Promise((resolve) => { finishFirst = resolve; })).mockRejectedValueOnce(new Error("503"));
    const { result } = renderHook(() => useAlertBell("token-1"));
    await act(async () => { void result.current.fetchRecent(); });
    await act(async () => { await result.current.fetchRecent(); });
    await act(async () => { finishFirst([{ id: "alert-1" }]); });
    expect(result.current.recentError).toBe(true);
    expect(result.current.recentAlerts).toEqual([]);
  });
});
