import { useEffect, useRef, type ReactNode } from "react";
import { ChevronLeft, ChevronRight, Heart, HeartOff, RotateCcw, X } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import type { BackupAsset, BackupAssetFavorite, BackupRecoveryPoint } from "@/types/domain";

import type { BackupAssetsInspectorTab } from "./backup-assets-route-state";
import { AssetVersions } from "./asset-versions";
import { formatBackupTime } from "./backup-time";

const INSPECTOR_TABS: BackupAssetsInspectorTab[] = [
  "preview",
  "metadata",
  "versions",
  "security",
  "evidence",
  "diff",
];

export interface AssetInspectorProps {
  asset: BackupAsset;
  recoveryPoint: BackupRecoveryPoint;
  activeTab: BackupAssetsInspectorTab;
  preview: React.ReactNode;
  evidence: React.ReactNode;
  diff: React.ReactNode;
  metadataDownload?: ReactNode;
  canManageFavorite?: boolean;
  favoriteState?: BackupAssetFavorite["state"] | null;
  favoritePending?: boolean;
  canRecover?: boolean;
  focusTitle?: boolean;
  onToggleFavorite?: () => void;
  onRecover?: () => void;
  onTabChange: (tab: BackupAssetsInspectorTab) => void;
  onPrevious: () => void;
  onNext: () => void;
  hasPrevious: boolean;
  hasNext: boolean;
  onClose: () => void;
  token?: string | null;
  versionOwnerKey?: string;
  onOpenVersion?: (asset: BackupAsset) => void;
}

export function AssetInspector({
  asset,
  recoveryPoint,
  activeTab,
  preview,
  evidence,
  diff,
  metadataDownload,
  canManageFavorite = false,
  favoriteState,
  favoritePending = false,
  canRecover = false,
  focusTitle = true,
  onToggleFavorite,
  onRecover,
  onTabChange,
  onPrevious,
  onNext,
  hasPrevious,
  hasNext,
  onClose,
  token = null,
  versionOwnerKey,
  onOpenVersion,
}: AssetInspectorProps) {
  const { t } = useTranslation();
  const titleRef = useRef<HTMLHeadingElement | null>(null);
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const activeLabel = t(`backupAssets.inspector.tabs.${activeTab}`);
  const favoriteMembershipKnown = favoriteState !== undefined;
  const isFavorite = favoriteState !== null && favoriteState !== undefined;
  const favoriteLabel = t(
    isFavorite ? "backupAssets.actions.removeFavorite" : "backupAssets.actions.addFavorite"
  );

  useEffect(() => {
    if (focusTitle) titleRef.current?.focus();
  }, [asset.ref.entryId, asset.ref.recoveryPointId, focusTitle]);

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <header className="flex min-h-11 shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-b border-border px-2 py-1.5">
        <div className="min-w-0 flex-1 basis-36 px-1 max-sm:basis-full">
          <h2
            ref={titleRef}
            className="break-words text-sm font-medium [overflow-wrap:anywhere]"
            title={asset.name}
            tabIndex={-1}
          >
            {asset.name}
          </h2>
        </div>
        <div className="flex shrink-0 flex-wrap items-center justify-end gap-1">
          {canManageFavorite && favoriteMembershipKnown && onToggleFavorite ? (
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="touch-target size-11 shrink-0 lg:size-8"
              aria-label={favoriteLabel}
              title={favoriteLabel}
              disabled={favoritePending}
              onClick={onToggleFavorite}
            >
              {isFavorite ? (
                <HeartOff className="size-4" aria-hidden />
              ) : (
                <Heart className="size-4" aria-hidden />
              )}
            </Button>
          ) : null}
          {canRecover && onRecover ? (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="touch-target min-h-11 shrink-0 gap-1.5 px-2.5 lg:min-h-8"
              onClick={onRecover}
            >
              <RotateCcw className="size-4 shrink-0" aria-hidden />
              <span>
                {t(asset.entryType === "file"
                  ? "backupAssets.actions.recoverThisFile"
                  : "backupAssets.actions.recoverThisItem")}
              </span>
            </Button>
          ) : null}
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="touch-target size-11 shrink-0 lg:size-8"
            aria-label={t("backupAssets.actions.previousAsset")}
            title={t("backupAssets.actions.previousAsset")}
            disabled={!hasPrevious}
            onClick={onPrevious}
          >
            <ChevronLeft className="size-4" aria-hidden />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="touch-target size-11 shrink-0 lg:size-8"
            aria-label={t("backupAssets.actions.nextAsset")}
            title={t("backupAssets.actions.nextAsset")}
            disabled={!hasNext}
            onClick={onNext}
          >
            <ChevronRight className="size-4" aria-hidden />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="touch-target size-11 shrink-0 lg:size-8"
            aria-label={t("backupAssets.actions.closeInspector")}
            title={t("backupAssets.actions.closeInspector")}
            onClick={onClose}
          >
            <X className="size-4" aria-hidden />
          </Button>
        </div>
      </header>

      <div
        role="tablist"
        aria-label={t("backupAssets.inspector.tabList")}
        className="flex min-h-11 shrink-0 overflow-x-auto border-b border-border px-1 lg:min-h-10"
      >
        {INSPECTOR_TABS.map((tab, index) => (
          <button
            key={tab}
            ref={(node) => {
              tabRefs.current[index] = node;
            }}
            id={`backup-assets-inspector-tab-${tab}`}
            type="button"
            role="tab"
            aria-selected={activeTab === tab}
            aria-controls={`backup-assets-inspector-panel-${tab}`}
            tabIndex={activeTab === tab ? 0 : -1}
            className="touch-target min-h-11 shrink-0 border-b-2 border-transparent px-2 text-xs text-muted-foreground outline-none transition-colors focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 aria-selected:border-primary aria-selected:text-foreground lg:min-h-10"
            onClick={() => onTabChange(tab)}
            onKeyDown={(event) =>
              handleTabKeyDown(event, tab, onTabChange, (targetIndex) => {
                tabRefs.current[targetIndex]?.focus();
              })
            }
          >
            {t(`backupAssets.inspector.tabs.${tab}`)}
          </button>
        ))}
      </div>

      {INSPECTOR_TABS.map((tab) => (
        <section
          key={tab}
          id={`backup-assets-inspector-panel-${tab}`}
          role="tabpanel"
          aria-labelledby={`backup-assets-inspector-tab-${tab}`}
          aria-label={t(`backupAssets.inspector.tabs.${tab}`)}
          hidden={activeTab !== tab}
          className={tab === "preview"
            ? "flex min-h-0 flex-1 flex-col overflow-y-auto"
            : "min-h-0 flex-1 overflow-y-auto"}
        >
          {activeTab === tab
            ? panelFor(
                tab,
                asset,
                recoveryPoint,
                preview,
                evidence,
                diff,
                metadataDownload,
                t,
                token,
                versionOwnerKey,
                onOpenVersion
              )
            : null}
        </section>
      ))}

      <span className="sr-only" aria-live="polite">
        {activeLabel}
      </span>
    </div>
  );
}

function handleTabKeyDown(
  event: React.KeyboardEvent<HTMLButtonElement>,
  tab: BackupAssetsInspectorTab,
  onTabChange: (tab: BackupAssetsInspectorTab) => void,
  onFocusTab: (index: number) => void
) {
  const currentIndex = INSPECTOR_TABS.indexOf(tab);
  let nextIndex: number | null = null;
  if (event.key === "ArrowRight") nextIndex = (currentIndex + 1) % INSPECTOR_TABS.length;
  else if (event.key === "ArrowLeft") nextIndex = (currentIndex - 1 + INSPECTOR_TABS.length) % INSPECTOR_TABS.length;
  else if (event.key === "Home") nextIndex = 0;
  else if (event.key === "End") nextIndex = INSPECTOR_TABS.length - 1;
  if (nextIndex === null) return;
  event.preventDefault();
  onTabChange(INSPECTOR_TABS[nextIndex]);
  requestAnimationFrame(() => onFocusTab(nextIndex));
}

function panelFor(
  tab: BackupAssetsInspectorTab,
  asset: BackupAsset,
  recoveryPoint: BackupRecoveryPoint,
  preview: React.ReactNode,
  evidence: React.ReactNode,
  diff: React.ReactNode,
  metadataDownload: ReactNode | undefined,
  t: (key: string, options?: Record<string, unknown>) => string,
  token: string | null,
  versionOwnerKey?: string,
  onOpenVersion?: (asset: BackupAsset) => void
) {
  if (tab === "preview") return preview;
  if (tab === "versions") {
    return (
      <AssetVersions
        token={token}
        asset={asset}
        recoveryPoint={recoveryPoint}
        ownerKey={versionOwnerKey}
        onOpenVersion={onOpenVersion ?? (() => undefined)}
      />
    );
  }
  if (tab === "evidence") return evidence;
  if (tab === "diff") return diff;
  if (tab === "security") {
    return (
      <div className="p-3">
        <div className="border-y border-border py-3 text-sm" role="status">
          {t("backupAssets.inspector.securityUnknown")}
        </div>
      </div>
    );
  }
  return (
    <AssetMetadata
      asset={asset}
      recoveryPoint={recoveryPoint}
      metadataDownload={metadataDownload}
      t={t}
    />
  );
}

function AssetMetadata({
  asset,
  recoveryPoint,
  metadataDownload,
  t,
}: {
  asset: BackupAsset;
  recoveryPoint: BackupRecoveryPoint;
  metadataDownload?: ReactNode;
  t: (key: string, options?: Record<string, unknown>) => string;
}) {
  const rows: Array<{ key: string; label: string; value: string; numeric?: boolean }> = [
    { key: "mimeType", label: t("backupAssets.inspector.metadata.mimeType"), value: asset.mimeType || "-" },
    {
      key: "entryType",
      label: t("backupAssets.inspector.metadata.entryType"),
      value: t(`backupAssets.inspector.entryType.${asset.entryType}`),
    },
    { key: "size", label: t("backupAssets.inspector.metadata.size"), value: String(asset.size), numeric: true },
    {
      key: "modified",
      label: t("backupAssets.inspector.metadata.modified"),
      value: formatBackupTime(asset.modifiedAt),
      numeric: true,
    },
    {
      key: "capturedAt",
      label: t("backupAssets.composedSources.fields.capturedAt"),
      value: formatBackupTime(recoveryPoint.capturedAt),
      numeric: true,
    },
    { key: "mode", label: t("backupAssets.inspector.metadata.mode"), value: asset.mode || "-" },
    { key: "owner", label: t("backupAssets.inspector.metadata.owner"), value: asset.owner || "-" },
    {
      key: "fingerprint",
      label: t("backupAssets.inspector.metadata.fingerprint"),
      value: asset.fingerprintStrength,
    },
  ];
  return (
    <div>
      {metadataDownload}
      <dl className="divide-y divide-border px-3">
        {rows.map(({ key, label, value, numeric }) => (
          <div key={key} className="grid grid-cols-[minmax(7rem,0.8fr)_minmax(0,1.2fr)] gap-3 py-2 text-xs">
            <dt className="text-muted-foreground">{label}</dt>
            <dd className={numeric ? "min-w-0 break-words text-right tabular-nums" : "min-w-0 break-words text-right"}>
              {value}
            </dd>
          </div>
        ))}
      </dl>
    </div>
  );
}
