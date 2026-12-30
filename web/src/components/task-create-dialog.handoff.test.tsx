import "@testing-library/jest-dom/vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { TaskEditorDialog } from "@/components/task-create-dialog";
import { bumpAuthSessionGeneration } from "@/lib/api/core";
import type { NodeRecord } from "@/types/domain";

const connect = vi.hoisted(() => ({ props: null as null | { onCancel: () => void; onConnected: (id: number) => void } }));

vi.mock("@/components/node-connect-dialog", () => ({
  NodeConnectDialog: (props: { onCancel: () => void; onConnected: (id: number) => void }) => {
    connect.props = props;
    return <div role="dialog" aria-label="connect node" />;
  },
}));
vi.mock("@/lib/api/client", () => ({ apiClient: { getCredentials: vi.fn().mockResolvedValue([]) } }));

function node(id: number): NodeRecord {
  return {
    id, name: `node-${id}`, host: `node-${id}.example.com`, address: "", ip: "", port: 22, username: "root",
    authType: "key", status: "online", tags: [], lastSeenAt: "", lastBackupAt: "",
  };
}

const nodeSelect = () => screen.getByLabelText("数据在哪台节点上");

beforeEach(() => { connect.props = null; });

describe("connecting a node from the task editor", () => {
  const props = { open: true, onOpenChange: vi.fn(), policies: [], onCreate: vi.fn(), canEditComposedSources: true };

  it("keeps the draft and selects exactly the connected node once the list contains it", async () => {
    const user = userEvent.setup();
    let refreshed!: () => void;
    const onRefreshOptions = vi.fn(() => new Promise<void>((resolve) => { refreshed = resolve; }));
    const { rerender } = render(<TaskEditorDialog {...props} nodes={[node(1)]} onRefreshOptions={onRefreshOptions} />);
    await user.type(screen.getByLabelText("任务名称"), "草稿");
    await user.click(screen.getByRole("button", { name: "连接新节点" }));
    act(() => connect.props!.onConnected(7));

    expect(screen.queryByRole("dialog", { name: "connect node" })).toBeNull();
    expect(onRefreshOptions).toHaveBeenCalledTimes(1);
    expect(nodeSelect()).toHaveValue("");
    expect(screen.getByText("正在读取节点 #7…")).toBeInTheDocument();
    expect(screen.getByLabelText("任务名称")).toBeEnabled();

    await act(async () => refreshed());
    expect(nodeSelect()).toHaveValue("");
    expect(screen.getByText(/列表里还看不到节点 #7/)).toBeInTheDocument();

    rerender(<TaskEditorDialog {...props} nodes={[node(1), node(7)]} onRefreshOptions={onRefreshOptions} />);
    expect(nodeSelect()).toHaveValue("7");
    expect(screen.getByLabelText("任务名称")).toHaveValue("草稿");
  });

  it("changes nothing on cancel and returns focus", async () => {
    const user = userEvent.setup();
    render(<TaskEditorDialog {...props} nodes={[node(1), node(2)]} />);
    await user.selectOptions(nodeSelect(), "2");
    await user.click(screen.getByRole("button", { name: "连接新节点" }));
    act(() => connect.props!.onCancel());
    expect(nodeSelect()).toHaveValue("2");
    await waitFor(() => expect(screen.getByRole("button", { name: "连接新节点" })).toHaveFocus());
  });

  it("never overrides a node the user picked while the connected one was still missing", async () => {
    const user = userEvent.setup();
    const { rerender } = render(<TaskEditorDialog {...props} nodes={[node(1)]} />);
    await user.click(screen.getByRole("button", { name: "连接新节点" }));
    act(() => connect.props!.onConnected(7));
    await user.selectOptions(nodeSelect(), "1");
    rerender(<TaskEditorDialog {...props} nodes={[node(1), node(7)]} />);
    expect(nodeSelect()).toHaveValue("1");
  });

  it("closes the connection dialog and drops the pending node when the identity changes", async () => {
    const user = userEvent.setup();
    const { rerender } = render(<TaskEditorDialog {...props} nodes={[node(1)]} />);
    await user.click(screen.getByRole("button", { name: "连接新节点" }));
    const { onConnected } = connect.props!;
    act(() => onConnected(7));
    act(() => { bumpAuthSessionGeneration(); });
    rerender(<TaskEditorDialog {...props} nodes={[node(1), node(7)]} />);
    expect(nodeSelect()).toHaveValue("");
    expect(screen.queryByRole("dialog", { name: "connect node" })).toBeNull();
  });
});

describe("prefilled backup", () => {
  const props = { open: true, onOpenChange: vi.fn(), policies: [], canEditComposedSources: true };

  it("selects the requested node and source without marking the form as edited", async () => {
    const user = userEvent.setup();
    const onOpenChange = vi.fn();
    render(<TaskEditorDialog {...props} onOpenChange={onOpenChange} nodes={[node(1), node(2)]}
      initialBackup={{ nodeId: 2, source: "sqlite", sourcePath: "/srv/app.db" }} />);
    expect(nodeSelect()).toHaveValue("2");
    expect(screen.getByRole("radio", { name: "一个 SQLite 文件" })).toBeChecked();
    expect(screen.getByLabelText("数据库文件")).toHaveValue("/srv/app.db");
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("shows a node it cannot see instead of choosing another, and keeps the path", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn();
    const initialBackup = { nodeId: 9, sourcePath: "/srv/data" };
    const { rerender } = render(<TaskEditorDialog {...props} onCreate={onCreate} nodes={[node(1)]} initialBackup={initialBackup} />);
    expect(nodeSelect()).toHaveValue("");
    expect(screen.getByText(/列表里还看不到节点 #9/)).toBeInTheDocument();
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/srv/data");
    await user.type(screen.getByLabelText("任务名称"), "预填");
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).not.toHaveBeenCalled();

    // An equal object from a parent render must not reset what was typed.
    rerender(<TaskEditorDialog {...props} onCreate={onCreate} nodes={[node(1), node(9)]} initialBackup={{ ...initialBackup }} />);
    expect(nodeSelect()).toHaveValue("9");
    expect(screen.getByLabelText("任务名称")).toHaveValue("预填");
  });

  it("drops the prefill when the identity changes", () => {
    render(<TaskEditorDialog {...props} nodes={[node(2)]} initialBackup={{ nodeId: 2, sourcePath: "/srv/private" }} />);
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/srv/private");
    act(() => { bumpAuthSessionGeneration(); });
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("");
    expect(nodeSelect()).toHaveValue("");
  });

  it("clears a Docker-prefilled path when switching to another node and allows explicit one-click reuse", async () => {
    const user = userEvent.setup();
    render(
      <TaskEditorDialog
        {...props}
        nodes={[node(1), node(2)]}
        initialBackup={{ nodeId: 1, source: "files", sourcePath: "/var/lib/docker/volumes/app/_data", origin: "docker" }}
      />,
    );
    await user.type(screen.getByLabelText("任务名称"), "保留的名称");
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/var/lib/docker/volumes/app/_data");
    expect(screen.queryByText(/已清除原节点的 Docker 数据卷路径/)).not.toBeInTheDocument();

    // Switching nodes clears the old Docker path and keeps other draft fields.
    await user.selectOptions(nodeSelect(), "2");
    expect(screen.getByLabelText("任务名称")).toHaveValue("保留的名称");
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("");
    expect(screen.getByText(/已清除原节点的 Docker 数据卷路径/)).toBeInTheDocument();

    // One-click reuse restores the original path explicitly and dismisses the warning.
    await user.click(screen.getByRole("button", { name: "复用原路径" }));
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/var/lib/docker/volumes/app/_data");
    expect(screen.queryByText(/已清除原节点的 Docker 数据卷路径/)).not.toBeInTheDocument();
  });

  it("clears a Docker-prefilled path after connecting a different node, but not on cancel or same node", async () => {
    const user = userEvent.setup();
    const { rerender } = render(
      <TaskEditorDialog
        {...props}
        nodes={[node(1)]}
        initialBackup={{ nodeId: 1, source: "files", sourcePath: "/var/lib/docker/volumes/db/_data", origin: "docker" }}
      />,
    );

    // Canceling reconnect changes nothing.
    await user.click(screen.getByRole("button", { name: "连接新节点" }));
    act(() => connect.props!.onCancel());
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/var/lib/docker/volumes/db/_data");
    expect(screen.queryByText(/已清除原节点的 Docker 数据卷路径/)).not.toBeInTheDocument();

    // Reconnecting the same node keeps the path without extra steps.
    await user.click(screen.getByRole("button", { name: "连接新节点" }));
    act(() => connect.props!.onConnected(1));
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/var/lib/docker/volumes/db/_data");
    expect(screen.queryByText(/已清除原节点的 Docker 数据卷路径/)).not.toBeInTheDocument();

    // Connecting a different node clears the old path once it appears in the list.
    await user.click(screen.getByRole("button", { name: "连接新节点" }));
    act(() => connect.props!.onConnected(7));
    rerender(
      <TaskEditorDialog
        {...props}
        nodes={[node(1), node(7)]}
        initialBackup={{ nodeId: 1, source: "files", sourcePath: "/var/lib/docker/volumes/db/_data", origin: "docker" }}
      />,
    );
    expect(nodeSelect()).toHaveValue("7");
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("");
    expect(screen.getByText(/已清除原节点的 Docker 数据卷路径/)).toBeInTheDocument();

    // Typing a new path dismisses the warning.
    await user.type(screen.getByLabelText("要备份的目录"), "/srv/new");
    expect(screen.queryByText(/已清除原节点的 Docker 数据卷路径/)).not.toBeInTheDocument();
  });

  it("never clears a manually entered path or a non-Docker prefilled path on node switch", async () => {
    const user = userEvent.setup();
    const { unmount } = render(
      <TaskEditorDialog
        {...props}
        nodes={[node(1), node(2)]}
        initialBackup={{ nodeId: 1, source: "files", sourcePath: "/srv/non-docker" }}
      />,
    );
    await user.selectOptions(nodeSelect(), "2");
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/srv/non-docker");
    expect(screen.queryByText(/已清除原节点的 Docker 数据卷路径/)).not.toBeInTheDocument();
    unmount();

    render(
      <TaskEditorDialog
        {...props}
        nodes={[node(1), node(2)]}
        initialBackup={{ nodeId: 1, source: "files", sourcePath: "/var/lib/docker/volumes/app/_data", origin: "docker" }}
      />,
    );
    await user.clear(screen.getByLabelText("要备份的目录"));
    await user.type(screen.getByLabelText("要备份的目录"), "/custom/path");
    await user.selectOptions(nodeSelect(), "2");
    expect(screen.getByLabelText("要备份的目录")).toHaveValue("/custom/path");
    expect(screen.queryByText(/已清除原节点的 Docker 数据卷路径/)).not.toBeInTheDocument();
  });
});
