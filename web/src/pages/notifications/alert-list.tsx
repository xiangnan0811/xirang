import type { MutableRefObject, Ref } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { ChevronDown, ChevronUp, Loader2 } from "lucide-react";
import { alertStatusMeta } from "@/pages/notifications-page.utils";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { InlineAlert } from "@/components/ui/inline-alert";
import { formatTime } from "@/lib/date-utils";
import { getSeverityMeta } from "@/lib/status";
import type { AlertDeliveryRecord, AlertRecord } from "@/types/domain";
import { AlertBulkActions } from "./alert-bulk-actions";
import { canResendDelivery, isPolicyBlocked } from "./alert-delivery.utils";
import { AlertEscalationTimeline, AnomalyAlertContext } from "./alert-detail";
import { AlertEscalationPreview } from "@/components/escalation-preview";
import { parseNotificationAlertId } from "@/lib/notification-config-context";
import { NotificationConfigLinks } from "@/components/notification-config-links";
type SortField = "triggered_at" | "severity" | "status" | "node_name";

export type AlertListProps = {
  token: string;
  alerts: AlertRecord[];
  highlightedAlertId: string | null;
  highlightRef: (alertId: string, el: HTMLElement | null) => void;
  viewMode: "list" | "cards";
  sortBy: SortField;
  sortOrder: "asc" | "desc";
  onToggleSort: (field: SortField) => void;
  deliveryOpenAlertId: string | null;
  deliveryLoadingAlertId: string | null;
  deliveryMap: Record<string, AlertDeliveryRecord[]>;
  /** When the latest delivery read of an alert failed, keyed by alert id. */
  deliveryFailedAt?: Record<string, string>;
  /** Optional `{id: { count }}` lookup populated lazily when a delivery
   *  panel opens. count > 1 means this alert is part of an in-memory
   *  grouping window; the row renders a "+N 条同类" badge. */
  groupInfoMap?: Record<string, { count: number }>;
  retryingDeliveryKey: string | null;
  retryingAllAlertId: string | null;
  unknownDeliveryIds?: ReadonlySet<string>;
  hasUnknownDeliveries?: boolean;
  integrationNameMap: Map<string, string>;
  selectedAlertIds: string[];
  /** Extra target alert loaded outside the list query; excluded from batch selection and select-all. */
  pinnedTargetAlertId?: string | null;
  bulkResolving: boolean;
  canWriteAlerts: boolean;
  canTriggerTasks: boolean;
  retryBusy?: boolean;
  unknownRetryTaskIds?: ReadonlySet<number>;
  canRetryDelivery: boolean;
  canManageSilences: boolean;
  onSelectionChange: (alertId: string, selected: boolean) => void;
  onSelectAllVisible: (selected: boolean) => void;
  onRetry: (alert: AlertRecord) => void;
  onAck: (alert: AlertRecord) => void;
  onResolve: (alert: AlertRecord) => void;
  onResolveNodeAlerts: (alert: AlertRecord) => void;
  onToggleDeliveries: (alertId: string) => void;
  onRecheckDeliveries: (alertId: string) => void;
  onRetryDelivery: (alertId: string, deliveryId: string) => void;
  onRetryAllFailed: (alertId: string) => void;
  onSilence: (alert: AlertRecord) => void;
  silenceReturnRef: MutableRefObject<HTMLButtonElement | null>;
  silenceFocusScopeRef: Ref<HTMLDivElement>;
};

export function AlertList({
  token,
  alerts,
  highlightedAlertId,
  highlightRef,
  viewMode,
  sortBy,
  sortOrder,
  onToggleSort,
  deliveryOpenAlertId,
  deliveryLoadingAlertId,
  deliveryMap,
  deliveryFailedAt,
  groupInfoMap,
  retryingDeliveryKey,
  retryingAllAlertId,
  unknownDeliveryIds,
  hasUnknownDeliveries,
  integrationNameMap,
  selectedAlertIds,
  pinnedTargetAlertId = null,
  bulkResolving,
  canWriteAlerts,
  canTriggerTasks,
  retryBusy = false,
  unknownRetryTaskIds,
  canRetryDelivery,
  canManageSilences,
  onSelectionChange,
  onSelectAllVisible,
  onRetry,
  onAck,
  onResolve,
  onResolveNodeAlerts,
  onToggleDeliveries,
  onRecheckDeliveries,
  onRetryDelivery,
  onRetryAllFailed,
  onSilence,
  silenceReturnRef,
  silenceFocusScopeRef,
}: AlertListProps) {
  const { t } = useTranslation();

  const selectedSet = new Set(selectedAlertIds);
  const visibleUnresolvedAlerts = alerts.filter((alert) => alert.status !== "resolved" && alert.id !== pinnedTargetAlertId);
  const allVisibleSelected = visibleUnresolvedAlerts.length > 0 && visibleUnresolvedAlerts.every((alert) => selectedSet.has(alert.id));
  const someVisibleSelected = visibleUnresolvedAlerts.some((alert) => selectedSet.has(alert.id));

  const sortIndicator = (field: SortField) => {
    if (sortBy !== field) return null;
    return sortOrder === "asc"
      ? <ChevronUp className="inline size-3.5" aria-hidden="true" />
      : <ChevronDown className="inline size-3.5" aria-hidden="true" />;
  };

  const sortableThProps = (field: SortField) => ({
    role: "button" as const,
    tabIndex: 0,
    className: "px-3 py-2.5 cursor-pointer select-none",
    onClick: () => onToggleSort(field),
    onKeyDown: (e: React.KeyboardEvent) => {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        onToggleSort(field);
      }
    },
  });

  const taskGuidance = (alert: AlertRecord) => {
    const taskId = alert.taskId;
    if (!Number.isSafeInteger(taskId) || !taskId || taskId <= 0) return null;
    return (
      <div className="mt-1 space-y-1 text-xs text-muted-foreground">
        <p>{t("tasks.executionGuidance.alertHistory")}</p>
        <Link className="text-primary underline" to={`/app/tasks?taskIds=${taskId}`}>
          {t("tasks.executionGuidance.alertTask")}
        </Link>
      </div>
    );
  };

  // --- 投递记录面板 ---
  const getDeliveryStatusMeta = (status: AlertDeliveryRecord["status"]) => {
    switch (status) {
      case "sent":
        return { label: t("notifications.deliverySent"), tone: "success" as const };
      case "failed":
        return { label: t("notifications.deliveryFailed"), tone: "destructive" as const };
      case "retrying":
        return { label: t("notifications.deliveryRetrying"), tone: "warning" as const };
      case "sending":
        return { label: t("notifications.deliverySending"), tone: "info" as const };
      case "pending":
        return { label: t("notifications.deliveryPending"), tone: "neutral" as const };
      case "unknown":
      default:
        return { label: t("notifications.deliveryUnknown"), tone: "neutral" as const };
    }
  };

  const renderDeliveryPanel = (alert: AlertRecord) => {
    const isOpen = deliveryOpenAlertId === alert.id;
    if (!isOpen) return null;
    const deliveryPanelId = `alert-delivery-panel-${alert.id}`;
    const canonicalId = parseNotificationAlertId(alert.id);
    const numericId = canonicalId === null ? null : Number(canonicalId);
    const deliveries = deliveryMap[alert.id] ?? [];
    const failedAt = deliveryFailedAt?.[alert.id];
    return (
      <div
        id={deliveryPanelId}
        role="region"
        aria-label={t("notifications.deliveryPanelAriaLabel", { code: alert.errorCode })}
        aria-busy={deliveryLoadingAlertId === alert.id}
        className="mt-3 rounded-md border border-border bg-muted/25 p-2"
      >
        {hasUnknownDeliveries ? (
          <div className="mb-2 space-y-1">
            <p role="status" className="text-xs text-warning">{t("notifications.resendOutcomeUnknown")}</p>
            <Button size="sm" variant="outline" disabled={deliveryLoadingAlertId === alert.id || retryingAllAlertId !== null || retryingDeliveryKey !== null} onClick={() => onRecheckDeliveries(alert.id)}>
              {t("notifications.recheckDeliveries")}
            </Button>
          </div>
        ) : null}
        {deliveryLoadingAlertId === alert.id ? (
          <p role="status" className="text-xs text-muted-foreground">{t("notifications.deliveryLoading")}</p>
        ) : failedAt !== undefined ? (
          <InlineAlert tone="warning" title={t("notifications.recordDeliveryLoadFailed")}>
            <p>{t("notifications.recordDeliveryLoadFailedDesc")}</p>
            <p className="tabular-nums">{t("notifications.recordFailedAt", { time: failedAt })}</p>
            {/* An unresolved resend already offers the same read as "recheck" above. */}
            {hasUnknownDeliveries ? null : (
              <Button size="sm" variant="outline" className="mt-2" onClick={() => onRecheckDeliveries(alert.id)}>
                {t("common.retry")}
              </Button>
            )}
          </InlineAlert>
        ) : deliveries.length ? (
          <div className="space-y-2">
            {canRetryDelivery && deliveries.some((delivery) => canResendDelivery(delivery, unknownDeliveryIds)) ? (
              <Button
                size="sm"
                variant="outline"
                disabled={retryingAllAlertId !== null || retryingDeliveryKey !== null}
                onClick={() => onRetryAllFailed(alert.id)}
              >
                {retryingAllAlertId === alert.id && <Loader2 className="mr-1 size-4 animate-spin" aria-hidden="true" />}
                {t("notifications.resendAllFailed")}
              </Button>
            ) : null}
            {!canRetryDelivery && deliveries.some((delivery) => canResendDelivery(delivery)) ? (
              <p className="text-xs text-muted-foreground">{t("notifications.recordReadOnlyHint")}</p>
            ) : null}
            {deliveries.map((delivery) => {
              const statusMeta = getDeliveryStatusMeta(delivery.status);
              const isRetryable = canResendDelivery(delivery, unknownDeliveryIds);
              const blocked = isPolicyBlocked(delivery);
              return (
                <div key={delivery.id} className="rounded border border-border bg-card px-2 py-1.5 text-xs">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="flex min-w-0 flex-wrap items-baseline gap-x-2">
                      <span className="font-medium [overflow-wrap:anywhere]">
                        {integrationNameMap.get(delivery.integrationId) ?? delivery.integrationId}
                      </span>
                      <span className="tabular-nums text-muted-foreground">
                        {t("notifications.failedView.deliveryId", { id: delivery.id.replace(/^delivery-/, "") })}
                      </span>
                    </span>
                    <Badge tone={statusMeta.tone}>
                      {statusMeta.label}
                    </Badge>
                  </div>
                  <p className="mt-1 text-muted-foreground">{t("notifications.deliveryTime", { time: delivery.createdAt })}</p>
                  {delivery.attemptCount != null && (
                    <p className="mt-0.5 text-muted-foreground">{t("notifications.deliveryAttempts", { count: delivery.attemptCount })}</p>
                  )}
                  {delivery.nextRetryAt && (
                    <p className="mt-0.5 text-muted-foreground">
                      {t("notifications.deliveryNextRetry", { time: formatTime(delivery.nextRetryAt) })}
                    </p>
                  )}
                  {delivery.lastError ? (
                    <p className="mt-0.5 whitespace-pre-wrap text-[hsl(var(--destructive-text))] [overflow-wrap:anywhere]">
                      {delivery.lastError}
                    </p>
                  ) : null}
                  {blocked && delivery.status === "failed" ? (
                    <p className="mt-0.5 text-muted-foreground">
                      {t("notifications.recordResendBlockedDecision", { decision: delivery.decision })}
                    </p>
                  ) : null}
                  {canRetryDelivery && !blocked && (isRetryable || delivery.status === "retrying" || (delivery.status === "failed" && !!delivery.nextRetryAt) || unknownDeliveryIds?.has(delivery.id)) ? (
                    <Button
                      className="mt-2"
                      size="sm"
                      variant="outline"
                      disabled={!isRetryable || retryingDeliveryKey !== null || retryingAllAlertId !== null}
                      onClick={() => onRetryDelivery(alert.id, delivery.id)}
                    >
                      {retryingDeliveryKey === delivery.id && <Loader2 className="mr-1 size-4 animate-spin" aria-hidden="true" />}
                      {t("notifications.resendNotification")}
                    </Button>
                  ) : null}
                </div>
              );
            })}
          </div>
        ) : (
          <p className="text-xs text-muted-foreground">{t("notifications.noDeliveryRecords")}</p>
        )}
        {numericId !== null ? <AlertEscalationTimeline token={token} alertId={numericId} integrationNameMap={integrationNameMap} /> : null}
        <p className="mt-2 text-xs text-muted-foreground">{t("tasks.executionGuidance.alertMeaning")}</p>
        {taskGuidance(alert)}
        {Number.isSafeInteger(alert.taskId) && alert.taskId && alert.taskId > 0 ? (
          <p className="mt-2 text-xs text-muted-foreground">{t("tasks.executionGuidance.nextSteps")}</p>
        ) : null}
        <NotificationConfigLinks alertId={alert.id} />
        <AlertEscalationPreview
          token={token}
          alertId={numericId}
          active={isOpen}
          revisionKey={JSON.stringify(alert)}
        />
        <AnomalyAlertContext token={token} errorCode={alert.errorCode} nodeId={alert.nodeId} />
      </div>
    );
  };

  // --- 卡片视图 ---
  const renderCardView = (items: AlertRecord[]) => (
    <div className="space-y-2">
      {items.map((alert) => {
        const severity = getSeverityMeta(alert.severity);
        const status = alertStatusMeta(alert.status);
        const toneClass = alert.severity === "critical" ? "bg-destructive" : alert.severity === "warning" ? "bg-warning" : "bg-info";
        const displayNode = alert.nodeId === 0 ? t("slo.platformAlert") : alert.nodeName;
        return (
          <div
            key={alert.id}
            ref={alert.id === highlightedAlertId ? (el) => highlightRef(alert.id, el) : undefined}
            className="rounded-lg border border-border bg-card shadow-sm overflow-hidden relative group p-4 transition-colors hover:bg-muted/10"
          >
            <div className={`absolute top-0 left-0 w-1.5 h-full ${toneClass} opacity-60 group-hover:opacity-100 transition-opacity`} />
            <div className="flex flex-col flex-wrap items-start justify-between gap-2 pl-2 sm:flex-row">
              <div className="flex-1 min-w-0">
                <div className="flex flex-wrap items-center gap-2">
                  {canWriteAlerts ? (
                    <Checkbox
                      checked={alert.id !== pinnedTargetAlertId && selectedSet.has(alert.id)}
                      disabled={alert.status === "resolved" || bulkResolving || alert.id === pinnedTargetAlertId}
                      aria-label={t("notifications.selectAlert", { node: displayNode, code: alert.errorCode })}
                      onCheckedChange={(checked) => onSelectionChange(alert.id, checked === true)}
                    />
                  ) : null}
                  <span className="font-medium text-foreground/90 truncate">
                    {displayNode}
                  </span>
                  <Badge tone={severity.variant}>{severity.label}</Badge>
                  <Badge tone={status.variant}>{status.label}</Badge>
                  {groupInfoMap?.[alert.id]?.count != null && groupInfoMap[alert.id].count > 1 ? (
                    <Badge
                      tone="neutral"
                      title={t("notifications.groupBadgeTooltip", {
                        count: groupInfoMap[alert.id].count,
                      })}
                    >
                      {t("notifications.groupBadge", {
                        count: groupInfoMap[alert.id].count - 1,
                      })}
                    </Badge>
                  ) : null}
                </div>
                <p className="mt-1.5 text-sm [overflow-wrap:anywhere]">{alert.message}</p>
                {taskGuidance(alert)}
                <div className="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-xs text-muted-foreground">
                  {alert.taskId ? (
                    <span>{t("notifications.taskLabel", { id: alert.taskId })}{alert.taskRunId ? ` ${t("notifications.taskRunLabel", { id: alert.taskRunId })}` : ""}</span>
                  ) : (
                    <span>{t("notifications.nodeProbe")}</span>
                  )}
                  <span>{alert.policyName}</span>
                  <span>{alert.triggeredAt}</span>
                </div>
              </div>
              <div className="shrink-0">
                <AlertBulkActions
                  alert={alert}
                  deliveryOpen={deliveryOpenAlertId === alert.id}
                  canWriteAlerts={canWriteAlerts}
                  canTriggerTasks={canTriggerTasks}
                  retryBusy={retryBusy}
                  retryDisabled={Boolean(alert.taskId && unknownRetryTaskIds?.has(alert.taskId))}
                  canManageSilences={canManageSilences}
                  onRetry={onRetry}
                  onAck={onAck}
                  onResolve={onResolve}
                  onResolveNodeAlerts={onResolveNodeAlerts}
                  onToggleDeliveries={onToggleDeliveries}
                  onSilence={onSilence}
                  silenceReturnRef={silenceReturnRef}
                />
              </div>
            </div>
            {renderDeliveryPanel(alert)}
          </div>
        );
      })}
    </div>
  );

  // --- 表格视图 ---
  const renderTableView = (items: AlertRecord[]) => (
    <div className="rounded-lg border border-border bg-card overflow-x-auto">
      {/* Fixed columns: the message gives way first, so row actions stay in view on a 1280px screen. */}
      <table className="w-full min-w-[900px] table-fixed text-left text-sm">
        <thead>
          <tr className="border-b border-border bg-muted/35 text-mini uppercase tracking-wide text-muted-foreground">
            {canWriteAlerts ? (
              <th scope="col" className="px-3 py-2.5 w-[44px]">
                <Checkbox
                  checked={allVisibleSelected ? true : someVisibleSelected ? "indeterminate" : false}
                  disabled={!visibleUnresolvedAlerts.length || bulkResolving}
                  aria-label={t("notifications.selectAllVisibleAlerts")}
                  onCheckedChange={(checked) => onSelectAllVisible(checked === true)}
                />
              </th>
            ) : null}
            <th scope="col" {...sortableThProps("severity")} className="px-3 py-2.5 w-[92px] cursor-pointer select-none">
              {t("notifications.colSeverity")} {sortIndicator("severity")}
            </th>
            <th scope="col" {...sortableThProps("node_name")} className="px-3 py-2.5 w-[116px] cursor-pointer select-none">
              {t("notifications.colNode")} {sortIndicator("node_name")}
            </th>
            <th scope="col" className="px-3 py-2.5">
              {t("notifications.colMessage")}
            </th>
            <th scope="col" className="px-3 py-2.5 w-[104px]">{t("notifications.colPolicy")}</th>
            <th scope="col" {...sortableThProps("triggered_at")} className="px-3 py-2.5 w-[100px] cursor-pointer select-none">
              {t("notifications.colTime")} {sortIndicator("triggered_at")}
            </th>
            <th scope="col" {...sortableThProps("status")} className="px-3 py-2.5 w-[124px] cursor-pointer select-none">
              {t("notifications.colStatus")} {sortIndicator("status")}
            </th>
            <th scope="col" className="px-3 py-2.5 w-[192px]">{t("common.actions")}</th>
          </tr>
        </thead>
        <tbody>
          {items.map((alert) => {
            const severity = getSeverityMeta(alert.severity);
            const status = alertStatusMeta(alert.status);
            const displayNode = alert.nodeId === 0 ? t("slo.platformAlert") : alert.nodeName;
            return (
              <tr
                key={alert.id}
                ref={alert.id === highlightedAlertId ? (el) => highlightRef(alert.id, el) : undefined}
                className="border-b border-border/60 transition-colors duration-200 ease-out hover:bg-muted/40 group"
              >
                {canWriteAlerts ? (
                  <td className="px-3 py-2.5">
                    <Checkbox
                      checked={alert.id !== pinnedTargetAlertId && selectedSet.has(alert.id)}
                      disabled={alert.status === "resolved" || bulkResolving || alert.id === pinnedTargetAlertId}
                      aria-label={t("notifications.selectAlert", { node: displayNode, code: alert.errorCode })}
                      onCheckedChange={(checked) => onSelectionChange(alert.id, checked === true)}
                    />
                  </td>
                ) : null}
                <td className="px-3 py-2.5">
                  <Badge tone={severity.variant}>{severity.label}</Badge>
                </td>
                <td className="px-3 py-2.5 font-medium [overflow-wrap:anywhere]">{displayNode}</td>
                <td className="px-3 py-2.5" title={alert.message}>
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="line-clamp-2 min-w-0 [overflow-wrap:anywhere]">{alert.message}</span>
                    {groupInfoMap?.[alert.id]?.count != null && groupInfoMap[alert.id].count > 1 ? (
                      <Badge
                        tone="neutral"
                        title={t("notifications.groupBadgeTooltip", {
                          count: groupInfoMap[alert.id].count,
                        })}
                      >
                        {t("notifications.groupBadge", {
                          count: groupInfoMap[alert.id].count - 1,
                        })}
                      </Badge>
                    ) : null}
                  </div>
                  {taskGuidance(alert)}
                </td>
                <td className="px-3 py-2.5 text-muted-foreground text-xs [overflow-wrap:anywhere]">{alert.policyName}</td>
                <td className="px-3 py-2.5 text-muted-foreground text-xs">{alert.triggeredAt}</td>
                <td className="px-3 py-2.5">
                  <Badge tone={status.variant}>{status.label}</Badge>
                </td>
                <td className="px-3 py-2.5">
                  <AlertBulkActions
                    alert={alert}
                    deliveryOpen={deliveryOpenAlertId === alert.id}
                    canWriteAlerts={canWriteAlerts}
                    canTriggerTasks={canTriggerTasks}
                    retryBusy={retryBusy}
                    retryDisabled={Boolean(alert.taskId && unknownRetryTaskIds?.has(alert.taskId))}
                    canManageSilences={canManageSilences}
                    onRetry={onRetry}
                    onAck={onAck}
                    onResolve={onResolve}
                    onResolveNodeAlerts={onResolveNodeAlerts}
                    onToggleDeliveries={onToggleDeliveries}
                    onSilence={onSilence}
                    silenceReturnRef={silenceReturnRef}
                  />
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {items.map((alert) => deliveryOpenAlertId === alert.id ? (
        <div key={`delivery-${alert.id}`} className="px-3 pb-3">
          {renderDeliveryPanel(alert)}
        </div>
      ) : null)}
    </div>
  );

  return (
    <div ref={silenceFocusScopeRef} data-silence-focus-scope="">
      <p className="mb-2 text-xs text-muted-foreground">{t("tasks.executionGuidance.alertMeaning")}</p>
      {/* 移动端始终卡片，桌面端按 viewMode 切换 */}
      <div className="md:hidden">
        {renderCardView(alerts)}
      </div>
      <div className="hidden md:block">
        {viewMode === "list" ? renderTableView(alerts) : renderCardView(alerts)}
      </div>
    </div>
  );
}
