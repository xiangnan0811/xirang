import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createOverviewApi } from "./overview-api";

function createMockResponse(status = 200, body = "") {
  return new Response(body, { status, headers: { "Content-Type": "application/json" } });
}

describe("overview api", () => {
  const fetchMock = vi.fn();
  const api = createOverviewApi();

  beforeEach(() => {
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    fetchMock.mockReset();
  });

  it("getOverviewSummary maps active policy coverage and ignores retired resource fields", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          totalNodes: 10,
          healthyNodes: 8,
          activePolicies: 3,
          runningTasks: 2,
          failedTasks24h: 1,
          currentThroughputMbps: 42.5
        }
      }))
    );

    const result = await api.getOverviewSummary("token-1");

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/overview");
    expect(init.headers).toMatchObject({ Authorization: "Bearer token-1" });
    expect(result).toEqual({ activePolicies: 3 });
  });

  it("getOverviewSummary defaults a missing activePolicies count to 0", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {}
      }))
    );

    const result = await api.getOverviewSummary("token-1");

    expect(result.activePolicies).toBe(0);
  });

  it("getBackupConfidence 请求 /overview/backup-confidence 并映射可信度字段", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          generated_at: "2026-05-17T00:00:00Z",
          summary: {
            healthy: "1",
            warning: 0,
            at_risk: "1",
            insufficient: 1,
            total: "3"
          },
          items: [
            {
              id: "policy-7",
              scope: "policy",
              policy_id: "7",
              policy_name: "daily-policy",
              node_id: "9",
              node_name: "node-a",
              status: "at_risk",
              score: "42",
              reasons: [{ code: "drill_failed", severity: "critical", message: "最近恢复演练失败" }],
              evidence: [
                {
                  type: "drill",
                  status: "failed",
                  message: "恢复演练状态 failed",
                  observed_at: "2026-05-17T01:00:00Z",
                  task_id: "3",
                  task_run_id: "11",
                  alert_id: "5"
                }
              ],
              next_steps: [{ code: "rerun_restore_drill", label: "重新执行恢复演练" }],
              targets: [{ node_id: "9", node_name: "node-a", last_backup_at: "2026-05-17T00:30:00Z" }]
            }
          ]
        }
      }))
    );

    const result = await api.getBackupConfidence("token-1");

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/overview/backup-confidence");
    expect(result.summary.atRisk).toBe(1);
    expect(result.items[0]).toMatchObject({
      policyId: 7,
      policyName: "daily-policy",
      nodeId: 9,
      status: "at_risk",
      score: 42,
      reasons: [{ code: "drill_failed", severity: "critical", message: "最近恢复演练失败" }],
      nextSteps: [{ code: "rerun_restore_drill", label: "重新执行恢复演练" }],
    });
    expect(result.items[0].evidence[0]).toMatchObject({ type: "drill", taskRunId: 11, alertId: 5 });
    expect(result.items[0].targets[0]).toEqual({ nodeId: 9, nodeName: "node-a", lastBackupAt: "2026-05-17T00:30:00Z" });
  });

  it("getBackupConfidence 对未知状态和非法数字降级到安全默认值", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          summary: {
            healthy: "bad",
            warning: "NaN",
            at_risk: "invalid",
            insufficient: null,
            total: "oops"
          },
          items: [
            {
              id: "policy-bad",
              policy_id: "bad",
              node_id: "NaN",
              status: "unexpected",
              score: "bad-score",
              reasons: [{ code: "unknown", severity: "unexpected", message: "bad severity" }],
              evidence: [{ task_id: "bad", task_run_id: "NaN", alert_id: "" }],
              targets: [{ node_id: "bad", node_name: "node-bad" }]
            }
          ]
        }
      }))
    );

    const result = await api.getBackupConfidence("token-1");

    expect(result.summary).toEqual({ healthy: 0, warning: 0, atRisk: 0, insufficient: 0, total: 0 });
    expect(result.items[0]).toMatchObject({
      policyId: undefined,
      nodeId: undefined,
      status: "insufficient",
      score: 0,
      reasons: [{ code: "unknown", severity: "info", message: "bad severity" }],
    });
    expect(result.items[0].evidence[0]).toMatchObject({ taskId: undefined, taskRunId: undefined, alertId: undefined });
    expect(result.items[0].targets[0]).toEqual({ nodeId: 0, nodeName: "node-bad", lastBackupAt: undefined });
  });

  it("keeps only typed resource associations, delivery counts and safe task destinations", async () => {
    const node = { id: 3, name: "alpha", task_ids: [8, 8, 9, -2, 1.5, true, "7", 2 ** 53], tested_at: "invalid" };
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({ code: 0, data: {
      impacts_truncated: true,
      groups: [{ id: "a", source_types: ["alert"], retrying_deliveries: 2, failed_deliveries: -1 }],
      impacts: [
        { code: "key_disabled", key_id: 6, key_name: "shared", nodes: [node, null, { id: 0 }] },
        { code: "connection_failed", nodes: [{ id: 4, tested_at: "2026-09-12T00:00:00Z" }] },
        { code: "key_expired", key_id: true, nodes: [node] }, { code: "future", nodes: [node] }, null,
      ],
    } })));
    const data = await api.getHealthIncidentTimeline("token-1");
    expect(data.impacts).toEqual([
      { code: "key_disabled", keyId: 6, keyName: "shared", nodes: [{ id: 3, name: "alpha", taskIds: [8, 9] }] },
      { code: "connection_failed", nodes: [{ id: 4, name: "", taskIds: [], testedAt: "2026-09-12T00:00:00Z" }] },
    ]);
    expect(data.groups[0]).toMatchObject({ retryingDeliveries: 2, failedDeliveries: undefined });
    expect(data.impactsTruncated).toBe(true);
    expect(data.truncated).toBeUndefined();
  });

  it("getHealthIncidentTimeline 请求健康事件时间线并映射 camelCase 字段", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          generated_at: "2026-05-17T01:00:00Z",
          window_hours: "72",
          summary: { total: "1", critical: 1, warning: 0, info: 0 },
          groups: [
            {
              id: "task-7",
              severity: "critical",
              resource: {
                type: "task",
                id: "7",
                name: "daily-backup",
                node_id: "3",
                node_name: "node-a",
                policy_id: "5",
                policy_name: "daily-policy"
              },
              last_seen_at: "2026-05-17T00:55:00Z",
              event_count: "2",
              likely_cause: "rsync exited with code 23",
              source_types: ["alert", "task_failure"],
              next_actions: [{ code: "view_task_logs", label: "查看任务日志", href: "/app/logs?task=7" }],
              signals: [
                {
                  type: "task_failure",
                  severity: "critical",
                  occurred_at: "2026-05-17T00:55:00Z",
                  message: "rsync exited with code 23",
                  task_id: "7",
                  task_run_id: "11",
                  node_id: "3",
                  policy_id: "5"
                }
              ]
            }
          ]
        }
      }))
    );

    const result = await api.getHealthIncidentTimeline("token-1", { windowHours: 72 });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/overview/health-incident-timeline?window_hours=72");
    expect(result.generatedAt).toBe("2026-05-17T01:00:00Z");
    expect(result.windowHours).toBe(72);
    expect(result.summary.critical).toBe(1);
    expect(result.groups[0]).toMatchObject({
      id: "task-7",
      severity: "critical",
      lastSeenAt: "2026-05-17T00:55:00Z",
      eventCount: 2,
      likelyCause: "rsync exited with code 23",
      sourceTypes: ["alert", "task_failure"],
    });
    expect(result.groups[0].resource).toMatchObject({
      type: "task",
      id: 7,
      nodeId: 3,
      nodeName: "node-a",
      policyId: 5,
      policyName: "daily-policy",
    });
    expect(result.groups[0].nextActions[0]).toEqual({ code: "view_task_logs", label: "查看任务日志", href: "/app/logs?task=7" });
    expect(result.groups[0].signals[0]).toMatchObject({ type: "task_failure", taskRunId: 11, nodeId: 3, policyId: 5 });
  });

  it("getHealthIncidentTimeline keeps a literal true truncation flag with the retained groups and counts", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      data: {
        window_hours: 72,
        summary: { total: 1, critical: 0, warning: 1, info: 0 },
        groups: [{ id: "retained", severity: "warning", source_types: ["alert"], event_count: 2 }],
        truncated: true,
      },
    })));

    const result = await api.getHealthIncidentTimeline("FAKE_OVERVIEW_TOKEN_FOR_TEST_ONLY");

    expect(result.truncated).toBe(true);
    expect(result.summary).toEqual({ total: 1, critical: 0, warning: 1, info: 0 });
    expect(result.groups.map((group) => group.id)).toEqual(["retained"]);
  });

  it("getHealthIncidentTimeline keeps a literal true truncation flag on an empty result", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      data: { window_hours: 72, summary: { total: 0, critical: 0, warning: 0, info: 0 }, groups: [], truncated: true },
    })));

    const result = await api.getHealthIncidentTimeline("FAKE_OVERVIEW_TOKEN_FOR_TEST_ONLY");

    expect(result.truncated).toBe(true);
    expect(result.groups).toEqual([]);
  });

  it.each<[string, Record<string, unknown>]>([
    ["absent", {}],
    ["false", { truncated: false }],
    ["null", { truncated: null }],
    ["string", { truncated: "true" }],
    ["number", { truncated: 1 }],
    ["object", { truncated: {} }],
  ])("getHealthIncidentTimeline omits truncation when the flag is %s", async (_label, flag) => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 0,
      data: { window_hours: 72, groups: [{ id: "kept", source_types: ["alert"] }], ...flag },
    })));

    const result = await api.getHealthIncidentTimeline("FAKE_OVERVIEW_TOKEN_FOR_TEST_ONLY");

    expect(result).not.toHaveProperty("truncated");
    expect(result.groups.map((group) => group.id)).toEqual(["kept"]);
  });

  it("drops retired probe and metric timeline sources and view-node-metrics actions", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          groups: [
            {
              id: "mixed",
              severity: "warning",
              resource: { type: "node", id: 3, name: "node-a" },
              source_types: ["probe", "alert", "metric"],
              next_actions: [
                { code: "view_node_metrics", label: "查看节点指标", href: "/app/nodes/3?tab=metrics" },
                { code: "view_node_alerts", label: "查看节点告警", href: "/app/nodes/3?tab=alerts" }
              ],
              signals: [
                { type: "probe", severity: "warning", message: "probe down" },
                { type: "alert", severity: "warning", message: "open alert" }
              ]
            },
            {
              id: "metrics-only",
              severity: "warning",
              resource: { type: "node", id: 4, name: "node-b" },
              source_types: ["metric"],
              next_actions: [
                { code: "view_node_metrics", label: "查看节点指标", href: "/app/nodes/4?tab=metrics" }
              ],
              signals: [
                { type: "metric", severity: "warning", message: "disk high" }
              ]
            }
          ]
        }
      }))
    );

    const result = await api.getHealthIncidentTimeline("token-1");

    expect(result.groups).toHaveLength(1);
    expect(result.groups[0].id).toBe("mixed");
    expect(result.groups[0].sourceTypes).toEqual(["alert"]);
    expect(result.groups[0].signals.map((signal) => signal.type)).toEqual(["alert"]);
    expect(result.groups[0].nextActions).toEqual([
      { code: "view_node_alerts", label: "查看节点告警", href: "/app/nodes/3?tab=alerts" }
    ]);
  });

  it("getHealthIncidentTimeline 对缺失数组、未知枚举和非法数字降级到安全默认值", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          window_hours: "invalid",
          summary: { total: "invalid", critical: "NaN", warning: "bad", info: null },
          groups: [
            {
              id: "platform",
              severity: "unexpected",
              resource: { type: "unknown", id: "bad", name: "platform", node_id: "invalid", policy_id: "0" },
              event_count: "bad",
              source_types: ["unknown-source"],
              next_actions: [{ code: "bad", label: "bad", href: "" }],
              signals: [
                {
                  type: "unknown-source",
                  severity: "unexpected",
                  occurred_at: "2026-05-17T00:00:00Z",
                  message: "bad ids",
                  alert_id: "bad",
                  delivery_id: "0",
                  task_id: "-1",
                  task_run_id: "not-a-number",
                  node_id: "3",
                  policy_id: ""
                }
              ]
            }
          ]
        }
      }))
    );

    const result = await api.getHealthIncidentTimeline("token-1");

    expect(result.windowHours).toBe(0);
    expect(result.summary).toEqual({ total: 0, critical: 0, warning: 0, info: 0 });
    expect(result.groups[0].severity).toBe("warning");
    expect(result.groups[0].eventCount).toBe(0);
    expect(result.groups[0].resource).toMatchObject({ type: "platform", id: undefined, nodeId: undefined, policyId: undefined });
    expect(result.groups[0].sourceTypes).toEqual(["alert"]);
    expect(result.groups[0].nextActions).toEqual([]);
    expect(result.groups[0].signals[0]).toMatchObject({ type: "alert", severity: "warning", alertId: undefined, deliveryId: undefined, taskId: undefined, taskRunId: undefined, nodeId: 3, policyId: undefined });
  });

  it.each([
    ["alert_triggered", { status: "failed", observed_value: 3 }, undefined],
    ["task_execution_failed", { elapsed_hours: 3 }, undefined],
    ["notification_delivery_issue", { status: "failed", private_path: "/hidden", elapsed_hours: 4 }, { status: "failed" }],
    ["notification_delivery_issue", { status: "retrying" }, { status: "retrying" }],
    ["notification_delivery_issue", { status: "sent" }, undefined],
    ["snapshot_churn_anomaly", { observed_value: 1.5, baseline_value: 0, status: "failed" }, { observedValue: 1.5, baselineValue: 0 }],
    ["snapshot_ransomware_pattern", { observed_value: -1, baseline_value: 2 }, { observedValue: -1, baselineValue: 2 }],
    ["anomaly_detected", { observed_value: Number.MAX_SAFE_INTEGER, baseline_value: -Number.MAX_SAFE_INTEGER }, { observedValue: Number.MAX_SAFE_INTEGER, baselineValue: -Number.MAX_SAFE_INTEGER }],
    ["anomaly_detected", { baseline_value: 0 }, { baselineValue: 0 }],
    ["anomaly_detected", { observed_value: "2", baseline_value: false }, undefined],
    ["anomaly_detected", { observed_value: Number.MAX_SAFE_INTEGER + 1, baseline_value: -Number.MAX_SAFE_INTEGER - 1 }, undefined],
    ["anomaly_detected", { observed_value: NaN, baseline_value: Infinity }, undefined],
    ["verified_backup_missing", { elapsed_hours: 3 }, undefined],
    ["verified_backup_stale", { elapsed_hours: 0, observed_value: 5 }, { elapsedHours: 0 }],
    ["verified_backup_stale", { elapsed_hours: Number.MAX_SAFE_INTEGER }, { elapsedHours: Number.MAX_SAFE_INTEGER }],
    ["verified_backup_stale", { elapsed_hours: -1 }, undefined],
    ["verified_backup_stale", { elapsed_hours: 1.5 }, undefined],
    ["verified_backup_stale", { elapsed_hours: "72" }, undefined],
    ["verified_backup_stale", { elapsed_hours: Number.MAX_SAFE_INTEGER + 1 }, undefined],
    ["policy_backup_failures", { failure_count: 3 }, undefined],
    ["health_attention_required", { status: "failed" }, undefined],
  ])("maps cause %s with strict per-code parameter whitelist (%j)", async (code, params, expected) => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 200, data: { groups: [{ id: "cause", source_types: ["alert"], likely_cause: "<original diagnostic>", cause_code: code, cause_params: params }] },
    })));
    const result = await api.getHealthIncidentTimeline("FAKE_OVERVIEW_TOKEN_FOR_TEST_ONLY");
    expect(result.groups).toHaveLength(1);
    expect(result.groups[0]).toMatchObject({ causeCode: code, causeParams: expected, likelyCause: "<original diagnostic>" });
  });

  it.each([undefined, null, {}, [], "bad", 1])("keeps known cause without unusable params %j", async (params) => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 200, data: { groups: [{ source_types: ["alert"], cause_code: "verified_backup_stale", cause_params: params }] },
    })));
    const result = await api.getHealthIncidentTimeline("FAKE_OVERVIEW_TOKEN_FOR_TEST_ONLY");
    expect(result.groups[0]).toMatchObject({ causeCode: "verified_backup_stale", causeParams: undefined });
  });

  it.each([undefined, "future_cause", 4, {}, null])("keeps old and unknown-cause DTO diagnostics (%j)", async (code) => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, JSON.stringify({
      code: 200, data: { groups: [{ source_types: ["alert"], likely_cause: "原始 English <diagnostic>", cause_code: code, cause_params: { status: "failed" } }] },
    })));
    const result = await api.getHealthIncidentTimeline("FAKE_OVERVIEW_TOKEN_FOR_TEST_ONLY");
    expect(result.groups[0]).toMatchObject({ causeCode: undefined, causeParams: undefined, likelyCause: "原始 English <diagnostic>" });
  });

  it("omits JSON numeric overflow measurements rather than fabricating zero", async () => {
    fetchMock.mockResolvedValueOnce(createMockResponse(200, '{"code":200,"data":{"groups":[{"source_types":["anomaly"],"cause_code":"anomaly_detected","cause_params":{"observed_value":1e999,"baseline_value":-1e999}}]}}'));
    const result = await api.getHealthIncidentTimeline("FAKE_OVERVIEW_TOKEN_FOR_TEST_ONLY");
    expect(result.groups[0]).toMatchObject({ causeCode: "anomaly_detected", causeParams: undefined });
  });

  it("getOverviewTraffic 带 window 参数并映射点位", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          window: "24h",
          bucket_minutes: 30,
          has_real_samples: true,
          truncated: true,
          generated_at: "2026-03-07T12:00:00Z",
          points: [
            {
              timestamp: "2026-03-07T11:00:00Z",
              timestamp_ms: 1741345200000,
              label: "11:00",
              throughput_mbps: 128,
              sample_count: 2,
              active_task_count: 3,
              started_count: 1,
              failed_count: 0
            }
          ]
        }
      }))
    );

    const result = await api.getOverviewTraffic("token-1", { window: "24h" });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/overview/traffic?window=24h");
    expect(result.window).toBe("24h");
    expect(result.bucketMinutes).toBe(30);
    expect(result.hasRealSamples).toBe(true);
    expect(result.truncated).toBe(true);
    expect(result.points).toEqual([
      {
        timestamp: "2026-03-07T11:00:00Z",
        timestampMs: 1741345200000,
        label: new Date(1741345200000).toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false }),
        throughputMbps: 128,
        sampleCount: 2,
        activeTaskCount: 3,
        startedCount: 1,
        failedCount: 0
      }
    ]);
  });

  it("getOverviewTraffic maps partial flag only when true on trailing bucket", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          window: "24h",
          bucket_minutes: 30,
          has_real_samples: true,
          generated_at: "2026-03-07T12:15:00Z",
          points: [
            {
              timestamp: "2026-03-07T11:30:00Z",
              timestamp_ms: 1741347000000,
              label: "11:30",
              throughput_mbps: 100,
              sample_count: 1,
              active_task_count: 1,
              started_count: 1,
              failed_count: 0
            },
            {
              timestamp: "2026-03-07T12:00:00Z",
              timestamp_ms: 1741348800000,
              label: "12:00",
              throughput_mbps: 50,
              sample_count: 1,
              active_task_count: 1,
              started_count: 1,
              failed_count: 0,
              partial: true
            }
          ]
        }
      }))
    );

    const result = await api.getOverviewTraffic("token-1", { window: "24h" });

    expect(result.points[0]?.partial).toBeUndefined();
    expect(result.points[1]?.partial).toBe(true);
  });

  it("getOverviewTraffic keeps incomplete and partial flags only when strictly true", async () => {
    const bucket = (timestamp: string, flags: Record<string, unknown>) => ({
      timestamp,
      timestamp_ms: Date.parse(timestamp),
      label: timestamp.slice(11, 16),
      throughput_mbps: 10,
      sample_count: 1,
      active_task_count: 1,
      started_count: 1,
      failed_count: 0,
      ...flags,
    });
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          window: "1h",
          bucket_minutes: 5,
          has_real_samples: true,
          truncated: true,
          generated_at: "2026-03-07T12:12:00Z",
          points: [
            bucket("2026-03-07T11:55:00Z", { incomplete: true }),
            bucket("2026-03-07T12:00:00Z", { incomplete: "true" }),
            bucket("2026-03-07T12:05:00Z", { incomplete: false }),
            bucket("2026-03-07T12:10:00Z", { partial: true }),
          ],
        },
      }))
    );

    const result = await api.getOverviewTraffic("token-1", { window: "1h" });

    expect(result.truncated).toBe(true);
    expect(result.points.map((point) => [point.incomplete, point.partial])).toEqual([
      [true, undefined],
      [undefined, undefined],
      [undefined, undefined],
      [undefined, true],
    ]);
    expect(result.points[1]).not.toHaveProperty("incomplete");
    expect(result.points[2]).not.toHaveProperty("incomplete");
    expect(result.points[3]).toMatchObject({ throughputMbps: 10, startedCount: 1, partial: true });
  });

  it("getOverviewTraffic maps per-source incomplete flags only when strictly true, independently of the aggregate", async () => {
    const bucket = (timestamp: string, flags: Record<string, unknown>) => ({
      timestamp,
      timestamp_ms: Date.parse(timestamp),
      label: timestamp.slice(11, 16),
      throughput_mbps: 10,
      sample_count: 1,
      active_task_count: 1,
      started_count: 1,
      failed_count: 0,
      ...flags,
    });
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          window: "1h",
          bucket_minutes: 5,
          has_real_samples: true,
          truncated: true,
          generated_at: "2026-03-07T12:12:00Z",
          points: [
            bucket("2026-03-07T11:50:00Z", { incomplete: true, samples_incomplete: true, started_incomplete: true, failed_incomplete: true }),
            bucket("2026-03-07T11:55:00Z", { incomplete: true, samples_incomplete: true }),
            bucket("2026-03-07T12:00:00Z", { incomplete: true, started_incomplete: true }),
            bucket("2026-03-07T12:05:00Z", { incomplete: true, failed_incomplete: true }),
            bucket("2026-03-07T12:10:00Z", { samples_incomplete: "true", started_incomplete: 1, failed_incomplete: false }),
          ],
        },
      }))
    );

    const result = await api.getOverviewTraffic("token-1", { window: "1h" });

    const flagsOf = (index: number) => {
      const { incomplete, samplesIncomplete, startedIncomplete, failedIncomplete } = result.points[index]!;
      return { incomplete, samplesIncomplete, startedIncomplete, failedIncomplete };
    };
    expect(flagsOf(0)).toEqual({ incomplete: true, samplesIncomplete: true, startedIncomplete: true, failedIncomplete: true });
    expect(flagsOf(1)).toEqual({ incomplete: true, samplesIncomplete: true, startedIncomplete: undefined, failedIncomplete: undefined });
    expect(flagsOf(2)).toEqual({ incomplete: true, samplesIncomplete: undefined, startedIncomplete: true, failedIncomplete: undefined });
    expect(flagsOf(3)).toEqual({ incomplete: true, samplesIncomplete: undefined, startedIncomplete: undefined, failedIncomplete: true });
    for (const key of ["incomplete", "samplesIncomplete", "startedIncomplete", "failedIncomplete"]) {
      expect(result.points[4]).not.toHaveProperty(key);
    }
    expect(result.points[1]).not.toHaveProperty("startedIncomplete");
    expect(result.points[1]).not.toHaveProperty("failedIncomplete");
  });

  it("getBackupHealth returns null successRate7d when trend has zero runs and maps generatedAt", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          generated_at: "2026-05-17T01:00:00Z",
          stale_nodes: [{ id: 1, name: "node-a", last_backup_at: null }],
          degraded_policies: [],
          trend: [
            { date: "2026-05-16", total: 0, success: 0, failed: 0, success_rate: null },
            { date: "2026-05-17", total: 0, success: 0, failed: 0, success_rate: null }
          ],
          summary: { total_nodes: 1, total_policies: 0, healthy_nodes: 0 }
        }
      }))
    );

    const result = await api.getBackupHealth("token-1");

    expect(result.generatedAt).toBe("2026-05-17T01:00:00Z");
    expect(result.summary.successRate7d).toBeNull();
    expect(result.summary.neverBackedUp).toBe(1);
    expect(result.summary.stale48h).toBe(0);
  });

  it("getBackupHealth computes successRate7d and maps latestVerifiedBackupAt and staleThresholdHours", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          generated_at: "2026-05-17T01:00:00Z",
          stale_threshold_hours: 24,
          latest_verified_backup_at: "2026-05-17T00:45:00Z",
          stale_nodes: [],
          degraded_policies: [],
          trend: [
            { date: "2026-05-16", total: 4, success: 3, failed: 1, success_rate: 75 },
            { date: "2026-05-17", total: 6, success: 6, failed: 0, success_rate: 100 }
          ],
          summary: { total_nodes: 1, total_policies: 1, healthy_nodes: 1 }
        }
      }))
    );

    const result = await api.getBackupHealth("token-1");

    expect(result.summary.successRate7d).toBe(90);
    expect(result.staleThresholdHours).toBe(24);
    expect(result.latestVerifiedBackupAt).toBe("2026-05-17T00:45:00Z");
  });

  it("getBackupHealth keeps no-run days distinct from a 0% day and maps recent runs", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          degraded_policies: [
            { id: 4, name: "nightly-db", consecutive_failures: 5, last_failed_at: "2026-05-17T00:10:00Z" },
          ],
          trend: [
            { date: "2026-05-15", total: 0, success: 0, failed: 0, success_rate: null },
            { date: "2026-05-16", total: 2, success: 0, failed: 1, success_rate: 0 },
            { date: "2026-05-17", total: 3, success: 2, failed: 1, success_rate: 66.66666666666667 },
          ],
          recent_runs: [
            {
              id: 12, task_id: 3, task_name: "nightly", node_id: 7, node_name: "node-a", status: "running",
              trigger_type: "auto", started_at: "2026-05-17T00:50:00Z", finished_at: null, duration_ms: null,
            },
            {
              id: 11, task_id: 3, task_name: "nightly", node_id: 7, node_name: "node-a", status: "future_status",
              trigger_type: "future_trigger", started_at: "2026-05-16T00:50:00Z", finished_at: "2026-05-16T00:50:00Z", duration_ms: 0,
            },
          ],
        },
      }))
    );

    const result = await api.getBackupHealth("token-1");

    expect(result.degradedPolicies).toEqual([
      { policyId: 4, policyName: "nightly-db", consecutiveFailures: 5, lastFailedAt: "2026-05-17T00:10:00Z" },
    ]);
    expect(result.healthTrend.map((point) => point.rate)).toEqual([null, 0, 66.7]);
    expect(result.healthTrend.map((point) => point.failed)).toEqual([0, 1, 1]);
    expect(result.recentRuns).toEqual([
      {
        id: 12, taskId: 3, taskName: "nightly", nodeId: 7, nodeName: "node-a", status: "running",
        triggerType: "auto", startedAt: "2026-05-17T00:50:00Z", finishedAt: null, durationMs: null,
      },
      {
        id: 11, taskId: 3, taskName: "nightly", nodeId: 7, nodeName: "node-a", status: "pending",
        triggerType: null, startedAt: "2026-05-16T00:50:00Z", finishedAt: "2026-05-16T00:50:00Z", durationMs: 0,
      },
    ]);
  });

  it("getStorageUsage preserves incomplete and mountPointsIncomplete flags from timed-out scans", async () => {
    fetchMock.mockResolvedValueOnce(
      createMockResponse(200, JSON.stringify({
        code: 0,
        message: "ok",
        data: {
          mount_points: [{ path: "/backup", used_gb: 20, total_gb: 100, pct: 20 }],
          per_node: [
            { node_id: 1, node_name: "node-complete", path: "/backup/n1", used_gb: 10 },
            { node_id: 2, node_name: "node-partial", path: "/backup/n2", used_gb: 2, incomplete: true },
            { node_id: 3, node_name: "node-unscanned", path: "/backup/n3", used_gb: 0, incomplete: true },
          ],
          incomplete: true,
          mount_points_incomplete: true,
        },
      }))
    );

    const result = await api.getStorageUsage("token-1");

    expect(result.incomplete).toBe(true);
    expect(result.mountPointsIncomplete).toBe(true);
    expect(result.perNode).toEqual([
      { nodeId: 1, nodeName: "node-complete", path: "/backup/n1", usedGB: 10 },
      { nodeId: 2, nodeName: "node-partial", path: "/backup/n2", usedGB: 2, incomplete: true },
      { nodeId: 3, nodeName: "node-unscanned", path: "/backup/n3", usedGB: 0, incomplete: true },
    ]);
  });
});
