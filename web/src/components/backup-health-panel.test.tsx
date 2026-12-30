import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import i18n, { setLanguage } from "@/i18n";
import { formatTime } from "@/lib/date-utils";
import { runAxe } from "@/test/a11y-helpers";
import type { BackupHealthData } from "@/types/domain";
import { BackupHealthPanel } from "./backup-health-panel";

const getBackupHealthMock = vi.fn();

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ token: "test-token" }),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    getBackupHealth: (...args: unknown[]) => getBackupHealthMock(...args),
  },
}));

const healthData: BackupHealthData = {
  generatedAt: "2026-05-17T01:00:00Z",
  staleNodes: [],
  degradedPolicies: [],
  healthTrend: [],
  recentRuns: [],
  summary: {
    totalNodes: 2,
    neverBackedUp: 0,
    stale48h: 0,
    policiesHealthy: 1,
    policiesDegraded: 0,
    successRate7d: null,
  },
};

function renderPanel() {
  return render(
    <MemoryRouter>
      <BackupHealthPanel />
    </MemoryRouter>,
  );
}

describe("BackupHealthPanel", () => {
  beforeEach(async () => {
    await setLanguage("zh");
    getBackupHealthMock.mockReset();
  });

  afterEach(async () => {
    cleanup();
    await setLanguage("zh");
  });

  it("renders honest unknown state when successRate7d is null instead of 100%", async () => {
    getBackupHealthMock.mockResolvedValue({
      ...healthData,
      healthTrend: [{ date: "2026-05-17", total: 0, success: 0, failed: 0, rate: null }],
    });

    renderPanel();

    expect(await screen.findByText("7日成功率")).toBeInTheDocument();
    const rateCard = screen.getByText("7日成功率").closest("[data-tone]");
    expect(rateCard).toHaveTextContent("—");
    expect(rateCard).toHaveTextContent("未知（近 7 天暂无执行记录）");
    expect(rateCard).not.toHaveTextContent("100");
    expect(rateCard).not.toHaveAttribute("data-tone", "success");
    expect(screen.getByText("近 7 天没有备份执行")).toBeInTheDocument();
    expect(screen.getByText("还没有备份执行记录")).toBeInTheDocument();
    expect(screen.queryByRole("img", { name: "近 7 天备份成功率趋势图" })).not.toBeInTheDocument();

    await act(async () => setLanguage("en"));
    await screen.findByText("7-day success rate");
    expect(screen.getByText("Unknown (no runs in 7d)")).toBeInTheDocument();
  });

  it("renders rounded percentage and tone when successRate7d has samples", async () => {
    getBackupHealthMock.mockResolvedValue({
      ...healthData,
      healthTrend: [{ date: "2026-05-17", total: 20, success: 18, failed: 2, rate: 90 }],
      summary: { ...healthData.summary, successRate7d: 90 },
    });

    renderPanel();

    expect(await screen.findByText("7日成功率")).toBeInTheDocument();
    const rateCard = screen.getByText("7日成功率").closest("[data-tone]");
    expect(rateCard).toHaveTextContent("90%");
    expect(rateCard).toHaveAttribute("data-tone", "warning");
  });

  it("separates days without runs from days with a 0% success rate", async () => {
    getBackupHealthMock.mockResolvedValue({
      ...healthData,
      healthTrend: [
        { date: "2026-05-16", total: 0, success: 0, failed: 0, rate: null },
        { date: "2026-05-17", total: 2, success: 0, failed: 2, rate: 0 },
      ],
    });

    renderPanel();

    const table = await screen.findByRole("table", { name: "近 7 天备份趋势" });
    expect(within(table).getByRole("row", { name: /2026-05-16/ })).toHaveTextContent("无执行");
    expect(within(table).getByRole("row", { name: /2026-05-17/ })).toHaveTextContent("0%");
  });

  it("explains the configured age limit and shows the reported failure streak", async () => {
    getBackupHealthMock.mockResolvedValue({
      ...healthData,
      staleThresholdHours: 24,
      degradedPolicies: [
        { policyId: 4, policyName: "nightly-db", consecutiveFailures: 5, lastFailedAt: "2026-05-17T00:10:00Z" },
      ],
    });

    renderPanel();

    expect(await screen.findByText("超24h未备份")).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupHealth.staleRule", { hours: 24 }))).toBeInTheDocument();
    expect(screen.getByText("nightly-db").parentElement).toHaveTextContent(
      `连续失败 5 次 · 最近失败 ${formatTime("2026-05-17T00:10:00Z")}`,
    );
  });

  it("lists recent runs with their own status, trigger, and log link", async () => {
    getBackupHealthMock.mockResolvedValue({
      ...healthData,
      healthTrend: [{ date: "2026-05-17", total: 2, success: 0, failed: 1, rate: 0 }],
      recentRuns: [
        {
          id: 12, taskId: 3, taskName: "nightly", nodeId: 7, nodeName: "node-a", status: "running",
          triggerType: "auto", startedAt: "2026-05-17T00:50:00Z", finishedAt: null, durationMs: null,
        },
        {
          id: 11, taskId: 3, taskName: "nightly", nodeId: 7, nodeName: "node-a", status: "failed",
          triggerType: "cron", startedAt: "2026-05-16T00:50:00Z", finishedAt: "2026-05-16T00:51:05Z", durationMs: 65_000,
        },
      ],
    });

    const { container } = renderPanel();

    const region = await screen.findByRole("region", { name: "最近备份执行" });
    const running = within(region).getByRole("row", { name: /#12/ });
    expect(within(running).getByRole("link", { name: "nightly #12" })).toHaveAttribute("href", "/app/logs?task=3&run=12");
    expect(running).toHaveTextContent("执行中");
    expect(running).toHaveTextContent("自动化规则");
    expect(within(running).getAllByRole("cell").slice(-2).map((cell) => cell.textContent)).toEqual(["—", "—"]);

    const failed = within(region).getByRole("row", { name: /#11/ });
    expect(failed).toHaveTextContent("失败");
    expect(failed).toHaveTextContent("定时");
    expect(within(failed).getAllByRole("cell").at(-1)).toHaveTextContent("1m 5s");

    const healthHeading = screen.getByRole("heading", { name: i18n.t("backupHealth.title") });
    const problemsHeading = screen.getByRole("heading", { name: /问题节点与策略/ });
    const recentRunsHeading = screen.getByRole("heading", { name: /最近备份执行/ });
    const trendHeading = screen.getByRole("heading", { name: /近 7 天备份趋势/ });
    expect(healthHeading.compareDocumentPosition(problemsHeading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(problemsHeading.compareDocumentPosition(recentRunsHeading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(recentRunsHeading.compareDocumentPosition(trendHeading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByText(i18n.t("backupHealth.scopeLabel"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupHealth.scopeNote"))).toBeInTheDocument();

    expect(await runAxe(container)).toHaveNoViolations();
  });

  it("retries health loading independently and guards duplicate clicks while pending", async () => {
    const user = userEvent.setup();
    let resolveRetry!: (value: BackupHealthData) => void;
    getBackupHealthMock
      .mockRejectedValueOnce(new Error("health offline"))
      .mockImplementationOnce(() => new Promise<BackupHealthData>((resolve) => {
        resolveRetry = resolve;
      }));

    const { container } = renderPanel();

    expect(await screen.findByText("health offline")).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupHealth.scopeLabel"))).toBeInTheDocument();
    const retryButton = screen.getByRole("button", { name: i18n.t("backupHealth.retry") });
    expect(await runAxe(container)).toHaveNoViolations();

    await user.click(retryButton);
    expect(retryButton).toHaveAttribute("aria-busy", "true");
    expect(retryButton).toHaveAttribute("aria-disabled", "true");
    await user.click(retryButton);
    expect(getBackupHealthMock).toHaveBeenCalledTimes(2);

    resolveRetry(healthData);
    expect(await screen.findByText("7日成功率")).toBeInTheDocument();
    expect(screen.queryByText("health offline")).not.toBeInTheDocument();
  });
});
