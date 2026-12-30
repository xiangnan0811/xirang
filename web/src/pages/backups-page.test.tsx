import "@testing-library/jest-dom/vitest";
import { StrictMode, useState } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Navigate, NavLink, Outlet, Route, Routes, createMemoryRouter, RouterProvider, useLocation, useNavigate } from "react-router-dom";
import i18n from "@/i18n";
import { ApiError } from "@/lib/api/core";
import { canonicalizeBackupLocation } from "@/lib/backup-navigation";

import { BackupsPage } from "./backups-page";
import { BackupsDataPage } from "./backups-page.data";
import { BackupsOverviewPage } from "./backups-page.overview";
import { BackupsRecoveryPage } from "./backups-page.recovery";
import type { BackupConfidenceData, BackupHealthData, StorageUsageData } from "@/types/domain";
import { buildAssetRows, recoveryPoint, repository } from "@/features/backup-assets/__tests__/test-utils";
import { BACKUP_ASSETS_PREFERENCES_KEY } from "@/features/backup-assets/backup-assets-preferences";
import { backupGaReadiness } from "@/test/backup-ga-fixtures";
import { NO_CAPABILITIES } from "@/test/mocks/backup-ga-readiness";
import { parseBackupAssetsRoute } from "@/features/backup-assets/backup-assets-route-state";

const filesSavedSearchId = "e".repeat(32);
const filesSearch = `?view=search&savedSearchId=${filesSavedSearchId}`;
const onboardingTitle = /No backup files to browse yet|还没有可浏览的备份文件/;
const browsableSourceNode = {
  nodeId: 7, displayName: "节点 A", backupSetCount: 1, retainedVersionCount: 1, latestRetainedAt: null,
  catalogCoverage: "complete", browseState: "browsable", unavailableReason: null,
};

const backupHealth: BackupHealthData = {
  summary: {
    totalNodes: 2,
    neverBackedUp: 0,
    stale48h: 0,
    policiesHealthy: 2,
    policiesDegraded: 0,
    successRate7d: 100,
  },
  staleNodes: [],
  degradedPolicies: [],
  healthTrend: [],
  recentRuns: [],
};

const storageUsage: StorageUsageData = {
  mountPoints: [],
  perNode: [],
};

const backupConfidence: BackupConfidenceData = {
  generatedAt: "2026-05-17T00:00:00Z",
  summary: {
    healthy: 0,
    warning: 0,
    atRisk: 0,
    insufficient: 1,
    total: 1,
  },
  items: [
    {
      id: "policy-1",
      scope: "policy",
      policyId: 1,
      policyName: "daily-policy",
      status: "insufficient",
      score: 72,
      reasons: [
        { code: "drill_missing", severity: "warning", message: "缺少恢复演练证据，不能证明备份可恢复" },
      ],
      evidence: [
        { type: "backup", status: "success", message: "最近备份执行状态 success", taskRunId: 10 },
        { type: "drill", status: "missing", message: "没有结构化恢复演练证据" },
      ],
      nextSteps: [
        { code: "run_restore_drill", label: "配置并执行一次恢复演练" },
      ],
      targets: [{ nodeId: 1, nodeName: "node-a" }],
    },
  ],
};

const {
  authRef,
  getBackupConfidenceMock,
  getBackupHealthMock,
  getStorageUsageMock,
  getRecoveryPointMock,
  getBackupAssetMock,
  preparePreviewSourceMock,
  issueTicketMock,
  listBackupAssetsMock,
  searchBackupAssetsMock,
  listBackupRepositoriesMock,
  listRecoveryPointsMock,
  listBackupFileSourceNodesMock,
  listBackupFileSourceSetsMock,
  listBackupFileSourceVersionsMock,
  resolveBackupFileSourceRecoveryPointMock,
  compareBackupFileSourceVersionsMock,
  getRecoveryPlanMock,
  getRecoveryJobMock,
  recoveryWriteMocks,
  verifyMountMock,
  listGuidedJobsMock,
  listGuidedNodesMock,
  assetsApi,
} = vi.hoisted(() => ({
  assetsApi: { getReadiness: vi.fn(), runInventory: vi.fn(), setEnabled: vi.fn() },
  authRef: {
    current: {
      token: "test-token" as string | null,
      role: "admin" as "admin" | "operator" | "viewer" | null,
      userId: 7,
      totpEnabled: true,
      authTransitioning: false,
      ensureStepUpProof: vi.fn(),
      clearStepUpProof: vi.fn(),
    },
  },
  getBackupConfidenceMock: vi.fn(),
  getBackupHealthMock: vi.fn(),
  getStorageUsageMock: vi.fn(),
  getRecoveryPointMock: vi.fn(),
  getBackupAssetMock: vi.fn(),
  preparePreviewSourceMock: vi.fn(),
  issueTicketMock: vi.fn(),
  listBackupAssetsMock: vi.fn(),
  searchBackupAssetsMock: vi.fn(),
  listBackupRepositoriesMock: vi.fn(),
  listRecoveryPointsMock: vi.fn(),
  listBackupFileSourceNodesMock: vi.fn(),
  listBackupFileSourceSetsMock: vi.fn(),
  listBackupFileSourceVersionsMock: vi.fn(),
  resolveBackupFileSourceRecoveryPointMock: vi.fn(),
  compareBackupFileSourceVersionsMock: vi.fn(),
  getRecoveryPlanMock: vi.fn(),
  getRecoveryJobMock: vi.fn(),
  recoveryWriteMocks: {
    createPlan: vi.fn(),
    preflight: vi.fn(),
    overrideSecurity: vi.fn(),
    authorizeWrite: vi.fn(),
    execute: vi.fn(),
    authorizeExactMirrorDelete: vi.fn(),
    getJobItems: vi.fn(),
    getJobResults: vi.fn(),
    cancelPlan: vi.fn(),
    cancelJob: vi.fn(),
    retainResults: vi.fn(),
    issueResultDownloadTicket: vi.fn(),
    cleanupResults: vi.fn(),
  },
  verifyMountMock: vi.fn(),
  listGuidedJobsMock: vi.fn(),
  listGuidedNodesMock: vi.fn(),
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => authRef.current,
}));

vi.mock("@/features/backup-assets/export-job-panel", () => ({
  ExportJobPanel: ({
    onRouteChange,
  }: {
    onRouteChange: (exportJobId: string | null, options: { replace: boolean }) => void;
  }) => (
    <div>
      <button type="button" onClick={() => onRouteChange("e".repeat(32), { replace: false })}>
        Synthetic push export
      </button>
      <button type="button" onClick={() => onRouteChange(null, { replace: true })}>
        Synthetic replace export
      </button>
    </div>
  ),
}));

vi.mock("@/features/backup-assets/private-network-content-transport-panel", () => ({
  PrivateNetworkContentTransportPanel: ({ token }: { token: string }) => (
    <section data-testid="private-network-content-transport">{token}</section>
  ),
}));

vi.mock("@/lib/api/backup-ga-api", async (importOriginal) => ({
  ...await importOriginal<typeof import("@/lib/api/backup-ga-api")>(),
  createBackupGaApi: () => assetsApi,
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    getBackupConfidence: getBackupConfidenceMock,
    getBackupHealth: getBackupHealthMock,
    getStorageUsage: getStorageUsageMock,
    getRecoveryPoint: getRecoveryPointMock,
    getBackupAsset: getBackupAssetMock,
    preparePreviewSource: preparePreviewSourceMock,
    issueTicket: issueTicketMock,
    listBackupAssets: listBackupAssetsMock,
    search: searchBackupAssetsMock,
    listBackupRepositories: listBackupRepositoriesMock,
    listRecoveryPoints: listRecoveryPointsMock,
    listBackupFileSourceNodes: listBackupFileSourceNodesMock,
    listBackupFileSourceSets: listBackupFileSourceSetsMock,
    listBackupFileSourceVersions: listBackupFileSourceVersionsMock,
    resolveBackupFileSourceRecoveryPoint: resolveBackupFileSourceRecoveryPointMock,
    compareBackupFileSourceVersions: compareBackupFileSourceVersionsMock,
    verifyMount: verifyMountMock,
  },
}));

vi.mock("@/lib/api/backup-recovery-api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/api/backup-recovery-api")>();
  return {
    ...actual,
    createBackupRecoveryApi: () => ({
      ...recoveryWriteMocks,
      getPlan: getRecoveryPlanMock,
      getControlledJob: async (_token: string, planId: string) => ({ status: "available", value: { planId, jobId: null } }),
      getJob: getRecoveryJobMock,
    }),
  };
});

vi.mock("@/lib/api/guided-recovery-history-api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/api/guided-recovery-history-api")>();
  return {
    ...actual,
    createGuidedRecoveryHistoryApi: () => ({ listJobs: listGuidedJobsMock, listNodes: listGuidedNodesMock }),
  };
});

vi.mock("recharts", () => ({
  Area: () => null,
  Bar: () => null,
  BarChart: ({ children }: { children: React.ReactNode }) => <svg>{children}</svg>,
  CartesianGrid: () => null,
  ComposedChart: ({ children }: { children: React.ReactNode }) => <svg>{children}</svg>,
  ResponsiveContainer: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  Tooltip: () => null,
  XAxis: () => null,
  YAxis: () => null,
}));

describe("BackupsPage", () => {
  beforeEach(() => {
    vi.unstubAllEnvs();
    window.localStorage.clear();
    authRef.current = { token: "test-token", role: "admin", userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };
    for (const mock of Object.values(assetsApi)) mock.mockReset();
    assetsApi.getReadiness.mockResolvedValue(backupGaReadiness());
    getBackupConfidenceMock.mockReset();
    getBackupHealthMock.mockReset();
    getStorageUsageMock.mockReset();
    getRecoveryPointMock.mockReset();
    getBackupAssetMock.mockReset();
    preparePreviewSourceMock.mockReset();
    preparePreviewSourceMock.mockResolvedValue({
      status: "available",
      value: recoveryPoint.catalog.status === "available"
        ? {
            ...recoveryPoint.catalog.value,
            generation: {
              id: "3".repeat(32),
              sequence: 1,
              state: "complete",
              startedAt: "2026-07-19T00:00:00Z",
              finishedAt: "2026-07-19T00:00:01Z",
              errorCode: "",
              correlationId: "",
            },
          }
        : recoveryPoint.catalog,
    });
    issueTicketMock.mockReset();
    listBackupAssetsMock.mockReset();
    searchBackupAssetsMock.mockReset();
    listBackupRepositoriesMock.mockReset();
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listRecoveryPointsMock.mockReset();
    listRecoveryPointsMock.mockResolvedValue({ items: [], nextCursor: null });
    listBackupFileSourceNodesMock.mockReset();
    listBackupFileSourceNodesMock.mockResolvedValue({ status: "available", value: { items: [], nextCursor: null } });
    listBackupFileSourceSetsMock.mockReset();
    listBackupFileSourceSetsMock.mockResolvedValue({ status: "available", value: { items: [], nextCursor: null } });
    listBackupFileSourceVersionsMock.mockReset();
    listBackupFileSourceVersionsMock.mockResolvedValue({ status: "available", value: { items: [], nextCursor: null } });
    resolveBackupFileSourceRecoveryPointMock.mockReset();
    compareBackupFileSourceVersionsMock.mockReset();
    resolveBackupFileSourceRecoveryPointMock.mockResolvedValue({
      status: "blocked",
      reason: { code: "unknown_internal_state", params: {} },
    });
    getRecoveryPlanMock.mockReset();
    getRecoveryJobMock.mockReset();
    for (const mock of Object.values(recoveryWriteMocks)) mock.mockReset();
    verifyMountMock.mockReset();
    listGuidedJobsMock.mockReset();
    listGuidedJobsMock.mockResolvedValue({ status: "available", value: { activeCount: 0, items: [], nextCursor: null } });
    listGuidedNodesMock.mockReset();
    listGuidedNodesMock.mockResolvedValue([]);
  });

  it("renders the page action without violating single-child Slot constraints", async () => {
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);

    renderBackups("/app/backups/overview");
    expect(await screen.findByRole("link", { name: /New backup task|新建备份任务/ })).toHaveAttribute("href", "/app/tasks");
    expect(await screen.findByText(/Backup Confidence|备份可信度/)).toBeInTheDocument();
    await waitFor(() => expect(document.getElementById("backup-assets-ga")).toBeInTheDocument());
    expect((await screen.findAllByText(/Insufficient proof|证据不足/)).length).toBeGreaterThan(0);
    expect(await screen.findByText(/Never backed up|从未备份/)).toBeInTheDocument();
  });

  it("mounts the private-network content control only for an authenticated Admin", async () => {
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);

    const admin = renderBackups("/app/backups/overview");
    expect(await screen.findByTestId("private-network-content-transport")).toHaveTextContent("test-token");
    admin.unmount();

    for (const role of ["operator", "viewer"] as const) {
      authRef.current = { token: "test-token", role, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };
      const page = renderBackups("/app/backups/overview");
      await screen.findByText(/Backup Confidence|备份可信度/);
      expect(screen.queryByTestId("private-network-content-transport")).not.toBeInTheDocument();
      page.unmount();
    }
  });

  it("leads the admin overview with next steps and keeps settings behind a closed disclosure", async () => {
    const user = userEvent.setup();
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);

    renderBackups("/app/backups/overview");

    const nextSteps = await screen.findByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(within(nextSteps).getByRole("link", { name: /Find backup files|查找备份文件/ }))
      .toHaveAttribute("href", "/app/backups/data");
    expect(within(nextSteps).getByRole("link", { name: /Restore activity|恢复记录/ }))
      .toHaveAttribute("href", "/app/backups/recovery");

    const confidence = await screen.findByText(/Backup Confidence|备份可信度/);
    const problems = await screen.findByRole("heading", { name: /Problem Nodes|问题节点与策略/ });
    const recentRuns = screen.getByRole("heading", { name: /Recent backup runs|最近备份执行/ });
    const trend = screen.getByRole("heading", { name: /7-Day Backup Trend|近 7 天备份趋势/ });
    const settings = screen.getByRole("region", { name: /Advanced settings|高级设置/ });
    const disclosure = settings.querySelector("details") as HTMLDetailsElement;
    expect(disclosure.open).toBe(false);
    expect(nextSteps.compareDocumentPosition(confidence) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(confidence.compareDocumentPosition(problems) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(problems.compareDocumentPosition(recentRuns) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(recentRuns.compareDocumentPosition(trend) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(trend.compareDocumentPosition(settings) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(settings).getByRole("heading", { level: 2, name: /Advanced settings|高级设置/ })).toBeInTheDocument();
    expect(within(settings).getByTestId("private-network-content-transport")).toHaveTextContent("test-token");
    await waitFor(() => expect(within(settings).getByRole("switch", { hidden: true })).toBeChecked());
    // The state itself is outside the closed disclosure and shares its single read.
    const service = screen.getByRole("region", { name: /Backup file service|备份文件服务/ });
    expect(settings).not.toContainElement(service);
    expect(service).toHaveTextContent(/Running|运行正常/);
    expect(assetsApi.getReadiness).toHaveBeenCalledTimes(1);

    await user.click(within(settings).getByText(/Advanced settings|高级设置/));
    expect(disclosure.open).toBe(true);
    expect(listGuidedJobsMock).toHaveBeenCalledWith("test-token", expect.objectContaining({ status: "active", limit: 1 }));
    expectNoBackupDataRequests();
    expectNoRecoveryWrites();
  });

  it.each([
    ["configured off", ["recovery"]],
    ["not working", []],
  ])("asks for no restores while recovery is %s, but keeps the Recovery entry", async (_label, optionalDisabled) => {
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);
    assetsApi.getReadiness.mockResolvedValue(backupGaReadiness({
      capabilities: { ...backupGaReadiness().capabilities, recovery: false }, optional_disabled: optionalDisabled,
    }));

    renderBackups("/app/backups/overview");

    const nextSteps = await screen.findByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(await within(nextSteps).findByText(/New restores cannot be started|目前不能开始新的恢复/)).toBeInTheDocument();
    expect(within(nextSteps).getByRole("link", { name: /Restore activity|恢复记录/ }))
      .toHaveAttribute("href", "/app/backups/recovery");
    expect(listGuidedJobsMock).not.toHaveBeenCalled();
  });

  it("counts the admin's in-progress restores on the overview Recovery entry", async () => {
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);
    listGuidedJobsMock.mockResolvedValue({ status: "available", value: { activeCount: 2, items: [], nextCursor: null } });

    renderBackups("/app/backups/overview");

    const nextSteps = await screen.findByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(within(nextSteps).getByRole("link", { name: /Restore activity|恢复记录/ }))
      .toHaveAttribute("href", "/app/backups/recovery");
    expect(await within(nextSteps).findByRole("link", { name: /2 restoring|2 项恢复中/ }))
      .toHaveAttribute("href", "/app/backups/recovery#recovery-active");
    expectNoRecoveryWrites();
  });

  it("links the only in-progress restore straight to its detail from the overview", async () => {
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);
    const planId = "1".repeat(32);
    const jobId = "6".repeat(32);
    listGuidedJobsMock.mockResolvedValue({
      status: "available",
      value: {
        activeCount: 1,
        nextCursor: null,
        items: [{
          jobId, planId, recoveryPointId: recoveryPoint.id, targetNodeId: 9, state: "running",
          phase: "awaiting_files", createdAt: Date.parse("2026-12-12T15:20:52Z"),
          updatedAt: Date.parse("2026-12-12T15:21:00Z"), estimatedBytes: 4096, totalItems: 7, completedItems: 2,
          bytesWritten: 1024, filesPublished: false, startRequested: true, destination: "kuma-restored",
          absoluteDestination: null, taskId: 7, taskName: "Kuma", nodeName: "nas-east", failureCode: null,
          guidedReadiness: null,
        }],
      },
    });

    renderBackups("/app/backups/overview");

    const nextSteps = await screen.findByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(await within(nextSteps).findByRole("link", { name: /1 restoring|1 项恢复中/ }))
      .toHaveAttribute("href", `/app/backups/recovery?planId=${planId}&jobId=${jobId}&guided=1`);
  });

  it("returns to the same Files view from the Overview action", async () => {
    const user = userEvent.setup();
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);
    const fileView = "/app/backups/data?layout=grid";
    renderBackups(fileView);

    await user.click(screen.getByRole("tab", { name: /Overview|概览/ }));
    const browse = await screen.findByRole("link", { name: /Find backup files|查找备份文件/ });
    await user.click(browse);

    expect(screen.getByTestId("backups-location").textContent).toBe(fileView);
  });

  it.each([
    ["#backup-assets-settings"],
    ["#backup-assets-content-transport"],
  ])("opens the admin settings disclosure for the %s deep link", async (hash) => {
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);

    renderBackups(`/app/backups/overview${hash}`);

    const settings = await screen.findByRole("region", { name: /Advanced settings|高级设置/ });
    expect((settings.querySelector("details") as HTMLDetailsElement).open).toBe(true);
  });

  it("offers operators browsing only and viewers no file or recovery actions from the overview", async () => {
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);

    authRef.current = { ...authRef.current, token: "operator-token", role: "operator" };
    const operator = renderBackups("/app/backups/overview#backup-assets-ga");
    const operatorSteps = await screen.findByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(screen.getByRole("link", { name: /New backup task|新建备份任务/ })).toHaveAttribute("href", "/app/tasks");
    expect(within(operatorSteps).getAllByRole("link").map((link) => link.getAttribute("href")))
      .toEqual(["/app/backups/data"]);
    expect(within(operatorSteps).getByText(/administrator|管理员/)).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /Advanced settings|高级设置/ })).not.toBeInTheDocument();
    operator.unmount();

    authRef.current = { ...authRef.current, token: "viewer-token", role: "viewer" };
    const viewer = renderBackups("/app/backups/overview");
    const viewerSteps = await screen.findByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(screen.queryByRole("link", { name: /New backup task|新建备份任务/ })).not.toBeInTheDocument();
    expect(within(viewerSteps).queryAllByRole("link")).toHaveLength(0);
    expect(listGuidedJobsMock).not.toHaveBeenCalled();
    expect(screen.queryAllByRole("link").every((link) => {
      const href = link.getAttribute("href") ?? "";
      return !href.startsWith("/app/backups/data") && !href.startsWith("/app/backups/recovery?");
    })).toBe(true);
    expect(screen.queryByRole("region", { name: /Advanced settings|高级设置/ })).not.toBeInTheDocument();
    expectNoBackupDataRequests();
    viewer.unmount();

    authRef.current = { ...authRef.current, token: null, role: null };
    renderBackups("/app/backups/overview");
    await screen.findByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(screen.queryByRole("link", { name: /New backup task|新建备份任务/ })).not.toBeInTheDocument();
  });

  it("demo 模式无 token 时展示 mock 可信路径和故障路径", async () => {
    vi.stubEnv("VITE_ENABLE_DEMO_MODE", "true");
    authRef.current = { token: null, role: null, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };

    renderBackups("/app/backups/overview");

    expect(await screen.findByText("核心 MySQL 增量（演示） · 北京主库-1")).toBeInTheDocument();
    expect(await screen.findByText("消息队列快照（演示故障） · 天津网关-2")).toBeInTheDocument();
    expect(screen.getByText(/演示故障：SSH Key 已过期/)).toBeInTheDocument();
    expect(getBackupConfidenceMock).not.toHaveBeenCalled();
  });

  it("redirects the backups index to Files with replace semantics", async () => {
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);

    renderBackups("/app/backups");

    expect(await screen.findByTestId("backups-location")).toHaveTextContent(
      "/app/backups/data"
    );
    expect(await screen.findByRole("heading", { name: /^(Files|文件)$/ })).toBeInTheDocument();
  });

  it("renders one route tablist with mounted tabpanels and the active data panel", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    listBackupFileSourceNodesMock.mockResolvedValue({ status: "available", value: { items: [browsableSourceNode], nextCursor: null } });

    renderBackups("/app/backups/data");

    const tablist = await screen.findByRole("tablist", { name: /Backup views|备份视图/ });
    expect(tablist).toBeInTheDocument();
    expect(tablist).toHaveClass("min-h-11");
    expect(within(tablist).getAllByRole("tab").map((tab) => tab.textContent)).toEqual(["概览", "文件", "恢复记录"]);
    expect(within(tablist).getAllByRole("tab").every((tab) => tab.className.includes("min-h-11"))).toBe(true);
    expect(screen.getByRole("tab", { name: /Overview|概览/ })).toHaveAttribute("aria-selected", "false");
    expect(screen.getByRole("tab", { name: /Files|文件/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tab", { name: /Restore activity|恢复记录/ })).toHaveAttribute("aria-selected", "false");
    expect(screen.getAllByRole("tabpanel", { hidden: true })).toHaveLength(3);
    expect(screen.getByRole("tabpanel", { name: /Files|文件/ })).not.toHaveAttribute("hidden");
    expect(screen.getByRole("heading", { name: /^(Files|文件)$/ })).toBeInTheDocument();
    expect(await screen.findByRole("region", { name: /File results|文件结果/ })).toBeInTheDocument();
  });

  it("does not request backup health on Files or Recovery", async () => {
    const user = userEvent.setup();
    renderBackups("/app/backups/data");

    expect(await screen.findByRole("tab", { name: /Files|文件/ })).toHaveAttribute("aria-selected", "true");
    expect(getBackupHealthMock).not.toHaveBeenCalled();

    await user.click(screen.getByRole("tab", { name: /Restore activity|恢复记录/ }));
    expect(await screen.findByRole("tab", { name: /Restore activity|恢复记录/ })).toHaveAttribute("aria-selected", "true");
    expect(getBackupHealthMock).not.toHaveBeenCalled();
  });

  it("keeps a blocked file-source projection out of the searchable workspace", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    listBackupFileSourceNodesMock.mockRejectedValue(new Error("synthetic source unavailable"));

    renderBackups("/app/backups/data");

    expect(await screen.findByText(/The file source is currently unavailable|文件来源当前不可用/)).toBeInTheDocument();
    expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /File results|文件结果/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: onboardingTitle })).not.toBeInTheDocument();
  });

  it("explains to an administrator why files cannot be browsed and reloads the sources once they can", async () => {
    const user = userEvent.setup();
    listBackupFileSourceNodesMock.mockRejectedValueOnce(new ApiError(503, "unavailable", {
      data: { reason: { code: "feature_disabled", params: {} } },
    }));
    assetsApi.getReadiness.mockResolvedValueOnce(backupGaReadiness({
      state: "disabled", requested: false, source: "db", capabilities: NO_CAPABILITIES, actions: ["enable"],
    }));
    assetsApi.setEnabled.mockResolvedValue(undefined);
    renderBackups("/app/backups/data");

    const notice = await screen.findByTestId("backup-assets-status-notice");
    expect(notice).toHaveAttribute("data-state", "disabled");
    expect(screen.queryByRole("region", { name: /^(File source|文件来源)$/ })).not.toBeInTheDocument();
    listBackupFileSourceNodesMock.mockResolvedValue({ status: "available", value: { items: [browsableSourceNode], nextCursor: null } });
    await user.click(within(notice).getByRole("button", { name: /Turn on|开启/ }));

    expect(assetsApi.setEnabled).toHaveBeenCalledWith("test-token", true);
    expect(await screen.findByRole("region", { name: /^(File source|文件来源)$/ })).toBeInTheDocument();
    expect(screen.queryByTestId("backup-assets-status-notice")).not.toBeInTheDocument();
  });

  it("tells an operator to ask an administrator without reading or offering the service controls", async () => {
    authRef.current = { ...authRef.current, token: "operator-token", role: "operator" };
    listBackupFileSourceNodesMock.mockRejectedValue(new ApiError(503, "unavailable", {
      data: { reason: { code: "feature_disabled", params: {} } },
    }));
    renderBackups("/app/backups/data");

    expect(await screen.findByText(/Contact an administrator|请联系管理员/)).toBeInTheDocument();
    expect(assetsApi.getReadiness).not.toHaveBeenCalled();
    expect(screen.queryByRole("link", { name: /View service status|查看服务状态/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Turn on|开启|Check again|重新检查/ })).not.toBeInTheDocument();
  });

  it("replaces an empty ordinary Files entry with admin onboarding links", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    const user = userEvent.setup();
    renderBackups("/app/backups/data");

    const heading = await screen.findByRole("heading", { name: onboardingTitle });
    const onboarding = heading.parentElement as HTMLElement;
    expect(within(onboarding).getByText(/View backup files|「查看备份文件」/)).toBeInTheDocument();
    expect(within(onboarding).getByRole("link", { name: /View service status|查看服务状态/ }))
      .toHaveAttribute("href", "/app/backups/overview#backup-assets-ga");
    expect(within(onboarding).queryByRole("link", { name: /Return to overview|返回概览/ })).not.toBeInTheDocument();
    expect(within(onboarding).getByRole("button", { name: /File processing progress|文件处理进度/ })).toBeEnabled();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByText(/Loading file processing progress|正在加载文件处理进度/)).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/^(Node|节点)$/)).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /^(File source|文件来源)$/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /File results|文件结果/ })).not.toBeInTheDocument();
    expect(screen.queryByText(/No authorized nodes have retained backup versions|没有可访问且保留了备份版本的节点/)).not.toBeInTheDocument();

    const tasks = within(onboarding).getByRole("link", { name: /Go to Tasks|前往任务/ });
    expect(tasks).toHaveAttribute("href", "/app/tasks");
    await user.click(tasks);
    expect(screen.getByTestId("backups-location")).toHaveTextContent("/app/tasks");
    expectNoRecoveryWrites();
  });

  it("offers operators only the overview from empty Files onboarding", async () => {
    authRef.current = { ...authRef.current, token: "operator-token", role: "operator" };
    getBackupHealthMock.mockResolvedValue(backupHealth);
    renderBackups("/app/backups/data");

    const heading = await screen.findByRole("heading", { name: onboardingTitle });
    const onboarding = heading.parentElement as HTMLElement;
    expect(within(onboarding).getByText(/administrator|管理员/)).toBeInTheDocument();
    expect(within(onboarding).getByRole("link", { name: /Return to overview|返回概览/ }))
      .toHaveAttribute("href", "/app/backups/overview");
    expect(within(onboarding).getAllByRole("link")).toHaveLength(1);
    expect(screen.queryByRole("button", { name: /File processing progress|文件处理进度/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Go to Tasks|前往任务/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /View service status|查看服务状态/ })).not.toBeInTheDocument();
  });

  it("waits for a conclusive source list before offering onboarding", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    listBackupFileSourceNodesMock.mockReturnValue(new Promise(() => {}));
    renderBackups("/app/backups/data");

    expect(await screen.findByText(/Loading authorized file sources|正在加载可访问的文件来源/)).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: onboardingTitle })).not.toBeInTheDocument();
  });

  it.each([
    ["task deep link", "/app/backups/data?taskId=7"],
    ["repository lifecycle", "/app/backups/data?view=repositories"],
    ["search", "/app/backups/data?view=search"],
    ["favorite filter", "/app/backups/data?favorite=true"],
  ])("keeps the existing source controls for an empty %s", async (_label, route) => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    renderBackups(route);

    expect(await screen.findByText(/No authorized nodes have retained backup versions|没有可访问且保留了备份版本的节点/)).toBeInTheDocument();
    expect(screen.getByLabelText(/^(Node|节点)$/)).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: onboardingTitle })).not.toBeInTheDocument();
  });

  it("compares two offline recovery points from the version area while the Files workspace is absent", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    const backupSetId = "c".repeat(32);
    const offline = { code: "repository_offline" as const, params: {} };
    const offlineVersion = (id: string, capturedAt: string) => ({
      recoveryPointId: id, repositoryId: repository.id, producingTaskId: 7, capturedAt, committedAt: capturedAt,
      createdAt: capturedAt, lifecycleState: "committed", catalogCoverage: "complete", browseState: "unavailable",
      unavailableReason: offline, comparisonState: "eligible", contentAvailability: { available: false, reason: offline },
      entryCount: 1, logicalBytes: 1, permissions: { list: true, preview: false, download: false },
    });
    const newer = offlineVersion("d".repeat(32), "2026-08-28T00:00:00.000Z");
    const older = offlineVersion("f".repeat(32), "2026-08-27T00:00:00.000Z");
    listBackupFileSourceNodesMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{ nodeId: 3, displayName: "节点", backupSetCount: 1, retainedVersionCount: 2, latestRetainedAt: null, catalogCoverage: "complete", browseState: "unavailable", unavailableReason: offline }],
        nextCursor: null,
      },
    });
    listBackupFileSourceSetsMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{ backupSetId, nodeId: 3, displayLabel: "每日", lineageKind: "task", versionCount: 2, latestRetainedAt: null, catalogCoverage: "complete", browseState: "unavailable", unavailableReason: offline }],
        nextCursor: null,
      },
    });
    listBackupFileSourceVersionsMock.mockResolvedValue({ status: "available", value: { items: [newer, older], nextCursor: null } });
    compareBackupFileSourceVersionsMock.mockResolvedValue({
      status: "available",
      value: {
        baseRecoveryPointId: older.recoveryPointId,
        compareRecoveryPointId: newer.recoveryPointId,
        baseContentAvailability: { available: false, reason: offline },
        compareContentAvailability: { available: false, reason: offline },
        items: [],
        nextCursor: null,
      },
    });
    const user = userEvent.setup();
    renderBackups(`/app/backups/data?nodeId=3&backupSetId=${backupSetId}&recoveryPointId=${older.recoveryPointId}`);

    const entry = await screen.findByRole("button", { name: /Compare recovery points|比较恢复点/ });
    await waitFor(() => expect(entry).toBeEnabled());
    await waitFor(() => expect(screen.getByLabelText(/^(Version|版本)$/)).toHaveValue(older.recoveryPointId));
    expect(screen.queryByRole("region", { name: /File results|文件结果/ })).not.toBeInTheDocument();
    expect(screen.getByText(/Check the backup storage connection|检查备份存储连接/)).toBeInTheDocument();
    const nodeReads = listBackupFileSourceNodesMock.mock.calls.length;
    await user.click(screen.getByRole("button", { name: /^(Check again|重新检查)$/ }));
    await waitFor(() => expect(listBackupFileSourceNodesMock.mock.calls.length).toBeGreaterThan(nodeReads));
    await waitFor(() => expect(screen.getByLabelText(/^(Version|版本)$/)).toHaveValue(older.recoveryPointId));
    await waitFor(() => expect(screen.getByRole("button", { name: /Compare recovery points|比较恢复点/ })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: /Compare recovery points|比较恢复点/ }));
    const dialog = await screen.findByRole("dialog", { name: /Compare recovery points|比较恢复点/ });
    expect(within(dialog).getByLabelText(/Base recovery point|基准恢复点/)).toHaveValue(older.recoveryPointId);
    await user.selectOptions(within(dialog).getByLabelText(/Comparison recovery point|对照恢复点/), newer.recoveryPointId);
    await user.click(within(dialog).getByRole("button", { name: /Run comparison|运行比较/ }));

    expect(await within(dialog).findByText(/No differences were reported|未报告差异/)).toBeInTheDocument();
    expect(within(dialog).getAllByText(/Content offline|内容离线/).length).toBeGreaterThanOrEqual(2);
    expect(compareBackupFileSourceVersionsMock).toHaveBeenCalledWith("test-token", backupSetId, expect.objectContaining({
      baseRecoveryPointId: older.recoveryPointId,
      compareRecoveryPointId: newer.recoveryPointId,
    }));
  });

  it("issues one automatic safe preview when a generic-MIME file is activated", async () => {
    Object.defineProperty(HTMLElement.prototype, "getBoundingClientRect", {
      configurable: true,
      value: () => ({
        x: 0,
        y: 0,
        top: 0,
        left: 0,
        right: 1024,
        bottom: 640,
        width: 1024,
        height: 640,
        toJSON: () => ({}),
      }) as DOMRect,
    });
    Object.defineProperties(HTMLElement.prototype, {
      offsetHeight: { configurable: true, get: () => 640 },
      offsetWidth: { configurable: true, get: () => 1024 },
      clientHeight: { configurable: true, get: () => 640 },
      clientWidth: { configurable: true, get: () => 1024 },
    });
    getBackupHealthMock.mockResolvedValue(backupHealth);
    const backupSetId = "c".repeat(32);
    const row = buildAssetRows(2)[1];
    const asset = { ...row.asset, mimeType: "application/octet-stream" };
    const genericRow = { ...row, asset };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: recoveryPoint });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: asset }],
      nextCursor: null,
    });
    getBackupAssetMock.mockResolvedValue({ status: "available", value: asset });
    listBackupFileSourceNodesMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{ nodeId: 3, displayName: "节点", backupSetCount: 1, retainedVersionCount: 1, latestRetainedAt: null, catalogCoverage: "complete", browseState: "browsable", unavailableReason: null }],
        nextCursor: null,
      },
    });
    listBackupFileSourceSetsMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{ backupSetId, nodeId: 3, displayLabel: "每日", lineageKind: "task", versionCount: 1, latestRetainedAt: null, catalogCoverage: "complete", browseState: "browsable", unavailableReason: null }],
        nextCursor: null,
      },
    });
    listBackupFileSourceVersionsMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{
          recoveryPointId: recoveryPoint.id,
          repositoryId: repository.id,
          producingTaskId: 7,
          capturedAt: recoveryPoint.capturedAt,
          committedAt: recoveryPoint.committedAt,
          createdAt: recoveryPoint.createdAt,
          lifecycleState: "committed",
          catalogCoverage: "complete",
          browseState: "browsable",
          unavailableReason: null,
          contentAvailability: { available: true, reason: null },
          entryCount: 1,
          logicalBytes: asset.size,
          permissions: { list: true, preview: false, download: false },
        }],
        nextCursor: null,
      },
    });
    issueTicketMock.mockResolvedValue({
      status: "available",
      value: {
        schemaVersion: 1,
        action: "preview",
        assetRef: asset.ref,
        renderer: "plain_text",
        profile: "text_v2",
        contentUrl: "/api/v1/backup-assets/content/synthetic",
        method: "GET",
        contentType: "text/plain; charset=utf-8",
        disposition: "inline",
        range: { supported: false, maxBytes: 262_144 },
        classification: "ordinary",
        expiresAt: "2026-08-27T12:00:00.000Z",
        truncated: false,
      },
    });

    const route = `/app/backups/data?nodeId=3&backupSetId=${backupSetId}&repositoryId=${repository.id}&taskId=7&recoveryPointId=${recoveryPoint.id}`;
    const user = userEvent.setup();
    renderBackups(route, undefined, { strict: true });

    await waitFor(() => expect(listBackupAssetsMock).toHaveBeenCalled());
    await user.click(await screen.findByRole("button", { name: new RegExp(`(?:Open file or directory|打开文件或目录) ${genericRow.asset.name}`) }));

    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(1));
    expect(issueTicketMock).toHaveBeenCalledWith(
      "test-token",
      genericRow.ref,
      expect.objectContaining({
        schemaVersion: 1,
        action: "preview",
        previewIntent: "safePreviewV1",
        signal: expect.any(AbortSignal),
      }),
    );
    expect(issueTicketMock.mock.calls[0]?.[2]).not.toHaveProperty("renderer");
    expect(issueTicketMock.mock.calls[0]?.[2]).not.toHaveProperty("profile");
    expect(screen.queryByRole("button", { name: /Load preview|加载预览/ })).not.toBeInTheDocument();
  });

  it("passes the authenticated role and token only through the data-page processing boundary", async () => {
    Object.defineProperty(window, "innerWidth", { configurable: true, value: 1440 });
    getBackupHealthMock.mockResolvedValue(backupHealth);
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    const route = `/app/backups/data?repositoryId=${repository.id}`;
    const adminPage = renderBackups(route);

    expect(await screen.findByRole("button", { name: /File processing progress|文件处理进度/ })).toBeInTheDocument();
    adminPage.unmount();

    authRef.current = {
      token: "operator-token",
      role: "operator",
      userId: 7,
      totpEnabled: true,
      authTransitioning: false,
      ensureStepUpProof: vi.fn(),
      clearStepUpProof: vi.fn(),
    };
    renderBackups(route);
    expect(await screen.findByRole("region", { name: /File results|文件结果/ })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /File processing progress|文件处理进度/ })).not.toBeInTheDocument();
  });

  it("pushes a new export handle, restores it with Back, and replace-dismisses it", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getStorageUsageMock.mockResolvedValue(storageUsage);
    const originalJobId = "d".repeat(32);
    const originalRoute = `/app/backups/data?exportJobId=${originalJobId}`;
    const user = userEvent.setup();
    renderBackups(["/app/backups/overview", originalRoute], 1);

    await user.click(await screen.findByRole("button", { name: "Synthetic push export" }));
    await waitFor(() => expect(screen.getByTestId("backups-location")).toHaveTextContent(
      `/app/backups/data?exportJobId=${"e".repeat(32)}`,
    ));

    fireEvent.click(screen.getByTestId("backups-history-back"));
    await waitFor(() => expect(screen.getByTestId("backups-location")).toHaveTextContent(originalRoute));

    await user.click(await screen.findByRole("button", { name: "Synthetic replace export" }));
    await waitFor(() => expect(screen.getByTestId("backups-location")).toHaveTextContent("/app/backups/data"));

    fireEvent.click(screen.getByTestId("backups-history-back"));
    await waitFor(() => expect(screen.getByTestId("backups-location")).toHaveTextContent("/app/backups/overview"));
  });

  it("replace-clears an incompatible export handle on primary source change so Back cannot reopen it", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getStorageUsageMock.mockResolvedValue(storageUsage);
    const replacementRepository = {
      ...repository,
      id: "e".repeat(32),
      displayName: "Synthetic Replacement Repository",
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [
        { status: "available", value: repository },
        { status: "available", value: replacementRepository },
      ],
      nextCursor: null,
    });
    // The node control renders disabled with no node options until the source list arrives; hold that response
    // so the test selects only after it settles. The ES2022 lib configured for web/ has no Promise.withResolvers.
    let resolveSourceNodes!: (value: unknown) => void;
    listBackupFileSourceNodesMock.mockReturnValue(new Promise((resolve) => { resolveSourceNodes = resolve; }));
    const exportJobId = "d".repeat(32);
    const user = userEvent.setup();
    renderBackups([
      "/app/backups/overview",
      `/app/backups/data?repositoryId=${repository.id}&exportJobId=${exportJobId}`,
    ], 1);

    // The open export dialog hides the page from the accessibility tree, so locate the native control directly.
    const nodeSelect = await waitFor(() => {
      const element = document.querySelector('select[aria-label="节点"]');
      expect(element).toBeInstanceOf(HTMLSelectElement);
      return element as HTMLSelectElement;
    });
    expect(nodeSelect).toBeDisabled();
    resolveSourceNodes({
      status: "available",
      value: {
        items: [
          { nodeId: 7, displayName: "节点 A", backupSetCount: 1, retainedVersionCount: 1, latestRetainedAt: null, catalogCoverage: "complete", browseState: "browsable", unavailableReason: null },
          { nodeId: 8, displayName: "节点 B", backupSetCount: 1, retainedVersionCount: 1, latestRetainedAt: null, catalogCoverage: "complete", browseState: "browsable", unavailableReason: null },
        ],
        nextCursor: null,
      },
    });
    await waitFor(() => {
      expect(nodeSelect).toBeEnabled();
      expect(Array.from(nodeSelect.options, (option) => option.value)).toContain("8");
    });
    expect(within(nodeSelect).getByRole("option", { name: /^节点 B/, hidden: true })).toHaveValue("8");
    expect(await screen.findByRole("button", { name: "Synthetic push export" })).toBeInTheDocument();

    await user.selectOptions(nodeSelect, "8");

    await waitFor(() => expect(screen.getByTestId("backups-location").textContent).toBe(
      "/app/backups/data?nodeId=8",
    ));
    expect(screen.queryByRole("button", { name: "Synthetic push export", hidden: true })).not.toBeInTheDocument();

    fireEvent.click(screen.getByTestId("backups-history-back"));
    await waitFor(() => expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview"));
  });

  it("hydrates an omitted data layout from the bounded browser preference and reveals browser controls once a version is selected", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    const backupSetId = "c".repeat(32);
    listBackupFileSourceNodesMock.mockResolvedValue({ status: "available", value: { items: [browsableSourceNode], nextCursor: null } });
    listBackupFileSourceSetsMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{ backupSetId, nodeId: 7, displayLabel: "每日", lineageKind: "task", versionCount: 1, latestRetainedAt: null, catalogCoverage: "complete", browseState: "browsable", unavailableReason: null }],
        nextCursor: null,
      },
    });
    listBackupFileSourceVersionsMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{
          recoveryPointId: recoveryPoint.id,
          repositoryId: repository.id,
          producingTaskId: 7,
          capturedAt: recoveryPoint.capturedAt,
          committedAt: recoveryPoint.committedAt,
          createdAt: recoveryPoint.createdAt,
          lifecycleState: "committed",
          catalogCoverage: "complete",
          browseState: "browsable",
          unavailableReason: null,
          contentAvailability: { available: true, reason: null },
          entryCount: 1,
          logicalBytes: 1,
          permissions: { list: true, preview: false, download: false },
        }],
        nextCursor: null,
      },
    });
    listBackupRepositoriesMock.mockResolvedValue({ items: [{ status: "available", value: repository }], nextCursor: null });
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: recoveryPoint });
    listBackupAssetsMock.mockResolvedValue({ items: [], nextCursor: null });
    window.localStorage.setItem(
      BACKUP_ASSETS_PREFERENCES_KEY,
      JSON.stringify({ version: 1, layout: "grid", contextWidth: 320, inspectorWidth: 480 })
    );

    const unselected = renderBackups("/app/backups/data");

    await waitFor(() =>
      expect(screen.getByTestId("backups-location")).toHaveTextContent(
        "/app/backups/data?layout=grid"
      )
    );
    expect(screen.getByRole("searchbox")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /Search scope|搜索范围/ })).toHaveValue("all_retained");
    expect(screen.queryByRole("navigation", { name: /Directory breadcrumb|目录位置/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("combobox", { name: /Sort|排序/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("radio", { name: /Grid|网格/ })).not.toBeInTheDocument();
    unselected.unmount();

    renderBackups(`/app/backups/data?nodeId=7&backupSetId=${backupSetId}&repositoryId=${repository.id}&taskId=7&recoveryPointId=${recoveryPoint.id}`);

    await waitFor(() =>
      expect(screen.getByTestId("backups-location")).toHaveTextContent("layout=grid")
    );
    expect(await screen.findByRole("radio", { name: /Grid|网格/ })).toHaveAttribute(
      "aria-checked",
      "true"
    );
  });

  it.each(["admin", "operator"] as const)(
    "lets %s run an unscoped cross-retained search before selecting a version",
    async (role) => {
      const originalRect = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "getBoundingClientRect");
      const originalOffsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
      const originalOffsetWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetWidth");
      const originalClientHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
      const originalClientWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
      Object.defineProperty(HTMLElement.prototype, "getBoundingClientRect", {
        configurable: true,
        value: () => ({
          x: 0,
          y: 0,
          top: 0,
          left: 0,
          right: 1024,
          bottom: 640,
          width: 1024,
          height: 640,
          toJSON: () => ({}),
        }) as DOMRect,
      });
      Object.defineProperties(HTMLElement.prototype, {
        offsetHeight: { configurable: true, get: () => 640 },
        offsetWidth: { configurable: true, get: () => 1024 },
        clientHeight: { configurable: true, get: () => 640 },
        clientWidth: { configurable: true, get: () => 1024 },
      });

      try {
        authRef.current = { ...authRef.current, token: `${role}-token`, role };
        listBackupFileSourceNodesMock.mockResolvedValue({
          status: "available",
          value: { items: [browsableSourceNode], nextCursor: null },
        });
        const hitRow = buildAssetRows(2)[1];
        const hitAsset = { ...hitRow.asset, name: "cross-source-hit.yaml" };
        searchBackupAssetsMock.mockResolvedValue({
          status: "available",
          value: {
            queryGeneration: "f".repeat(64),
            indexes: [],
            items: [
              {
                ref: hitAsset.ref,
                asset: hitAsset,
                hitFields: ["name"],
                score: 1,
                snippet: null,
              },
            ],
            nextCursor: null,
            total: 1,
            totalRelation: "exact",
            authoritativeEmpty: false,
            coverage: { status: "complete" },
            suggestions: [],
            capabilities: { metadata: true, content: false },
            permissions: { list: true, secretReveal: false },
          },
        });

        const user = userEvent.setup();
        renderBackups("/app/backups/data");

        const searchbox = await screen.findByRole("searchbox", { name: /Search files|搜索文件/ });
        expect(screen.getByRole("combobox", { name: /Search scope|搜索范围/ })).toHaveValue("all_retained");
        expect(screen.getByRole("option", { name: /Current version|当前恢复点/ })).toBeDisabled();
        expect(screen.queryByRole("navigation", { name: /Directory breadcrumb|目录位置/ })).not.toBeInTheDocument();
        expect(screen.queryByRole("combobox", { name: /Sort|排序/ })).not.toBeInTheDocument();
        expect(screen.queryByRole("radiogroup", { name: /Layout|布局/ })).not.toBeInTheDocument();

        await user.type(searchbox, "cross-source-hit.yaml");
        await user.click(screen.getByRole("button", { name: /^(Search|搜索)$/ }));

        await waitFor(() =>
          expect(searchBackupAssetsMock).toHaveBeenCalledWith(
            `${role}-token`,
            expect.objectContaining({
              query: expect.objectContaining({
                root: {
                  op: "or",
                  children: [
                    { op: "term", field: "name", text: "cross-source-hit.yaml" },
                    { op: "term", field: "path", text: "cross-source-hit.yaml" },
                  ],
                },
                scope: {
                  mode: "all_retained",
                  repositoryIds: [],
                  taskIds: [],
                  recoveryPointIds: [],
                },
              }),
            }),
          ),
        );
        expect(screen.getByTestId("backups-location").textContent).toBe(
          "/app/backups/data?view=search&scope=all_retained",
        );
        expect(
          await screen.findByRole("button", {
            name: /Open file or directory cross-source-hit.yaml|打开文件或目录 cross-source-hit.yaml/,
          }),
        ).toBeInTheDocument();
        expect(screen.getByRole("combobox", { name: /Sort|排序/ })).toBeInTheDocument();
        expect(screen.getByRole("radiogroup", { name: /Layout|布局/ })).toBeInTheDocument();
        expect(screen.queryByRole("navigation", { name: /Directory breadcrumb|目录位置/ })).not.toBeInTheDocument();

        await user.click(screen.getByRole("button", { name: /Clear query|清空条件/ }));
        await waitFor(() =>
          expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/data"),
        );
        expect(screen.queryByRole("combobox", { name: /Sort|排序/ })).not.toBeInTheDocument();
        expect(screen.queryByRole("radiogroup", { name: /Layout|布局/ })).not.toBeInTheDocument();
      } finally {
        const restore = (key: string, desc: PropertyDescriptor | undefined) => {
          if (desc) Object.defineProperty(HTMLElement.prototype, key, desc);
          else Reflect.deleteProperty(HTMLElement.prototype, key);
        };
        restore("getBoundingClientRect", originalRect);
        restore("offsetHeight", originalOffsetHeight);
        restore("offsetWidth", originalOffsetWidth);
        restore("clientHeight", originalClientHeight);
        restore("clientWidth", originalClientWidth);
      }
    },
  );

  it("persists a user layout change while preserving unrelated route state", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    const backupSetId = "c".repeat(32);
    listBackupFileSourceNodesMock.mockResolvedValue({ status: "available", value: { items: [browsableSourceNode], nextCursor: null } });
    listBackupFileSourceSetsMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{ backupSetId, nodeId: 7, displayLabel: "每日", lineageKind: "task", versionCount: 1, latestRetainedAt: null, catalogCoverage: "complete", browseState: "browsable", unavailableReason: null }],
        nextCursor: null,
      },
    });
    listBackupFileSourceVersionsMock.mockResolvedValue({
      status: "available",
      value: {
        items: [{
          recoveryPointId: recoveryPoint.id,
          repositoryId: repository.id,
          producingTaskId: 7,
          capturedAt: recoveryPoint.capturedAt,
          committedAt: recoveryPoint.committedAt,
          createdAt: recoveryPoint.createdAt,
          lifecycleState: "committed",
          catalogCoverage: "complete",
          browseState: "browsable",
          unavailableReason: null,
          contentAvailability: { available: true, reason: null },
          entryCount: 1,
          logicalBytes: 1,
          permissions: { list: true, preview: false, download: false },
        }],
        nextCursor: null,
      },
    });
    listBackupRepositoriesMock.mockResolvedValue({ items: [{ status: "available", value: repository }], nextCursor: null });
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: recoveryPoint });
    listBackupAssetsMock.mockResolvedValue({ items: [], nextCursor: null });
    window.localStorage.setItem(
      BACKUP_ASSETS_PREFERENCES_KEY,
      JSON.stringify({ version: 1, layout: "list", contextWidth: 320, inspectorWidth: 480 })
    );
    const user = userEvent.setup();

    renderBackups(`/app/backups/data?nodeId=7&backupSetId=${backupSetId}&repositoryId=${repository.id}&taskId=7&recoveryPointId=${recoveryPoint.id}`);
    await user.click(await screen.findByRole("radio", { name: /Grid|网格/ }));

    await waitFor(() => {
      const location = screen.getByTestId("backups-location").textContent ?? "";
      expect(location).toContain("taskId=7");
      expect(location).toContain("layout=grid");
    });
    expect(JSON.parse(window.localStorage.getItem(BACKUP_ASSETS_PREFERENCES_KEY) ?? "null")).toEqual({
      version: 1,
      layout: "grid",
      contextWidth: 320,
      inspectorWidth: 480,
    });
  });

  it("safe-resets an unknown data query without retaining it", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);

    renderBackups("/app/backups/data?path=%2Fprivate%2Fpayroll.csv");

    expect(await screen.findByTestId("backups-location")).toHaveTextContent("/app/backups/data");
    expect(screen.getByTestId("backups-location")).not.toHaveTextContent("private");
  });

  it("replace-repairs a repository/recovery-point mismatch to canonical repository context", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    const mismatchedRecoveryPoint = { ...recoveryPoint, repositoryId: "d".repeat(32) };
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: mismatchedRecoveryPoint });
    resolveBackupFileSourceRecoveryPointMock.mockResolvedValue({
      status: "available",
      value: {
        nodeId: 7,
        backupSetId: "a".repeat(32),
        recoveryPointId: recoveryPoint.id,
        repositoryId: mismatchedRecoveryPoint.repositoryId,
        producingTaskId: 9,
        browseState: "browsable",
        unavailableReason: null,
      },
    });

    renderBackups(
      `/app/backups/data?repositoryId=${repository.id}&recoveryPointId=${recoveryPoint.id}&entryId=${"c".repeat(64)}`
    );

    await waitFor(() =>
      expect(screen.getByTestId("backups-location")).toHaveTextContent(
        new RegExp(`^/app/backups/data\\?repositoryId=${repository.id}$`)
      )
    );
    expect(screen.getByTestId("backups-location")).not.toHaveTextContent("recoveryPointId");
    expect(screen.getByTestId("backups-location")).not.toHaveTextContent("entryId");
    expect(listBackupAssetsMock).not.toHaveBeenCalled();
    expect(resolveBackupFileSourceRecoveryPointMock).toHaveBeenCalledTimes(1);
  });

  it("keeps an expired run link in the route until another version is chosen", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getRecoveryPointMock.mockRejectedValue(new ApiError(404, "private detail", null));
    resolveBackupFileSourceRecoveryPointMock.mockRejectedValue(new ApiError(404, "private detail", null));
    const user = userEvent.setup();

    renderBackups(`/app/backups/data?taskId=7&recoveryPointId=${recoveryPoint.id}`);

    const choose = await screen.findByRole("button", { name: /Choose another version|选择其他版本/ });
    expect(screen.getByTestId("backups-location")).toHaveTextContent(`/app/backups/data?taskId=7&recoveryPointId=${recoveryPoint.id}`);
    expect(screen.queryByRole("region", { name: /File results|文件结果/ })).not.toBeInTheDocument();

    await user.click(choose);
    expect(screen.getByTestId("backups-location")).not.toHaveTextContent("recoveryPointId");
    expect(screen.queryByRole("button", { name: /Choose another version|选择其他版本/ })).not.toBeInTheDocument();
  });

  it("opens the exact recovery point in Files without preparing or starting a restore", async () => {
    getBackupHealthMock.mockResolvedValue(backupHealth);

    renderBackups(
      `/app/backups/recovery?taskId=7&recoveryPointId=${recoveryPoint.id}&inspectorTab=evidence`
    );

    expect(await screen.findByRole("tabpanel", { name: /Recovery|恢复/ })).toBeInTheDocument();
    const recoveryStatus = screen.getByRole("region", { name: /Recovery point evidence|恢复点证据/ });
    expect(recoveryStatus).toHaveTextContent(
      /Exact recovery point selected|已选择精确恢复点/
    );
    expect(recoveryStatus).toHaveTextContent(/Task #7|任务 #7/);
    expect(screen.getByTitle(recoveryPoint.id)).toHaveTextContent(
      `${recoveryPoint.id.slice(0, 8)}…${recoveryPoint.id.slice(-8)}`
    );
    expect(recoveryStatus).not.toHaveTextContent(
      /No recovery point selected|尚未选择恢复点/
    );
    expect(screen.getByRole("link", { name: /Browse this recovery point|浏览此恢复点/ })).toHaveAttribute(
      "href",
      `/app/backups/data?taskId=7&recoveryPointId=${recoveryPoint.id}`,
    );
    expect(screen.getByRole("link", { name: /Task context|任务上下文/ })).toHaveAttribute(
      "href",
      "/app/backups/data?taskId=7",
    );
    expect(screen.queryByRole("link", { name: /Open overview|打开概览/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Export|导出|Start recovery|开始恢复/ })).not.toBeInTheDocument();
    expectNoRecoveryWrites();
  });

  it("hydrates the recovery wizard from opaque route handles without putting authority material in the route", async () => {
    const planId = "1".repeat(32);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getRecoveryPlanMock.mockResolvedValue({
      status: "available",
      value: {
        id: planId,
        state: "preflight_ready",
        revision: "8",
        repositoryId: "2".repeat(32),
        recoveryPointId: recoveryPoint.id,
        targetMode: "isolated",
        targetNodeId: 4,
        targetRootId: "recovery-root",
        conflictPolicy: "fail_on_conflict",
        securityDecision: "allow_clean",
        estimatedItems: 2,
        estimatedBytes: 4096,
        createdAt: "2026-08-16T01:00:00.000Z",
        updatedAt: "2026-08-16T01:01:00.000Z",
      },
    });

    renderBackups(`/app/backups/recovery?recoveryPointId=${recoveryPoint.id}&planId=${planId}`);

    expect(await screen.findByRole("heading", { name: /Run recovery preflight|运行恢复预检/ })).toBeInTheDocument();
    expect(getRecoveryPlanMock).toHaveBeenCalledWith("test-token", planId, expect.any(AbortSignal));
    expect(screen.queryByRole("link", { name: /Open overview|打开概览/ })).not.toBeInTheDocument();
    expect(screen.getByTestId("backups-location")).toHaveTextContent(`planId=${planId}`);
    expect(screen.getByTestId("backups-location")).not.toHaveTextContent(/proof|reason|grant|secret|ticket/i);
    expectNoRecoveryWrites();
  });

  it("fails closed with an explicit unavailable state when a recovery route lacks admin authority", async () => {
    const planId = "1".repeat(32);
    const jobId = "2".repeat(32);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    authRef.current = { token: "test-token", role: "viewer", userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };

    renderBackups(`/app/backups/recovery?recoveryPointId=${recoveryPoint.id}&planId=${planId}&jobId=${jobId}`);

    expect(await screen.findByText(/Recovery unavailable|恢复不可用/)).toBeInTheDocument();
    expect(getRecoveryPlanMock).not.toHaveBeenCalled();
    expect(getRecoveryJobMock).not.toHaveBeenCalled();
    expect(screen.queryByRole("link", { name: /Open overview|打开概览/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Create recovery plan|创建恢复计划|Start recovery|开始恢复/ })).not.toBeInTheDocument();
    expectNoRecoveryWrites();
  });

  it("hides task context when recovery has no producing task", async () => {
    renderBackups("/app/backups/recovery");

    expect(await screen.findByRole("link", { name: /Find backup files|查找备份文件/ })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Task context|任务上下文/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Export|导出|Start recovery|开始恢复/ })).not.toBeInTheDocument();
  });

  it.each([
    ["Files", "/app/backups/data", <BackupsDataPage />],
    ["Recovery", "/app/backups/recovery", <BackupsRecoveryPage />],
  ])("does not let an exiting %s page overwrite sibling navigation", async (_, initialEntry, page) => {
    const user = userEvent.setup();
    render(
      <MemoryRouter initialEntries={[initialEntry]}>
        <NavLink to="/app/tasks">Tasks</NavLink>
        {page}
        <LocationProbe />
      </MemoryRouter>,
    );

    await user.click(screen.getByRole("link", { name: "Tasks" }));

    await waitFor(() => {
      expect(screen.getByTestId("backups-location")).toHaveTextContent("/app/tasks");
    });
  });

  it("reaches Tasks in one click from the backup index", async () => {
    const user = userEvent.setup();
    const router = createMemoryRouter(
      [
        {
          path: "/",
          HydrateFallback: () => null,
          element: (
            <>
              <nav>
                <NavLink to="/app/tasks">Tasks</NavLink>
              </nav>
              <Outlet />
              <LocationProbe />
            </>
          ),
          children: [
            {
              path: "app/backups",
              loader: canonicalizeBackupLocation,
              HydrateFallback: () => null,
              element: <BackupsPage />,
              children: [
                { path: "data", element: <div>files-panel</div> },
                { path: "overview", element: <div>overview-panel</div> },
                { path: "recovery", element: <div>recovery-panel</div> },
              ],
            },
            { path: "app/tasks", element: <div data-testid="tasks-page">Tasks ready</div> },
          ],
        },
      ],
      { initialEntries: ["/app/backups"] },
    );

    render(<RouterProvider router={router} />);

    expect(await screen.findByRole("tab", { name: /Files|文件/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByText("files-panel")).toBeInTheDocument();
    expect(screen.queryByText("overview-panel")).not.toBeInTheDocument();
    expect(screen.getByTestId("backups-location")).toHaveTextContent("/app/backups/data");

    await user.click(screen.getByRole("link", { name: "Tasks" }));
    expect(await screen.findByTestId("tasks-page")).toBeInTheDocument();
    expect(screen.getByTestId("backups-location")).toHaveTextContent("/app/tasks");
  });

  it("preserves exact Files search when clicking the active Files tab", async () => {
    const user = userEvent.setup();
    expect(parseBackupAssetsRoute("/app/backups/data", filesSearch)).toMatchObject({
      status: "valid",
      state: { page: "data", view: "search", savedSearchId: filesSavedSearchId },
    });
    renderBackupTabs(`/app/backups/data${filesSearch}`);

    const files = screen.getByRole("tab", { name: /Files|文件/ });
    expect(files).toHaveAttribute("href", `/app/backups/data${filesSearch}`);
    await user.click(files);
    expect(screen.getByTestId("backups-location").textContent).toBe(`/app/backups/data${filesSearch}`);
  });

  it("restores Files search after a mounted click round-trip through a sibling tab", async () => {
    const user = userEvent.setup();
    renderBackupTabs(`/app/backups/data${filesSearch}`);

    await user.click(screen.getByRole("tab", { name: /Overview|概览/ }));
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview");
    expect(screen.getByRole("tab", { name: /Files|文件/ })).toHaveAttribute(
      "href",
      `/app/backups/data${filesSearch}`,
    );
    expect(screen.getByRole("tab", { name: /Restore activity|恢复记录/ })).toHaveAttribute("href", "/app/backups/recovery");

    await user.click(screen.getByRole("tab", { name: /Files|文件/ }));
    expect(screen.getByTestId("backups-location").textContent).toBe(`/app/backups/data${filesSearch}`);
  });

  it("restores Files search after a mounted keyboard round-trip through a sibling tab", () => {
    renderBackupTabs(`/app/backups/data${filesSearch}`);

    fireEvent.keyDown(screen.getByRole("tab", { name: /Files|文件/ }), { key: "ArrowLeft" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview");

    fireEvent.keyDown(screen.getByRole("tab", { name: /Overview|概览/ }), { key: "ArrowRight" });
    expect(screen.getByTestId("backups-location").textContent).toBe(`/app/backups/data${filesSearch}`);
  });

  it("restores changed Files query after programmatic Recovery entry", async () => {
    const user = userEvent.setup();
    const changedRepositoryId = "c".repeat(32);
    const changedRecoveryPointId = "d".repeat(32);
    const changedParentEntryId = "f".repeat(64);
    const changedFilesHref =
      `/app/backups/data?repositoryId=${changedRepositoryId}` +
      `&recoveryPointId=${changedRecoveryPointId}` +
      `&parentEntryId=${changedParentEntryId}`;
    const changedFilesSearch = changedFilesHref.slice("/app/backups/data".length);
    const planId = "1".repeat(32);
    const jobId = "2".repeat(32);
    const recoveryHref =
      `/app/backups/recovery?recoveryPointId=${changedRecoveryPointId}&planId=${planId}`;
    const recoveryPatchHref = `${recoveryHref}&jobId=${jobId}`;
    expect(parseBackupAssetsRoute("/app/backups/data", filesSearch)).toMatchObject({
      status: "valid",
      state: { page: "data", view: "search", savedSearchId: filesSavedSearchId },
    });
    expect(parseBackupAssetsRoute("/app/backups/data", changedFilesSearch)).toMatchObject({
      status: "valid",
      state: {
        page: "data",
        repositoryId: changedRepositoryId,
        recoveryPointId: changedRecoveryPointId,
        parentEntryId: changedParentEntryId,
      },
    });

    render(
      <MemoryRouter initialEntries={[`/app/backups/data${filesSearch}`]}>
        <Routes>
          <Route path="/app/backups" element={<BackupsPage />}>
            <Route
              path="data"
              element={
                <div>
                  <RoutePatchButton to={changedFilesHref}>Change files query</RoutePatchButton>
                  <RoutePatchButton to={recoveryHref}>Enter recovery</RoutePatchButton>
                </div>
              }
            />
            <Route path="overview" element={<div>overview-panel</div>} />
            <Route
              path="recovery"
              element={<RoutePatchButton to={recoveryPatchHref}>Patch recovery</RoutePatchButton>}
            />
          </Route>
        </Routes>
        <LocationProbe />
      </MemoryRouter>,
    );

    await user.click(screen.getByRole("button", { name: "Change files query" }));
    expect(screen.getByTestId("backups-location").textContent).toBe(changedFilesHref);

    await user.click(screen.getByRole("button", { name: "Enter recovery" }));
    expect(screen.getByTestId("backups-location").textContent).toBe(recoveryHref);
    expect(screen.getByRole("tab", { name: /Files|文件/ })).toHaveAttribute("href", changedFilesHref);

    await user.click(screen.getByRole("button", { name: "Patch recovery" }));
    expect(screen.getByTestId("backups-location").textContent).toBe(recoveryPatchHref);
    expect(screen.getByRole("tab", { name: /Files|文件/ })).toHaveAttribute("href", changedFilesHref);

    await user.click(screen.getByRole("tab", { name: /Files|文件/ }));
    expect(screen.getByTestId("backups-location").textContent).toBe(changedFilesHref);
  });

  it("does not leak Overview or Recovery query params into Files", async () => {
    const user = userEvent.setup();
    const recovery = renderBackupTabs("/app/backups/recovery?planId=abc&recoveryPointId=def");
    expect(screen.getByRole("tab", { name: /Files|文件/ })).toHaveAttribute("href", "/app/backups/data");
    expect(screen.getByRole("tab", { name: /Overview|概览/ })).toHaveAttribute("href", "/app/backups/overview");
    await user.click(screen.getByRole("tab", { name: /Files|文件/ }));
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/data");
    recovery.unmount();

    renderBackupTabs("/app/backups/overview?foo=1");
    expect(screen.getByRole("tab", { name: /Files|文件/ })).toHaveAttribute("href", "/app/backups/data");
    await user.click(screen.getByRole("tab", { name: /Files|文件/ }));
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/data");
  });

  it.each<[string, string, "viewer" | null]>([
    ["viewer index", "/app/backups", "viewer"],
    ["viewer index query", `/app/backups?nodeId=3&repositoryId=${repository.id}`, "viewer"],
    ["viewer data", "/app/backups/data", "viewer"],
    ["viewer data query", `/app/backups/data?nodeId=3&repositoryId=${repository.id}`, "viewer"],
    ["viewer trailing data slash", `/app/backups/data/?nodeId=3&repositoryId=${repository.id}`, "viewer"],
    ["viewer invalid data query", "/app/backups/data?path=%2Fprivate%2Fpayroll.csv", "viewer"],
    ["missing role data", "/app/backups/data", null],
  ])("sends %s to overview without backup data requests", async (_label, entry, role) => {
    authRef.current = { token: "test-token", role, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);

    renderGuardedBackups(entry);

    expect(await screen.findByText("daily-policy")).toBeInTheDocument();
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview");
    expect(getBackupConfidenceMock).toHaveBeenCalled();
    expect(getBackupHealthMock).toHaveBeenCalled();
    expect(getStorageUsageMock).toHaveBeenCalled();
    expect(screen.queryByRole("tab", { name: /Files|文件/ })).not.toBeInTheDocument();
    expect(screen.getByRole("tab", { name: /Overview|概览/ })).toHaveAttribute("aria-selected", "true");
    expectNoBackupDataRequests();
  });

  it.each(["admin", "operator"] as const)(
    "loads backup data for %s from the index and a direct node link",
    async (role) => {
      authRef.current = { token: `${role}-token`, role, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };
      const index = renderGuardedBackups("/app/backups");

      await waitFor(() => {
        expect(screen.getByTestId("backups-location").textContent?.startsWith("/app/backups/data")).toBe(true);
      });
      await waitFor(() => expect(listBackupFileSourceNodesMock).toHaveBeenCalledWith(
        `${role}-token`,
        expect.objectContaining({ limit: 100 }),
      ));
      expect(listBackupRepositoriesMock).toHaveBeenCalledWith(
        `${role}-token`,
        expect.objectContaining({ limit: 100 }),
      );
      expect(screen.getAllByRole("tab")).toHaveLength(3);
      expect(screen.getByRole("tab", { name: /Files|文件/ })).toHaveAttribute("aria-selected", "true");
      index.unmount();

      clearBackupDataRequests();
      renderGuardedBackups("/app/backups/data?nodeId=3");
      await waitFor(() => expect(listBackupFileSourceNodesMock).toHaveBeenCalledWith(
        `${role}-token`,
        expect.objectContaining({ limit: 100 }),
      ));
      await waitFor(() => expect(listBackupFileSourceSetsMock).toHaveBeenCalled());
      expect(listBackupRepositoriesMock).toHaveBeenCalled();
      expect(screen.getByTestId("backups-location").textContent?.startsWith("/app/backups/data")).toBe(true);
      expect(screen.getByRole("tab", { name: /Files|文件/ })).toHaveAttribute("aria-selected", "true");
    },
  );

  it("keeps viewer recovery evidence readable without plan or job requests", async () => {
    authRef.current = { token: "viewer-token", role: "viewer", userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };

    renderBackups(`/app/backups/recovery?taskId=7&recoveryPointId=${recoveryPoint.id}`);

    expect(await screen.findByText(/Recovery point evidence|恢复点证据/)).toBeInTheDocument();
    expect(screen.getByTitle(recoveryPoint.id)).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /Restore activity|恢复记录/ })).not.toBeInTheDocument();
    expect(listGuidedJobsMock).not.toHaveBeenCalled();
    expect(screen.queryByRole("link", { name: /Task context|任务上下文/ })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Open overview|打开概览/ })).toHaveAttribute("href", "/app/backups/overview");
    expect(screen.getAllByRole("link").every((link) => !link.getAttribute("href")?.includes("/app/backups/data"))).toBe(true);
    expect(screen.queryByRole("tab", { name: /Files|文件/ })).not.toBeInTheDocument();
    expect(screen.getAllByRole("tab").map((tab) => tab.getAttribute("href"))).toEqual([
      "/app/backups/overview",
      "/app/backups/recovery",
    ]);
    expectNoBackupDataRequests();
    expectNoRecoveryWrites();
  });

  it("gives an admin on a bare recovery route one browse entry merged into the restore history header", async () => {
    renderBackups("/app/backups/recovery");

    const history = await screen.findByRole("region", { name: /Restore activity|恢复记录/ });
    expect(within(history).getByRole("link", { name: /Find backup files|查找备份文件/ })).toHaveAttribute("href", "/app/backups/data");
    expect(screen.queryByRole("heading", { name: /Recovery evidence|恢复证据/ })).not.toBeInTheDocument();
    expect(await screen.findByText(/No restores yet|还没有恢复记录/)).toBeInTheDocument();
    expect(screen.queryByText(/No recovery point selected|尚未选择恢复点/)).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /Recovery point evidence|恢复点证据/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /^(Next step|下一步)$/ })).not.toBeInTheDocument();
    expect(screen.queryByText(/Choose the backup version|选择包含所需文件的备份版本/)).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Open overview|打开概览/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^(Restore activity|恢复记录)$/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Task context|任务上下文/ })).not.toBeInTheDocument();
    expect(listGuidedJobsMock).toHaveBeenCalledWith("test-token", expect.objectContaining({ status: "all" }));
    expect(listGuidedJobsMock.mock.calls[0][1].recoveryPointId).toBeUndefined();
    expectNoBackupDataRequests();
    expectNoRecoveryWrites();
  });

  it.each(["admin", "operator"] as const)(
    "keeps %s task context on a task-only recovery route without writes",
    async (role) => {
      authRef.current = { token: `${role}-token`, role, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };

      renderBackups("/app/backups/recovery?taskId=7");

      expect(await screen.findByText(/No recovery point selected|尚未选择恢复点/)).toBeInTheDocument();
      expect(screen.getByRole("link", { name: /Open overview|打开概览/ })).toHaveAttribute("href", "/app/backups/overview");
      expect(screen.getByRole("link", { name: /Choose a recovery point|选择恢复点/ })).toHaveAttribute("href", "/app/backups/data?taskId=7");
      expect(screen.getByText(/find the backup set for this task|找到这项任务对应的备份集/)).toBeInTheDocument();
      expectNoBackupDataRequests();
      expectNoRecoveryWrites();
    },
  );

  it("keeps operator task context for a selected recovery point", async () => {
    authRef.current = { token: "operator-token", role: "operator", userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };

    renderBackups(`/app/backups/recovery?taskId=7&recoveryPointId=${recoveryPoint.id}`);

    expect(await screen.findByText(/Recovery point evidence|恢复点证据/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Open overview|打开概览/ })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Task context|任务上下文/ })).toHaveAttribute("href", "/app/backups/data?taskId=7");
    expectNoBackupDataRequests();
    expectNoRecoveryWrites();
  });

  it.each([
    ["viewer", "viewer" as const],
    ["missing role", null],
  ])("gives %s only the overview action on a task-only recovery route", async (_label, role) => {
    authRef.current = { token: "test-token", role, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };

    renderBackups("/app/backups/recovery?taskId=7");

    expect(await screen.findByText(/No recovery point selected|尚未选择恢复点/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Task context|任务上下文/ })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Open overview|打开概览/ })).toHaveAttribute("href", "/app/backups/overview");
    expect(screen.getAllByRole("link").every((link) => !link.getAttribute("href")?.includes("/app/backups/data"))).toBe(true);
    expectNoBackupDataRequests();
    expectNoRecoveryWrites();
  });

  it("keeps a missing role off the recovery data link when a point is selected", async () => {
    authRef.current = { token: null, role: null, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };

    renderBackups(`/app/backups/recovery?taskId=7&recoveryPointId=${recoveryPoint.id}`);

    expect(await screen.findByText(/Recovery point evidence|恢复点证据/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Task context|任务上下文/ })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Open overview|打开概览/ })).toHaveAttribute("href", "/app/backups/overview");
    expect(screen.getAllByRole("link").every((link) => !link.getAttribute("href")?.includes("/app/backups/data"))).toBe(true);
    expectNoBackupDataRequests();
    expectNoRecoveryWrites();
  });

  it("replaces the recovery data link with overview while auth is transitioning", async () => {
    authRef.current = { token: "test-token", role: "admin", userId: 7, totpEnabled: true, authTransitioning: true, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };

    renderBackups(`/app/backups/recovery?taskId=7&recoveryPointId=${recoveryPoint.id}`);

    expect(await screen.findByText(/Recovery point evidence|恢复点证据/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Task context|任务上下文/ })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Open overview|打开概览/ })).toHaveAttribute("href", "/app/backups/overview");
    expect(getRecoveryPlanMock).not.toHaveBeenCalled();
    expect(getRecoveryJobMock).not.toHaveBeenCalled();
    expect(listGuidedJobsMock).not.toHaveBeenCalled();
    expectNoRecoveryWrites();
  });

  it("lists the admin's restores of the selected point across devices and links each to its detail", async () => {
    const planId = "1".repeat(32);
    const jobId = "6".repeat(32);
    listGuidedJobsMock.mockResolvedValue({
      status: "available",
      value: {
        activeCount: 0,
        nextCursor: null,
        items: [{
          jobId, planId, recoveryPointId: recoveryPoint.id, targetNodeId: 9, state: "needs_attention",
          phase: "checking", createdAt: Date.parse("2026-12-12T15:20:52Z"),
          updatedAt: Date.parse("2026-12-12T15:46:00Z"), estimatedBytes: 4096, totalItems: 7, completedItems: 7,
          bytesWritten: 4096, filesPublished: true, startRequested: true, destination: "kuma-restored",
          absoluteDestination: null, taskId: 7, taskName: "Kuma", nodeName: "nas-east",
          failureCode: "execution_timeout", guidedReadiness: null,
        }],
      },
    });

    renderBackups(`/app/backups/recovery?taskId=7&recoveryPointId=${recoveryPoint.id}`);

    const history = await screen.findByRole("region", { name: /Restore activity|恢复记录/ });
    await waitFor(() => expect(listGuidedJobsMock).toHaveBeenCalledWith("test-token", expect.objectContaining({
      status: "all", recoveryPointId: recoveryPoint.id, taskId: 7,
    })));
    expect(screen.getByRole("button", { name: /Restores of this point|此恢复点的恢复记录/ })).toBeInTheDocument();
    const detail = await within(history).findByRole("link", { name: /Open details|查看详情/ });
    expect(detail).toHaveAttribute("href", `/app/backups/recovery?planId=${planId}&jobId=${jobId}&guided=1`);
    expect(within(history).getByText(/Files delivered · app status unconfirmed|文件已交付 · 应用状态未确认/)).toBeInTheDocument();
    expectNoBackupDataRequests();
    expectNoRecoveryWrites();
  });

  it("safe-resets an unknown recovery query without probing backup data", async () => {
    renderBackups(`/app/backups/recovery?repositoryId=${repository.id}`);

    expect(await screen.findByRole("link", { name: /Find backup files|查找备份文件/ })).toHaveAttribute("href", "/app/backups/data");
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/recovery");
    expectNoBackupDataRequests();
    expectNoRecoveryWrites();
  });

  it("preserves the selected Files source and exact context when returning from Restore activity", async () => {
    const user = userEvent.setup();
    const backupSetId = "c".repeat(32);
    const exactFileHref = `/app/backups/data?nodeId=7&backupSetId=${backupSetId}&repositoryId=${repository.id}&taskId=7&recoveryPointId=${recoveryPoint.id}`;
    renderBackups(exactFileHref);

    await user.click(screen.getByRole("tab", { name: /Restore activity|恢复记录/ }));
    const history = await screen.findByRole("region", { name: /Restore activity|恢复记录/ });
    expect(within(history).getByRole("link", { name: /Find backup files|查找备份文件/ }))
      .toHaveAttribute("href", exactFileHref);
  });

  it("excludes repositories view and exportJobId when returning to Files from Restore activity", async () => {
    const user = userEvent.setup();
    const repoAdminView = renderBackups(`/app/backups/data?view=repositories&repositoryId=${repository.id}`);

    await user.click(screen.getByRole("tab", { name: /Restore activity|恢复记录/ }));
    const repoHistory = await screen.findByRole("region", { name: /Restore activity|恢复记录/ });
    expect(within(repoHistory).getByRole("link", { name: /Find backup files|查找备份文件/ }))
      .toHaveAttribute("href", "/app/backups/data");
    repoAdminView.unmount();

    const backupSetId = "c".repeat(32);
    const exportJobId = "d".repeat(32);
    const expectedHref = `/app/backups/data?nodeId=7&backupSetId=${backupSetId}&repositoryId=${repository.id}&taskId=7&recoveryPointId=${recoveryPoint.id}`;
    renderBackups(`${expectedHref}&exportJobId=${exportJobId}`);

    await user.click(screen.getByRole("tab", { name: /Restore activity|恢复记录/ }));
    const exportHistory = await screen.findByRole("region", { name: /Restore activity|恢复记录/ });
    expect(within(exportHistory).getByRole("link", { name: /Find backup files|查找备份文件/ }))
      .toHaveAttribute("href", expectedHref);
  });

  it("removes backup data after the role loses access", async () => {
    const user = userEvent.setup();
    authRef.current = { token: "test-token", role: "admin", userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };
    getBackupConfidenceMock.mockResolvedValue(backupConfidence);
    getBackupHealthMock.mockResolvedValue(backupHealth);
    getStorageUsageMock.mockResolvedValue(storageUsage);
    render(<BackupAccessHarness />);

    expect(await screen.findByRole("heading", { name: /^(Files|文件)$/ })).toBeInTheDocument();
    await waitFor(() => expect(listBackupFileSourceNodesMock).toHaveBeenCalled());
    await waitFor(() => expect(listBackupRepositoriesMock).toHaveBeenCalled());
    expect(screen.getByTestId("backups-location").textContent?.startsWith("/app/backups/data")).toBe(true);

    clearBackupDataRequests();
    await user.click(screen.getByRole("button", { name: "Drop backup access" }));

    expect(await screen.findByText("daily-policy")).toBeInTheDocument();
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview");
    expect(screen.queryByRole("tab", { name: /Files|文件/ })).not.toBeInTheDocument();
    expectNoBackupDataRequests();
  });

  it.each(["admin", "operator"] as const)("keeps %s Home and End on the full backup tab range", (role) => {
    authRef.current = { token: `${role}-token`, role, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };
    renderBackupTabs(`/app/backups/data${filesSearch}`);

    expect(screen.getAllByRole("tab").map((tab) => tab.getAttribute("href"))).toEqual([
      "/app/backups/overview",
      `/app/backups/data${filesSearch}`,
      "/app/backups/recovery",
    ]);
    fireEvent.keyDown(screen.getByRole("tab", { name: /Files|文件/ }), { key: "End" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/recovery");
    fireEvent.keyDown(screen.getByRole("tab", { name: /Recovery|Restore activity|恢复记录|恢复/ }), { key: "Home" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview");
    fireEvent.keyDown(screen.getByRole("tab", { name: /Overview|概览/ }), { key: "ArrowDown" });
    expect(screen.getByTestId("backups-location").textContent).toBe(`/app/backups/data${filesSearch}`);
  });

  it.each([
    ["viewer", "viewer" as const],
    ["missing role", null],
  ])("keeps %s keyboard navigation on overview and recovery", async (_label, role) => {
    authRef.current = { token: "test-token", role, userId: 7, totpEnabled: true, authTransitioning: false, ensureStepUpProof: vi.fn(), clearStepUpProof: vi.fn() };
    renderBackupTabs("/app/backups/data?nodeId=3");

    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/data?nodeId=3");
    expect(screen.queryByRole("tab", { name: /Files|文件/ })).not.toBeInTheDocument();
    expect(screen.getAllByRole("tab").map((tab) => tab.getAttribute("href"))).toEqual([
      "/app/backups/overview",
      "/app/backups/recovery",
    ]);
    expect(screen.getByRole("tab", { name: /Overview|概览/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel", { name: /Overview|概览/ })).toHaveTextContent("files-panel");
    expect(screen.queryByRole("tabpanel", { name: /Files|文件/ })).not.toBeInTheDocument();

    fireEvent.keyDown(screen.getByRole("tab", { name: /Overview|概览/ }), { key: "ArrowRight" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/recovery");
    await waitFor(() => expect(screen.getByRole("tab", { name: /Recovery|恢复/ })).toHaveFocus());

    fireEvent.keyDown(screen.getByRole("tab", { name: /Recovery|恢复/ }), { key: "ArrowRight" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview");

    fireEvent.keyDown(screen.getByRole("tab", { name: /Overview|概览/ }), { key: "ArrowLeft" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/recovery");

    fireEvent.keyDown(screen.getByRole("tab", { name: /Recovery|恢复/ }), { key: "Home" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview");
    await waitFor(() => expect(screen.getByRole("tab", { name: /Overview|概览/ })).toHaveFocus());

    fireEvent.keyDown(screen.getByRole("tab", { name: /Overview|概览/ }), { key: "End" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/recovery");
    await waitFor(() => expect(screen.getByRole("tab", { name: /Recovery|恢复/ })).toHaveFocus());

    fireEvent.keyDown(screen.getByRole("tab", { name: /Recovery|恢复/ }), { key: "ArrowUp" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/overview");
    fireEvent.keyDown(screen.getByRole("tab", { name: /Overview|概览/ }), { key: "ArrowDown" });
    expect(screen.getByTestId("backups-location").textContent).toBe("/app/backups/recovery");
    expect(screen.queryByRole("tab", { name: /Files|文件/ })).not.toBeInTheDocument();
  });
});

function renderBackups(
  initialEntry: string | string[],
  initialIndex?: number,
  options?: { strict?: boolean },
) {
  const initialEntries = Array.isArray(initialEntry) ? initialEntry : [initialEntry];
  const tree = (
    <MemoryRouter initialEntries={initialEntries} initialIndex={initialIndex}>
      <Routes>
        <Route path="/app/backups" element={<BackupsPage />}>
          <Route index element={<Navigate to="data" replace />} />
          <Route path="overview" element={<BackupsOverviewPage />} />
          <Route path="data" element={<BackupsDataPage />} />
          <Route path="recovery" element={<BackupsRecoveryPage />} />
        </Route>
        <Route path="/app/tasks" element={null} />
      </Routes>
      <LocationProbe />
    </MemoryRouter>
  );
  return render(options?.strict ? <StrictMode>{tree}</StrictMode> : tree);
}

function renderBackupTabs(initialEntry: string) {
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <Routes>
        <Route path="/app/backups" element={<BackupsPage />}>
          <Route path="data" element={<div>files-panel</div>} />
          <Route path="overview" element={<div>overview-panel</div>} />
          <Route path="recovery" element={<div>recovery-panel</div>} />
        </Route>
      </Routes>
      <LocationProbe />
    </MemoryRouter>,
  );
}

function renderGuardedBackups(initialEntry: string) {
  const router = createMemoryRouter(
    [
      {
        path: "/",
        HydrateFallback: () => null,
        element: (
          <>
            <Outlet />
            <LocationProbe />
          </>
        ),
        children: [
          {
            path: "app/backups",
            loader: canonicalizeBackupLocation,
            HydrateFallback: () => null,
            element: <BackupsPage />,
            children: [
              { path: "overview", element: <BackupsOverviewPage /> },
              { path: "data", element: <BackupsDataPage /> },
              { path: "recovery", element: <BackupsRecoveryPage /> },
            ],
          },
        ],
      },
    ],
    { initialEntries: [initialEntry] },
  );
  return render(<RouterProvider router={router} />);
}

function BackupAccessHarness() {
  const [, setRole] = useState<"admin" | "viewer">("admin");
  return (
    <>
      <button type="button" onClick={() => {
        authRef.current = { ...authRef.current, role: "viewer" };
        setRole("viewer");
      }}>Drop backup access</button>
      <MemoryRouter initialEntries={["/app/backups/data"]}>
        <Routes>
          <Route path="/app/backups" element={<BackupsPage />}>
            <Route path="data" element={<BackupsDataPage />} />
            <Route path="overview" element={<BackupsOverviewPage />} />
            <Route path="recovery" element={<BackupsRecoveryPage />} />
          </Route>
        </Routes>
        <LocationProbe />
      </MemoryRouter>
    </>
  );
}

function clearBackupDataRequests() {
  listBackupFileSourceNodesMock.mockClear();
  listBackupFileSourceSetsMock.mockClear();
  listBackupFileSourceVersionsMock.mockClear();
  listBackupRepositoriesMock.mockClear();
  listRecoveryPointsMock.mockClear();
  listBackupAssetsMock.mockClear();
  resolveBackupFileSourceRecoveryPointMock.mockClear();
  getRecoveryPointMock.mockClear();
  getBackupAssetMock.mockClear();
  getRecoveryPlanMock.mockClear();
  getRecoveryJobMock.mockClear();
}

function expectNoRecoveryWrites() {
  for (const mock of Object.values(recoveryWriteMocks)) {
    expect(mock).not.toHaveBeenCalled();
  }
}

function expectNoBackupDataRequests() {
  expect(listBackupFileSourceNodesMock).not.toHaveBeenCalled();
  expect(listBackupFileSourceSetsMock).not.toHaveBeenCalled();
  expect(listBackupFileSourceVersionsMock).not.toHaveBeenCalled();
  expect(listBackupRepositoriesMock).not.toHaveBeenCalled();
  expect(listRecoveryPointsMock).not.toHaveBeenCalled();
  expect(listBackupAssetsMock).not.toHaveBeenCalled();
  expect(resolveBackupFileSourceRecoveryPointMock).not.toHaveBeenCalled();
  expect(getRecoveryPointMock).not.toHaveBeenCalled();
  expect(getBackupAssetMock).not.toHaveBeenCalled();
  expect(getRecoveryPlanMock).not.toHaveBeenCalled();
  expect(getRecoveryJobMock).not.toHaveBeenCalled();
}

function LocationProbe() {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <div>
      <output data-testid="backups-location">{location.pathname + location.search}</output>
      <button type="button" data-testid="backups-history-back" onClick={() => navigate(-1)}>Test history back</button>
    </div>
  );
}

function RoutePatchButton({ to, children }: { to: string; children: string }) {
  const navigate = useNavigate();
  return (
    <button type="button" onClick={() => navigate(to)}>
      {children}
    </button>
  );
}
