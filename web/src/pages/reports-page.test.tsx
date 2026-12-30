import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { ReportsPage } from "./reports-page";
import type { Report, ReportConfig } from "@/lib/api/reports-api";
import i18n from "@/i18n";
import { formatTime } from "@/lib/api/core";

const confirm = vi.hoisted(() => vi.fn().mockResolvedValue(true));

vi.mock("./reports-page.slo", () => ({
  SLOPanel: () => <div>SLO panel</div>,
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ token: "test-token", role: "admin" }),
}));

vi.mock("@/hooks/use-confirm", () => ({
  useConfirm: () => ({
    confirm,
    dialog: null,
  }),
}));

const listConfigs = vi.hoisted(() => vi.fn().mockResolvedValue([]));
const listReports = vi.hoisted(() => vi.fn().mockResolvedValue([]));
const deleteConfig = vi.hoisted(() => vi.fn().mockResolvedValue(undefined));
const generateNow = vi.hoisted(() => vi.fn().mockResolvedValue(undefined));

vi.mock("@/lib/api/reports-api", () => ({
  createReportsApi: () => ({
    listConfigs,
    listReports,
    deleteConfig,
    generateNow,
  }),
}));

const getIntegrations = vi.hoisted(() => vi.fn().mockResolvedValue([]));

vi.mock("@/lib/api/integrations-api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api/integrations-api")>(
    "@/lib/api/integrations-api",
  );
  return {
    ...actual,
    createIntegrationsApi: () => ({
      ...actual.createIntegrationsApi(),
      getIntegrations,
    }),
  };
});

describe("ReportsPage", () => {
  beforeEach(() => {
    listConfigs.mockReset();
    listConfigs.mockResolvedValue([]);
    listReports.mockReset();
    listReports.mockResolvedValue([]);
    deleteConfig.mockReset();
    deleteConfig.mockResolvedValue(undefined);
    generateNow.mockReset();
    generateNow.mockResolvedValue(undefined);
    confirm.mockReset().mockResolvedValue(true);
    getIntegrations.mockReset().mockResolvedValue([]);
  });

  afterEach(async () => {
    cleanup();
    await i18n.changeLanguage("zh");
  });

  function renderReportsPage(initialEntry = "/app/reports") {
    const router = createMemoryRouter(
      [{ path: "/app/reports", element: <ReportsPage /> }],
      { initialEntries: [initialEntry] }
    );
    return {
      router,
      ...render(<RouterProvider router={router} />),
    };
  }

  it("renders workbench header and defaults to the SLA tab panel", async () => {
    renderReportsPage();

    const heading = screen.getByRole("heading", { level: 1, name: "报告" });
    expect(heading).toBeInTheDocument();
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
    const tablist = screen.getByRole("tablist", { name: "报告视图" });
    expect(tablist).toBeInTheDocument();
    expect(heading.closest("header")?.contains(tablist)).toBe(false);
    expect(heading.compareDocumentPosition(tablist) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(screen.getAllByText("SLA 报告")).toHaveLength(1);
    expect(screen.getAllByText("SLO 目标")).toHaveLength(1);
    expect(screen.getByRole("tab", { name: "SLA 报告" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(
      screen.getByRole("tabpanel", { name: "SLA 报告" })
    ).toBeInTheDocument();
    expect(await screen.findByText("暂无报告配置")).toBeInTheDocument();
    expect(screen.getByText("SLA 报告配置")).toBeInTheDocument();
  });

  it("uses destructive tone for report config delete confirmation", async () => {
    listConfigs.mockResolvedValue([{ id: 1, name: "Daily backup", scopeType: "all", scopeValue: "", period: "weekly", cron: "0 8 * * 1", integrationIds: [], enabled: true }]);
    const user = userEvent.setup();
    renderReportsPage();
    await screen.findByText("Daily backup");
    await user.click(screen.getByRole("button", { name: i18n.t("reports.deleteConfig") }));
    expect(confirm).toHaveBeenCalledWith(expect.objectContaining({
      title: i18n.t("reports.deleteConfirm"),
      description: i18n.t("reports.deleteConfirmDesc"),
      tone: "destructive",
    }));
  });

  it("moves focus to the add-config fallback after an awaited delete removes the card", async () => {
    listConfigs.mockResolvedValue([{ id: 1, name: "Daily backup", scopeType: "all", scopeValue: "", period: "weekly", cron: "0 8 * * 1", integrationIds: [], enabled: true }]);
    let resolveDelete!: () => void;
    deleteConfig.mockImplementationOnce(() => new Promise<void>((resolve) => { resolveDelete = resolve; }));
    const user = userEvent.setup();
    renderReportsPage();

    await screen.findByText("Daily backup");
    const deleteButton = screen.getByRole("button", { name: i18n.t("reports.deleteConfig") });
    await user.click(deleteButton);
    await waitFor(() => expect(deleteConfig).toHaveBeenCalledWith("test-token", 1));

    // Simulate useConfirm having already restored focus to the delete button before the HTTP reply arrives.
    deleteButton.focus();
    await act(async () => {
      resolveDelete();
    });

    await waitFor(() => expect(screen.queryByText("Daily backup")).not.toBeInTheDocument());
    await waitFor(() => expect(screen.getByRole("button", { name: i18n.t("reports.addConfig") })).toHaveFocus());
  });

  it("moves focus to the add-config fallback when a failed delete hides the card actions", async () => {
    listConfigs.mockResolvedValue([{ id: 1, name: "Daily backup", scopeType: "all", scopeValue: "", period: "weekly", cron: "0 8 * * 1", integrationIds: [], enabled: true }]);
    let rejectDelete!: (error: Error) => void;
    deleteConfig.mockImplementationOnce(() => new Promise<void>((_, reject) => { rejectDelete = reject; }));
    const user = userEvent.setup();
    renderReportsPage();

    await screen.findByText("Daily backup");
    const deleteButton = screen.getByRole("button", { name: i18n.t("reports.deleteConfig") });
    await user.click(deleteButton);
    await waitFor(() => expect(deleteConfig).toHaveBeenCalledWith("test-token", 1));

    deleteButton.focus();
    await act(async () => {
      rejectDelete(new Error("unknown"));
    });

    await waitFor(() => expect(screen.queryByRole("button", { name: i18n.t("reports.deleteConfig") })).not.toBeInTheDocument());
    await waitFor(() => expect(screen.getByRole("button", { name: i18n.t("reports.addConfig") })).toHaveFocus());
  });

  it("does not steal focus after delete completes if the user already focused another control", async () => {
    listConfigs.mockResolvedValue([{ id: 1, name: "Daily backup", scopeType: "all", scopeValue: "", period: "weekly", cron: "0 8 * * 1", integrationIds: [], enabled: true }]);
    let resolveDelete!: () => void;
    deleteConfig.mockImplementationOnce(() => new Promise<void>((resolve) => { resolveDelete = resolve; }));
    const user = userEvent.setup();
    renderReportsPage();

    await screen.findByText("Daily backup");
    await user.click(screen.getByRole("button", { name: i18n.t("reports.deleteConfig") }));
    await waitFor(() => expect(deleteConfig).toHaveBeenCalledWith("test-token", 1));

    const refreshButton = screen.getByRole("button", { name: i18n.t("common.refresh") });
    refreshButton.focus();
    await act(async () => {
      resolveDelete();
    });

    await waitFor(() => expect(screen.queryByText("Daily backup")).not.toBeInTheDocument());
    expect(refreshButton).toHaveFocus();
  });

  it("retries a failed configuration read without showing an empty state", async () => {
    listConfigs.mockRejectedValueOnce(new Error("secret server detail")).mockResolvedValueOnce([]);
    const user = userEvent.setup();
    renderReportsPage();
    expect(await screen.findByRole("alert")).toHaveTextContent(i18n.t("reports.loadFailed"));
    expect(screen.queryByText("secret server detail")).not.toBeInTheDocument();
    expect(screen.queryByText(i18n.t("reports.emptyTitle"))).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: i18n.t("common.retry") }));
    expect(await screen.findByText(i18n.t("reports.emptyTitle"))).toBeInTheDocument();
  });

  it("retries history independently after a failed read without generating a report", async () => {
    listConfigs.mockResolvedValueOnce([{ id: 1, name: "History config", scopeType: "all", scopeValue: "", period: "weekly", cron: "0 8 * * 1", integrationIds: [], enabled: true }]);
    listReports.mockRejectedValueOnce(new Error("private detail")).mockResolvedValueOnce([]);
    const user = userEvent.setup();
    renderReportsPage();
    await screen.findByText("History config");
    await user.click(screen.getByRole("button", { name: i18n.t("reports.historyReports") }));
    expect(await screen.findByRole("alert")).toHaveTextContent(i18n.t("reports.loadFailed"));
    expect(screen.queryByText(i18n.t("reports.noReportsHint"))).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: i18n.t("common.retry") }));
    expect(await screen.findByText(i18n.t("reports.noReportsHint"))).toBeInTheDocument();
    expect(generateNow).not.toHaveBeenCalled();
  });

  it("confirms the target and notification impact before generating", async () => {
    listConfigs.mockResolvedValue([{ id: 1, name: "Daily backup", scopeType: "all", scopeValue: "", period: "weekly", cron: "0 8 * * 1", integrationIds: [], enabled: true }]);
    confirm.mockResolvedValueOnce(false);
    const user = userEvent.setup();
    renderReportsPage();
    await screen.findByText("Daily backup");
    await user.click(screen.getByRole("button", { name: i18n.t("reports.generateNow") }));
    expect(confirm).toHaveBeenCalledWith(expect.objectContaining({
      title: i18n.t("reports.generateConfirmTitle", { name: "Daily backup" }),
      description: i18n.t("reports.generateConfirmDesc"),
    }));
    expect(generateNow).not.toHaveBeenCalled();
  });

  it("keeps a pending or unknown generation locked across configuration refresh until history is reviewed", async () => {
    const cfg = { id: 1, name: "Daily backup", scopeType: "all", scopeValue: "", period: "weekly", cron: "0 8 * * 1", integrationIds: [], enabled: true };
    const report: Report = { id: 101, configId: 1, periodStart: "2026-03-01T00:00:00Z", periodEnd: "2026-03-07T23:59:59Z", totalRuns: 1, successRuns: 1, failedRuns: 0, successRate: 100, avgDurationMs: 1, topFailures: [], generatedAt: "2026-03-08T12:34:56Z", createdAt: "2026-03-08T12:34:56Z" };
    listConfigs.mockResolvedValue([cfg]);
    listReports.mockRejectedValueOnce(new Error("history failed")).mockResolvedValue([report]);
    let rejectGeneration!: (error: Error) => void;
    generateNow.mockImplementationOnce(() => new Promise((_, reject) => { rejectGeneration = reject; }));
    const user = userEvent.setup();
    renderReportsPage();
    await screen.findByText(cfg.name);
    await user.click(screen.getByRole("button", { name: i18n.t("reports.generateNow") }));
    await waitFor(() => expect(generateNow).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("tab", { name: i18n.t("slo.tabSLO") }));
    await user.click(screen.getByRole("tab", { name: i18n.t("slo.tabSLA") }));
    expect(screen.getByRole("button", { name: i18n.t("reports.generateNow") })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: i18n.t("common.refresh") }));
    await screen.findByText(cfg.name);
    expect(screen.getByRole("button", { name: i18n.t("reports.generateNow") })).toBeDisabled();
    await act(async () => rejectGeneration(new Error("unknown")));
    expect(await screen.findByText(i18n.t("reports.loadFailed"))).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: i18n.t("reports.generationAllowRetry") })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: i18n.t("common.refresh") }));
    await screen.findByText(cfg.name);
    expect(screen.getByRole("button", { name: i18n.t("reports.generateNow") })).toBeDisabled();
    expect(await screen.findByText(i18n.t("reports.generatedAt", { date: formatTime(report.generatedAt) }))).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: i18n.t("reports.generationAllowRetry") }));
    expect(screen.getByRole("button", { name: i18n.t("reports.generateNow") })).toBeEnabled();
    expect(generateNow).toHaveBeenCalledTimes(1);
  });

  it("keeps expanded history and restores the edit opener after Escape", async () => {
    const cfg = { id: 1, name: "Daily backup", scopeType: "all", scopeValue: "", period: "weekly", cron: "0 8 * * 1", integrationIds: [], enabled: true };
    listConfigs.mockResolvedValue([cfg]);
    const user = userEvent.setup();
    renderReportsPage();
    await screen.findByText(cfg.name);
    const history = screen.getByRole("button", { name: i18n.t("reports.historyReports") });
    await user.click(history);
    await screen.findByText(i18n.t("reports.noReportsHint"));
    const edit = screen.getByRole("button", { name: i18n.t("common.edit") });
    await user.click(edit);
    await screen.findByRole("dialog", { name: i18n.t("reportConfig.titleEdit") });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(edit).toHaveFocus());
    expect(history).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText(i18n.t("reports.noReportsHint"))).toBeInTheDocument();
    expect(listConfigs).toHaveBeenCalledTimes(1);
    expect(listReports).toHaveBeenCalledTimes(1);
  });

  it("switches to the SLO tab without losing tab semantics", async () => {
    const user = userEvent.setup();
    renderReportsPage();

    expect(await screen.findByText("暂无报告配置")).toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: "SLO 目标" }));

    expect(screen.getByRole("tab", { name: "SLO 目标" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(
      screen.getByRole("tabpanel", { name: "SLO 目标" })
    ).toBeInTheDocument();
    expect(screen.getByText("SLO panel")).toBeInTheDocument();
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
  });

  it("supports arrow-key navigation across report tabs", async () => {
    const user = userEvent.setup();
    renderReportsPage();

    expect(await screen.findByText("暂无报告配置")).toBeInTheDocument();

    screen.getByRole("tab", { name: "SLA 报告" }).focus();
    await user.keyboard("{ArrowRight}");

    expect(screen.getByRole("tab", { name: "SLO 目标" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(screen.getByText("SLO panel")).toBeInTheDocument();
  });

  it("preserves unrelated query params when switching report tabs", async () => {
    const user = userEvent.setup();
    const { router } = renderReportsPage("/app/reports?tab=sla&range=30d");

    expect(await screen.findByText("暂无报告配置")).toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: "SLO 目标" }));

    expect(router.state.location.search).toBe("?tab=slo&range=30d");
  });

  it("focuses scope and period from their labels and keeps the selected values", async () => {
    const pendingIntegrations: { (channels: string[]): void }[] = [];
    getIntegrations.mockReset();
    getIntegrations.mockImplementation(
      () =>
        new Promise((resolve) => {
          pendingIntegrations.push(resolve);
        }),
    );

    const user = userEvent.setup();
    renderReportsPage();

    expect(await screen.findByText(i18n.t("reports.emptyTitle"))).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: i18n.t("reports.addConfig") }));
    expect(
      await screen.findByRole("dialog", { name: i18n.t("reportConfig.title") }),
    ).toBeInTheDocument();

    const scopeName = i18n.t("reportConfig.scope");
    const periodName = i18n.t("reportConfig.period");

    await user.click(screen.getByText(scopeName));
    const scopeSelect = screen.getByRole("combobox", { name: scopeName });
    expect(scopeSelect).toBeInstanceOf(HTMLSelectElement);
    expect(scopeSelect).toHaveFocus();
    expect(scopeSelect).toHaveValue("all");

    await user.selectOptions(scopeSelect, i18n.t("reports.scopeLabels.tag"));
    expect(scopeSelect).toHaveValue("tag");

    await user.click(screen.getByText(periodName));
    const periodSelect = screen.getByRole("combobox", { name: periodName });
    expect(periodSelect).toBeInstanceOf(HTMLSelectElement);
    expect(periodSelect).toHaveFocus();
    expect(periodSelect).toHaveValue("weekly");

    await user.selectOptions(periodSelect, i18n.t("reports.periodLabels.monthly"));
    expect(periodSelect).toHaveValue("monthly");
    expect(scopeSelect).toHaveValue("tag");

    await act(async () => {
      for (const resolve of pendingIntegrations) {
        resolve([]);
      }
    });

    expect(await screen.findByText(i18n.t("reportConfig.channelsEmpty"))).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: scopeName })).toHaveValue("tag");
    expect(screen.getByRole("combobox", { name: periodName })).toHaveValue("monthly");
  });

  describe("recovery objectives in expanded report row", () => {
    const mockConfig: ReportConfig = {
      id: 1,
      name: "Weekly SLA Report",
      scopeType: "all",
      scopeValue: "",
      period: "weekly",
      cron: "0 8 * * 1",
      integrationIds: [],
      enabled: true,
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    };

    const createMockReport = (overrides: Partial<Report> = {}): Report => ({
      id: 101,
      configId: 1,
      periodStart: "2026-03-01T00:00:00Z",
      periodEnd: "2026-03-07T23:59:59Z",
      totalRuns: 20,
      successRuns: 19,
      failedRuns: 1,
      successRate: 95,
      avgDurationMs: 1200,
      topFailures: [],
      generatedAt: "2026-03-08T00:00:00Z",
      createdAt: "2026-03-08T00:00:00Z",
      ...overrides,
    });

    it("renders 0/true (Compliant) and 120/false (Non-compliant) with semantic status badges", async () => {
      const user = userEvent.setup();
      listConfigs.mockResolvedValueOnce([mockConfig]);
      listReports.mockResolvedValueOnce([
        createMockReport({
          actualRpoMinutes: 0,
          rpoCompliant: true,
          actualRtoMinutes: 120,
          rtoCompliant: false,
        }),
      ]);

      renderReportsPage();

      expect(await screen.findByText(mockConfig.name)).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: i18n.t("reports.historyReports") }));
      const rowButton = await screen.findByRole("button", { name: /2026-03/ });
      await user.click(rowButton);

      const rpoGroup = screen.getByRole("group", {
        name: i18n.t("reports.recoveryObjectives.actualRpo"),
      });
      const rtoGroup = screen.getByRole("group", {
        name: i18n.t("reports.recoveryObjectives.actualRto"),
      });

      // 0 / true -> displays 0, Compliant
      expect(within(rpoGroup).getByText(i18n.t("reports.recoveryObjectives.actualRpo"))).toBeInTheDocument();
      expect(within(rpoGroup).getByText("0")).toBeInTheDocument();
      expect(within(rpoGroup).getByText(i18n.t("reports.recoveryObjectives.compliant"))).toBeInTheDocument();
      expect(within(rpoGroup).queryByText(i18n.t("reports.recoveryObjectives.insufficientEvidence"))).not.toBeInTheDocument();
      expect(within(rpoGroup).getByText(i18n.t("reports.recoveryObjectives.rpoExplanation"))).toBeInTheDocument();

      // 120 / false -> displays 120, Non-compliant (no insufficient evidence because actual is present)
      expect(within(rtoGroup).getByText(i18n.t("reports.recoveryObjectives.actualRto"))).toBeInTheDocument();
      expect(within(rtoGroup).getByText("120")).toBeInTheDocument();
      expect(within(rtoGroup).getByText(i18n.t("reports.recoveryObjectives.nonCompliant"))).toBeInTheDocument();
      expect(within(rtoGroup).queryByText(i18n.t("reports.recoveryObjectives.insufficientEvidence"))).not.toBeInTheDocument();
      expect(within(rtoGroup).getByText(i18n.t("reports.recoveryObjectives.rtoExplanation"))).toBeInTheDocument();
    });

    it("renders null/false as Unknown, Non-compliant with insufficient evidence, and null/null as Unknown, Not assessed", async () => {
      const user = userEvent.setup();
      listConfigs.mockResolvedValueOnce([mockConfig]);
      listReports.mockResolvedValueOnce([
        createMockReport({
          actualRpoMinutes: null,
          rpoCompliant: false,
          actualRtoMinutes: null,
          rtoCompliant: null,
        }),
      ]);

      renderReportsPage();

      expect(await screen.findByText(mockConfig.name)).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: i18n.t("reports.historyReports") }));
      const rowButton = await screen.findByRole("button", { name: /2026-03/ });
      await user.click(rowButton);

      const rpoGroup = screen.getByRole("group", {
        name: i18n.t("reports.recoveryObjectives.actualRpo"),
      });
      const rtoGroup = screen.getByRole("group", {
        name: i18n.t("reports.recoveryObjectives.actualRto"),
      });

      // null / false -> displays Unknown, Non-compliant, and Insufficient evidence
      expect(within(rpoGroup).getByText(i18n.t("reports.recoveryObjectives.unknown"))).toBeInTheDocument();
      expect(within(rpoGroup).getByText(i18n.t("reports.recoveryObjectives.nonCompliant"))).toBeInTheDocument();
      expect(within(rpoGroup).getByText(i18n.t("reports.recoveryObjectives.insufficientEvidence"))).toBeInTheDocument();

      // null / null -> displays Unknown, Not assessed, no insufficient evidence
      expect(within(rtoGroup).getByText(i18n.t("reports.recoveryObjectives.unknown"))).toBeInTheDocument();
      expect(within(rtoGroup).getByText(i18n.t("reports.recoveryObjectives.notAssessed"))).toBeInTheDocument();
      expect(within(rtoGroup).queryByText(i18n.t("reports.recoveryObjectives.insufficientEvidence"))).not.toBeInTheDocument();
    });

    it("treats missing actual with true compliance as Unknown and Not assessed without success badge, and supports undefined", async () => {
      const user = userEvent.setup();
      listConfigs.mockResolvedValueOnce([mockConfig]);
      listReports.mockResolvedValueOnce([
        createMockReport({
          actualRpoMinutes: null,
          rpoCompliant: true,
          actualRtoMinutes: undefined,
          rtoCompliant: undefined,
        }),
      ]);

      renderReportsPage();

      expect(await screen.findByText(mockConfig.name)).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: i18n.t("reports.historyReports") }));
      const rowButton = await screen.findByRole("button", { name: /2026-03/ });
      await user.click(rowButton);

      const rpoGroup = screen.getByRole("group", {
        name: i18n.t("reports.recoveryObjectives.actualRpo"),
      });
      const rtoGroup = screen.getByRole("group", {
        name: i18n.t("reports.recoveryObjectives.actualRto"),
      });

      // null / true: MUST display Unknown and Not assessed; MUST NOT display success badge
      expect(within(rpoGroup).getByText(i18n.t("reports.recoveryObjectives.unknown"))).toBeInTheDocument();
      expect(within(rpoGroup).getByText(i18n.t("reports.recoveryObjectives.notAssessed"))).toBeInTheDocument();
      expect(within(rpoGroup).queryByText(i18n.t("reports.recoveryObjectives.compliant"))).not.toBeInTheDocument();
      expect(within(rpoGroup).queryByText(i18n.t("reports.recoveryObjectives.insufficientEvidence"))).not.toBeInTheDocument();

      // undefined / undefined: displays Unknown and Not assessed
      expect(within(rtoGroup).getByText(i18n.t("reports.recoveryObjectives.unknown"))).toBeInTheDocument();
      expect(within(rtoGroup).getByText(i18n.t("reports.recoveryObjectives.notAssessed"))).toBeInTheDocument();
      expect(within(rtoGroup).queryByText(i18n.t("reports.recoveryObjectives.compliant"))).not.toBeInTheDocument();
      expect(within(rtoGroup).queryByText(i18n.t("reports.recoveryObjectives.insufficientEvidence"))).not.toBeInTheDocument();
    });

    async function openHistory(report: Partial<Report>, config: Partial<ReportConfig> = {}) {
      listConfigs.mockResolvedValueOnce([{ ...mockConfig, ...config }]);
      listReports.mockResolvedValueOnce([createMockReport(report)]);
      const user = userEvent.setup();
      renderReportsPage();
      await screen.findByText(mockConfig.name);
      await user.click(screen.getByRole("button", { name: i18n.t("reports.historyReports") }));
      const row = await screen.findByRole("button", { name: /2026-03/ });
      await user.click(row);
      return row;
    }

    it.each([
      ["zh", "成功 19/20", "平均耗时 1200 ms", "成功率 95.0%", "标签：prod"],
      ["en", "19/20 succeeded", "Avg duration 1200 ms", "95.0% success", "Tag: prod"],
    ])("fills run counts, duration and tag into the %s copy", async (language, runs, duration, rate, tag) => {
      await i18n.changeLanguage(language);
      const row = await openHistory({}, { scopeType: "tag", scopeValue: "prod" });
      for (const text of [runs, duration, rate]) expect(row).toHaveTextContent(text);
      expect(screen.getByText(new RegExp(tag))).toBeInTheDocument();
      // One failed run without details is not "no failures".
      expect(screen.queryByText(i18n.t("reports.noFailures"))).not.toBeInTheDocument();
      expect(screen.getByText(i18n.t("reports.failuresNotListed", { count: 1 }))).toBeInTheDocument();
    });

    it("reports no sample for zero runs instead of a rate or duration", async () => {
      const row = await openHistory({ totalRuns: 0, successRuns: 0, failedRuns: 0, successRate: 0, avgDurationMs: 0 });
      expect(row).toHaveTextContent("成功 0/0");
      expect(row).toHaveTextContent("成功率无样本");
      expect(row).toHaveTextContent("平均耗时无样本");
      expect(row).not.toHaveTextContent("0 ms");
      expect(screen.getByText("暂无失败记录")).toBeInTheDocument();
    });

    it("keeps a measured 0 ms average when there were runs", async () => {
      const row = await openHistory({ totalRuns: 2, successRuns: 2, failedRuns: 0, successRate: 100, avgDurationMs: 0 });
      expect(row).toHaveTextContent("平均耗时 0 ms");
    });

    it("shows missing or contradictory figures as unknown, not as zero or no failures", async () => {
      const row = await openHistory({ totalRuns: null, successRuns: null, failedRuns: null, successRate: null, avgDurationMs: null, topFailures: null });
      expect(row).toHaveTextContent("成功 未知/未知");
      expect(row).toHaveTextContent("成功率未知");
      expect(row).toHaveTextContent("平均耗时未知");
      expect(screen.getByText("失败明细未知，不能据此判断没有失败。")).toBeInTheDocument();
      cleanup();
      expect(await openHistory({ totalRuns: 2, successRuns: 5, topFailures: [] })).toHaveTextContent("成功 未知/未知");
    });
  });
});
