import { describe, test, expect, vi, beforeEach } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { formatTime } from "@/lib/date-utils";
import AlertsTab from "./alerts-tab";

const { mockGetAlerts } = vi.hoisted(() => ({ mockGetAlerts: vi.fn() }));

vi.mock("@/lib/api/client", () => ({
  apiClient: { getAlertsPaginated: mockGetAlerts },
}));

const makeAlert = (overrides: { id?: string; nodeId?: number; status?: string; message?: string }) => ({
  id: "alert-1",
  nodeId: 1,
  nodeName: "node-1",
  taskId: null,
  taskRunId: null,
  policyName: "probe",
  severity: "critical" as const,
  status: "open" as const,
  errorCode: "SSH_TIMEOUT",
  message: "连接超时",
  triggeredAt: "2024-01-01T10:00:00Z",
  retryable: false,
  ...overrides,
});

describe("AlertsTab", () => {
  beforeEach(() => {
    mockGetAlerts.mockReset();
    mockGetAlerts.mockResolvedValue({ items: [], total: 0, page: 1, pageSize: 20 });
  });

  test("renders filter chips and empty state", async () => {
    render(
      <MemoryRouter>
        <AlertsTab nodeId={1} token="test-token" />
      </MemoryRouter>,
    );
    expect(screen.getByTestId("alerts-filter-open")).toBeInTheDocument();
    expect(screen.getByTestId("alerts-filter-acked")).toBeInTheDocument();
    expect(screen.getByTestId("alerts-filter-resolved")).toBeInTheDocument();
    expect(await screen.findByText(/暂无未处理告警/)).toBeInTheDocument();
    expect(mockGetAlerts).toHaveBeenCalledWith("test-token", expect.objectContaining({
      nodeId: 1, status: "open", page: 1, signal: expect.any(AbortSignal),
    }));
  });

  test("locates each alert in notifications and pages and filters on the server", async () => {
    mockGetAlerts.mockResolvedValue({ items: [makeAlert({ id: "alert-31" })], total: 25, page: 1, pageSize: 20 });
    render(
      <MemoryRouter>
        <AlertsTab nodeId={1} token="test-token" />
      </MemoryRouter>,
    );

    expect(await screen.findByText("连接超时")).toBeInTheDocument();
    expect(screen.getByText(formatTime("2024-01-01T10:00:00Z"))).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "在通知中查看告警 #31" })).toHaveAttribute("href", "/app/notifications?alert=31");

    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "下一页" })); });
    expect(mockGetAlerts).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ nodeId: 1, status: "open", page: 2 }));

    await act(async () => { fireEvent.click(screen.getByTestId("alerts-filter-resolved")); });
    expect(mockGetAlerts).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ nodeId: 1, status: "resolved", page: 1 }));
  });

  test("retries a failed read and never shows it as an empty list", async () => {
    mockGetAlerts
      .mockRejectedValueOnce(new Error("network"))
      .mockResolvedValueOnce({ items: [makeAlert({})], total: 1, page: 1, pageSize: 20 });
    render(
      <MemoryRouter>
        <AlertsTab nodeId={1} token="test-token" />
      </MemoryRouter>,
    );
    expect(await screen.findByRole("alert")).toHaveTextContent("告警加载失败");
    expect(screen.queryByText(/暂无未处理告警/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("连接超时")).toBeInTheDocument();
  });

  test("drops an earlier filter's late answer", async () => {
    let finish!: (value: unknown) => void;
    mockGetAlerts.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    render(
      <MemoryRouter>
        <AlertsTab nodeId={1} token="test-token" />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByTestId("alerts-filter-acked"));
    expect(await screen.findByText(/暂无已确认告警/)).toBeInTheDocument();
    await act(async () => finish({ items: [makeAlert({ message: "旧结果" })], total: 1, page: 1, pageSize: 20 }));
    expect(screen.queryByText("旧结果")).not.toBeInTheDocument();
  });

  test("skips fetching when token is missing", () => {
    render(
      <MemoryRouter>
        <AlertsTab nodeId={1} token={null} />
      </MemoryRouter>,
    );

    expect(mockGetAlerts).not.toHaveBeenCalled();
  });
});
