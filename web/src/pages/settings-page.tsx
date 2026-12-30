import { useEffect, useLayoutEffect, useRef, type ChangeEvent, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router-dom";
import { useAuth } from "@/context/auth-context.hooks";
import { useNotificationContextOwner } from "@/hooks/use-notification-context-owner";
import { usePhoneLayout } from "@/hooks/use-phone-layout";
import {
  readNotificationConfigReturn,
  withoutNotificationConfigReturn,
} from "@/lib/notification-config-context";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { PageHero } from "@/components/ui/page-hero";
import { pageTabClass } from "@/components/ui/page-tab";
import { Select } from "@/components/ui/select";

import { PersonalTab } from "./settings-page.personal";
import { AccountTab } from "./settings-page.account";
import { UsersTab } from "./settings-page.users";
import { ChannelsTab } from "./settings-page.channels";
import { SystemTab } from "./settings-page.system";
import { MaintenanceTab } from "./settings-page.maintenance";
import { SilencesPanel } from "./settings-page.silences";
import { SettingsPageEscalation } from "./settings-page.escalation";

const TABS = ["personal", "account", "users", "channels", "silences", "escalation", "system", "maintenance"] as const;
const ADMIN_ONLY_TABS: readonly TabId[] = ["users", "channels", "silences", "escalation", "system", "maintenance"];
const TAB_GROUPS: ReadonlyArray<{ id: "personal" | "notifications" | "system"; tabs: readonly TabId[] }> = [
  { id: "personal", tabs: ["personal", "account"] },
  { id: "notifications", tabs: ["channels", "silences", "escalation"] },
  { id: "system", tabs: ["users", "system", "maintenance"] },
];
type TabId = (typeof TABS)[number];

export function SettingsPage() {
  const { t } = useTranslation();
  const { role } = useAuth();
  const location = useLocation();
  const navigate = useNavigate();
  const owner = useNotificationContextOwner();
  const [searchParams] = useSearchParams();
  const isAdmin = role === "admin";
  const isActiveAdmin = owner.active && isAdmin;
  const isPhone = usePhoneLayout();
  const tabRefs = useRef<Partial<Record<TabId, HTMLButtonElement | null>>>({});
  const selectRef = useRef<HTMLSelectElement | null>(null);

  const navigationState: unknown = location.state;
  const hasReturn =
    navigationState !== null &&
    typeof navigationState === "object" &&
    Object.hasOwn(navigationState, "notificationConfigReturn");

  const source =
    hasReturn && "notificationConfigReturn" in navigationState
      ? readNotificationConfigReturn(navigationState.notificationConfigReturn)
      : null;

  const validSource = isActiveAdmin ? source : null;

  useLayoutEffect(() => {
    if (location.pathname !== "/app/settings") return;
    if (hasReturn && !validSource) {
      void navigate(
        {
          pathname: location.pathname,
          search: location.search,
          hash: location.hash,
        },
        {
          replace: true,
          state: withoutNotificationConfigReturn(navigationState),
        }
      );
    }
  }, [hasReturn, validSource, navigate, location.pathname, location.search, location.hash, navigationState]);

  const visibleTabs: readonly TabId[] = isAdmin ? TABS : ["personal", "account"];
  const visibleGroups = TAB_GROUPS
    .map((group) => ({ ...group, tabs: group.tabs.filter((tab) => visibleTabs.includes(tab)) }))
    .filter((group) => group.tabs.length > 0);
  const paramTab = searchParams.get("tab");
  const activeTab: TabId = visibleTabs.find((tab) => tab === paramTab) ?? "personal";
  // Only a confirmed role is told that a tab is not theirs.
  const restrictedTab = role === "operator" || role === "viewer"
    ? ADMIN_ONLY_TABS.find((tab) => tab === paramTab)
    : undefined;

  const contextFocusAppliedRef = useRef(false);
  useEffect(() => {
    if (contextFocusAppliedRef.current || !validSource) {
      return;
    }
    contextFocusAppliedRef.current = true;
    (isPhone ? selectRef.current : tabRefs.current[activeTab])?.focus();
  }, [validSource, activeTab, isPhone]);

  useEffect(() => {
    if (isPhone) return;
    const activeNode = tabRefs.current[activeTab];
    if (typeof activeNode?.scrollIntoView === "function") {
      activeNode.scrollIntoView({ behavior: "auto", block: "nearest", inline: "nearest" });
    }
  }, [activeTab, isPhone]);

  // The address carries only the tab. Where to return to is held in history state, which stays.
  const handleTabChange = (tab: TabId) => {
    void navigate(
      { pathname: location.pathname, search: `?tab=${tab}` },
      { replace: true, state: location.state }
    );
  };

  const handleTabKeyDown = (event: KeyboardEvent<HTMLButtonElement>, tab: TabId) => {
    const currentIndex = visibleTabs.indexOf(tab);
    if (currentIndex === -1) {
      return;
    }

    let nextIndex = currentIndex;
    switch (event.key) {
      case "ArrowRight":
      case "ArrowDown":
        nextIndex = (currentIndex + 1) % visibleTabs.length;
        break;
      case "ArrowLeft":
      case "ArrowUp":
        nextIndex = (currentIndex - 1 + visibleTabs.length) % visibleTabs.length;
        break;
      case "Home":
        nextIndex = 0;
        break;
      case "End":
        nextIndex = visibleTabs.length - 1;
        break;
      default:
        return;
    }

    event.preventDefault();
    const nextTab = visibleTabs[nextIndex];
    handleTabChange(nextTab);
    tabRefs.current[nextTab]?.focus();
  };

  const handleMobileSelectChange = (event: ChangeEvent<HTMLSelectElement>) => {
    const nextTab = visibleTabs.find((tab) => tab === event.target.value);
    if (nextTab) {
      handleTabChange(nextTab);
    }
  };

  const isConfigTab = activeTab === "channels" || activeTab === "silences" || activeTab === "escalation";
  const showReturnRegion = isActiveAdmin && validSource !== null && isConfigTab;

  const handleReturnClick = (event: React.MouseEvent<HTMLAnchorElement>) => {
    if (!owner.capture()() || !readNotificationConfigReturn(validSource)) {
      event.preventDefault();
    }
  };

  const tabLabels: Record<TabId, string> = {
    personal: t("settings.tabs.personal"),
    account: t("settings.tabs.account"),
    users: t("settings.tabs.users"),
    channels: t("settings.tabs.channels"),
    silences: t("settings.tabs.silences"),
    escalation: t("escalation.tabTitle"),
    system: t("settings.tabs.system"),
    maintenance: t("settings.tabs.maintenance"),
  };
  const adminContentKey = JSON.stringify([owner.epoch, owner.token, owner.role]);

  const renderTabContent = (tab: TabId) => {
    switch (tab) {
      case "personal":
        return <PersonalTab />;
      case "account":
        return <AccountTab />;
      case "users":
        return isActiveAdmin ? <UsersTab key={adminContentKey} /> : null;
      case "channels":
        return isActiveAdmin ? <ChannelsTab key={adminContentKey} /> : null;
      case "silences":
        return isActiveAdmin ? <SilencesPanel key={adminContentKey} /> : null;
      case "escalation":
        return isActiveAdmin ? <SettingsPageEscalation key={adminContentKey} /> : null;
      case "system":
        return isAdmin ? <SystemTab /> : null;
      case "maintenance":
        return isAdmin ? <MaintenanceTab /> : null;
    }
  };

  return (
    <div className="animate-fade-in space-y-5">
      <PageHero
        title={t("settings.title")}
        subtitle={isAdmin ? t("settings.adminPageDesc") : t("settings.pageDesc")}
      />

      {restrictedTab ? (
        <InlineAlert tone="info">
          {t("settings.restrictedTabNotice", { tab: tabLabels[restrictedTab] })}
        </InlineAlert>
      ) : null}

      {showReturnRegion && validSource ? (
        <section
          aria-label={
            validSource.alertId !== null
              ? t("notifications.configContext.fromAlert", { id: validSource.alertId })
              : t("notifications.configContext.fromList")
          }
          className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border bg-card p-3 text-sm"
        >
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-medium text-foreground">
              {validSource.alertId !== null
                ? t("notifications.configContext.fromAlert", { id: validSource.alertId })
                : t("notifications.configContext.fromList")}
            </span>
            <span className="text-xs text-muted-foreground">
              {t("notifications.configContext.manualReturnHint")}
            </span>
          </div>
          <Button asChild variant="outline" size="sm">
            <Link
              to={
                validSource.alertId !== null
                  ? `/app/notifications?alert=${validSource.alertId}`
                  : "/app/notifications"
              }
              state={{ notificationConfigReturn: validSource }}
              onClick={handleReturnClick}
            >
              {validSource.alertId !== null
                ? t("notifications.configContext.returnAlert")
                : t("notifications.configContext.returnList")}
            </Link>
          </Button>
        </section>
      ) : null}

      {isPhone ? (
        <div className="space-y-1.5">
          <label
            htmlFor="settings-view-select"
            className="block text-xs font-medium text-muted-foreground"
          >
            {t("settings.tabListLabel")}
          </label>
          <Select
            id="settings-view-select"
            ref={selectRef}
            value={activeTab}
            onChange={handleMobileSelectChange}
            className="h-11"
          >
            {visibleGroups.map((group) => (
              <optgroup key={group.id} label={t(`settings.groups.${group.id}`)}>
                {group.tabs.map((tab) => (
                  <option key={tab} value={tab}>
                    {tabLabels[tab]}
                  </option>
                ))}
              </optgroup>
            ))}
          </Select>
        </div>
      ) : (
        <div className="overflow-x-auto">
          <div
            role="tablist"
            aria-label={t("settings.tabListLabel")}
            aria-orientation="horizontal"
            className="flex min-w-full w-max items-center gap-1 border-b border-border"
          >
            {visibleTabs.map((tab) => (
              <button
                key={tab}
                type="button"
                ref={(node) => {
                  tabRefs.current[tab] = node;
                }}
                id={`settings-tab-${tab}`}
                role="tab"
                aria-selected={activeTab === tab}
                aria-controls={`settings-panel-${tab}`}
                tabIndex={activeTab === tab ? 0 : -1}
                onClick={() => handleTabChange(tab)}
                onKeyDown={(event) => handleTabKeyDown(event, tab)}
                className={pageTabClass(activeTab === tab)}
              >
                {tabLabels[tab]}
              </button>
            ))}
          </div>
        </div>
      )}

      {/* Shared by both layouts: turning the device swaps the navigation above, never a draft or an open dialog. */}
      <div>
        {visibleTabs.map((tab) => {
          const isActive = activeTab === tab;
          return (
            <div
              key={tab}
              id={`settings-panel-${tab}`}
              role={isPhone ? undefined : "tabpanel"}
              aria-labelledby={isPhone ? undefined : `settings-tab-${tab}`}
              hidden={!isActive}
            >
              {isActive ? renderTabContent(tab) : null}
            </div>
          );
        })}
      </div>
    </div>
  );
}
