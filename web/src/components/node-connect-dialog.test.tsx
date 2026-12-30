import "@testing-library/jest-dom/vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import type { NodeConnectionProbeOutcome, NodeRecord } from "@/types/domain";
import { NodeConnectDialog } from "./node-connect-dialog";

const { authRef, createNode, updateNode, testNodeConnection, refreshNodes, refreshSSHKeys, api } = vi.hoisted(() => ({
  authRef: { current: { token: "token-1", role: "admin" } },
  createNode: vi.fn(),
  updateNode: vi.fn(),
  testNodeConnection: vi.fn(),
  refreshNodes: vi.fn(),
  refreshSSHKeys: vi.fn(),
  api: { getNode: vi.fn(), getNodes: vi.fn(), trustNodeHostKey: vi.fn() },
}));

vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => authRef.current }));
vi.mock("@/context/nodes-context.hooks", () => ({
  useNodesContext: () => ({ createNode, updateNode, testNodeConnection, refreshNodes }),
}));
vi.mock("@/context/ssh-keys-context.hooks", () => ({
  useSSHKeysContext: () => ({
    sshKeys: [{ id: "key-1", name: "prod", username: "backup", disabled: false }],
    sshKeysLoading: false, sshKeysError: null, sshKeysLoaded: true, refreshSSHKeys,
  }),
}));
vi.mock("@/lib/api/client", () => ({ apiClient: api }));

const REVISION_A = "0123456789abcdef0123456789abcdef";
const REVISION_B = "fedcba9876543210fedcba9876543210";
const PROBE_TOKEN = "d".repeat(64);

function savedNode(overrides: Partial<NodeRecord> = {}): NodeRecord {
  return {
    id: 7,
    name: "edge-01",
    host: "10.0.0.8",
    address: "10.0.0.8",
    ip: "10.0.0.8",
    port: 22,
    username: "backup",
    authType: "key",
    keyId: "key-1",
    basePath: "/",
    backupDir: "edge-01",
    status: "offline",
    tags: [],
    lastSeenAt: "-",
    lastBackupAt: "-",
    revision: REVISION_A,
    ...overrides,
  };
}

function renderDialog() {
  const onConnected = vi.fn();
  const onCancel = vi.fn();
  render(<NodeConnectDialog open onConnected={onConnected} onCancel={onCancel} />);
  return { onConnected, onCancel };
}

const submit = (user: UserEvent) => user.click(screen.getByRole("button", { name: "保存并测试" }));

async function fillAndSave(user: UserEvent) {
  await user.type(screen.getByLabelText("节点名称"), "edge-01");
  await user.type(screen.getByLabelText("主机地址"), "10.0.0.8");
  await user.type(screen.getByLabelText("SSH 用户名"), "backup");
  await user.selectOptions(screen.getByLabelText("SSH 密钥"), "key-1");
  await submit(user);
}

const passed: NodeConnectionProbeOutcome = { ok: true, message: "ok" };

describe("NodeConnectDialog", () => {
  beforeEach(() => {
    authRef.current = { token: "token-1", role: "admin" };
    for (const mock of [createNode, updateNode, testNodeConnection, api.getNode, api.getNodes, api.trustNodeHostKey]) mock.mockReset();
    refreshNodes.mockReset().mockResolvedValue(undefined);
    refreshSSHKeys.mockReset().mockResolvedValue(undefined);
    createNode.mockResolvedValue({ id: 7, revision: REVISION_A });
    api.getNode.mockResolvedValue(savedNode());
    testNodeConnection.mockResolvedValue(passed);
  });

  it("reports the server once, only after its saved revision passed a test", async () => {
    const user = userEvent.setup();
    const { onConnected } = renderDialog();
    let finish!: (outcome: NodeConnectionProbeOutcome) => void;
    testNodeConnection.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    await fillAndSave(user);
    await waitFor(() => expect(testNodeConnection).toHaveBeenCalledExactlyOnceWith(7, { expectedRevision: REVISION_A }));
    expect(onConnected).not.toHaveBeenCalled();
    await act(async () => finish(passed));
    expect(onConnected).toHaveBeenCalledExactlyOnceWith(7);
  });

  it("fixes the same server after a failed test instead of adding another", async () => {
    const user = userEvent.setup();
    const { onConnected } = renderDialog();
    testNodeConnection.mockResolvedValueOnce({ ok: false, message: "认证失败" });
    await fillAndSave(user);
    expect(await screen.findByText("连接测试未通过：认证失败")).toBeInTheDocument();
    expect(onConnected).not.toHaveBeenCalled();

    updateNode.mockResolvedValue({ id: 7, revision: REVISION_B });
    api.getNode.mockResolvedValue(savedNode({ host: "10.0.0.88", revision: REVISION_B }));
    await user.type(screen.getByLabelText("主机地址"), "8");
    await submit(user);
    await waitFor(() => expect(onConnected).toHaveBeenCalledExactlyOnceWith(7));
    expect(updateNode.mock.calls[0].slice(0, 2)).toEqual([7, expect.objectContaining({ host: "10.0.0.88", expectedRevision: REVISION_A })]);
    expect(testNodeConnection).toHaveBeenLastCalledWith(7, { expectedRevision: REVISION_B });
    expect(createNode).toHaveBeenCalledTimes(1);
  });

  it("only checks for a server whose creation is unconfirmed, and still tests it before reporting it", async () => {
    const user = userEvent.setup();
    const { onConnected } = renderDialog();
    createNode.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    api.getNodes.mockResolvedValue([savedNode({ id: 3, name: "other" }), savedNode()]);
    await fillAndSave(user);
    await user.click(await screen.findByRole("button", { name: "核对服务器列表" }));
    await user.click(await screen.findByRole("button", { name: "继续编辑「edge-01」" }));
    expect(await screen.findByText("请核对已保存的配置，然后测试连接。")).toBeInTheDocument();
    expect(onConnected).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "测试连接" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledExactlyOnceWith(7));
    expect(createNode).toHaveBeenCalledTimes(1);
  });

  it("trusts an unknown host key only by hand, with its probe token, and tests again", async () => {
    const user = userEvent.setup();
    const { onConnected } = renderDialog();
    testNodeConnection.mockResolvedValueOnce({
      ok: false, message: "", errorCode: "ssh_host_key_unknown", probeToken: PROBE_TOKEN,
      hostKey: { algorithm: "ssh-ed25519", fingerprintSha256: "SHA256:host" },
    });
    api.trustNodeHostKey.mockResolvedValue(undefined);
    await fillAndSave(user);
    expect(await screen.findByText("SHA256:host")).toBeInTheDocument();
    expect(api.trustNodeHostKey).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "信任并重试" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledExactlyOnceWith(7));
    expect(api.trustNodeHostKey).toHaveBeenCalledExactlyOnceWith("token-1", 7, "SHA256:host", PROBE_TOKEN);
  });

  it("does not accept a stale result and continues from the settings saved meanwhile", async () => {
    const user = userEvent.setup();
    const { onConnected } = renderDialog();
    testNodeConnection.mockResolvedValueOnce({ ok: false, message: "", stale: "retest" });
    api.getNode.mockResolvedValueOnce(savedNode()).mockResolvedValue(savedNode({ host: "10.0.0.99", revision: REVISION_B }));
    await fillAndSave(user);
    expect(await screen.findByText(/已读取最新配置/)).toBeInTheDocument();
    expect(screen.getByLabelText("主机地址")).toHaveValue("10.0.0.99");
    expect(onConnected).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "测试连接" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledExactlyOnceWith(7));
    expect(testNodeConnection).toHaveBeenLastCalledWith(7, { expectedRevision: REVISION_B });
  });

  it("reads a saved server again rather than offering an empty form", async () => {
    const user = userEvent.setup();
    const { onConnected } = renderDialog();
    api.getNode.mockRejectedValueOnce(new Error("offline"));
    await fillAndSave(user);
    expect(await screen.findByText(/无法读取最新配置/)).toBeInTheDocument();
    expect(screen.queryByLabelText("节点名称")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重新读取服务器" }));
    await waitFor(() => expect(onConnected).toHaveBeenCalledExactlyOnceWith(7));
    expect(createNode).toHaveBeenCalledTimes(1);
  });

  it("drops a pass that arrives under another sign-in", async () => {
    const user = userEvent.setup();
    const { onConnected } = renderDialog();
    let finish!: (outcome: NodeConnectionProbeOutcome) => void;
    testNodeConnection.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    await fillAndSave(user);
    await waitFor(() => expect(testNodeConnection).toHaveBeenCalledTimes(1));
    act(() => { bumpAuthSessionGeneration(); });
    await act(async () => finish(passed));
    expect(onConnected).not.toHaveBeenCalled();
    expect(screen.getByLabelText("节点名称")).toHaveValue("");
  });

  it("keeps a refused create editable and never tests it", async () => {
    const user = userEvent.setup();
    renderDialog();
    createNode.mockRejectedValueOnce(new ApiError(409, "节点名称已存在"));
    await fillAndSave(user);
    expect(await screen.findByText("节点名称已存在")).toBeInTheDocument();
    expect(screen.getByLabelText("节点名称")).toBeEnabled();
    expect(testNodeConnection).not.toHaveBeenCalled();
  });

  it("cancels without reporting a server, and explains the role to non-administrators", () => {
    const { onCancel, onConnected } = renderDialog();
    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConnected).not.toHaveBeenCalled();

    authRef.current = { token: "token-1", role: "operator" };
    render(<NodeConnectDialog open onConnected={vi.fn()} onCancel={vi.fn()} />);
    expect(screen.getByRole("dialog", { name: "需要管理员接入服务器" })).toBeInTheDocument();
  });
});
