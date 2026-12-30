import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Outlet, Route, Routes } from "react-router-dom";

import i18n from "@/i18n";
import { backupGaReadiness } from "@/test/backup-ga-fixtures";
import type { RecoveryActiveSummary } from "@/features/backup-assets/use-recovery-history";

import { BackupsOverviewPage } from "./backups-page.overview";

const { authRef, useBackupAssetsStatusMock, useRecoveryActiveSummaryMock } = vi.hoisted(() => ({
  authRef: {
    current: {
      token: "admin-token" as string | null,
      role: "admin" as "admin" | "operator" | "viewer" | null,
      authTransitioning: false,
    },
  },
  useBackupAssetsStatusMock: vi.fn(),
  useRecoveryActiveSummaryMock: vi.fn(),
}));

vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => authRef.current }));
vi.mock("@/features/backup-assets/use-backup-assets-status", () => ({
  useBackupAssetsStatus: (...args: unknown[]) => useBackupAssetsStatusMock(...args),
}));
vi.mock("@/features/backup-assets/use-recovery-history", () => ({
  useRecoveryActiveSummary: (...args: unknown[]) => useRecoveryActiveSummaryMock(...args),
}));
vi.mock("@/components/backup-confidence-panel", () => ({
  BackupConfidencePanel: () => <div data-testid="mock-confidence" />,
}));
vi.mock("@/components/backup-health-panel", () => ({
  BackupHealthPanel: () => <div data-testid="mock-health" />,
}));
vi.mock("@/components/storage-usage-panel", () => ({
  StorageUsagePanel: () => <div data-testid="mock-storage" />,
}));
vi.mock("@/components/storage-guide-card", () => ({
  StorageGuideCard: () => <div data-testid="mock-guide" />,
}));
vi.mock("@/features/backup-assets/backup-assets-status-panel", () => ({
  BackupAssetsStatusPanel: () => <div data-testid="mock-service-status" />,
}));
vi.mock("@/features/backup-assets/backup-assets-settings-panel", () => ({
  BackupAssetsSettingsPanel: () => <div data-testid="mock-settings" />,
}));
vi.mock("@/features/backup-assets/private-network-content-transport-panel", () => ({
  PrivateNetworkContentTransportPanel: () => <div data-testid="mock-transport" />,
}));

function renderOverview(initialEntry = "/app/backups/overview", filesHref: string | null = null) {
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <Routes>
        <Route element={<Outlet context={filesHref} />}>
          <Route path="/app/backups/overview" element={<BackupsOverviewPage />} />
        </Route>
      </Routes>
    </MemoryRouter>,
  );
}

describe("BackupsOverviewPage", () => {
  beforeEach(() => {
    authRef.current = { token: "admin-token", role: "admin", authTransitioning: false };
    useBackupAssetsStatusMock.mockReturnValue({
      value: backupGaReadiness(),
      loading: false,
      failed: false,
      pending: null,
      outcome: null,
      refresh: vi.fn(),
      run: vi.fn(),
    });
    useRecoveryActiveSummaryMock.mockReturnValue(null satisfies RecoveryActiveSummary | null);
  });

  it("keeps unknown and zero active restore summaries distinct without claiming zero restoring", () => {
    useRecoveryActiveSummaryMock.mockReturnValue(null);
    const unknownView = renderOverview();
    const unknownSection = screen.getByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(useRecoveryActiveSummaryMock).toHaveBeenCalledWith("admin-token", true);
    expect(within(unknownSection).getByRole("link", { name: i18n.t("backups.overview.openRecovery") }))
      .toHaveAttribute("href", "/app/backups/recovery");
    expect(within(unknownSection).queryByText(/0\s*(项恢复中|restoring)/)).not.toBeInTheDocument();
    unknownView.unmount();

    useRecoveryActiveSummaryMock.mockReturnValue({ count: 0, only: null });
    renderOverview();
    const zeroSection = screen.getByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(within(zeroSection).getByRole("link", { name: i18n.t("backups.overview.openRecovery") }))
      .toHaveAttribute("href", "/app/backups/recovery");
    expect(within(zeroSection).queryByText(/0\s*(项恢复中|restoring)/)).not.toBeInTheDocument();
  });

  it("links active restore counts to the active section while recovery is enabled", () => {
    useRecoveryActiveSummaryMock.mockReturnValue({ count: 2, only: null });
    renderOverview();
    const nextSteps = screen.getByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(within(nextSteps).getByRole("link", { name: i18n.t("recoveryHistory.overviewActive", { count: 2 }) }))
      .toHaveAttribute("href", "/app/backups/recovery#recovery-active");
  });

  it("disables active summary reads while recovery capability is off and preserves the files deep link", () => {
    useBackupAssetsStatusMock.mockReturnValue({
      value: backupGaReadiness({
        capabilities: { ...backupGaReadiness().capabilities, recovery: false },
        optional_disabled: ["recovery"],
      }),
      loading: false,
      failed: false,
      pending: null,
      outcome: null,
      refresh: vi.fn(),
      run: vi.fn(),
    });

    renderOverview("/app/backups/overview", "/app/backups/data?view=search");
    expect(useRecoveryActiveSummaryMock).toHaveBeenCalledWith("admin-token", false);
    const nextSteps = screen.getByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(within(nextSteps).getByRole("link", { name: i18n.t("backups.overview.browseFiles") }))
      .toHaveAttribute("href", "/app/backups/data?view=search");
    expect(within(nextSteps).getByRole("link", { name: i18n.t("backups.overview.openRecovery") }))
      .toHaveAttribute("href", "/app/backups/recovery");
  });

  it("omits admin status and settings while preserving browse access for operators and read-only view for viewers", () => {
    authRef.current = { token: "op-token", role: "operator", authTransitioning: false };
    const opView = renderOverview();
    expect(useBackupAssetsStatusMock).toHaveBeenCalledWith(null);
    expect(useRecoveryActiveSummaryMock).toHaveBeenCalledWith(null, false);
    expect(screen.queryByTestId("mock-service-status")).not.toBeInTheDocument();
    expect(screen.queryByTestId("mock-settings")).not.toBeInTheDocument();
    const opNextSteps = screen.getByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(within(opNextSteps).getByRole("link", { name: i18n.t("backups.overview.browseFiles") }))
      .toHaveAttribute("href", "/app/backups/data");
    expect(within(opNextSteps).queryByRole("link", { name: i18n.t("backups.overview.openRecovery") }))
      .not.toBeInTheDocument();
    opView.unmount();

    authRef.current = { token: "viewer-token", role: "viewer", authTransitioning: false };
    renderOverview();
    const viewerNextSteps = screen.getByRole("region", { name: i18n.t("backups.overview.nextTitle") });
    expect(within(viewerNextSteps).queryAllByRole("link")).toHaveLength(0);
  });

  it("opens the admin settings disclosure for settings hash deep links", async () => {
    const user = userEvent.setup();
    renderOverview("/app/backups/overview#backup-assets-settings");
    const settings = screen.getByRole("region", { name: i18n.t("backups.overview.settingsTitle") });
    const disclosure = settings.querySelector("details") as HTMLDetailsElement;
    expect(disclosure.open).toBe(true);

    await user.click(within(settings).getByText(i18n.t("backups.overview.settingsTitle")));
    expect(disclosure.open).toBe(false);
  });
});
