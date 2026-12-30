import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createSLOApi } from "./slo";

// Shape and values follow the real GET /slos/:id/compliance responses.
const quietHour = {
  slo_id: 3,
  name: "QuietHour",
  metric_type: "success_rate",
  window_start: "2026-12-02T14:45:45.177944755Z",
  window_end: "2026-12-30T14:45:45.177944755Z",
  threshold: 0.99,
  observed: 1,
  sample_count: 200,
  error_budget_remaining_pct: 100,
  burn_rate_1h: null as unknown,
  status: "healthy",
};

describe("getSLOCompliance", () => {
  const fetchMock = vi.fn();
  const api = createSLOApi();
  const read = (data: unknown) => {
    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ code: 200, message: "ok", data })));
    return api.getSLOCompliance("token", 3);
  };

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("keeps the long-window result when the past hour had no runs", async () => {
    await expect(read(quietHour)).resolves.toMatchObject({
      sloId: 3, threshold: 0.99, observed: 1, sampleCount: 200, errorBudgetRemainingPct: 100, burnRate1h: null, status: "healthy",
    });
  });

  it.each([
    ["a measured zero", 0, 0],
    ["a measured rate", 99.99999999999991, 99.99999999999991],
    ["null", null, null],
    ["a missing field", undefined, null],
    ["text", "0", null],
    ["a negative number", -1, null],
  ])("reads %s as the hourly burn rate without inventing a zero", async (_label, wire, expected) => {
    const result = await read({ ...quietHour, burn_rate_1h: wire });
    expect(result.burnRate1h).toBe(expected);
    expect(result.observed).toBe(1);
  });

  it("keeps real zeroes in a breached result", async () => {
    await expect(read({ ...quietHour, observed: 0, error_budget_remaining_pct: 0, sample_count: 100, status: "breached" }))
      .resolves.toMatchObject({ observed: 0, errorBudgetRemainingPct: 0, sampleCount: 100, status: "breached" });
  });

  it("accepts an SLO that has no samples yet", async () => {
    await expect(read({ ...quietHour, observed: 0, error_budget_remaining_pct: 0, sample_count: 0, status: "insufficient_data" }))
      .resolves.toMatchObject({ sampleCount: 0, status: "insufficient_data" });
  });

  it.each([
    ["no data", null],
    ["another SLO's result", { ...quietHour, slo_id: 4 }],
    ["an unknown status", { ...quietHour, status: "ok" }],
    ["no status", { ...quietHour, status: undefined }],
    ["no observed value", { ...quietHour, observed: undefined }],
    ["a null observed value", { ...quietHour, observed: null }],
    ["an observed value above 1", { ...quietHour, observed: 99 }],
    ["no error budget", { ...quietHour, error_budget_remaining_pct: undefined }],
    ["a text error budget", { ...quietHour, error_budget_remaining_pct: "100" }],
    ["no sample count", { ...quietHour, sample_count: undefined }],
    ["a fractional sample count", { ...quietHour, sample_count: 1.5 }],
    ["no threshold", { ...quietHour, threshold: null }],
  ])("fails the read for %s instead of reporting zero or insufficient data", async (_label, data) => {
    await expect(read(data)).rejects.toThrow();
  });
});
