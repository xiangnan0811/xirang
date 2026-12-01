import { useCallback, useEffect, useState } from "react";

import { apiClient } from "@/lib/api/client";
import { mapBackupAssetsError } from "@/lib/api/backup-assets-error";
import type {
  BackupAssetDirectoryContext,
  BackupRecoveryPoint,
  ComposedRecoveryPointSource,
} from "@/types/domain";

import type { BackupAssetResultRow } from "./backup-assets-state";
import type { BackupAssetsRouteState } from "./backup-assets-route-state";

const NO_SOURCES: readonly ComposedRecoveryPointSource[] = [];

export type ComposedSourceInventoryStatus = "loading" | "ready" | "unavailable";

/** Route location that shows one source: its directory, or the directory holding its file. */
export interface ComposedSourceLocation {
  parentEntryId: string | undefined;
  entryId: undefined;
}

/**
 * How the browse request is scoped. `pending` holds results while a selection is re-resolved
 * for a new point or generation, so rows of the previous scope are never shown under it.
 */
export type ComposedSourceRequestScope =
  | { kind: "none"; epoch: number }
  | { kind: "pending"; epoch: number }
  | {
      kind: "directory";
      epoch: number;
      generationId: string;
      source: ComposedRecoveryPointSource;
      /** Output entries owned by other sources; hidden while this directory filter is active. */
      hiddenEntryIds: ReadonlySet<string>;
    }
  | { kind: "file"; epoch: number; generationId: string; source: ComposedRecoveryPointSource };

export interface ComposedSourceFilter {
  /** True only when the selected point reports an authenticated source inventory. */
  applicable: boolean;
  status: ComposedSourceInventoryStatus;
  sources: readonly ComposedRecoveryPointSource[];
  /** Source bound to the current point and generation; `null` shows All files. */
  selectedSource: ComposedRecoveryPointSource | null;
  scope: ComposedSourceRequestScope;
  /** Changes on every source, point, generation or explicit All files change. */
  scopeKey: string;
  select(sourceId: string | null): void;
  /** Drops a directory filter whose loaded page lies outside the source output. */
  leaveIfOutside(scope: ComposedSourceRequestScope, directory: BackupAssetDirectoryContext | null): boolean;
}

interface Selection {
  sourceId: string | null;
  /** Inventory (point and generation) this selection was resolved against. */
  boundKey: string | null;
  /** Location the route must reach before the selection applies. */
  target: ComposedSourceLocation | null;
  epoch: number;
}

interface Inventory {
  key: string;
  token: string;
  status: ComposedSourceInventoryStatus;
  sources: readonly ComposedRecoveryPointSource[];
}

export interface UseComposedSourceFilterOptions {
  token: string | null;
  authTransitioning: boolean;
  view: BackupAssetsRouteState["view"];
  routeRecoveryPointId: string | undefined;
  routeParentEntryId: string | undefined;
  point: BackupRecoveryPoint | null;
  /** The route's point is still loading; a kept source is neither applied nor dropped yet. */
  pointLoading: boolean;
  onNavigate?: (location: ComposedSourceLocation, options: { replace: boolean }) => void;
  onGenerationDrift: (generationId: string) => void;
}

export function composedSourceLocation(source: ComposedRecoveryPointSource): ComposedSourceLocation {
  return source.outputType === "directory"
    ? { parentEntryId: source.outputRef.entryId, entryId: undefined }
    : { parentEntryId: source.parentRef?.entryId, entryId: undefined };
}

export function composedInventoryKey(point: BackupRecoveryPoint | null, routeRecoveryPointId: string | undefined): string | null {
  if (point === null || !point.composedSource || point.id !== routeRecoveryPointId || point.catalog.status !== "available") {
    return null;
  }
  const generation = point.catalog.value.generation;
  return generation === null || generation.state !== "complete" || !point.catalog.value.permissions.list
    ? null
    : `${point.id}:${generation.id}`;
}

/** Removes rows that are another source's output while a directory source filter is active. */
export function projectComposedSourceRows(
  scope: ComposedSourceRequestScope,
  rows: BackupAssetResultRow[],
): BackupAssetResultRow[] {
  if (scope.kind !== "directory") return rows;
  return rows.filter((row) => !scope.hiddenEntryIds.has(row.ref.entryId));
}

export function useComposedSourceFilter({
  token,
  authTransitioning,
  view,
  routeRecoveryPointId,
  routeParentEntryId,
  point,
  pointLoading,
  onNavigate,
  onGenerationDrift,
}: UseComposedSourceFilterOptions): ComposedSourceFilter {
  const applicable = Boolean(token && !authTransitioning && view === "browse" && point?.composedSource && point.id === routeRecoveryPointId);
  const inventoryKey = applicable ? composedInventoryKey(point, routeRecoveryPointId) : null;
  const generationId = inventoryKey === null ? null : inventoryKey.slice(inventoryKey.indexOf(":") + 1);
  const [inventory, setInventory] = useState<Inventory | null>(null);
  const [selection, setSelection] = useState<Selection>({
    sourceId: null,
    boundKey: null,
    target: null,
    epoch: 0,
  });

  useEffect(() => {
    if (inventoryKey === null || token === null) return;
    const [recoveryPointId, catalogGenerationId] = inventoryKey.split(":");
    const controller = new AbortController();
    apiClient.listComposedSources(token, recoveryPointId, catalogGenerationId, controller.signal).then(
      (projection) => {
        if (controller.signal.aborted) return;
        setInventory(projection.status === "available"
          ? { key: inventoryKey, token, status: "ready", sources: projection.value.sources }
          : { key: inventoryKey, token, status: "unavailable", sources: [] });
      },
      (error: unknown) => {
        if (controller.signal.aborted) return;
        setInventory({ key: inventoryKey, token, status: "unavailable", sources: [] });
        if (mapBackupAssetsError(error, "directory").code === "conflict") onGenerationDrift(catalogGenerationId);
      },
    );
    return () => controller.abort();
  }, [inventoryKey, onGenerationDrift, token]);

  const currentInventory = inventory?.token === token && inventory.key === inventoryKey ? inventory : null;
  const status: ComposedSourceInventoryStatus = pointLoading
    ? "loading"
    : currentInventory?.status ?? (inventoryKey === null ? "unavailable" : "loading");
  const sources = currentInventory?.status === "ready" && !pointLoading ? currentInventory.sources : NO_SOURCES;

  const bound = inventoryKey !== null && selection.boundKey === inventoryKey;
  const selectedSource = bound ? sources.find((item) => item.id === selection.sourceId) ?? null : null;
  const targetReached = selection.target === null || selection.target.parentEntryId === routeParentEntryId;
  const fileScopeLeft = selectedSource !== null && selectedSource.outputType === "file" && targetReached &&
    routeParentEntryId !== selectedSource.parentRef?.entryId;

  const pointChanged = inventoryKey !== null && selection.boundKey !== null && !bound;
  if (pointChanged || fileScopeLeft) {
    setSelection({ ...selection, sourceId: null, boundKey: null, target: null });
  } else if (selection.target !== null && targetReached) {
    setSelection({ ...selection, target: null });
  }

  let scope: ComposedSourceRequestScope;
  if (!targetReached && (bound || selection.sourceId === null)) {
    scope = { kind: "pending", epoch: selection.epoch };
  } else if (selectedSource === null || fileScopeLeft || generationId === null) {
    scope = { kind: "none", epoch: selection.epoch };
  } else if (selectedSource.outputType === "file") {
    scope = { kind: "file", epoch: selection.epoch, generationId, source: selectedSource };
  } else {
    scope = {
      kind: "directory",
      epoch: selection.epoch,
      generationId,
      source: selectedSource,
      hiddenEntryIds: new Set(
        sources.filter((item) => item.id !== selectedSource.id).map((item) => item.outputRef.entryId),
      ),
    };
  }

  const select = (sourceId: string | null) => {
    if (onNavigate === undefined) return;
    if (sourceId === null) {
      const target: ComposedSourceLocation = { parentEntryId: undefined, entryId: undefined };
      setSelection((current) => ({ sourceId: null, boundKey: null, target, epoch: current.epoch + 1 }));
      onNavigate(target, { replace: false });
      return;
    }
    const source = sources.find((item) => item.id === sourceId);
    if (source === undefined || inventoryKey === null) return;
    const target = composedSourceLocation(source);
    setSelection((current) => ({
      sourceId: source.id,
      boundKey: inventoryKey,
      target,
      epoch: current.epoch + 1,
    }));
    onNavigate(target, { replace: false });
  };

  const leaveIfOutside = useCallback((
    captured: ComposedSourceRequestScope,
    directory: BackupAssetDirectoryContext | null,
  ) => {
    if (captured.kind !== "directory") return false;
    const outputEntryId = captured.source.outputRef.entryId;
    const inside = directory?.breadcrumb.some((item) => item.ref.entryId === outputEntryId) ?? false;
    if (inside) return false;
    setSelection((current) => (
      current.epoch === captured.epoch && current.sourceId === captured.source.id
        ? { ...current, sourceId: null, boundKey: null, target: null }
        : current
    ));
    return true;
  }, []);

  const lastPointKey = inventory?.token === token && inventory.key.startsWith(`${routeRecoveryPointId}:`)
    ? inventory.key
    : null;
  return {
    applicable,
    status,
    sources,
    selectedSource: fileScopeLeft ? null : selectedSource,
    scope,
    scopeKey: `${inventoryKey ?? lastPointKey ?? ""}:${selection.epoch}`,
    select,
    leaveIfOutside,
  };
}

export function composedScopeRequestKey(scope: ComposedSourceRequestScope): string {
  switch (scope.kind) {
    case "none":
    case "directory":
      return `scope:${scope.epoch}`;
    case "pending":
      return `pending:${scope.epoch}`;
    case "file":
      return `file:${scope.epoch}:${scope.generationId}:${scope.source.outputRef.entryId}`;
  }
}
