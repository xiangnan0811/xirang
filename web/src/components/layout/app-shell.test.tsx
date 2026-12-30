import "@testing-library/jest-dom/vitest";
import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Outlet, Route, Routes, Link } from "react-router-dom";
import * as React from "react";
import i18n from "@/i18n";
import { useNodesContextOptional } from "@/context/nodes-context.hooks";
import { useTasksContextOptional } from "@/context/tasks-context.hooks";
import { apiClient } from "@/lib/api/client";
import { AppShell } from "./app-shell";
import { appLayoutKey } from "./app-layout-key";

const mockConsoleData = {
  globalSearch: "",
  setGlobalSearch: vi.fn(),
  refresh: vi.fn(),
  retryReads: vi.fn(),
  readErrors: {} as { failedAlerts?: string },
  loading: false,
  nodes: [] as Array<{ name: string }>,
  overview: {
    activePolicies: 0,
  },
  warning: null as string | null,
};

const { logoutMock, authState } = vi.hoisted(() => ({
  logoutMock: vi.fn(),
  authState: {
    username: "alice" as string | null,
    role: "admin" as "admin" | "operator" | "viewer" | null,
    token: "token-1" as string | null,
    totpEnabled: false,
    authTransitioning: false,
  },
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({
    ...authState,
    logout: logoutMock,
    setTotpEnabled: vi.fn(),
  }),
}));

vi.mock("@/hooks/use-console-data", () => ({
  useConsoleData: () => mockConsoleData,
}));

vi.mock("@/hooks/use-persistent-state", () => ({
  usePersistentState: <T,>(_: string, initialValue: T) => React.useState(initialValue),
}));

vi.mock("@/components/theme-toggle", () => ({
  ThemeToggle: () => <div data-testid="theme-toggle" />,
}));

vi.mock("@/components/display-preferences-toggle", () => ({
  DisplayPreferencesToggle: () => <div data-testid="display-toggle" />,
}));

vi.mock("@/components/scroll-to-top", () => ({
  ScrollToTop: () => null,
}));

vi.mock("@/components/error-boundary", () => ({
  ErrorBoundary: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("@/components/layout/mobile-navigation", () => ({
  MobileNavigation: ({ onLogout }: { onLogout: () => void }) => (
    <button type="button" onClick={() => void onLogout()}>测试退出</button>
  ),
}));

vi.mock("@/components/ui/command-palette", () => ({
  CommandPalette: function PaletteProbe() {
    const nodes = useNodesContextOptional()?.nodes.map((node) => node.name) ?? ["no node data"];
    const tasks = useTasksContextOptional() ? "task data" : "no task data";
    return <output aria-label="palette data">{[...nodes, tasks].join(", ")}</output>;
  },
}));

function renderShell() {
  return render(
    <MemoryRouter
      initialEntries={["/app/overview"]}

>
      <Routes>
        <Route path="/login" element={<div>登录页</div>} />
        <Route path="/app" element={<AppShell />}>
          <Route path="overview" element={<div>概览内容</div>} />
        </Route>
      </Routes>
    </MemoryRouter>
  );
}

describe("AppShell", () => {
  it("gives search the node and task data that pages use", async () => {
    mockConsoleData.nodes = [{ name: "广州备份机" }];
    try {
      renderShell();
      expect(screen.queryByLabelText("palette data")).not.toBeInTheDocument();
      await userEvent.click(screen.getByRole("button", { name: "打开搜索" }));
      expect(await screen.findByLabelText("palette data")).toHaveTextContent("广州备份机, task data");
    } finally {
      mockConsoleData.nodes = [];
    }
  });

  it("offers a scoped read retry alongside usable page content", async () => {
    mockConsoleData.readErrors = { failedAlerts: "readDenied" };
    renderShell();
    expect(screen.getByRole("status")).toHaveTextContent("无权读取告警数据");
    expect(screen.getByText("概览内容")).toBeVisible();
    await userEvent.click(screen.getByRole("button", { name: "重试失败的读取" }));
    expect(mockConsoleData.retryReads).toHaveBeenCalledOnce();
    expect(mockConsoleData.refresh).not.toHaveBeenCalled();
    mockConsoleData.readErrors = {};
  });

  it("存在 warning 时保持头部和侧边栏高度稳定", () => {
    mockConsoleData.warning = "节点同步接口超时";

    renderShell();

    const status = screen.getByRole("status");
    expect(status).toHaveTextContent("节点同步接口超时");
    expect(status.closest("main")).toBeInTheDocument();
    expect(status.closest("header")).toBeNull();

    const header = document.querySelector("header");
    expect(header).toHaveClass("h-14");

    const sidebar = screen
      .getByRole("button", { name: "收起面板" })
      .closest("aside");
    expect(sidebar).toHaveClass("pt-14");
  });

  it("names header and sidebar controls by their visible labels", async () => {
    mockConsoleData.warning = null;
    const user = userEvent.setup();
    renderShell();

    const escapeRegExp = (value: string) => value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const search = screen.getByRole("button", {
      name: new RegExp(`^${escapeRegExp(i18n.t("search.placeholder"))}\\s*Ctrl K$`),
    });
    expect(search).not.toHaveAttribute("aria-label");
    expect(search).toHaveAttribute("aria-keyshortcuts", "Meta+K Control+K");

    const collapse = screen.getByRole("button", { name: "收起面板" });
    expect(collapse).not.toHaveAttribute("aria-label");
    await user.click(collapse);
    // 折叠后只剩图标，仍需明确名称
    expect(screen.getByRole("button", { name: "展开侧边栏" })).toHaveAttribute("aria-label", "展开侧边栏");
  });

  it("keys nested /app sections so parent layouts survive tab changes", () => {
    expect(appLayoutKey("/app/backups/data")).toBe("/app/backups");
    expect(appLayoutKey("/app/backups/overview")).toBe("/app/backups");
    expect(appLayoutKey("/app/overview")).toBe("/app/overview");
  });

  it("does not remount a nested layout parent when switching child tabs", async () => {
    const user = userEvent.setup();
    let parentMounts = 0;
    function Parent() {
      React.useEffect(() => {
        parentMounts += 1;
      }, []);
      return (
        <div>
          <Link to="/app/backups/data">Data tab</Link>
          <Link to="/app/backups/overview">Overview tab</Link>
          <Outlet />
        </div>
      );
    }

    mockConsoleData.warning = null;
    render(
      <MemoryRouter initialEntries={["/app/backups/data"]}>
        <Routes>
          <Route path="/app" element={<AppShell />}>
            <Route path="backups" element={<Parent />}>
              <Route path="data" element={<div>data-panel</div>} />
              <Route path="overview" element={<div>overview-panel</div>} />
            </Route>
          </Route>
        </Routes>
      </MemoryRouter>,
    );

    expect(await screen.findByText("data-panel")).toBeInTheDocument();
    expect(parentMounts).toBe(1);
    await user.click(screen.getByRole("link", { name: "Overview tab" }));
    expect(await screen.findByText("overview-panel")).toBeInTheDocument();
    expect(parentMounts).toBe(1);
  });

  it("clears the local session before the backend logout request", async () => {
    const order: string[] = [];
    let resolve!: () => void;
    const promise = new Promise<void>((done) => {
      resolve = done;
    });
    logoutMock.mockImplementation(() => {
      order.push("local");
    });
    const logoutSpy = vi.spyOn(apiClient, "logout").mockImplementation((token: string) => {
      order.push(`api:${token}`);
      return promise;
    });
    mockConsoleData.warning = null;
    const user = userEvent.setup();
    try {
      renderShell();
      await user.click(screen.getByRole("button", { name: "测试退出" }));
      expect(order).toEqual(["local", "api:token-1"]);
      expect(screen.getByText("概览内容")).toBeInTheDocument();
      resolve();
      expect(await screen.findByText("登录页")).toBeInTheDocument();
    } finally {
      logoutSpy.mockRestore();
    }
  });

  it("shows concise sample-data demo banner without real backend connections", () => {
    vi.stubEnv("VITE_ENABLE_DEMO_MODE", "true");
    mockConsoleData.warning = null;
    mockConsoleData.readErrors = {};
    authState.token = null;
    authState.username = null;
    authState.role = null;
    try {
      renderShell();
      const status = screen.getByRole("status");
      expect(status).toHaveTextContent("演示模式");
      expect(status).toHaveTextContent("仅使用模拟数据，不会连接真实服务器、SSH 密钥或备份存储。");
      expect(status).not.toHaveTextContent(/mock/i);
    } finally {
      vi.unstubAllEnvs();
      authState.token = "token-1";
      authState.username = "alice";
      authState.role = "admin";
    }
  });
});
