import "@testing-library/jest-dom/vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api/core";
import type { TaskRecord, TaskRunRecord } from "@/types/domain";
import { TaskReceipts } from "./tasks-page.receipts";
import type { TaskReceipt } from "@/context/tasks-context.shared";

const api = vi.hoisted(() => ({ getTaskRun: vi.fn(), getTaskRuns: vi.fn() }));
vi.mock("@/lib/api/client", () => ({ apiClient: api }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, options?: Record<string, unknown>) => `${key}${options ? ` ${JSON.stringify(options)}` : ""}`,
  }),
}));

const task: TaskRecord = {
  id: 1, name: "Backup A", policyName: "A", nodeName: "node", nodeId: 1,
  status: "success", progress: 0, startedAt: "-", speedMbps: 0, enabled: true,
};
const otherTask: TaskRecord = { ...task, id: 2, name: "Backup B" };

function run(id: number, taskId: number, status: TaskRunRecord["status"]): TaskRunRecord {
  return { id, taskId, status, triggerType: "manual", verifyStatus: "none", throughputMbps: 0, progress: 0, createdAt: "" };
}

function renderReceipts(rows: TaskReceipt[], props: { token?: string; tasks?: TaskRecord[] } = {}) {
  const handlers = { onDismiss: vi.fn(), onHistory: vi.fn(), onRefresh: vi.fn() };
  const view = render(<TaskReceipts token={props.token ?? "token"} rows={rows} tasks={props.tasks ?? [task, otherTask]} {...handlers} />);
  return { ...view, ...handlers };
}

afterEach(() => {
  vi.resetAllMocks();
  vi.useRealTimers();
});

describe("TaskReceipts", () => {
  it("reads the exact submitted run, polls while active and stops at completion", async () => {
    vi.useFakeTimers();
    api.getTaskRun.mockResolvedValueOnce(run(10, 1, "running")).mockResolvedValueOnce(run(10, 1, "success"));
    renderReceipts([{ taskId: 1, runId: 10 }]);
    await act(async () => {});
    expect(screen.getByText("tasks.runReceipts.status.waiting")).toBeInTheDocument();
    expect(api.getTaskRun).toHaveBeenCalledWith("token", 10, expect.objectContaining({ signal: expect.any(AbortSignal) }));
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(screen.getByText("tasks.runReceipts.status.success")).toBeInTheDocument();
    await act(async () => { await vi.advanceTimersByTimeAsync(10000); });
    expect(api.getTaskRun).toHaveBeenCalledTimes(2);
  });

  it("loads history for an unknown outcome without attributing its latest run to the request", async () => {
    api.getTaskRuns.mockResolvedValue({ items: [run(99, 1, "success")], total: 1, page: 1, pageSize: 1 });
    const handlers = renderReceipts([{ taskId: 1 }]);
    expect(await screen.findByText(/tasks.runReceipts.latestContext/)).toHaveTextContent('"id":99');
    expect(screen.getByText("tasks.runReceipts.status.unknown")).toBeInTheDocument();
    expect(screen.getByText("tasks.runReceipts.unknownGuidance")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "tasks.runReceipts.history" }));
    expect(handlers.onHistory).toHaveBeenCalledWith(task, undefined, expect.any(HTMLElement));
    fireEvent.click(screen.getByRole("button", { name: "tasks.runReceipts.recheck" }));
    await waitFor(() => expect(api.getTaskRuns).toHaveBeenCalledTimes(2));
    expect(handlers.onRefresh).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "tasks.runReceipts.dismiss" }));
    expect(handlers.onDismiss).toHaveBeenCalledTimes(1);
  });

  it("rechecks the same run after a read error and reports unavailable history", async () => {
    api.getTaskRun.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(run(10, 1, "success"));
    api.getTaskRuns.mockRejectedValueOnce(new Error("offline"));
    renderReceipts([{ taskId: 1, runId: 10 }]);
    expect(await screen.findByText("tasks.runReceipts.historyUnavailable")).toBeInTheDocument();
    expect(screen.getByText("tasks.runReceipts.status.submitted")).toBeInTheDocument();
    expect(screen.getByText("tasks.runReceipts.readUnavailable")).toBeInTheDocument();
    expect(screen.queryByText("tasks.runReceipts.unknownGuidance")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "tasks.runReceipts.recheck" }));
    expect(await screen.findByText("tasks.runReceipts.status.success")).toBeInTheDocument();
    expect(screen.queryByText("tasks.runReceipts.readUnavailable")).not.toBeInTheDocument();
    expect(api.getTaskRun).toHaveBeenCalledTimes(2);
    expect(api.getTaskRun.mock.calls[1][1]).toBe(10);
  });

  it("keeps a known admission visible when a poll fails before history finishes", async () => {
    vi.useFakeTimers();
    api.getTaskRun.mockResolvedValueOnce(run(10, 1, "running")).mockRejectedValueOnce(new Error("offline"));
    let resolveHistory!: (value: { items: TaskRunRecord[] }) => void;
    const history = new Promise<{ items: TaskRunRecord[] }>((resolve) => { resolveHistory = resolve; });
    api.getTaskRuns.mockReturnValueOnce(history);
    renderReceipts([{ taskId: 1, runId: 10 }]);
    await act(async () => {});
    expect(screen.getByText("tasks.runReceipts.status.waiting")).toBeInTheDocument();
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(screen.getByText("tasks.runReceipts.status.submitted")).toBeInTheDocument();
    expect(screen.getByText("tasks.runReceipts.readUnavailable")).toBeInTheDocument();
    await act(async () => { resolveHistory({ items: [run(99, 1, "success")] }); });
    expect(screen.getByText(/tasks.runReceipts.latestContext/)).toHaveTextContent('"id":99');
    expect(screen.queryByText("tasks.runReceipts.status.success")).not.toBeInTheDocument();
  });

  it("shows separate failed, skipped, and missing results without replaying writes", async () => {
    api.getTaskRun.mockRejectedValue(new ApiError(404, "missing"));
    renderReceipts([
      { taskId: 1, error: "request rejected" },
      { taskId: 2, skipped: "Already running" },
      { taskId: 3, runId: 30 },
    ]);
    expect(screen.queryByText("request rejected")).not.toBeInTheDocument();
    expect(screen.getByText("tasks.runReceipts.status.refused")).toBeInTheDocument();
    expect(screen.getByText("Already running")).toBeInTheDocument();
    expect(await screen.findByText("tasks.runReceipts.status.missing")).toBeInTheDocument();
    expect(screen.getByText("tasks.runReceipts.missingGuidance")).toBeInTheDocument();
    expect(api.getTaskRun).toHaveBeenCalledTimes(1);
    expect(api.getTaskRuns).not.toHaveBeenCalled();
  });

  it("opens the matched run in place while preserving the other task's refusal", async () => {
    const submitted = run(10, 1, "success");
    api.getTaskRun.mockResolvedValue(submitted);
    const handlers = renderReceipts([{taskId: 1, runId: 10}, {taskId: 2, error: "该任务正在执行中，请勿重复触发"}]);
    fireEvent.click(await screen.findByRole("button", { name: "tasks.storageReview.logs" }));
    expect(handlers.onHistory).toHaveBeenCalledWith(task, submitted, expect.any(HTMLElement));
    expect(screen.getByText("tasks.runReceipts.status.refused")).toBeVisible();
    expect(screen.getByText(/任务已有执行/)).toBeVisible();
  });

  it("does not accept a run belonging to another task and reads history instead", async () => {
    api.getTaskRun.mockResolvedValue(run(10, 2, "success"));
    api.getTaskRuns.mockResolvedValue({ items: [run(11, 1, "failed")] });
    renderReceipts([{ taskId: 1, runId: 10 }]);
    expect(await screen.findByText(/tasks.runReceipts.latestContext/)).toHaveTextContent('"id":11');
    expect(screen.getByText("tasks.runReceipts.status.submitted")).toBeInTheDocument();
    expect(screen.getByText("tasks.runReceipts.readUnavailable")).toBeInTheDocument();
    expect(screen.queryByText("tasks.runReceipts.status.success")).not.toBeInTheDocument();
  });

  it("ignores late reads after the receipt identity changes and aborts on unmount", async () => {
    let resolveOld!: (value: TaskRunRecord) => void;
    api.getTaskRun.mockImplementationOnce(() => new Promise<TaskRunRecord>((resolve) => { resolveOld = resolve; }))
      .mockResolvedValueOnce(run(20, 2, "failed"));
    const handlers = { onDismiss: vi.fn(), onHistory: vi.fn(), onRefresh: vi.fn() };
    const view = render(<TaskReceipts token="old" rows={[{ taskId: 1, runId: 10 }]} tasks={[task, otherTask]} {...handlers} />);
    const oldSignal = api.getTaskRun.mock.calls[0][2].signal as AbortSignal;
    view.rerender(<TaskReceipts token="new" rows={[{ taskId: 2, runId: 20 }]} tasks={[task, otherTask]} {...handlers} />);
    expect(oldSignal.aborted).toBe(true);
    expect(await screen.findByText("tasks.runReceipts.status.failed")).toBeInTheDocument();
    await act(async () => { resolveOld(run(10, 1, "success")); });
    expect(screen.queryByText("tasks.runReceipts.status.success")).not.toBeInTheDocument();
    expect(within(screen.getByRole("listitem")).getByText("Backup B")).toBeInTheDocument();
    const newSignal = api.getTaskRun.mock.calls[1][2].signal as AbortSignal;
    view.unmount();
    expect(newSignal.aborted).toBe(true);
  });
});
