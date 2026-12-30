import "@testing-library/jest-dom/vitest";
import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { I18nextProvider } from "react-i18next";
import i18n, { setLanguage } from "@/i18n";
import { ThemeProvider } from "@/context/theme-context";
import { parseBackupAssetsRoute } from "@/features/backup-assets/backup-assets-route-state";
import { MobileNavigation } from "./mobile-navigation";

const savedSearchId = "e".repeat(32);
const filesSavedSearch = `?view=search&savedSearchId=${savedSearchId}`;

function renderWithProviders(initialEntry = "/app/overview", role: "admin" | "viewer" = "admin") {
  return render(
    <ThemeProvider>
      <I18nextProvider i18n={i18n}>
        <MemoryRouter initialEntries={[initialEntry]}>
          <MobileNavigation username="alice" role={role} onLogout={vi.fn()} onRefresh={vi.fn()} />
        </MemoryRouter>
      </I18nextProvider>
    </ThemeProvider>
  );
}

describe("MobileNavigation", () => {
  it("底部导航使用链接语义并标记当前页", async () => {
    await setLanguage("zh");
    renderWithProviders();

    expect(screen.getByRole("link", { name: "切换到概览" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "切换到节点" })).toBeInTheDocument();
  });

  it.each([
    ["zh", "更多", "更多：打开快捷菜单"],
    ["en", "More", "More: Open quick menu"],
  ] as const)("More tab name starts with its visible %s label and states the quick-menu purpose", async (lng, label, name) => {
    await setLanguage(lng);
    renderWithProviders();

    const moreButton = screen.getByRole("button", { name });
    expect(moreButton).toHaveTextContent(label);
    expect(moreButton).toHaveAttribute("aria-controls", "mobile-quick-menu");
    expect(moreButton).not.toHaveTextContent("nav.more");
  });

  it.each([
    ["/app/more", "viewer"],
    ["/app/settings", "viewer"],
    ["/app/backups/recovery", "viewer"],
    ["/app/audit", "admin"],
  ] as const)("marks the closed More tab as the location of %s", async (path, role) => {
    await setLanguage("zh");
    renderWithProviders(path, role);

    const more = screen.getByRole("button", { name: "更多：打开快捷菜单" });
    expect(more).toHaveAttribute("aria-current", "location");
    expect(more).toHaveAttribute("aria-expanded", "false");
    expect(more).toHaveClass("font-semibold");
    for (const tab of screen.getAllByRole("link")) expect(tab).not.toHaveAttribute("aria-current");
  });

  it.each([
    ["a primary tab", "/app/overview", "admin"],
    ["a page inside a primary tab", "/app/nodes/7", "admin"],
    ["a page the role is not offered", "/app/audit", "viewer"],
  ] as const)("leaves More unmarked on %s", async (_label, path, role) => {
    await setLanguage("zh");
    renderWithProviders(path, role);

    const more = screen.getByRole("button", { name: "更多：打开快捷菜单" });
    expect(more).not.toHaveAttribute("aria-current");
    expect(more).not.toHaveClass("font-semibold");
  });

  it("抽屉具备对话框语义并支持 Esc 关闭且焦点回到触发按钮", async () => {
    await setLanguage("zh");
    const user = userEvent.setup();

    renderWithProviders();

    const menuButton = screen.getByRole("button", { name: "更多：打开快捷菜单" });
    expect(menuButton).toHaveAttribute("aria-expanded", "false");

    await user.click(menuButton);
    expect(menuButton).toHaveAttribute("aria-expanded", "true");

    const drawerName = new RegExp(i18n.t("appShell.quickOps").replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
    const drawer = screen.getByRole("dialog", { name: drawerName });
    // Bottom bar keeps 4 primary links + More (5 items total)
    const bottomNav = screen.getByRole("navigation", { name: i18n.t("appShell.mobileNav") });
    expect(within(bottomNav).getAllByRole("link")).toHaveLength(4);
    expect(within(bottomNav).getAllByRole("button")).toHaveLength(1);

    // Drawer places backup group first, followed by operate, automate, observe, and pinned settings
    const backupLabel = within(drawer).getByText(i18n.t("nav.group.backup"));
    const operateLabel = within(drawer).getByText(i18n.t("nav.group.operate"));
    const automateLabel = within(drawer).getByText(i18n.t("nav.group.automate"));
    const observeLabel = within(drawer).getByText(i18n.t("nav.group.observe"));
    expect(backupLabel.compareDocumentPosition(operateLabel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(operateLabel.compareDocumentPosition(automateLabel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(automateLabel.compareDocumentPosition(observeLabel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(drawer).getAllByRole("link").slice(0, 3).map((link) => link.getAttribute("href"))).toEqual([
      "/app/backups/data",
      "/app/backups/overview",
      "/app/backups/recovery",
    ]);
    expect(within(drawer).getByRole("link", { name: i18n.t("nav.settings") })).toBeInTheDocument();

    fireEvent.keyDown(document, { key: "Escape" });

    await waitFor(() => {
      expect(screen.queryByRole("dialog", { name: drawerName })).not.toBeInTheDocument();
    });
    expect(menuButton).toHaveFocus();
  });

  it.each(["zh", "en"] as const)("cycles %s drawer focus and restores More after keyboard navigation", async lng => {
    await setLanguage(lng);
    const user = userEvent.setup();
    renderWithProviders();
    const more = within(screen.getByRole("navigation")).getByRole("button");
    more.focus();
    await user.keyboard("{Enter}");
    const drawer = within(screen.getByRole("dialog"));
    const buttons = drawer.getAllByRole("button");
    expect(buttons[0]).toHaveFocus();
    await user.tab({ shift: true });
    expect(buttons.at(-1)).toHaveFocus();
    await user.tab();
    expect(buttons[0]).toHaveFocus();
    await user.tab();
    expect(drawer.getAllByRole("link")[0]).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(more).toHaveFocus();
  });

  it("marks Backups current for nested and trailing backup paths", async () => {
    await setLanguage("zh");
    const user = userEvent.setup();
    renderWithProviders("/app/backups/data/");

    await user.click(screen.getByRole("button", { name: "更多：打开快捷菜单" }));
    const backups = screen.getByRole("link", { name: "备份文件" });
    expect(backups).toHaveAttribute("aria-current", "page");
    expect(backups).toHaveAttribute("href", "/app/backups/data");
  });

  it("lists the backup pages separately and marks only the open one, with a queryless Files href", async () => {
    await setLanguage("zh");
    const user = userEvent.setup();
    const overview = renderWithProviders("/app/backups/overview?foo=1");
    await user.click(screen.getByRole("button", { name: "更多：打开快捷菜单" }));
    expect(screen.getByRole("link", { name: "备份概览" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "备份文件" })).not.toHaveAttribute("aria-current");
    expect(screen.getByRole("link", { name: "备份文件" })).toHaveAttribute("href", "/app/backups/data");
    overview.unmount();

    renderWithProviders("/app/backups/recovery?planId=abc");
    await user.click(screen.getByRole("button", { name: "更多：打开快捷菜单" }));
    expect(screen.getByRole("link", { name: "恢复" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "备份文件" })).not.toHaveAttribute("aria-current");
    expect(screen.getByRole("link", { name: "备份文件" })).toHaveAttribute("href", "/app/backups/data");
  });

  it("places only permitted backup entries first in the drawer for viewer", async () => {
    await setLanguage("zh");
    const user = userEvent.setup();
    renderWithProviders("/app/overview", "viewer");

    await user.click(screen.getByRole("button", { name: "更多：打开快捷菜单" }));
    const drawer = screen.getByRole("dialog");
    expect(within(drawer).getByText(i18n.t("nav.group.backup"))).toBeInTheDocument();
    expect(within(drawer).getAllByRole("link").slice(0, 2).map((link) => link.getAttribute("href"))).toEqual([
      "/app/backups/overview",
      "/app/backups/recovery",
    ]);
    expect(within(drawer).queryByRole("link", { name: "备份文件" })).not.toBeInTheDocument();
  });

  it("preserves exact Files search on the Backups href only while on Files", async () => {
    await setLanguage("zh");
    const user = userEvent.setup();
    expect(parseBackupAssetsRoute("/app/backups/data", filesSavedSearch)).toMatchObject({
      status: "valid",
      state: { page: "data", view: "search", savedSearchId },
    });
    renderWithProviders(`/app/backups/data${filesSavedSearch}`);

    await user.click(screen.getByRole("button", { name: "更多：打开快捷菜单" }));
    expect(screen.getByRole("link", { name: "备份文件" })).toHaveAttribute(
      "href",
      `/app/backups/data${filesSavedSearch}`,
    );
  });

  it.each(["zh", "en"] as const)("names the bottom navigation landmark with %s translated copy", async (lng) => {
    await setLanguage(lng);
    renderWithProviders();

    const name = i18n.getResource(lng, "translation", "appShell.mobileNav");
    expect(name).toEqual(expect.any(String));
    expect(screen.getByRole("navigation", { name })).toBeInTheDocument();
    expect(screen.queryByRole("navigation", { name: "appShell.mobileNav" })).not.toBeInTheDocument();
  });
});
