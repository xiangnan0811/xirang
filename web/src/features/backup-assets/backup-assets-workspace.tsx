import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ArchiveRestore, ChevronRight, FolderTree, History, SlidersHorizontal, X } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";

import { Badge } from "@/components/ui/badge";
import { cn, formatBytes } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogBody,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import type { AuthContextValue } from "@/context/auth-context.shared";
import { vetoGuidedStepUpEscape } from "@/context/guided-step-up-escape";
import { getAuthSessionGeneration, type SessionExpiryReturn } from "@/lib/api/core";
import type { AssetRef, CatalogProjection } from "@/types/domain";

import { AssetContextPanel } from "./asset-context-panel";
import { BACKUP_ASSETS_STATUS_HREF } from "./backup-assets-status-model";
import {
  type BackupAssetsPreferencesV1,
} from "./backup-assets-preferences";
import {
  backupAssetsRestoreHref,
  defaultBackupAssetsRouteState,
  serializeBackupAssetsRoute,
  type BackupAssetsRouteState,
  type BackupAssetsScope,
} from "./backup-assets-route-state";
import type { GuidedRecoveryRoute } from "./guided-recovery-model";
import type { BackupAssetsController } from "./use-backup-assets-state";

import { AssetBrowser } from "./asset-browser";
import { AssetEvidence } from "./asset-evidence";
import { AssetInspector } from "./asset-inspector";
import { AssetOverlays } from "./asset-overlays";
import type { BackupAssetsOverlaySection } from "./use-backup-assets-state";
import { AssetMetadataDownload, AssetPreview } from "./asset-preview";
import { BackupFileSplitPane } from "./backup-file-split-pane";
import { ComposedSourcePicker } from "./composed-source-picker";
import { usePendingPlan } from "./recovery-plan-requests";
import type { GuidedResume } from "./plan-receipt";
import { evaluateRecoveryPointAdmission } from "./recovery-point-admission";
import { ProcessingCoverageDialog } from "./processing-coverage-dialog";
import { formatBackupTime } from "./backup-time";
import {
  assetRefKey,
  createBackupAssetsRestorationRegistry,
  type BackupAssetResultRow,
  type BackupAssetsRestorationAnchor,
  type BackupAssetsRestorationRegistry,
} from "./backup-assets-state";

const LazyControlledReplacement = lazy(() => import("./controlled-replacement"));
const LazyPlanReceipt = lazy(() => import("./plan-receipt").then(({ PlanReceipt }) => ({ default: PlanReceipt })));

const LazyExportJobPanel = lazy(() =>
  import("./export-job-panel").then((module) => ({
    default: module.ExportJobPanel,
  }))
);

const LazyGuidedRecoveryForm = lazy(() =>
  import("./guided-recovery-form").then((module) => ({ default: module.GuidedRecoveryForm }))
);
const LazyRepositoryManagementPanel = lazy(() =>
  import("./repository-management-panel").then((module) => ({
    default: module.RepositoryManagementPanel,
  }))
);
const LazyRetentionPolicyPanel = lazy(() =>
  import("./retention-policy-panel").then((module) => ({
    default: module.RetentionPolicyPanel,
  }))
);

type BackupAssetsProcessingRuntime = Pick<
  AuthContextValue,
  "token" | "role" | "ensureStepUpProof"
> & Partial<Pick<AuthContextValue, "userId" | "totpEnabled" | "authTransitioning">>;

export interface BackupAssetsWorkspaceProps {
  controller: BackupAssetsController;
  preferences?: BackupAssetsPreferencesV1;
  retiredPlanId?: string;
  processingRuntime?: BackupAssetsProcessingRuntime;
  onRoutePatch: (patch: Partial<BackupAssetsRouteState>, options?: { replace?: boolean }) => void;
  onReturnOverview: () => void;
}

type BackupAssetsViewport = "desktop" | "intermediate" | "mobile";

type ExportReviewSnapshot = {
  key: string;
  selection: Array<{ ref: AssetRef; logicalBytes: number }>;
};

/** The one guided Start this workspace has sent and not yet seen settle. */
type GuidedDispatch = {
  recoveryPointId: string;
  planId: string;
  /** Plan-only recovery route written over the current entry right before Start was sent. */
  href: string;
  /** Marks that exact history entry, so a later entry showing the same href is never mistaken for it. */
  guard: string;
  /** Auth session the Start was sent in; a later session never inherits its routing. */
  generation: number;
  previousHref: string;
  previousState: unknown;
};

const GUIDED_DISPATCH_STATE_KEY = "xirangGuidedDispatch";
let guidedDispatchSerial = 0;

export function BackupAssetsWorkspace({
  controller,
  retiredPlanId,
  processingRuntime,
  onRoutePatch,
  onReturnOverview,
}: BackupAssetsWorkspaceProps) {
  const { t, i18n } = useTranslation();
  const viewport = useBackupAssetsViewport();
  const online = useBackupAssetsOnline();
  const [overlaySection, setOverlaySection] = useState<BackupAssetsOverlaySection | null>(null);
  const [exportReviewSnapshot, setExportReviewSnapshot] = useState<ExportReviewSnapshot | null>(null);
  const [exportReceipts] = useState(() => new Map<string, Promise<string | null>>());
  const [guidedSelection, setGuidedSelection] = useState<{ entryIds?: readonly string[]; resume?: GuidedResume } | null>(null);
  const [sequentialLayout, setSequentialLayout] = useState(false);
  const [pointFactsOpenFor, setPointFactsOpenFor] = useState<string | null>(null);
  const [inspectorToolsOpen, setInspectorToolsOpen] = useState(false);
  const overlayTriggerRef = useRef<HTMLButtonElement | null>(null);
  const guidedTriggerRef = useRef<HTMLElement | null>(null);
  const guidedPointTriggerRef = useRef<HTMLButtonElement | null>(null);
  const guidedDispatchRef = useRef<GuidedDispatch | null>(null);
  const guidedOpenGenerationRef = useRef(0);
  const mountedRef = useRef(false);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);
  // Mirrors `guidedDispatchRef` for rendering: once Start is sent the dialog offers no way to dismiss it.
  const [guidedDispatching, setGuidedDispatching] = useState(false);
  const exportTriggerRef = useRef<HTMLElement | null>(null);
  const resultsRegionRef = useRef<HTMLElement | null>(null);
  const restorationRegistryRef = useRef<BackupAssetsRestorationRegistry | null>(null);
  const lastRestorationContextRef = useRef<string | null>(null);
  const browseSearchAnchorRef = useRef<Partial<BackupAssetsRouteState> | null>(null);
  const [capturedRecoveryPointId, setCapturedRecoveryPointId] = useState<string | undefined>(() =>
    controller.state.route.view === "browse" && controller.state.route.scope !== "all_retained"
      ? controller.state.route.recoveryPointId
      : undefined
  );
  if (
    controller.state.route.view === "browse" &&
    controller.state.route.scope !== "all_retained" &&
    capturedRecoveryPointId !== controller.state.route.recoveryPointId
  ) {
    setCapturedRecoveryPointId(controller.state.route.recoveryPointId);
  }
  const [restorationAnchor, setRestorationAnchor] = useState<BackupAssetsRestorationAnchor | null>(null);
  const composedSources = controller.composedSources;
  const currentScope = JSON.stringify([composedSources.scopeKey, processingRuntime?.userId, processingRuntime?.role,
    processingRuntime?.authTransitioning, getAuthSessionGeneration()]);
  const [reviewScope, setReviewScope] = useState(currentScope);
  if (reviewScope !== currentScope) {
    setReviewScope(currentScope);
    setExportReviewSnapshot(null);

    setGuidedSelection(null);
  }

  if (restorationRegistryRef.current === null) {
    restorationRegistryRef.current = createBackupAssetsRestorationRegistry();
  }
  const handleRestorationComplete = useCallback(() => setRestorationAnchor(null), []);
  const selectedRepository = useMemo(
    () => findAvailable(controller.repositories.items, controller.state.route.repositoryId),
    [controller.repositories.items, controller.state.route.repositoryId]
  );
  const availableRecoveryPoints = useMemo(
    () => controller.recoveryPoints.items.flatMap((point) => (point.status === "available" ? [point.value] : [])),
    [controller.recoveryPoints.items]
  );
  const selectedAsset = controller.selectedEntry.status === "ready" ? controller.selectedEntry.value : null;
  const selectedRowIndex = selectedAsset
    ? controller.state.result.rows.findIndex(
        (row) =>
          row.ref.recoveryPointId === selectedAsset.ref.recoveryPointId &&
          row.ref.entryId === selectedAsset.ref.entryId
      )
    : -1;
  const selectedCatalog =
    controller.selectedRecoveryPoint?.catalog.status === "available"
      ? controller.selectedRecoveryPoint.catalog.value
      : null;
  const canPreview = Boolean(
    processingRuntime?.token &&
      (processingRuntime.role === "admin" || processingRuntime.role === "operator") &&
      selectedCatalog?.permissions.list &&
      selectedCatalog.contentAvailability.available &&
      controller.selectedRecoveryPoint &&
      controller.selectedRecoveryPoint.capabilities.openSequential
  );
  // Catalog permissions are list-only. The original ticket still requires
  // a fresh asset.download proof and current server-side authorization.
  const canDownload = Boolean(
    canPreview &&
      processingRuntime?.role === "admin" &&
      (selectedCatalog?.permissions.download || selectedRepository?.providerKind === "restic" || selectedRepository?.providerKind === "rclone") &&
      controller.selectedRecoveryPoint?.capabilities.download &&
      selectedAsset?.entryType === "file" &&
      selectedAsset.ref.recoveryPointId === controller.selectedRecoveryPoint.id &&
      selectedAsset.ref.recoveryPointId === controller.state.route.recoveryPointId &&
      selectedAsset.ref.entryId === controller.state.route.entryId
  );
  const canManageFavorite = Boolean(selectedCatalog?.permissions.list);
  const exportSelection = useMemo(() => {
    const rowsByRef = new Map(controller.state.result.rows.map((row) => [assetRefKey(row.ref), row]));
    return [...controller.state.selection.values()].flatMap((ref) => {
      const row = rowsByRef.get(assetRefKey(ref));
      return row ? [{ ref: { ...row.ref }, logicalBytes: row.asset.size, name: row.asset.name }] : [];
    });
  }, [controller.state.result.rows, controller.state.selection]);
  const canExport = Boolean(
    processingRuntime?.role === "admin" &&
      exportSelection.length > 0 &&
      exportSelection.length === controller.state.selection.size
  );
  const point = controller.selectedRecoveryPoint;
  const admission = evaluateRecoveryPointAdmission(selectedRepository, point);
  const {
    rsync,
    limited,
    composedMissingProof,
    sourceOnly,
    overLimit,
    recoveryGenerationId,
  } = admission;
  const owner = processingRuntime?.role === "admin" && !processingRuntime.authTransitioning ? Number(processingRuntime.userId) : 0;
  const controlledRequest = usePendingPlan(owner, "controlled", point?.id ?? "");
  const guidedRequest = usePendingPlan(owner, "guided", point?.id ?? "");
  const isResticOrRclone =
    selectedRepository?.providerKind === "restic" || selectedRepository?.providerKind === "rclone";
  const canConditionalDownloadPoint = Boolean(
    canPreview &&
      processingRuntime?.role === "admin" &&
      (selectedCatalog?.permissions.download || isResticOrRclone) &&
      point?.capabilities.download
  );
  const restoreCapable = Boolean(
    admission.restoreCapable &&
      processingRuntime?.token &&
      !processingRuntime.authTransitioning &&
      processingRuntime.role === "admin"
  );
  // Only the server's explicit "enabled" opens a new restore; following up an earlier one never depends on it.
  const canStartRestore = restoreCapable && point?.recoveryEnabled === true;
  const restoreNote = rsync && point?.recoveryEnabled === false
    ? "disabled"
    : restoreCapable && !canStartRestore
      ? "unknown"
      : rsync && overLimit ? "overLimit" : rsync && (limited || composedMissingProof) ? "noProof" : null;
  const canRecoverRefs = (refs: readonly AssetRef[]) => Boolean(
    canStartRestore && refs.length > 0 &&
      refs.every(
        (ref) => ref.recoveryPointId === controller.selectedRecoveryPoint?.id,
      )
  );
  const canRecoverSelection = canRecoverRefs([...controller.state.selection.values()]);

  // Restore history is an admin read of their own restores; it keeps the exact point (and its task) as filters.
  const historyPoint = processingRuntime?.token && !processingRuntime.authTransitioning &&
    processingRuntime.role === "admin"
    ? controller.selectedRecoveryPoint
    : null;
  const historyTaskId = historyPoint?.lineage.producingTaskId ?? controller.state.route.taskId;
  const pointHistoryHref = historyPoint == null
    ? null
    : historyTaskId === undefined
      ? serializeBackupAssetsRoute({ ...defaultBackupAssetsRouteState("recovery"), recoveryPointId: historyPoint.id })
      : backupAssetsRestoreHref(historyTaskId, historyPoint.id);
  const openGuided = (selection: { entryIds?: readonly string[]; resume?: GuidedResume }, trigger: HTMLElement | null) => {
    guidedTriggerRef.current = trigger;
    guidedDispatchRef.current = null;
    guidedOpenGenerationRef.current = getAuthSessionGeneration();
    setGuidedDispatching(false);
    setGuidedSelection(selection);
  };
  const closeGuided = () => {
    // Once Start is on its way the dialog stays until it settles; a reload still finds the plan.
    if (guidedDispatchRef.current === null) setGuidedSelection(null);
  };
  /**
   * Persists the opaque plan handle before Start is sent. Outside the router on purpose: the form and its
   * Start stay mounted while a reload, or a callback that outlives this view, lands on the read-only lookup.
   * The router's entry state is kept (plus this dispatch's guard), so its later replace stays consistent.
   * Throwing cancels the Start. Returns where a session-expiring 401 on that Start should send the login
   * back to: the Files route it replaced, as long as the browser still shows the plan-only route.
   */
  const recordGuidedDispatch = (planId: string): SessionExpiryReturn => {
    const recoveryPointId = controller.selectedRecoveryPoint?.id;
    if (recoveryPointId === undefined) throw new Error("guided recovery point is no longer selected");
    const href = serializeBackupAssetsRoute({
      ...defaultBackupAssetsRouteState("recovery"), recoveryPointId, planId, guided: true,
    });
    const previousHref = currentBrowserHref();
    const previousState: unknown = window.history.state;
    const guard = `${Date.now().toString(36)}-${++guidedDispatchSerial}`;
    window.history.replaceState(guidedEntryState(previousState, guard), "", href);
    guidedDispatchRef.current = {
      recoveryPointId, planId, href, guard, generation: getAuthSessionGeneration(), previousHref, previousState,
    };
    setGuidedDispatching(true);
    return { at: href, path: previousHref };
  };
  /**
   * Whether the browser still shows the exact entry this mounted workspace wrote for `dispatch`, in the
   * session that sent it. Anything else (unmounted view, user navigation, a router replace, a new or
   * expired session) belongs to someone else and is never rewritten.
   */
  const ownsGuidedEntry = (dispatch: GuidedDispatch) => {
    const entryState: unknown = window.history.state;
    return mountedRef.current &&
      dispatch.generation === getAuthSessionGeneration() &&
      currentBrowserHref() === dispatch.href &&
      entryState !== null && typeof entryState === "object" &&
      (entryState as Record<string, unknown>)[GUIDED_DISPATCH_STATE_KEY] === dispatch.guard;
  };
  /** Drops a handle whose Start provably created nothing, restoring the Files entry only if it still owns it. */
  const releaseGuidedDispatch = (planId: string) => {
    const dispatch = guidedDispatchRef.current;
    if (dispatch === null || dispatch.planId !== planId) return;
    guidedDispatchRef.current = null;
    if (!mountedRef.current) return;
    setGuidedDispatching(false);
    if (ownsGuidedEntry(dispatch)) {
      window.history.replaceState(dispatch.previousState, "", dispatch.previousHref);
    }
  };
  /** Follows a sent Start only while this mounted workspace still owns the entry recorded for it. */
  const routeGuidedOutcome = ({ planId, jobId }: GuidedRecoveryRoute) => {
    const dispatch = guidedDispatchRef.current;
    if (dispatch === null) {
      // A read-only check after an earlier release (for example retiring a split-refused plan)
      // may discover a job that started concurrently.
      const recoveryPointId = controller.selectedRecoveryPoint?.id;
      if (jobId === null || !mountedRef.current || guidedSelection === null ||
        recoveryPointId === undefined || guidedOpenGenerationRef.current !== getAuthSessionGeneration()) return;
      setGuidedSelection(null);
      onRoutePatch({
        page: "recovery", guided: true, recoveryPointId, planId, jobId,
      }, { replace: true });
      return;
    }
    if (dispatch.planId !== planId) return;
    guidedDispatchRef.current = null;
    if (!mountedRef.current) return;
    setGuidedDispatching(false);
    if (!ownsGuidedEntry(dispatch)) return;
    setGuidedSelection(null);
    onRoutePatch({
      page: "recovery", guided: true, recoveryPointId: dispatch.recoveryPointId, planId, jobId: jobId ?? undefined,
    }, { replace: true });
  };
  const openRecovery = (refs: readonly AssetRef[]) => {
    if (!canRecoverRefs(refs)) return;
    openGuided(
      { entryIds: refs.map((ref) => ref.entryId) },
      document.activeElement instanceof HTMLElement ? document.activeElement : null,
    );
  };
  const exportDialogOpen = exportReviewSnapshot !== null || Boolean(controller.state.route.exportJobId);
  const favoriteMembershipComplete =
    controller.overlays.favorites.status === "ready" &&
    controller.overlays.favorites.nextCursor === null;
  const selectedFavorite = selectedAsset
    ? controller.overlays.favorites.items.find(
        (favorite) => assetRefKey(favorite.ref) === assetRefKey(selectedAsset.ref)
      ) ?? null
    : null;
  const favoritePending =
    controller.state.overlay.status === "pending" || controller.state.overlay.status === "reconciling";

  useEffect(() => {
    if (
      selectedAsset &&
      canManageFavorite &&
      controller.overlays.favorites.status === "idle"
    ) {
      controller.actions.loadOverlaySection("favorites");
    }
  }, [
    canManageFavorite,
    controller.actions,
    controller.overlays.favorites.status,
    selectedAsset,
  ]);

  useEffect(() => {
    if (controller.state.route.exportJobId && processingRuntime?.role !== "admin") {
      onRoutePatch({ exportJobId: undefined }, { replace: true });
    }
  }, [controller.state.route.exportJobId, onRoutePatch, processingRuntime?.role]);

  useEffect(() => {
    const route = controller.state.route;
    if (route.view !== "browse" || route.scope === "all_retained") return;
    browseSearchAnchorRef.current = browseSearchReturnPatch(route);
  }, [controller.state.route]);

  const recordResultAnchor = (
    row: BackupAssetResultRow,
    position: Pick<BackupAssetsRestorationAnchor, "index" | "offset">,
    contextKey = restorationContextKey(controller.state.route)
  ) => {
    if (contextKey === null) return;
    restorationRegistryRef.current?.record({
      contextKey,
      ref: row.ref,
      index: position.index,
      offset: position.offset,
    });
    lastRestorationContextRef.current = contextKey;
  };

  const recordAdjacentAnchor = (row: BackupAssetResultRow, index: number) => {
    const contextKey = lastRestorationContextRef.current ?? restorationContextKey(controller.state.route);
    if (contextKey === null) return;
    const previous = restorationRegistryRef.current?.read(contextKey);
    recordResultAnchor(row, { index, offset: previous?.offset ?? 0 }, contextKey);
  };

  const navigateDirectory = (entryId?: string) => {
    controller.actions.detachContent();
    controller.actions.clearSelection();
    const destinationRoute = {
      ...controller.state.route,
      parentEntryId: entryId,
      entryId: undefined,
    };
    const destinationContextKey = restorationContextKey(destinationRoute);
    const recorded = destinationContextKey === null
      ? null
      : restorationRegistryRef.current?.read(destinationContextKey) ?? null;
    lastRestorationContextRef.current = destinationContextKey;
    setRestorationAnchor(recorded);
    onRoutePatch({ parentEntryId: entryId, entryId: undefined });
  };

  const closeInspector = () => {
    const { recoveryPointId, entryId } = controller.state.route;
    const openRef = selectedAsset?.ref ?? (recoveryPointId && entryId ? { recoveryPointId, entryId } : null);
    const contextKey = lastRestorationContextRef.current;
    const recorded = contextKey === null ? null : restorationRegistryRef.current?.read(contextKey) ?? null;
    const exactRecorded =
      openRef && recorded && assetRefKey(recorded.ref) === assetRefKey(openRef) ? recorded : null;
    const fallbackContextKey = restorationContextKey(controller.state.route);
    const fallback =
      openRef && fallbackContextKey
        ? {
            contextKey: fallbackContextKey,
            ref: openRef,
            index: Math.max(0, selectedRowIndex),
            offset: 0,
          }
        : null;
    setRestorationAnchor(exactRecorded ?? fallback);
    onRoutePatch({ entryId: undefined });
  };

  const repositoryLifecycleView = controller.state.route.view === "repositories";
  if (repositoryLifecycleView && (controller.repositories.status === "blocked" || controller.repositories.status === "error")) {
    return (
      <div className="min-h-[24rem] py-4">
        <InlineAlert tone="warning">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>{t(controller.repositories.error?.translationKey ?? "backupAssets.errors.unknown")}</span>
            {controller.repositories.error?.action === "return_overview" ? (
              <Button variant="outline" size="sm" onClick={onReturnOverview}>
                {t("backupAssets.actions.returnOverview")}
              </Button>
            ) : null}
            {controller.repositories.error?.code === "feature_disabled" && processingRuntime?.role === "admin" ? (
              <Button variant="outline" size="sm" asChild>
                <Link to={BACKUP_ASSETS_STATUS_HREF}>
                  {t("backupAssets.service.open")}
                </Link>
              </Button>
            ) : null}
          </div>
        </InlineAlert>
      </div>
    );
  }
  if (repositoryLifecycleView && (controller.repositories.status === "loading" || controller.repositories.status === "idle")) {
    return <LoadingState title={t("backupAssets.context.loadingRepositories")} rows={6} />;
  }
  if (repositoryLifecycleView) {
    const refreshLifecycle = () => {
      controller.actions.refreshRepositories();
      controller.actions.refreshRecoveryPoints();
    };
    return (
      <div className="space-y-0">
        <Suspense fallback={<LoadingState title={t("backupAssets.context.loadingRepositories")} rows={6} />}>
          <LazyRepositoryManagementPanel
            repositories={controller.repositories.items}
            selectedRepositoryId={controller.state.route.repositoryId}
            viewport={viewport}
            onBrowse={(repositoryId) => onRoutePatch({ view: "browse", repositoryId })}
            runtime={processingRuntime}
            onRefresh={refreshLifecycle}
          />
          <LazyRetentionPolicyPanel
            repositories={controller.repositories.items}
            recoveryPoints={controller.recoveryPoints.items}
            selectedRepositoryId={controller.state.route.repositoryId}
            selectedRecoveryPointId={controller.state.route.recoveryPointId}
            onSelectRepository={(repositoryId) => onRoutePatch({ view: "repositories", repositoryId })}
            runtime={processingRuntime}
            onRefresh={refreshLifecycle}
          />
        </Suspense>
      </div>
    );
  }

  const contextPanel = (
    <>
      <AssetContextPanel
        route={controller.state.route}
        repositories={controller.repositories}
        recoveryPoints={controller.recoveryPoints}
        selectedRepository={selectedRepository}
        selectedRecoveryPoint={controller.selectedRecoveryPoint}
        directoryRows={controller.state.route.view === "browse" ? controller.state.result.rows : []}
        overlayCounts={{
          savedSearches: controller.overlays.savedSearches.items.length,
          favorites: controller.overlays.favorites.items.length,
          tags: controller.overlays.tags.items.length,
          recent: controller.overlays.recent.items.length,
        }}
        onRoutePatch={onRoutePatch}
        onOverlaySectionChange={(section, trigger) => {
          overlayTriggerRef.current = trigger;
          setOverlaySection(section);
          controller.actions.loadOverlaySection(section);
        }}
      />
    </>
  );

  const entryFailed = controller.state.route.entryId !== undefined &&
    (controller.selectedEntry.status === "blocked" || controller.selectedEntry.status === "error");
  const inspector =
    selectedAsset && controller.selectedRecoveryPoint ? (
      <AssetInspector
        asset={selectedAsset}
        recoveryPoint={controller.selectedRecoveryPoint}
        activeTab={controller.state.route.inspectorTab}
        canManageFavorite={canManageFavorite}
        favoriteState={favoriteMembershipComplete ? selectedFavorite?.state ?? null : undefined}
        favoritePending={favoritePending}
        canRecover={!retiredPlanId && canRecoverRefs([selectedAsset.ref])}
        focusTitle={sequentialLayout}
        onToggleFavorite={() => controller.actions.toggleFavorite(selectedAsset.ref, selectedAsset.name)}
        onRecover={() => openRecovery([selectedAsset.ref])}
        preview={
          <AssetPreview
            asset={selectedAsset}
            resource={controller.content}
            canPreview={canPreview}
            canDownload={canDownload}
            canRetryPreview={controller.canRetryPreview}
            processingRuntime={processingRuntime}
            archiveContentAvailable={Boolean(
              selectedCatalog?.contentAvailability.available &&
                controller.selectedRecoveryPoint.capabilities.download
            )}
            archiveDownloadAllowed={Boolean(selectedCatalog?.permissions.download)}
            online={online}
            onLoadExactPreview={controller.actions.loadExactPreview}
            onRetry={controller.actions.retryPreview}
            onRenew={controller.actions.renewPreview}
            onPrepareDownload={controller.actions.prepareDownload}
            onDetach={controller.actions.detachContent}
          />
        }
        metadataDownload={canDownload ? (
          <AssetMetadataDownload
            asset={selectedAsset}
            resource={controller.content}
            onPrepareDownload={controller.actions.prepareDownload}
          />
        ) : undefined}
        evidence={
          <AssetEvidence
            mode="evidence"
            recoveryPoints={availableRecoveryPoints}
            selectedRecoveryPoint={controller.selectedRecoveryPoint}
            evidence={controller.evidence}
            diff={controller.diff}
            onCompare={controller.actions.compareRecoveryPoints}
          />
        }
        diff={
          <AssetEvidence
            mode="diff"
            recoveryPoints={availableRecoveryPoints}
            selectedRecoveryPoint={controller.selectedRecoveryPoint}
            evidence={controller.evidence}
            diff={controller.diff}
            onCompare={controller.actions.compareRecoveryPoints}
          />
        }
        onTabChange={(inspectorTab) => onRoutePatch({ inspectorTab })}
        onPrevious={() =>
          openAdjacentResult(controller, selectedRowIndex - 1, onRoutePatch, recordAdjacentAnchor)
        }
        onNext={() => openAdjacentResult(controller, selectedRowIndex + 1, onRoutePatch, recordAdjacentAnchor)}
        hasPrevious={selectedRowIndex > 0}
        hasNext={selectedRowIndex >= 0 && selectedRowIndex < controller.state.result.rows.length - 1}
        onClose={closeInspector}
        token={processingRuntime && !processingRuntime.authTransitioning &&
          (processingRuntime.role === "admin" || processingRuntime.role === "operator") ? processingRuntime.token : null}
        versionOwnerKey={JSON.stringify([processingRuntime?.role, processingRuntime?.authTransitioning, controller.state.route])}
        onOpenVersion={(version) =>
          onRoutePatch({
            view: "browse",
            scope: "current",
            savedSearchId: undefined,
            nodeId: undefined,
            backupSetId: undefined,
            repositoryId: undefined,
            taskId: undefined,
            recoveryPointId: version.ref.recoveryPointId,
            parentEntryId: version.parentRef?.entryId,
            entryId: version.ref.entryId,
            inspectorTab: "versions",
          })
        }
      />
    ) : entryFailed ? (
      <div className="flex items-start gap-2 p-3">
        <InlineAlert tone={controller.selectedEntry.status === "blocked" ? "warning" : "critical"} className="min-w-0 flex-1">
          {t(controller.selectedEntry.error?.translationKey ?? "backupAssets.errors.unknown")}
        </InlineAlert>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="touch-target size-11 shrink-0 lg:size-8"
          aria-label={t("backupAssets.actions.closeInspector")}
          title={t("backupAssets.actions.closeInspector")}
          onClick={closeInspector}
        >
          <X className="size-4" aria-hidden />
        </Button>
      </div>
    ) : null;
  /** Opens a hit at its own recovery point. Asked for versions, even a directory opens as an entry, on that tab. */
  const openSearchHit = (row: BackupAssetResultRow, versions: boolean) => {
    const browseInto = row.asset.entryType === "directory" && !versions;
    const unverifiedSource =
      controller.state.route.savedSearchId !== undefined ||
      controller.state.route.scope === "all_retained" ||
      row.ref.recoveryPointId !== controller.selectedRecoveryPoint?.id;
    onRoutePatch({
      view: "browse",
      scope: "current",
      ...(unverifiedSource
        ? { nodeId: undefined, backupSetId: undefined, repositoryId: undefined, taskId: undefined }
        : {}),
      recoveryPointId: row.ref.recoveryPointId,
      parentEntryId: browseInto
        ? row.ref.entryId
        : row.asset.parentRef?.recoveryPointId === row.ref.recoveryPointId
          ? row.asset.parentRef.entryId
          : undefined,
      entryId: browseInto ? undefined : row.ref.entryId,
      ...(versions ? { inspectorTab: "versions" as const } : {}),
    });
    if (browseInto) {
      controller.actions.detachContent();
      controller.actions.clearSelection();
    }
  };
  const workspaceTools = (
    <>
      <ContextDialog triggerLabel={t("backupAssets.actions.openContext")} title={t("backupAssets.regions.context")}>
        {contextPanel}
      </ContextDialog>
      <span aria-hidden className="mx-1 h-4 w-px shrink-0 bg-border max-sm:hidden" />
      <div
        role="group"
        aria-label={t("backupAssets.context.personalViews")}
        className="flex shrink-0 items-center gap-1 max-sm:min-w-0 max-sm:shrink max-sm:grow max-sm:basis-60 max-sm:flex-wrap"
      >
        <span aria-hidden className="hidden px-1 text-mini font-medium uppercase tracking-wide text-muted-foreground xl:inline">
          {t("backupAssets.context.personalViews")}
        </span>
        {(["saved", "favorites", "tags", "recent"] as const).map((section) => (
          <Button
            key={section}
            type="button"
            variant="ghost"
            size="sm"
            className="touch-target min-h-11 shrink-0 lg:min-h-8"
            aria-label={`${t(`backupAssets.context.${section === "saved" ? "savedSearches" : section}`)} ${overlaySectionCount(controller, section)}`}
            onClick={(event) => {
              overlayTriggerRef.current = event.currentTarget;
              setOverlaySection(section);
              controller.actions.loadOverlaySection(section);
            }}
          >
            {t(`backupAssets.context.${section === "saved" ? "savedSearches" : section}`)}
          </Button>
        ))}
      </div>
      {processingRuntime?.token && processingRuntime.role === "admin" ? (
        <>
          <span aria-hidden className="mx-1 h-4 w-px shrink-0 bg-border max-sm:hidden" />
          <ProcessingCoverageDialog
            runtime={processingRuntime}
            className="touch-target min-h-11 shrink-0 lg:min-h-8"
          />
        </>
      ) : null}
    </>
  );
  // On a phone the results come first: these tools fold into the search row while there is one to fold into.
  const foldTools = viewport === "mobile" && inspector === null && !controller.semanticIssue && !controller.filterIssue;
  const browser = (
    <section
      ref={resultsRegionRef}
      tabIndex={-1}
      aria-label={t("backupAssets.regions.results")}
      className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden"
    >
      {controller.semanticIssue ? (
        <RecoveryPointBlockedState
          issue={controller.semanticIssue}
          recoveryPoint={controller.selectedRecoveryPoint}
          onReturn={() => onRoutePatch({ recoveryPointId: undefined, parentEntryId: undefined, entryId: undefined })}
        />
      ) : controller.filterIssue ? (
        <FilterBlockedState issue={controller.filterIssue} onClear={() => onRoutePatch(controller.filterIssue?.patch ?? {})} />
      ) : (
        <AssetBrowser
          state={controller.state}
          onRoutePatch={(patch) => {
            const route = controller.state.route;
            if (route.view === "browse" && route.scope !== "all_retained") {
              browseSearchAnchorRef.current = browseSearchReturnPatch(route);
            }
            onRoutePatch(patch);
          }}
          onNavigateDirectory={navigateDirectory}
          onSearch={(query, scope) => {
            const route = controller.state.route;
            if (route.view === "browse" && route.scope !== "all_retained") {
              browseSearchAnchorRef.current = browseSearchReturnPatch(route);
            }
            const normalized = query.trim();
            if (normalized === "") {
              if (controller.state.submittedSearchQuery !== null || route.view === "search") {
                controller.actions.clearSearch();
                onRoutePatch(browseSearchAnchorRef.current ?? browseSearchFallbackPatch(route));
              } else {
                controller.actions.setSearchDraft("");
              }
              return;
            }
            const sameTemporary =
              route.view === "search" &&
              route.scope === scope &&
              route.savedSearchId === undefined;
            controller.actions.executeSearch(normalized, scope);
            if (!sameTemporary) {
              onRoutePatch(temporarySearchRoutePatch(route, scope, browseSearchAnchorRef.current));
            }
          }}
          onSearchDraftChange={controller.actions.setSearchDraft}
          canSearchCurrent={
            controller.state.route.recoveryPointId !== undefined || capturedRecoveryPointId !== undefined
          }
          onToggleSelection={controller.actions.toggleSelection}
          onClearSelection={controller.actions.clearSelection}
          canExport={canExport}
          canRecover={!retiredPlanId && canRecoverSelection}
          onExport={() => {
            const selection = exportSelection.map((item) => ({
              ref: { recoveryPointId: item.ref.recoveryPointId, entryId: item.ref.entryId },
              logicalBytes: Number.isSafeInteger(item.logicalBytes) && item.logicalBytes >= 0 ? item.logicalBytes : 0,
            }));
            exportTriggerRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
            const key = `${getAuthSessionGeneration()}:${selection.map((item) => assetRefKey(item.ref)).sort().join(",")}`;
            setExportReviewSnapshot({ key, selection });
          }}
          onRecover={() => openRecovery([...controller.state.selection.values()])}
          mobileTools={foldTools ? (
            <div className="flex min-w-0 flex-wrap items-center gap-1">{workspaceTools}</div>
          ) : undefined}
          onOpenVersions={(row, position) => {
            recordResultAnchor(row, position);
            openSearchHit(row, true);
          }}
          onOpen={(row, position) => {
            recordResultAnchor(row, position);
            if (row.source === "search") {
              openSearchHit(row, false);
              return;
            }
            if (row.asset.entryType === "directory") {
              navigateDirectory(row.ref.entryId);
              return;
            }
            onRoutePatch({ entryId: row.ref.entryId });
          }}
          onLoadMore={controller.actions.loadMore}
          onRefreshResults={controller.actions.refreshResults}
          restorationAnchor={restorationAnchor}
          onRestorationComplete={handleRestorationComplete}
        />
      )}
    </section>
  );

  // Let source details grow with the page while keeping room for file rows and actions.
  const mobileWithSources = viewport === "mobile" && composedSources.applicable;

  const pointHeadline = point && selectedRepository ? (
    <>
      <span className="font-medium">{rsync ? "Rsync" : selectedRepository.providerKind} · {t(point.semantics === "mutable_head" ? "backupAssets.pointFacts.current" : "backupAssets.pointFacts.history")}</span>
      {point.semantics === "xirang_manifest" ? (
        <> · {t("backupAssets.pointFacts.size", { count: point.entryCount, size: formatBytes(point.logicalBytes) })}</>
      ) : null}
    </>
  ) : null;
  const pointFacts = point ? (
    <>
      <p className={limited && rsync ? "text-[hsl(var(--warning-text))]" : "text-muted-foreground"}>
        {isResticOrRclone
          ? [
              t("backupAssets.pointFacts.engineNoManagedRestore"),
              ...(processingRuntime?.role === "admin"
                ? [
                    t(
                      canConditionalDownloadPoint
                        ? "backupAssets.pointFacts.adminConditionalDownload"
                        : canPreview
                          ? "backupAssets.pointFacts.adminPreviewOnly"
                          : "backupAssets.pointFacts.adminBrowseOnly"
                    ),
                    t("backupAssets.pointFacts.adminExportSeparate"),
                  ]
                : processingRuntime?.role === "operator"
                  ? [
                      t(
                        canPreview
                          ? "backupAssets.pointFacts.operatorPreviewOnly"
                          : "backupAssets.pointFacts.operatorBrowseOnly"
                      ),
                    ]
                  : []),
            ].join(i18n.language.startsWith("zh") ? "" : " ")
          : !rsync ? t("backupAssets.pointFacts.native") : limited || composedMissingProof
            ? t("backupAssets.pointFacts.missing") : point.semantics !== "xirang_manifest"
            ? t("backupAssets.pointFacts.online")
            : t(point.sourceProofStored ? "backupAssets.pointFacts.stored" : "backupAssets.pointFacts.unknown")}
        {limited && sourceOnly ? t("backupAssets.pointFacts.sameNode") : null}
      </p>
      {point.composedSource && composedSources.status === "ready" && composedSources.sources.length > 0 ? (
        <p>{t("backupAssets.pointFacts.inventory", { sources: [...new Set(composedSources.sources.map((s) => t(`composedSources.kind.${s.kind}`)))].join(", ") })}</p>
      ) : null}
      {restoreNote === "disabled" ? <p>{t("backupAssets.pointFacts.disabled")}</p> : null}
      {restoreNote === "unknown" ? (
        <p className="text-[hsl(var(--warning-text))]">{t("backupAssets.pointFacts.restoreUnknown")}</p>
      ) : null}
      {rsync && overLimit ? <p className="text-[hsl(var(--warning-text))]">{t("backupAssets.pointFacts.reduce")}</p> : null}
    </>
  ) : null;
  const pointLimits = point ? (
    <>
      {rsync && point.recoveryMaxItems && point.recoveryMaxBytes ? (
        <p>{t("backupAssets.pointFacts.limits", { items: point.recoveryMaxItems, size: point.recoveryMaxBytes % (2 ** 30) === 0
          ? `${point.recoveryMaxBytes / (2 ** 30)} GiB` : formatBytes(point.recoveryMaxBytes) })}</p>
      ) : null}
      <p>{t("backupAssets.pointFacts.access")}</p>
    </>
  ) : null;
  // An earlier request stays reachable whatever the switch says now; only a capable point can carry it on.
  const pointReceipts = (controlledRequest && (!retiredPlanId || !canStartRestore)) || (guidedRequest && !guidedSelection) ? (
    <>
      {controlledRequest && (!retiredPlanId || !canStartRestore) ? (
        <Suspense fallback={null}><LazyPlanReceipt item={controlledRequest} /></Suspense>
      ) : null}
      {guidedRequest && !guidedSelection ? (
        <Suspense fallback={null}>
          <LazyPlanReceipt
            item={guidedRequest}
            onResume={restoreCapable
              ? (resume) => openGuided(
                { resume, entryIds: resume.request.entryIds },
                document.activeElement instanceof HTMLElement ? document.activeElement : null,
              )
              : undefined}
          />
        </Suspense>
      ) : null}
    </>
  ) : null;
  const pointReplacement = point && selectedRepository && retiredPlanId && canStartRestore && recoveryGenerationId ? (
    <Suspense fallback={<LoadingState title={t("backupAssets.recovery.replan.review")} rows={1} />}>
      <LazyControlledReplacement key={`${retiredPlanId}:${point.id}:${recoveryGenerationId}`}
        planId={retiredPlanId} pointId={point.id} repositoryId={selectedRepository.id}
        generationId={recoveryGenerationId} selection={controller.state.selection} />
    </Suspense>
  ) : null;
  const pointRestore = !retiredPlanId && restoreCapable && (guidedRequest || (canStartRestore && !overLimit)) ? (
    <Button
      ref={guidedPointTriggerRef}
      type="button"
      size={viewport === "mobile" ? "sm" : "default"}
      className="touch-target h-auto min-h-11 max-w-full whitespace-normal text-left sm:min-h-9"
      onClick={(event) => openGuided({}, event.currentTarget)}
    >
      <ArchiveRestore className="size-4 shrink-0" aria-hidden />
      {t(guidedRequest ? "backupAssets.recovery.replan.viewRequest" : "backupAssets.guided.restorePoint")}
    </Button>
  ) : null;
  const pointHistory = pointHistoryHref !== null ? (
    <Button variant="ghost" size="sm" className="touch-target min-h-11 shrink-0 lg:min-h-8" asChild>
      <Link to={pointHistoryHref}>
        <History className="size-4 shrink-0" aria-hidden />
        {t("recoveryHistory.pointHistory")}
      </Link>
    </Button>
  ) : null;
  const pointFactsOpen = point !== null && pointFactsOpenFor === point.id;
  // Names the viewer already has on screen; kept in memory and only handed to the open restore form.
  const guidedEntryNames = guidedSelection === null ? undefined : new Map(
    [...controller.state.result.rows.map((row) => row.asset), ...(selectedAsset ? [selectedAsset] : [])]
      .filter((asset) => asset.ref.recoveryPointId === point?.id)
      .map((asset) => [asset.ref.entryId, asset.name] as const),
  );

  return (
    <>
      {point && selectedRepository ? viewport === "mobile" ? (
        <section aria-label={t("backupAssets.pointFacts.details")} className="flex flex-wrap items-center gap-x-2 border-b border-border px-3 text-sm">
          <button
            type="button"
            aria-expanded={pointFactsOpen}
            aria-controls="backup-point-facts"
            className="touch-target flex min-h-11 min-w-0 flex-1 items-center gap-1.5 rounded-sm text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
            onClick={() => setPointFactsOpenFor(pointFactsOpen ? null : point.id)}
          >
            <ChevronRight className={cn("size-4 shrink-0 text-muted-foreground", pointFactsOpen && "rotate-90")} aria-hidden />
            <span className="min-w-0 truncate">{pointHeadline}</span>
            {restoreNote ? (
              <span className="shrink-0 text-xs text-[hsl(var(--warning-text))]">{t(`backupAssets.pointFacts.note.${restoreNote}`)}</span>
            ) : null}
          </button>
          {pointRestore}
          <div id="backup-point-facts" hidden={!pointFactsOpen} className="basis-full space-y-1 pb-2">
            {pointFacts}
            <div className="text-xs text-muted-foreground">{pointLimits}</div>
            {pointHistory}
          </div>
          {pointReceipts || pointReplacement ? (
            <div className="grid min-w-0 basis-full gap-2 pb-2">{pointReceipts}{pointReplacement}</div>
          ) : null}
        </section>
      ) : (
        <section aria-label={t("backupAssets.pointFacts.details")} className="flex flex-wrap items-center gap-x-3 border-b border-border px-3 py-1.5 text-sm">
          <div className="min-w-0 w-80 flex-auto">
            {pointHeadline}
            {pointFacts}
            <details key={point.id} open={overLimit || undefined} className="text-xs text-muted-foreground">
              <summary className="cursor-pointer py-1">{t("backupAssets.pointFacts.details")}</summary>
              {pointLimits}
            </details>
          </div>
          <div className="flex flex-wrap items-center gap-1">
            {pointReceipts}
            {pointReplacement}
            {pointRestore}
            {pointHistory}
          </div>
        </section>
      ) : null}
      <div
        data-testid="backup-assets-workspace"
        data-viewport={viewport}
        className={viewport === "mobile"
          ? "flex min-h-[20rem] flex-col overflow-hidden border-b border-border"
          : "flex min-h-[36rem] flex-col overflow-hidden border-b border-border"}
        style={{
          height: mobileWithSources ? undefined : viewport === "mobile"
            ? "calc(100dvh - 20.5rem)"
            : "calc(100dvh - 14.25rem)",
        }}
      >

        {foldTools ? null : viewport === "mobile" ? (
          <div className="shrink-0 border-b border-border px-2">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="touch-target min-h-11"
              aria-expanded={inspectorToolsOpen}
              aria-controls="backup-inspector-tools"
              onClick={() => setInspectorToolsOpen((open) => !open)}
            >
              <SlidersHorizontal className="size-4" aria-hidden />
              {t("backupAssets.search.moreTools")}
            </Button>
            <div
              id="backup-inspector-tools"
              className={cn("min-w-0 flex-wrap items-center gap-1 pb-1", inspectorToolsOpen ? "flex" : "hidden")}
            >
              {workspaceTools}
            </div>
          </div>
        ) : (
          <div className="flex min-h-11 shrink-0 items-center gap-1 overflow-x-auto border-b border-border px-2 lg:min-h-10">
            {workspaceTools}
            {controller.selectedRecoveryPoint?.producingNodeName ? (
              <span
                className="ml-auto hidden min-w-0 truncate px-2 text-xs text-muted-foreground sm:inline"
                title={controller.selectedRecoveryPoint.producingNodeName}
              >
                {controller.selectedRecoveryPoint.producingNodeName}
              </span>
            ) : null}
          </div>
        )}
        {composedSources.applicable ? (
          <ComposedSourcePicker
            filter={{
              ...composedSources,
              select: (sourceId) => {
                controller.actions.detachContent();
                controller.actions.clearSelection();
                lastRestorationContextRef.current = null;
                setRestorationAnchor(null);
                composedSources.select(sourceId);
              },
            }}
            canRecover={canStartRestore}
          />
        ) : null}
        <div
          className="flex min-h-0 flex-1 flex-col"
          style={mobileWithSources ? { minHeight: "max(30rem, calc(100dvh - 20.5rem))" } : undefined}
        >
          <BackupFileSplitPane
            browser={browser}
            preview={
              <aside
                aria-label={t("backupAssets.regions.inspector")}
                data-testid={viewport === "mobile" ? "backup-assets-mobile-inspector" : undefined}
                className="flex h-full min-h-0 flex-col overflow-hidden"
              >
                {inspector}
              </aside>
            }
            previewActive={inspector !== null}
            onBack={closeInspector}
            onSequentialChange={setSequentialLayout}
          />
        </div>
      </div>
      <AssetOverlays
        section={overlaySection}
        savedSearches={controller.overlays.savedSearches}
        favorites={controller.overlays.favorites}
        tags={controller.overlays.tags}
        recent={controller.overlays.recent}
        pending={controller.state.overlay.status === "pending" || controller.state.overlay.status === "reconciling"}
        error={controller.overlayError}
        canSaveCurrent={controller.state.route.view === "search" && (controller.state.submittedSearchQuery ?? controller.state.searchDraft).trim() !== ""}
        selectedRef={selectedAssetRef(controller)}
        onClose={() => {
          setOverlaySection(null);
          queueMicrotask(() => overlayTriggerRef.current?.focus());
        }}
        onCreateSaved={controller.actions.createSavedSearch}
        onUpdateSaved={controller.actions.updateSavedSearch}
        onDeleteSaved={(savedSearch) => {
          if (controller.state.route.savedSearchId === savedSearch.id) {
            controller.actions.clearSearch();
            onRoutePatch(browseSearchAnchorRef.current ?? browseSearchFallbackPatch(controller.state.route));
          }
          controller.actions.deleteSavedSearch(savedSearch);
        }}
        onExecuteSaved={(savedSearchId) => {
          setOverlaySection(null);
          if (controller.state.route.savedSearchId === savedSearchId) {
            controller.actions.refreshResults();
            return;
          }
          onRoutePatch({ savedSearchId });
        }}
        onToggleFavorite={controller.actions.toggleFavorite}
        onCreateTag={controller.actions.createTag}
        onUpdateTag={controller.actions.updateTag}
        onDeleteTag={controller.actions.deleteTag}
        onAssignTag={controller.actions.assignTag}
        onClearRecent={controller.actions.clearRecent}
        onOpenRef={(ref) => {
          setOverlaySection(null);
          lastRestorationContextRef.current = null;
          setRestorationAnchor(null);
          onRoutePatch({
            view: "browse",
            nodeId: undefined,
            backupSetId: undefined,
            repositoryId: undefined,
            taskId: undefined,
            recoveryPointId: ref.recoveryPointId,
            parentEntryId: undefined,
            entryId: ref.entryId,
            scope: "current",
          });
        }}
      />

      {restoreCapable && guidedSelection !== null &&
        (canStartRestore || guidedSelection.resume || guidedRequest || guidedDispatching) && controller.selectedRecoveryPoint && selectedRepository && recoveryGenerationId ? (
        <Dialog open onOpenChange={(open) => { if (!open) closeGuided(); }}>
          <DialogContent
            size="lg"
            className="flex max-h-[90dvh] flex-col"
            onEscapeKeyDown={(event) => {
              if (!vetoGuidedStepUpEscape(event) && guidedDispatchRef.current !== null) event.preventDefault();
            }}
            onInteractOutside={(event) => { if (guidedDispatchRef.current !== null) event.preventDefault(); }}
            onCloseAutoFocus={(event) => {
              event.preventDefault();
              const trigger = guidedTriggerRef.current;
              if (trigger?.isConnected) trigger.focus();
              else (guidedPointTriggerRef.current ?? resultsRegionRef.current)?.focus();
            }}
          >
            <DialogHeader className="pr-12">
              <DialogTitle>{t("backupAssets.guided.formTitle")}</DialogTitle>
              <DialogDescription>{t("backupAssets.guided.formIntro")}</DialogDescription>
            </DialogHeader>
            {guidedDispatching ? null : <DialogCloseButton />}
            <DialogBody className="flex min-h-0 flex-col overflow-auto px-0 py-0">
              <Suspense fallback={<LoadingState title={t("backupAssets.guided.formTitle")} rows={4} />}>
                <LazyGuidedRecoveryForm
                  repositoryId={selectedRepository.id}
                  recoveryPointId={controller.selectedRecoveryPoint.id}
                  generationId={recoveryGenerationId}
                  recoveryPointLabel={t("backupAssets.guided.pointLabel", {
                    name: controller.selectedRecoveryPoint.producingTaskName || selectedRepository.displayName,
                    date: formatBackupTime(controller.selectedRecoveryPoint.capturedAt ?? controller.selectedRecoveryPoint.createdAt),
                  })}
                  sourceOnlyNodeId={sourceOnly ? controller.selectedRecoveryPoint.producingNodeId : undefined}
                  composedSource={controller.selectedRecoveryPoint.composedSource ? true : undefined}
                  entryIds={guidedSelection.entryIds}
                  entryNames={guidedEntryNames}
                  resume={guidedSelection.resume}
                  onCancel={closeGuided}
                  onBeforeDispatch={recordGuidedDispatch}
                  onDispatchRejected={releaseGuidedDispatch}
                  onRouteChange={routeGuidedOutcome}
                />
              </Suspense>
            </DialogBody>
          </DialogContent>
        </Dialog>
      ) : null}
      {processingRuntime?.role === "admin" ? (
        <Dialog open={exportDialogOpen} onOpenChange={(nextOpen) => {
          if (!nextOpen) {
            setExportReviewSnapshot(null);
            if (controller.state.route.exportJobId) {
              onRoutePatch({ exportJobId: undefined }, { replace: true });
            }
          }
        }}>
          <DialogContent
            size="lg"
            aria-label={t("backupAssets.export.title")}
            aria-describedby={undefined}
            onCloseAutoFocus={(event) => {
              event.preventDefault();
              const trigger = exportTriggerRef.current;
              if (trigger?.isConnected) trigger.focus();
              else resultsRegionRef.current?.focus();
            }}
          >
            <DialogHeader className="sr-only">
              <DialogTitle>{t("backupAssets.export.title")}</DialogTitle>
            </DialogHeader>
            <Suspense fallback={<LoadingState title={t("backupAssets.export.title")} rows={5} />}>
              <LazyExportJobPanel
                open={exportDialogOpen}
                selection={exportReviewSnapshot?.selection ?? exportSelection}
                currentSelection={exportSelection}
                receiptKey={exportReviewSnapshot?.key}
                receipts={exportReceipts}
                exportJobId={controller.state.route.exportJobId}
                runtime={processingRuntime}
                onRouteChange={(exportJobId, options) => {
                  setExportReviewSnapshot(null);
                  onRoutePatch({ exportJobId: exportJobId ?? undefined }, options);
                }}
                onDismiss={() => {
                  setExportReviewSnapshot(null);
                  if (controller.state.route.exportJobId) onRoutePatch({ exportJobId: undefined }, { replace: true });
                }}
              />
            </Suspense>
          </DialogContent>
        </Dialog>
      ) : null}
    </>
  );
}

function openAdjacentResult(
  controller: BackupAssetsController,
  index: number,
  onRoutePatch: (patch: Partial<BackupAssetsRouteState>) => void,
  onBeforeOpen: (row: BackupAssetResultRow, index: number) => void
) {
  const row = controller.state.result.rows[index];
  if (!row) return;
  onBeforeOpen(row, index);
  onRoutePatch({ recoveryPointId: row.ref.recoveryPointId, entryId: row.ref.entryId });
}

function selectedAssetRef(controller: BackupAssetsController) {
  if (controller.state.selection.size === 1) return controller.state.selection.values().next().value ?? null;
  const { recoveryPointId, entryId } = controller.state.route;
  return recoveryPointId && entryId ? { recoveryPointId, entryId } : null;
}

function overlaySectionCount(controller: BackupAssetsController, section: BackupAssetsOverlaySection): number {
  if (section === "saved") return controller.overlays.savedSearches.items.length;
  return controller.overlays[section].items.length;
}

function restorationContextKey(route: BackupAssetsRouteState): string | null {
  const parts = [route.repositoryId, route.recoveryPointId, route.parentEntryId, route.savedSearchId].filter(
    (value): value is string => value !== undefined
  );
  return parts.length === 0 ? null : parts.join(":");
}

function browseSearchReturnPatch(route: BackupAssetsRouteState): Partial<BackupAssetsRouteState> {
  return {
    view: "browse",
    scope: "current",
    nodeId: route.nodeId,
    backupSetId: route.backupSetId,
    repositoryId: route.repositoryId,
    taskId: route.taskId,
    recoveryPointId: route.recoveryPointId,
    parentEntryId: route.parentEntryId,
    entryId: route.entryId,
    layout: route.layout,
    types: [...route.types],
    tagId: route.tagId,
    favoriteOnly: route.favoriteOnly,
    sort: route.sort,
    direction: route.direction,
    inspectorTab: route.inspectorTab,
  };
}

function browseSearchFallbackPatch(route: BackupAssetsRouteState): Partial<BackupAssetsRouteState> {
  return {
    view: "browse",
    scope: "current",
    nodeId: route.nodeId,
    backupSetId: route.backupSetId,
    repositoryId: route.repositoryId,
    taskId: route.taskId,
    recoveryPointId: undefined,
    parentEntryId: undefined,
    entryId: undefined,
    types: [],
    tagId: undefined,
    favoriteOnly: false,
    sort: "name",
    direction: "asc",
  };
}

function temporarySearchRoutePatch(
  route: BackupAssetsRouteState,
  scope: BackupAssetsScope,
  captured: Partial<BackupAssetsRouteState> | null,
): Partial<BackupAssetsRouteState> {
  const restoreCurrentSource =
    scope === "current" &&
    (route.scope === "all_retained" || route.savedSearchId !== undefined) &&
    captured !== null;
  return {
    view: "search",
    scope,
    savedSearchId: undefined,
    ...(restoreCurrentSource
      ? {
          nodeId: captured.nodeId,
          backupSetId: captured.backupSetId,
          repositoryId: captured.repositoryId,
          taskId: captured.taskId,
          recoveryPointId: captured.recoveryPointId,
        }
      : {}),
  };
}

function ContextDialog({
  triggerLabel,
  title,
  children,
}: {
  triggerLabel: string;
  title: string;
  children: ReactNode;
}) {
  return (
    <Dialog>
      <DialogTrigger asChild>
        <Button variant="ghost" size="sm" className="touch-target min-h-11 lg:min-h-8" aria-label={triggerLabel}>
          <FolderTree className="size-4" aria-hidden />
          <span className="hidden sm:inline">{triggerLabel}</span>
        </Button>
      </DialogTrigger>
      <DialogContent size="sm" aria-label={title} aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogCloseButton aria-label={title} />
        </DialogHeader>
        <DialogBody className="max-h-[70dvh] overflow-y-auto p-0">{children}</DialogBody>
      </DialogContent>
    </Dialog>
  );
}

function RecoveryPointBlockedState({
  issue,
  recoveryPoint,
  onReturn,
}: {
  issue: NonNullable<BackupAssetsController["semanticIssue"]>;
  recoveryPoint: BackupAssetsController["selectedRecoveryPoint"];
  onReturn: () => void;
}) {
  const { t } = useTranslation();
  return (
    <div className="flex min-h-56 flex-1 flex-col justify-center gap-3 p-4">
      <InlineAlert tone="warning">{t(issue.translationKey)}</InlineAlert>
      {recoveryPoint ? (
        <div className="min-w-0 border-y border-border py-3">
          <p className="truncate text-sm font-medium" title={recoveryPoint.producingTaskName}>
            {recoveryPoint.producingTaskName}
          </p>
          <div className="mt-2 flex flex-wrap gap-1.5">
            <Badge tone="warning">
              {t(`backupAssets.codes.recoveryPoint.${recoveryPoint.state}`)}
            </Badge>
            <Badge tone="neutral">
              {t(`backupAssets.codes.physical.${recoveryPoint.physicalAvailability}`)}
            </Badge>
          </div>
        </div>
      ) : null}
      <div>
        <Button type="button" variant="outline" size="sm" className="touch-target" onClick={onReturn}>
          {t("backupAssets.actions.returnRepositoryContext")}
        </Button>
      </div>
    </div>
  );
}

function FilterBlockedState({
  issue,
  onClear,
}: {
  issue: NonNullable<BackupAssetsController["filterIssue"]>;
  onClear: () => void;
}) {
  const { t } = useTranslation();
  return (
    <div className="flex min-h-56 flex-1 flex-col justify-center gap-3 p-4">
      <InlineAlert tone="warning">{t(issue.translationKey)}</InlineAlert>
      <div>
        <Button type="button" variant="outline" size="sm" className="touch-target" onClick={onClear}>
          {t("backupAssets.actions.clearUnavailableFilter")}
        </Button>
      </div>
    </div>
  );
}

function findAvailable<T extends { id: string }>(
  items: Array<CatalogProjection<T>>,
  id: string | undefined
): T | null {
  if (!id) return null;
  const item = items.find((candidate) => candidate.status === "available" && candidate.value.id === id);
  return item?.status === "available" ? item.value : null;
}

function currentBrowserHref(): string {
  return `${window.location.pathname}${window.location.search}${window.location.hash}`;
}

/** The router's entry state, kept as is, marked as owned by one guided dispatch. */
function guidedEntryState(state: unknown, guard: string): Record<string, unknown> {
  const base = state !== null && typeof state === "object" ? state as Record<string, unknown> : {};
  return { ...base, [GUIDED_DISPATCH_STATE_KEY]: guard };
}

function useBackupAssetsViewport(): BackupAssetsViewport {
  const [viewport, setViewport] = useState<BackupAssetsViewport>(() => viewportFromWidth(window.innerWidth));
  useEffect(() => {
    const handleResize = () => setViewport(viewportFromWidth(window.innerWidth));
    window.addEventListener("resize", handleResize);
    return () => window.removeEventListener("resize", handleResize);
  }, []);
  return viewport;
}

function useBackupAssetsOnline(): boolean {
  const [online, setOnline] = useState(() => typeof navigator === "undefined" || navigator.onLine !== false);

  useEffect(() => {
    if (typeof window === "undefined") return undefined;
    const update = () => setOnline(typeof navigator === "undefined" || navigator.onLine !== false);
    window.addEventListener("online", update);
    window.addEventListener("offline", update);
    return () => {
      window.removeEventListener("online", update);
      window.removeEventListener("offline", update);
    };
  }, []);

  return online;
}

function viewportFromWidth(width: number): BackupAssetsViewport {
  if (width >= 1280) return "desktop";
  if (width >= 640) return "intermediate";
  return "mobile";
}
