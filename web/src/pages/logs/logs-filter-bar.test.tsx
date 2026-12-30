import "@testing-library/jest-dom/vitest";
import { describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import type { NodeRecord, TaskRecord } from "@/types/domain";
import { LogsFilterBar, type LogsFilterBarProps } from "./logs-filter-bar";

const nodes: NodeRecord[] = [
  {
    id: 1,
    name: "node-prod-1",
    host: "10.0.0.1",
    address: "10.0.0.1",
    ip: "10.0.0.1",
    port: 22,
    username: "root",
    authType: "key",
    status: "online",
    tags: [],
    lastSeenAt: "2026-03-01 10:00:00",
    lastBackupAt: "2026-03-01 09:00:00",
    connectionLatencyMs: 5,
  },
];

const tasks: TaskRecord[] = [
  {
    id: 11,
    name: "网站数据库备份",
    policyName: "默认策略",
    nodeId: 1,
    nodeName: "node-prod-1",
    status: "success",
    progress: 100,
    startedAt: "-",
    speedMbps: 0,
    enabled: true,
  },
  {
    id: 12,
    name: "   ",
    policyName: "策略兜底名称",
    nodeId: 1,
    nodeName: "node-prod-1",
    status: "failed",
    progress: 0,
    startedAt: "-",
    speedMbps: 0,
    enabled: true,
  },
  {
    id: 13,
    name: "",
    policyName: "",
    nodeId: 1,
    nodeName: "node-prod-1",
    status: "pending",
    progress: 0,
    startedAt: "-",
    speedMbps: 0,
    enabled: true,
  },
];

function renderBar(overrides: Partial<LogsFilterBarProps> = {}) {
  const props: LogsFilterBarProps = {
    mode: "task",
    nodes,
    tasks,
    selectedNode: "all",
    selectedTask: "all",
    keyword: "",
    connected: true,
    connectionWarning: null,
    progressValue: 42,
    normalizedProgress: 42,
    showProgress: true,
    filteredCount: 2,
    totalCount: 10,
    errorCode: "E_TEST",
    taskListReady: true,
    logActionsDisabled: false,
    diagnosticDisabled: false,
    onNodeChange: vi.fn(),
    onTaskChange: vi.fn(),
    onKeywordChange: vi.fn(),
    onReset: vi.fn(),
    onExport: vi.fn(),
    onDiagnostic: vi.fn(),
    onFullscreen: vi.fn(),
    ...overrides,
  };
  return render(<LogsFilterBar {...props} />);
}

describe("LogsFilterBar", () => {
  it("labels tasks with #ID and task name, falling back to policy name then task ID", () => {
    renderBar();

    const select = screen.getByRole("combobox", { name: "日志任务筛选" });
    expect(within(select).getByRole("option", { name: "#11 网站数据库备份" })).toBeInTheDocument();
    expect(within(select).getByRole("option", { name: "#12 策略兜底名称" })).toBeInTheDocument();
    expect(within(select).getByRole("option", { name: "任务#13" })).toBeInTheDocument();
    expect(within(select).queryByRole("option", { name: "#11 默认策略" })).not.toBeInTheDocument();
  });

  it("keeps run snapshot mode free of current-task selectors, progress, connection warnings and error codes", () => {
    renderBar({
      mode: "run",
      connectionWarning: "实时通道断开",
      errorCode: "E_CURRENT_TASK",
    });

    expect(screen.queryByRole("combobox", { name: "日志节点筛选" })).not.toBeInTheDocument();
    expect(screen.queryByRole("combobox", { name: "日志任务筛选" })).not.toBeInTheDocument();
    expect(screen.queryByRole("progressbar", { name: "日志任务进度" })).not.toBeInTheDocument();
    expect(screen.queryByText("实时通道断开")).not.toBeInTheDocument();
    expect(screen.queryByText(/E_CURRENT_TASK/)).not.toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "日志关键词筛选" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "重置筛选" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "导出" })).toBeInTheDocument();
  });

  it("avoids fixed narrow button widths and non-shrinking selects for mobile viewports", () => {
    renderBar();

    const resetBtn = screen.getByRole("button", { name: "重置筛选" });
    const exportBtn = screen.getByRole("button", { name: "导出" });
    expect(resetBtn.className).not.toContain("w-[80px]");
    expect(exportBtn.className).not.toContain("w-[80px]");

    const taskSelectWrapper = screen.getByRole("combobox", { name: "日志任务筛选" }).parentElement!;
    expect(taskSelectWrapper.className).toContain("w-full");
    expect(taskSelectWrapper.className).toContain("min-w-0");
  });
});
