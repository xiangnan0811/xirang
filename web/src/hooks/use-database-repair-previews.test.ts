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

  it("asks again about the other tasks of a repaired policy, and only about those", async () => {
    const { result } = renderHook(() => useDatabaseRepairPreviews("token", targets));
    await waitFor(() => expect(result.current.previews.get(4)).toMatchObject({ state: "available" }));
    getDatabaseRepairMock.mockClear();

    // The ES2022 lib configured for web/ has no Promise.withResolvers.
    let answer!: (value: DatabaseRepairPreview) => void;
    getDatabaseRepairMock.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    act(() => result.current.applyPreview(preview(2, "ready"), [2, 3]));

    expect(result.current.previews.get(2)).toMatchObject({ state: "ready" });
    expect(result.current.previews.get(3)).toMatchObject({ state: "available" });
    expect(getDatabaseRepairMock.mock.calls.map((call) => call[1])).toEqual([3]);

    await act(async () => answer(preview(3, "ready")));
    expect(result.current.previews.get(3)).toMatchObject({ state: "ready" });
  });

  it("does not ask about other tasks after a check that changes nothing", async () => {
    const { result } = renderHook(() => useDatabaseRepairPreviews("token", targets));
    await waitFor(() => expect(result.current.previews.get(4)).toMatchObject({ state: "available" }));
    getDatabaseRepairMock.mockClear();
    act(() => result.current.applyPreview(preview(2, "available")));
    expect(getDatabaseRepairMock).not.toHaveBeenCalled();
  });
});
