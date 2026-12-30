import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, bumpAuthSessionGeneration, clearAuthTransitionBarrier, rememberAuthIdentity } from "@/lib/api/core";
import type { FailedDelivery, FailedDeliveryFilter, FailedDeliveryPage } from "@/lib/failed-deliveries";
import { FailedDeliveries } from "./failed-deliveries";

const fetchPage = vi.hoisted(() => vi.fn());
vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => ({ token: "token-a", role: "viewer" }) }));
vi.mock("@/lib/failed-deliveries", async (importOriginal) => ({
  ...await importOriginal<typeof import("@/lib/failed-deliveries")>(),
  fetchFailedDeliveries: fetchPage,
}));

function delivery(id: number, overrides: Partial<FailedDelivery> = {}): FailedDelivery {
  return {
    id, alertId: id + 100, integrationId: 3, integrationName: "运维邮箱",
    createdAt: "2026-12-30T01:00:00Z", attemptCount: 4, nextRetryAt: null, ...overrides,
  };
}
const page = (items: FailedDelivery[], nextCursor: string | null = null): FailedDeliveryPage => ({ items, nextCursor });

function renderPanel(filter: FailedDeliveryFilter | "invalid" = { hours: 24 }) {
  const onClose = vi.fn();
  const element = (refreshVersion: number) => (
    <FailedDeliveries token="token-a" filter={filter} channels={[{ id: "int-3", name: "运维邮箱" }]} refreshVersion={refreshVersion} onClose={onClose} />
  );
  const router = createMemoryRouter([{ path: "/app/notifications", element: element(0) }], { initialEntries: ["/app/notifications"] });
  return { onClose, router, ...render(<RouterProvider router={router} />) };
}

beforeEach(() => {
  fetchPage.mockReset();
  clearAuthTransitionBarrier();
  rememberAuthIdentity("token-a", "viewer");
  bumpAuthSessionGeneration();
});

describe("FailedDeliveries", () => {
  it("links each delivery to its own alert and leaves orphans unlinked", async () => {
    fetchPage.mockResolvedValue(page([
      delivery(9),
      delivery(8, { alertId: null, integrationName: " ", nextRetryAt: "2030-01-01T00:00:00Z" }),
    ]));
    renderPanel({ hours: 24, integrationId: 3 });
    expect(await screen.findByText("投递 #9")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "失败投递" })).toHaveFocus();
    expect(screen.getByText("投递 #8")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "展开原投递查看原因：投递 #9，告警 #109" })).toHaveAttribute("href", "/app/notifications?alert=alert-109");
    const orphan = screen.getByText("投递 #8").closest("li") as HTMLElement;
    expect(orphan).toHaveTextContent("原告警已删除");
    expect(orphan).toHaveTextContent("渠道 #3");
    expect(within(orphan).queryByRole("link")).not.toBeInTheDocument();
    // This view is read by viewers too, so it points to the reason, not to a resend.
    expect(screen.getByText(/打开对应告警可查看投递原因/)).toBeInTheDocument();
    expect(screen.queryByText(/重发/)).not.toBeInTheDocument();
    // One list read; rows are never fetched one by one.
    expect(fetchPage).toHaveBeenCalledTimes(1);
    expect(fetchPage).toHaveBeenCalledWith("token-a", { hours: 24, integrationId: 3, cursor: undefined, signal: expect.any(AbortSignal) });
  });

  it("walks cursors forward and back, retries the failed page, and clears its rows meanwhile", async () => {
    const user = userEvent.setup();
    fetchPage.mockResolvedValueOnce(page([delivery(9)], "c2")).mockRejectedValueOnce(new Error("503"))
      .mockResolvedValueOnce(page([delivery(8)])).mockResolvedValueOnce(page([delivery(9)], "c2"));
    renderPanel();
    await screen.findByText("投递 #9");
    await user.click(screen.getByRole("button", { name: "下一页" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("获取失败投递记录失败");
    expect(screen.queryByText("投递 #9")).not.toBeInTheDocument();
    expect(screen.queryByText("当前范围无失败投递")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("投递 #8")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "上一页" }));
    expect(await screen.findByText("投递 #9")).toBeInTheDocument();
    expect(fetchPage.mock.calls.map((call) => call[1].cursor)).toEqual([undefined, "c2", "c2", undefined]);
  });

  it("starts over from the first page when the cursor has expired", async () => {
    const user = userEvent.setup();
    const expired = Object.assign(new ApiError(400, "expired"), { httpStatus: 400 });
    fetchPage.mockResolvedValueOnce(page([delivery(9)], "c2")).mockRejectedValueOnce(expired).mockResolvedValueOnce(page([delivery(7)]));
    renderPanel();
    await user.click(await screen.findByRole("button", { name: "下一页" }));
    await user.click(await screen.findByRole("button", { name: "重试" }));
    expect(await screen.findByText("投递 #7")).toBeInTheDocument();
    expect(fetchPage.mock.calls.at(-1)?.[1].cursor).toBeUndefined();
  });

  it("drops a slow page once a refresh or another identity has taken over", async () => {
    const user = userEvent.setup();
    const pending: Array<(value: FailedDeliveryPage) => void> = [];
    fetchPage.mockImplementation(() => new Promise((resolve) => { pending.push(resolve); }));
    renderPanel();
    await user.click(screen.getByRole("button", { name: "刷新失败投递" }));
    await waitFor(() => expect(pending).toHaveLength(2));
    await act(async () => pending[0](page([delivery(1)])));
    expect(screen.queryByText("投递 #1")).not.toBeInTheDocument();
    act(() => { rememberAuthIdentity("token-b", "viewer"); bumpAuthSessionGeneration(); });
    await act(async () => pending[1](page([delivery(2)])));
    expect(screen.queryByText("投递 #2")).not.toBeInTheDocument();
  });

  it("changes window through the URL without moving focus away from the control", async () => {
    const user = userEvent.setup();
    fetchPage.mockResolvedValue(page([]));
    const view = renderPanel({ hours: 24, integrationId: 3 });
    expect(await screen.findByText("当前范围无失败投递")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "72h" }));
    expect(view.router.state.location.search).toBe("?delivery=failed&hours=72&integration_id=3");
    expect(screen.getByRole("button", { name: "72h" })).toHaveFocus();
    await user.selectOptions(screen.getByRole("combobox", { name: "渠道" }), "all");
    expect(view.router.state.location.search).toBe("?delivery=failed&hours=24");
  });

  it("reads nothing for an invalid link and offers the way back", async () => {
    const user = userEvent.setup();
    const view = renderPanel("invalid");
    expect(screen.getByRole("alert")).toHaveTextContent("失败投递链接参数无效");
    expect(fetchPage).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "返回正常视图" }));
    expect(view.onClose).toHaveBeenCalledTimes(1);
  });
});
