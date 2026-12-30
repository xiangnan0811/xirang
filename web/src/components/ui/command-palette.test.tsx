import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { setLanguage } from "@/i18n";
import { runAxe } from "@/test/a11y-helpers";
import { CommandPalette } from "./command-palette";

type Role = "admin" | "operator" | "viewer" | null;

const state = vi.hoisted(() => ({
  auth: { token: "token-a" as string | null, role: "admin" as Role },
  nodes: null as Record<string, unknown> | null,
  tasks: null as Record<string, unknown> | null,
  setOpen: vi.fn(),
}));

vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => state.auth }));
vi.mock("@/context/command-palette-context.hooks", () => ({
  useCommandPalette: () => ({ open: true, setOpen: state.setOpen, toggle: vi.fn(), openerRef: { current: null } }),
}));
vi.mock("@/context/nodes-context.hooks", () => ({ useNodesContextOptional: () => state.nodes }));
vi.mock("@/context/tasks-context.hooks", () => ({ useTasksContextOptional: () => state.tasks }));

const node = (id: number, name: string) => ({ id, name, host: `10.0.0.${id}`, ip: `10.0.0.${id}`, tags: [] });
const task = (id: number, name: string, nodeName: string, status = "success") => ({
  id, name, policyName: name, nodeName, nodeId: 1, status, progress: 0, startedAt: "-", speedMbps: 0, enabled: true,
});

const refreshNodes = vi.fn();
const refreshTasks = vi.fn();

function LocationProbe() {
  const location = useLocation();
  return <output data-testid="location">{`${location.pathname}${location.search}|${JSON.stringify(location.state)}`}</output>;
}

function paletteTree(entry: string) {
  return (
    <MemoryRouter initialEntries={[entry]}>
      <CommandPalette />
      <LocationProbe />
    </MemoryRouter>
  );
}

async function openAndType(query: string, entry = "/app/overview") {
  const user = userEvent.setup();
  const view = render(paletteTree(entry));
  await user.type(screen.getByRole("combobox"), query);
  return { user, view };
}

describe("CommandPalette", () => {
  beforeEach(async () => {
    Element.prototype.scrollIntoView = vi.fn();
    await setLanguage("zh");
    state.auth = { token: "token-a", role: "admin" };
    refreshNodes.mockReset().mockResolvedValue(undefined);
    refreshTasks.mockReset().mockResolvedValue(undefined);
    state.setOpen.mockReset();
    state.nodes = { nodes: [], nodesLoaded: true, nodesLoading: false, nodesError: null, refreshNodes };
    state.tasks = {
      tasks: [], tasksLoaded: true, tasksLoading: false, tasksError: null, tasksInventoryComplete: true, refreshTasks,
    };
  });

  afterEach(async () => {
    cleanup();
    await setLanguage("zh");
  });

  it("lists only the pages a role can open before anything is typed", () => {
    const admin = render(paletteTree("/app/overview"));
    expect(screen.getByRole("option", { name: "应用凭据" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "备份文件" })).toBeInTheDocument();
    admin.unmount();

    state.auth = { token: "token-a", role: "viewer" };
    render(paletteTree("/app/overview"));
    expect(screen.getByRole("option", { name: "备份概览" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "备份文件" })).not.toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "应用凭据" })).not.toBeInTheDocument();
    expect(screen.queryByText(/由管理员管理/)).not.toBeInTheDocument();
  });

  it.each([
    ["通知", "告警中心", "/app/notifications|null"],
    ["notification", "通知渠道", "/app/settings?tab=channels|null"],
    ["静默", "静默规则", "/app/settings?tab=silences|null"],
    ["恢复", "恢复", "/app/backups/recovery|null"],
    ["投递", "近 24 小时投递失败的通知", "/app/notifications?delivery=failed&hours=24|null"],
    ["新建", "新建备份任务", '/app/tasks|{"openCreateTask":true}'],
  ])("finds %s and opens %s", async (query, label, destination) => {
    const { user } = await openAndType(query);
    await user.click(screen.getByRole("option", { name: label }));
    expect(screen.getByTestId("location")).toHaveTextContent(destination);
    expect(state.setOpen).toHaveBeenCalledWith(false);
  });

  it("finds nodes past the fifth and tasks by their node name, before limiting the list", async () => {
    state.nodes = { ...state.nodes, nodes: [...Array.from({ length: 8 }, (_, index) => node(index + 1, `北京-${index + 1}`)), node(9, "广州-边缘")] };
    state.tasks = { ...state.tasks, tasks: [...Array.from({ length: 8 }, (_, index) => task(index + 1, `日志-${index + 1}`, "北京-1")), task(42, "照片", "广州-边缘")] };
    const { user } = await openAndType("广州");

    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["广州-边缘10.0.0.9", "照片广州-边缘"]);
    await user.click(screen.getByRole("option", { name: /照片/ }));
    expect(screen.getByTestId("location")).toHaveTextContent("/app/tasks?taskIds=42|null");

    await user.clear(screen.getByRole("combobox"));
    await user.type(screen.getByRole("combobox"), "北京-");
    expect(screen.getByText("节点和任务各显示前 5 条，继续输入可缩小范围。")).toBeInTheDocument();
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("location")).toHaveTextContent("/app/nodes/1|null");
  });

  it("counts current failures only from a complete list and links exactly those tasks", async () => {
    const tasks = [task(1, "正常", "北京"), task(2, "照片", "北京", "failed"), task(3, "数据库", "北京", "failed")];
    state.tasks = { ...state.tasks, tasks };
    const complete = await openAndType("失败");
    await complete.user.click(screen.getByRole("option", { name: "当前失败任务（2）" }));
    expect(screen.getByTestId("location")).toHaveTextContent("/app/tasks?taskIds=3,2|null");
    complete.view.unmount();

    state.tasks = { ...state.tasks, tasksInventoryComplete: false };
    const partial = await openAndType("失败");
    expect(screen.queryByText(/当前失败任务/)).not.toBeInTheDocument();
    await partial.user.click(screen.getByRole("option", { name: /打开任务列表/ }));
    expect(screen.getByTestId("location")).toHaveTextContent("/app/tasks|null");
  });

  it.each(["admin", "operator"] as const)("leads %s to Docker volumes through the node list", async (role) => {
    state.auth = { token: "token-a", role };
    state.nodes = { ...state.nodes, nodes: [node(1, "北京"), node(2, "广州")] };
    const { user } = await openAndType("Docker");
    await user.click(screen.getByRole("option", { name: /节点中的 Docker 数据卷/ }));
    expect(screen.getByTestId("location")).toHaveTextContent("/app/nodes|null");

    await user.clear(screen.getByRole("combobox"));
    await user.type(screen.getByRole("combobox"), "容器 广州");
    await user.click(screen.getByRole("option", { name: /广州 的 Docker 数据卷/ }));
    expect(screen.getByTestId("location")).toHaveTextContent("/app/nodes?volumeNodeId=2|null");
  });

  it("names restricted pages below the results without making them selectable", async () => {
    state.auth = { token: "token-a", role: "viewer" };
    const { user } = await openAndType("通知");
    expect(screen.getByText("通知渠道、静默规则、升级策略由管理员管理。")).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "通知渠道" })).not.toBeInTheDocument();
    expect(screen.getByRole("option", { name: "告警中心" })).toBeInTheDocument();

    await user.clear(screen.getByRole("combobox"));
    await user.type(screen.getByRole("combobox"), "docker");
    expect(screen.queryAllByRole("option")).toHaveLength(0);
    expect(screen.getByText("应用凭据由管理员管理。")).toBeInTheDocument();
    expect(screen.getByText("节点中的 Docker 数据卷需要操作员或管理员权限。")).toBeInTheDocument();
    expect(screen.queryByText(/没有找到/)).not.toBeInTheDocument();
  });

  it("says nothing about restricted pages while the role is unconfirmed", async () => {
    state.auth = { token: "token-a", role: null };
    await openAndType("凭据");
    expect(screen.queryByText(/由管理员管理|需要操作员/)).not.toBeInTheDocument();
  });

  it("keeps the folder and version when backup files are chosen from backup files", async () => {
    const entry = "/app/backups/data?view=search&nodeId=7";
    const { user } = await openAndType("备份文件", entry);
    await user.click(screen.getByRole("option", { name: "备份文件" }));
    expect(screen.getByTestId("location")).toHaveTextContent(`${entry}|null`);
  });

  it("reads missing lists once and separates reading, failure and no match", async () => {
    state.nodes = { ...state.nodes, nodesLoaded: false };
    state.tasks = { ...state.tasks, tasksLoaded: false };
    const { user, view } = await openAndType("广州");
    expect(refreshNodes).toHaveBeenCalledTimes(1);
    expect(refreshTasks).toHaveBeenCalledTimes(1);
    expect(screen.getByText("正在读取节点和任务…")).toBeInTheDocument();
    expect(screen.queryByText(/没有找到/)).not.toBeInTheDocument();

    state.nodes = { ...state.nodes, nodesError: "boom" };
    state.tasks = { ...state.tasks, tasksLoaded: true };
    view.rerender(paletteTree("/app/overview"));
    expect(screen.getByRole("alert")).toHaveTextContent("节点未能读取");
    expect(screen.queryByText(/没有找到/)).not.toBeInTheDocument();
    screen.getByRole("button", { name: "重试" }).focus();
    await user.keyboard("{Enter}");
    expect(refreshNodes).toHaveBeenCalledTimes(2);
    expect(state.setOpen).not.toHaveBeenCalled();

    state.nodes = { ...state.nodes, nodesError: null, nodesLoaded: true };
    view.rerender(paletteTree("/app/overview"));
    expect(screen.getByText("没有找到“广州”。可搜索页面、节点和任务。")).toBeInTheDocument();
    expect(refreshNodes).toHaveBeenCalledTimes(2);
  });

  it("does not read lists again when pages already loaded them", async () => {
    await openAndType("广州");
    expect(refreshNodes).not.toHaveBeenCalled();
    expect(refreshTasks).not.toHaveBeenCalled();
  });

  it("hides lists of an earlier session until that session's replacement is read", async () => {
    state.nodes = { ...state.nodes, nodes: [node(1, "广州-甲方")] };
    const { view } = await openAndType("广州");
    expect(screen.getByRole("option", { name: /广州-甲方/ })).toBeInTheDocument();

    state.auth = { token: "token-b", role: "viewer" };
    view.rerender(paletteTree("/app/overview"));
    expect(screen.queryByRole("option", { name: /广州-甲方/ })).not.toBeInTheDocument();
    await waitFor(() => expect(refreshNodes).toHaveBeenCalledTimes(1));

    state.nodes = { ...state.nodes, nodes: [node(2, "广州-乙方")] };
    view.rerender(paletteTree("/app/overview"));
    expect(screen.getByRole("option", { name: /广州-乙方/ })).toBeInTheDocument();

    state.auth = { token: null, role: null };
    view.rerender(paletteTree("/app/overview"));
    expect(screen.queryByRole("option", { name: /广州/ })).not.toBeInTheDocument();
    expect(refreshNodes).toHaveBeenCalledTimes(1);
  });

  it("has no axe violations with results, notices and a failed read", async () => {
    state.auth = { token: "token-a", role: "viewer" };
    state.nodes = { ...state.nodes, nodesError: "boom" };
    await openAndType("通知");
    expect(await runAxe(document.body)).toHaveNoViolations();
  });
});
