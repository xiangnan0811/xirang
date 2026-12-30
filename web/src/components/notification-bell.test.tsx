import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { http, HttpResponse } from "msw";
import { setLanguage } from "@/i18n";
import { bumpAuthSessionGeneration } from "@/lib/api/core";
import { server } from "@/test/mocks/server";
import { NotificationBell } from "./notification-bell";

const { navigateMock, getAlertUnreadCountMock, getRecentAlertsMock, authRef } = vi.hoisted(() => ({
  navigateMock: vi.fn(),
  getAlertUnreadCountMock: vi.fn(),
  getRecentAlertsMock: vi.fn(),
  authRef: { current: { role: "admin" as "admin" | "operator" | "viewer" | null } },
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => authRef.current,
}));

const API = "/api/v1";
const PLAN_ID = "a".repeat(32);
const JOB_ID = "b".repeat(32);
const ok = (data: unknown) => HttpResponse.json({ code: 0, message: "ok", data });
const unread = (items: unknown[]) => ok({ schema_version: 1, unread_count: items.length, items });
const notice = (overrides: Record<string, unknown> = {}) => ({
  job_id: JOB_ID,
  plan_id: PLAN_ID,
  outcome: "partial",
  created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
  ...overrides,
});

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>(
    "react-router-dom"
  );
  return {
    ...actual,
    useNavigate: () => navigateMock,
  };
});

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    getAlertUnreadCount: getAlertUnreadCountMock,
    getRecentAlerts: getRecentAlertsMock,
  },
}));

function renderBell(token: string | null = "test-token") {
  return render(
    <MemoryRouter>
      <NotificationBell token={token} />
    </MemoryRouter>
  );
}

describe("NotificationBell", () => {
  beforeEach(() => {
    authRef.current = { role: "admin" };
    navigateMock.mockReset();
    getAlertUnreadCountMock.mockReset();
    getRecentAlertsMock.mockReset();
    getAlertUnreadCountMock.mockResolvedValue({ total: 0, critical: 0, warning: 0 });
    getRecentAlertsMock.mockResolvedValue([]);
  });

  it("无未读告警时不显示徽章数字", async () => {
    getAlertUnreadCountMock.mockResolvedValue({ total: 0, critical: 0, warning: 0 });

    renderBell();

    await waitFor(() => {
      expect(getAlertUnreadCountMock).toHaveBeenCalledWith("test-token", { signal: expect.any(AbortSignal) });
    });

    expect(await screen.findByRole("button", { name: "通知" })).toBeInTheDocument();
    // no badge span with a digit
    expect(screen.queryByText(/^[0-9]+$/)).not.toBeInTheDocument();
  });

  it("有未读告警时按钮名称在括号外包含徽章数字且显示徽章", async () => {
    getAlertUnreadCountMock.mockResolvedValue({ total: 3, critical: 1, warning: 2 });

    renderBell();

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "通知，3 条未读（严重 1，警告 2）" })).toBeInTheDocument();
    });

    expect(screen.getByText("3")).toBeInTheDocument();
  });

  it("未读数恰为 99 时徽章与名称均为真实数字", async () => {
    getAlertUnreadCountMock.mockResolvedValue({ total: 99, critical: 90, warning: 9 });

    renderBell();

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "通知，99 条未读（严重 90，警告 9）" })).toBeInTheDocument();
    });

    expect(screen.getByText("99")).toBeInTheDocument();
  });

  it.each([
    [100, 60, 40, "通知，99+ 条未读（共 100 条，严重 60，警告 40）"],
    [120, 100, 20, "通知，99+ 条未读（共 120 条，严重 100，警告 20）"],
  ])("未读数 %i 超过 99 时徽章显示 99+，名称以 99+ 开头并保留真实计数", async (total, critical, warning, name) => {
    getAlertUnreadCountMock.mockResolvedValue({ total, critical, warning });

    renderBell();

    await waitFor(() => {
      expect(screen.getByRole("button", { name })).toBeInTheDocument();
    });

    expect(screen.getByText("99+")).toBeInTheDocument();
  });

  it("英文名称同样把可见徽章数字放在括号外", async () => {
    await setLanguage("en");
    try {
      getAlertUnreadCountMock.mockResolvedValue({ total: 150, critical: 3, warning: 147 });
      const view = renderBell();
      await waitFor(() => {
        expect(screen.getByRole("button", {
          name: "Notifications, 99+ unread (150 total, 3 critical, 147 warning)",
        })).toBeInTheDocument();
      });
      view.unmount();

      getAlertUnreadCountMock.mockResolvedValue({ total: 2, critical: 1, warning: 1 });
      renderBell();
      await waitFor(() => {
        expect(screen.getByRole("button", {
          name: "Notifications, 2 unread (1 critical, 1 warning)",
        })).toBeInTheDocument();
      });
    } finally {
      await act(async () => { await setLanguage("zh"); });
    }
  });

  it("打开下拉后调用 getRecentAlerts 并显示告警列表", async () => {
    const user = userEvent.setup();
    getAlertUnreadCountMock.mockResolvedValue({ total: 2, critical: 1, warning: 1 });
    getRecentAlertsMock.mockResolvedValue([
      {
        id: "alert-1",
        nodeId: 1,
        nodeName: "node-prod-1",
        taskId: 101,
        policyName: "每日备份",
        severity: "critical",
        status: "open",
        errorCode: "E_CONN",
        message: "连接超时，请检查节点网络",
        triggeredAt: "2026-01-01 10:00:00",
        retryable: true,
      },
      {
        id: "alert-2",
        nodeId: 2,
        nodeName: "node-dr-2",
        taskId: 102,
        policyName: "每小时备份",
        severity: "warning",
        status: "open",
        errorCode: "E_WARN",
        message: "磁盘空间不足",
        triggeredAt: "2026-01-01 09:00:00",
        retryable: false,
      },
    ]);

    renderBell();

    // The mocks resolve asynchronously; wait for the rendered state, not merely for the call.
    await user.click(await screen.findByRole("button", { name: "通知，2 条未读（严重 1，警告 1）" }));
    expect(getAlertUnreadCountMock).toHaveBeenCalledWith("test-token", { signal: expect.any(AbortSignal) });

    expect(await screen.findByText("node-prod-1")).toBeInTheDocument();
    expect(getRecentAlertsMock).toHaveBeenCalledWith("test-token", { limit: 10, signal: expect.any(AbortSignal) });
    expect(screen.getByText("连接超时，请检查节点网络")).toBeInTheDocument();
    expect(screen.getByText("node-dr-2")).toBeInTheDocument();
    expect(screen.getByText("磁盘空间不足")).toBeInTheDocument();
  });

  it("无告警时下拉显示暂无未读告警", async () => {
    const user = userEvent.setup();
    getAlertUnreadCountMock.mockResolvedValue({ total: 0, critical: 0, warning: 0 });
    getRecentAlertsMock.mockResolvedValue([]);

    renderBell();

    await user.click(await screen.findByRole("button", { name: "通知" }));

    expect(await screen.findByText("暂无未读告警")).toBeInTheDocument();
    expect(getRecentAlertsMock).toHaveBeenCalled();
  });

  it("点击查看全部通知跳转到 /app/notifications", async () => {
    const user = userEvent.setup();
    getRecentAlertsMock.mockResolvedValue([]);

    renderBell();

    await user.click(await screen.findByRole("button", { name: "通知" }));

    await waitFor(() => {
      expect(screen.getByText("查看全部通知")).toBeInTheDocument();
    });

    await user.click(screen.getByText("查看全部通知"));

    expect(navigateMock).toHaveBeenCalledWith("/app/notifications");
  });

  it("未读数读取失败时撤下过期数字，重试后恢复", async () => {
    const user = userEvent.setup();
    getAlertUnreadCountMock.mockResolvedValueOnce({ total: 3, critical: 1, warning: 2 }).mockRejectedValueOnce(new Error("503"));
    renderBell();
    // Opening rereads the count; its failure must not leave the earlier 3 behind.
    await user.click(await screen.findByRole("button", { name: "通知，3 条未读（严重 1，警告 2）" }));
    const retry = await screen.findByRole("menuitem", { name: "重新读取未读数" });
    expect(retry).toHaveTextContent("未读数读取失败");
    expect(screen.queryByText("3")).not.toBeInTheDocument();
    expect(screen.queryByText("严重 1")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "通知，未读数读取失败", hidden: true })).toBeInTheDocument();
    // Alerts themselves were read successfully and stay available.
    expect(screen.getByText("暂无未读告警")).toBeInTheDocument();

    getAlertUnreadCountMock.mockResolvedValue({ total: 5, critical: 5, warning: 0 });
    await user.click(retry);
    expect(await screen.findByText("严重 5")).toBeInTheDocument();
    expect(getRecentAlertsMock).toHaveBeenCalledTimes(1);
  });

  it("打开后重读较慢时撤下旧数字并标明正在读取，不报零", async () => {
    const user = userEvent.setup();
    getAlertUnreadCountMock.mockResolvedValueOnce({ total: 3, critical: 1, warning: 2 })
      .mockReturnValue(new Promise(() => undefined));
    renderBell();
    await user.click(await screen.findByRole("button", { name: "通知，3 条未读（严重 1，警告 2）" }));
    expect(await screen.findByText("正在读取未读数")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "通知，正在读取未读数", hidden: true })).toBeInTheDocument();
    expect(screen.getByTestId("alert-count-loading")).toBeInTheDocument();
    expect(screen.queryByText("3")).not.toBeInTheDocument();
    expect(screen.queryByText("严重 1")).not.toBeInTheDocument();
  });

  it("最近告警读取失败不显示为空，独立重试后焦点留在菜单内", async () => {
    const user = userEvent.setup();
    getRecentAlertsMock.mockRejectedValueOnce(new Error("503"));
    getAlertUnreadCountMock.mockResolvedValue({ total: 1, critical: 1, warning: 0 });
    renderBell();
    await user.click(await screen.findByRole("button", { name: "通知，1 条未读（严重 1，警告 0）" }));
    const retry = await screen.findByRole("menuitem", { name: "重新读取最近告警" });
    expect(screen.queryByText("暂无未读告警")).not.toBeInTheDocument();
    const countReads = getAlertUnreadCountMock.mock.calls.length;
    await user.click(retry);
    expect(await screen.findByText("暂无未读告警")).toBeInTheDocument();
    expect(getAlertUnreadCountMock).toHaveBeenCalledTimes(countReads);
    expect(screen.getByRole("menu")).toHaveFocus();
  });

  it("token 为 null 时不发起轮询请求", () => {
    renderBell(null);

    expect(getAlertUnreadCountMock).not.toHaveBeenCalled();
  });
});

describe("NotificationBell 恢复结果通知", () => {
  beforeEach(() => {
    authRef.current = { role: "admin" };
    navigateMock.mockReset();
    getAlertUnreadCountMock.mockReset();
    getRecentAlertsMock.mockReset();
    getAlertUnreadCountMock.mockResolvedValue({ total: 2, critical: 1, warning: 1 });
    getRecentAlertsMock.mockResolvedValue([]);
  });

  it("管理员未读恢复结果单独计入名称，打开后标记已读并跳转到可回看的恢复作业", async () => {
    const user = userEvent.setup();
    const reads: { path: string; body: unknown; auth: string | null }[] = [];
    let read = false;
    server.use(
      http.get(`${API}/recovery-jobs/notifications`, () => unread(read ? [] : [notice()])),
      http.post(`${API}/recovery-jobs/:id/notification-read`, async ({ request, params }) => {
        reads.push({ path: String(params.id), body: await request.json(), auth: request.headers.get("Authorization") });
        read = true;
        return ok({ schema_version: 1 });
      }),
    );

    renderBell();

    // Alert badge and severity totals keep their meaning; restore results are a separate suffix.
    const trigger = await screen.findByRole("button", { name: "通知，2 条未读（严重 1，警告 1）；1 条恢复结果未读" });
    expect(screen.getByText("2")).toBeInTheDocument();
    expect(screen.getByTestId("guided-recovery-unread-dot")).toBeInTheDocument();

    await user.click(trigger);
    const item = await screen.findByRole("menuitem", { name: "查看恢复结果：文件已恢复，启动未完成，作业 bbbbbbbb" });
    await user.click(item);

    expect(navigateMock).toHaveBeenCalledWith(`/app/backups/recovery?planId=${PLAN_ID}&jobId=${JOB_ID}&guided=1`);
    await waitFor(() => expect(reads).toEqual([{ path: JOB_ID, body: {}, auth: "Bearer test-token" }]));
    await waitFor(() => expect(screen.queryByTestId("guided-recovery-unread-dot")).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "通知，2 条未读（严重 1，警告 1）" })).toBeInTheDocument();
  });

  it("非管理员不读取恢复结果通知", async () => {
    authRef.current = { role: "operator" };
    let calls = 0;
    server.use(http.get(`${API}/recovery-jobs/notifications`, () => {
      calls += 1;
      return unread([notice()]);
    }));

    renderBell();

    expect(await screen.findByRole("button", { name: "通知，2 条未读（严重 1，警告 1）" })).toBeInTheDocument();
    expect(calls).toBe(0);
    expect(screen.queryByTestId("guided-recovery-unread-dot")).not.toBeInTheDocument();
  });

  it.each([
    ["服务失败", () => HttpResponse.json({ code: 500, message: "boom", data: null }, { status: 500 })],
    ["未读数与列表不符", () => ok({ schema_version: 1, unread_count: 3, items: [notice()] })],
    ["未知结果类型", () => unread([notice({ outcome: "done" })])],
  ])("读取失败（%s）时不伪装为无通知，可在下拉中重试", async (_name, failure) => {
    const user = userEvent.setup();
    let failing = true;
    server.use(http.get(`${API}/recovery-jobs/notifications`, () => (failing ? failure() : unread([notice({ outcome: "success" })]))));

    renderBell();

    await user.click(await screen.findByRole("button", { name: "通知，2 条未读（严重 1，警告 1）" }));
    const retry = await screen.findByRole("menuitem", { name: "重新读取恢复结果" });
    expect(retry).toHaveTextContent("恢复结果读取失败");
    expect(screen.queryByTestId("guided-recovery-unread-dot")).not.toBeInTheDocument();

    failing = false;
    await user.click(retry);
    expect(await screen.findByRole("menuitem", { name: "查看恢复结果：文件已交付 · 应用就绪 · 业务数据待核实，作业 bbbbbbbb" })).toBeInTheDocument();
  });

  it("身份切换后立即隐藏上一身份的恢复结果", async () => {
    let pendingForB = false;
    server.use(http.get(`${API}/recovery-jobs/notifications`, ({ request }) => {
      if (request.headers.get("Authorization") === "Bearer token-b") {
        pendingForB = true;
        return new Promise<never>(() => undefined);
      }
      return unread([notice()]);
    }));

    const view = renderBell("token-a");
    expect(await screen.findByTestId("guided-recovery-unread-dot")).toBeInTheDocument();

    act(() => {
      bumpAuthSessionGeneration();
    });
    view.rerender(<MemoryRouter><NotificationBell token="token-b" /></MemoryRouter>);

    expect(screen.queryByTestId("guided-recovery-unread-dot")).not.toBeInTheDocument();
    await waitFor(() => expect(pendingForB).toBe(true));
  });
});
