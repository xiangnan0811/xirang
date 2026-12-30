import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import i18n, { setLanguage } from "@/i18n";
import { BACKUP_GA_CAPABILITIES } from "@/lib/api/backup-ga-api";
import { runAxe } from "@/test/a11y-helpers";
import { backupGaReadiness } from "@/test/backup-ga-fixtures";
import { NO_CAPABILITIES } from "@/test/mocks/backup-ga-readiness";

import { AuthContext, type AuthContextValue } from "@/context/auth-context.shared";
import { BackupAssetsSettingsPanel } from "./backup-assets-settings-panel";
import { BackupAssetsStatusNotice, BackupAssetsStatusPanel } from "./backup-assets-status-panel";
import type { BackupAssetsStatus } from "./use-backup-assets-status";

const t = (key: string, options?: Record<string, unknown>) => i18n.t(`backupAssets.service.${key}`, options);

function status(overrides: Record<string, unknown> = {}, rest: Partial<BackupAssetsStatus> = {}): BackupAssetsStatus {
  return {
    value: backupGaReadiness(overrides), loading: false, failed: false, pending: null, outcome: null,
    refresh: vi.fn(), run: vi.fn(), ...rest,
  };
}

function show(ui: React.ReactElement, path = "/app/backups/overview") {
  return render(<MemoryRouter initialEntries={[path]}><main>{ui}</main></MemoryRouter>);
}

const blocked = {
  state: "blocked",
  capabilities: NO_CAPABILITIES,
  retrying: true,
  actions: ["disable", "retry"],
  issues: [
    { code: "unsupported", task_ids: [8], action: "none" },
    { code: "backup_blocked", task_ids: [12, 4], action: "tasks" },
    { code: "retention_paused", task_ids: [], action: "repositories" },
    { code: "configuration_invalid", task_ids: [], action: "settings" },
  ],
};

describe("BackupAssetsStatusPanel", () => {
  afterEach(async () => {
    cleanup();
    await setLanguage("zh");
  });

  it("stays quiet in a single compact row while everything works and never asks for a confirmation", () => {
    const { container } = show(<BackupAssetsStatusPanel status={status()} />);
    expect(container.querySelector("#backup-assets-ga")).toHaveAttribute("data-compact", "true");
    expect(screen.getByRole("status")).toHaveTextContent(t("state.running"));
    expect(screen.queryByRole("list")).not.toBeInTheDocument();
    expect(screen.queryByText(t("unavailable"))).not.toBeInTheDocument();
    const recheckButton = screen.getByRole("button", { name: t("recheck") });
    expect(screen.getAllByRole("button")).toEqual([recheckButton]);
    expect(recheckButton).toHaveAccessibleDescription(t("recheckEffects"));
  });

  it("does not present a running service with a missing capability as fully working", () => {
    show(<BackupAssetsStatusPanel status={status({ capabilities: { ...NO_CAPABILITIES, browse: true } })} />);
    const missing = screen.getByText(t("unavailable")).nextElementSibling;
    for (const capability of BACKUP_GA_CAPABILITIES.filter((name) => name !== "browse")) {
      expect(missing).toHaveTextContent(t(`capability.${capability}`));
    }
    expect(missing).not.toHaveTextContent(t("capability.browse"));
  });

  it("separates features that are configured off from features that fail", () => {
    const capabilities = { ...backupGaReadiness().capabilities, recovery: false, export: false };
    const view = show(<BackupAssetsStatusPanel status={status({ capabilities, optional_disabled: ["recovery", "export"] })} />);
    expect(screen.getByText(t("turnedOff")).nextElementSibling)
      .toHaveTextContent(`${t("capability.recovery")}${t("listSeparator")}${t("capability.export")}`);
    expect(screen.queryByText(t("unavailable"))).not.toBeInTheDocument();
    expect(screen.queryByText(t("available"))).not.toBeInTheDocument();
    view.unmount();

    // Recovery was requested and does not work; only export was left off.
    show(<BackupAssetsStatusPanel status={status({ state: "partial", capabilities, optional_disabled: ["export"] })} />);
    expect(screen.getByText(t("unavailable")).nextElementSibling?.textContent).toBe(t("capability.recovery"));
    expect(screen.getByText(t("turnedOff")).nextElementSibling?.textContent).toBe(t("capability.export"));
  });

  it("announces the state in the page language and keeps scope note outside the live status region", () => {
    show(<BackupAssetsStatusPanel status={status()} />);
    const liveStatus = screen.getByRole("status");
    expect(liveStatus.textContent).toBe(`${t("state.running")}${t("summary.running")}`);
    expect(screen.getByText(t("scopeNote"))).toBeInTheDocument();
    expect(liveStatus).not.toHaveTextContent(t("scopeNote"));
  });

  it("ignores duplicate retry clicks while a refresh is already loading", async () => {
    const user = userEvent.setup();
    const loadingRetry = status(blocked, { failed: true, loading: true });
    show(<BackupAssetsStatusPanel status={loadingRetry} />);
    const retryButton = screen.getByRole("button", { name: i18n.t("common.retry") });
    expect(retryButton).toHaveAttribute("aria-busy", "true");
    expect(retryButton).toHaveAttribute("aria-disabled", "true");
    await user.click(retryButton);
    expect(loadingRetry.refresh).not.toHaveBeenCalled();
  });

  it("lists the most urgent problem first with the exact tasks and where to act", () => {
    const { container } = show(<BackupAssetsStatusPanel status={status(blocked)} />);
    expect(container.querySelector("#backup-assets-ga")).not.toHaveAttribute("data-compact");
    const items = within(screen.getByRole("list", { name: t("issues") })).getAllByRole("listitem");
    expect(items.map((item) => item.dataset.issue)).toEqual([
      "backup_blocked", "configuration_invalid", "retention_paused", "unsupported",
    ]);
    expect(within(items[0]).getByRole("link")).toHaveAttribute("href", "/app/tasks?taskIds=4,12");
    expect(within(items[1]).getByRole("link")).toHaveAttribute("href", "/app/backups/overview#backup-assets-settings");
    expect(within(items[2]).getByRole("link")).toHaveAttribute("href", "/app/backups/data?view=repositories");
    expect(within(items[3]).queryByRole("link")).not.toBeInTheDocument();
    expect(screen.getByText(t("retrying"))).toBeInTheDocument();
  });

  it("offers only the actions the server allows", async () => {
    const user = userEvent.setup();
    const off = status({ state: "disabled", requested: false, capabilities: NO_CAPABILITIES, actions: ["enable"] });
    const view = show(<BackupAssetsStatusPanel status={off} />);
    await user.click(screen.getByRole("button", { name: t("enable") }));
    expect(off.run).toHaveBeenCalledWith("enable");
    expect(screen.queryByRole("button", { name: t("recheck") })).not.toBeInTheDocument();
    view.unmount();

    show(<BackupAssetsStatusPanel status={status({ state: "disabled", requested: false, actions: [] })} />);
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });

  it("explains a refused change and marks an outdated state", async () => {
    const user = userEvent.setup();
    const stale = status(blocked, { failed: true, outcome: { operation: "enable", result: "conflict" } });
    show(<BackupAssetsStatusPanel status={stale} />);
    expect(screen.getByText(t("outcome.setting.conflict"))).toBeInTheDocument();
    expect(screen.getByText(t("stale"))).toBeInTheDocument();
    expect(screen.getByRole("button", { name: t("recheck") })).toBeDisabled();
    expect(screen.getByText(t("recheckEffects"))).toBeVisible();
    await user.click(screen.getByRole("button", { name: i18n.t("common.retry") }));
    expect(stale.refresh).toHaveBeenCalledTimes(1);
  });

  it("reports a first read that failed instead of an empty or healthy panel", () => {
    show(<BackupAssetsStatusPanel status={status({}, { value: null, failed: true })} />);
    expect(screen.getByText(t("loadFailed"))).toBeInTheDocument();
    expect(screen.queryByText(t("state.running"))).not.toBeInTheDocument();
  });

  it("focuses its heading when a link leads here", async () => {
    show(<BackupAssetsStatusPanel status={status()} />, "/app/backups/overview#backup-assets-ga");
    await waitFor(() => expect(screen.getByText(t("title"))).toHaveFocus());
  });

  it("keeps heading, status region, and recheck button DOM identity and focus across compact layout transitions", async () => {
    const view = show(<BackupAssetsStatusPanel status={status()} />, "/app/backups/overview#backup-assets-ga");
    const heading = screen.getByText(t("title"));
    const statusRegion = screen.getByRole("status");
    const recheckButton = screen.getByRole("button", { name: t("recheck") });
    await waitFor(() => expect(heading).toHaveFocus());
    expect(view.container.querySelector("#backup-assets-ga")).toHaveAttribute("data-compact", "true");

    view.rerender(
      <MemoryRouter initialEntries={["/app/backups/overview#backup-assets-ga"]}>
        <main><BackupAssetsStatusPanel status={status({}, { failed: true })} /></main>
      </MemoryRouter>,
    );
    expect(view.container.querySelector("#backup-assets-ga")).not.toHaveAttribute("data-compact");
    expect(screen.getByText(t("title"))).toBe(heading);
    expect(screen.getByRole("status")).toBe(statusRegion);
    expect(screen.getByRole("button", { name: t("recheck") })).toBe(recheckButton);
    expect(heading).toHaveFocus();

    view.rerender(
      <MemoryRouter initialEntries={["/app/backups/overview#backup-assets-ga"]}>
        <main><BackupAssetsStatusPanel status={status()} /></main>
      </MemoryRouter>,
    );
    expect(view.container.querySelector("#backup-assets-ga")).toHaveAttribute("data-compact", "true");
    recheckButton.focus();
    expect(recheckButton).toHaveFocus();

    view.rerender(
      <MemoryRouter initialEntries={["/app/backups/overview#backup-assets-ga"]}>
        <main>
          <BackupAssetsStatusPanel
            status={status({}, { outcome: { operation: "recheck", result: "done" } })}
          />
        </main>
      </MemoryRouter>,
    );
    expect(view.container.querySelector("#backup-assets-ga")).not.toHaveAttribute("data-compact");
    expect(screen.getByRole("button", { name: t("recheck") })).toBe(recheckButton);
    expect(recheckButton).toHaveFocus();
  });

  it.each(["zh", "en"] as const)("has no accessibility violations or raw codes in %s", async (language) => {
    await setLanguage(language);
    const { container } = show(
      <>
        <BackupAssetsStatusPanel status={status(blocked)} />
        <BackupAssetsSettingsPanel status={status(blocked)} />
        <BackupAssetsStatusNotice status={status(blocked)} />
      </>,
    );
    expect(await runAxe(container)).toHaveNoViolations();
    expect(container.textContent).not.toMatch(/backupAssets\.|_paused|backup_blocked|configuration_invalid/);
  });
});

describe("BackupAssetsStatusNotice", () => {
  it("appears only when files cannot be browsed", () => {
    const view = show(<BackupAssetsStatusNotice status={status({ state: "partial", issues: blocked.issues })} />);
    expect(view.container.querySelector("[data-testid]")).toBeNull();
    view.unmount();
    show(<BackupAssetsStatusNotice status={status(blocked)} />);
    expect(screen.getByRole("link", { name: t("open") })).toHaveAttribute("href", "/app/backups/overview#backup-assets-ga");
  });
});

describe("BackupAssetsSettingsPanel", () => {
  it("turns the service off only after its effects were shown", async () => {
    const user = userEvent.setup();
    const current = status();
    show(<BackupAssetsSettingsPanel status={current} />);
    const toggle = screen.getByRole("switch", { name: t("settings.switchLabel") });
    expect(toggle).toBeChecked();
    expect(toggle).toHaveAccessibleDescription(t("settings.source.default"));

    // The visible label operates the switch too.
    await user.click(screen.getByText(t("settings.switchLabel")));
    expect(screen.getByRole("alertdialog")).toHaveTextContent(t("settings.disableBody"));
    await user.click(screen.getByRole("button", { name: i18n.t("common.cancel") }));
    expect(current.run).not.toHaveBeenCalled();
    await user.click(toggle);
    await user.click(screen.getByRole("button", { name: t("settings.disable") }));
    expect(current.run).toHaveBeenCalledWith("disable");
  });

  it("shows the requested setting, not the running state, and locks it without permission to change", () => {
    show(<BackupAssetsSettingsPanel status={status({ ...blocked, source: "env", actions: ["retry"] })} />);
    const toggle = screen.getByRole("switch");
    expect(toggle).toBeChecked();
    expect(toggle).toBeDisabled();
    expect(toggle).toHaveAccessibleDescription(new RegExp(t("settings.locked")));
  });

  it("keeps diagnostics in a closed disclosure", () => {
    const { container } = show(<BackupAssetsSettingsPanel status={status()} />);
    expect(container.querySelector("details")).not.toHaveAttribute("open");
    expect(screen.getByText("0123456789ab")).toBeInTheDocument();
  });

  it("shows the compact Repositories & retention link on a healthy overview only for admins", () => {
    const authValue = (role: AuthContextValue["role"]): AuthContextValue => ({
      token: "tok",
      username: "user",
      role,
      userId: 1,
      totpEnabled: true,
      isAuthenticated: true,
      authTransitioning: false,
      beginTOTPActivation: vi.fn(() => 1),
      abortTOTPActivation: vi.fn(),
      completeTOTPActivation: vi.fn(() => true),
      login: vi.fn(),
      logout: vi.fn(),
      setTotpEnabled: vi.fn(),
      ensureStepUpProof: vi.fn(),
      clearStepUpProof: vi.fn(),
    });
    const label = t("openRepositoriesAndRetention");
    const adminView = render(
      <MemoryRouter initialEntries={["/app/backups/overview"]}>
        <AuthContext.Provider value={authValue("admin")}>
          <BackupAssetsStatusPanel status={status()} />
        </AuthContext.Provider>
      </MemoryRouter>,
    );
    expect(screen.getByRole("link", { name: label })).toHaveAttribute("href", "/app/backups/data?view=repositories");
    adminView.unmount();

    for (const role of ["operator", "viewer"] as const) {
      const view = render(
        <MemoryRouter initialEntries={["/app/backups/overview"]}>
          <AuthContext.Provider value={authValue(role)}>
            <BackupAssetsStatusPanel status={status()} />
          </AuthContext.Provider>
        </MemoryRouter>,
      );
      expect(screen.queryByRole("link", { name: label })).not.toBeInTheDocument();
      view.unmount();
    }
  });
});
