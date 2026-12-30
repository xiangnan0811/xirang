import "@testing-library/jest-dom/vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { NodeRecord } from "@/types/domain";
import OverviewTab from "./overview-tab";
import type { OverviewTabProps } from "./types";

const node = { id: 1, name: "db-1", lastBackupAt: "2026-05-20 09:00:00" } as NodeRecord;

function renderTab(overrides: Partial<OverviewTabProps> = {}) {
  const props: OverviewTabProps = {
    nodeId: 1,
    token: "token-1",
    node,
    summary: { openAlerts: 2, runningTasks: 1 },
    summaryError: null,
    summaryLoading: false,
    onRetrySummary: vi.fn(),
    onOpenTasks: vi.fn(),
    onOpenAlerts: vi.fn(),
    ...overrides,
  };
  render(<OverviewTab {...props} />);
  return props;
}

describe("OverviewTab", () => {
  it("shows the latest backup and opens the matching filter from each card", () => {
    const props = renderTab();
    fireEvent.click(screen.getByRole("button", { name: /未处理告警/ }));
    expect(props.onOpenAlerts).toHaveBeenCalledExactlyOnceWith("open");
    fireEvent.click(screen.getByRole("button", { name: /正在运行任务/ }));
    expect(props.onOpenTasks).toHaveBeenLastCalledWith("running");
    const backup = screen.getByRole("button", { name: /最近备份/ });
    expect(backup).toHaveTextContent("2026-05-20 09:00:00");
    expect(backup).toHaveTextContent("不代表已验证恢复");
  });

  it("shows unknown counts instead of zero after a failed read and retries it", () => {
    const props = renderTab({ summary: null, summaryError: new Error("offline") });
    expect(screen.queryByText("0")).not.toBeInTheDocument();
    expect(screen.queryByText("暂无未处理告警")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(props.onRetrySummary).toHaveBeenCalledTimes(1);
  });
});
