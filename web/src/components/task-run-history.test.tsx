import "@testing-library/jest-dom/vitest";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { TaskRunRecord } from "@/types/domain";
import { TaskRunHistory } from "./task-run-history";

const { getTaskRuns } = vi.hoisted(() => ({ getTaskRuns: vi.fn() }));
vi.mock("@/lib/api/client", () => ({ apiClient: { getTaskRuns } }));
vi.mock("@/components/task-run-detail", () => ({
  TaskRunDetail: ({ onBack }: { onBack: () => void }) => <button onClick={onBack}>back</button>,
}));

function run(id: number): TaskRunRecord {
  return { id, taskId: 7, status: "success", triggerType: "manual", startedAt: "today", durationMs: 0, throughputMbps: 0, verifyStatus: "none" } as TaskRunRecord;
}

describe("task run history", () => {
  it("separates a finished 0 ms run, an unfinished run and one canceled before it started", async () => {
    getTaskRuns.mockReset();
    getTaskRuns.mockResolvedValueOnce({
      items: [
        { ...run(3), status: "running", triggerType: "auto", durationMs: undefined },
        { ...run(2), status: "canceled", startedAt: "-", finishedAt: "2026-02-24 10:00:00", createdAt: "2026-02-24 09:59:00", lastError: "任务已取消" },
        { ...run(1), status: "failed", finishedAt: "2026-02-24 10:00:00", lastError: "/private/path exploded" },
      ],
      total: 3,
    });
    render(<TaskRunHistory taskId={7} token="token" />);
    const row = async (id: number) => (await screen.findByText(`#${id}`)).closest("button")!;

    expect(await screen.findByText(/这里是各次执行留下的记录/)).toBeInTheDocument();
    expect(await row(3)).toHaveTextContent("耗时：—");
    expect(await row(3)).toHaveTextContent("自动化");
    expect(await row(2)).toHaveTextContent("创建：2026-02-24 09:59:00");
    expect(await row(2)).toHaveTextContent("耗时：0ms");
    expect(await row(2)).toHaveTextContent("执行前已取消");
    expect(await row(1)).toHaveTextContent("耗时：0ms");
    expect(await row(1)).toHaveTextContent("未能自动识别失败原因");
    expect(await row(1)).not.toHaveTextContent("/private/path");
  });

  it("keeps pagination focus while fetching and returns focus to the selected run", async () => {
    let resolvePage!: (result: { items: TaskRunRecord[]; total: number }) => void;
    getTaskRuns.mockReset();
    getTaskRuns.mockResolvedValueOnce({ items: [run(1)], total: 11 });
    getTaskRuns.mockReturnValueOnce(new Promise((resolve) => { resolvePage = resolve; }));
    const user = userEvent.setup();
    render(<TaskRunHistory taskId={7} token="token" />);
    await screen.findByText("#1");
    const next = screen.getByRole("button", { name: /下一页|Next page/i });
    await user.click(next);
    expect(next).toHaveFocus();
    expect(screen.getByText("#1").closest("button")).toBeDisabled();
    await act(async () => { resolvePage({ items: [run(2)], total: 11 }); });
    const runButton = (await screen.findByText("#2")).closest("button")!;
    expect(next).toHaveFocus();
    await user.click(runButton);
    await user.click(screen.getByRole("button", { name: "back" }));
    await waitFor(() => expect(screen.getByText("#2").closest("button")).toHaveFocus());
  });

  it("clamps a controlled page after a shrinking result and fetches the valid page", async () => {
    getTaskRuns.mockReset();
    getTaskRuns.mockResolvedValueOnce({ items: [], total: 11 });
    getTaskRuns.mockResolvedValueOnce({ items: [run(2)], total: 11 });
    const onPageChange = vi.fn();
    function ControlledHistory() {
      const [page, setPage] = useState(3);
      return <TaskRunHistory taskId={7} token="token" page={page} onPageChange={(next) => { onPageChange(next); setPage(next); }} />;
    }
    render(<ControlledHistory />);
    expect(await screen.findByText("#2")).toBeInTheDocument();
    expect(onPageChange).toHaveBeenCalledWith(2);
    expect(getTaskRuns).toHaveBeenCalledWith("token", 7, expect.objectContaining({ page: 2 }));
  });

  it("ignores a late response from a previous token", async () => {
    let resolveOld!: (result: { items: TaskRunRecord[]; total: number }) => void;
    getTaskRuns.mockReset();
    getTaskRuns.mockReturnValueOnce(new Promise((resolve) => { resolveOld = resolve; }));
    getTaskRuns.mockResolvedValueOnce({ items: [run(2)], total: 1 });
    const view = render(<TaskRunHistory taskId={7} token="old-token" />);
    view.rerender(<TaskRunHistory taskId={7} token="new-token" />);
    expect(await screen.findByText("#2")).toBeInTheDocument();
    await act(async () => { resolveOld({ items: [run(1)], total: 1 }); });
    expect(screen.queryByText("#1")).not.toBeInTheDocument();
  });
});
