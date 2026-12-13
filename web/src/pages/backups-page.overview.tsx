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
import { GaReadinessPanel } from "@/features/backup-assets/ga-readiness-panel";
import { PrivateNetworkContentTransportPanel } from "@/features/backup-assets/private-network-content-transport-panel";
import { recoveryHistoryActiveHref, recoveryHistoryDetailHref } from "@/features/backup-assets/recovery-history-model";
import { useRecoveryActiveSummary } from "@/features/backup-assets/use-recovery-history";
import { BACKUP_FILES_PATH, canAccessBackupData } from "@/lib/backup-navigation";
import { cn } from "@/lib/utils";

/** Deep-link targets owned by the admin settings panels; either one opens the disclosure. */
const SETTINGS_HASHES: Record<string, true> = {
  "#backup-assets-ga": true,
  "#backup-assets-content-transport": true,
};

export function BackupsOverviewPage() {
  const { t } = useTranslation();
  const { token, role, authTransitioning } = useAuth();

  return (
    <Stagger className="flex min-h-0 flex-col space-y-5">
      <h2 className="sr-only">{t("backups.tabs.overview")}</h2>
      <Reveal>
        <OverviewNextSteps token={role === "admin" && !authTransitioning ? token : null} role={role} />
      </Reveal>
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
          <AdminSettingsDisclosure token={token} role={role} />
        </Reveal>
      ) : null}
    </Stagger>
  );
}

/** `token` is passed only for an admin whose session is settled; it reads their in-progress restore count. */
function OverviewNextSteps({ token, role }: { token: string | null; role: AuthRole | null }) {
  const { t } = useTranslation();
  const canBrowse = canAccessBackupData(role);
  const filesHref = useOutletContext<string | null>() ?? BACKUP_FILES_PATH;
  const canRecover = role === "admin";
  const activeRestores = useRecoveryActiveSummary(token, canRecover);
  const description = canRecover
    ? "backups.overview.nextAdmin"
    : canBrowse
      ? "backups.overview.nextOperator"
      : "backups.overview.nextViewer";

  return (
    <DataSurface aria-labelledby="backups-overview-next-title">
      <DataSurfaceHeader
        className="border-b-0 md:flex-col md:items-start xl:flex-row xl:items-center xl:[&>div:last-child]:shrink"
        title={<span id="backups-overview-next-title">{t("backups.overview.nextTitle")}</span>}
        description={<span className="block max-w-3xl text-sm leading-6">{t(description)}</span>}
        actions={canBrowse ? (
          <>
            <Button className="touch-target h-auto min-h-11 max-w-full whitespace-normal text-left lg:min-h-9" asChild>
              <Link to={filesHref}>
                <FolderSearch className="size-4 shrink-0" aria-hidden />
                {t("backups.overview.browseFiles")}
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

function AdminSettingsDisclosure({ token, role }: { token: string; role: AuthRole }) {
  const { t } = useTranslation();
  const { hash } = useLocation();
  const targeted = SETTINGS_HASHES[hash] === true;
  const [open, setOpen] = useState(targeted);
  const [lastHash, setLastHash] = useState(hash);
  if (lastHash !== hash) {
    setLastHash(hash);
    if (targeted) setOpen(true);
  }

  return (
    <section aria-labelledby="backups-overview-settings-title">
      <details
        open={open}
        onToggle={(event) => setOpen(event.currentTarget.open)}
        className="group"
      >
        <summary
          className={cn(
            "flex min-h-11 cursor-pointer list-none items-center gap-3 rounded-lg border border-border bg-card px-4 py-3 shadow-sm",
            "hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 [&::-webkit-details-marker]:hidden",
          )}
        >
          <ChevronRight
            className="size-4 shrink-0 text-muted-foreground group-open:rotate-90 !transition-none"
            aria-hidden
          />
          <Settings2 className="size-4 shrink-0 text-muted-foreground" aria-hidden />
          <span className="min-w-0">
            <span id="backups-overview-settings-title" className="block text-sm font-semibold text-foreground">
              {t("backups.overview.settingsTitle")}
            </span>
            <span className="mt-0.5 block text-xs text-muted-foreground">
              {t("backups.overview.settingsDescription")}
            </span>
          </span>
        </summary>
        <div className="mt-5 space-y-5">
          <GaReadinessPanel token={token} role={role} />
          <PrivateNetworkContentTransportPanel token={token} />
        </div>
      </details>
    </section>
  );
}
