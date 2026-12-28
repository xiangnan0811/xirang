import "@testing-library/jest-dom/vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeRecord, SSHKeyRecord } from "@/types/domain";
import { SSHKeyTestConnectionDialog } from "./ssh-key-test-connection-dialog";

const testConnection = vi.fn();
vi.mock("@/lib/api/ssh-keys-api", () => ({ createSSHKeysApi: () => ({ testConnection }) }));

const key: SSHKeyRecord = {
  id: "key-1", name: "shared", username: "root", keyType: "ed25519",
  fingerprint: "SHA256:test", createdAt: "2026-01-01", lastUsedAt: undefined,
  disabled: false, broadScope: false, allowedPurposes: "", allowedNodeIds: "", allowedNodeTags: "",
};
const nodes: NodeRecord[] = [1, 2].map((id) => ({
  id, name: `node-${id}`, host: `host-${id}`, address: `host-${id}`, ip: `host-${id}`, port: 22,
  username: "root", authType: "key", keyId: "key-1", tags: [], status: "online",
  lastSeenAt: "", lastBackupAt: "",
}));

describe("SSH key batch test recovery", () => {
  beforeEach(() => testConnection.mockReset());

  it("does not invent per-node failures when the first batch request fails", async () => {
    const user = userEvent.setup();
    testConnection.mockRejectedValueOnce(new Error("connection lost"));
    render(<SSHKeyTestConnectionDialog open onOpenChange={vi.fn()} sshKey={key} associatedNodes={nodes} token="token" />);
    await user.click(screen.getByRole("button", { name: "开始测试" }));
    expect(await screen.findByText(/批量测试未能完成；各节点结果未知/)).toBeInTheDocument();
    expect(screen.queryByText("连接失败")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "重新测试" })).toBeInTheDocument();
    expect(testConnection).toHaveBeenCalledTimes(1);
  });

  it("preserves real results after an overall failure and only retests on explicit action", async () => {
    const user = userEvent.setup();
    testConnection.mockResolvedValueOnce([
      { nodeId: "node-1", name: "node-1", host: "host-1", port: 22, success: true, latencyMs: 12 },
      { nodeId: "node-2", name: "node-2", host: "host-2", port: 22, success: false, latencyMs: 0, error: "server evidence" },
    ]).mockRejectedValueOnce(new Error("connection lost"));
    render(<SSHKeyTestConnectionDialog open onOpenChange={vi.fn()} sshKey={key} associatedNodes={nodes} token="token" />);
    await user.click(screen.getByRole("button", { name: "开始测试" }));
    expect(await screen.findByText("server evidence")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重新测试" }));
    expect(await screen.findByText(/批量测试未能完成；各节点结果未知/)).toBeInTheDocument();
    expect(screen.getByText("server evidence")).toBeInTheDocument();
    expect(screen.getByText("12ms")).toBeInTheDocument();
    expect(testConnection).toHaveBeenCalledTimes(2);
  });

  it("reports missing results without labelling the absent node as failed", async () => {
    const user = userEvent.setup();
    testConnection.mockResolvedValueOnce([
      { nodeId: "node-1", name: "node-1", host: "host-1", port: 22, success: true, latencyMs: 12 },
    ]);
    const refresh = vi.fn();
    const view = render(<SSHKeyTestConnectionDialog open onOpenChange={vi.fn()} sshKey={key} associatedNodes={nodes} token="token" onRefresh={refresh} />);
    await user.click(screen.getByRole("button", { name: "开始测试" }));
    expect(await screen.findByText(/有 1 个所选节点未返回结果/)).toBeInTheDocument();
    expect(screen.getByText("node-2 #2")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "刷新节点" }));
    expect(refresh).toHaveBeenCalledOnce();
    expect(testConnection).toHaveBeenCalledOnce();
    const updated = [nodes[0], { ...nodes[1], id: 3, name: "node-3" }];
    view.rerender(<SSHKeyTestConnectionDialog open onOpenChange={vi.fn()} sshKey={key} associatedNodes={updated} token="token" onRefresh={refresh} />);
    expect(screen.getByText("12ms")).toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "node-3" })).not.toBeChecked();
    expect(screen.queryByRole("checkbox", { name: "node-2" })).toBeNull();
    testConnection.mockResolvedValueOnce([]);
    await user.click(screen.getByRole("button", { name: "重新测试" }));
    expect(testConnection).toHaveBeenLastCalledWith("token", "key-1", ["node-1"]);
    expect(within(screen.getByRole("dialog")).queryByText("连接失败")).not.toBeInTheDocument();
  });
});
