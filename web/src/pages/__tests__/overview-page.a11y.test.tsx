import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";

import { runAxe } from "@/test/a11y-helpers";

// Wave 4 PR-C：overview 页 a11y smoke 测试。
// PR-D: 改用 runAxe 共享辅助（默认关闭 color-contrast，详见 a11y-helpers.ts）。

const mockNavigate = vi.fn();

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>("react-router-dom");
  return {
    ...actual,
    useNavigate: () => mockNavigate,
    useSearchParams: () => [new URLSearchParams()],
    Link: ({ to, children, ...props }: Record<string, unknown>) => (
      <a href={to as string} {...props}>
        {children as React.ReactNode}
      </a>
    ),
  };
});

const sharedRef: { current: Record<string, unknown> } = { current: {} };
const nodesRef: { current: Record<string, unknown> } = { current: {} };
const tasksRef: { current: Record<string, unknown> } = { current: {} };

vi.mock("@/context/shared-context.hooks", () => ({
  useSharedContext: () => sharedRef.current,
}));
vi.mock("@/context/nodes-context.hooks", () => ({
  useNodesContext: () => nodesRef.current,
}));
vi.mock("@/context/tasks-context.hooks", () => ({
  useTasksContext: () => tasksRef.current,
}));
const fetchDeliveryStatsMock = vi.fn();
vi.mock("@/context/alerts-context.hooks", () => ({
  useAlertsContext: () => ({ fetchAlertDeliveryStats: fetchDeliveryStatsMock }),
}));
vi.mock("@/components/setup-wizard", () => ({ SetupWizard: () => null }));
vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ token: "test-token", username: "viewer", role: "viewer" }),
}));

const getBackupConfidenceMock = vi.fn();
const getBackupHealthMock = vi.fn();
vi.mock("@/lib/api/client", () => ({
  apiClient: {
    getBackupConfidence: (...args: unknown[]) => getBackupConfidenceMock(...args),
    getBackupHealth: (...args: unknown[]) => getBackupHealthMock(...args),
  },
}));

const fetchHealthIncidentTimelineMock = vi.fn();
const fetchOverviewTrafficMock = vi.fn();
const refreshNodesMock = vi.fn().mockResolvedValue(undefined);
const refreshTasksMock = vi.fn().mockResolvedValue(undefined);

function buildContext() {
  const nodes = [
    {
      id: 1,
      name: "Node-001",
      host: "node-1.example.com",
      address: "10.0.0.1",
      ip: "10.0.0.1",
      port: 22,
      username: "root",
      authType: "key",
      status: "online" as const,
      tags: ["prod"],
      lastSeenAt: "2026-02-24 12:00:00",
      lastBackupAt: "2026-02-24 11:00:00",
      connectionLatencyMs: 12,
    },
  ];

  sharedRef.current = {
    overview: {
      activePolicies: 2,
    },
    refreshVersion: 0,
    fetchOverviewTraffic: fetchOverviewTrafficMock,
    fetchHealthIncidentTimeline: fetchHealthIncidentTimelineMock,
    loading: false,
    warning: null,
    lastSyncedAt: "",
    globalSearch: "",
    setGlobalSearch: vi.fn(),
    refresh: vi.fn(),
  };
  nodesRef.current = {
    nodes,
    refreshNodes: refreshNodesMock,
    nodesLoading: false,
    nodesError: null,
    nodesLoaded: true,
    createNode: vi.fn(),
    updateNode: vi.fn(),
    deleteNode: vi.fn(),
    deleteNodes: vi.fn(),
    testNodeConnection: vi.fn(),
    triggerNodeBackup: vi.fn(),
  };
  tasksRef.current = {
    tasks: [
      {
        id: 1,
        name: "测试任务1",
        policyName: "测试任务1",
        nodeName: "Node-001",
        nodeId: 1,
        status: "success",
        progress: 100,
        startedAt: "2026-03-01",
        createdAt: "2026-03-01 09:30:00",
        updatedAt: "2026-03-01 10:00:00",
        speedMbps: 80,
      },
    ],
    refreshTasks: refreshTasksMock,
    tasksLoading: false,
    tasksError: null,
    tasksLoaded: true,
    createTask: vi.fn(),
    updateTask: vi.fn(),
    deleteTask: vi.fn(),
    triggerTask: vi.fn(),
    cancelTask: vi.fn(),
    retryTask: vi.fn(),
    pauseTask: vi.fn(),
    resumeTask: vi.fn(),
    skipNextTask: vi.fn(),
    refreshTask: vi.fn(),
    fetchTaskLogs: vi.fn(),
  };
}

import { OverviewPage } from "../overview-page";

describe("OverviewPage a11y smoke", () => {
  beforeEach(() => {
    mockNavigate.mockReset();
    fetchDeliveryStatsMock.mockReset().mockResolvedValue({ windowHours: 24, totalSent: 3, totalFailed: 0, successRate: 100, byIntegration: [] });
    refreshNodesMock.mockReset().mockResolvedValue(undefined);
    refreshTasksMock.mockReset().mockResolvedValue(undefined);
    getBackupConfidenceMock.mockReset().mockResolvedValue({
      generatedAt: "2026-05-17T01:00:00Z",
      summary: { healthy: 1, warning: 0, atRisk: 0, insufficient: 0, total: 1 },
      items: [],
    });
    getBackupHealthMock.mockReset().mockResolvedValue({
      generatedAt: "2026-05-17T01:00:00Z",
      staleNodes: [],
      degradedPolicies: [],
      healthTrend: [],
      recentRuns: [],
      summary: {
        totalNodes: 1,
        neverBackedUp: 0,
        stale48h: 0,
        policiesHealthy: 1,
        policiesDegraded: 0,
        successRate7d: null,
      },
    });
    fetchHealthIncidentTimelineMock.mockReset();
    fetchHealthIncidentTimelineMock.mockResolvedValue({
      generatedAt: "2026-05-17T01:00:00Z",
      windowHours: 72,
      summary: { total: 0, critical: 0, warning: 0, info: 0 },
      groups: [],
    });
    fetchOverviewTrafficMock.mockReset();
    fetchOverviewTrafficMock.mockResolvedValue({
      window: "1h",
      bucketMinutes: 5,
      hasRealSamples: true,
      generatedAt: "2026-03-08T00:00:00Z",
      points: [
        {
          timestamp: "2026-03-08T00:00:00Z",
          timestampMs: Date.parse("2026-03-08T00:00:00Z"),
          label: "00:00",
          throughputMbps: 120,
          sampleCount: 1,
          activeTaskCount: 1,
          startedCount: 1,
          failedCount: 0,
        },
      ],
    });
    buildContext();
  });

  it("初始渲染无 axe violations（关 color-contrast）", async () => {
    const { container } = render(<OverviewPage />);

    await screen.findByText("全部可信");
    expect(screen.queryByRole("heading", { level: 2, name: /健康事件/ })).not.toBeInTheDocument();

    const results = await runAxe(container);
    expect(results).toHaveNoViolations();
  });

  it("populated localized incident with native diagnostic disclosure has no axe violations", async () => {
    fetchHealthIncidentTimelineMock.mockResolvedValue({
      impacts: [{ code: "connection_failed", nodes: [{ id: 2, name: "edge", taskIds: [1, 2], testedAt: "2026-10-15T12:00:00Z" }] }],
      groups: [{
        id: "task-1", severity: "critical",
        resource: { type: "task", id: 1, name: "<用户 backup>" },
        lastSeenAt: "2026-10-15T12:00:00Z", eventCount: 1,
        causeCode: "task_execution_failed", likelyCause: "<原始 source diagnostic>",
        sourceTypes: ["task_failure"], nextActions: [], signals: [],
      }],
    });
    const { container } = render(<OverviewPage />);
    await screen.findByText("任务执行失败。");
    expect(screen.getByText("来源诊断").tagName).toBe("SUMMARY");
    expect(screen.getByRole("link", { name: "查看任务日志" })).toHaveAttribute("href", "/app/logs?task=1");
    expect(await runAxe(container)).toHaveNoViolations();
  });

  it("current failure and failed delivery notices have no axe violations", async () => {
    fetchDeliveryStatsMock.mockResolvedValue({ windowHours: 24, totalSent: 3, totalFailed: 1, successRate: 75, byIntegration: [] });
    tasksRef.current = {
      ...tasksRef.current,
      tasks: [{
        id: 2, name: "照片", policyName: "照片", nodeName: "Node-001", nodeId: 1, status: "failed", progress: 0,
        startedAt: "-", speedMbps: 0, enabled: true, lastError: "SSH 连接失败: refused",
      }],
    };
    const { container } = render(<OverviewPage />);
    await screen.findByText("近 24 小时有 1 条通知投递失败");
    expect(screen.getByRole("region", { name: "当前失败任务摘要" })).toBeInTheDocument();
    expect(await runAxe(container)).toHaveNoViolations();
  });

  it("empty traffic and empty recent tasks states using EmptyState have no axe violations", async () => {
    fetchOverviewTrafficMock.mockResolvedValue({
      window: "24h",
      bucketMinutes: 30,
      hasRealSamples: false,
      generatedAt: "2026-03-08T00:00:00Z",
      points: [],
    });
    tasksRef.current = { ...tasksRef.current, tasks: [] };

    const { container } = render(<OverviewPage />);
    await screen.findByText("近 24 小时暂无数据");
    expect(screen.getByText("暂无任务")).toBeInTheDocument();
    expect(await runAxe(container)).toHaveNoViolations();
  });
});
