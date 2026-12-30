import "@testing-library/jest-dom/vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { bumpAuthSessionGeneration } from "@/lib/api/core";
import { consumeNodeBackupIntent } from "@/lib/node-backup-intent";
import type { NodeRecord, TaskRecord } from "@/types/domain";
import { SetupWizard } from "./setup-wizard";

const { authRef, nodesRef, tasksRef, getOnboarded, completeOnboarding } = vi.hoisted(() => ({
  authRef: { current: { token: "token-1", role: "admin" } },
  nodesRef: { current: {} as Record<string, unknown> },
  tasksRef: { current: {} as Record<string, unknown> },
  getOnboarded: vi.fn(),
  completeOnboarding: vi.fn(),
}));

vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => authRef.current }));
vi.mock("@/context/nodes-context.hooks", () => ({ useNodesContext: () => nodesRef.current }));
vi.mock("@/context/tasks-context.hooks", () => ({ useTasksContext: () => tasksRef.current }));
vi.mock("@/lib/api/client", () => ({ apiClient: { getOnboarded, completeOnboarding } }));
vi.mock("@/components/node-connect-dialog", () => ({
  NodeConnectDialog: ({ open, onConnected }: { open: boolean; onConnected: (nodeId: number) => void }) => open ? (
    <div role="dialog" aria-label="connect">
      <input aria-label="draft host" />
      <button type="button" onClick={() => onConnected(9)}>connected</button>
    </div>
  ) : null,
}));
vi.mock("@/components/docker-volumes-panel", () => ({
  DockerVolumesPanel: ({ nodeId, onSelectPath }: { nodeId: number; onSelectPath: (path: string) => void }) => (
    <button type="button" onClick={() => onSelectPath("/var/lib/docker/volumes/app/_data")}>volume of {nodeId}</button>
  ),
}));

function node(id: number, overrides: Partial<NodeRecord> = {}): NodeRecord {
  return {
    id,
    name: `server-${id}`,
    host: `10.0.0.${id}`,
    address: `10.0.0.${id}`,
    ip: `10.0.0.${id}`,
    port: 22,
    username: "backup",
    authType: "key",
    status: "online",
    tags: [],
    lastSeenAt: "2026-05-20 08:00:00",
    lastBackupAt: "-",
    connectionTest: { status: "online", current: true },
    ...overrides,
  };
}

function task(id: number, nodeId: number, overrides: Partial<TaskRecord> = {}): TaskRecord {
  return {
    id,
    name: `task-${id}`,
    policyName: "",
    nodeName: `server-${nodeId}`,
    nodeId,
    status: "pending",
    progress: 0,
    startedAt: "",
    speedMbps: 0,
    enabled: true,
    executorType: "rsync",
    ...overrides,
  };
}

function setInventory(nodes: NodeRecord[], tasks: TaskRecord[], overrides: { nodes?: object; tasks?: object } = {}) {
  nodesRef.current = {
    ...nodesRef.current, nodes, nodesLoaded: true, nodesLoading: false, nodesError: null, ...overrides.nodes,
  };
  tasksRef.current = {
    ...tasksRef.current, tasks, tasksLoaded: true, tasksLoading: false, tasksError: null, tasksInventoryComplete: true, ...overrides.tasks,
  };
}

function CurrentLocation() {
  const { pathname, state } = useLocation();
  return <output data-testid="location">{JSON.stringify({ pathname, state })}</output>;
}

const surface = () => <MemoryRouter initialEntries={["/app/overview"]}><SetupWizard /><CurrentLocation /></MemoryRouter>;
const currentLocation = () => JSON.parse(screen.getByTestId("location").textContent ?? "{}");
const card = () => screen.findByRole("heading", { name: "开始第一份备份" });
const serverSelect = () => screen.getByLabelText("所在服务器");
const row = (name: string) => within(screen.getByText(name, { selector: "li p" }).closest("li") as HTMLElement);

async function openCard(user: UserEvent) {
  await user.click(await screen.findByRole("button", { name: "打开备份设置" }));
}

describe("SetupWizard", () => {
  beforeEach(() => {
    // "Later" is remembered per sign-in.
    bumpAuthSessionGeneration();
    authRef.current = { token: "token-1", role: "admin" };
    nodesRef.current = { refreshNodes: vi.fn().mockResolvedValue(undefined) };
    tasksRef.current = { refreshTasks: vi.fn().mockResolvedValue(undefined) };
    getOnboarded.mockReset().mockResolvedValue(false);
    completeOnboarding.mockReset().mockResolvedValue(undefined);
    setInventory([node(1), node(2)], []);
  });

  it("carries the chosen kind and server into one backup task, and asks for a server when there are several", async () => {
    const user = userEvent.setup();
    render(surface());
    await card();
    await user.click(screen.getByRole("radio", { name: /^数据库/ }));
    expect(serverSelect()).toHaveValue("");
    await user.click(screen.getByRole("button", { name: "填写备份任务" }));
    expect(serverSelect()).toHaveFocus();
    expect(serverSelect()).toHaveAccessibleDescription("请选择要备份的服务器。");
    expect(currentLocation().pathname).toBe("/app/overview");

    await user.selectOptions(serverSelect(), "2");
    await user.click(screen.getByRole("button", { name: "填写备份任务" }));
    const { pathname, state } = currentLocation();
    expect(pathname).toBe("/app/tasks");
    expect(consumeNodeBackupIntent(state.nodeBackupIntent)).toEqual({ nodeId: 2, source: "postgres" });
  });

  it("never replaces a chosen server that left the list with another one", async () => {
    const user = userEvent.setup();
    const view = render(surface());
    await card();
    await user.click(screen.getByRole("radio", { name: /^文件/ }));
    await user.selectOptions(serverSelect(), "2");

    setInventory([node(1)], []);
    view.rerender(surface());
    expect(serverSelect()).toHaveValue("");
    expect(serverSelect()).toBeInvalid();
    expect(serverSelect()).toHaveAccessibleDescription("之前选择的服务器已不在列表中，请重新选择。");
    await user.click(screen.getByRole("button", { name: "填写备份任务" }));
    expect(currentLocation().pathname).toBe("/app/overview");
  });

  it("shows what the latest connection test proves about the chosen server", async () => {
    const user = userEvent.setup();
    setInventory([node(1), node(2, { connectionTest: { status: "online", current: false } })], []);
    render(surface());
    await card();
    await user.click(screen.getByRole("radio", { name: /^文件/ }));
    await user.selectOptions(serverSelect(), "1");
    expect(serverSelect()).toHaveAccessibleDescription(/最近连接测试通过（2026-05-20 08:00:00）/);
    await user.selectOptions(serverSelect(), "2");
    expect(serverSelect()).toHaveAccessibleDescription(/结果已过时/);
    expect(screen.getByRole("link", { name: "查看并测试连接" })).toHaveAttribute("href", "/app/nodes?nodeId=2");
  });

  it.each([
    [
      "a server has a verified backup record",
      false,
      [node(1, { lastBackupAt: "2026-05-20 09:00:00", lastBackupInstant: { epochSeconds: 1779267600, nanoseconds: 0 } }), node(2)],
      [task(5, 1, { lastFinishedStatus: "success", lastFinishedAt: "2026-05-20 09:00:00" })],
    ],
    ["the user chose not to see it", true, [node(1), node(2)], []],
  ])("stays one line that opens by hand once %s", async (_name, onboarded, nodes, tasks) => {
    const user = userEvent.setup();
    getOnboarded.mockResolvedValue(onboarded);
    setInventory(nodes, tasks);
    render(surface());
    await waitFor(() => expect(getOnboarded).toHaveBeenCalled());
    await openCard(user);
    expect(screen.getByRole("heading", { name: "备份设置" })).toBeInTheDocument();
    expect(row("server-2").getByText("还没有备份任务。")).toBeInTheDocument();

    await user.click(row("server-2").getByRole("button", { name: "为 server-2 设置备份" }));
    expect(serverSelect()).toHaveValue("2");
    await user.click(screen.getByRole("button", { name: "收起" }));
    expect(screen.getByRole("button", { name: "打开备份设置" })).toBeInTheDocument();
  });

  it("stays expanded and counts zero verified servers when a task succeeded without a verified node record", async () => {
    setInventory(
      [node(1)],
      [task(5, 1, { lastFinishedStatus: "success", lastFinishedAt: "2026-05-20 09:00:00" })],
    );
    render(surface());
    await card();
    expect(screen.getByText("1 台服务器中，0 台有已验证的备份记录。任务结果见下方。")).toBeInTheDocument();
    expect(row("server-1").getByText("备份任务「task-5」最近一次运行成功（2026-05-20 09:00:00）。")).toBeInTheDocument();
  });

  it("counts verified node records separately from a different task result and omits the list hint while folded", async () => {
    const user = userEvent.setup();
    setInventory(
      [
        node(1, { lastBackupAt: "2026-05-20 08:00:00", lastBackupInstant: { epochSeconds: 1779264000, nanoseconds: 0 } }),
        node(2, { lastBackupAt: "2026-05-19 08:00:00", lastBackupInstant: { epochSeconds: 1779177600, nanoseconds: 0 } }),
      ],
      [task(5, 1, { lastFinishedStatus: "failed", lastFinishedAt: "2026-05-20 10:00:00", lastFinishedRunId: 88 })],
    );
    render(surface());
    expect(await screen.findByText("2 台服务器中，2 台有已验证的备份记录。")).toBeInTheDocument();
    expect(screen.queryByText(/任务结果见下方/)).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "开始第一份备份" })).not.toBeInTheDocument();

    await openCard(user);
    expect(screen.getByText("2 台服务器中，2 台有已验证的备份记录。任务结果见下方。")).toBeInTheDocument();
    expect(row("server-1").getByText("备份任务「task-5」最近一次运行失败（2026-05-20 10:00:00）。")).toBeInTheDocument();
    expect(row("server-1").getByRole("link", { name: "查看 server-1 的运行日志" })).toHaveAttribute("href", "/app/logs?task=5&run=88");
    expect(row("server-2").getByText("没有看到备份任务，最近一次已验证备份：2026-05-19 08:00:00。")).toBeInTheDocument();
  });

  it("reports each server's own result and how its task runs, ignoring command tasks", async () => {
    setInventory(
      [node(1), node(2), node(3), node(4), node(5)],
      [
        task(1, 1, { lastFinishedStatus: "failed", lastFinishedAt: "2026-05-20 09:00:00", lastFinishedRunId: 71, cronSpec: "0 1 * * *" }),
        task(2, 2, { enabled: false, cronSpec: "0 1 * * *" }),
        task(3, 3),
        task(4, 4, { executorType: "command", lastFinishedStatus: "success" }),
        task(5, 5, { hasActiveRun: true, cronSpec: "0 1 * * *" }),
      ],
    );
    render(surface());
    await card();
    expect(row("server-1").getByText(/最近一次运行失败/)).toBeInTheDocument();
    expect(row("server-1").getByRole("link", { name: "查看 server-1 的运行日志" })).toHaveAttribute("href", "/app/logs?task=1&run=71");
    expect(row("server-2").getByText(/还没有运行过/)).toBeInTheDocument();
    expect(row("server-2").getByText(/任务已暂停/)).toBeInTheDocument();
    expect(row("server-3").getByText(/只能手动运行/)).toBeInTheDocument();
    expect(row("server-4").getByText("还没有备份任务。")).toBeInTheDocument();
    expect(row("server-5").getByText(/正在运行/)).toBeInTheDocument();
  });

  it.each([
    ["an incomplete task list", { tasksInventoryComplete: false }, "任务列表没有完整读取，只能说明已读取的任务。"],
    ["a failed refresh", { tasksError: "network" }, "刷新失败，以上是之前读取的信息，可能已过时。"],
  ])("claims neither missing tasks nor missing runs from %s", async (_name, overrides, notice) => {
    const user = userEvent.setup();
    setInventory([node(1), node(2)], [task(1, 1)], { tasks: overrides });
    render(surface());
    await user.click(await screen.findByRole("button", { name: "继续设置" }));
    expect(screen.getByText(notice)).toBeInTheDocument();
    expect(row("server-1").getByText(/已读取的信息中没有运行结果/)).toBeInTheDocument();
    expect(row("server-2").getByText(/暂时不能确定/)).toBeInTheDocument();
    expect(screen.queryByText(/还没有备份任务|还没有运行过/)).not.toBeInTheDocument();
  });

  it("does not call unread servers missing and retries only the failed read", async () => {
    const user = userEvent.setup();
    setInventory([], [], { nodes: { nodesLoaded: false, nodesError: "network" } });
    render(surface());
    expect(await screen.findByText("任务已读取，但无法读取服务器列表。")).toBeInTheDocument();
    expect(screen.queryByText(/还没有接入服务器/)).not.toBeInTheDocument();
    const refreshNodes = nodesRef.current.refreshNodes as ReturnType<typeof vi.fn>;
    refreshNodes.mockClear();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(refreshNodes).toHaveBeenCalledTimes(1);
    expect(tasksRef.current.refreshTasks).not.toHaveBeenCalled();
  });

  it("keeps the open connect form through background refreshes, then continues with the connected server", async () => {
    const user = userEvent.setup();
    setInventory([], []);
    const view = render(surface());
    await card();
    await user.click(screen.getByRole("radio", { name: /^容器数据卷/ }));
    await user.click(screen.getByRole("button", { name: "接入服务器" }));
    await user.type(screen.getByLabelText("draft host"), "10.0.0.9");

    setInventory([node(1)], [task(5, 1, { lastFinishedStatus: "success" })]);
    view.rerender(surface());
    setInventory([node(1)], [], { nodes: { nodesError: "network" }, tasks: { tasksError: "network", tasksInventoryComplete: false } });
    view.rerender(surface());
    expect(screen.getByLabelText("draft host")).toHaveValue("10.0.0.9");

    await user.click(screen.getByRole("button", { name: "connected" }));
    await user.click(await screen.findByRole("button", { name: "volume of 9" }));
    expect(consumeNodeBackupIntent(currentLocation().state.nodeBackupIntent)).toEqual({
      nodeId: 9, sourcePath: "/var/lib/docker/volumes/app/_data", source: "files", origin: "docker",
    });
  });

  it("stores only the explicit choice; Later folds it without a request", async () => {
    const user = userEvent.setup();
    const view = render(surface());
    await card();
    await user.click(screen.getByRole("button", { name: "稍后" }));
    expect(screen.queryByRole("heading", { name: "开始第一份备份" })).not.toBeInTheDocument();
    view.unmount();
    render(surface());
    await user.click(await screen.findByRole("button", { name: "继续设置" }));
    expect(completeOnboarding).not.toHaveBeenCalled();

    completeOnboarding.mockRejectedValueOnce(new Error("offline"));
    await user.click(await screen.findByRole("button", { name: "不再自动展开" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("未能保存，请重试。");
    await user.click(screen.getByRole("button", { name: "不再自动展开" }));
    expect(await screen.findByRole("button", { name: "打开备份设置" })).toBeInTheDocument();
    expect(completeOnboarding).toHaveBeenCalledTimes(2);
    expect(completeOnboarding).toHaveBeenLastCalledWith("token-1");
  });

  it("stays usable when the display preference cannot be read", async () => {
    const user = userEvent.setup();
    getOnboarded.mockRejectedValueOnce(new Error("offline"));
    render(surface());
    expect(await screen.findByText("无法读取是否自动展开的设置。")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "不再自动展开" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重新读取设置" }));
    await card();
  });

  it("limits operators and viewers to what they may do", async () => {
    authRef.current = { token: "token-1", role: "operator" };
    const operator = render(surface());
    await card();
    expect(screen.getByRole("radio", { name: /^数据库/ })).toBeDisabled();
    await userEvent.setup().click(screen.getByRole("radio", { name: /^文件/ }));
    expect(screen.queryByRole("option", { name: "接入新服务器" })).not.toBeInTheDocument();
    operator.unmount();

    setInventory([], []);
    const unassigned = render(surface());
    expect(await screen.findByText(/请管理员接入服务器并分配给你/)).toBeInTheDocument();
    expect(screen.queryByRole("radio")).not.toBeInTheDocument();
    unassigned.unmount();

    authRef.current = { token: "token-1", role: "viewer" };
    setInventory([node(1)], []);
    render(surface());
    await card();
    expect(screen.queryByRole("radio")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /设置备份/ })).not.toBeInTheDocument();
  });

  it("drops an earlier identity's late preference", async () => {
    let finish!: (value: boolean) => void;
    getOnboarded.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; })).mockResolvedValueOnce(true);
    render(surface());
    await act(async () => { bumpAuthSessionGeneration(); });
    await act(async () => finish(false));
    expect(screen.queryByRole("heading", { name: "开始第一份备份" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "打开备份设置" })).toBeInTheDocument();
  });
});
