import "@testing-library/jest-dom/vitest";
import { describe, it, expect, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { AlertEscalationTimeline, AnomalyAlertContext } from "./alert-detail";
import { formatTime } from "@/lib/date-utils";

const escalationApiMock = vi.hoisted(() => ({
  listAlertEscalationEvents: vi.fn(),
}));

const listAnomalyEvents = vi.hoisted(() => vi.fn());
vi.mock("@/lib/api/client", () => ({ apiClient: { listAnomalyEvents } }));

vi.mock("@/lib/api/escalation", () => ({
  createEscalationApi: () => escalationApiMock,
}));

const mockListEvents = escalationApiMock.listAlertEscalationEvents;

const baseEvent = {
  id: 1,
  alertId: 42,
  escalationPolicyId: 1,
  integrationIds: [10],
  severityBefore: "warning" as const,
  severityAfter: "warning" as const,
  tagsAdded: [],
  firedAt: "2026-04-21T10:00:00Z",
};

describe("AlertEscalationTimeline", () => {
  it("renders 2 list items when 2 events are returned", async () => {
    mockListEvents.mockResolvedValue([
      { ...baseEvent, id: 1, levelIndex: 0 },
      { ...baseEvent, id: 2, levelIndex: 1 },
    ]);

    render(<AlertEscalationTimeline token="test-token" alertId={42} />);

    await waitFor(() => {
      // levelIndex 0 → "第 1 级", levelIndex 1 → "第 2 级"
      expect(screen.getByText(/第 1 级/)).toBeInTheDocument();
      expect(screen.getByText(/第 2 级/)).toBeInTheDocument();
    });
    expect(screen.getAllByText(formatTime(baseEvent.firedAt))).toHaveLength(2);
  });

  it("renders silenced-skip badge when integrationIds is empty", async () => {
    mockListEvents.mockResolvedValue([
      { ...baseEvent, id: 3, levelIndex: 0, integrationIds: [] },
    ]);

    render(<AlertEscalationTimeline token="test-token" alertId={42} />);

    await waitFor(() => {
      expect(screen.getByText(/静默跳过/)).toBeInTheDocument();
    });
  });

  it("shows empty state when no events are returned", async () => {
    mockListEvents.mockResolvedValue([]);

    render(<AlertEscalationTimeline token="test-token" alertId={42} />);

    await waitFor(() => {
      expect(screen.getByText(/暂无升级记录/)).toBeInTheDocument();
    });
  });

  it("shows a failed read as unknown, retries on its own, and names channels when it can", async () => {
    const user = userEvent.setup();
    mockListEvents.mockReset().mockRejectedValueOnce(new Error("503")).mockRejectedValueOnce(new Error("503"))
      .mockResolvedValueOnce([{ ...baseEvent, levelIndex: 0, integrationIds: [10, 11] }]);
    render(<AlertEscalationTimeline token="test-token" alertId={42} integrationNameMap={new Map([["int-10", "值班群"]])} />);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("未能读取升级历史");
    expect(screen.queryByText(/暂无升级记录/)).not.toBeInTheDocument();
    await user.click(within(alert).getByRole("button", { name: "重试" }));
    expect(await screen.findByText(/再次读取失败/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText(/值班群, #11/)).toBeInTheDocument();
  });

  it("does not present a failed anomaly read as no anomaly", async () => {
    const user = userEvent.setup();
    listAnomalyEvents.mockRejectedValueOnce(new Error("503")).mockResolvedValueOnce({ data: [], total: 0 });
    render(<AnomalyAlertContext token="test-token" errorCode="XR-SNAPSHOT-1" nodeId={3} />);
    expect(await screen.findByText("未能读取异常检测上下文")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重试" }));
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(listAnomalyEvents).toHaveBeenCalledTimes(2);
  });

  it("localizes known severity changes and preserves unknown values", async () => {
    mockListEvents.mockReset().mockResolvedValue([
      { ...baseEvent, id: 10, levelIndex: 0, severityBefore: "info", severityAfter: "critical" },
      { ...baseEvent, id: 11, levelIndex: 1, severityBefore: "warning", severityAfter: "custom_sev" },
    ]);

    render(<AlertEscalationTimeline token="test-token" alertId={42} />);

    expect(await screen.findByText("严重度：信息 → 严重")).toBeInTheDocument();
    expect(screen.getByText("严重度：警告 → custom_sev")).toBeInTheDocument();
  });
});
