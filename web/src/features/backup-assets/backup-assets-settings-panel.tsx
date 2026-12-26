import { useState } from "react";
import { ChevronRight } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/confirm-dialog";
import type { BackupGaReadiness } from "@/lib/api/backup-ga-api";
import { formatTime } from "@/lib/date-utils";

import { BackupAssetsOutcomeMessage } from "./backup-assets-status-panel";
import { BACKUP_ASSETS_SETTINGS_ID } from "./backup-assets-status-model";
import { ServiceSettingSwitch } from "./service-setting-switch";
import type { BackupAssetsStatus } from "./use-backup-assets-status";
import { useHashFocus } from "./use-hash-focus";

/** The service switch and its diagnostics. Neither is needed while everything works. */
export function BackupAssetsSettingsPanel({ status }: { status: BackupAssetsStatus }) {
  const { t } = useTranslation();
  const [confirming, setConfirming] = useState(false);
  const { value, pending, run } = status;
  const headingRef = useHashFocus<HTMLHeadingElement>(BACKUP_ASSETS_SETTINGS_ID, value !== null || status.failed);

  const allowed = value !== null && value.actions.includes(value.requested ? "disable" : "enable");

  return (
    <section id={BACKUP_ASSETS_SETTINGS_ID} aria-labelledby={`${BACKUP_ASSETS_SETTINGS_ID}-title`} className="scroll-mt-20">
      <Card>
        <CardHeader>
          <CardTitle
            id={`${BACKUP_ASSETS_SETTINGS_ID}-title`}
            as="h3"
            ref={headingRef}
            tabIndex={-1}
            className="focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            {t("backupAssets.service.settings.title")}
          </CardTitle>
          <CardDescription>{t("backupAssets.service.settings.description")}</CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          {value ? (
            <>
              <ServiceSettingSwitch
                label={t("backupAssets.service.settings.switchLabel")}
                hint={(
                  <>
                    {t(`backupAssets.service.settings.source.${value.source}`)}
                    {allowed ? null : ` ${t("backupAssets.service.settings.locked")}`}
                  </>
                )}
                checked={value.requested}
                disabled={!allowed || pending !== null}
                onCheckedChange={(checked) => {
                  if (checked) run("enable");
                  else setConfirming(true);
                }}
              />
              {status.outcome?.operation !== "recheck" ? <BackupAssetsOutcomeMessage status={status} /> : null}
              <TechnicalDetails value={value} />
            </>
          ) : (
            <p className="text-sm text-muted-foreground">
              {t(status.failed ? "backupAssets.service.loadFailed" : "backupAssets.service.loading")}
            </p>
          )}
        </CardContent>
      </Card>

      <AlertDialog open={confirming} onOpenChange={setConfirming}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("backupAssets.service.settings.disableTitle")}</AlertDialogTitle>
            <AlertDialogDescription>{t("backupAssets.service.settings.disableBody")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction onClick={() => { setConfirming(false); run("disable"); }}>
              {t("backupAssets.service.settings.disable")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </section>
  );
}

function TechnicalDetails({ value }: { value: BackupGaReadiness }) {
  const { t } = useTranslation();
  const check = (ok: boolean) => t(ok ? "backupAssets.service.details.ok" : "backupAssets.service.details.notReady");
  const facts: [key: string, text: string][] = [
    ["lastChecked", value.lastCheckedAt ? formatTime(value.lastCheckedAt) : t("backupAssets.service.details.never")],
    ["inventory", check(value.inventoryComplete)],
    ["exportRoot", check(value.exportRootValid)],
    ["keys", check(value.keyDomainsReady)],
    ["counts", t("backupAssets.service.details.countSummary", {
      candidates: value.counts.candidates,
      conflicts: value.counts.conflicts,
      unsupported: value.counts.unsupported,
      gaps: value.counts.capabilityGaps,
    })],
    ["digest", value.inventoryDigest ? value.inventoryDigest.slice(0, 12) : "—"],
  ];
  return (
    <details className="group/details">
      <summary className="touch-target inline-flex min-h-11 cursor-pointer list-none items-center gap-1 rounded-sm text-sm text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring lg:min-h-8 [&::-webkit-details-marker]:hidden">
        <ChevronRight className="size-3.5 shrink-0 group-open/details:rotate-90 !transition-none" aria-hidden />
        {t("backupAssets.service.details.title")}
      </summary>
      <dl className="mt-2 grid grid-cols-1 gap-x-4 gap-y-2 text-sm sm:grid-cols-2">
        {facts.map(([key, text]) => (
          <div key={key}>
            <dt className="text-muted-foreground">{t(`backupAssets.service.details.${key}`)}</dt>
            <dd className={key === "digest" ? "break-all font-mono text-xs leading-5" : "tabular-nums"}>{text}</dd>
          </div>
        ))}
      </dl>
      {value.conflicts.length > 0 ? (
        <ul className="mt-3 space-y-1 text-sm" aria-label={t("backupAssets.service.details.findings")}>
          {value.conflicts.map((conflict, index) => (
            <li key={`${conflict.kind}-${index}`}>
              {t(`backupAssets.service.details.finding.${conflict.kind}`)}
              {conflict.taskIds.length > 0 ? (
                <span className="text-muted-foreground tabular-nums">{` · ${conflict.taskIds.map((id) => `#${id}`).join(" ")}`}</span>
              ) : null}
            </li>
          ))}
        </ul>
      ) : null}
    </details>
  );
}
