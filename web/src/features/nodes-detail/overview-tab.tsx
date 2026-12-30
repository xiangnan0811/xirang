import { Archive, Bell, ListChecks } from "lucide-react";
import { useTranslation } from "react-i18next";
import { InventoryRetryAlert } from "@/components/ui/inventory-retry-alert";
import { StatCardsSection } from "@/components/ui/stat-cards-section";
import type { OverviewTabProps } from "./types";

export default function OverviewTab({
  node,
  summary,
  summaryError,
  summaryLoading,
  onRetrySummary,
  onOpenTasks,
  onOpenAlerts,
}: OverviewTabProps) {
  const { t } = useTranslation();
  const ready = !summaryError && !summaryLoading && summary != null;
  const openAlerts = summary?.openAlerts ?? 0;
  const runningTasks = summary?.runningTasks ?? 0;
  const lastBackup = node?.lastBackupAt && node.lastBackupAt !== "-" ? node.lastBackupAt : null;

  return (
    <div className="flex flex-col gap-4" data-testid="overview-tab">
      {summaryLoading ? (
        <p className="text-sm text-muted-foreground">{t("nodes.nodeDetail.loading")}</p>
      ) : null}
      {summaryError ? (
        <InventoryRetryAlert error={t("nodes.nodeDetail.summaryFailed")} onRetry={onRetrySummary} />
      ) : null}
      <StatCardsSection
        className="xl:grid-cols-3"
        items={[
          {
            id: "last-backup",
            title: t("nodes.nodeDetail.lastBackupTitle"),
            value: node ? lastBackup ?? t("nodes.nodeDetail.lastBackupNone") : "—",
            valueClassName: "text-base leading-snug [overflow-wrap:anywhere]",
            description: node
              ? t(lastBackup ? "nodes.nodeDetail.lastBackupHint" : "nodes.nodeDetail.lastBackupNoneHint")
              : undefined,
            icon: <Archive className="size-4" aria-hidden />,
            onClick: () => onOpenTasks("all"),
          },
          {
            id: "open-alerts",
            title: t("nodes.nodeDetail.openAlertsTitle"),
            value: ready ? openAlerts : "—",
            description: ready
              ? (openAlerts === 0 ? t("nodes.nodeDetail.openAlertsEmpty") : t("nodes.nodeDetail.openAlertsHint"))
              : undefined,
            tone: !ready ? "info" : openAlerts > 0 ? "warning" : "success",
            icon: <Bell className="size-4" aria-hidden />,
            onClick: () => onOpenAlerts("open"),
          },
          {
            id: "running-tasks",
            title: t("nodes.nodeDetail.runningTasksTitle"),
            value: ready ? runningTasks : "—",
            description: ready
              ? (runningTasks === 0 ? t("nodes.nodeDetail.runningTasksEmpty") : t("nodes.nodeDetail.runningTasksHint"))
              : undefined,
            tone: !ready ? "info" : runningTasks > 0 ? "primary" : "info",
            icon: <ListChecks className="size-4" aria-hidden />,
            onClick: () => onOpenTasks("running"),
          },
        ]}
      />
    </div>
  );
}
