import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createTaskRunsApi } from "./task-runs-api";

function createMockResponse(status = 200, body = "") {
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: { get: vi.fn().mockReturnValue(null) },
    text: vi.fn().mockResolvedValue(body),
  } as unknown as Response;
}

describe("taskRunsApi", () => {
  const fetchMock = vi.fn();
  const api = createTaskRunsApi();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("preserves retrying and skipped statuses and chain and migration trigger types", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 200,
        message: "ok",
        data: [
          {
            id: 1,
            task_id: 7,
            trigger_type: "chain",
            status: "retrying",
            duration_ms: 0,
            verify_status: "none",
            throughput_mbps: 0,
            progress: 10,
            created_at: "2026-06-01T00:00:00Z",
          },
          {
            id: 2,
            task_id: 7,
            trigger_type: "migration",
            status: "skipped",
            duration_ms: 0,
            verify_status: "none",
            throughput_mbps: 0,
            progress: 0,
            created_at: "2026-06-01T00:05:00Z",
          },
        ],
        total: 2,
        page: 1,
        page_size: 10,
      })),
    );

    const controller = new AbortController();
    const result = await api.getTaskRuns("token", 7, { page: 1, pageSize: 10, signal: controller.signal });

    expect((fetchMock.mock.calls[0]?.[1] as RequestInit).signal).toBe(controller.signal);
    expect(result.items[0]).toMatchObject({
      id: 1,
      triggerType: "chain",
      status: "retrying",
    });
    expect(result.items[1]).toMatchObject({
      id: 2,
      triggerType: "migration",
      status: "skipped",
    });
  });

  it("degrades unknown status to pending and unknown trigger_type to manual", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 200,
        message: "ok",
        data: {
          id: 9,
          task_id: 7,
          trigger_type: "future_trigger",
          status: "future_status",
          duration_ms: 100,
          verify_status: "none",
          throughput_mbps: 0,
          created_at: "2026-06-01T00:00:00Z",
          composed_recovery_point_id: "a".repeat(32),
        },
      })),
    );

    const run = await api.getTaskRun("token", 9);
    expect(run.status).toBe("pending");
    expect(run.triggerType).toBe("manual");
    expect(run.composedRecoveryPointId).toBe("a".repeat(32));
  });

  it("maps a legacy reason only for runs without a recorded diagnostic", async () => {
    const row = {
      task_id: 7,
      trigger_type: "manual",
      status: "failed",
      duration_ms: 0,
      verify_status: "none",
      throughput_mbps: 0,
      created_at: "2026-06-01T00:00:00Z",
    };
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 200,
      message: "ok",
      data: [
        { ...row, id: 4, legacy_reason: "rsync_export_requires_directory" },
        { ...row, id: 3, legacy_reason: "legacy_fallback_blocked", diagnostic: { reason: "timeout" } },
        { ...row, id: 2, legacy_reason: "/private/secret" },
      ],
      total: 3,
      page: 1,
      page_size: 100,
    })));

    const { items } = await api.getTaskRuns("token", 7);
    expect(items[0].legacyReason).toBe("rsync_export_requires_directory");
    expect(items[0]).not.toHaveProperty("diagnostic");
    expect(items[1]).not.toHaveProperty("legacyReason");
    expect(items[2]).not.toHaveProperty("legacyReason");
  });

  it("keeps only the closed diagnostic vocabulary and never invents missing facts", async () => {
    const row = {
      task_id: 7,
      trigger_type: "retry",
      status: "failed",
      duration_ms: 0,
      verify_status: "none",
      throughput_mbps: 0,
      created_at: "2026-06-01T00:00:00Z",
    };
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 200,
      message: "ok",
      data: [
        {
          ...row,
          id: 4,
          diagnostic: {
            stage: "admission",
            reason: "legacy_fallback_blocked",
            protection_reason: "managed_link",
            app_profile: "/private/secret",
            source_type: "host.example",
            write_started: false,
            verified: "yes",
          },
        },
        { ...row, id: 3, diagnostic: { reason: "timeout", protection_reason: "managed_link", app_profile: "redis" } },
        { ...row, id: 2, diagnostic: { stage: "/private/secret" } },
        { ...row, id: 1 },
      ],
      total: 4,
      page: 1,
      page_size: 100,
    })));

    const { items } = await api.getTaskRuns("token", 7, { page: 1, pageSize: 100 });
    expect(items[0].diagnostic).toEqual({
      stage: "admission",
      reason: "legacy_fallback_blocked",
      protectionReason: "managed_link",
      writeStarted: false,
    });
    expect(items[1].diagnostic).toEqual({ reason: "timeout", appProfile: "redis" });
    expect(items[2]).not.toHaveProperty("diagnostic");
    expect(items[3]).not.toHaveProperty("diagnostic");
  });
});
