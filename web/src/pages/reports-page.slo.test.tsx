import { beforeEach, describe, it, expect, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SLOPanel } from "./reports-page.slo";
import i18n from "@/i18n";

const { getSLOComplianceMock, listSLOsMock, summaryMock, policiesMock, createSLOMock, updateSLOMock } = vi.hoisted(() => ({
  getSLOComplianceMock: vi.fn(),
  listSLOsMock: vi.fn(),
  summaryMock: vi.fn(),
  policiesMock: vi.fn(),
  createSLOMock: vi.fn(),
  updateSLOMock: vi.fn(),
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ token: "test-token", role: "admin" }),
}));

vi.mock("@/lib/api/slo", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api/slo")>("@/lib/api/slo");
  return {
    ...actual,
    parseSLOTags: (s: { matchTags: unknown }) =>
      Array.isArray(s.matchTags)
        ? s.matchTags
        : s.matchTags
          ? JSON.parse(s.matchTags as string)
          : [],
  };
});

vi.mock("@/lib/api/client", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api/client")>("@/lib/api/client");
  return {
    ...actual,
    apiClient: {
      ...actual.apiClient,
      listSLOs: listSLOsMock.mockResolvedValue([
        {
          id: 1,
          name: "prod availability",
          metricType: "success_rate",
          matchTags: '["prod"]',
          threshold: 0.999,
          windowDays: 28,
          enabled: true,
          createdBy: 1,
          createdAt: "2026-04-20T00:00:00Z",
          updatedAt: "2026-04-20T00:00:00Z",
        },
      ]),
      getSLOSummary: summaryMock.mockResolvedValue({
        total: 1,
        healthy: 1,
        warning: 0,
        breached: 0,
        insufficient: 0,
      }),
      getSLOCompliance: (...args: unknown[]) => getSLOComplianceMock(...args),
      createSLO: createSLOMock,
      updateSLO: updateSLOMock,
      deleteSLO: vi.fn(),
    },
  };
});

vi.mock("@/lib/api/escalation", () => ({
  createEscalationApi: () => ({
    listEscalationPolicies: policiesMock,
  }),
}));

describe("SLOPanel", () => {
  beforeEach(() => {
    listSLOsMock.mockClear();
    summaryMock.mockClear();
    policiesMock.mockReset().mockResolvedValue([]);
    createSLOMock.mockReset();
    updateSLOMock.mockReset().mockResolvedValue(undefined);
    getSLOComplianceMock.mockReset();
    getSLOComplianceMock.mockResolvedValue({
      sloId: 1,
      name: "prod availability",
      metricType: "success_rate",
      windowStart: "2026-03-23T00:00:00Z",
      windowEnd: "2026-04-20T00:00:00Z",
      threshold: 0.999,
      observed: 0.9995,
      sampleCount: 33600,
      errorBudgetRemainingPct: 50,
      burnRate1h: 0.1,
      status: "healthy",
    });
  });

  it("renders SLO list after load", async () => {
    render(<SLOPanel />);
    await waitFor(() => {
      expect(screen.getByText("prod availability")).toBeInTheDocument();
    });
    expect(screen.queryByRole("heading", { level: 1 })).not.toBeInTheDocument();
  });

  it("shows compliance load failure instead of insufficient data", async () => {
    getSLOComplianceMock.mockRejectedValue(new Error("network down"));

    render(<SLOPanel />);
    await waitFor(() => {
      expect(screen.getByText("prod availability")).toBeInTheDocument();
    });
    await waitFor(() => {
      // i18n may render key or locale string depending on test setup
      expect(screen.getByRole("alert")).toHaveTextContent(/合规数据加载失败|slo\.complianceLoadFailed/);
    });
    expect(within(screen.getByRole("table")).queryByText(/数据不足|slo\.status\.insufficient/)).not.toBeInTheDocument();
  });

  it("keeps the list visible when the summary fails and retries only the summary", async () => {
    summaryMock.mockRejectedValueOnce(new Error("private summary"));
    const user = userEvent.setup();
    render(<SLOPanel />);
    expect(await screen.findByText("prod availability")).toBeInTheDocument();
    expect(await screen.findByRole("alert")).toHaveTextContent("SLO 汇总加载失败");
    expect(screen.queryByText("private summary")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重试" }));
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(listSLOsMock).toHaveBeenCalledTimes(1);
  });

  it("keeps the summary visible when the list fails and retries only the list", async () => {
    listSLOsMock.mockRejectedValueOnce(new Error("private list"));
    const user = userEvent.setup();
    render(<SLOPanel />);
    expect(await screen.findByRole("alert")).toHaveTextContent("SLO 目标加载失败");
    expect(screen.queryByText("还没有 SLO 目标，新建一条开始跟踪 SLA")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("prod availability")).toBeInTheDocument();
    expect(summaryMock).toHaveBeenCalledTimes(1);
  });

  it("retries compliance without reloading the list", async () => {
    getSLOComplianceMock.mockRejectedValueOnce(new Error("private compliance"));
    const user = userEvent.setup();
    render(<SLOPanel />);
    expect(await screen.findByRole("alert")).toHaveTextContent("合规数据加载失败");
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByText("99.95%")).toBeInTheDocument();
    expect(listSLOsMock).toHaveBeenCalledTimes(1);
  });

  it("retains the draft when escalation policies fail and retries the read", async () => {
    policiesMock.mockRejectedValueOnce(new Error("private policy")).mockResolvedValueOnce([]);
    const user = userEvent.setup();
    render(<SLOPanel />);
    await user.click(await screen.findByRole("button", { name: "新建 SLO 目标" }));
    await user.type(screen.getByLabelText("名称"), "Draft target");
    expect(await screen.findByRole("alert")).toHaveTextContent("升级策略加载失败");
    expect(screen.getByRole("button", { name: "创建" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(await screen.findByRole("combobox", { name: "升级策略" })).toBeInTheDocument();
    expect(screen.getByLabelText("名称")).toHaveValue("Draft target");
    expect(createSLOMock).not.toHaveBeenCalled();
  });

  it("retains a failed SLO save and prevents a second submission", async () => {
    createSLOMock.mockRejectedValueOnce(new Error("private write"));
    const user = userEvent.setup();
    render(<SLOPanel />);
    await user.click(await screen.findByRole("button", { name: "新建 SLO 目标" }));
    await user.type(screen.getByLabelText("名称"), "Draft target");
    await screen.findByRole("combobox", { name: "升级策略" });
    await user.click(screen.getByRole("button", { name: "创建" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("无法确认操作结果");
    expect(screen.getByLabelText("名称")).toHaveValue("Draft target");
    expect(screen.getByRole("button", { name: "创建" })).toBeDisabled();
    expect(screen.queryByText("private write")).not.toBeInTheDocument();
    expect(createSLOMock).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: i18n.t("reports.checkSave") }));
    await screen.findByText(i18n.t("reports.continueEditing"));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(listSLOsMock).toHaveBeenCalledTimes(3));
    expect(summaryMock).toHaveBeenCalledTimes(2);
    expect(createSLOMock).toHaveBeenCalledTimes(1);
  });

  it("opens create dialog when admin clicks new button", async () => {
    render(<SLOPanel />);
    await waitFor(() => expect(screen.getByText("prod availability")).toBeInTheDocument());
    const allButtons = screen.getAllByRole("button");
    expect(allButtons.length).toBeGreaterThan(0);
    await userEvent.click(allButtons[0]);
    await waitFor(() => {
      expect(screen.getByRole("dialog")).toBeInTheDocument();
    });
  });

  it("create dialog includes an accessible description", async () => {
    render(<SLOPanel />);
    await waitFor(() => expect(screen.getByText("prod availability")).toBeInTheDocument());

    const allButtons = screen.getAllByRole("button");
    await userEvent.click(allButtons[0]);

    await waitFor(() => {
      expect(screen.getByRole("dialog")).toBeInTheDocument();
    });

    const dialog = screen.getByRole("dialog");
    expect(dialog).toHaveTextContent(/创建新的 SLO 目标/);
  });

  it("preserves the edited row and focus on Escape without reloading", async () => {
    const user = userEvent.setup();
    render(<SLOPanel />);
    await screen.findByText("prod availability");
    const edit = screen.getByRole("button", { name: i18n.t("common.edit") });
    await user.click(edit);
    await screen.findByRole("dialog", { name: i18n.t("slo.edit") });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(edit).toHaveFocus());
    expect(listSLOsMock).toHaveBeenCalledTimes(1);
    expect(summaryMock).toHaveBeenCalledTimes(1);
  });

  it("focuses the create action when a successful edit refresh removes the opener", async () => {
    const user = userEvent.setup();
    render(<SLOPanel />);
    await screen.findByText("prod availability");
    await user.click(screen.getByRole("button", { name: i18n.t("common.edit") }));
    await screen.findByRole("combobox", { name: i18n.t("escalation.tabTitle") });
    await user.click(screen.getByRole("button", { name: i18n.t("slo.dialog.save") }));
    await waitFor(() => expect(updateSLOMock).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.getByRole("button", { name: i18n.t("slo.new") })).toHaveFocus());
    expect(listSLOsMock).toHaveBeenCalledTimes(2);
    expect(summaryMock).toHaveBeenCalledTimes(2);
  });

  it("cancels replaced SLO reads and shows assessed and insufficient counts", async () => {
    summaryMock.mockResolvedValueOnce({ total: 1, healthy: 1, warning: 0, breached: 0, insufficient: 2 });
    const user = userEvent.setup();
    render(<SLOPanel />);
    expect(await screen.findByText(new RegExp(`${i18n.t("slo.summary.assessed")}: 1.*${i18n.t("slo.summary.insufficient")}: 2`))).toBeInTheDocument();
    await screen.findByText("prod availability");
    const listSignal = listSLOsMock.mock.calls[0][1].signal as AbortSignal;
    const summarySignal = summaryMock.mock.calls[0][1].signal as AbortSignal;
    await waitFor(() => expect(getSLOComplianceMock).toHaveBeenCalled());
    const complianceSignal = getSLOComplianceMock.mock.calls[0][2].signal as AbortSignal;
    await user.click(screen.getByRole("button", { name: i18n.t("common.refresh") }));
    expect(listSignal.aborted).toBe(true);
    expect(summarySignal.aborted).toBe(true);
    expect(complianceSignal.aborted).toBe(true);
  });

  it("returns focus to the create button after Escape", async () => {
    render(<SLOPanel />);
    const createButton = await screen.findByRole("button", { name: "新建 SLO 目标" });
    await userEvent.click(createButton);
    expect(await screen.findByRole("dialog")).toBeInTheDocument();

    await userEvent.keyboard("{Escape}");

    await waitFor(() => {
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(createButton).toHaveFocus();
    });
  });
});
