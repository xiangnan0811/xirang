import "@testing-library/jest-dom/vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TaskEditorDialog } from "@/components/task-create-dialog";
import zh from "@/i18n/locales/zh";
import { apiClient } from "@/lib/api/client";
import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import type { NodeRecord, TaskRecord } from "@/types/domain";

const text = zh.tasks.createRecovery;
const node: NodeRecord = {
  id: 1, name: "node-1", host: "node-1.example.com", address: "10.0.0.1", ip: "10.0.0.1",
  port: 22, username: "root", authType: "key", keyId: "key-1", basePath: "/", status: "online",
  tags: [], lastSeenAt: "", lastBackupAt: "", connectionLatencyMs: 0, backupDir: "node-1",
};
const match: TaskRecord = {
  id: 42, name: "draft task", policyName: "", nodeId: 1, nodeName: "node-1", status: "pending", progress: 0,
  startedAt: "", executorType: "rsync", speedMbps: 0, enabled: true,
};

afterEach(() => vi.restoreAllMocks());

describe("task creation recovery", () => {
  it("locks an uncertain draft until an authoritative read succeeds and the user continues", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockRejectedValue(new TypeError("network failure"));
    const onRefreshOptions = vi.fn().mockResolvedValue(undefined);
    const inventory = vi.spyOn(apiClient, "getTasks")
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce([match, { ...match, id: 43, nodeId: 2 }]);
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[node]} policies={[]} tasks={[]} authToken="token" onCreate={onCreate} onRefreshOptions={onRefreshOptions} />);

    await user.type(screen.getByLabelText("任务名称"), "draft task");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data");
    await user.click(screen.getByRole("button", { name: "创建任务" }));

    expect(await screen.findByText(text.refreshFailed)).toBeInTheDocument();
    expect(screen.getByLabelText("任务名称")).toHaveValue("draft task");
    expect(screen.getByLabelText("任务名称")).toBeDisabled();
    expect(screen.getByRole("button", { name: "创建任务" })).toBeDisabled();
    expect(onCreate).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: text.refresh }));
    expect(await screen.findByText(text.matches)).toBeInTheDocument();
    expect(screen.getByText(/draft task \(#42, node-1\)/)).toBeInTheDocument();
    expect(screen.queryByText(/#43/)).not.toBeInTheDocument();
    expect(inventory).toHaveBeenCalledTimes(2);
    expect(onCreate).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: text.continue }));
    expect(screen.getByLabelText("任务名称")).toBeEnabled();
    expect(screen.getByLabelText("任务名称")).toHaveFocus();
    expect(screen.getByLabelText("任务名称")).toHaveValue("draft task");
    expect(onCreate).toHaveBeenCalledTimes(1);
  });

  it("describes an empty inventory without inferring creation failed", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockRejectedValue(new ApiError(503, "unavailable"));
    vi.spyOn(apiClient, "getTasks").mockResolvedValue([]);
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[node]} policies={[]} authToken="token" onCreate={onCreate} />);
    await user.type(screen.getByLabelText("任务名称"), "draft task");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(await screen.findByText(text.noMatches)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "创建任务" })).toBeDisabled();
    expect(onCreate).toHaveBeenCalledTimes(1);
  });

  it("keeps a rejected validation draft editable without reconciling", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockRejectedValue(new ApiError(400, "invalid"));
    const inventory = vi.spyOn(apiClient, "getTasks");
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[node]} policies={[]} authToken="token" onCreate={onCreate} />);
    await user.type(screen.getByLabelText("任务名称"), "draft task");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(screen.getByLabelText("任务名称")).toBeEnabled();
    expect(screen.getByLabelText("任务名称")).toHaveValue("draft task");
    expect(inventory).not.toHaveBeenCalled();
  });

  it("keeps the draft while prerequisites are configured and refreshed", async () => {
    const user = userEvent.setup();
    const refresh = vi.fn().mockResolvedValue(undefined);
    const props = { open: true, onOpenChange: vi.fn(), policies: [], onCreate: vi.fn(), onRefreshOptions: refresh };
    const { rerender } = render(<TaskEditorDialog {...props} nodes={[]} />);
    await user.type(screen.getByLabelText("任务名称"), "preserved");
    expect(screen.getByRole("link", { name: text.openNodes })).toHaveAttribute("target", "_blank");
    expect(screen.getByRole("link", { name: text.openPolicies })).toHaveAttribute("target", "_blank");
    await user.click(screen.getByRole("button", { name: text.refresh }));
    expect(refresh).toHaveBeenCalledTimes(1);
    rerender(<TaskEditorDialog {...props} nodes={[node]} />);
    expect(screen.getByLabelText("任务名称")).toHaveValue("preserved");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    expect(screen.getByLabelText("目标节点")).toHaveValue("1");
  });

  it("does not mistake unavailable options for missing configuration", () => {
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[]} policies={[]} optionsUnavailable onRefreshOptions={vi.fn().mockResolvedValue(undefined)} />);
    expect(screen.getByText(text.optionsUnavailable)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: text.openNodes })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "创建任务" })).toBeDisabled();
  });

  it("ignores a late inventory read after the identity changes", async () => {
    const user = userEvent.setup();
    // The project's ES2022 library does not provide Promise.withResolvers.
    let resolveInventory!: (tasks: TaskRecord[]) => void;
    const pending = new Promise<TaskRecord[]>((resolve) => { resolveInventory = resolve; });
    const inventory = vi.spyOn(apiClient, "getTasks").mockReturnValue(pending);
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[node]} policies={[]} authToken="token" onCreate={vi.fn().mockRejectedValue(new TypeError("offline"))} />);
    await user.type(screen.getByLabelText("任务名称"), "draft task");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    await waitFor(() => expect(inventory).toHaveBeenCalledTimes(1));
    const signal = inventory.mock.calls[0][1]?.signal;
    act(() => { bumpAuthSessionGeneration(); });
    expect(signal?.aborted).toBe(true);
    await act(async () => { resolveInventory([match]); await pending; });
    expect(screen.queryByText(text.matches)).not.toBeInTheDocument();
    expect(screen.getByLabelText("任务名称")).toHaveValue("");
  });

  it("drops late creation results and draft when the authentication identity changes", async () => {
    const user = userEvent.setup();
    // The project's ES2022 library does not provide Promise.withResolvers.
    let rejectCreate!: (reason: Error) => void;
    const onCreate = vi.fn(() => new Promise<void>((_resolve, reject) => { rejectCreate = reject; }));
    const inventory = vi.spyOn(apiClient, "getTasks");
    render(<TaskEditorDialog open onOpenChange={vi.fn()} nodes={[node]} policies={[]} authToken="token" onCreate={onCreate} />);
    await user.type(screen.getByLabelText("任务名称"), "private draft");
    await user.selectOptions(screen.getByLabelText("目标节点"), "1");
    await user.type(screen.getByLabelText("Rsync 源路径"), "/data");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    act(() => { bumpAuthSessionGeneration(); });
    act(() => { rejectCreate(new TypeError("network failure")); });
    await waitFor(() => expect(screen.getByLabelText("任务名称")).toHaveValue(""));
    expect(screen.queryByText(text.title)).not.toBeInTheDocument();
    expect(inventory).not.toHaveBeenCalled();
  });
});
