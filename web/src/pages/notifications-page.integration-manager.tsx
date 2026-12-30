import { useCallback, useId, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import {
  Loader2,
  Plus,
  Trash2,
  Wrench,
} from "lucide-react";
import { integrationIcon } from "@/pages/notifications-page.utils";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { EmptyState } from "@/components/ui/empty-state";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { Switch } from "@/components/ui/switch";
import { toast } from "@/components/ui/toast-sonner";
import type { ChannelInventory } from "@/hooks/use-channel-inventory";
import { useConfirm } from "@/hooks/use-confirm";
import { useNotificationContextOwner } from "@/hooks/use-notification-context-owner";
import type { RecentDeliveryStats } from "@/hooks/use-recent-delivery-stats";
import { channelNumber, failedDeliveriesHref } from "@/lib/failed-deliveries";
import { getErrorMessage } from "@/lib/utils";
import type { IntegrationChannel } from "@/types/domain";

type IntegrationManagerProps = {
  inventory: ChannelInventory;
  deliveries: RecentDeliveryStats;
  toggleIntegration: (id: string) => Promise<void>;
  testIntegration: (id: string) => Promise<{ ok: boolean; message: string; latencyMs: number }>;
  removeIntegration: (id: string) => Promise<void>;
  onOpenCreate: () => void;
  onOpenEdit: (integration: IntegrationChannel) => void;
};

/** Last-24-hour outcome for one channel, taken from the shared statistics read. */
function ChannelDeliveries({ integration, deliveries }: { integration: IntegrationChannel; deliveries: RecentDeliveryStats }) {
  const { t } = useTranslation();
  const { stats, status } = deliveries;
  const row = stats?.byIntegration.find((item) => item.integrationId === integration.id);
  const channel = channelNumber(integration.id);
  let summary: string;
  if (!stats) summary = t(status === "loading" ? "notifications.channelDeliveryLoading" : "notifications.channelDeliveryUnknown");
  else if (!row || row.sent + row.failed === 0) summary = t("notifications.channelDeliveryNone");
  else summary = t("notifications.channelDelivery24h", { sent: row.sent, failed: row.failed });
  // With statistics unavailable the failed list may still load, so its link stays.
  const failed = row?.failed ?? 0;
  const linkLabel = failed > 0
    ? t("notifications.failedView.openChannelFailed", { count: failed })
    : status === "error" ? t("notifications.failedView.openChannel") : null;
  return (
    <p className="flex flex-wrap items-center gap-x-3 gap-y-1">
      <span className="tabular-nums">{summary}</span>
      {linkLabel && channel !== undefined ? (
        <Link
          className="rounded-sm font-medium text-primary underline underline-offset-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          to={failedDeliveriesHref(24, channel)}
          aria-label={failed > 0
            ? t("notifications.failedView.openChannelFailedAria", { count: failed, name: integration.name, hours: 24 })
            : t("notifications.failedView.openChannelAria", { name: integration.name, hours: 24 })}
        >
          {linkLabel}
        </Link>
      ) : null}
    </p>
  );
}

export function IntegrationManager({
  inventory,
  deliveries,
  toggleIntegration,
  testIntegration,
  removeIntegration,
  onOpenCreate,
  onOpenEdit,
}: IntegrationManagerProps) {
  const { t } = useTranslation();
  const lastChannelHintId = useId();
  const owner = useNotificationContextOwner();
  const { integrations } = inventory;
  const onlyEnabledId = integrations.filter((integration) => integration.enabled).length === 1
    ? integrations.find((integration) => integration.enabled)?.id
    : undefined;
  const { confirm, dialog } = useConfirm();
  const [testingIntegrationMap, setTestingIntegrationMap] = useState<Record<string, number>>({});
  const [updatingIntegrationMap, setUpdatingIntegrationMap] = useState<Record<string, number>>({});

  const beginOp = useCallback((integrationId: string, type: "test" | "update") => {
    const setter = type === "test" ? setTestingIntegrationMap : setUpdatingIntegrationMap;
    setter((prev) => ({ ...prev, [integrationId]: (prev[integrationId] ?? 0) + 1 }));
  }, []);

  const endOp = useCallback((integrationId: string, type: "test" | "update") => {
    const setter = type === "test" ? setTestingIntegrationMap : setUpdatingIntegrationMap;
    setter((prev) => {
      const next = Math.max(0, (prev[integrationId] ?? 0) - 1);
      if (next === 0) {
        return Object.fromEntries(Object.entries(prev).filter(([key]) => key !== integrationId));
      }
      return { ...prev, [integrationId]: next };
    });
  }, []);

  const handleDelete = async (integration: IntegrationChannel) => {
    if (!owner.active || owner.role !== "admin") return;
    const owns = owner.capture();
    if (!owns()) return;

    const ok = await confirm({
      title: t("notifications.deleteIntegration"),
      description: integration.id === onlyEnabledId
        ? `${t("notifications.deleteIntegrationDesc", { name: integration.name })} ${t("notifications.deleteLastChannelDesc")}`
        : t("notifications.deleteIntegrationDesc", { name: integration.name }),
      tone: "destructive",
    });
    if (!ok || !owns()) return;

    beginOp(integration.id, "update");
    try {
      await removeIntegration(integration.id);
      if (!owns()) return;
      toast.success(t("notifications.deletedIntegration", { name: integration.name }));
    } catch (error) {
      if (!owns()) return;
      toast.error(getErrorMessage(error));
    } finally {
      if (owns()) {
        endOp(integration.id, "update");
      }
    }
  };

  const handleToggle = async (integration: IntegrationChannel) => {
    if (!owner.active || owner.role !== "admin") return;
    const owns = owner.capture();
    if (!owns()) return;

    beginOp(integration.id, "update");
    try {
      await toggleIntegration(integration.id);
      if (!owns()) return;
      toast.success(
        t("notifications.toggledSuccess", {
          name: integration.name,
          action: integration.enabled ? t("common.disabled") : t("common.enabled"),
        })
      );
    } catch (error) {
      if (!owns()) return;
      toast.error(getErrorMessage(error));
    } finally {
      if (owns()) {
        endOp(integration.id, "update");
      }
    }
  };

  const handleTest = async (integration: IntegrationChannel) => {
    if (!owner.active || owner.role !== "admin") return;
    const owns = owner.capture();
    if (!owns()) return;

    beginOp(integration.id, "test");
    try {
      const result = await testIntegration(integration.id);
      if (!owns()) return;
      if (result.ok) {
        toast.success(
          t("notifications.testResultSuccess", {
            name: integration.name,
            message: result.message,
            latency: result.latencyMs,
          })
        );
      } else {
        toast.error(result.message);
      }
    } catch (error) {
      if (!owns()) return;
      toast.error(getErrorMessage(error));
    } finally {
      if (owns()) {
        endOp(integration.id, "test");
      }
    }
  };

  return (
    <>
      <Card className="rounded-lg border border-border bg-card">
        <CardContent className="space-y-4 pt-6">
          <div className="flex flex-wrap items-center justify-between gap-4">
            <div className="flex items-center gap-2 font-medium">
              {t("notifications.integrationSettingsTitle")}
            </div>
            <Button
              size="sm"
              disabled={!owner.active || owner.role !== "admin"}
              onClick={onOpenCreate}
            >
              <Plus className="mr-1 size-3.5" aria-hidden="true" />
              {t("notifications.addIntegration")}
            </Button>
          </div>
          {deliveries.status === "error" && integrations.length > 0 ? (
            <InlineAlert tone="warning" title={t("notifications.deliveryStatsLoadFailed")}>
              <Button size="sm" variant="outline" className="mt-1" aria-label={t("notifications.failedView.deliveryStatsRetry")} onClick={deliveries.retry}>
                {t("common.retry")}
              </Button>
            </InlineAlert>
          ) : null}
          {inventory.status === "loading" ? (
            <LoadingState rows={3} />
          ) : inventory.status === "error" ? (
            <InlineAlert tone="warning" title={t("notifications.failedView.channelsLoadFailed")}>
              <p>{t("notifications.channelsLoadFailedDesc")}</p>
              <Button size="sm" variant="outline" className="mt-2" aria-label={t("notifications.failedView.channelsRetry")} onClick={inventory.retry}>
                {t("common.retry")}
              </Button>
            </InlineAlert>
          ) : integrations.length ? (
            integrations.map((integration) => {
              const Icon = integrationIcon(integration.type);
              const isUpdating = (updatingIntegrationMap[integration.id] ?? 0) > 0;
              const isTesting = (testingIntegrationMap[integration.id] ?? 0) > 0;
              const busy = isUpdating || isTesting;
              const isOnlyEnabled = integration.id === onlyEnabledId;

              return (
                <div key={integration.id} className="rounded-lg border border-border bg-card shadow-sm overflow-hidden p-3 transition-colors hover:bg-muted/10">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-3">
                      <span className="flex shrink-0 items-center justify-center rounded-lg p-2.5 bg-primary/10 text-primary">
                        <Icon className="size-5" aria-hidden="true" />
                      </span>
                      <div className="min-w-0">
                        <p className="font-medium text-foreground/90 [overflow-wrap:anywhere]">{integration.name}</p>
                        <p className="text-mini font-medium text-muted-foreground uppercase tracking-wider mt-0.5">{integration.type}</p>
                      </div>
                    </div>

                    <div className="flex flex-wrap items-center justify-end gap-2">
                      <Switch
                        checked={integration.enabled}
                        aria-label={t("notifications.toggleEnabled", { action: integration.enabled ? t("common.disable") : t("common.enable"), name: integration.name })}
                        aria-describedby={isOnlyEnabled ? lastChannelHintId : undefined}
                        disabled={busy || !owner.active || owner.role !== "admin"}
                        onCheckedChange={() => void handleToggle(integration)}
                      />
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={busy || !owner.active || owner.role !== "admin"}
                        onClick={() => void handleTest(integration)}
                      >
                        {isTesting && <Loader2 className="mr-1 size-4 animate-spin" aria-hidden="true" />}
                        {t("notifications.testSend")}
                      </Button>
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={busy || !owner.active || owner.role !== "admin"}
                        onClick={() => onOpenEdit(integration)}
                      >
                        <Wrench className="mr-1 size-4" aria-hidden="true" />
                        {t("common.edit")}
                      </Button>
                      <Button
                        variant="outline"
                        size="icon"
                        className="text-destructive hover:bg-destructive/10 hover:text-destructive"
                        aria-label={t("notifications.deleteIntegrationAriaLabel", { name: integration.name })}
                        disabled={busy || !owner.active || owner.role !== "admin"}
                        onClick={() => void handleDelete(integration)}
                      >
                        <Trash2 className="size-4" aria-hidden="true" />
                      </Button>
                    </div>
                  </div>

                  {isOnlyEnabled ? (
                    <p id={lastChannelHintId} className="mt-2 text-xs leading-relaxed text-[hsl(var(--warning-text))] sm:text-right">
                      {t("notifications.lastChannelHint")}
                    </p>
                  ) : null}

                  <div className="mt-3 space-y-1 text-xs text-muted-foreground">
                    <p className="text-foreground">{t("notifications.failThresholdLabel", { count: integration.failThreshold })}</p>
                    <ChannelDeliveries integration={integration} deliveries={deliveries} />
                    <p className="break-all">{t("notifications.endpointLabel", { endpoint: integration.endpoint })}</p>
                    <p>{t("notifications.cooldownLabel", { minutes: integration.cooldownMinutes })}</p>
                  </div>
                </div>
              );
            })
          ) : (
            <EmptyState title={t("notifications.noIntegrations")} description={t("notifications.noIntegrationsDesc")} />
          )}
        </CardContent>
      </Card>
      {dialog}
    </>
  );
}
