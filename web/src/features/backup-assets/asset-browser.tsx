import { useCallback, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ArrowUp, ChevronRight, FolderSearch, LoaderCircle, RefreshCw } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Select } from "@/components/ui/select";
import { ViewModeToggle } from "@/components/ui/view-mode-toggle";
import { cn } from "@/lib/utils";

import { AssetBulkBar } from "./asset-bulk-bar";
import { AssetGrid } from "./asset-grid";
import { AssetList } from "./asset-list";
import { AssetSearch } from "./asset-search";
import {
  assetRefKey,
  type BackupAssetResultRow,
  type BackupAssetsRestorationAnchor,
  type BackupAssetsState,
} from "./backup-assets-state";
import type { BackupAssetsRouteState, BackupAssetsScope } from "./backup-assets-route-state";

export interface AssetBrowserProps {
  state: BackupAssetsState;
  onRoutePatch: (patch: Partial<BackupAssetsRouteState>) => void;
  onNavigateDirectory?: (entryId?: string) => void;
  onSearch: (query: string, scope: BackupAssetsScope) => void;
  onSearchDraftChange: (value: string) => void;
  canSearchCurrent?: boolean;
  onToggleSelection: (ref: BackupAssetResultRow["ref"]) => void;
  onClearSelection: () => void;
  canExport?: boolean;
  onExport?: () => void;
  canRecover?: boolean;
  onRecover?: () => void;
  onOpen: (row: BackupAssetResultRow, position: Pick<BackupAssetsRestorationAnchor, "index" | "offset">) => void;
  onOpenVersions?: AssetBrowserProps["onOpen"];
  onLoadMore: () => void;
  onRefreshResults?: () => void;
  restorationAnchor?: BackupAssetsRestorationAnchor | null;
  onRestorationComplete?: () => void;
  /** Workspace tools that fold into the search row on a phone. */
  mobileTools?: ReactNode;
}

export function AssetBrowser({
  state,
  onRoutePatch,
  onNavigateDirectory,
  onSearch,
  onSearchDraftChange,
  canSearchCurrent,
  onToggleSelection,
  onClearSelection,
  canExport = false,
  onExport,
  canRecover = false,
  onRecover,
  onOpen,
  onOpenVersions,
  onLoadMore,
  onRefreshResults,
  restorationAnchor = null,
  onRestorationComplete,
  mobileTools,
}: AssetBrowserProps) {
  const { t } = useTranslation();
  const [toolsOpen, setToolsOpen] = useState(false);
  const [activeKey, setActiveKey] = useState<string | null>(() => routeActiveKey(state));
  const pendingNavigationFocusRef = useRef<"root" | "current" | null>(null);
  const rootBreadcrumbRef = useRef<HTMLButtonElement>(null);
  const currentBreadcrumbRef = useRef<HTMLButtonElement>(null);
  const currentKey = routeActiveKey(state);
  const resolvedActiveKey = currentKey ?? activeKey;
  const finishRestoration = useCallback(() => {
    if (restorationAnchor) setActiveKey(assetRefKey(restorationAnchor.ref));
    onRestorationComplete?.();
  }, [onRestorationComplete, restorationAnchor]);

  const selectedKeys = useMemo(() => new Set(state.selection.keys()), [state.selection]);
  const directory = state.route.view === "browse" ? state.result.directory : null;
  const breadcrumb = directory?.breadcrumb ?? [];
  const atRoot = state.route.parentEntryId === undefined;
  const selectedRow =
    state.selection.size === 1
      ? state.result.rows.find((row) => state.selection.has(assetRefKey(row.ref))) ?? null
      : null;

  const handleActiveChange = (row: BackupAssetResultRow) => setActiveKey(assetRefKey(row.ref));
  const navigateDirectory = useCallback((entryId?: string) => {
    if (entryId === state.route.parentEntryId) return;
    pendingNavigationFocusRef.current = entryId === undefined ? "root" : "current";
    if (onNavigateDirectory) onNavigateDirectory(entryId);
    else onRoutePatch({ parentEntryId: entryId, entryId: undefined });
  }, [onNavigateDirectory, onRoutePatch, state.route.parentEntryId]);

  useLayoutEffect(() => {
    const target = pendingNavigationFocusRef.current;
    if (target === null || state.result.status !== "ready") return;
    const contextReady = state.route.parentEntryId === undefined
      ? directory?.current === null
      : directory?.current?.ref.entryId === state.route.parentEntryId;
    if (!contextReady) return;
    (target === "root" ? rootBreadcrumbRef.current : currentBreadcrumbRef.current)?.focus({ preventScroll: true });
    pendingNavigationFocusRef.current = null;
  }, [directory, state.result.status, state.route.parentEntryId]);

  const hasRecoveryPoint = state.route.recoveryPointId !== undefined;
  const currentScopeAvailable = canSearchCurrent ?? hasRecoveryPoint;
  const showDirectoryControls = hasRecoveryPoint && state.route.view === "browse";
  const showResultControls =
    hasRecoveryPoint ||
    state.route.view === "search" ||
    state.route.savedSearchId !== undefined ||
    state.result.rows.length > 0;
  const hasSelection = state.selection.size > 0;
  const sortControl = showResultControls ? (
    <Select
      aria-label={t("backupAssets.browser.sort")}
      value={sortValue(state.route)}
      disabled={state.route.savedSearchId !== undefined}
      className="touch-target min-h-11 lg:min-h-9"
      containerClassName={cn("min-w-0 w-full max-w-full sm:w-40", !toolsOpen && "max-sm:hidden")}
      onChange={(event) => onRoutePatch(sortPatch(event.target.value))}
    >
      {state.route.view === "search" ? (
        <option value="relevance_desc">{t("backupAssets.sort.relevance")}</option>
      ) : null}
      <option value="name_asc">{t("backupAssets.sort.nameAsc")}</option>
      {state.route.view === "browse" ? (
        <option value="name_desc">{t("backupAssets.sort.nameDesc")}</option>
      ) : null}
      {state.route.view === "browse" ? (
        <option value="size_desc">{t("backupAssets.sort.sizeDesc")}</option>
      ) : null}
      <option value="modified_at_desc">{t("backupAssets.sort.modifiedDesc")}</option>
    </Select>
  ) : null;
  const viewModeControl = showResultControls ? (
    <ViewModeToggle
      value={state.route.layout === "grid" ? "cards" : "list"}
      onChange={(mode) => onRoutePatch({ layout: mode === "cards" ? "grid" : "list" })}
      groupLabel={t("backupAssets.browser.layout")}
      cardsButtonLabel={t("backupAssets.browser.grid")}
      listButtonLabel={t("backupAssets.browser.list")}
      cardsText={t("backupAssets.browser.grid")}
      listText={t("backupAssets.browser.list")}
      className={cn("shrink-0 justify-self-end p-0", !toolsOpen && "max-sm:hidden")}
      buttonClassName="touch-target min-h-11 gap-0.5 px-2 sm:gap-2 sm:px-3 lg:min-h-8"
    />
  ) : null;

  return (
    <div className={`flex min-h-0 flex-1 flex-col overflow-y-auto${hasSelection ? " backup-browser-has-selection" : ""}`}>
      {showDirectoryControls ? (
        <nav
          aria-label={t("backupAssets.browser.breadcrumb")}
          className="flex h-11 shrink-0 items-center gap-0.5 overflow-x-auto border-b border-border bg-muted/15 px-2 lg:h-10"
        >
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label={t("backupAssets.actions.upDirectory")}
            title={t("backupAssets.actions.upDirectory")}
            disabled={atRoot || directory?.current === undefined || directory?.current === null}
            className="touch-target min-h-11 min-w-11 shrink-0 lg:min-h-11 lg:min-w-11"
            onClick={() => navigateDirectory(directory?.parent?.entryId)}
          >
            <ArrowUp className="size-4" aria-hidden />
          </Button>
          <Button
            ref={rootBreadcrumbRef}
            type="button"
            variant="ghost"
            size="sm"
            aria-current={atRoot ? "page" : undefined}
            className="touch-target min-h-11 shrink-0 px-2 text-xs lg:min-h-11"
            onClick={() => navigateDirectory()}
          >
            {t("backupAssets.context.rootDirectory")}
          </Button>
          {breadcrumb.map((item, index) => {
            const isCurrent = index === breadcrumb.length - 1;
            return (
            <span key={item.ref.entryId} className="flex shrink-0 items-center gap-0.5">
              <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden />
              <Button
                ref={isCurrent ? currentBreadcrumbRef : undefined}
                type="button"
                variant="ghost"
                size="sm"
                aria-current={isCurrent ? "page" : undefined}
                className="touch-target min-h-11 max-w-48 px-2 text-xs lg:min-h-11"
                onClick={() => navigateDirectory(item.ref.entryId)}
              >
                <span className="truncate">{item.name}</span>
              </Button>
            </span>
            );
          })}
        </nav>
      ) : null}
      <div className="grid shrink-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2 border-b border-border px-2 py-2 max-sm:gap-y-1 max-sm:py-1">
        <AssetSearch
          draft={state.searchDraft}
          submittedQuery={state.submittedSearchQuery}
          scope={state.route.scope}
          allowCurrentScope={currentScopeAvailable}
          disabled={state.result.status === "loading" && state.result.rows.length === 0}
          locked={state.route.savedSearchId !== undefined}
          searchActive={state.route.view === "search"}
          toolsOpen={toolsOpen}
          onToolsToggle={() => setToolsOpen((open) => !open)}
          onDraftChange={onSearchDraftChange}
          onSearch={onSearch}
        />
        {hasSelection ? (
          <div className="backup-bulk-bar-slot col-span-full flex min-w-0 flex-wrap items-center gap-2">
            <AssetBulkBar
              count={state.selection.size}
              canExport={canExport}
              canRecover={canRecover}
              onClear={onClearSelection}
              onExport={onExport}
              onRecover={onRecover}
              onInspect={() => {
                if (selectedRow) {
                  onOpen(selectedRow, {
                    index: state.result.rows.indexOf(selectedRow),
                    offset: 0,
                  });
                }
              }}
            />
            {showResultControls ? (
              <div className="backup-bulk-bar-controls ml-auto flex min-w-0 flex-wrap items-center justify-end gap-2">
                {sortControl}
                {viewModeControl}
              </div>
            ) : null}
          </div>
        ) : showResultControls ? (
          <>
            {sortControl}
            {viewModeControl}
          </>
        ) : null}
        {mobileTools ? (
          <div className={cn("col-span-full min-w-0", !toolsOpen && "hidden")}>{mobileTools}</div>
        ) : null}
      </div>

      {state.result.status === "ready" && state.result.coverage !== "complete" ? (
        <InlineAlert tone="info" className="m-2 shrink-0">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>{t(`backupAssets.states.${state.result.coverage}Coverage`)}</span>
            {onRefreshResults ? (
              <Button type="button" variant="outline" size="sm" onClick={onRefreshResults}>
                {t("backupAssets.sources.recheck")}
              </Button>
            ) : null}
          </div>
        </InlineAlert>
      ) : null}

      {state.result.status === "failed" && state.result.rows.length > 0 ? (
        <InlineAlert tone="critical" className="m-2 shrink-0">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>{t(state.result.error?.translationKey ?? "backupAssets.errors.unknown")}</span>
            {state.result.nextCursor ? (
              <Button type="button" variant="outline" size="sm" onClick={onLoadMore}>{t("common.retry")}</Button>
            ) : onRefreshResults ? (
              <Button type="button" variant="outline" size="sm" onClick={onRefreshResults}>{t("common.retry")}</Button>
            ) : null}
          </div>
        </InlineAlert>
      ) : null}

      <ResultBody
        state={state}
        activeKey={resolvedActiveKey}
        currentKey={currentKey}
        selectedKeys={selectedKeys}
        onActiveChange={handleActiveChange}
        onSelectionToggle={onToggleSelection}
        onOpen={onOpen}
        onOpenVersions={onOpenVersions}
        onRefreshResults={onRefreshResults}
        restorationAnchor={restorationAnchor}
        onRestorationComplete={finishRestoration}
      />

      {state.result.nextCursor && (state.result.status !== "failed" || state.result.rows.length > 0) ? (
        <div className="flex min-h-11 shrink-0 items-center justify-center border-t border-border py-1">
          <Button type="button" variant="ghost" size="sm" className="touch-target min-h-11 lg:min-h-8" disabled={state.result.status === "loading"} onClick={onLoadMore}>
            {state.result.status === "loading" ? (
              <LoaderCircle className="size-4 animate-spin" aria-hidden />
            ) : (
              <RefreshCw className="size-4" aria-hidden />
            )}
            {t("backupAssets.actions.loadMore")}
          </Button>
        </div>
      ) : null}
      <span className="sr-only" aria-live="polite">
        {t("backupAssets.browser.resultSummary", { count: state.result.rows.length })}
      </span>
    </div>
  );
}

function ResultBody({
  state,
  activeKey,
  currentKey,
  selectedKeys,
  onActiveChange,
  onSelectionToggle,
  onOpen,
  onOpenVersions,
  onRefreshResults,
  restorationAnchor,
  onRestorationComplete,
}: {
  state: BackupAssetsState;
  activeKey: string | null;
  currentKey: string | null;
  selectedKeys: ReadonlySet<string>;
  onActiveChange: (row: BackupAssetResultRow) => void;
  onSelectionToggle: (ref: BackupAssetResultRow["ref"]) => void;
  onOpen: AssetBrowserProps["onOpen"];
  onOpenVersions?: AssetBrowserProps["onOpen"];
  onRefreshResults?: () => void;
  restorationAnchor: BackupAssetsRestorationAnchor | null;
  onRestorationComplete?: () => void;
}) {
  const { t } = useTranslation();
  if (state.result.status === "loading" && state.result.rows.length === 0) {
    return <BrowserState busy icon={<LoaderCircle className="size-5 animate-spin" />} text={t("backupAssets.states.loadingAssets")} />;
  }
  if (state.result.status === "failed" && state.result.rows.length === 0) {
    return (
      <div className="p-3">
        <InlineAlert tone="critical">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>{t(state.result.error?.translationKey ?? "backupAssets.errors.unknown")}</span>
            {onRefreshResults ? (
              <Button type="button" variant="outline" size="sm" className="touch-target min-h-11 lg:min-h-8" onClick={onRefreshResults}>
                {t("common.retry")}
              </Button>
            ) : null}
          </div>
        </InlineAlert>
      </div>
    );
  }
  if (state.result.rows.length === 0) {
    const authoritativeComplete =
      state.result.status === "ready" && state.result.authoritativeEmpty && state.result.coverage === "complete";
    const emptyText = authoritativeComplete
      ? t("backupAssets.states.noMatchingAssets")
      : state.result.coverage === "partial"
        ? t("backupAssets.states.partialCoverage")
        : state.result.coverage === "building"
          ? t("backupAssets.states.buildingCoverage")
          : state.result.coverage === "failed"
            ? t("backupAssets.states.failedCoverage")
            : state.result.coverage === "unavailable"
              ? state.route.recoveryPointId
                ? t("backupAssets.states.unavailableCoverage")
                : t("backupAssets.states.selectVersion")
              : state.route.recoveryPointId
                ? t("backupAssets.states.noIndexedResults")
                : t("backupAssets.states.selectVersion");
    return (
      <BrowserState
        icon={<FolderSearch className="size-5" />}
        text={emptyText}
      />
    );
  }
  const props = {
    rows: state.result.rows,
    selectedKeys,
    activeKey,
    currentKey,
    onActiveChange,
    onSelectionToggle,
    onOpen,
    onOpenVersions,
    restorationAnchor,
    onRestorationComplete,
  };
  return state.route.layout === "grid" ? <AssetGrid {...props} /> : <AssetList {...props} />;
}

function BrowserState({ icon, text, busy = false }: { icon: ReactNode; text: string; busy?: boolean }) {
  return (
    <div
      role={busy ? "status" : undefined}
      aria-live={busy ? "polite" : undefined}
      aria-busy={busy ? "true" : undefined}
      className="flex min-h-56 flex-1 flex-col items-center justify-center gap-2 px-4 text-center text-sm text-muted-foreground"
    >
      <span aria-hidden>{icon}</span>
      <span>{text}</span>
    </div>
  );
}

function routeActiveKey(state: BackupAssetsState): string | null {
  return state.route.recoveryPointId && state.route.entryId
    ? assetRefKey({ recoveryPointId: state.route.recoveryPointId, entryId: state.route.entryId })
    : null;
}

function sortValue(route: BackupAssetsRouteState): string {
  return `${route.sort}_${route.direction}`;
}

function sortPatch(value: string): Pick<BackupAssetsRouteState, "sort" | "direction"> {
  if (value === "name_desc") return { sort: "name", direction: "desc" };
  if (value === "size_desc") return { sort: "size", direction: "desc" };
  if (value === "modified_at_desc") return { sort: "modified_at", direction: "desc" };
  if (value === "relevance_desc") return { sort: "relevance", direction: "desc" };
  return { sort: "name", direction: "asc" };
}
