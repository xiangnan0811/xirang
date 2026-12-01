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
});
