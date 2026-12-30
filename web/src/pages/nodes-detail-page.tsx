import { useLayoutEffect, useRef, useState, type KeyboardEvent } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { AccessReturn } from "@/components/access-return";
import { accessId, nodeAccessLink } from "@/lib/access-links";
import { useTranslation } from "react-i18next";
import OverviewTab from "@/features/nodes-detail/overview-tab";
import TasksTab from "@/features/nodes-detail/tasks-tab";
import AlertsTab from "@/features/nodes-detail/alerts-tab";
import ProfileTab from "@/features/nodes-detail/profile-tab";
import AnomalyTab from "@/features/nodes-detail/anomaly-tab";
import { useNodeRecord } from "@/features/nodes-detail/use-node-record";
import { useNodeSummary } from "@/features/nodes-detail/use-node-summary";
import { useAuth } from "@/context/auth-context.hooks";
import { useNodesContext } from "@/context/nodes-context.hooks";
import { useTasksContext } from "@/context/tasks-context.hooks";
import { useAlertsContext } from "@/context/alerts-context.hooks";
import { useSharedContext } from "@/context/shared-context.hooks";
import type { TasksFilter } from "@/features/nodes-detail/types";
import type { AlertRecord, AlertStatus, NodeRecord, TaskRecord } from "@/types/domain";
import { ApiError } from "@/lib/api/core";
import { createNodeBackupIntent } from "@/lib/node-backup-intent";
import { formatNodeEndpoint } from "@/lib/node-form";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { PageHero } from "@/components/ui/page-hero";
import { pageTabClass } from "@/components/ui/page-tab";

const TAB_IDS = ["overview", "tasks", "alerts", "profile", "anomaly"] as const;
type TabId = typeof TAB_IDS[number];

function isTabId(v: string | null): v is TabId {
  return TAB_IDS.includes(v as TabId);
}

export function NodesDetailPage() {
  const { id } = useParams<{ id: string }>();
  const { token } = useAuth();
  const parsedNodeId = Number(id);
  const nodeId = Number.isFinite(parsedNodeId) && parsedNodeId > 0 ? parsedNodeId : 0;
  return !token && import.meta.env.VITE_ENABLE_DEMO_MODE === "true"
    ? <DemoNodeDetail nodeId={nodeId} />
    : <NodeDetail nodeId={nodeId} token={token} />;
}

type DemoNode = { node: NodeRecord; tasks: TaskRecord[]; alerts: AlertRecord[] };

function DemoNodeDetail({ nodeId }: { nodeId: number }) {
  const { t } = useTranslation();
  const { loading, lastSyncedAt } = useSharedContext();
  const { nodes } = useNodesContext();
  const { tasks } = useTasksContext();
  const { alerts } = useAlertsContext();
  const node = nodes.find(row => row.id === nodeId);
  if (!lastSyncedAt || !node) {
    const message = !lastSyncedAt
      ? t(loading ? "nodes.nodeDetail.loading" : "nodes.nodeDetail.loadFailed")
      : t("nodes.nodeDetail.profileNotFound");
    return <PageHero title={t("nodes.nodeDetail.title")} subtitle={<span role="status">{message}</span>} />;
  }
  return <NodeDetail nodeId={nodeId} token={null} demo={{
    node,
    tasks: tasks.filter(row => row.nodeId === nodeId),
    alerts: alerts.filter(row => row.nodeId === nodeId),
  }} />;
}

function NodeDetail({ nodeId, token, demo }: { nodeId: number; token: string | null; demo?: DemoNode }) {
  const [params, setParams] = useSearchParams();
  const navigate = useNavigate();
  const { role } = useAuth();
  const isAdmin = role === "admin";
  const canOperate = isAdmin || role === "operator";
  // Filters the overview cards open their tab with; the tab bar itself starts each tab at its default.
  const [entryFilter, setEntryFilter] = useState<{ tasks: TasksFilter; alerts: AlertStatus }>({ tasks: "all", alerts: "open" });
  const { t, i18n } = useTranslation();
  const tablistRef = useRef<HTMLDivElement | null>(null);
  const tabRefs = useRef<Record<TabId, HTMLButtonElement | null>>({
    overview: null,
    tasks: null,
    alerts: null,
    profile: null,
    anomaly: null,
  });

  const tabParam = params.get("tab");
  const activeTab: TabId = isTabId(tabParam) ? tabParam : "overview";

  // Keep the active tab fully visible inside narrow horizontal tablists without vertical page jump.
  useLayoutEffect(() => {
    const revealActiveTab = () => {
      const list = tablistRef.current;
      const activeNode = tabRefs.current[activeTab];
      if (!list || !activeNode) return;

      const listRect = list.getBoundingClientRect();
      const tabRect = activeNode.getBoundingClientRect();
      if (listRect.width <= 0 || tabRect.width <= 0) return;

      const style = window.getComputedStyle(list);
      const padLeft = Number.parseFloat(style.paddingLeft) || 0;
      const padRight = Number.parseFloat(style.paddingRight) || 0;
      const visibleLeft = listRect.left + padLeft;
      const visibleRight = listRect.right - padRight;
      if (visibleRight <= visibleLeft) return;

      if (tabRect.left < visibleLeft) {
        list.scrollLeft = Math.max(0, list.scrollLeft - (visibleLeft - tabRect.left));
      } else if (tabRect.right > visibleRight) {
        const delta = Math.min(tabRect.right - visibleRight, tabRect.left - visibleLeft);
        if (delta > 0) {
          list.scrollLeft += delta;
        }
      }
    };

    revealActiveTab();

    let cancelled = false;
    const fonts = typeof document !== "undefined" ? document.fonts : undefined;
    if (fonts && fonts.status !== "loaded" && fonts.ready) {
      void fonts.ready.then(() => {
        if (!cancelled) revealActiveTab();
      });
    }
    return () => {
      cancelled = true;
    };
  }, [activeTab, i18n.language]);
  const { data: record, isLoading: nodeLoading, error: nodeError, refetch: refetchNode } = useNodeRecord(nodeId, token);
  const { data: liveSummary, isLoading: summaryLoading, error: summaryError, refetch: refetchSummary } = useNodeSummary(nodeId, token);
  const node = demo?.node ?? record;
  const summary = demo ? {
    openAlerts: demo.alerts.filter(row => row.status === "open").length,
    runningTasks: demo.tasks.filter(row => row.status === "running").length,
  } : liveSummary;
  const nodeNotFound = nodeId <= 0 || nodeError instanceof ApiError && (nodeError.status === 404 || nodeError.httpStatus === 404);
  const nodeLoadFailed = nodeError != null && !nodeNotFound;

  const setTab = (tab: TabId) => {
    const next = new URLSearchParams(params);
    next.set("tab", tab);
    setParams(next, { replace: true });
  };

  const TABS: { id: TabId; label: string }[] = [
    { id: "overview", label: t("nodes.nodeDetail.tabOverview") },
    { id: "tasks", label: t("nodes.nodeDetail.tabTasks") },
    { id: "alerts", label: t("nodes.nodeDetail.tabAlerts") },
    { id: "profile", label: t("nodes.nodeDetail.tabProfile") },
    { id: "anomaly", label: t("anomaly.tab.title") },
  ];

  const focusTab = (tab: TabId) => {
    tabRefs.current[tab]?.focus();
  };

  const handleTabKeyDown = (event: KeyboardEvent<HTMLButtonElement>, index: number) => {
    let nextIndex: number | null = null;

    if (event.key === "ArrowRight") {
      nextIndex = (index + 1) % TABS.length;
    } else if (event.key === "ArrowLeft") {
      nextIndex = (index - 1 + TABS.length) % TABS.length;
    } else if (event.key === "Home") {
      nextIndex = 0;
    } else if (event.key === "End") {
      nextIndex = TABS.length - 1;
    }

    if (nextIndex === null) return;

    event.preventDefault();
    const nextTab = TABS[nextIndex].id;
    setTab(nextTab);
    focusTab(nextTab);
  };

  const title = node?.name || (nodeLoading ? t("nodes.nodeDetail.loading") : t("nodes.nodeDetail.title"));
  const subtitle = node
    ? formatNodeEndpoint(node)
    : t("nodes.nodeDetail.subtitle", { id: nodeId });

  const openTasks = (tasks: TasksFilter) => {
    setEntryFilter((prev) => ({ ...prev, tasks }));
    setTab("tasks");
  };
  const openAlerts = (alerts: AlertStatus) => {
    setEntryFilter((prev) => ({ ...prev, alerts }));
    setTab("alerts");
  };
  const createBackup = canOperate && node
    ? () => navigate("/app/tasks", { state: createNodeBackupIntent(node.id) })
    : undefined;

  if (nodeNotFound) {
    return (
      <div className="flex flex-col gap-4 md:gap-6">
        <PageHero title={title} />
        <AccessReturn />
        <EmptyState
          as="h2"
          title={t("nodes.nodeDetail.profileNotFound")}
          description={t("nodes.nodeDetail.notFoundHint")}
          action={<Button asChild size="sm" variant="outline"><Link to="/app/nodes">{t("nodes.nodeDetail.backToNodes")}</Link></Button>}
        />
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4 md:gap-6 max-md:pb-[calc(1rem+env(safe-area-inset-bottom,0px))]">
      <PageHero
        title={title}
        subtitle={subtitle}
        className="max-md:gap-2 max-md:pb-2.5"
        meta={
          // The profile panel renders this same record state; avoid a second copy in the hero.
          activeTab === "profile" ? null : nodeLoadFailed ? (
            <>
              <span className="text-destructive" role="alert">
                {t("nodes.nodeDetail.profileError")}
              </span>
              <Button size="sm" variant="outline" onClick={refetchNode}>{t("common.retry")}</Button>
            </>
          ) : null
        }
        actions={
          !demo && node && node.id === nodeId ? (
            <>
              {createBackup ? <Button size="sm" onClick={createBackup}>{t("nodes.createBackup")}</Button> : null}
              <Button asChild variant="outline" size="sm">
                <Link to={nodeAccessLink(node.id, accessId(params, "returnTask"))}>
                  {t("accessRecovery.troubleshoot")}
                </Link>
              </Button>
              <Button asChild variant="ghost" size="sm">
                <Link to={`/app/logs?node=${encodeURIComponent(node.name)}`}>{t("nodes.viewLogs")}</Link>
              </Button>
            </>
          ) : undefined
        }
      />

      <AccessReturn />
      <div
        ref={tablistRef}
        role="tablist"
        aria-label={t("nodes.nodeDetail.tabsAriaLabel")}
        className="-mx-4 flex gap-1 overflow-x-auto overflow-y-hidden border-b border-border px-4 thin-scrollbar sm:mx-0 sm:px-0"
      >
        {TABS.map((tab, index) => {
          const isActive = activeTab === tab.id;
          const tabId = `node-detail-tab-${tab.id}`;
          const panelId = `node-detail-panel-${tab.id}`;
          return (
            <button
              key={tab.id}
              id={tabId}
              ref={(element) => {
                tabRefs.current[tab.id] = element;
              }}
              role="tab"
              type="button"
              aria-selected={isActive}
              aria-controls={panelId}
              tabIndex={isActive ? 0 : -1}
              data-state={isActive ? "active" : "inactive"}
              className={pageTabClass(isActive)}
              onClick={() => {
                setEntryFilter({ tasks: "all", alerts: "open" });
                setTab(tab.id);
              }}
              onKeyDown={(event) => handleTabKeyDown(event, index)}
            >
              {tab.label}
            </button>
          );
        })}
      </div>

      {TABS.map((tab) => (
        <div
          key={tab.id}
          id={`node-detail-panel-${tab.id}`}
          role="tabpanel"
          aria-labelledby={`node-detail-tab-${tab.id}`}
          hidden={activeTab !== tab.id}
        >
          {activeTab === "overview" && tab.id === "overview" ? (
            <OverviewTab
              key={`overview-${nodeId}`}
              nodeId={nodeId}
              token={token}
              node={node}
              summary={summary}
              summaryError={summaryError}
              summaryLoading={summaryLoading}
              onRetrySummary={refetchSummary}
              onOpenTasks={openTasks}
              onOpenAlerts={openAlerts}
            />
          ) : null}
          {activeTab === "tasks" && tab.id === "tasks" ? (
            <TasksTab
              key={`tasks-${nodeId}`}
              nodeId={nodeId}
              token={token}
              demoTasks={demo?.tasks}
              initialFilter={entryFilter.tasks}
              onCreateBackup={createBackup}
            />
          ) : null}
          {activeTab === "alerts" && tab.id === "alerts" ? (
            <AlertsTab
              key={`alerts-${nodeId}`}
              nodeId={nodeId}
              token={token}
              demoAlerts={demo?.alerts}
              initialFilter={entryFilter.alerts}
            />
          ) : null}
          {activeTab === "profile" && tab.id === "profile" ? (
            <ProfileTab
              key={`profile-${nodeId}`}
              node={node}
              isLoading={nodeLoading}
              loadFailed={nodeLoadFailed}
              onRetry={refetchNode}
              manage={!demo && canOperate && node
                ? { href: nodeAccessLink(node.id, accessId(params, "returnTask")), canEdit: isAdmin }
                : undefined}
            />
          ) : null}
          {activeTab === "anomaly" && tab.id === "anomaly" ? (
            <AnomalyTab key={`anomaly-${nodeId}`} nodeId={nodeId} token={token} />
          ) : null}
        </div>
      ))}
    </div>
  );
}
