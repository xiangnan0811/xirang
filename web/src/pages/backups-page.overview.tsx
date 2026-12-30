import { useState } from "react";
import { ArchiveRestore, ChevronRight, FolderSearch, Loader2, Settings2 } from "lucide-react";
import { Link, useLocation, useOutletContext } from "react-router-dom";
import { useTranslation } from "react-i18next";

import { BackupConfidencePanel } from "@/components/backup-confidence-panel";
import { BackupHealthPanel } from "@/components/backup-health-panel";
import { StorageGuideCard } from "@/components/storage-guide-card";
import { StorageUsagePanel } from "@/components/storage-usage-panel";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DataSurface, DataSurfaceHeader } from "@/components/ui/data-surface";
import { Reveal, Stagger } from "@/components/ui/reveal";
import { useAuth } from "@/context/auth-context.hooks";
import type { AuthRole } from "@/context/auth-context.shared";
import { BackupAssetsSettingsPanel } from "@/features/backup-assets/backup-assets-settings-panel";
import { BackupAssetsStatusPanel } from "@/features/backup-assets/backup-assets-status-panel";
import { PrivateNetworkContentTransportPanel } from "@/features/backup-assets/private-network-content-transport-panel";
import { recoveryHistoryActiveHref, recoveryHistoryDetailHref } from "@/features/backup-assets/recovery-history-model";
import { useBackupAssetsStatus, type BackupAssetsStatus } from "@/features/backup-assets/use-backup-assets-status";
import { useRecoveryActiveSummary } from "@/features/backup-assets/use-recovery-history";
import { BACKUP_FILES_PATH, canAccessBackupData } from "@/lib/backup-navigation";
import { cn } from "@/lib/utils";

/** Deep-link targets owned by the admin settings panels; either one opens the disclosure. */
const SETTINGS_HASHES: Record<string, true> = {
  "#backup-assets-settings": true,
  "#backup-assets-content-transport": true,
};

export function BackupsOverviewPage() {
  const { t } = useTranslation();
  const { token, role, authTransitioning } = useAuth();
  const adminToken = role === "admin" && !authTransitioning ? token : null;
  // One read serves both the visible status and the advanced settings.
  const assetsStatus = useBackupAssetsStatus(adminToken);

  return (
    <Stagger className="flex min-h-0 flex-col space-y-5">
      <h2 className="sr-only">{t("backups.tabs.overview")}</h2>
      <Reveal>
        <OverviewNextSteps token={adminToken} role={role} recovery={assetsStatus.value?.capabilities.recovery ?? null} />
      </Reveal>
      {role === "admin" && token ? (
        <Reveal>
          <BackupAssetsStatusPanel status={assetsStatus} />
        </Reveal>
      ) : null}
      <Reveal>
        <BackupConfidencePanel />
      </Reveal>
      <Reveal>
        <BackupHealthPanel />
      </Reveal>
      <Reveal>
        <section className="grid shrink-0 grid-cols-1 items-start gap-5 xl:grid-cols-3">
          <div className="xl:col-span-2">
            <StorageUsagePanel />
          </div>
          <div className="xl:col-span-1">
            <StorageGuideCard />
          </div>
        </section>
      </Reveal>
      {role === "admin" && token ? (
        <Reveal>
          <AdminSettingsDisclosure token={token} status={assetsStatus} />
        </Reveal>
      ) : null}
    </Stagger>
  );
}

/**
 * `token` is passed only for an admin whose session is settled; it reads their in-progress restore count.
 * `recovery` is whether restores work now, null until known. Only then is that count requested: the server refuses
 * it otherwise. The Recovery entry stays either way.
 */
function OverviewNextSteps({ token, role, recovery }: {
  token: string | null;
  role: AuthRole | null;
  recovery: boolean | null;
}) {
  const { t } = useTranslation();
  const canBrowse = canAccessBackupData(role);
  const filesHref = useOutletContext<string | null>() ?? BACKUP_FILES_PATH;
  const canRecover = role === "admin";
  const activeRestores = useRecoveryActiveSummary(token, canRecover && recovery === true);
  const description = canRecover
    ? recovery === false ? "backups.overview.nextAdminNoRecovery" : "backups.overview.nextAdmin"
    : canBrowse
      ? "backups.overview.nextOperator"
      : "backups.overview.nextViewer";

  return (
    <DataSurface aria-labelledby="backups-overview-next-title">
      <DataSurfaceHeader
        className="border-b-0 md:flex-col md:items-start xl:flex-row xl:items-center xl:[&>div:last-child]:shrink"
        title={<span id="backups-overview-next-title">{t("backups.overview.nextTitle")}</span>}
        description={<span className="block max-w-2xl text-sm leading-6">{t(description)}</span>}
        actions={canBrowse ? (
          <>
            <Button className="touch-target h-auto min-h-11 max-w-full whitespace-normal text-left lg:min-h-9" asChild>
              <Link to={filesHref}>
                <FolderSearch className="size-4 shrink-0" aria-hidden />
                <span className="min-w-0 [overflow-wrap:anywhere]">{t("backups.overview.browseFiles")}</span>
              </Link>
            </Button>
            {canRecover ? (
              <Button variant="outline" className="touch-target h-auto min-h-11 max-w-full whitespace-normal text-left lg:min-h-9" asChild>
                <Link to="/app/backups/recovery">
                  <ArchiveRestore className="size-4 shrink-0" aria-hidden />
                  {t("backups.overview.openRecovery")}
                </Link>
              </Button>
            ) : null}
            {/* activeRestores is null while unknown or unreadable; never coalesce unknown to zero. */}
            {canRecover && activeRestores !== null && activeRestores.count > 0 ? (
              <Button variant="ghost" className="touch-target h-auto min-h-11 max-w-full whitespace-normal text-left lg:min-h-9" asChild>
                <Link
                  to={activeRestores.only !== null
                    ? recoveryHistoryDetailHref(activeRestores.only)
                    : recoveryHistoryActiveHref}
                >
                  <Loader2 className="size-4 shrink-0 animate-spin motion-reduce:animate-none" aria-hidden />
                  <Badge tone="info" dot={false}>
                    {t("recoveryHistory.overviewActive", { count: activeRestores.count })}
                  </Badge>
                </Link>
              </Button>
            ) : null}
          </>
        ) : null}
      />
    </DataSurface>
  );
}

function AdminSettingsDisclosure({ token, status }: { token: string; status: BackupAssetsStatus }) {
  const { t } = useTranslation();
  const { hash, key: locationKey } = useLocation();
  const targeted = SETTINGS_HASHES[hash] === true;
  const [open, setOpen] = useState(targeted);
  // Following the same link again must reopen a disclosure that was closed in between.
  const [lastLocation, setLastLocation] = useState(locationKey);
  if (lastLocation !== locationKey) {
    setLastLocation(locationKey);
    if (targeted) setOpen(true);
  }

  return (
    <section aria-labelledby="backups-overview-settings-title">
      <details
        open={open}
        onToggle={(event) => setOpen(event.currentTarget.open)}
        className="group/settings"
      >
        <summary
          className={cn(
            "flex min-h-11 cursor-pointer list-none items-center gap-3 rounded-lg border border-border bg-card px-4 py-3 shadow-sm",
            "hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 [&::-webkit-details-marker]:hidden",
          )}
        >
          <ChevronRight
            className="size-4 shrink-0 text-muted-foreground group-open/settings:rotate-90 !transition-none"
            aria-hidden
          />
          <Settings2 className="size-4 shrink-0 text-muted-foreground" aria-hidden />
          <div className="min-w-0">
            <h2 id="backups-overview-settings-title" className="text-sm font-semibold text-foreground">
              {t("backups.overview.settingsTitle")}
            </h2>
            <p className="mt-0.5 text-xs text-muted-foreground">
              {t("backups.overview.settingsDescription")}
            </p>
          </div>
        </summary>
        <div className="mt-5 space-y-5">
          <BackupAssetsSettingsPanel status={status} />
          <PrivateNetworkContentTransportPanel token={token} />
        </div>
      </details>
    </section>
  );
}
