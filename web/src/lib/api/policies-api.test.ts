import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPoliciesApi } from "./policies-api";

function createMockResponse(body: unknown) {
  return {
    status: 200,
    ok: true,
    headers: { get: vi.fn().mockReturnValue(null) },
    text: vi.fn().mockResolvedValue(JSON.stringify({ code: 0, message: "ok", data: body })),
  } as unknown as Response;
}

describe("policies api mapping", () => {
  const fetchMock = vi.fn();
  const api = createPoliciesApi();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("maps drill-trigger task_run_id to taskRunId", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse({
      task_run_id: "42",
      message: "恢复演练已触发",
    }));

    await expect(api.triggerDrill("token", 7)).resolves.toEqual({
      taskRunId: 42,
      message: "恢复演练已触发",
    });
    expect(String(fetchMock.mock.calls[0][0])).toBe("/api/v1/policies/7/drill-trigger");
    expect((fetchMock.mock.calls[0][1] as RequestInit).method).toBe("POST");
  });

  const row = { id: 7, name: "db", source_path: "", target_path: "/backup", cron_spec: "@daily", enabled: true };

  it("maps the backup scope and treats a missing one as unspecified", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse([
      { ...row, backup_scope: "database_only" },
      { ...row, id: 8, source_path: "/tmp/old.sql", backup_scope: "", legacy_export_source: true },
      { ...row, id: 9 },
    ]));

    const policies = await api.getPolicies("token");
    expect(policies.map((policy) => [policy.backupScope, policy.legacyExportSource])).toEqual([
      ["database_only", false],
      ["", true],
      ["", false],
    ]);
  });

  it("treats unusable policy write acknowledgements as unknown", async () => {
    const input = { name: "db", sourcePath: "", cron: "@daily", criticalThreshold: 1, enabled: true, nodeIds: [], verifyEnabled: false, verifySampleRate: 0 };
    fetchMock.mockResolvedValueOnce(createMockResponse(null)).mockResolvedValueOnce(createMockResponse({ ...row, id: 8 }));
    await expect(api.createPolicy("token", input)).rejects.toThrow("Invalid policy save response");
    await expect(api.updatePolicy("token", 7, input)).rejects.toThrow("Invalid policy save response");
  });

  it("requires a complete inventory for save recovery while preserving normal reads", async () => {
    for (const payload of [null, {}, [null], [{ ...row, id: 0 }], [{ ...row, name: null }]]) {
      fetchMock.mockResolvedValueOnce(createMockResponse(payload));
      await expect(api.getPolicies("token", { strict: true })).rejects.toThrow("Invalid policy inventory");
    }
    fetchMock.mockResolvedValueOnce(createMockResponse([]));
    await expect(api.getPolicies("token", { strict: true })).resolves.toEqual([]);
    fetchMock.mockResolvedValueOnce(createMockResponse(null));
    await expect(api.getPolicies("token")).resolves.toEqual([]);
  });

  it("sends an explicit or cleared scope and omits an unspecified one", async () => {
    fetchMock.mockImplementation(async () => createMockResponse(row));
    const input = {
      name: "db",
      sourcePath: "",
      cron: "@daily",
      criticalThreshold: 1,
      enabled: true,
      nodeIds: [],
      verifyEnabled: false,
      verifySampleRate: 0,
    };

    await api.updatePolicy("token", 7, { ...input, backupScope: "database_only" });
    await api.updatePolicy("token", 7, { ...input, backupScope: "" });
    await api.updatePolicy("token", 7, input);

    const bodies = fetchMock.mock.calls.map((call) => JSON.parse(String((call[1] as RequestInit).body)));
    expect(bodies[0]).toMatchObject({ backup_scope: "database_only", source_path: "" });
    expect(bodies[1]).toMatchObject({ backup_scope: "" });
    expect(bodies[2]).not.toHaveProperty("backup_scope");
  });
});
