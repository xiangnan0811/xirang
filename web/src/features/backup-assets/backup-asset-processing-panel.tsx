import { useEffect, useState } from "react";
import { Archive, Download, Eye, Loader2, RefreshCw, Sparkles, Square } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { cn } from "@/lib/utils";
import type { BackupAsset, BackupProcessingProductState } from "@/types/domain";

import {
  isServerConfirmedRaster,
  isThumbnailScan,
  selectProcessingRepresentation,
} from "./backup-assets-processing-state";
import { useBackupAssetProcessing } from "./use-backup-asset-processing";

export type ProcessingPreviewSource = "derived" | "native";

/**
 * The browser can finish showing the original before the server has recorded that delivery, so the
 * state is read again a few times per delivered image. Only reads: nothing is requested here.
 */
const CONFIRM_DELAYS_MS = [300, 700, 1_500, 3_000, 6_000];

export interface BackupAssetProcessingPanelProps {
  token: string | null;
  asset: BackupAsset;
  canNativePreview: boolean;
  canDownload: boolean;
  /** Names the open ticket whose original PNG has loaded, for a file with no recorded type. */
  deliveredPngKey?: string | null;
  onOpenPreview: (source: ProcessingPreviewSource, confirmedRaster?: true) => void;
  onPrepareDownload: () => void;
  onBrowseArchive?: () => void;
}

export function BackupAssetProcessingPanel({
  token,
  asset,
  canNativePreview,
  canDownload,
  deliveredPngKey = null,
  onOpenPreview,
  onPrepareDownload,
  onBrowseArchive,
}: BackupAssetProcessingPanelProps) {
  const { t } = useTranslation();
  const { state, request, cancel, refresh } = useBackupAssetProcessing({
    token,
    ref: asset.ref,
    canContinue: canNativePreview,
  });
  const confirmedRaster = isServerConfirmedRaster(asset, state.products);
  const representation = confirmedRaster ? "thumbnail" : selectProcessingRepresentation(asset);
  const [confirmation, setConfirmation] = useState({ key: deliveredPngKey, reads: 0 });
  const reads = confirmation.key === deliveredPngKey ? confirmation.reads : 0;
  const awaitingConfirmation = deliveredPngKey !== null && !confirmedRaster;
  const readAgain = awaitingConfirmation && reads < CONFIRM_DELAYS_MS.length;
  useEffect(() => {
    if (!readAgain || state.status !== "ready") return undefined;
    const timer = setTimeout(() => {
      setConfirmation({ key: deliveredPngKey, reads: reads + 1 });
      void refresh();
    }, CONFIRM_DELAYS_MS[reads]);
    return () => clearTimeout(timer);
  }, [deliveredPngKey, readAgain, reads, refresh, state.status]);
  const current = state.active?.representation === representation
    ? state.active
    : state.products.find((product) => product.representation === representation) ?? null;

  const typeless = asset.mimeType === "";
  const actionClass = typeless ? "min-h-11 min-w-11" : undefined;

  if (state.status === "error") {
    return (
      <div className="border-t border-border p-2">
        <InlineAlert tone="critical" className="rounded-md py-2">
          {t(state.cancel === "unknown"
            ? "backupAssets.processing.cancelUnknown"
            : "backupAssets.processing.error")}
        </InlineAlert>
        {typeless ? (
          <div className="mt-2 flex justify-end">
            <Button type="button" className={actionClass} variant="outline" size="sm" onClick={() => void refresh()}>
              <RefreshCw className="size-4" aria-hidden />
              {t("backupAssets.processing.actions.recheck")}
            </Button>
          </div>
        ) : null}
      </div>
    );
  }

  const loading = state.status === "loading";
  const queued = current?.state === "queued";
  const scanning = queued && isThumbnailScan(current);
  const continuing = state.continuing;
  const canceling = state.cancel === "pending";
  const cancelFailed = state.cancel === "failed";
  const blocked = typeless && current?.scanStatus === "finding";
  const confirming = awaitingConfirmation && (readAgain || loading);
  const typeUnconfirmed = typeless && !confirmedRaster && (current === null || current.state === "unsupported");
  let status: ProcessingPanelStatus = current?.state ?? (loading ? "loading" : "unavailable");
  if (blocked) status = "blocked";
  else if (continuing) status = "queued";
  else if (confirming) status = "confirming";
  else if (awaitingConfirmation) status = "unconfirmed";
  let progressKey: string | null = null;
  if (canceling) progressKey = "canceling";
  else if (cancelFailed) progressKey = "cancelFailed";
  else if (scanning) progressKey = "scanning";
  else if (continuing) progressKey = "continuing";
  else if (queued && confirmedRaster) progressKey = "generating";
  else if (confirming) progressKey = "confirming";
  else if (awaitingConfirmation) progressKey = "unconfirmed";
  const ready = current?.state === "derived" || current?.state === "partial";
  const canGenerate = current?.state === "native" && !continuing;
  const canRecheck = awaitingConfirmation && !confirming;
  const retryable = current?.state === "failed" && current.retryable;
  const nativeAllowed = Boolean(
    current?.fallbackActions.includes("native_preview") && canNativePreview
  );
  const downloadAllowed = Boolean(current?.fallbackActions.includes("download") && canDownload);
  const openPreview = (source: ProcessingPreviewSource) => {
    if (confirmedRaster) onOpenPreview(source, true);
    else onOpenPreview(source);
  };

  return (
    <section
      aria-label={t("backupAssets.processing.title")}
      className="shrink-0 border-t border-border bg-card/40 px-2 py-2"
    >
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <Sparkles className="size-4 shrink-0 text-primary" aria-hidden />
        <div className="min-w-0 flex-1">
          <p className="truncate text-xs font-medium">{t("backupAssets.processing.title")}</p>
          <p className="truncate text-[11px] text-muted-foreground">
            {t(`backupAssets.processing.representation.${typeUnconfirmed ? "unconfirmed" : representation}`)}
          </p>
        </div>
        <Badge tone={processingTone(status)}>
          {confirming || (loading && current === null) ? (
            <Loader2 className="size-3 animate-spin" aria-hidden />
          ) : null}
          {t(`backupAssets.processing.state.${status}`)}
        </Badge>
      </div>

      <div className="mt-2 flex min-h-6 flex-wrap items-center gap-1.5" aria-live="polite">
        <span className="sr-only">{t(`backupAssets.processing.state.${status}`)}</span>
        {current?.coverage ? (
          <Badge tone={current.coverage === "complete" ? "success" : "warning"}>
            {t(`backupAssets.processing.coverage.${current.coverage}`)}
          </Badge>
        ) : null}
        {current?.freshness ? (
          <Badge tone={current.freshness === "current" ? "neutral" : "warning"}>
            {t(`backupAssets.processing.freshness.${current.freshness}`)}
          </Badge>
        ) : null}
        {current?.scanStatus ? (
          <Badge tone={current.scanStatus === "finding" ? "destructive" : "neutral"}>
            {t(`backupAssets.processing.scan.${current.scanStatus}`)}
          </Badge>
        ) : null}
        {current?.sensitivityStatus ? (
          <Badge tone={current.sensitivityStatus === "secret" ? "destructive" : "neutral"}>
            {t(`backupAssets.processing.sensitivity.${current.sensitivityStatus}`)}
          </Badge>
        ) : null}
        {blocked ? (
          <InlineAlert tone="critical" live={false} className="w-full py-2">
            {t("backupAssets.processing.progress.blocked")}
          </InlineAlert>
        ) : null}
        {progressKey ? (
          <p className={cn(
            "w-full text-xs",
            cancelFailed ? "text-[hsl(var(--warning-text))]" : "text-muted-foreground"
          )}>
            {t(`backupAssets.processing.progress.${progressKey}`)}
          </p>
        ) : null}
      </div>

      <div className={cn("mt-2 flex flex-wrap items-center justify-end gap-1.5", typeless ? "min-h-11" : "min-h-8")}>
        {canGenerate ? (
          <Button
            type="button"
            className={actionClass}
            variant="outline"
            size="sm"
            disabled={loading}
            onClick={() => void request(representation)}
          >
            <Sparkles className="size-4" aria-hidden />
            {t(confirmedRaster && current.scanStatus !== "no_finding"
              ? "backupAssets.processing.actions.scanAndGenerate"
              : "backupAssets.processing.actions.generate")}
          </Button>
        ) : null}
        {canRecheck ? (
          <Button type="button" className={actionClass} variant="outline" size="sm" onClick={() => void refresh()}>
            <RefreshCw className="size-4" aria-hidden />
            {t("backupAssets.processing.actions.recheck")}
          </Button>
        ) : null}
        {ready ? (
          <Button type="button" className={actionClass} variant="outline" size="sm" onClick={() => openPreview("derived")}>
            <Sparkles className="size-4" aria-hidden />
            {t("backupAssets.processing.actions.open")}
          </Button>
        ) : null}
        {ready && representation === "archive_index" && onBrowseArchive ? (
          <Button type="button" className={actionClass} variant="outline" size="sm" onClick={onBrowseArchive}>
            <Archive className="size-4" aria-hidden />
            {t("backupAssets.processing.actions.browseArchive")}
          </Button>
        ) : null}
        {queued || continuing || canceling ? (
          <Button
            type="button"
            className={actionClass}
            variant="outline"
            size="sm"
            loading={canceling}
            onClick={() => void cancel()}
          >
            {canceling ? null : <Square className="size-3.5" aria-hidden />}
            {t("backupAssets.processing.actions.cancel")}
          </Button>
        ) : null}
        {retryable ? (
          <Button
            type="button"
            className={actionClass}
            variant="outline"
            size="sm"
            disabled={loading}
            onClick={() => void request(representation)}
          >
            <Sparkles className="size-4" aria-hidden />
            {t("backupAssets.processing.actions.retry")}
          </Button>
        ) : null}
        {nativeAllowed ? (
          <Button type="button" className={actionClass} variant="ghost" size="sm" onClick={() => openPreview("native")}>
            <Eye className="size-4" aria-hidden />
            {t("backupAssets.processing.actions.native")}
          </Button>
        ) : null}
        {downloadAllowed ? (
          <Button type="button" className={actionClass} variant="ghost" size="sm" onClick={onPrepareDownload}>
            <Download className="size-4" aria-hidden />
            {t("backupAssets.processing.actions.download")}
          </Button>
        ) : null}
      </div>
    </section>
  );
}

type ProcessingPanelStatus =
  | BackupProcessingProductState
  | "loading"
  | "unavailable"
  | "confirming"
  | "unconfirmed"
  | "blocked";

function processingTone(state: ProcessingPanelStatus) {
  switch (state) {
    case "derived":
      return "success" as const;
    case "blocked":
      return "destructive" as const;
    case "partial":
    case "failed":
    case "unconfirmed":
      return "warning" as const;
    case "queued":
    case "native":
    case "loading":
    case "confirming":
      return "info" as const;
    default:
      return "neutral" as const;
  }
}
