import React, { Suspense, useMemo } from "react";
import { useLocation, useNavigate, useOutlet } from "react-router-dom";
import { AnimatePresence, motion, useReducedMotion } from "framer-motion";
import { useTranslation } from "react-i18next";
import { RefreshCw, Search } from "lucide-react";
import { DesktopSidebar } from "@/components/layout/desktop-sidebar";
import { MobileNavigation } from "@/components/layout/mobile-navigation";
import { ScrollToTop } from "@/components/scroll-to-top";
import { ThemeToggle } from "@/components/theme-toggle";
import { DisplayPreferencesToggle } from "@/components/display-preferences-toggle";
import { LanguageSwitcher } from "@/components/language-switcher";
import { AccessDeniedNavigationNotice } from "@/components/access-denied-navigation";
const NotificationBell = React.lazy(() =>
  import("@/components/notification-bell").then(m => ({ default: m.NotificationBell }))
);
import { UserDropdown } from "@/components/user-dropdown";
import { VersionBanner } from "@/components/version-banner";

import { Button } from "@/components/ui/button";
import { ErrorBoundary } from "@/components/error-boundary";
import { usePersistentState } from "@/hooks/use-persistent-state";
import { useDocumentTitle, titleKeyForPathname } from "@/hooks/use-document-title";
import { appLayoutKey } from "@/components/layout/app-layout-key";
import { cn } from "@/lib/utils";
import { useAuth } from "@/context/auth-context.hooks";
import { SharedContextProvider } from "@/context/shared-context";
import { NodesContextProvider } from "@/context/nodes-context";
import { TasksContextProvider } from "@/context/tasks-context";
import { PoliciesContextProvider } from "@/context/policies-context";
import { AlertsContextProvider } from "@/context/alerts-context";
import { IntegrationsContextProvider } from "@/context/integrations-context";
import { SSHKeysContextProvider } from "@/context/ssh-keys-context";
import { useConsoleData } from "@/hooks/use-console-data";
import { apiClient } from "@/lib/api/client";
import { endAuthenticatedSession } from "@/lib/end-authenticated-session";
import { CommandPaletteProvider } from "@/context/command-palette-context";
import { useCommandPalette } from "@/context/command-palette-context.hooks";
import { commandPaletteShortcut } from "@/context/command-palette-context.shared";
import { LazyCommandPalette } from "@/components/ui/lazy-command-palette";

function AnimatedOutlet() {
  const location = useLocation();
  const reduced = useReducedMotion();
  // useOutlet() captures the current outlet element so AnimatePresence can
  // hold on to the exiting page while the entering page mounts.
  const outlet = useOutlet();
  const layoutKey = appLayoutKey(location.pathname);

  return (
    <AnimatePresence mode="wait" initial={false}>
      <motion.div
        key={layoutKey}
        initial={reduced ? false : { opacity: 0, y: 10, scale: 0.99 }}
        animate={{ opacity: 1, y: 0, scale: 1 }}
        exit={reduced ? { opacity: 0 } : { opacity: 0, y: -6, scale: 0.995 }}
        transition={{ duration: reduced ? 0 : 0.22, ease: [0.22, 1, 0.36, 1] }}
      >
        {outlet}
      </motion.div>
    </AnimatePresence>
  );
}


function AppShellInner() {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  useDocumentTitle(t(titleKeyForPathname(location.pathname)));
  const { username, role, token, logout } = useAuth();
  const demoModeEnabled = import.meta.env.VITE_ENABLE_DEMO_MODE === "true" && !token;
  const displayUsername = username ?? (demoModeEnabled ? t("appShell.demoUser") : null);
  const displayRole = role ?? (demoModeEnabled ? "viewer" : null);
  const consoleData = useConsoleData(token);
  const cmdPalette = useCommandPalette();

  const [sidebarCollapsed, setSidebarCollapsed] = usePersistentState<boolean>("xirang.sidebar.collapsed", false);

  const handleLogout = async () => {
    const capturedToken = token;
    await endAuthenticatedSession({
      token: capturedToken,
      logout,
      requestLogout: (sessionToken) => apiClient.logout(sessionToken),
    });
    navigate("/login", { replace: true });
  };

  const sharedContextValue = useMemo(() => ({
    loading: consoleData.loading,
    warning: consoleData.warning,
    lastSyncedAt: consoleData.lastSyncedAt,
    refreshVersion: consoleData.refreshVersion,
    overviewPollVersion: consoleData.overviewPollVersion,
    globalSearch: consoleData.globalSearch,
    setGlobalSearch: consoleData.setGlobalSearch,
    refresh: consoleData.refresh,
    overview: consoleData.overview,
    fetchOverviewTraffic: consoleData.fetchOverviewTraffic,
    fetchHealthIncidentTimeline: consoleData.fetchHealthIncidentTimeline,
  }), [consoleData.loading, consoleData.warning, consoleData.lastSyncedAt, consoleData.refreshVersion, consoleData.overviewPollVersion, consoleData.globalSearch, consoleData.setGlobalSearch, consoleData.refresh, consoleData.overview, consoleData.fetchOverviewTraffic, consoleData.fetchHealthIncidentTimeline]);

  const nodesContextValue = useMemo(() => ({
    nodes: consoleData.nodes,
    nodesLoading: consoleData.nodesLoading,
    nodesError: consoleData.nodesError,
    nodesLoaded: consoleData.nodesLoaded,
    refreshNodes: consoleData.refreshNodes,
    createNode: consoleData.createNode,
    updateNode: consoleData.updateNode,
    deleteNode: consoleData.deleteNode,
    deleteNodes: consoleData.deleteNodes,
    testNodeConnection: consoleData.testNodeConnection,
  }), [consoleData.nodes, consoleData.nodesLoading, consoleData.nodesError, consoleData.nodesLoaded, consoleData.refreshNodes, consoleData.createNode, consoleData.updateNode, consoleData.deleteNode, consoleData.deleteNodes, consoleData.testNodeConnection]);

  const tasksContextValue = useMemo(() => ({
    tasks: consoleData.tasks,
    tasksLoading: consoleData.tasksLoading,
    tasksError: consoleData.tasksError,
    tasksLoaded: consoleData.tasksLoaded,
    tasksInventoryComplete: consoleData.tasksInventoryComplete,
    refreshTasks: consoleData.refreshTasks,
    createTask: consoleData.createTask,
    updateTask: consoleData.updateTask,
    deleteTask: consoleData.deleteTask,
    triggerTask: consoleData.triggerTask,
    cancelTask: consoleData.cancelTask,
    retryTask: consoleData.retryTask,
    pauseTask: consoleData.pauseTask,
    resumeTask: consoleData.resumeTask,
    skipNextTask: consoleData.skipNextTask,
    refreshTask: consoleData.refreshTask,
    reloadTaskById: consoleData.reloadTaskById,
    fetchTaskLogs: consoleData.fetchTaskLogs,
  }), [consoleData.tasks, consoleData.tasksLoading, consoleData.tasksError, consoleData.tasksLoaded, consoleData.tasksInventoryComplete, consoleData.refreshTasks, consoleData.createTask, consoleData.updateTask, consoleData.deleteTask, consoleData.triggerTask, consoleData.cancelTask, consoleData.retryTask, consoleData.pauseTask, consoleData.resumeTask, consoleData.skipNextTask, consoleData.refreshTask, consoleData.reloadTaskById, consoleData.fetchTaskLogs]);

  const policiesContextValue = useMemo(() => ({
    policies: consoleData.policies,
    policiesLoading: consoleData.policiesLoading,
    policiesError: consoleData.policiesError,
    policiesLoaded: consoleData.policiesLoaded,
    refreshPolicies: consoleData.refreshPolicies,
    createPolicy: consoleData.createPolicy,
    updatePolicy: consoleData.updatePolicy,
    deletePolicy: consoleData.deletePolicy,
    togglePolicy: consoleData.togglePolicy,
    updatePolicySchedule: consoleData.updatePolicySchedule,
  }), [consoleData.policies, consoleData.policiesLoading, consoleData.policiesError, consoleData.policiesLoaded, consoleData.refreshPolicies, consoleData.createPolicy, consoleData.updatePolicy, consoleData.deletePolicy, consoleData.togglePolicy, consoleData.updatePolicySchedule]);

  const alertsContextValue = useMemo(() => ({
    alerts: consoleData.alerts,
    retryAlert: consoleData.retryAlert,
    acknowledgeAlert: consoleData.acknowledgeAlert,
    resolveAlert: consoleData.resolveAlert,
    fetchAlertDeliveries: consoleData.fetchAlertDeliveries,
    fetchAlertDeliveryStats: consoleData.fetchAlertDeliveryStats,
    retryAlertDelivery: consoleData.retryAlertDelivery,
    retryFailedAlertDeliveries: consoleData.retryFailedAlertDeliveries,
  }), [consoleData.alerts, consoleData.retryAlert, consoleData.acknowledgeAlert, consoleData.resolveAlert, consoleData.fetchAlertDeliveries, consoleData.fetchAlertDeliveryStats, consoleData.retryAlertDelivery, consoleData.retryFailedAlertDeliveries]);

  const integrationsContextValue = useMemo(() => ({
    integrations: consoleData.integrations,
    refreshIntegrations: consoleData.refreshIntegrations,
    addIntegration: consoleData.addIntegration,
    removeIntegration: consoleData.removeIntegration,
    toggleIntegration: consoleData.toggleIntegration,
    updateIntegration: consoleData.updateIntegration,
    patchIntegration: consoleData.patchIntegration,
    testIntegration: consoleData.testIntegration,
  }), [consoleData.integrations, consoleData.refreshIntegrations, consoleData.addIntegration, consoleData.removeIntegration, consoleData.toggleIntegration, consoleData.updateIntegration, consoleData.patchIntegration, consoleData.testIntegration]);

  const sshKeysContextValue = useMemo(() => ({
    sshKeys: consoleData.sshKeys,
    sshKeysLoaded: consoleData.sshKeysLoaded,
    sshKeysLoading: consoleData.sshKeysLoading,
    sshKeysError: consoleData.sshKeysError,
    refreshSSHKeys: consoleData.refreshSSHKeys,
    createSSHKey: consoleData.createSSHKey,
    updateSSHKey: consoleData.updateSSHKey,
    deleteSSHKey: consoleData.deleteSSHKey,
  }), [consoleData.sshKeys, consoleData.sshKeysLoaded, consoleData.sshKeysLoading, consoleData.sshKeysError, consoleData.refreshSSHKeys, consoleData.createSSHKey, consoleData.updateSSHKey, consoleData.deleteSSHKey]);

  return (
    <div className="min-h-screen app-shell-bg overflow-x-hidden">
      <VersionBanner />
      <a
        href="#main-content"
        className="sr-only absolute left-3 top-3 z-[70] rounded-md border border-border/80 bg-background/95 px-3 py-2 text-xs text-foreground shadow-sm focus:not-sr-only"
      >
        {t('appShell.skipToContent')}
      </a>

      {/* 顶部固定导航栏 */}
      <header
        className="fixed left-0 right-0 top-0 z-50 h-14 border-b border-border bg-background/80 backdrop-blur-md"
      >
        <div className="flex h-14 items-center">
          <div className="flex items-center md:hidden px-4">
            <img
              src="/xirang-mark.svg"
              alt="XiRang"
              className="size-8 rounded-md border border-primary/35 bg-primary/10 p-1 shadow-[0_2px_14px_-4px_hsl(var(--primary)/0.5)]"
            />
            <span className="ml-2 text-base font-semibold tracking-tight">{t('appShell.brandName')}</span>
          </div>

          <div
            className={cn(
              "hidden h-full shrink-0 items-center border-r border-border transition-[width,padding] duration-200 md:flex",
              sidebarCollapsed ? "w-16 justify-center px-3" : "w-60 px-4"
            )}
          >
            <img
              src="/xirang-mark.svg"
              alt="XiRang"
              className="size-8 rounded-md border border-primary/35 bg-primary/10 p-1 shadow-[0_2px_14px_-4px_hsl(var(--primary)/0.5)]"
            />
            {!sidebarCollapsed ? (
              <div className="ml-3 min-w-0 leading-none">
                <span className="block truncate text-base font-semibold tracking-tight">{t('appShell.brandName')}</span>
              </div>
            ) : null}
          </div>

          <div className="flex min-w-0 flex-1 items-center justify-end pr-2 md:justify-between md:px-4 lg:px-6">
            {/* 搜索按钮（md+ 可见），点击打开命令面板；名称取可见占位与快捷键提示 */}
            <div className="hidden min-w-0 md:flex items-center gap-3">
              <button
                type="button"
                onClick={cmdPalette.toggle}
                aria-keyshortcuts="Meta+K Control+K"
                className="hidden w-[280px] items-center gap-2 rounded-md border border-border bg-card/80 px-3 py-1.5 text-xs text-muted-foreground hover:bg-accent md:flex"
              >
                <Search className="size-3.5 shrink-0" aria-hidden />
                <span className="flex-1 text-left">{t('search.placeholder')}</span>
                <kbd className="rounded border border-border bg-background px-1.5 py-[2px] font-mono text-micro">
                  {commandPaletteShortcut()}
                </kbd>
              </button>
            </div>

            <div className="flex items-center gap-0 md:gap-2">
              {/* 移动端搜索图标按钮 */}
              <Button
                variant="ghost"
                size="icon"
                className="size-11 md:hidden"
                onClick={cmdPalette.toggle}
                aria-label={t('search.openLabel')}
              >
                <Search className="size-4" aria-hidden />
              </Button>

              <Button
                variant="ghost"
                size="icon"
                onClick={consoleData.refresh}
                className="size-11 md:size-8 text-muted-foreground hover:text-foreground"
                disabled={consoleData.loading}
                aria-busy={consoleData.loading}
                title={t('appShell.refreshData')}
                aria-label={t('appShell.refreshData')}
              >
                <RefreshCw className={`size-4 ${consoleData.loading ? "animate-spin" : ""}`} aria-hidden />
              </Button>

              <Suspense fallback={<span aria-hidden className="size-11 shrink-0 md:size-8" />}>
                <NotificationBell token={token} />
              </Suspense>
              <DisplayPreferencesToggle className="hidden md:flex items-center h-8 [&>button]:size-8 [&_svg]:size-4" />
              {/* The narrowest phones have no room for this one; the More menu has it too. */}
              <div className="flex items-center h-11 md:h-8 max-[359px]:hidden [&>button]:size-11 md:[&>button]:size-8 [&_svg]:size-4">
                <ThemeToggle />
              </div>
              <LanguageSwitcher className="size-11 md:size-8" />

              <div className="hidden md:flex items-center pl-1">
                <UserDropdown />
              </div>
            </div>
          </div>
        </div>

      </header>

      {/* 侧边栏与主区包裹层 */}
      <div className={cn(
        "relative flex w-full transition-[padding,margin] duration-200",
        "pt-14",
        sidebarCollapsed ? "md:pl-16" : "md:pl-60"
      )}>
        <DesktopSidebar
          role={displayRole}
          isCollapsed={sidebarCollapsed}
          onToggleCollapse={() => setSidebarCollapsed(!sidebarCollapsed)}
        />

        <div className="flex min-h-[calc(100vh-56px)] min-w-0 flex-1 flex-col">
          <ScrollToTop />
          <main id="main-content" className="flex-1 w-full max-w-[1680px] px-4 py-5 md:px-6 md:py-6 lg:px-8 pb-24 mx-auto">
            {demoModeEnabled ? (
              <div
                role="status"
                aria-live="polite"
                className="mb-4 rounded-lg border border-warning/30 bg-warning/10 px-3 py-2 text-sm text-[hsl(var(--warning-text))]"
              >
                <span className="font-medium">{t("appShell.demoBannerTitle")}</span>
                <span className="ml-2">{t("appShell.demoBannerDesc")}</span>
              </div>
            ) : null}
            {consoleData.readErrors?.failedAlerts || consoleData.readErrors?.failedOverview ? (
              <div role="status" className="mb-4 space-y-2 rounded-lg border border-warning/30 bg-warning/10 px-3 py-2 text-sm text-foreground">
                {(["failedAlerts", "failedOverview"] as const).map(key => {
                  const reason = consoleData.readErrors[key];
                  return reason && <p key={key}>{t(`console.${reason}`, { source: t(`console.${key}`) })}</p>;
                })}
                <Button size="sm" variant="outline" disabled={consoleData.retryingReads} onClick={consoleData.retryReads}>
                  {consoleData.retryingReads ? t("common.loading") : t("console.retryReads")}
                </Button>
              </div>
            ) : null}
            {consoleData.warning ? (
              <div
                role="status"
                aria-live="polite"
                className="mb-4 rounded-lg border border-warning/30 bg-warning/10 px-3 py-2 text-sm text-[hsl(var(--warning-text))]"
              >
                {consoleData.warning}
              </div>
            ) : null}
            <SharedContextProvider value={sharedContextValue}>
            <NodesContextProvider value={nodesContextValue}>
            <TasksContextProvider value={tasksContextValue}>
            <PoliciesContextProvider value={policiesContextValue}>
            <AlertsContextProvider value={alertsContextValue}>
            <IntegrationsContextProvider value={integrationsContextValue}>
            <SSHKeysContextProvider value={sshKeysContextValue}>
              <ErrorBoundary>
                <AnimatedOutlet />
              </ErrorBoundary>
              {/* Beside the outlet: it reads nodes and tasks, and page transitions must not remount it. */}
              <LazyCommandPalette />
            </SSHKeysContextProvider>
            </IntegrationsContextProvider>
            </AlertsContextProvider>
            </PoliciesContextProvider>
            </TasksContextProvider>
            </NodesContextProvider>
            </SharedContextProvider>
          </main>
        </div>
      </div>

      <MobileNavigation
        username={displayUsername}
        role={displayRole}
        onLogout={handleLogout}
        onRefresh={consoleData.refresh}
      />

      {/* Outside AnimatedOutlet so route transitions never remount the one-shot notice consumer. Not lazy: it has
          to see the backup files page before that page replaces itself for a viewer. */}
      <AccessDeniedNavigationNotice />
    </div>
  );
}

export function AppShell() {
  return (
    <CommandPaletteProvider>
      <AppShellInner />
    </CommandPaletteProvider>
  );
}
