import { useContext, useId } from "react";
import { Loader2, Power, RefreshCw } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DataSurface, DataSurfaceContent } from "@/components/ui/data-surface";
import { InlineAlert } from "@/components/ui/inline-alert";
import { AuthContext } from "@/context/auth-context.shared";
import type { BackupGaCapability, BackupGaReadiness } from "@/lib/api/backup-ga-api";
import { formatTime } from "@/lib/date-utils";
import { cn } from "@/lib/utils";

import { BackupAssetsIssueList } from "./backup-assets-issue-list";
import {
  BACKUP_ASSETS_STATE_TONE,
  BACKUP_ASSETS_STATUS_HREF,
  BACKUP_ASSETS_STATUS_ID,
  groupBackupAssetsCapabilities,
  type BackupAssetsCapabilityGroups,
} from "./backup-assets-status-model";
import type { BackupAssetsStatus } from "./use-backup-assets-status";
import { useHashFocus } from "./use-hash-focus";

const ACTION_CLASS = "touch-target min-h-11 lg:min-h-8";

/** Enable while switched off, otherwise check again; only what the server currently allows. */
function BackupAssetsStatusActions({
  status,
  align = "end",
}: {
  status: BackupAssetsStatus;
  align?: "start" | "end";
}) {
  const { t } = useTranslation();
  const effectsId = useId();
  const { value, pending, run } = status;
  if (!value) return null;
  const canEnable = value.state === "disabled" && value.actions.includes("enable");
  const canRecheck = value.actions.includes("retry");
  return (
    <>
      {canEnable ? (
        <Button type="button" size="sm" className={ACTION_CLASS} disabled={pending !== null} onClick={() => run("enable")}>
          {pending === "enable"
            ? <Loader2 className="size-3.5 animate-spin" aria-hidden />
            : <Power className="size-3.5" aria-hidden />}
          {t(pending === "enable" ? "backupAssets.service.enabling" : "backupAssets.service.enable")}
        </Button>
      ) : null}
      {canRecheck ? (
        <div
          className={cn(
            "inline-flex max-w-sm flex-col items-start gap-1",
            align === "end" && "sm:items-end sm:text-right",
          )}
        >
          <Button
            type="button"
            size="sm"
            variant={value.state === "running" ? "ghost" : "outline"}
            className={ACTION_CLASS}
            aria-describedby={effectsId}
            disabled={pending !== null || status.failed}
            onClick={() => run("recheck")}
          >
            {pending === "recheck"
              ? <Loader2 className="size-3.5 animate-spin" aria-hidden />
              : <RefreshCw className="size-3.5" aria-hidden />}
            {t(pending === "recheck" ? "backupAssets.service.rechecking" : "backupAssets.service.recheck")}
          </Button>
          <span id={effectsId} className="text-xs leading-4 text-muted-foreground">
            {t("backupAssets.service.recheckEffects")}
          </span>
        </div>
      ) : null}
    </>
  );
}

export function BackupAssetsOutcomeMessage({ status }: { status: BackupAssetsStatus }) {
  const { t } = useTranslation();
  const { outcome } = status;
  if (!outcome) return null;
  const text = t(`backupAssets.service.outcome.${outcome.operation === "recheck" ? "recheck" : "setting"}.${outcome.result}`);
  return outcome.result === "done"
    ? <p role="status" className="text-sm text-[hsl(var(--success-text))]">{text}</p>
    : <InlineAlert tone={outcome.result === "unconfirmed" ? "warning" : "critical"}>{text}</InlineAlert>;
}

interface CapabilityRow {
  key: keyof BackupAssetsCapabilityGroups;
  names: BackupGaCapability[];
}

/** The breakdown worth showing: nothing while the service is off, and what works only next to what does not. */
function capabilityRows(value: BackupGaReadiness): CapabilityRow[] {
  if (value.state === "disabled") return [];
  const { available, unavailable, turnedOff } = groupBackupAssetsCapabilities(value);
  const rows: CapabilityRow[] = [
    { key: "available", names: unavailable.length > 0 ? available : [] },
    { key: "unavailable", names: unavailable },
    { key: "turnedOff", names: turnedOff },
  ];
  return rows.filter((row) => row.names.length > 0);
}

function CapabilitySummary({ rows }: { rows: CapabilityRow[] }) {
  const { t } = useTranslation();
  if (rows.length === 0) return null;
  return (
    <dl className="grid gap-4 text-sm sm:grid-cols-2">
      {rows.map(({ key, names }) => (
        <div key={key}>
          <dt className="text-muted-foreground">{t(`backupAssets.service.${key}`)}</dt>
          <dd className="mt-0.5 text-foreground">
            {names.map((name) => t(`backupAssets.service.capability.${name}`)).join(t("backupAssets.service.listSeparator"))}
          </dd>
          {key === "turnedOff" ? (
            <dd className="mt-0.5 text-xs text-muted-foreground">{t("backupAssets.service.turnedOffHint")}</dd>
          ) : null}
        </div>
      ))}
    </dl>
  );
}

/** Actual state of the backup file service, on the overview itself so a problem is never behind a disclosure. */
export function BackupAssetsStatusPanel({ status }: { status: BackupAssetsStatus }) {
  const { t } = useTranslation();
  const auth = useContext(AuthContext);
  const { value, failed, loading, refresh } = status;
  const headingRef = useHashFocus<HTMLSpanElement>(BACKUP_ASSETS_STATUS_ID, value !== null || failed);

  const titleId = `${BACKUP_ASSETS_STATUS_ID}-title`;
  const description = value === null
    ? loading && !failed ? t("backupAssets.service.loading") : null
    : t(`backupAssets.service.summary.${value.state}`);
  const capabilities = value === null ? [] : capabilityRows(value);
  const showBody = failed || status.outcome !== null || capabilities.length > 0 || (value !== null && value.issues.length > 0);
  const isCompactRunning = value !== null && value.state === "running" && !showBody && !value.retrying;

  return (
    <div
      id={BACKUP_ASSETS_STATUS_ID}
      data-state={value?.state ?? "unknown"}
      data-compact={isCompactRunning ? "true" : undefined}
      className="scroll-mt-20"
    >
      <DataSurface aria-labelledby={titleId}>
        <div
          className={cn(
            isCompactRunning
              ? "flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-2.5"
              : "flex flex-col gap-3 border-b border-border bg-secondary/30 px-4 py-3 md:flex-row md:items-center md:justify-between",
            !isCompactRunning && !showBody && "border-b-0",
          )}
        >
          <div
            className={cn(
              "min-w-0",
              isCompactRunning && "flex flex-wrap items-center gap-x-2.5 gap-y-1 text-sm",
            )}
          >
            <h2
              className={cn(
                "text-sm font-semibold text-foreground",
                !isCompactRunning && "leading-tight",
              )}
            >
              <span
                id={titleId}
                ref={headingRef}
                tabIndex={-1}
                className="rounded-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                {t("backupAssets.service.title")}
              </span>
            </h2>
            <div
              className={cn(
                "flex flex-wrap items-center gap-y-1 text-muted-foreground",
                isCompactRunning
                  ? "gap-x-2.5 text-xs"
                  : "mt-1 max-w-3xl gap-x-2 pt-1 text-sm leading-6",
              )}
            >
              <span
                role="status"
                className={cn(
                  "flex-wrap items-center gap-x-2 gap-y-1",
                  isCompactRunning ? "inline-flex" : "flex",
                )}
              >
                {value ? (
                  // The state name already says what the badge's own English tone text would.
                  <Badge dot={false} tone={BACKUP_ASSETS_STATE_TONE[value.state]}>
                    <span className="size-[5px] rounded-full bg-current" aria-hidden />
                    {t(`backupAssets.service.state.${value.state}`)}
                  </Badge>
                ) : null}
                {description ? <span>{description}</span> : null}
                {value?.retrying ? <span>{t("backupAssets.service.retrying")}</span> : null}
              </span>
              {/* Outside the live region, so a routine check that changes nothing is not announced. */}
              {value?.lastCheckedAt ? (
                <span className="text-xs tabular-nums">
                  {t("backupAssets.service.lastChecked", { time: formatTime(value.lastCheckedAt) })}
                </span>
              ) : null}
              <span className="text-xs text-muted-foreground">
                {t("backupAssets.service.scopeNote")}
              </span>
            </div>
          </div>
          {value ? (
            <div className="flex shrink-0 flex-wrap items-center gap-2">
              {auth?.role === "admin" && value.state === "running" && value.issues.length === 0 ? (
                <Button size="sm" variant="outline" className={ACTION_CLASS} asChild>
                  <Link to="/app/backups/data?view=repositories">
                    {t("backupAssets.service.openRepositoriesAndRetention")}
                  </Link>
                </Button>
              ) : null}
              <BackupAssetsStatusActions status={status} align="end" />
            </div>
          ) : null}
        </div>
        {showBody ? (
          <DataSurfaceContent className="space-y-4">
            {failed ? (
              <InlineAlert tone="warning">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <span>{t(value ? "backupAssets.service.stale" : "backupAssets.service.loadFailed")}</span>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className={ACTION_CLASS}
                    aria-busy={loading || undefined}
                    aria-disabled={loading || undefined}
                    onClick={() => {
                      if (!loading) refresh();
                    }}
                  >
                    <RefreshCw className={cn("size-3.5", loading && "animate-spin motion-reduce:animate-none")} aria-hidden />
                    {t("common.retry")}
                  </Button>
                </div>
              </InlineAlert>
            ) : null}
            <BackupAssetsOutcomeMessage status={status} />
            <CapabilitySummary rows={capabilities} />
            {value ? <BackupAssetsIssueList issues={value.issues} label={t("backupAssets.service.issues")} /> : null}
          </DataSurfaceContent>
        ) : null}
      </DataSurface>
    </div>
  );
}

/** Explains on the Files page why nothing can be browsed. Silent while browsing works or the state is unknown. */
export function BackupAssetsStatusNotice({ status, className }: { status: BackupAssetsStatus; className?: string }) {
  const { t } = useTranslation();
  const { value } = status;
  if (!value || value.capabilities.browse) return null;
  return (
    <div className={className} data-testid="backup-assets-status-notice" data-state={value.state}>
      <InlineAlert
        tone={value.state === "blocked" ? "critical" : value.state === "partial" ? "warning" : "info"}
        title={`${t("backupAssets.service.title")} · ${t(`backupAssets.service.state.${value.state}`)}`}
      >
        <p>{t(`backupAssets.service.summary.${value.state}`)}</p>
        {value.retrying ? <p>{t("backupAssets.service.retrying")}</p> : null}
        <div className="mt-2 flex flex-wrap items-start gap-2">
          <BackupAssetsStatusActions status={status} align="start" />
          <Button size="sm" variant="outline" className={ACTION_CLASS} asChild>
            <Link to={BACKUP_ASSETS_STATUS_HREF}>{t("backupAssets.service.open")}</Link>
          </Button>
        </div>
      </InlineAlert>
      {status.outcome && status.outcome.result !== "done" ? (
        <div className="mt-2"><BackupAssetsOutcomeMessage status={status} /></div>
      ) : null}
    </div>
  );
}
