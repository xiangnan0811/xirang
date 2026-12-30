import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router-dom";
import { useSharedContext } from "@/context/shared-context.hooks";
import { useAlertsContext } from "@/context/alerts-context.hooks";
import { DeliveryStatsCard } from "@/pages/notifications-page.delivery-stats";
import { AlertCenter } from "@/pages/notifications/alert-center";
import { FailedDeliveries } from "@/pages/notifications/failed-deliveries";
import { PageHero } from "@/components/ui/page-hero";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { StatCardsSection } from "@/components/ui/stat-cards-section";
import { useAuth } from "@/context/auth-context.hooks";
import { apiClient } from "@/lib/api/client";
import { getSeverityMeta } from "@/lib/status";
import type { TaskFailureSummary } from "@/lib/api/tasks-api";
import { getTaskFailureSummary } from "@/lib/api/task-failure-summary-api";
import { useChannelInventory } from "@/hooks/use-channel-inventory";
import { useNotificationContextOwner } from "@/hooks/use-notification-context-owner";
import { useRecentDeliveryStats } from "@/hooks/use-recent-delivery-stats";
import { failedDeliveriesHref, parseFailedDeliveries } from "@/lib/failed-deliveries";
import { parseNotificationAlertTarget, readNotificationConfigReturn, withoutNotificationConfigReturn } from "@/lib/notification-config-context";
import { NotificationConfigLinks } from "@/components/notification-config-links";
import { GuidedRecoveryNotificationsCard } from "@/components/guided-recovery-notifications";
import { useGuidedRecoveryNotifications } from "@/hooks/use-guided-recovery-notifications";

type AlertUnreadStats = { total: number; critical: number; warning: number };

export function NotificationsPage() {
  const { token } = useAuth();
  return !token && import.meta.env.VITE_ENABLE_DEMO_MODE === "true"
    ? <DemoNotifications />
    : <NotificationsContent />;
}

function DemoNotifications() {
  const { t } = useTranslation();
  const { alerts } = useAlertsContext();
  const { loading, lastSyncedAt } = useSharedContext();
  const status = {
    open: t("notifications.statusOpen"),
    acked: t("notifications.statusAcked"),
    resolved: t("notifications.statusResolved"),
  };
  return (
    <div className="space-y-5">
      <PageHero title={t("notifications.pageTitle")} subtitle={t("notifications.demoReadOnly")} />
      {!lastSyncedAt ? (
        <p role="status">{t(loading ? "common.loading" : "notifications.alertStatsUnavailable")}</p>
      ) : alerts.length === 0 ? (
        <p role="status">{t("common.noData")}</p>
      ) : (
        <ul className="divide-y divide-border">
          {alerts.map(alert => {
            const severity = getSeverityMeta(alert.severity);
            return (
              <li key={alert.id} className="space-y-2 py-3 text-sm [overflow-wrap:anywhere]">
                <div className="flex flex-wrap items-center gap-2">
                  <Badge tone={severity.variant}>{severity.label}</Badge>
                  <span>{status[alert.status]}</span>
                  <Link className="text-primary underline" to={`/app/nodes/${alert.nodeId}?tab=profile`}>
                    {alert.nodeName}
                  </Link>
                </div>
                <p>{alert.message || alert.errorCode}</p>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}

function NotificationsContent() {
  const { t } = useTranslation();
  const { token, role } = useAuth();
  const owner = useNotificationContextOwner();
  const location = useLocation();
  const ownsRoute = location.pathname === "/app/notifications";
  const navigate = useNavigate();
  const pageRef = useRef<HTMLDivElement>(null);
  const returnFocusRef = useRef(false);
  const canWriteAlerts = role === "admin" || role === "operator";
  const canTriggerTasks = role === "admin" || role === "operator";
  const canRetryDelivery = role === "admin";
  const { globalSearch, setGlobalSearch, refreshVersion } = useSharedContext();
  const { fetchAlertDeliveryStats } = useAlertsContext();
  const channels = useChannelInventory();
  const deliveries = useRecentDeliveryStats();
  const recoveryNotifications = useGuidedRecoveryNotifications(token, role);

  const [searchParams] = useSearchParams();
  const parsedTarget = parseNotificationAlertTarget(searchParams.getAll("alert"));
  const navigationState: unknown = location.state;
  const hasReturn = navigationState !== null && typeof navigationState === "object"
    && Object.hasOwn(navigationState, "notificationConfigReturn");
  const source = hasReturn && "notificationConfigReturn" in navigationState
    ? readNotificationConfigReturn(navigationState.notificationConfigReturn) : null;
  const invalidReturn = hasReturn && (!source || source.alertId !== parsedTarget);
  const identity = JSON.stringify([owner.epoch, token, role]);
  const [appliedIdentity, setAppliedIdentity] = useState(identity);
  const identityChanged = appliedIdentity !== identity;
  const alertTarget = ownsRoute && owner.active && !identityChanged && !invalidReturn ? parsedTarget : null;
  useLayoutEffect(() => {
    // AnimatePresence may retain this page while its router context already belongs to settings.
    if (!ownsRoute) return;
    if (!identityChanged && !invalidReturn && owner.active) return;
    if (searchParams.has("alert") || hasReturn) {
      const next = new URLSearchParams(searchParams);
      next.delete("alert");
      void navigate({ pathname: location.pathname, search: next.toString(), hash: location.hash }, {
        replace: true, state: withoutNotificationConfigReturn(navigationState),
      });
      return;
    }
    // Router navigation may commit later; keep the identity fence until the old URL is actually gone.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    if (identityChanged) setAppliedIdentity(identity);
  }, [ownsRoute, identityChanged, invalidReturn, owner.active, searchParams, hasReturn, navigate, location.pathname, location.hash, navigationState, identity]);
  const clearAlertTarget = useCallback(() => {
    const next = new URLSearchParams(searchParams);
    next.delete("alert");
    returnFocusRef.current = true;
    void navigate({ pathname: location.pathname, search: next.toString(), hash: location.hash }, {
      state: withoutNotificationConfigReturn(navigationState),
    });
  }, [searchParams, navigate, location.pathname, location.hash, navigationState]);
  const failedFilter = ownsRoute && owner.active ? parseFailedDeliveries(searchParams) : null;
  const closeFailedDeliveries = () => {
    const next = new URLSearchParams(searchParams);
    for (const key of ["delivery", "hours", "integration_id"]) next.delete(key);
    returnFocusRef.current = true;
    void navigate({ pathname: location.pathname, search: next.toString(), hash: location.hash }, { state: navigationState });
  };
  useEffect(() => {
    if (!returnFocusRef.current || parsedTarget !== null || !owner.active) return;
    returnFocusRef.current = false;
    const frame = requestAnimationFrame(() => {
      pageRef.current?.querySelector<HTMLInputElement>("[data-silence-focus-fallback] input:not(:disabled)")?.focus();
    });
    return () => cancelAnimationFrame(frame);
  }, [location.key, parsedTarget, owner.active]);

  // 未读统计绑定当前请求代次。确认、解决、刷新、换身份或卸载都会让旧响应失效。
  const [alertStatsVersion, setAlertStatsVersion] = useState(0);
  const alertStatsRequestKey = useMemo(
    () => ({ token, epoch: owner.epoch, refreshVersion, alertStatsVersion }),
    [token, owner.epoch, refreshVersion, alertStatsVersion],
  );
  const [alertStats, setAlertStats] = useState<
    | { key: typeof alertStatsRequestKey; status: "success"; data: AlertUnreadStats }
    | { key: typeof alertStatsRequestKey; status: "error" }
    | null
  >(null);
  const refreshAlertStats = useCallback(() => {
    setAlertStatsVersion((version) => version + 1);
  }, []);
  useEffect(() => {
    const key = alertStatsRequestKey;
    if (!key.token) {
      return;
    }
    const controller = new AbortController();
    let active = true;
    apiClient
      .getAlertUnreadCount(key.token, { signal: controller.signal })
      .then((data) => {
        if (!active || controller.signal.aborted) {
          return;
        }
        setAlertStats({ key, status: "success", data });
      })
      .catch(() => {
        if (!active || controller.signal.aborted) {
          return;
        }
        setAlertStats({ key, status: "error" });
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [alertStatsRequestKey]);

  const deliveryFailedCount = deliveries.stats?.totalFailed ?? null;
  const deliveryStatsError = deliveries.status === "error";

  const [retryVersion, setRetryVersion] = useState(0);
  const requestKey = useMemo(
    () => ({ token, epoch: owner.epoch, refreshVersion, retryVersion }),
    [token, owner.epoch, refreshVersion, retryVersion],
  );
  const [failureSummary, setFailureSummary] = useState<
    | { key: typeof requestKey; status: "success"; data: TaskFailureSummary }
    | { key: typeof requestKey; status: "error" }
    | null
  >(null);

  useEffect(() => {
    const key = requestKey;
    if (!key.token) {
      return;
    }
    const controller = new AbortController();
    let active = true;
    getTaskFailureSummary(key.token, { signal: controller.signal })
      .then((data) => {
        if (!active || controller.signal.aborted) {
          return;
        }
        setFailureSummary({ key, status: "success", data });
      })
      .catch(() => {
        if (!active || controller.signal.aborted) {
          return;
        }
        setFailureSummary({ key, status: "error" });
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [requestKey]);

  let failureSummaryPhase: "unavailable" | "loading" | "success" | "error";
  let failureSummaryValue: number | "—" = "—";
  if (!token) {
    failureSummaryPhase = "unavailable";
  } else if (!failureSummary || failureSummary.key !== requestKey) {
    failureSummaryPhase = "loading";
  } else if (failureSummary.status === "error") {
    failureSummaryPhase = "error";
  } else {
    failureSummaryPhase = "success";
    failureSummaryValue = failureSummary.data.failedTasks;
  }
  let failureSummaryDescription: ReactNode;
  if (failureSummaryPhase === "success") {
    failureSummaryDescription = (
      <span className="block max-w-full break-words">{t("notifications.statFailedTasks24hDesc")}</span>
    );
  } else if (failureSummaryPhase === "error") {
    failureSummaryDescription = (
      <span className="flex min-w-0 max-w-full flex-col items-start gap-2">
        <span className="max-w-full break-words">{t("notifications.taskFailureStatsLoadFailed")}</span>
        <Button
          type="button"
          size="sm"
          variant="outline"
          className="max-w-full"
          aria-label={t("notifications.taskFailureStatsRetry")}
          onClick={() => setRetryVersion((version) => version + 1)}
        >
          {t("common.retry")}
        </Button>
      </span>
    );
  } else if (failureSummaryPhase === "loading") {
    failureSummaryDescription = t("common.loading");
  } else {
    failureSummaryDescription = (
      <span className="block max-w-full break-words">{t("notifications.taskFailureStatsUnavailable")}</span>
    );
  }

  let alertStatsPhase: "unavailable" | "loading" | "success" | "error";
  let alertStatsValue: AlertUnreadStats | null = null;
  if (!token) {
    alertStatsPhase = "unavailable";
  } else if (!alertStats || alertStats.key !== alertStatsRequestKey) {
    alertStatsPhase = "loading";
  } else if (alertStats.status === "error") {
    alertStatsPhase = "error";
  } else {
    alertStatsPhase = "success";
    alertStatsValue = alertStats.data;
  }

  const alertStatsDescription = (withRetry: boolean): ReactNode => {
    if (alertStatsPhase === "success") {
      return undefined;
    }
    if (alertStatsPhase === "error") {
      return (
        <span className="flex min-w-0 max-w-full flex-col items-start gap-2">
          <span className="max-w-full break-words">{t("notifications.alertStatsLoadFailed")}</span>
          {withRetry ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="max-w-full"
              aria-label={t("notifications.alertStatsRetry")}
              onClick={refreshAlertStats}
            >
              {t("common.retry")}
            </Button>
          ) : null}
        </span>
      );
    }
    if (alertStatsPhase === "loading") {
      return t("common.loading");
    }
    return (
      <span className="block max-w-full break-words">{t("notifications.alertStatsUnavailable")}</span>
    );
  };

  const { integrations } = channels;
  const channelsKnown = channels.status === "success";
  const channelsError = channels.status === "error";
  const activeIntegrations = integrations.filter((item) => item.enabled).length;
  const channelsUnavailable = !token ? t("notifications.failedView.channelsUnavailable")
    : t(channelsError ? "notifications.failedView.channelsLoadFailed" : "common.loading");
  const deliveryUnavailable = !token ? t("notifications.deliveryStatsUnavailable")
    : t(deliveryStatsError ? "notifications.deliveryStatsLoadFailed" : "common.loading");
  const showRecoveryCard = recoveryNotifications.enabled && owner.active;
  const pinRecoveryCard = showRecoveryCard && recoveryNotifications.unreadCount > 0;
  const recoveryCard = showRecoveryCard ? (
    <GuidedRecoveryNotificationsCard key="recovery-notifications" state={recoveryNotifications} />
  ) : null;
  const statCards = (
    <StatCardsSection
      key="stat-cards"
      className="animate-slide-up [animation-delay:150ms] xl:grid-cols-5 [&>:last-child]:col-span-2 xl:[&>:last-child]:col-span-1"
      compact
      items={[
        {
          title: t("notifications.statOpenAlerts"),
          value: alertStatsValue ? alertStatsValue.total : "—",
          description: alertStatsDescription(true),
          tone:
            alertStatsPhase === "success"
              ? "destructive"
              : alertStatsPhase === "error"
                ? "warning"
                : undefined,
        },
        {
          title: t("notifications.statCriticalAlerts"),
          value: alertStatsValue ? alertStatsValue.critical : "—",
          description: alertStatsDescription(false),
          tone:
            alertStatsPhase === "success" || alertStatsPhase === "error" ? "warning" : undefined,
        },
        {
          title: t("notifications.statEnabledChannels"),
          value: channelsKnown ? `${activeIntegrations}/${integrations.length}` : "—",
          description: channelsKnown ? t("notifications.statEnabledChannelsDesc") : channelsError ? (
            <span className="flex min-w-0 max-w-full flex-col items-start gap-2">
              <span className="max-w-full break-words">{channelsUnavailable}</span>
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="max-w-full"
                aria-label={t("notifications.failedView.channelsRetry")}
                onClick={channels.retry}
              >
                {t("common.retry")}
              </Button>
            </span>
          ) : channelsUnavailable,
          tone: channelsError || (channelsKnown && activeIntegrations === 0) ? "warning" : channelsKnown ? "success" : undefined,
        },
        {
          title: t("notifications.statFailedTasks24h"),
          value: failureSummaryValue,
          description: failureSummaryDescription,
          tone: failureSummaryPhase === "error" ? "warning" : failureSummaryPhase === "success" ? "info" : undefined,
        },
        {
          title: t("notifications.statDeliveryFailed24h"),
          value: deliveryFailedCount === null ? "—" : deliveryFailedCount,
          href: deliveryFailedCount ? failedDeliveriesHref() : undefined,
          description: deliveryFailedCount !== null ? (
            <>
              {t("notifications.statDeliveryFailed24hDesc")}
              {deliveryFailedCount > 0 ? (
                <span className="mt-1 block underline underline-offset-4">{t("notifications.failedView.open")}</span>
              ) : null}
            </>
          ) : deliveryStatsError ? (
            <span className="flex min-w-0 max-w-full flex-col items-start gap-2">
              <span className="max-w-full break-words">{deliveryUnavailable}</span>
              <span className="flex max-w-full flex-wrap items-center gap-2">
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  aria-label={t("notifications.failedView.deliveryStatsRetry")}
                  onClick={deliveries.retry}
                >
                  {t("common.retry")}
                </Button>
                {/* The failed list is a separate read and may still load. */}
                <Link className="underline underline-offset-4" to={failedDeliveriesHref()}>
                  {t("notifications.failedView.open")}
                </Link>
              </span>
            </span>
          ) : deliveryUnavailable,
          tone:
            deliveryFailedCount === null
              ? deliveryStatsError
                ? ("warning" as const)
                : undefined
              : deliveryFailedCount > 0
                ? ("warning" as const)
                : ("success" as const),
        },
      ]}
    />
  );
  const alertCenter = token && owner.active ? (
    <AlertCenter
      // Keep the delivery owner mounted across target/list navigation; per-visit keys live inside AlertCenter.
      key="alert-center"
      sessionKey={alertTarget === null ? null : location.key}
      token={token}
      canWriteAlerts={canWriteAlerts}
      canTriggerTasks={canTriggerTasks}
      canRetryDelivery={canRetryDelivery}
      integrations={integrations}
      globalSearch={globalSearch}
      setGlobalSearch={setGlobalSearch}
      alertTarget={alertTarget}
      onClearAlertTarget={clearAlertTarget}
      onAlertMutated={refreshAlertStats}
      refreshVersion={refreshVersion}
    />
  ) : null;
  const deliveryStats = token ? (
    <DeliveryStatsCard key={`delivery-stats:${owner.epoch}`} fetchAlertDeliveryStats={fetchAlertDeliveryStats} refreshVersion={refreshVersion} />
  ) : null;
  const failedPanel = token && failedFilter ? (
    <FailedDeliveries
      key={`failed-deliveries:${JSON.stringify([owner.epoch, role])}`}
      token={token}
      filter={failedFilter}
      channels={integrations}
      refreshVersion={refreshVersion}
      onClose={closeFailedDeliveries}
    />
  ) : null;
  // Keyed siblings keep the restore-results region mounted when async unread counts pin it above stats.
  const sections = pinRecoveryCard
    ? [recoveryCard, statCards, alertCenter, deliveryStats]
    : [statCards, alertCenter, recoveryCard, deliveryStats];

  return (
    <div ref={pageRef} className="space-y-5 animate-fade-in">
      <PageHero
        title={t("notifications.pageTitle")}
        actions={owner.active && role === "admin" ? <NotificationConfigLinks alertId={null} /> : undefined}
      />

      {failedPanel}
      {sections}
    </div>
  );
}
