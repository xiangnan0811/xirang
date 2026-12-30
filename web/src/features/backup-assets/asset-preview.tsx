import { lazy, Suspense, useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { ChevronDown, Download, RefreshCw, Sparkles } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogCloseButton,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { LoadingState } from "@/components/ui/loading-state";
import { useAuth } from "@/context/auth-context.hooks";
import type { AuthContextValue } from "@/context/auth-context.shared";
import { cn } from "@/lib/utils";
import type { AssetRef, BackupAsset, BackupContentTicket } from "@/types/domain";

import { presentBackupAssetsCode } from "./backup-assets-presenters";
import type { BackupArchiveReceipt } from "./use-backup-archive";
import { selectProcessingRepresentation } from "./backup-assets-processing-state";
import type { ProcessingPreviewSource } from "./backup-asset-processing-panel";
import type { BackupAssetsValueResource } from "./use-backup-assets-state";
import { ContentTransportGuidance } from "./content-transport-guidance";

const RENEW_BEFORE_MS = 30_000;
const MEDIA_DESCRIPTION_ID = "backup-assets-preview-media-description";
const LazyBackupAssetProcessingPanel = lazy(() =>
  import("./backup-asset-processing-panel").then((module) => ({
    default: module.BackupAssetProcessingPanel,
  }))
);
const LazyArchiveMemberPanel = lazy(() =>
  import("./archive-member-panel").then((module) => ({
    default: module.ArchiveMemberPanel,
  }))
);

function archiveFocusFallback(trigger: HTMLElement | null): HTMLElement | null {
  const panel = trigger?.closest<HTMLElement>('[role="tabpanel"]');
  const inspector = panel?.parentElement;
  const inspectorHeading = inspector?.querySelector<HTMLElement>('h2[tabindex="-1"]');
  if (inspectorHeading?.isConnected) return inspectorHeading;
  const activeInspectorTab = inspector?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]');
  return activeInspectorTab?.isConnected ? activeInspectorTab : null;
}

function archiveWorkspaceFocusFallback(trigger: HTMLElement | null): HTMLElement | null {
  const workspace = trigger?.closest<HTMLElement>('[data-testid="backup-assets-workspace"]');
  const results = workspace?.querySelector<HTMLElement>('section[tabindex="-1"][aria-label]');
  return results?.isConnected ? results : null;
}

function restoreArchiveFocus(
  trigger: HTMLElement | null,
  inspectorFallback: HTMLElement | null,
  workspaceFallback: HTMLElement | null,
): void {
  if (trigger?.isConnected) {
    trigger.focus();
    return;
  }
  if (inspectorFallback?.isConnected) {
    inspectorFallback.focus();
    return;
  }
  workspaceFallback?.focus();
}

export interface AssetPreviewProps {
  asset: BackupAsset;
  resource: BackupAssetsValueResource<BackupContentTicket>;
  canPreview: boolean;
  canDownload: boolean;
  canRetryPreview?: boolean;
  processingRuntime?: Pick<AuthContextValue, "token" | "role" | "ensureStepUpProof"> & Partial<Pick<AuthContextValue, "totpEnabled" | "authTransitioning">>;
  archiveContentAvailable?: boolean;
  archiveDownloadAllowed?: boolean;
  online?: boolean;
  onLoadExactPreview: (asset: BackupAsset, confirmedRaster?: ProcessingPreviewSource) => void;
  onRetry: () => void;
  onRenew: () => void;
  onPrepareDownload: (asset: BackupAsset) => void;
  onDetach: () => void;
}

export function AssetPreview({
  asset,
  resource,
  canPreview,
  canDownload,
  canRetryPreview = true,
  processingRuntime,
  archiveContentAvailable = canDownload,
  archiveDownloadAllowed = canDownload,
  online,
  onLoadExactPreview,
  onRetry,
  onRenew,
  onPrepareDownload,
  onDetach,
}: AssetPreviewProps) {
  const { t } = useTranslation();
  const contentNodeRef = useRef<HTMLIFrameElement | HTMLImageElement | HTMLMediaElement | null>(null);
  const detachRef = useRef(onDetach);
  const detachEffectStateRef = useRef({ generation: 0 });
  const mediaRetryRef = useRef({ binding: "", count: 0 });
  const [processingOpen, setProcessingOpen] = useState(false);
  const archiveAssetKey = `${asset.ref.recoveryPointId}:${asset.ref.entryId}`;
  const [deliveredPng, setDeliveredPng] = useState<{ assetKey: string; contentUrl: string } | null>(null);
  const thumbnailOpenedRef = useRef(false);
  const processingRegionId = useId();
  const processingRegionRef = useRef<HTMLDivElement | null>(null);
  const revealProcessingRef = useRef(false);
  // Closing the panel of an image with no recorded type only hides it, so work it started stays under its control.
  const [hiddenProcessingKey, setHiddenProcessingKey] = useState<string | null>(null);
  const [typelessPngKey, setTypelessPngKey] = useState<string | null>(null);
  useEffect(() => {
    thumbnailOpenedRef.current = false;
  }, [archiveAssetKey]);
  const canBrowseArchive = Boolean(
    processingRuntime?.token &&
      (processingRuntime.role === "admin" || processingRuntime.role === "operator")
  );
  const archiveContextKey = JSON.stringify([
    archiveAssetKey,
    processingRuntime?.token ?? null,
    processingRuntime?.role ?? null,
    canBrowseArchive,
  ]);

  useEffect(() => {
    detachRef.current = onDetach;
  }, [onDetach]);

  const rememberContentNode = useCallback(
    (node: HTMLIFrameElement | HTMLImageElement | HTMLMediaElement | null) => {
      if (node) contentNodeRef.current = node;
    },
    []
  );

  const ticket = resource.status === "ready" ? resource.value : null;
  const contentUrl = ticket?.contentUrl ?? "";
  const showsTypelessPng = asset.mimeType === "" && ticket?.action === "preview" && ticket.contentType === "image/png";
  // Remembered per file, because the ticket is briefly absent while another image or a renewal loads.
  if (showsTypelessPng && typelessPngKey !== archiveAssetKey) setTypelessPngKey(archiveAssetKey);
  const typelessPng = showsTypelessPng || typelessPngKey === archiveAssetKey;

  const revealProcessing = useCallback(() => {
    if (!revealProcessingRef.current) return;
    revealProcessingRef.current = false;
    processingRegionRef.current?.scrollIntoView?.({ block: "nearest" });
  }, []);

  const toggleProcessing = () => {
    if (typelessPng && processingOpen) {
      setProcessingOpen(false);
      setHiddenProcessingKey(archiveAssetKey);
      return;
    }
    revealProcessingRef.current = typelessPng;
    setProcessingOpen(true);
  };

  useEffect(() => {
    const node = contentNodeRef.current;
    return () => {
      if (!node || node.getAttribute("src") !== contentUrl) return;
      node.removeAttribute("src");
      if (node instanceof HTMLMediaElement) node.load();
    };
  }, [contentUrl]);

  useEffect(() => {
    const state = detachEffectStateRef.current;
    const generation = ++state.generation;
    return () => {
      queueMicrotask(() => {
        if (state.generation === generation) detachRef.current();
      });
    };
  }, []);

  useEffect(() => {
    if (!ticket || ticket.action !== "preview") return;
    const expiry = Math.min(Date.parse(ticket.expiresAt), Date.parse(ticket.idleExpiresAt));
    if (!Number.isFinite(expiry)) return;
    const delay = Math.max(0, expiry - Date.now() - RENEW_BEFORE_MS);
    const timer = window.setTimeout(onRenew, delay);
    return () => window.clearTimeout(timer);
  }, [onRenew, ticket]);

  const handleImageLoad = () => {
    if (!showsTypelessPng || thumbnailOpenedRef.current) return;
    setDeliveredPng({ assetKey: archiveAssetKey, contentUrl: ticket.contentUrl });
  };

  const handleMediaError = () => {
    if (!ticket) return;
    const binding = `${asset.ref.recoveryPointId}:${asset.ref.entryId}`;
    if (mediaRetryRef.current.binding !== binding) {
      mediaRetryRef.current = { binding, count: 0 };
    }
    if (mediaRetryRef.current.count >= 1) return;
    mediaRetryRef.current.count += 1;
    onRenew();
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-x-hidden overflow-y-auto">
      {!canDownload && processingRuntime?.role === "admin" ? (
        <StepUpPrerequisiteNotice className="m-2" />
      ) : null}
      <div className="flex min-h-11 shrink-0 flex-wrap items-center justify-end gap-2 border-b border-border px-2 py-1.5">
        {processingRuntime?.token ? (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="touch-target min-h-11 aria-expanded:bg-accent aria-expanded:text-accent-foreground lg:min-h-8"
            aria-expanded={typelessPng ? processingOpen : undefined}
            aria-controls={typelessPng && processingOpen ? processingRegionId : undefined}
            onClick={toggleProcessing}
          >
            <Sparkles className="size-4" aria-hidden />
            {t("backupAssets.preview.processingStatus")}
            {typelessPng ? (
              <ChevronDown
                className={cn("size-4 transition-transform motion-reduce:transition-none", processingOpen && "rotate-180")}
                aria-hidden
              />
            ) : null}
          </Button>
        ) : null}
        {canRetryPreview &&
        canPreview &&
        (resource.status === "blocked" || resource.status === "error") &&
        resource.error?.retryable ? (
          <Button type="button" variant="ghost" size="sm" className="touch-target min-h-11 lg:min-h-8" onClick={onRetry}>
            <RefreshCw className="size-4" aria-hidden />
            {t("backupAssets.preview.retry")}
          </Button>
        ) : null}
        {canDownload && ticket?.action !== "download" ? (
          <AssetDownloadControl asset={asset} ticket={ticket} onPrepareDownload={onPrepareDownload} />
        ) : null}
      </div>

      <div
        data-testid="asset-preview-viewport"
        className={cn(
          "flex min-w-0 items-center justify-center overflow-auto bg-muted/20 p-3",
          // Leaves room to see the whole image and the open panel together.
          typelessPng && processingOpen
            ? "h-[clamp(9rem,21dvh,20rem)] min-h-[6rem] shrink p-2 lg:h-[clamp(9rem,30dvh,20rem)] lg:shrink-0 lg:p-3"
            : ticket?.action === "download" && ticket.renderer === "attachment"
              ? "min-h-fit flex-1"
              : "min-h-[24rem] flex-1"
        )}
      >
        <PreviewBody
          asset={asset}
          resource={resource}
          ticket={ticket}
          canPreview={canPreview}
          canDownload={canDownload}
          role={processingRuntime?.role ?? null}
          rememberContentNode={rememberContentNode}
          onImageLoad={handleImageLoad}
          onMediaError={handleMediaError}
          onPrepareDownload={onPrepareDownload}
        />
      </div>
      {ticket?.action === "preview" && ticket.truncated ? (
        <p className="shrink-0 border-t border-border bg-muted/25 px-3 py-2 text-xs text-muted-foreground" role="status">
          {t("backupAssets.preview.truncated")}
        </p>
      ) : null}
      {(processingOpen || hiddenProcessingKey === archiveAssetKey) && processingRuntime?.token ? (
        <div id={processingRegionId} ref={processingRegionRef} hidden={!processingOpen} className="shrink-0">
          <Suspense
            fallback={(
              <p className="border-t border-border px-3 py-2 text-xs text-muted-foreground" role="status">
                {t("backupAssets.preview.processingLoading")}
              </p>
            )}
          >
            <ArchiveProcessingSession
              key={archiveContextKey}
              asset={asset}
              canNativePreview={canPreview}
              canDownload={canDownload}
              runtime={processingRuntime}
              canBrowseArchive={canBrowseArchive}
              contentAvailable={archiveContentAvailable}
              downloadAllowed={archiveDownloadAllowed}
              online={online}
              deliveredPngKey={
                deliveredPng?.assetKey === archiveAssetKey && deliveredPng.contentUrl === contentUrl ? contentUrl : null
              }
              open={processingOpen}
              onShown={revealProcessing}
              onOpenPreview={(source, confirmedRaster) => {
                if (confirmedRaster) {
                  thumbnailOpenedRef.current = source === "derived";
                  onLoadExactPreview(asset, source);
                  return;
                }
                onLoadExactPreview(assetForProcessingPreview(asset, source));
              }}
              onPrepareDownload={(ref) => {
                if (
                  ref.recoveryPointId === asset.ref.recoveryPointId &&
                  ref.entryId === asset.ref.entryId
                ) {
                  return onPrepareDownload(asset);
                }
              }}
            />
          </Suspense>
        </div>
      ) : null}
    </div>
  );
}

interface ArchiveProcessingSessionProps {
  asset: BackupAsset;
  canNativePreview: boolean;
  canDownload: boolean;
  runtime: NonNullable<AssetPreviewProps["processingRuntime"]>;
  canBrowseArchive: boolean;
  contentAvailable: boolean;
  downloadAllowed: boolean;
  online?: boolean;
  deliveredPngKey: string | null;
  open: boolean;
  onShown: () => void;
  onOpenPreview: (source: ProcessingPreviewSource, confirmedRaster?: true) => void;
  onPrepareDownload: (ref: AssetRef) => void | Promise<void>;
}

function ArchiveProcessingSession({
  asset,
  canNativePreview,
  canDownload,
  runtime,
  canBrowseArchive,
  contentAvailable,
  downloadAllowed,
  online,
  deliveredPngKey,
  open,
  onShown,
  onOpenPreview,
  onPrepareDownload,
}: ArchiveProcessingSessionProps) {
  const { t } = useTranslation();
  const archiveTriggerRef = useRef<HTMLElement | null>(null);
  const archiveFocusFallbackRef = useRef<HTMLElement | null>(null);
  const archiveWorkspaceFocusFallbackRef = useRef<HTMLElement | null>(null);
  const archiveDismissRef = useRef<(() => void) | null>(null);
  const archiveReceiptRef = useRef<BackupArchiveReceipt | null>(null);
  const [archiveOpen, setArchiveOpen] = useState(false);
  const archiveOpenRef = useRef(false);

  // Runs only once the lazy panel is laid out, so the reveal sees its real height.
  useEffect(() => {
    if (open) onShown();
  }, [onShown, open]);

  useLayoutEffect(() => {
    archiveOpenRef.current = archiveOpen;
  }, [archiveOpen]);

  const registerArchiveDismissHandler = useCallback((handler: () => void) => {
    archiveDismissRef.current = handler;
    return () => {
      if (archiveDismissRef.current === handler) archiveDismissRef.current = null;
    };
  }, []);

  useEffect(() => () => {
    if (!archiveOpenRef.current) return;
    archiveDismissRef.current?.();
    queueMicrotask(() => restoreArchiveFocus(
      archiveTriggerRef.current,
      archiveFocusFallbackRef.current,
      archiveWorkspaceFocusFallbackRef.current,
    ));
  }, []);

  return (
    <>
      <LazyBackupAssetProcessingPanel
        token={runtime.token}
        asset={asset}
        canNativePreview={canNativePreview}
        canDownload={canDownload}
        deliveredPngKey={deliveredPngKey}
        onOpenPreview={onOpenPreview}
        onPrepareDownload={() => onPrepareDownload(asset.ref)}
        onBrowseArchive={canBrowseArchive ? () => {
          const trigger = document.activeElement instanceof HTMLElement
            ? document.activeElement
            : null;
          archiveTriggerRef.current = trigger;
          archiveFocusFallbackRef.current = archiveFocusFallback(trigger);
          archiveWorkspaceFocusFallbackRef.current = archiveWorkspaceFocusFallback(trigger);
          setArchiveOpen(true);
        } : undefined}
      />
      {canBrowseArchive ? (
        <Dialog
          open={archiveOpen}
          onOpenChange={(nextOpen) => {
            if (!nextOpen) archiveDismissRef.current?.();
            setArchiveOpen(nextOpen);
          }}
        >
          <DialogContent
            size="lg"
            aria-describedby={undefined}
            onCloseAutoFocus={(event) => {
              event.preventDefault();
              queueMicrotask(() => restoreArchiveFocus(
                archiveTriggerRef.current,
                archiveFocusFallbackRef.current,
                archiveWorkspaceFocusFallbackRef.current,
              ));
            }}
          >
            <DialogHeader>
              <DialogTitle>{t("backupAssets.archive.title")}</DialogTitle>
              <DialogCloseButton aria-label={t("backupAssets.archive.close")} />
            </DialogHeader>
            <Suspense fallback={<LoadingState title={t("backupAssets.archive.loading")} rows={6} />}>
              <LazyArchiveMemberPanel
                refValue={asset.ref}
                runtime={runtime}
                contentAvailable={contentAvailable}
                downloadAllowed={downloadAllowed}
                online={online}
                onDismissHandlerRegister={registerArchiveDismissHandler}
                receiptRef={archiveReceiptRef}
                onPrepareDownload={onPrepareDownload}
              />
            </Suspense>
          </DialogContent>
        </Dialog>
      ) : null}
    </>
  );
}

function assetForProcessingPreview(asset: BackupAsset, source: ProcessingPreviewSource): BackupAsset {
  if (source === "native") return asset;
  switch (selectProcessingRepresentation(asset)) {
    case "document_pages":
      return { ...asset, mimeType: "image/png" };
    case "archive_index":
      return { ...asset, mimeType: "text/plain" };
    default:
      return asset;
  }
}

interface AssetDownloadProps {
  asset: BackupAsset;
  onPrepareDownload: AssetPreviewProps["onPrepareDownload"];
}

/** Original download of one authorized file: its verification prerequisite, then prepare, then the issued link. */
function AssetDownloadControl({ asset, ticket, onPrepareDownload }: AssetDownloadProps & {
  ticket: BackupContentTicket | null;
}) {
  const { t } = useTranslation();
  const { totpEnabled, authTransitioning } = useAuth();
  const blocked = !totpEnabled || authTransitioning;
  return (
    <>
      <StepUpPrerequisiteNotice className="order-first w-full basis-full text-left" />
      {ticket?.action === "download" && ticket.renderer === "attachment" ? (
        <AttachmentLink
          key={ticket.contentUrl}
          asset={asset}
          ticket={ticket}
          blocked={blocked}
          onPrepareDownload={onPrepareDownload}
        />
      ) : (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="touch-target min-h-11 lg:min-h-8"
          disabled={blocked}
          onClick={() => onPrepareDownload(asset)}
        >
          <Download className="size-4" aria-hidden />
          {t("backupAssets.preview.prepareDownload")}
        </Button>
      )}
    </>
  );
}

/** The same download on the metadata view, where no preview is loaded and the ticket outcome shows in place. */
export function AssetMetadataDownload({ asset, resource, onPrepareDownload }: AssetDownloadProps & {
  resource: BackupAssetsValueResource<BackupContentTicket>;
}) {
  const { t } = useTranslation();
  const { role } = useAuth();
  const failed = resource.status === "blocked" || resource.status === "error";
  return (
    <div className="flex flex-wrap items-center justify-end gap-2 border-b border-border px-3 py-2">
      {resource.status === "loading" ? (
        <p role="status" className="flex min-h-11 items-center text-xs text-muted-foreground lg:min-h-8">
          {t("backupAssets.preview.preparingDownload")}
        </p>
      ) : (
        <AssetDownloadControl
          asset={asset}
          ticket={resource.status === "ready" ? resource.value : null}
          onPrepareDownload={onPrepareDownload}
        />
      )}
      {failed ? (
        <div className="w-full basis-full">
          <ContentFailure resource={resource} role={role} />
        </div>
      ) : null}
    </div>
  );
}

function AttachmentLink({ asset, ticket, blocked, onPrepareDownload }: AssetDownloadProps & {
  ticket: BackupContentTicket;
  blocked: boolean;
}) {
  const { t } = useTranslation();
  const linkRef = useRef<HTMLAnchorElement | null>(null);
  const [requested, setRequested] = useState(false);
  const deadline = Math.min(Date.parse(ticket.expiresAt), Date.parse(ticket.idleExpiresAt));
  const [expired, setExpired] = useState(() => Date.now() >= deadline);
  useEffect(() => {
    if (expired) return;
    linkRef.current?.focus({ preventScroll: true });
    linkRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [expired, ticket.contentUrl]);
  useEffect(() => {
    const check = () => { if (Date.now() >= deadline) setExpired(true); };
    const timer = window.setTimeout(check, Math.max(0, deadline - Date.now()));
    document.addEventListener("visibilitychange", check);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", check);
    };
  }, [deadline]);
  if (expired) return (
    <div className="max-w-sm space-y-2 text-center">
      <p role="status" className="text-sm text-muted-foreground">{t("backupAssets.preview.downloadExpired")}</p>
      <Button
        type="button"
        variant="outline"
        className="touch-target min-h-11 lg:min-h-9"
        disabled={blocked}
        onClick={() => onPrepareDownload(asset)}
      >
        {t("backupAssets.preview.prepareDownload")}
      </Button>
    </div>
  );
  return (
    <div className="min-w-0 max-w-sm space-y-2 text-center">
      <a
        ref={linkRef}
        href={ticket.contentUrl}
        download={asset.name}
        rel="noreferrer"
        onClick={(event) => {
          if (Date.now() >= deadline) {
            event.preventDefault();
            setExpired(true);
          } else setRequested(true);
        }}
        className="inline-flex min-h-11 max-w-full items-center gap-2 rounded-md bg-primary px-4 py-2 text-left text-sm font-medium text-primary-foreground shadow-sm transition-colors hover:bg-primary/90 focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/35"
      >
        <Download className="size-4 shrink-0" aria-hidden />
        <span className="min-w-0 [overflow-wrap:anywhere]">{t("backupAssets.preview.download", { name: asset.name })}</span>
      </a>
      <p className="text-sm text-muted-foreground" role="status">
        {t(requested ? "backupAssets.preview.downloadRequested" : "backupAssets.preview.downloadReady")}
      </p>
    </div>
  );
}

/** Why the content request for the selected file failed, without any provider detail. */
function ContentFailure({ resource, role }: {
  resource: BackupAssetsValueResource<BackupContentTicket>;
  role: AuthContextValue["role"];
}) {
  const { t } = useTranslation();
  const { error } = resource;
  const reasonKey = error?.sourceStage !== undefined
    ? `backupAssets.preview.sourceFailure.${error.sourceStage}`
    : error?.capabilityCode !== undefined
      ? presentBackupAssetsCode("capability", error.capabilityCode).translationKey
      : error?.translationKey ?? "backupAssets.preview.unavailable";
  return (
    <InlineAlert tone={resource.status === "blocked" ? "warning" : "critical"}>
      <span>{t(reasonKey)}</span>
      {error?.correlationId ? (
        <span className="mt-2 block text-xs">{t("backupAssets.preview.correlation", { id: error.correlationId })}</span>
      ) : null}
      {error?.code === "secure_transport_required" ? <ContentTransportGuidance authRole={role} /> : null}
    </InlineAlert>
  );
}

function PreviewBody({
  asset,
  resource,
  ticket,
  canPreview,
  canDownload,
  role,
  rememberContentNode,
  onImageLoad,
  onMediaError,
  onPrepareDownload,
}: {
  onPrepareDownload: AssetPreviewProps["onPrepareDownload"];
  asset: BackupAsset;
  resource: BackupAssetsValueResource<BackupContentTicket>;
  ticket: BackupContentTicket | null;
  canPreview: boolean;
  canDownload: boolean;
  role: AuthContextValue["role"];
  rememberContentNode: (node: HTMLIFrameElement | HTMLImageElement | HTMLMediaElement | null) => void;
  onImageLoad: () => void;
  onMediaError: () => void;
}) {
  const { t } = useTranslation();
  if (resource.status === "loading") {
    return <LoadingState title={t("backupAssets.preview.loading")} rows={4} />;
  }
  if (resource.status === "blocked" || resource.status === "error") {
    return <ContentFailure resource={resource} role={role} />;
  }
  if (!ticket) {
    return (
      <p className="max-w-sm text-center text-sm text-muted-foreground" role="status">
        {canPreview || canDownload
          ? t("backupAssets.preview.notLoaded")
          : t("backupAssets.preview.actionsUnavailable")}
      </p>
    );
  }
  if (ticket.action === "download" && ticket.renderer === "attachment") {
    return canDownload ? (
      <div className="flex w-full max-w-sm flex-col items-center gap-3">
        <AssetDownloadControl asset={asset} ticket={ticket} onPrepareDownload={onPrepareDownload} />
      </div>
    ) : (
      <InlineAlert tone="warning">{t("backupAssets.preview.actionsUnavailable")}</InlineAlert>
    );
  }
  if (ticket.action !== "preview") {
    return <InlineAlert tone="warning">{t("backupAssets.preview.unavailable")}</InlineAlert>;
  }

  if (ticket.renderer === "safe_raster") {
    return (
      <img
        ref={rememberContentNode}
        src={ticket.contentUrl}
        alt={asset.name}
        className="max-h-full max-w-full object-contain"
        onLoad={onImageLoad}
        onError={onMediaError}
      />
    );
  }
  if (ticket.renderer === "native_audio") {
    return (
      <div className="w-full max-w-xl text-center">
        {/* Broker tickets do not expose a caption-track URL. */}
        {/* eslint-disable-next-line jsx-a11y/media-has-caption */}
        <audio
          ref={rememberContentNode}
          src={ticket.contentUrl}
          controls
          aria-label={asset.name}
          aria-describedby={MEDIA_DESCRIPTION_ID}
          className="w-full"
          onError={onMediaError}
        >
          {t("backupAssets.preview.mediaUnsupported")}
        </audio>
        <p id={MEDIA_DESCRIPTION_ID} className="mt-2 text-xs text-muted-foreground">
          {t("backupAssets.preview.captionsUnavailable")}
        </p>
      </div>
    );
  }
  if (ticket.renderer === "native_video") {
    return (
      <div className="max-w-full text-center">
        {/* Broker tickets do not expose a caption-track URL. */}
        {/* eslint-disable-next-line jsx-a11y/media-has-caption */}
        <video
          ref={rememberContentNode}
          src={ticket.contentUrl}
          controls
          aria-label={asset.name}
          aria-describedby={MEDIA_DESCRIPTION_ID}
          className="max-h-full max-w-full"
          onError={onMediaError}
        >
          {t("backupAssets.preview.mediaUnsupported")}
        </video>
        <p id={MEDIA_DESCRIPTION_ID} className="mt-2 text-xs text-muted-foreground">
          {t("backupAssets.preview.captionsUnavailable")}
        </p>
      </div>
    );
  }
  const title =
    ticket.renderer === "same_origin_pdf"
      ? t("backupAssets.preview.pdfTitle")
      : ticket.renderer === "metadata_hex"
        ? t("backupAssets.preview.hexTitle")
        : t("backupAssets.preview.frameTitle");
  // The browser colors a plain-text document by the system scheme, not by this app's theme, and leaves it
  // transparent: the frame uses the same system scheme and canvas, or dark systems show white on white.
  const systemText = ticket.renderer !== "same_origin_pdf";
  return (
    <div
      data-testid="asset-preview-frame-layout"
      className="flex min-h-0 min-w-0 flex-1 self-stretch"
    >
      <iframe
        ref={rememberContentNode}
        src={ticket.contentUrl}
        title={title}
        sandbox=""
        className={cn(
          "min-h-0 min-w-0 flex-1 self-stretch border-0",
          systemText ? "[color-scheme:light_dark] [background-color:Canvas]" : "bg-card"
        )}
        onError={onMediaError}
      />
    </div>
  );
}
