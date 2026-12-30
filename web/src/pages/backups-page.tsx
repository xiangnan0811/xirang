import { useRef, useState, type KeyboardEvent } from "react";
import { NavLink, Outlet, useLocation, useNavigate } from "react-router-dom";
import { useTranslation } from "react-i18next";

import { PageHero } from "@/components/ui/page-hero";
import { pageTabClass } from "@/components/ui/page-tab";
import { useAuth } from "@/context/auth-context.hooks";
import { isAuthTransitionActive } from "@/lib/api/core";
import { canAccessBackupData, getBackupActivePage } from "@/lib/backup-navigation";
import { cn } from "@/lib/utils";
import { NewBackupTaskLink } from "@/pages/tasks-page.hero";

import "./backups-page.css";

const routeTabs = [
  { page: "overview", path: "/app/backups/overview", labelKey: "backups.tabs.overview" },
  { page: "data", path: "/app/backups/data", labelKey: "backups.tabs.data" },
  { page: "recovery", path: "/app/backups/recovery", labelKey: "backups.tabs.recovery" },
] as const;

export function BackupsPage() {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const { token, role, authTransitioning } = useAuth();
  const tabRefs = useRef<Array<HTMLAnchorElement | null>>([]);
  const routeActivePage = getBackupActivePage(location.pathname);
  const [lastDataSearch, setLastDataSearch] = useState(() =>
    routeActivePage === "data" ? location.search : "",
  );
  const canConfigureTasks = Boolean(token)
    && !authTransitioning
    && !isAuthTransitionActive()
    && (role === "admin" || role === "operator");
  const visibleTabs = canAccessBackupData(role)
    ? routeTabs
    : routeTabs.filter((tab) => tab.page !== "data");
  const activePage = visibleTabs.some((tab) => tab.page === routeActivePage)
    ? routeActivePage
    : "overview";
  if (routeActivePage === "data" && lastDataSearch !== location.search) {
    setLastDataSearch(location.search);
  }
  const filesSearch = routeActivePage === "data" ? location.search : lastDataSearch;
  const filesHref = `/app/backups/data${filesSearch}`;

  const handleTabKeyDown = (event: KeyboardEvent<HTMLAnchorElement>, index: number) => {
    let targetIndex: number | null = null;
    if (event.key === "ArrowRight" || event.key === "ArrowDown") {
      targetIndex = (index + 1) % visibleTabs.length;
    } else if (event.key === "ArrowLeft" || event.key === "ArrowUp") {
      targetIndex = (index - 1 + visibleTabs.length) % visibleTabs.length;
    } else if (event.key === "Home") {
      targetIndex = 0;
    } else if (event.key === "End") {
      targetIndex = visibleTabs.length - 1;
    }
    if (targetIndex === null) return;
    event.preventDefault();
    const target = visibleTabs[targetIndex];
    navigate(target.page === "data" ? filesHref : target.path);
    requestAnimationFrame(() => tabRefs.current[targetIndex]?.focus());
  };

  return (
    <div className={cn("animate-fade-in flex min-h-0 flex-col gap-5", activePage === "data" && "max-sm:gap-1")}>
      {/* On a phone the Files tab gives this height to file rows; Overview still offers a new task. */}
      <PageHero
        className={activePage === "data" ? "max-sm:sr-only" : undefined}
        title={t("backups.pageTitle")}
        subtitle={t("backups.pageDesc")}
        actions={
          canConfigureTasks ? (
            <NewBackupTaskLink
              variant="outline"
              size="default"
              className={cn(
                "touch-target h-auto min-h-11 max-w-full whitespace-normal text-left lg:min-h-9",
                activePage === "data" && "max-sm:hidden",
              )}
            />
          ) : undefined
        }
      />

      <div className="overflow-x-auto border-b border-border">
        <div
          role="tablist"
          aria-label={t("backups.tabsAriaLabel")}
          className="inline-flex min-h-11 min-w-max items-center gap-1"
        >
          {visibleTabs.map((tab, index) => {
            const selected = activePage === tab.page;
            return (
              <NavLink
                key={tab.page}
                ref={(node) => {
                  tabRefs.current[index] = node;
                }}
                id={`backups-${tab.page}-tab`}
                to={tab.page === "data" ? filesHref : tab.path}
                role="tab"
                aria-selected={selected}
                aria-controls={`backups-${tab.page}-panel`}
                tabIndex={selected ? 0 : -1}
                onKeyDown={(event) => handleTabKeyDown(event, index)}
                className={cn(pageTabClass(selected), "min-h-11 min-w-11 shrink-0")}
              >
                {t(tab.page === "recovery" && role === "admin" ? "backups.tabs.recoveryAdmin" : tab.labelKey)}
              </NavLink>
            );
          })}
        </div>
      </div>

      <div className="min-h-0 flex-1">
        {visibleTabs.map((tab) => {
          const selected = activePage === tab.page;
          return (
            <section
              key={tab.page}
              id={`backups-${tab.page}-panel`}
              role="tabpanel"
              aria-labelledby={`backups-${tab.page}-tab`}
              hidden={!selected}
              className="min-h-0"
            >
              {selected ? <Outlet context={filesHref} /> : null}
            </section>
          );
        })}
      </div>
    </div>
  );
}
