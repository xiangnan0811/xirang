import {
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type Dispatch,
  type SetStateAction,
} from "react";

import { apiClient } from "@/lib/api/client";
import { mapBackupAssetsError } from "@/lib/api/backup-assets-error";
import { SharedContext } from "@/context/shared-context.shared";
import type {
  BackupFileSourceNode,
  BackupFileSourceRecoveryPoint,
  BackupFileSourceSet,
  BackupFileSourceVersion,
  BackupFileSourcePage,
  CatalogProjection,
} from "@/types/domain";

import { projectBackupFileSourceSelection } from "./backup-file-source-selection";
import {
  clearBackupAssetsLegacySourceRoute,
  reconcileBackupAssetsSourceRoute,
  resolveBackupAssetsLegacySourceRoute,
  type BackupAssetsRouteState,
} from "./backup-assets-route-state";

type ResourceStatus = "idle" | "loading" | "loading_more" | "ready" | "blocked" | "permission_denied" | "error";
type ResourceKind = "nodes" | "sets" | "versions";
/** `not_found` is the server's answer for this exact point: it is gone or not visible to this user. */
type PointResolutionStatus = "idle" | "loading" | "ready" | "blocked" | "error" | "not_found";
interface SourceResource<T> {
  key: string;
  status: ResourceStatus;
  items: T[];
  nextCursor: string | null;
  pageError: "retryable" | "permission_denied" | null;
  /** The server refused because the backup file service is not running. */
  featureDisabled?: boolean;
}
interface LegacyResolutionResource { key: string; status: PointResolutionStatus }
interface LegacyResolutionRequest {
  key: string;
  controller: AbortController;
  promise: Promise<CatalogProjection<BackupFileSourceRecoveryPoint>>;
  subscribers: number;
}
type PageControllers = Record<ResourceKind, AbortController | null>;

const emptyResource = <T,>(key = "idle", status: ResourceStatus = "idle"): SourceResource<T> => ({
  key,
  status,
  items: [],
  nextCursor: null,
  pageError: null,
});

export interface UseBackupFileSourcesOptions {
  token: string | null;
  route: BackupAssetsRouteState;
  refreshVersion?: number;
  onRoutePatch: (patch: Partial<BackupAssetsRouteState>, options?: { replace?: boolean }) => void;
}

export function useBackupFileSources({ token, route, refreshVersion, onRoutePatch }: UseBackupFileSourcesOptions) {
  const [nodes, setNodes] = useState<SourceResource<BackupFileSourceNode>>(emptyResource);
  const [sets, setSets] = useState<SourceResource<BackupFileSourceSet>>(emptyResource);
  const [versions, setVersions] = useState<SourceResource<BackupFileSourceVersion>>(emptyResource);
  const [legacyResolution, setLegacyResolution] = useState<LegacyResolutionResource>({ key: "idle", status: "idle" });
  const pageControllers = useRef<PageControllers>({ nodes: null, sets: null, versions: null });
  const legacyRequestRef = useRef<LegacyResolutionRequest | null>(null);
  const onRoutePatchRef = useRef(onRoutePatch);
  useEffect(() => { onRoutePatchRef.current = onRoutePatch; }, [onRoutePatch]);
  const shared = useContext(SharedContext);
  const [listGeneration, setListGeneration] = useState(0);
  const [versionsGeneration, setVersionsGeneration] = useState(0);
  const [autoPaginationPaused, setAutoPaginationPaused] = useState<Record<ResourceKind, boolean>>({
    nodes: false,
    sets: false,
    versions: false,
  });
  const paginationSelection = { token, nodeId: route.nodeId, backupSetId: route.backupSetId, recoveryPointId: route.recoveryPointId };
  const [previousPaginationSelection, setPreviousPaginationSelection] = useState(paginationSelection);
  if (
    previousPaginationSelection.token !== token ||
    previousPaginationSelection.nodeId !== route.nodeId ||
    previousPaginationSelection.backupSetId !== route.backupSetId ||
    previousPaginationSelection.recoveryPointId !== route.recoveryPointId
  ) {
    setPreviousPaginationSelection(paginationSelection);
    setAutoPaginationPaused((current) => ({
      nodes: previousPaginationSelection.token === token && previousPaginationSelection.nodeId === route.nodeId && current.nodes,
      sets: previousPaginationSelection.token === token && previousPaginationSelection.nodeId === route.nodeId && previousPaginationSelection.backupSetId === route.backupSetId && current.sets,
      versions: previousPaginationSelection.token === token && previousPaginationSelection.backupSetId === route.backupSetId && previousPaginationSelection.recoveryPointId === route.recoveryPointId && current.versions,
    }));
  }
  const refreshGeneration = (refreshVersion ?? shared?.refreshVersion ?? 0) + listGeneration;
  const legacyResolutionKey = token && route.recoveryPointId !== undefined
    ? `recovery-point:${token}:${route.recoveryPointId}:${refreshGeneration}`
    : "idle";
  const pointResolution = legacyResolution.key === legacyResolutionKey ? legacyResolution.status : null;
  const hierarchyUnresolved = legacyResolutionKey !== "idle" && (route.nodeId === undefined || route.backupSetId === undefined);
  // Once the point is known to be gone, the remaining source levels load normally so another version can be chosen.
  const awaitingHierarchy = hierarchyUnresolved && pointResolution !== "not_found";
  const nodesKey = token ? `nodes:${token}:${refreshGeneration}` : "idle";
  const activeNodes = nodes.key === nodesKey
    ? nodes
    : emptyResource<BackupFileSourceNode>(nodesKey, token ? "loading" : "idle");
  const setsKey = token && route.nodeId !== undefined && !awaitingHierarchy ? `sets:${token}:${route.nodeId}:${refreshGeneration}` : "idle";
  const activeSets = sets.key === setsKey
    ? sets
    : emptyResource<BackupFileSourceSet>(setsKey, token && route.nodeId !== undefined && !awaitingHierarchy ? "loading" : "idle");
  const selectedSet = route.backupSetId === undefined
    ? activeSets.status === "ready" && activeSets.nextCursor === null && activeSets.items.length === 1
      ? activeSets.items[0]
      : null
    : activeSets.items.find((item) => item.backupSetId === route.backupSetId) ?? null;
  const selectedNodeId = route.nodeId;
  const selectedSetId = selectedSet?.backupSetId ?? null;
  const versionsKey = token && selectedSetId ? `versions:${token}:${selectedSetId}:${refreshGeneration}:${versionsGeneration}` : "idle";
  const activeVersions = versions.key === versionsKey
    ? versions
    : emptyResource<BackupFileSourceVersion>(versionsKey, token && selectedSetId ? "loading" : "idle");
  // The complete lists no longer contain the requested point. Only the server can tell a removed point from a
  // link whose source coordinates never matched, so it is asked before anything is dropped from the route.
  const requestedPointUnlisted = route.recoveryPointId !== undefined && (
    (route.nodeId !== undefined && isComplete(activeNodes) && !activeNodes.items.some((item) => item.nodeId === route.nodeId)) ||
    (route.backupSetId !== undefined && isComplete(activeSets) && selectedSet === null) ||
    (selectedSet !== null && isComplete(activeVersions) &&
      !activeVersions.items.some((item) => item.recoveryPointId === route.recoveryPointId))
  );
  const legacyResolutionRequired = legacyResolutionKey !== "idle" && (hierarchyUnresolved || requestedPointUnlisted);
  const legacyResolutionStatus: PointResolutionStatus = legacyResolutionRequired ? pointResolution ?? "loading" : "idle";

  useEffect(() => {
    if (!legacyResolutionRequired || !token || route.recoveryPointId === undefined) return;
    let request = legacyRequestRef.current;
    if (request !== null && (request.key !== legacyResolutionKey || request.controller.signal.aborted)) {
      request.controller.abort();
      legacyRequestRef.current = null;
      request = null;
    }
    if (request === null) {
      const controller = new AbortController();
      request = {
        key: legacyResolutionKey,
        controller,
        promise: apiClient.resolveBackupFileSourceRecoveryPoint(token, route.recoveryPointId, { signal: controller.signal }),
        subscribers: 0,
      };
      legacyRequestRef.current = request;
      setLegacyResolution({ key: legacyResolutionKey, status: "loading" });
    }
    const activeRequest = request;
    let active = true;
    activeRequest.subscribers += 1;
    activeRequest.promise
      .then((resolved) => {
        if (!active || activeRequest.controller.signal.aborted || legacyRequestRef.current !== activeRequest) return;
        if (resolved.status !== "available") {
          setLegacyResolution({ key: legacyResolutionKey, status: "blocked" });
          return;
        }
        setLegacyResolution({ key: legacyResolutionKey, status: "ready" });
        const patch: Partial<BackupAssetsRouteState> = resolveBackupAssetsLegacySourceRoute({
          nodeId: route.nodeId,
          backupSetId: route.backupSetId,
          repositoryId: route.repositoryId,
          taskId: route.taskId,
          recoveryPointId: route.recoveryPointId,
          parentEntryId: route.parentEntryId,
          entryId: route.entryId,
        }, resolved.value);
        const exactResolvedPoint = patch.recoveryPointId === resolved.value.recoveryPointId;
        // The route already names this exact source; the lists just do not show it.
        if (exactResolvedPoint && route.nodeId === patch.nodeId && route.backupSetId === patch.backupSetId) return;
        onRoutePatchRef.current(
          resolved.value.browseState === "browsable" || !exactResolvedPoint
            ? patch
            // Keep the requested version selected so its state is explained; only its contents are out of reach.
            : { ...patch, parentEntryId: undefined, entryId: undefined, exportJobId: undefined },
          { replace: true },
        );
      })
      .catch((error: unknown) => {
        if (!active || activeRequest.controller.signal.aborted || legacyRequestRef.current !== activeRequest || isAbort(error)) return;
        const mapped = mapBackupAssetsError(error, "recovery_point");
        // The route keeps the requested point; choosing another version is up to the user.
        setLegacyResolution({
          key: legacyResolutionKey,
          status: mapped.code === "not_found" || mapped.code === "permission_denied" ? "not_found" : "error",
        });
      });
    return () => {
      active = false;
      activeRequest.subscribers -= 1;
      queueMicrotask(() => {
        if (activeRequest.subscribers === 0 && legacyRequestRef.current === activeRequest) {
          activeRequest.controller.abort();
          legacyRequestRef.current = null;
        }
      });
    };
  }, [
    legacyResolutionKey,
    legacyResolutionRequired,
    route.backupSetId,
    route.entryId,
    route.nodeId,
    route.parentEntryId,
    route.recoveryPointId,
    route.repositoryId,
    route.taskId,
    token,
  ]);

  useEffect(() => {
    if (!token) return;
    pageControllers.current.nodes?.abort();
    pageControllers.current.nodes = null;
    const abort = new AbortController();
    apiClient.listBackupFileSourceNodes(token, { limit: 100, signal: abort.signal })
      .then((page) => { if (!abort.signal.aborted) setNodes(resourceFrom(page, nodesKey)); })
      .catch((error: unknown) => {
        if (!abort.signal.aborted && !isAbort(error)) setNodes(failedResource(nodesKey, error));
      });
    return () => abort.abort();
  }, [nodesKey, token]);

  useEffect(() => {
    pageControllers.current.sets?.abort();
    pageControllers.current.sets = null;
    if (!token || route.nodeId === undefined || awaitingHierarchy) return;
    const abort = new AbortController();
    apiClient.listBackupFileSourceSets(token, route.nodeId, { limit: 100, signal: abort.signal })
      .then((page) => { if (!abort.signal.aborted) setSets(resourceFrom(page, setsKey)); })
      .catch((error: unknown) => {
        if (!abort.signal.aborted && !isAbort(error)) setSets(failedResource(setsKey, error));
      });
    return () => abort.abort();
  }, [awaitingHierarchy, route.nodeId, setsKey, token]);

  useEffect(() => {
    pageControllers.current.versions?.abort();
    pageControllers.current.versions = null;
    if (!token || selectedSetId === null) return;
    const abort = new AbortController();
    apiClient.listBackupFileSourceVersions(token, selectedSetId, { limit: 100, signal: abort.signal })
      .then((page) => { if (!abort.signal.aborted) setVersions(resourceFrom(page, versionsKey)); })
      .catch((error: unknown) => {
        if (!abort.signal.aborted && !isAbort(error)) setVersions(failedResource(versionsKey, error));
      });
    return () => abort.abort();
  }, [selectedSetId, token, versionsKey]);

  useEffect(() => () => {
    pageControllers.current.nodes?.abort();
    pageControllers.current.sets?.abort();
    pageControllers.current.versions?.abort();
  }, []);

  const loadMore = useCallback(<T,>(
    kind: ResourceKind,
    resource: SourceResource<T>,
    identity: (item: T) => string,
    requestPage: (cursor: string, signal: AbortSignal) => Promise<CatalogProjection<BackupFileSourcePage<T>>>,
    commit: Dispatch<SetStateAction<SourceResource<T>>>,
  ) => {
    if (
      !resource.nextCursor ||
      resource.status !== "ready" ||
      resource.pageError === "permission_denied" ||
      pageControllers.current[kind]
    ) return;
    const requestedCursor = resource.nextCursor;
    const abort = new AbortController();
    pageControllers.current[kind] = abort;
    return requestPage(requestedCursor, abort.signal).then((page) => {
      if (abort.signal.aborted) return;
      const next = resourceFrom(page, resource.key);
      commit((current) => {
        if (current.key !== resource.key || current.nextCursor !== requestedCursor) return current;
        if (next.status !== "ready") return { ...current, status: "ready", pageError: "retryable" };
        const items = appendUnique(current.items, next.items, identity);
        return items === null
          ? { ...current, status: "blocked", nextCursor: null, pageError: null }
          : { ...next, items };
      });
    }).catch((error: unknown) => {
      if (!abort.signal.aborted && !isAbort(error)) {
        const mapped = mapBackupAssetsError(error, "cursor");
        if (mapped.code === "stale_cursor") {
          setAutoPaginationPaused((current) => (
            current[kind] ? current : { ...current, [kind]: true }
          ));
          setListGeneration((generation) => generation + 1);
          return;
        }
        commit((current) => current.key === resource.key && current.nextCursor === requestedCursor
          ? {
              ...current,
              status: "ready",
              pageError: mapped.code === "permission_denied" ? "permission_denied" : "retryable",
            }
          : current);
      }
    }).finally(() => {
      if (pageControllers.current[kind] === abort) pageControllers.current[kind] = null;
    });
  }, []);

  const resumeAutoPagination = useCallback((kind: ResourceKind) => {
    setAutoPaginationPaused((current) => (
      current[kind] ? { ...current, [kind]: false } : current
    ));
  }, []);
  const requestMoreNodes = useCallback(() => {
    return token
      ? loadMore(
          "nodes",
          activeNodes,
          (item: BackupFileSourceNode) => String(item.nodeId),
          (cursor, signal) => apiClient.listBackupFileSourceNodes(token, { limit: 100, cursor, signal }),
          setNodes,
        )
      : Promise.resolve();
  }, [activeNodes, loadMore, token]);
  const requestMoreSets = useCallback(() => {
    return token && selectedNodeId !== undefined
      ? loadMore(
          "sets",
          activeSets,
          (item: BackupFileSourceSet) => item.backupSetId,
          (cursor, signal) => apiClient.listBackupFileSourceSets(token, selectedNodeId, { limit: 100, cursor, signal }),
          setSets,
        )
      : Promise.resolve();
  }, [activeSets, loadMore, selectedNodeId, token]);
  const requestMoreVersions = useCallback(() => {
    return token && selectedSet
      ? loadMore(
          "versions",
          activeVersions,
          (item: BackupFileSourceVersion) => item.recoveryPointId,
          (cursor, signal) => apiClient.listBackupFileSourceVersions(token, selectedSet.backupSetId, { limit: 100, cursor, signal }),
          setVersions,
        )
      : Promise.resolve();
  }, [activeVersions, loadMore, selectedSet, token]);

  const loadMoreNodes = useCallback(() => {
    resumeAutoPagination("nodes");
    if (activeNodes.status === "ready" && activeNodes.nextCursor && activeNodes.pageError !== "permission_denied") {
      setNodes({ ...activeNodes, status: "loading_more", pageError: null });
    }
    return requestMoreNodes();
  }, [activeNodes, requestMoreNodes, resumeAutoPagination]);
  const loadMoreSets = useCallback(() => {
    resumeAutoPagination("sets");
    if (activeSets.status === "ready" && activeSets.nextCursor && activeSets.pageError !== "permission_denied") {
      setSets({ ...activeSets, status: "loading_more", pageError: null });
    }
    return requestMoreSets();
  }, [activeSets, requestMoreSets, resumeAutoPagination]);
  const loadMoreVersions = useCallback(() => {
    resumeAutoPagination("versions");
    if (activeVersions.status === "ready" && activeVersions.nextCursor && activeVersions.pageError !== "permission_denied") {
      setVersions({ ...activeVersions, status: "loading_more", pageError: null });
    }
    return requestMoreVersions();
  }, [activeVersions, requestMoreVersions, resumeAutoPagination]);

  // Resolving an exact selection needs every preceding cursor page. Its loading
  // state follows the unresolved selection, rather than an effect-driven update.
  const resolvingNode = !autoPaginationPaused.nodes && activeNodes.pageError === null &&
    route.nodeId !== undefined && activeNodes.status === "ready" &&
    !activeNodes.items.some((item) => item.nodeId === route.nodeId) && activeNodes.nextCursor !== null;
  const resolvingSet = !autoPaginationPaused.sets && activeSets.pageError === null &&
    route.backupSetId !== undefined && activeSets.status === "ready" &&
    !activeSets.items.some((item) => item.backupSetId === route.backupSetId) && activeSets.nextCursor !== null;
  const resolvingVersion = !autoPaginationPaused.versions && activeVersions.pageError === null &&
    route.recoveryPointId !== undefined && selectedSet !== null && activeVersions.status === "ready" &&
    !activeVersions.items.some((item) => item.recoveryPointId === route.recoveryPointId) && activeVersions.nextCursor !== null;

  useEffect(() => {
    if (
      !autoPaginationPaused.nodes &&
      activeNodes.pageError === null &&
      route.nodeId !== undefined &&
      activeNodes.status === "ready" &&
      !activeNodes.items.some((item) => item.nodeId === route.nodeId) &&
      activeNodes.nextCursor !== null
    ) {
      void requestMoreNodes();
    }
  }, [activeNodes, autoPaginationPaused.nodes, requestMoreNodes, route.nodeId]);

  useEffect(() => {
    if (
      !autoPaginationPaused.sets &&
      activeSets.pageError === null &&
      route.backupSetId !== undefined &&
      activeSets.status === "ready" &&
      !activeSets.items.some((item) => item.backupSetId === route.backupSetId) &&
      activeSets.nextCursor !== null
    ) {
      void requestMoreSets();
    }
  }, [activeSets, autoPaginationPaused.sets, requestMoreSets, route.backupSetId]);

  useEffect(() => {
    if (
      !autoPaginationPaused.versions &&
      activeVersions.pageError === null &&
      route.recoveryPointId !== undefined &&
      selectedSet !== null &&
      activeVersions.status === "ready" &&
      !activeVersions.items.some((item) => item.recoveryPointId === route.recoveryPointId) &&
      activeVersions.nextCursor !== null
    ) {
      void requestMoreVersions();
    }
  }, [activeVersions, autoPaginationPaused.versions, requestMoreVersions, route.recoveryPointId, selectedSet]);

  const sourcesBlocked = legacyResolutionStatus === "blocked" || legacyResolutionStatus === "error" ||
    isBlocked(activeNodes.status) || isBlocked(activeSets.status) || isBlocked(activeVersions.status);
  const projection = useMemo(() => projectBackupFileSourceSelection({
    nodes: activeNodes.items,
    sets: activeSets.items,
    versionsBySetId: selectedSet ? { [selectedSet.backupSetId]: activeVersions.items } : {},
    selectedNodeId: route.nodeId,
    selectedBackupSetId: route.backupSetId,
    selectedRecoveryPointId: route.nodeId === undefined ? undefined : route.recoveryPointId,
    nodesComplete: activeNodes.nextCursor === null,
    setsComplete: activeSets.nextCursor === null,
    versionsComplete: activeVersions.nextCursor === null,
    blocked: sourcesBlocked,
  }), [activeNodes, activeSets, activeVersions, route.backupSetId, route.nodeId, route.recoveryPointId, selectedSet, sourcesBlocked]);
  /** The exact version named by the route is gone or not visible. It stays in the route until the user leaves it. */
  const requestedPointUnavailable = projection.selectedVersion === null &&
    (legacyResolutionStatus === "not_found" || (legacyResolutionStatus === "ready" && requestedPointUnlisted));

  useEffect(() => {
    if (requestedPointUnlisted) return;
    const nodeResolved = route.nodeId === undefined ||
      activeNodes.items.some((item) => item.nodeId === route.nodeId) || activeNodes.nextCursor === null;
    const setResolved = route.backupSetId === undefined ||
      activeSets.items.some((item) => item.backupSetId === route.backupSetId) || activeSets.nextCursor === null;
    const versionResolved = route.recoveryPointId === undefined || selectedSet === null ||
      activeVersions.items.some((item) => item.recoveryPointId === route.recoveryPointId) || activeVersions.nextCursor === null;
    if (activeNodes.status !== "ready" || !nodeResolved) return;
    if (route.nodeId !== undefined && (activeSets.status !== "ready" || !setResolved)) return;
    if (route.recoveryPointId !== undefined && selectedSet !== null && (activeVersions.status !== "ready" || !versionResolved)) return;
    const repair = reconcileBackupAssetsSourceRoute(route, activeNodes.items, activeSets.items, activeVersions.items);
    if (repair) onRoutePatch(repair, { replace: true });
  }, [activeNodes, activeSets, activeVersions, onRoutePatch, requestedPointUnlisted, route, selectedSet]);

  const loading = resolvingNode || resolvingSet || resolvingVersion || legacyResolutionStatus === "loading" || activeNodes.status === "loading" || activeSets.status === "loading" || activeVersions.status === "loading" ||
    (activeNodes.status === "loading_more" && route.nodeId !== undefined && !activeNodes.items.some((item) => item.nodeId === route.nodeId)) ||
    (activeSets.status === "loading_more" && route.backupSetId !== undefined && !activeSets.items.some((item) => item.backupSetId === route.backupSetId)) ||
    (activeVersions.status === "loading_more" && route.recoveryPointId !== undefined && !activeVersions.items.some((item) => item.recoveryPointId === route.recoveryPointId));
  const permissionDenied = activeNodes.status === "permission_denied" || activeSets.status === "permission_denied" ||
    activeVersions.status === "permission_denied";
  // An unavailable point does not block the sources themselves; they stay usable for choosing another version.
  const sourceStatus = requestedPointUnavailable && !sourcesBlocked && projection.status === "blocked" ? "ready" as const : projection.status;
  return {
    status: permissionDenied ? "permission_denied" as const : loading ? "loading" as const : sourceStatus,
    requestedPointUnavailable: requestedPointUnavailable && !loading,
    leaveRequestedPoint: () => onRoutePatch(clearBackupAssetsLegacySourceRoute()),
    nodes: activeNodes.items,
    sets: projection.sets,
    versions: projection.versions,
    selectedVersion: projection.selectedVersion,
    /** Backup set whose versions are listed, including an implicit sole set. */
    selectedBackupSetId: selectedSetId,
    loadingVersions: activeVersions.status === "loading",
    hasMoreNodes: activeNodes.nextCursor !== null && activeNodes.pageError !== "permission_denied",
    hasMoreSets: activeSets.nextCursor !== null && activeSets.pageError !== "permission_denied",
    hasMoreVersions: activeVersions.nextCursor !== null && activeVersions.pageError !== "permission_denied",
    loadingMoreNodes: resolvingNode || activeNodes.status === "loading_more",
    loadingMoreSets: resolvingSet || activeSets.status === "loading_more",
    loadingMoreVersions: resolvingVersion || activeVersions.status === "loading_more",
    paginationError:
      activeNodes.pageError === "retryable" ||
      activeSets.pageError === "retryable" ||
      activeVersions.pageError === "retryable",
    paginationPermissionDenied:
      activeNodes.pageError === "permission_denied" ||
      activeSets.pageError === "permission_denied" ||
      activeVersions.pageError === "permission_denied",
    featureDisabled: [activeNodes, activeSets, activeVersions].some((resource) => resource.featureDisabled === true),
    canRetry: !permissionDenied && !loading && sourceStatus === "blocked",
    retry: () => setListGeneration((generation) => generation + 1),
    /** Why the selected set's version list is incomplete, for surfaces that offer their own retry. */
    versionsFailure: versionsFailure(activeVersions),
    /** Retries only the failed version request: the failed page, or the whole list after a failed load. */
    retryVersions: () => {
      const failure = versionsFailure(activeVersions);
      if (failure === "page") void loadMoreVersions();
      else if (failure === "refresh") setVersionsGeneration((generation) => generation + 1);
    },
    /** Reloads only the selected set's versions, keeping the node and set selection resolved. */
    refreshVersions: () => setVersionsGeneration((generation) => generation + 1),
    selectNode: (nodeId: number | undefined) => onRoutePatch({ nodeId }),
    selectSet: (backupSetId: string | undefined) => onRoutePatch({ backupSetId }),
    selectVersion: (version: BackupFileSourceVersion, backupSetId: string) => {
      if (version.browseState !== "browsable") return;
      onRoutePatch({
        view: "browse",
        scope: "current",
        nodeId: route.nodeId,
        backupSetId,
        repositoryId: version.repositoryId,
        taskId: version.producingTaskId,
        recoveryPointId: version.recoveryPointId,
        parentEntryId: undefined,
        entryId: undefined,
      });
    },
    loadMoreNodes,
    loadMoreSets,
    loadMoreVersions,
  };
}

function resourceFrom<T>(page: CatalogProjection<BackupFileSourcePage<T>>, key: string): SourceResource<T> {
  return page.status === "available"
    ? { key, status: "ready", items: page.value.items, nextCursor: page.value.nextCursor, pageError: null }
    : { key, status: "blocked", items: [], nextCursor: null, pageError: null };
}

/**
 * `page` keeps the loaded versions and can retry the same cursor; `refresh` lost the list and
 * reloads it. Permission loss is final for this list and offers no retry.
 */
export type BackupFileSourceVersionsFailure = "page" | "refresh" | "permission_denied";

function versionsFailure(resource: SourceResource<BackupFileSourceVersion>): BackupFileSourceVersionsFailure | null {
  if (resource.status === "permission_denied" || resource.pageError === "permission_denied") return "permission_denied";
  if (resource.status === "error" || resource.status === "blocked") return "refresh";
  return resource.pageError === "retryable" ? "page" : null;
}

function isComplete<T>(resource: SourceResource<T>): boolean {
  return resource.status === "ready" && resource.nextCursor === null;
}

function isAbort(error: unknown): boolean {
  return error instanceof DOMException && error.name === "AbortError";
}

function isBlocked(status: ResourceStatus): boolean {
  return status === "blocked" || status === "permission_denied" || status === "error";
}

function failedResource<T>(key: string, error: unknown): SourceResource<T> {
  const { code } = mapBackupAssetsError(error, "repositories");
  return {
    ...emptyResource<T>(key, code === "permission_denied" ? "permission_denied" : "error"),
    featureDisabled: code === "feature_disabled",
  };
}

function appendUnique<T>(current: readonly T[], next: readonly T[], identity: (item: T) => string): T[] | null {
  const identities = new Set(current.map(identity));
  const combined = [...current];
  for (const item of next) {
    const key = identity(item);
    if (identities.has(key)) return null;
    identities.add(key);
    combined.push(item);
  }
  return combined;
}
