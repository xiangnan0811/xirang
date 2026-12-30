import { afterEach, describe, it, expect, vi, beforeEach } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, MemoryRouter, Route, RouterProvider, Routes, type InitialEntry } from "react-router-dom";
import {
  bumpAuthSessionGeneration,
  clearAuthTransitionBarrier,
  isAuthTransitionActive,
  rememberAuthIdentity,
} from "@/lib/api/core";
import { createNotificationConfigReturn } from "@/lib/notification-config-context";
import { NotificationConfigLink, NotificationConfigLinks } from "@/components/notification-config-links";
import { apiClient } from "@/lib/api/client";
import type { UserRecord } from "@/types/domain";
import { SettingsPage } from "./settings-page";

type Role = "admin" | "operator" | "viewer";

const authState = vi.hoisted(() => ({
  current: {
    token: "test-token" as string | null,
    username: "admin",
    role: "admin" as Role | null,
  },
}));

function setAuthIdentity(token: string | null, role: Role | null, username = role ?? "anonymous") {
  rememberAuthIdentity(token, role);
  authState.current = {
    token,
    username,
    role,
  };
}

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => authState.current,
}));

vi.mock("react-i18next", () => {
  const t = (key: string, options?: Record<string, unknown>) => {
    if (typeof options?.count === "number") return `${key}:${options.count}`;
    if (typeof options?.id === "string" || typeof options?.id === "number") return `${key}:${options.id}`;
    return key;
  };
  const i18n = { language: "zh", changeLanguage: vi.fn() };
  return {
    useTranslation: () => ({ t, i18n }),
    initReactI18next: { type: "3rdParty", init: vi.fn() },
  };
});

vi.mock("@/context/theme-context.hooks", () => ({
  useTheme: () => ({
    theme: "system",
    setTheme: vi.fn(),
    density: "comfortable",
    setDensity: vi.fn(),
    powerMode: "normal",
    setPowerMode: vi.fn(),
  }),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    changePassword: vi.fn(),
    exportConfig: vi.fn().mockResolvedValue({}),
    getUsers: vi.fn().mockResolvedValue([]),
    createUser: vi.fn(),
    updateUser: vi.fn(),
    deleteUser: vi.fn(),
  },
}));

vi.mock("./settings-page.personal", () => ({
  PersonalTab: () => <div>settings.personal.title</div>,
}));

vi.mock("./settings-page.account", () => ({
  AccountTab: () => <div>settings.account.title</div>,
}));

vi.mock("./settings-page.channels", () => ({
  ChannelsTab: () => <div>settings.channels.title</div>,
}));

vi.mock("./settings-page.silences", () => ({
  SilencesPanel: () => <div>settings.silences.title</div>,
}));

vi.mock("./settings-page.system", () => ({
  SystemTab: () => <div>settings.system.title</div>,
}));

vi.mock("./settings-page.maintenance", () => ({
  MaintenanceTab: () => <div>settings.maintenance.title</div>,
}));

vi.mock("./settings-page.escalation", () => ({
  SettingsPageEscalation: () => <div>escalation.tabTitle</div>,
}));

function usersSettingsSurface() {
  return (
    <MemoryRouter initialEntries={["/app/settings?tab=users"]}>
      <Routes>
        <Route path="/app/settings" element={<SettingsPage />} />
      </Routes>
    </MemoryRouter>
  );
}

function renderSettingsPage(initialEntries: InitialEntry[] = ["/app/settings"]) {
  const router = createMemoryRouter(
    [
      { path: "/app/settings", element: <SettingsPage /> },
      { path: "/app/notifications", element: <div>notifications-page</div> },
    ],
    { initialEntries }
  );
  return {
    router,
    ...render(<RouterProvider router={router} />),
  };
}

/** Returns a switch for turning the device: true below the `md` breakpoint. */
function stubPhoneLayout(initial: boolean) {
  let phone = initial;
  const listeners = new Set<() => void>();
  vi.stubGlobal("matchMedia", (query: string) => ({
    get matches() { return phone && query === "(max-width: 767px)"; },
    media: query,
    addEventListener: (_type: string, listener: () => void) => { listeners.add(listener); },
    removeEventListener: (_type: string, listener: () => void) => { listeners.delete(listener); },
  }));
  return (next: boolean) => act(() => {
    phone = next;
    listeners.forEach((listener) => listener());
  });
}

describe("SettingsPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  beforeEach(() => {
    vi.clearAllMocks();
    if (isAuthTransitionActive()) clearAuthTransitionBarrier();
    bumpAuthSessionGeneration();
    setAuthIdentity("test-token", "admin");
    vi.mocked(apiClient.getUsers).mockReset();
    vi.mocked(apiClient.getUsers).mockResolvedValue([]);
    vi.mocked(apiClient.createUser).mockReset();
    vi.mocked(apiClient.updateUser).mockReset();
    vi.mocked(apiClient.deleteUser).mockReset();
  });

  it("renders the workbench header without redundant admin or tab-count badges", () => {
    renderSettingsPage();

    expect(screen.getByRole("heading", { name: "settings.title" })).toBeInTheDocument();
    expect(screen.getByText("settings.adminPageDesc")).toBeInTheDocument();
    expect(screen.queryByText("users.roles.admin")).not.toBeInTheDocument();
    expect(screen.queryByText("8 · settings.tabListLabel")).not.toBeInTheDocument();
    expect(screen.getByRole("tablist", { name: "settings.tabListLabel" })).toBeInTheDocument();
  });

  it("renders 8 tabs for admin", () => {
    renderSettingsPage();
    expect(screen.getByRole("tab", { name: "settings.tabs.personal" })).toBeDefined();
    expect(screen.getByRole("tab", { name: "settings.tabs.account" })).toBeDefined();
    expect(screen.getByRole("tab", { name: "settings.tabs.users" })).toBeDefined();
    expect(screen.getByRole("tab", { name: "settings.tabs.channels" })).toBeDefined();
    expect(screen.getByRole("tab", { name: "settings.tabs.system" })).toBeDefined();
    expect(screen.getByRole("tab", { name: "settings.tabs.maintenance" })).toBeDefined();
  });

  it("shows personal tab content by default", () => {
    renderSettingsPage();
    expect(screen.getByText("settings.personal.title")).toBeDefined();
  });

  it("each tab aria-controls points to a mounted panel shell and only active content mounts", () => {
    renderSettingsPage();
    const tabs = screen.getAllByRole("tab");
    const tabIds = ["personal", "account", "users", "channels", "silences", "escalation", "system", "maintenance"];
    expect(tabs).toHaveLength(tabIds.length);
    tabs.forEach((tab, i) => {
      const panelId = `settings-panel-${tabIds[i]}`;
      expect(tab).toHaveAttribute("id", `settings-tab-${tabIds[i]}`);
      expect(tab).toHaveAttribute("aria-controls", panelId);
      const panel = document.getElementById(panelId);
      expect(panel).not.toBeNull();
      expect(panel).toHaveAttribute("role", "tabpanel");
      expect(panel).toHaveAttribute("aria-labelledby", `settings-tab-${tabIds[i]}`);
      if (tabIds[i] === "personal") {
        expect(panel).not.toHaveAttribute("hidden");
        expect(panel?.textContent).toContain("settings.personal.title");
      } else {
        expect(panel).toHaveAttribute("hidden");
        expect(panel).toBeEmptyDOMElement();
      }
    });
    expect(screen.queryByText("settings.account.title")).not.toBeInTheDocument();
    expect(screen.queryByText("settings.system.title")).not.toBeInTheDocument();
    expect(apiClient.getUsers).not.toHaveBeenCalled();
  });

  it("active tabpanel has id and aria-labelledby matching active tab", () => {
    renderSettingsPage();
    const panel = screen.getByRole("tabpanel");
    expect(panel).toHaveAttribute("id", "settings-panel-personal");
    expect(panel).toHaveAttribute("aria-labelledby", "settings-tab-personal");
  });

  it("respects initial tab from query string", () => {
    renderSettingsPage(["/app/settings?tab=system"]);

    expect(screen.getByRole("tab", { name: "settings.tabs.system" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel")).toHaveAttribute("id", "settings-panel-system");
  });

  it("syncs active tab when search params change after mount", async () => {
    const { router } = renderSettingsPage(["/app/settings?tab=personal"]);

    act(() => {
      void router.navigate("/app/settings?tab=maintenance");
    });

    await waitFor(() => {
      expect(screen.getByRole("tab", { name: "settings.tabs.maintenance" })).toHaveAttribute("aria-selected", "true");
      expect(screen.getByRole("tabpanel")).toHaveAttribute("id", "settings-panel-maintenance");
    });
  });

  it("supports keyboard navigation across tabs and scrolls active tab into view", async () => {
    const user = userEvent.setup();
    const scrollIntoView = vi.fn();
    const originalScrollIntoView = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = scrollIntoView;
    try {
      renderSettingsPage(["/app/settings?tab=personal"]);

      const personalTab = screen.getByRole("tab", { name: "settings.tabs.personal" });
      personalTab.focus();

      await user.keyboard("{ArrowRight}");

      const accountTab = screen.getByRole("tab", { name: "settings.tabs.account" });
      expect(accountTab).toHaveAttribute("aria-selected", "true");
      expect(accountTab).toHaveAttribute("tabindex", "0");
      expect(personalTab).toHaveAttribute("tabindex", "-1");
      expect(accountTab).toHaveFocus();
      expect(screen.getByRole("tabpanel")).toHaveAttribute("id", "settings-panel-account");
      expect(screen.getByText("settings.account.title")).toBeInTheDocument();
      expect(document.getElementById("settings-panel-personal")).toHaveAttribute("hidden");
      expect(document.getElementById("settings-panel-personal")).toBeEmptyDOMElement();

      await user.keyboard("{End}");
      const maintenanceTab = screen.getByRole("tab", { name: "settings.tabs.maintenance" });
      expect(maintenanceTab).toHaveAttribute("aria-selected", "true");
      expect(maintenanceTab).toHaveFocus();
      expect(screen.getByRole("tabpanel")).toHaveAttribute("id", "settings-panel-maintenance");

      await user.keyboard("{Home}");
      expect(personalTab).toHaveAttribute("aria-selected", "true");
      expect(personalTab).toHaveFocus();

      await user.keyboard("{ArrowLeft}");
      expect(maintenanceTab).toHaveAttribute("aria-selected", "true");
      expect(maintenanceTab).toHaveFocus();
      expect(scrollIntoView).toHaveBeenCalledWith({
        behavior: "auto",
        block: "nearest",
        inline: "nearest",
      });
    } finally {
      HTMLElement.prototype.scrollIntoView = originalScrollIntoView;
    }
  });

  it("keeps only the tab in the address and all history state when switching tabs", async () => {
    const user = userEvent.setup();
    const state = { securityReturnTo: "/app/backups/data", keep: "yes" };
    const { router } = renderSettingsPage([
      { pathname: "/app/settings", search: "?tab=personal&unexpected=red", hash: "#fragment", state },
    ]);

    await user.click(screen.getByRole("tab", { name: "settings.tabs.account" }));

    expect(router.state.location).toMatchObject({ pathname: "/app/settings", search: "?tab=account", hash: "", state });
    expect(router.state.historyAction).toBe("REPLACE");
  });

  it("offers every view in one grouped select on phones and keeps focus there", async () => {
    stubPhoneLayout(true);
    const user = userEvent.setup();
    const { router } = renderSettingsPage(["/app/settings?tab=personal"]);

    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    const select = screen.getByRole("combobox", { name: "settings.tabListLabel" });
    const groups = within(select).getAllByRole("group");
    expect(groups.map((group) => [
      group.getAttribute("label"),
      ...within(group).getAllByRole("option").map((option) => option.getAttribute("value")),
    ])).toEqual([
      ["settings.groups.personal", "personal", "account"],
      ["settings.groups.notifications", "channels", "silences", "escalation"],
      ["settings.groups.system", "users", "system", "maintenance"],
    ]);

    await user.selectOptions(select, "maintenance");
    expect(router.state.location.search).toBe("?tab=maintenance");
    expect(screen.getByText("settings.maintenance.title")).toBeInTheDocument();
    expect(select).toHaveFocus();
  });

  it("keeps an unsaved draft when the device is turned", async () => {
    const turn = stubPhoneLayout(false);
    const user = userEvent.setup();
    renderSettingsPage(["/app/settings?tab=users"]);
    await screen.findByText("users.emptyTitle");
    const draft = screen.getByRole("textbox", { name: "users.newUsername" });
    await user.type(draft, "ada");

    turn(true);
    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "settings.tabListLabel" })).toHaveValue("users");
    expect(screen.getByRole("textbox", { name: "users.newUsername" })).toBe(draft);

    turn(false);
    expect(screen.getByRole("tab", { name: "settings.tabs.users" })).toHaveAttribute("aria-selected", "true");
    expect(draft).toBeInTheDocument();
    expect(draft).toHaveValue("ada");
    expect(apiClient.getUsers).toHaveBeenCalledTimes(1);
  });

  it.each([
    ["operator", "maintenance", true],
    ["viewer", "channels", true],
    ["viewer", "account", false],
    ["viewer", "no-such-tab", false],
    ["admin", "maintenance", false],
    [null, "maintenance", false],
  ] as const)("tells %s about the %s tab: %s", (role, tab, told) => {
    setAuthIdentity("test-token", role);
    renderSettingsPage([`/app/settings?tab=${tab}`]);
    expect(screen.queryAllByText("settings.restrictedTabNotice")).toHaveLength(told ? 1 : 0);
  });

  it("limits non-admin users to personal settings and account security", async () => {
    const user = userEvent.setup();
    setAuthIdentity("test-token", "viewer");

    renderSettingsPage(["/app/settings?tab=system"]);

    expect(screen.getAllByRole("tab")).toHaveLength(2);
    expect(screen.queryByText("2 · settings.tabListLabel")).not.toBeInTheDocument();
    const personalTab = screen.getByRole("tab", { name: "settings.tabs.personal" });
    const accountTab = screen.getByRole("tab", { name: "settings.tabs.account" });
    expect(personalTab).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("tab", { name: "settings.tabs.users" })).not.toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "settings.tabs.system" })).not.toBeInTheDocument();
    expect(document.getElementById("settings-panel-personal")).not.toBeNull();
    expect(document.getElementById("settings-panel-account")).toHaveAttribute("hidden");
    expect(document.getElementById("settings-panel-system")).toBeNull();
    expect(document.getElementById("settings-panel-users")).toBeNull();

    personalTab.focus();
    await user.keyboard("{ArrowRight}");
    expect(accountTab).toHaveAttribute("aria-selected", "true");
    expect(accountTab).toHaveFocus();
    await user.keyboard("{ArrowRight}");
    expect(personalTab).toHaveAttribute("aria-selected", "true");
    expect(personalTab).toHaveFocus();
    expect(apiClient.getUsers).not.toHaveBeenCalled();
  });

  it("names the create-user role from users.role and keeps the selected role", async () => {
    const user = userEvent.setup();
    renderSettingsPage(["/app/settings?tab=users"]);

    expect(
      await screen.findByRole("heading", { name: "users.userManagement" }),
    ).toBeInTheDocument();
    const roleSelect = screen.getByRole("combobox", { name: "users.role" });
    expect(roleSelect).toBeInstanceOf(HTMLSelectElement);
    expect(roleSelect).toHaveValue("operator");

    await user.selectOptions(roleSelect, "users.roles.admin");

    expect(await screen.findByText("users.emptyTitle")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "users.role" })).toHaveValue("admin");
  });

  it.each(["operator", "viewer"] as const)(
    "returns %s from the users settings URL to personal settings and still opens account without loading users",
    async (role) => {
      const user = userEvent.setup();
      setAuthIdentity("test-token", role);

      renderSettingsPage(["/app/settings?tab=users"]);

      expect(screen.getByRole("tab", { name: "settings.tabs.personal" })).toHaveAttribute("aria-selected", "true");
      expect(screen.getByText("settings.personal.title")).toBeInTheDocument();
      expect(screen.queryByRole("tab", { name: "settings.tabs.users" })).not.toBeInTheDocument();
      expect(screen.queryByRole("heading", { name: "users.userManagement" })).not.toBeInTheDocument();
      expect(apiClient.getUsers).not.toHaveBeenCalled();

      await user.click(screen.getByRole("tab", { name: "settings.tabs.account" }));

      expect(screen.getByRole("tab", { name: "settings.tabs.account" })).toHaveAttribute("aria-selected", "true");
      expect(screen.getByText("settings.account.title")).toBeInTheDocument();
      expect(apiClient.getUsers).not.toHaveBeenCalled();
    },
  );

  it("discards a pending user list on role loss and fetches a fresh list when admin access returns", async () => {
    let resolveUsers!: (users: UserRecord[]) => void;
    const pendingUsers = new Promise<UserRecord[]>((resolve) => { resolveUsers = resolve; });
    vi.mocked(apiClient.getUsers).mockReturnValueOnce(pendingUsers);
    const { rerender } = render(usersSettingsSurface());
    await waitFor(() => expect(apiClient.getUsers).toHaveBeenCalledTimes(1));

    setAuthIdentity("test-token", "viewer");
    rerender(usersSettingsSurface());

    await act(async () => {
      resolveUsers([{ id: 2, username: "stale-user", role: "admin" }]);
    });

    expect(screen.queryByText("stale-user")).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "users.userManagement" })).not.toBeInTheDocument();
    expect(apiClient.getUsers).toHaveBeenCalledTimes(1);

    vi.mocked(apiClient.getUsers).mockResolvedValueOnce([
      { id: 3, username: "fresh-user", role: "viewer" },
    ]);
    setAuthIdentity("test-token", "admin");
    rerender(usersSettingsSurface());

    expect(await screen.findByText("fresh-user")).toBeInTheDocument();
    expect(screen.queryByText("stale-user")).not.toBeInTheDocument();
    expect(apiClient.getUsers).toHaveBeenCalledTimes(2);
    expect(apiClient.getUsers).toHaveBeenNthCalledWith(2, "test-token");
  });

  it("creates, updates, and deletes a user through labelled role selectors", async () => {
    const user = userEvent.setup();
    const created: UserRecord = { id: 7, username: "ada", role: "viewer" };
    vi.mocked(apiClient.createUser).mockResolvedValue(created);
    vi.mocked(apiClient.updateUser).mockResolvedValue({ ...created, role: "admin" });
    vi.mocked(apiClient.deleteUser).mockResolvedValue(undefined);
    renderSettingsPage(["/app/settings?tab=users"]);

    expect(await screen.findByText("users.emptyTitle")).toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: "users.newUsername" }), "ada");
    await user.type(screen.getByLabelText("users.initialPassword"), "long-enough-pass");
    await user.selectOptions(screen.getByRole("combobox", { name: "users.role" }), "users.roles.viewer");
    await user.click(screen.getByRole("button", { name: "users.createUser" }));

    expect(await screen.findByText("ada")).toBeInTheDocument();
    expect(apiClient.createUser).toHaveBeenCalledWith("test-token", {
      username: "ada",
      password: "long-enough-pass",
      role: "viewer",
    });

    const roleSelect = screen.getByRole("combobox", { name: "users.roleForUser" });
    expect(roleSelect).toBeInstanceOf(HTMLSelectElement);
    await user.selectOptions(roleSelect, "users.roles.admin");
    await user.click(screen.getByRole("button", { name: "common.save" }));
    const cancelled = await screen.findByRole("alertdialog", { name: "settings.users.confirmRoleChangeTitle" });
    await user.click(within(cancelled).getByRole("button", { name: "common.cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(apiClient.updateUser).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "common.save" }));
    const confirmed = await screen.findByRole("alertdialog", { name: "settings.users.confirmRoleChangeTitle" });
    await user.click(within(confirmed).getByRole("button", { name: "settings.users.confirmRoleChangeAction" }));

    await waitFor(() => {
      expect(apiClient.updateUser).toHaveBeenCalledWith("test-token", 7, {
        role: "admin",
        password: undefined,
      });
      expect(screen.getByText("ada").parentElement?.textContent).toContain("ID: 7");
      expect(screen.getByText("ada").parentElement?.textContent).toContain("users.roles.admin");
    });

    await user.click(screen.getByRole("button", { name: "common.delete" }));
    const dialog = await screen.findByRole("alertdialog", { name: "users.confirmDeleteTitle" });
    await user.click(within(dialog).getByRole("button", { name: "common.delete" }));

    await waitFor(() => {
      expect(apiClient.deleteUser).toHaveBeenCalledWith("test-token", 7);
      expect(screen.queryByText("ada")).not.toBeInTheDocument();
    });
    expect(screen.getByText("users.emptyTitle")).toBeInTheDocument();
  });

  describe("notification config context", () => {
    it("renders wrap-return region for an alert target, focuses the active tab once, and preserves state across tabs", async () => {
      const user = userEvent.setup();
      const payload = createNotificationConfigReturn("42");
      expect(payload).not.toBeNull();

      const { router } = renderSettingsPage([
        {
          pathname: "/app/settings",
          search: "?tab=channels&securityReturnTo=/app/notifications",
          hash: "#config",
          state: { notificationConfigReturn: payload },
        },
      ]);

      const channelsTab = screen.getByRole("tab", { name: "settings.tabs.channels" });
      expect(channelsTab).toHaveAttribute("aria-selected", "true");
      expect(channelsTab).toHaveFocus();

      expect(screen.getByText("notifications.configContext.fromAlert:42")).toBeInTheDocument();
      expect(screen.getByText("notifications.configContext.manualReturnHint")).toBeInTheDocument();

      const returnLink = screen.getByRole("link", { name: "notifications.configContext.returnAlert" });
      expect(returnLink).toHaveAttribute("href", "/app/notifications?alert=42");

      // Switch to personal tab: region is hidden, but valid state is preserved
      await user.click(screen.getByRole("tab", { name: "settings.tabs.personal" }));
      expect(screen.queryByText("notifications.configContext.fromAlert:42")).not.toBeInTheDocument();
      expect(router.state.location.search).toBe("?tab=personal");
      expect(router.state.location.hash).toBe("");
      expect(router.state.location.state).toEqual({ notificationConfigReturn: payload });

      // Switch back to silences tab: region reappears, focus is not stolen back to channels
      await user.click(screen.getByRole("tab", { name: "settings.tabs.silences" }));
      expect(screen.getByText("notifications.configContext.fromAlert:42")).toBeInTheDocument();
      const silencesTab = screen.getByRole("tab", { name: "settings.tabs.silences" });
      expect(silencesTab).toHaveFocus();

      // Return navigation carries only the notificationConfigReturn key
      await user.click(screen.getByRole("link", { name: "notifications.configContext.returnAlert" }));
      expect(router.state.location.pathname).toBe("/app/notifications");
      expect(router.state.location.search).toBe("?alert=42");
      expect(router.state.location.state).toEqual({ notificationConfigReturn: payload });
    });

    it("renders return link for list context without alert ID", () => {
      const payload = createNotificationConfigReturn(null);
      expect(payload).not.toBeNull();

      renderSettingsPage([
        {
          pathname: "/app/settings",
          search: "?tab=escalation",
          state: { notificationConfigReturn: payload },
        },
      ]);

      expect(screen.getByText("notifications.configContext.fromList")).toBeInTheDocument();
      const returnLink = screen.getByRole("link", { name: "notifications.configContext.returnList" });
      expect(returnLink).toHaveAttribute("href", "/app/notifications");
    });

    it("cleans up invalid or expired notification context while preserving query params, hash and other state", async () => {
      const invalidPayload = { version: 1, source: "notifications", alertId: "42", owner: "expired-epoch:0" };
      const { router } = renderSettingsPage([
        {
          pathname: "/app/settings",
          search: "?tab=channels&mode=compact",
          hash: "#details",
          state: { keep: "yes", notificationConfigReturn: invalidPayload },
        },
      ]);

      await waitFor(() => {
        expect(router.state.location.state).toEqual({ keep: "yes" });
      });
      expect(router.state.location.search).toBe("?tab=channels&mode=compact");
      expect(router.state.location.hash).toBe("#details");
      expect(screen.queryByText("notifications.configContext.manualReturnHint")).not.toBeInTheDocument();
    });

    it("synchronously hides return region and prevents stale navigation after session generation advances", async () => {
      const user = userEvent.setup();
      const payload = createNotificationConfigReturn("42");
      expect(payload).not.toBeNull();

      renderSettingsPage([
        {
          pathname: "/app/settings",
          search: "?tab=channels",
          state: { notificationConfigReturn: payload },
        },
      ]);

      const returnLink = screen.getByRole("link", { name: "notifications.configContext.returnAlert" });
      act(() => {
        bumpAuthSessionGeneration();
      });
      await user.click(returnLink);

      expect(screen.queryByText("notifications.configContext.returnAlert")).not.toBeInTheDocument();
    });
  });

  describe("NotificationConfigLinks and NotificationConfigLink", () => {
    it("renders channels, silences, and escalation links with description for valid alert target", () => {
      render(
        <MemoryRouter>
          <NotificationConfigLinks alertId="alert-42" />
        </MemoryRouter>
      );

      const nav = screen.getByRole("navigation", { name: "notifications.configNavLabel" });
      expect(nav).toBeInTheDocument();
      expect(within(nav).getByRole("link", { name: "notifications.configChannels" })).toHaveAttribute(
        "href",
        "/app/settings?tab=channels"
      );
      expect(within(nav).getByRole("link", { name: "notifications.configSilences" })).toHaveAttribute(
        "href",
        "/app/settings?tab=silences"
      );
      expect(within(nav).getByRole("link", { name: "notifications.configEscalation" })).toHaveAttribute(
        "href",
        "/app/settings?tab=escalation"
      );
      expect(within(nav).getByText("notifications.configContext.forAlert")).toBeInTheDocument();
    });

    it("renders links without description for list target (alertId null)", () => {
      render(
        <MemoryRouter>
          <NotificationConfigLinks alertId={null} />
        </MemoryRouter>
      );

      const nav = screen.getByRole("navigation", { name: "notifications.configNavLabel" });
      expect(nav).toBeInTheDocument();
      expect(screen.queryByText("notifications.configContext.forAlert")).not.toBeInTheDocument();
    });

    it("hides entire group for invalid non-null alert ID without downgrading to list", () => {
      const { container } = render(
        <MemoryRouter>
          <NotificationConfigLinks alertId="invalid-id" />
        </MemoryRouter>
      );

      expect(container).toBeEmptyDOMElement();
    });

    it("hides for non-admin user", () => {
      setAuthIdentity("test-token", "viewer");
      const { container } = render(
        <MemoryRouter>
          <NotificationConfigLinks alertId="42" />
        </MemoryRouter>
      );

      expect(container).toBeEmptyDOMElement();
    });

    it("prevents stale navigation when session is invalidated before click", async () => {
      const user = userEvent.setup();
      const router = createMemoryRouter([
        {
          path: "/",
          element: (
            <NotificationConfigLink tab="channels" alertId="42">
              Go to channels
            </NotificationConfigLink>
          ),
        },
        {
          path: "/app/settings",
          element: <div>settings-page</div>,
        },
      ]);
      render(<RouterProvider router={router} />);

      const link = screen.getByRole("link", { name: "Go to channels" });
      // Change core ownership without notifying React: the rendered click handler itself must reject it.
      rememberAuthIdentity("other-session", "admin");
      await user.click(link);

      expect(router.state.location.pathname).toBe("/");
    });
  });
});
