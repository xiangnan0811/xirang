import { useEffect, useMemo, useRef, useState } from "react";
import { Link, NavLink, useLocation } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { LogOut, MoreHorizontal, RefreshCw, X } from "lucide-react";
import {
  backupFilesHref,
  BACKUP_FILES_PATH,
  getExpandedNavItems,
  groupNavItems,
  isExpandedNavItemActive,
  isNavPathActive,
  type NavItem,
} from "@/components/layout/navigation";
import { ThemeToggle } from "@/components/theme-toggle";
import { DisplayPreferencesToggle } from "@/components/display-preferences-toggle";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import type { UserRecord } from "@/types/domain";

type MobileNavigationProps = {
  username: string | null;
  role: UserRecord["role"] | null;
  onLogout: () => void;
  onRefresh: () => void;
};

export function MobileNavigation({ username, role, onLogout, onRefresh }: MobileNavigationProps) {
  const { t } = useTranslation();
  const location = useLocation();
  const [drawerOpen, setDrawerOpen] = useState(false);
  const moreButtonRef = useRef<HTMLButtonElement | null>(null);
  const drawerRef = useRef<HTMLElement | null>(null);
  const navItems = useMemo(() => getExpandedNavItems(role), [role]);
  const drawerId = "mobile-quick-menu";
  const drawerTitleId = "mobile-quick-menu-title";

  // The 4 primary tabs shown in the bottom bar
  const primaryTabs = useMemo(() => navItems.filter((item) => item.mobileTab === true), [navItems]);

  // Items shown in the "More" drawer (everything not in primary tabs), grouped like desktop navigation
  const groupedDrawerItems = useMemo(
    () => groupNavItems(navItems.filter((item) => item.mobileTab !== true)),
    [navItems]
  );

  // Pages without a tab of their own are reached through More, so More shows where the user is.
  const inMoreSection = isNavPathActive("/app/more", location.pathname)
    || navItems.some((item) => item.mobileTab !== true && isExpandedNavItemActive(item, location.pathname));
  const moreHighlighted = drawerOpen || inMoreSection;

  const collectFocusableNodes = () => {
    if (!drawerRef.current) {
      return [] as HTMLElement[];
    }
    const candidates = drawerRef.current.querySelectorAll<HTMLElement>(
      "a[href], button:not([disabled]), [tabindex]:not([tabindex='-1'])"
    );
    return Array.from(candidates).filter((node) => !node.hasAttribute("disabled"));
  };

  useEffect(() => {
    if (!drawerOpen) return;

    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";

    collectFocusableNodes()[0]?.focus();

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        setDrawerOpen(false);
        return;
      }

      if (event.key !== "Tab") {
        return;
      }

      const focusableNodes = collectFocusableNodes();
      if (focusableNodes.length === 0) {
        return;
      }

      const firstNode = focusableNodes[0];
      const lastNode = focusableNodes[focusableNodes.length - 1];
      const activeElement = document.activeElement as HTMLElement | null;

      if (event.shiftKey) {
        if (!activeElement || activeElement === firstNode || !drawerRef.current?.contains(activeElement)) {
          event.preventDefault();
          lastNode.focus();
        }
        return;
      }

      if (activeElement === lastNode || !drawerRef.current?.contains(activeElement)) {
        event.preventDefault();
        firstNode.focus();
      }
    };

    const buttonElement = moreButtonRef.current;

    document.addEventListener("keydown", handleKeyDown);
    return () => {
      document.body.style.overflow = previousOverflow;
      document.removeEventListener("keydown", handleKeyDown);
      if (buttonElement?.isConnected) buttonElement.focus({ preventScroll: true });
    };
  }, [drawerOpen]);

  const renderDrawerLink = (item: NavItem) => {
    const Icon = item.icon;
    const active = isExpandedNavItemActive(item, location.pathname);
    return (
      <Link
        key={item.path}
        to={item.path === BACKUP_FILES_PATH ? backupFilesHref(location.pathname, location.search) : item.path}
        onClick={() => setDrawerOpen(false)}
        aria-current={active ? "page" : undefined}
        className={cn(
          "flex min-h-11 items-center gap-2.5 rounded-lg border px-3 py-2 text-sm transition-[color,background-color,opacity] duration-200",
          active
            ? "border-primary/35 bg-[hsl(var(--nav-active))] text-[hsl(var(--nav-active-foreground))]"
            : "border-transparent text-muted-foreground hover:border-border/70 hover:bg-background/70 hover:text-foreground"
        )}
      >
        <Icon className="size-4 shrink-0" aria-hidden />
        {t(item.titleKey)}
      </Link>
    );
  };

  return (
    <>
      {/* 5-tab bottom bar */}
      <nav
        className="fixed inset-x-0 bottom-0 z-40 grid min-h-[60px] grid-cols-5 border-t border-border/75 bg-background md:hidden"
        style={{ paddingBottom: "env(safe-area-inset-bottom)" }}
        aria-label={t("appShell.mobileNav")}
      >
        {primaryTabs.map((item) => {
          const Icon = item.icon;
          const active = isNavPathActive(item.path, location.pathname);
          return (
            <NavLink
              key={item.path}
              to={item.path === BACKUP_FILES_PATH ? backupFilesHref(location.pathname, location.search) : item.path}
              end={item.path === "/app/overview"}
              aria-label={t("appShell.switchTo", { name: t(item.titleKey) })}
              aria-current={active ? "page" : undefined}
              className={cn(
                "flex min-w-0 flex-col items-center justify-center gap-1 text-[10.5px] transition-colors",
                active
                  ? "text-[hsl(var(--nav-active-foreground))] font-semibold"
                  : "text-muted-foreground"
              )}
            >
              <span
                className={cn(
                  "rounded-full px-2 py-0.5 transition-colors",
                  active ? "bg-[hsl(var(--nav-active))]" : "bg-transparent"
                )}
              >
                <Icon className="size-[18px]" aria-hidden />
              </span>
              <span className="max-w-full text-center leading-tight [overflow-wrap:anywhere]">{t(item.titleKey)}</span>
            </NavLink>
          );
        })}

        {/* 5th tab — More */}
        <button
          ref={moreButtonRef}
          type="button"
          onClick={() => setDrawerOpen(true)}
          // 名称以可见“更多/More”开头，再说明这是全局快捷菜单，以区别页面内同名按钮
          aria-label={t("appShell.openQuickMenu", { label: t("nav.more") })}
          aria-controls={drawerId}
          aria-expanded={drawerOpen}
          aria-current={inMoreSection ? "location" : undefined}
          className={cn(
            "flex min-w-0 flex-col items-center justify-center gap-1 text-[10.5px] transition-colors",
            moreHighlighted
              ? "text-[hsl(var(--nav-active-foreground))] font-semibold"
              : "text-muted-foreground"
          )}
        >
          <span
            className={cn(
              "rounded-full px-2 py-0.5 transition-colors",
              moreHighlighted ? "bg-[hsl(var(--nav-active))]" : "bg-transparent"
            )}
          >
            <MoreHorizontal className="size-[18px]" aria-hidden />
          </span>
          <span className="max-w-full text-center leading-tight [overflow-wrap:anywhere]">{t("nav.more")}</span>
        </button>
      </nav>

      {/* More drawer */}
      {drawerOpen ? (
        <div className="fixed inset-0 z-50 md:hidden">
          <button
            className="absolute inset-0 bg-black/50"
            aria-label={t("appShell.closeDrawer")}
            tabIndex={-1}
            onClick={() => setDrawerOpen(false)}
            type="button"
          />

          <section
            ref={drawerRef}
            id={drawerId}
            role="dialog"
            aria-modal="true"
            aria-labelledby={drawerTitleId}
            className="absolute right-0 top-0 flex h-full w-[84%] flex-col overflow-y-auto border-l border-border bg-background p-4 shadow-panel thin-scrollbar"
          >
            <div className="mb-4 flex items-center justify-between">
              <p id={drawerTitleId} className="inline-flex items-center gap-2 text-sm text-muted-foreground">
                <img src="/xirang-mark.svg" alt="XiRang" className="size-5 rounded-sm" />
                {t("appShell.quickOps")}
              </p>
              <Button
                variant="ghost"
                size="icon"
                className="size-11"
                aria-label={t("appShell.closeQuickMenu")}
                title={t("appShell.closeQuickMenu")}
                onClick={() => setDrawerOpen(false)}
              >
                <X className="size-5" aria-hidden />
              </Button>
            </div>

            <div className="space-y-4">
              {groupedDrawerItems.groups.map((group) => (
                <div key={group.key} className="space-y-1">
                  <p className="px-3 text-micro font-medium uppercase tracking-[0.08em] text-muted-foreground">
                    {t(group.labelKey)}
                  </p>
                  <div className="space-y-1">
                    {group.items.map(renderDrawerLink)}
                  </div>
                </div>
              ))}

              {groupedDrawerItems.pinned.length > 0 ? (
                <div className="space-y-1 border-t border-border/80 pt-3">
                  {groupedDrawerItems.pinned.map(renderDrawerLink)}
                </div>
              ) : null}
            </div>

            <div className="mt-6">
              <Button variant="outline" className="h-11 w-full" onClick={onRefresh}>
                <RefreshCw className="mr-1 size-4" aria-hidden />
                {t("appShell.refreshData")}
              </Button>
            </div>

            {/* Signing out has its own row, away from the display icons, so neither is tapped for the other. */}
            <div className="mt-auto space-y-3 pt-6 pb-[calc(1rem+env(safe-area-inset-bottom))]">
              <div className="flex items-center justify-between gap-2 border-t border-border pt-4">
                <p className="min-w-0 text-xs text-muted-foreground [overflow-wrap:anywhere]">{t("appShell.currentUser", { name: username ?? t("common.unknown") })}</p>
                <div className="flex shrink-0 items-center gap-1">
                  <DisplayPreferencesToggle />
                  <ThemeToggle />
                </div>
              </div>
              <Button
                variant="ghost"
                className="h-11 w-full justify-start px-3 text-muted-foreground hover:text-foreground"
                onClick={() => {
                  onLogout();
                  setDrawerOpen(false);
                }}
              >
                <LogOut className="size-4" aria-hidden />
                {t("appShell.logout")}
              </Button>
            </div>
          </section>
        </div>
      ) : null}
    </>
  );
}
