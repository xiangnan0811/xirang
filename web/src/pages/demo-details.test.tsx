import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { mockAlerts, mockNodes, mockTasks } from "@/data/mock";
import { setLanguage } from "@/i18n";
import { NodesDetailPage } from "./nodes-detail-page";
import { NotificationsPage } from "./notifications-page";

const state = vi.hoisted(() => ({ loading: false, lastSyncedAt: "12:00", fetchStats: vi.fn() }));
vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => ({ token: null, role: null }) }));
vi.mock("@/context/shared-context.hooks", () => ({ useSharedContext: () => state }));
vi.mock("@/context/nodes-context.hooks", () => ({ useNodesContext: () => ({ nodes: mockNodes }) }));
vi.mock("@/context/tasks-context.hooks", () => ({ useTasksContext: () => ({ tasks: mockTasks }) }));
vi.mock("@/context/alerts-context.hooks", () => ({
  useAlertsContext: () => ({ alerts: mockAlerts, fetchAlertDeliveryStats: state.fetchStats }),
}));

beforeEach(async () => {
  vi.stubEnv("VITE_ENABLE_DEMO_MODE", "true");
  await setLanguage("zh");
  state.loading = false;
  state.lastSyncedAt = "12:00";
});
afterEach(() => { vi.unstubAllEnvs(); });

function demo(path: string) {
  return <MemoryRouter initialEntries={[path]}>
    <Routes>
      <Route path="/app/nodes/:id" element={<NodesDetailPage />} />
      <Route path="/app/notifications" element={<NotificationsPage />} />
    </Routes>
  </MemoryRouter>;
}

it("opens the matching demo profile from read-only alerts and scopes tasks and alerts to that node", async () => {
  const user = userEvent.setup();
  render(demo("/app/notifications"));
  expect(screen.getByText(/只读演示告警/)).toBeVisible();
  expect(screen.queryByRole("button")).toBeNull();
  expect(screen.queryByText(/加载中/)).toBeNull();
  expect(state.fetchStats).not.toHaveBeenCalled();
  await user.click(screen.getByRole("link", { name: "天津网关-2" }));
  expect(screen.getByRole("heading", { name: "天津网关-2" })).toBeVisible();
  expect(within(screen.getByRole("tabpanel")).getByText("天津网关-2")).toBeVisible();
  await user.click(screen.getByRole("tab", { name: "概览" }));
  await waitFor(() => expect(within(screen.getByRole("tabpanel")).getByText("1")).toBeVisible());
  await user.keyboard("{ArrowRight}");
  expect(screen.getByRole("link", { name: /演示故障路径/ })).toHaveAttribute("href", "/app/tasks?taskIds=3014");
  expect(screen.queryByText(/演示可信路径/)).toBeNull();
  await user.keyboard("{ArrowRight}");
  expect(screen.getByText(/SSH 认证失败/)).toBeVisible();
  expect(screen.queryByText(/网络波动/)).toBeNull();
});

it("distinguishes a pending demo inventory from a genuinely missing node", () => {
  state.loading = true;
  state.lastSyncedAt = "";
  const view = render(demo("/app/nodes/999?tab=tasks"));
  expect(screen.getByRole("status")).toHaveTextContent(/加载中/);
  expect(screen.queryByRole("tabpanel")).toBeNull();
  state.loading = false;
  state.lastSyncedAt = "12:01";
  view.rerender(demo("/app/nodes/999?tab=tasks"));
  expect(screen.getByRole("status")).toHaveTextContent("未找到该节点。");
});
