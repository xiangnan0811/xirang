import { act, renderHook, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { DatabaseRepairPreview } from "@/types/domain";
import { useDatabaseRepairPreviews } from "./use-database-repair-previews";

const { getDatabaseRepairMock } = vi.hoisted(() => ({ getDatabaseRepairMock: vi.fn() }));
vi.mock("@/lib/api/database-repair", () => ({
  createDatabaseRepairApi: () => ({ getDatabaseRepair: getDatabaseRepairMock }),
}));

function preview(taskId: number, state: DatabaseRepairPreview["state"]): DatabaseRepairPreview {
  return {
    taskId, revision: "r", state, reason: state === "ready" ? "" : "legacy_export_source", affectedTaskIds: [2, 3],
    configurationChanged: false, canRepair: state !== "ready", canResume: false,
  };
}

const targets = [2, 3, 4].map((taskId) => ({ taskId, version: "1" }));

describe("useDatabaseRepairPreviews", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    getDatabaseRepairMock.mockImplementation((_token: string, id: number) => Promise.resolve(preview(id, "available")));
  });

  it("reads only the changed tasks again and keeps their last answer until then", async () => {
    const { result } = renderHook(() => useDatabaseRepairPreviews("token", targets));
    await waitFor(() => expect(result.current.previews.get(4)).toMatchObject({ state: "available" }));
    getDatabaseRepairMock.mockClear();

    // The ES2022 lib configured for web/ has no Promise.withResolvers.
    const answers = new Map<number, (value: DatabaseRepairPreview) => void>();
    getDatabaseRepairMock.mockImplementation((_token: string, id: number) =>
      new Promise((resolve) => { answers.set(id, resolve); }));
    act(() => result.current.refreshPreviews([2, 3]));

    expect(getDatabaseRepairMock.mock.calls.map((call) => call[1])).toEqual([2, 3]);
    expect(result.current.previews.get(2)).toMatchObject({ state: "available" });

    await act(async () => {
      for (const [id, answer] of answers) answer(preview(id, "ready"));
    });
    expect(result.current.previews.get(2)).toMatchObject({ state: "ready" });
    expect(result.current.previews.get(3)).toMatchObject({ state: "ready" });
  });

  it("ignores an answer that was requested before the refresh", async () => {
    let answerOld!: (value: DatabaseRepairPreview) => void;
    getDatabaseRepairMock.mockReturnValueOnce(new Promise((resolve) => { answerOld = resolve; }));
    const { result } = renderHook(() => useDatabaseRepairPreviews("token", targets.slice(0, 1)));
    await waitFor(() => expect(getDatabaseRepairMock).toHaveBeenCalledTimes(1));

    getDatabaseRepairMock.mockResolvedValue(preview(2, "ready"));
    act(() => result.current.refreshPreviews([2]));
    await waitFor(() => expect(result.current.previews.get(2)).toMatchObject({ state: "ready" }));
    await act(async () => answerOld(preview(2, "available")));
    expect(result.current.previews.get(2)).toMatchObject({ state: "ready" });
  });

  it("re-reads a repaired task when the old GET settles in the refresh turn before cleanup", async () => {
    let finish!: (value: DatabaseRepairPreview) => void;
    getDatabaseRepairMock.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }))
      .mockResolvedValueOnce(preview(2, "ready"));
    const { result } = renderHook(() => useDatabaseRepairPreviews("token", [{ taskId: 2, version: "24" }]));
    await act(async () => {
      result.current.refreshPreviews([2]);
      finish(preview(2, "available"));
      await Promise.resolve();
    });
    await waitFor(() => expect(result.current.previews.get(2)).toMatchObject({ state: "ready" }));
    expect(getDatabaseRepairMock).toHaveBeenCalledTimes(2);
  });

  it("does not keep the old answer when the refresh fails", async () => {
    const { result } = renderHook(() => useDatabaseRepairPreviews("token", targets.slice(0, 1)));
    await waitFor(() => expect(result.current.previews.get(2)).toMatchObject({ state: "available" }));
    getDatabaseRepairMock.mockRejectedValue(new Error("offline"));
    act(() => result.current.refreshPreviews([2]));
    await waitFor(() => expect(result.current.previews.get(2)).toBe("error"));
  });
});
