import { afterEach, beforeEach, describe, it, expect, vi } from "vitest";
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

const sloTable = () => within(screen.getByRole("table"));
const sloCards = () => within(screen.getByRole("list", { name: i18n.t("slo.tabSLO") }));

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
      expect(sloTable().getByText("prod availability")).toBeInTheDocument();
    });
    expect(sloCards().getByText("prod availability")).toBeInTheDocument();
    await waitFor(() => expect(getSLOComplianceMock).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("heading", { level: 1 })).not.toBeInTheDocument();
  });

  it("shows compliance load failure instead of insufficient data", async () => {
    getSLOComplianceMock.mockRejectedValue(new Error("network down"));

    render(<SLOPanel />);
    await waitFor(() => {
      expect(sloTable().getByText("prod availability")).toBeInTheDocument();
    });
    await waitFor(() => {
      // i18n may render key or locale string depending on test setup
      expect(sloTable().getByRole("alert")).toHaveTextContent(/合规数据加载失败|slo\.complianceLoadFailed/);
    });
    expect(sloCards().getByRole("alert")).toHaveTextContent(/合规数据加载失败|slo\.complianceLoadFailed/);
    expect(sloTable().queryByText(/数据不足|slo\.status\.insufficient/)).not.toBeInTheDocument();
    expect(sloCards().queryByText(/数据不足|slo\.status\.insufficient/)).not.toBeInTheDocument();
    expect(getSLOComplianceMock).toHaveBeenCalledTimes(1);
  });

  it.each([
    ["no samples", { observed: 0, sampleCount: 0, errorBudgetRemainingPct: 0, burnRate1h: null, status: "insufficient_data" }, "—", "—", "数据不足"],
    ["50 samples", { observed: 1, sampleCount: 50, errorBudgetRemainingPct: 100, burnRate1h: 0, status: "insufficient_data" }, "—", "—", "数据不足"],
    ["a quiet past hour", { observed: 1, sampleCount: 200, errorBudgetRemainingPct: 100, burnRate1h: null, status: "healthy" }, "100.00%", "100%", "健康"],
    ["a real zero", { observed: 0, sampleCount: 100, errorBudgetRemainingPct: 0, burnRate1h: 99.9, status: "breached" }, "0.00%", "0%", "违反"],
  ])("shows threshold, observed value, budget and status for %s on the card and in the table", async (_label, result, observed, budget, status) => {
    getSLOComplianceMock.mockResolvedValue({
      sloId: 1, name: "prod availability", metricType: "success_rate", windowStart: "", windowEnd: "", threshold: 0.999, ...result,
    });
    render(<SLOPanel />);
    await screen.findAllByText("prod availability");
    expect(await sloTable().findByText(status)).toBeInTheDocument();
    const cells = sloTable().getAllByRole("cell");
    expect(cells.slice(2, 6).map((cell) => cell.textContent)).toEqual(["99.90%", observed, budget, status]);
    const card = screen.getByRole("list", { name: i18n.t("slo.tabSLO") });
    expect(Array.from(card.querySelectorAll("dd"), (value) => value.textContent)).toEqual(["99.90%", observed, budget]);
    expect(within(card).getByText(status)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the list visible when the summary fails and retries only the summary", async () => {
    summaryMock.mockRejectedValueOnce(new Error("private summary"));
    const user = userEvent.setup();
    render(<SLOPanel />);
    expect(await screen.findAllByText("prod availability")).toHaveLength(2);
    expect(sloTable().getByText("prod availability")).toBeInTheDocument();
    expect(sloCards().getByText("prod availability")).toBeInTheDocument();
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
    expect(await screen.findAllByText("prod availability")).toHaveLength(2);
    expect(sloTable().getByText("prod availability")).toBeInTheDocument();
    expect(sloCards().getByText("prod availability")).toBeInTheDocument();
    expect(summaryMock).toHaveBeenCalledTimes(1);
  });

  it("retries compliance without reloading the list", async () => {
    getSLOComplianceMock.mockRejectedValueOnce(new Error("private compliance"));
    const user = userEvent.setup();
    render(<SLOPanel />);
    await screen.findAllByRole("alert");
    expect(sloTable().getByRole("alert")).toHaveTextContent("合规数据加载失败");
    expect(sloCards().getByRole("alert")).toHaveTextContent("合规数据加载失败");
    expect(getSLOComplianceMock).toHaveBeenCalledTimes(1);
    await user.click(sloCards().getByRole("button", { name: "重试" }));
    expect(await sloTable().findByText("99.95%")).toBeInTheDocument();
    expect(sloCards().getByText("99.95%")).toBeInTheDocument();
    expect(listSLOsMock).toHaveBeenCalledTimes(1);
    expect(getSLOComplianceMock).toHaveBeenCalledTimes(2);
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
    await waitFor(() => expect(sloTable().getByText("prod availability")).toBeInTheDocument());
    const allButtons = screen.getAllByRole("button");
    expect(allButtons.length).toBeGreaterThan(0);
    await userEvent.click(allButtons[0]);
    await waitFor(() => {
      expect(screen.getByRole("dialog")).toBeInTheDocument();
    });
  });

  it("create dialog includes an accessible description", async () => {
    render(<SLOPanel />);
    await waitFor(() => expect(sloTable().getByText("prod availability")).toBeInTheDocument());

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
    await screen.findAllByText("prod availability");
    const edit = sloTable().getByRole("button", { name: i18n.t("common.edit") });
    await user.click(edit);
    await screen.findByRole("dialog", { name: i18n.t("slo.edit") });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(edit).toHaveFocus());
    expect(listSLOsMock).toHaveBeenCalledTimes(1);
    expect(summaryMock).toHaveBeenCalledTimes(1);
  });

  it.each([true, false])("restores edit focus after refresh (target removed: %s)", async (removed) => {
    const user = userEvent.setup();
    render(<SLOPanel />);
    await screen.findAllByText("prod availability");
    await user.click(sloTable().getByRole("button", { name: i18n.t("common.edit") }));
    await screen.findByRole("combobox", { name: i18n.t("escalation.tabTitle") });
    if (removed) listSLOsMock.mockResolvedValueOnce([]);
    await user.click(screen.getByRole("button", { name: i18n.t("slo.dialog.save") }));
    await waitFor(() => expect(updateSLOMock).toHaveBeenCalledTimes(1));
    await waitFor(() => {
      if (removed) {
        expect(screen.queryByText("prod availability")).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: i18n.t("slo.new") })).toHaveFocus();
      } else {
        expect(screen.getAllByRole("button", { name: i18n.t("common.edit") })).toContain(document.activeElement);
      }
    });
    expect(listSLOsMock).toHaveBeenCalledTimes(2);
    expect(summaryMock).toHaveBeenCalledTimes(2);
  });

  it("cancels replaced SLO reads and shows assessed and insufficient counts", async () => {
    summaryMock.mockResolvedValueOnce({ total: 1, healthy: 1, warning: 0, breached: 0, insufficient: 2 });
    const user = userEvent.setup();
    render(<SLOPanel />);
    expect(await screen.findByText(new RegExp(`${i18n.t("slo.summary.assessed")}: 1.*${i18n.t("slo.summary.insufficient")}: 2`))).toBeInTheDocument();
    await screen.findAllByText("prod availability");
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

  describe("responsive mobile cards and keyboard-scrollable desktop table", () => {
    const atMobileBreakpoint = (element: Element) => element.closest(".hidden") === null;
    const atDesktopBreakpoint = (element: Element) => element.closest(".md\\:hidden") === null;
    let isVisible: (element: Element) => boolean = atDesktopBreakpoint;

    beforeEach(() => {
      isVisible = atDesktopBreakpoint;
      Object.defineProperty(HTMLElement.prototype, "checkVisibility", {
        configurable: true,
        value(this: HTMLElement) {
          return isVisible(this);
        },
      });
    });

    afterEach(() => {
      delete (HTMLElement.prototype as Partial<HTMLElement>).checkVisibility;
    });

    it("renders aligned desktop columns in a focusable scroll region, readable mobile cards, and no duplicate IDs or dialogs", async () => {
      const user = userEvent.setup();
      const { container } = render(<SLOPanel />);
      await waitFor(() => expect(sloTable().getByText("99.95%")).toBeInTheDocument());

      const list = screen.getByRole("list", { name: i18n.t("slo.tabSLO") });
      const region = screen.getByRole("region", { name: i18n.t("slo.tabSLO") });
      expect(list).toHaveClass("md:hidden");
      expect(region).toHaveClass("hidden", "md:block", "overflow-x-auto");
      expect(region).toHaveAttribute("tabindex", "0");
      region.focus();
      expect(region).toHaveFocus();

      // Desktop visible variant hides mobile list; mobile visible variant hides desktop region.
      expect(region.checkVisibility()).toBe(true);
      expect(list.checkVisibility()).toBe(false);
      isVisible = atMobileBreakpoint;
      expect(list.checkVisibility()).toBe(true);
      expect(region.checkVisibility()).toBe(false);
      isVisible = atDesktopBreakpoint;

      // Desktop headers and cells share matching column alignment.
      const table = within(region).getByRole("table");
      const headers = Array.from(table.querySelectorAll<HTMLTableCellElement>("thead th"));
      const cells = Array.from(table.querySelectorAll<HTMLTableCellElement>("tbody tr:first-child td"));
      expect(headers).toHaveLength(7);
      expect(cells).toHaveLength(7);
      const expectedAlign = ["text-left", "text-left", "text-right", "text-right", "text-right", "text-left", "text-right"];
      headers.forEach((th, index) => {
        expect(th).toHaveAttribute("scope", "col");
        expect(th).toHaveClass(expectedAlign[index]);
        expect(cells[index]).toHaveClass(expectedAlign[index]);
      });
      expect(cells[2]).toHaveClass("tabular-nums");
      expect(cells[3]).toHaveClass("tabular-nums");
      expect(cells[4]).toHaveClass("tabular-nums");

      // Mobile card displays full SLO details without duplicating compliance requests.
      const cards = within(list);
      expect(cards.getByText("prod availability")).toBeInTheDocument();
      expect(cards.getByText("99.90%")).toBeInTheDocument();
      expect(cards.getByText("99.95%")).toBeInTheDocument();
      expect(cards.getByText("50%")).toBeInTheDocument();
      expect(getSLOComplianceMock).toHaveBeenCalledTimes(1);

      // Zero duplicate IDs across both mounted variants.
      const ids = Array.from(container.querySelectorAll("[id]")).map((el) => el.id);
      expect(new Set(ids).size).toBe(ids.length);

      // Opening edit from desktop and closing after switching to mobile restores focus to the visible mobile peer with a single dialog.
      const mobileEdit = cards.getByRole("button", { name: i18n.t("common.edit") });
      await user.click(sloTable().getByRole("button", { name: i18n.t("common.edit") }));
      expect(screen.getAllByRole("dialog")).toHaveLength(1);
      isVisible = atMobileBreakpoint;
      await user.keyboard("{Escape}");
      await waitFor(() => expect(mobileEdit).toHaveFocus());
    });
  });
});
