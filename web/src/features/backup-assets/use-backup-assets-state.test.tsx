import { act, renderHook, waitFor } from "@testing-library/react";
import { StrictMode, useLayoutEffect, useRef, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import type {
  AssetRef,
  AssetSearchResponse,
  BackupAsset,
  BackupAssetPage,
  BackupAssetFavorite,
  BackupAssetRecentAccess,
  BackupAssetTag,
  BackupAssetTagAssignment,
  BackupContentTicket,
  BackupRecoveryPoint,
  BackupRepository,
  CatalogProjection,
  CatalogStatus,
  SavedAssetSearch,
} from "@/types/domain";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import {
  clearStepUpProof as clearStoredStepUpProof,
  saveStepUpProof,
  type StepUpAction,
} from "@/lib/step-up-storage";
import {
  defaultBackupAssetsRouteState,
  type BackupAssetsRouteState,
} from "./backup-assets-route-state";
import {
  BACKUP_ASSETS_REQUEST_CHANNELS,
  backupAssetsResultRequestKey,
  useBackupAssetsState,
  useBackupAssetsRequestCoordinator,
} from "./use-backup-assets-state";

const {
  getBackupAssetMock,
  addFavoriteMock,
  assignTagMock,
  clearRecentMock,
  createSavedSearchMock,
  createTagMock,
  deleteSavedSearchMock,
  deleteTagMock,
  diffRecoveryPointsMock,
  getRecoveryPointMock,
  listBackupAssetsMock,
  listComposedSourcesMock,
  listBackupRepositoriesMock,
  listFavoritesMock,
  listRecentMock,
  listRecoveryPointsMock,
  listSavedSearchesMock,
  listTagsMock,
  removeFavoriteMock,
  searchMock,
  updateSavedSearchMock,
  updateTagMock,
  getRecoveryPointEvidenceMock,
  issueTicketMock,
  preparePreviewSourceMock,
  connectBackupRepositoryMock,
  getRecoveryPointCatalogStatusMock,
} = vi.hoisted(() => ({
  getBackupAssetMock: vi.fn(),
  addFavoriteMock: vi.fn(),
  assignTagMock: vi.fn(),
  clearRecentMock: vi.fn(),
  createSavedSearchMock: vi.fn(),
  createTagMock: vi.fn(),
  deleteSavedSearchMock: vi.fn(),
  deleteTagMock: vi.fn(),
  diffRecoveryPointsMock: vi.fn(),
  getRecoveryPointMock: vi.fn(),
  listBackupAssetsMock: vi.fn(),
  listComposedSourcesMock: vi.fn(),
  listBackupRepositoriesMock: vi.fn(),
  listFavoritesMock: vi.fn(),
  listRecentMock: vi.fn(),
  listRecoveryPointsMock: vi.fn(),
  listSavedSearchesMock: vi.fn(),
  listTagsMock: vi.fn(),
  removeFavoriteMock: vi.fn(),
  searchMock: vi.fn(),
  updateSavedSearchMock: vi.fn(),
  updateTagMock: vi.fn(),
  getRecoveryPointEvidenceMock: vi.fn(),
  issueTicketMock: vi.fn(),
  preparePreviewSourceMock: vi.fn(),
  connectBackupRepositoryMock: vi.fn(),
  getRecoveryPointCatalogStatusMock: vi.fn(),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    addFavorite: addFavoriteMock,
    assignTag: assignTagMock,
    clearRecent: clearRecentMock,
    connectBackupRepository: connectBackupRepositoryMock,
    createSavedSearch: createSavedSearchMock,
    createTag: createTagMock,
    deleteSavedSearch: deleteSavedSearchMock,
    deleteTag: deleteTagMock,
    diffRecoveryPoints: diffRecoveryPointsMock,
    getBackupAsset: getBackupAssetMock,
    getRecoveryPoint: getRecoveryPointMock,
    getRecoveryPointCatalogStatus: getRecoveryPointCatalogStatusMock,
    getRecoveryPointEvidence: getRecoveryPointEvidenceMock,
    issueTicket: issueTicketMock,
    preparePreviewSource: preparePreviewSourceMock,
    listBackupAssets: listBackupAssetsMock,
    listComposedSources: listComposedSourcesMock,
    listBackupRepositories: listBackupRepositoriesMock,
    listFavorites: listFavoritesMock,
    listRecent: listRecentMock,
    listRecoveryPoints: listRecoveryPointsMock,
    listSavedSearches: listSavedSearchesMock,
    listTags: listTagsMock,
    removeFavorite: removeFavoriteMock,
    search: searchMock,
    updateSavedSearch: updateSavedSearchMock,
    updateTag: updateTagMock,
  },
}));

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}

function rootDirectoryContext() {
  return { current: null, parent: null, breadcrumb: [] };
}

function directChildDirectoryContext(entryId: string, name = "nested") {
  const ref = { recoveryPointId: recoveryPoint.id, entryId };
  const current = { ref, name };
  return { current, parent: null, breadcrumb: [current] };
}

describe("useBackupAssetsRequestCoordinator", () => {
  it("aborts every channel predecessor and ignores its late resolution", async () => {
    const { result } = renderHook(() => useBackupAssetsRequestCoordinator(1));

    for (const channel of BACKUP_ASSETS_REQUEST_CHANNELS) {
      const first = deferred<string>();
      const second = deferred<string>();
      let firstSignal: AbortSignal | undefined;
      const commits: string[] = [];

      let firstRun!: Promise<unknown>;
      let secondRun!: Promise<unknown>;
      act(() => {
        firstRun = result.current.runLatest(
          channel,
          `${channel}:old`,
          (signal) => {
            firstSignal = signal;
            return first.promise;
          },
          (value) => commits.push(value)
        );
        secondRun = result.current.runLatest(
          channel,
          `${channel}:new`,
          () => second.promise,
          (value) => commits.push(value)
        );
      });

      expect(firstSignal?.aborted).toBe(true);
      await act(async () => {
        second.resolve("new");
        await secondRun;
        first.resolve("old");
        await firstRun;
      });
      expect(commits).toEqual(["new"]);
    }
  });

  it("rejects a response after selection generation changes", async () => {
    const request = deferred<string>();
    const commit = vi.fn();
    const { result, rerender } = renderHook(
      ({ generation }) => useBackupAssetsRequestCoordinator(generation),
      { initialProps: { generation: 1 } }
    );

    let run!: Promise<unknown>;
    act(() => {
      run = result.current.runLatest("entry", "entry:one", () => request.promise, commit);
    });
    rerender({ generation: 2 });
    await act(async () => {
      request.resolve("old selection");
      await run;
    });

    expect(commit).not.toHaveBeenCalled();
  });

  it("keeps selection-independent channel responses current when only the entry changes", async () => {
    const request = deferred<string>();
    const commit = vi.fn();
    const { result, rerender } = renderHook(
      ({ generation }) => useBackupAssetsRequestCoordinator(generation),
      { initialProps: { generation: 1 } }
    );

    let run!: Promise<unknown>;
    act(() => {
      run = result.current.runLatest("repositories", "repositories:first", () => request.promise, commit);
    });
    rerender({ generation: 2 });
    await act(async () => {
      request.resolve("current repository page");
      await run;
    });

    expect(commit).toHaveBeenCalledWith("current repository page");
  });

  it("aborts every active channel on unmount", () => {
    const signals: AbortSignal[] = [];
    const { result, unmount } = renderHook(() => useBackupAssetsRequestCoordinator(1));

    act(() => {
      for (const channel of BACKUP_ASSETS_REQUEST_CHANNELS) {
        void result.current.runLatest(
          channel,
          `${channel}:active`,
          (signal) => {
            signals.push(signal);
            return new Promise<never>(() => undefined);
          },
          () => undefined
        );
      }
    });
    unmount();

    expect(signals).toHaveLength(BACKUP_ASSETS_REQUEST_CHANNELS.length);
    expect(signals.every((signal) => signal.aborted)).toBe(true);
  });

  it("reports only a current non-abort failure", async () => {
    const onError = vi.fn();
    const { result } = renderHook(() => useBackupAssetsRequestCoordinator(1));

    await act(async () => {
      await result.current.runLatest(
        "diff",
        "diff:one",
        async () => {
          throw new Error("synthetic failure");
        },
        () => undefined,
        onError
      );
    });

    expect(onError).toHaveBeenCalledTimes(1);
  });
});

const repository: BackupRepository = {
  id: "a".repeat(32),
  providerKind: "restic",
  displayName: "Synthetic repository",
  description: "",
  versionMode: "native_snapshot",
  status: "online",
  capabilityRevision: 1,
  capabilities: {
    list: true,
    searchPath: true,
    openSequential: true,
    openRange: true,
    download: true,
    restore: true,
    diff: true,
    nativeHistory: true,
    reason: null,
  },
  immutabilityLevel: "backend_versioned",
  lastSeenAt: "2026-07-19T00:00:00Z",
  lastReconciledAt: "2026-07-19T00:00:00Z",
  createdAt: "2026-07-18T00:00:00Z",
  updatedAt: "2026-07-19T00:00:00Z",
  accessActive: true,
  lineages: [],
  catalog: {
    recoveryPointCount: 2,
    completeCatalogCount: 2,
    coverage: "complete",
    contentAvailability: { available: true, reason: null },
    permissions: { list: true, preview: true, download: true },
  },
};

const recoveryPoint: BackupRecoveryPoint = {
  id: "b".repeat(32),
  repositoryId: repository.id,
  lineage: { producingTaskId: 7, producingTaskRunId: 21 },
  semantics: "native_snapshot",
  state: "committed",
  physicalAvailability: "online",
  holdState: "none",
  immutabilityLevel: "backend_versioned",
  manifestDigest: "sha256:synthetic",
  entryCount: 1,
  logicalBytes: 12,
  capturedAt: "2026-07-19T00:00:00Z",
  committedAt: "2026-07-19T00:05:00Z",
  observedAt: "2026-07-19T00:05:00Z",
  capabilityRevision: 1,
  capabilities: repository.capabilities,
  createdAt: "2026-07-19T00:00:00Z",
  updatedAt: "2026-07-19T00:05:00Z",
  producingTaskName: "Synthetic task",
  producingNodeId: 3,
  producingNodeName: "synthetic-node",
  catalog: {
    status: "available",
    value: {
      generation: null,
      latestBuild: null,
      coverage: {
        status: "complete",
        indexedEntries: 1,
        expectedEntries: 1,
        manifestDigest: "sha256:synthetic",
        observedAt: "2026-07-19T00:05:00Z",
      },
      staleness: { status: "fresh", observedAt: "2026-07-19T00:05:00Z", reason: null },
      contentAvailability: { available: true, reason: null },
      permissions: { list: true, preview: true, download: true },
    },
  },
};

function readyCatalogStatus() {
  if (recoveryPoint.catalog.status !== "available") {
    throw new Error("synthetic recovery point must expose Catalog status");
  }
  return {
    status: "available" as const,
    value: {
      ...recoveryPoint.catalog.value,
      generation: {
        id: "3".repeat(32),
        sequence: 1,
        state: "complete" as const,
        startedAt: "2026-07-19T00:00:00Z",
        finishedAt: "2026-07-19T00:00:01Z",
        errorCode: "" as const,
        correlationId: "",
      },
    },
  };
}

function staleCatalogStatus(latestBuildState: "building" | "failed" | "partial") {
  const ready = readyCatalogStatus();
  return {
    status: "available" as const,
    value: {
      ...ready.value,
      staleness: { status: "stale" as const, observedAt: "2026-07-19T00:06:00Z", reason: null },
      latestBuild: {
        id: "4".repeat(32),
        sequence: 2,
        state: latestBuildState,
        startedAt: "2026-07-19T00:06:00Z",
        finishedAt: latestBuildState === "building" ? null : "2026-07-19T00:06:01Z",
        errorCode: (latestBuildState === "failed" ? "catalog_build_failed" : "") as "catalog_build_failed" | "",
        correlationId: "",
      },
    },
  };
}

function buildingCatalogStatus() {
  const ready = readyCatalogStatus();
  return {
    status: "available" as const,
    value: {
      ...ready.value,
      generation: { ...ready.value.generation!, state: "building" as const, finishedAt: null },
      coverage: { ...ready.value.coverage, status: "building" as const },
      contentAvailability: { available: false, reason: null },
    },
  };
}

const asset: BackupAsset = {
  ref: { recoveryPointId: recoveryPoint.id, entryId: "c".repeat(64) },
  parentRef: null,
  name: "synthetic-config.yaml",
  entryType: "file",
  size: 12,
  modifiedAt: "2026-07-19T00:00:00Z",
  mode: "0640",
  owner: "operator",
  mimeType: "text/yaml",
  fingerprintStrength: "strong",
  breadcrumb: [],
};

function useBackupAssetsStateWithTransitionRenew(
  route: BackupAssetsRouteState,
  renewDuringTransition: boolean
) {
  const controller = useBackupAssetsState({ token: "test-token", route });
  const previousEntryRef = useRef(route.entryId);

  useLayoutEffect(() => {
    if (renewDuringTransition && previousEntryRef.current !== route.entryId) {
      controller.actions.renewPreview();
    }
    previousEntryRef.current = route.entryId;
  }, [controller.actions, renewDuringTransition, route.entryId]);

  return controller;
}

function useBackupAssetsStateWithTransitionRetry(
  route: BackupAssetsRouteState,
  retryDuringTransition: boolean,
) {
  const controller = useBackupAssetsState({ token: "test-token", role: "operator", route });
  const previousNodeRef = useRef(route.nodeId);

  useLayoutEffect(() => {
    if (retryDuringTransition && previousNodeRef.current !== route.nodeId) {
      controller.actions.retryPreview();
    }
    previousNodeRef.current = route.nodeId;
  }, [controller.actions, retryDuringTransition, route.nodeId]);

  return controller;
}

function useBackupAssetsStateWithLayoutObservation(
  token: string | null,
  route: BackupAssetsRouteState,
  onLayout: (content: ReturnType<typeof useBackupAssetsState>["content"]) => void,
) {
  const controller = useBackupAssetsState({ token, role: "operator", route });
  useLayoutEffect(() => onLayout(controller.content), [controller.content, onLayout, route]);
  return controller;
}

describe("useBackupAssetsState", () => {
  beforeEach(() => {
    sessionStorage.clear();
    getBackupAssetMock.mockReset();
    addFavoriteMock.mockReset();
    assignTagMock.mockReset();
    clearRecentMock.mockReset();
    createSavedSearchMock.mockReset();
    createTagMock.mockReset();
    deleteSavedSearchMock.mockReset();
    deleteTagMock.mockReset();
    diffRecoveryPointsMock.mockReset();
    getRecoveryPointMock.mockReset();
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: recoveryPoint });
    getRecoveryPointEvidenceMock.mockReset();
    issueTicketMock.mockReset();
    preparePreviewSourceMock.mockReset();
    preparePreviewSourceMock.mockResolvedValue(readyCatalogStatus());
    connectBackupRepositoryMock.mockReset();
    getRecoveryPointCatalogStatusMock.mockReset();
    getRecoveryPointCatalogStatusMock.mockResolvedValue(readyCatalogStatus());
    listBackupAssetsMock.mockReset();
    listComposedSourcesMock.mockReset();
    listBackupRepositoriesMock.mockReset();
    listFavoritesMock.mockReset();
    listRecentMock.mockReset();
    listRecoveryPointsMock.mockReset();
    listSavedSearchesMock.mockReset();
    listTagsMock.mockReset();
    removeFavoriteMock.mockReset();
    searchMock.mockReset();
    updateSavedSearchMock.mockReset();
    updateTagMock.mockReset();
  });

  it("loads typed repository projections through the latest-request coordinator", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });

    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    expect(result.current.repositories.status).toBe("loading");
    await waitFor(() => expect(result.current.repositories.status).toBe("ready"));
    expect(result.current.repositories.items).toEqual([{ status: "available", value: repository }]);
    expect(listBackupRepositoriesMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({ signal: expect.any(AbortSignal) })
    );
  });

  it("maps feature-disabled API failure to a closed blocked resource", async () => {
    listBackupRepositoriesMock.mockRejectedValue(
      new ApiError(503, "raw /private/provider/path", {
        code: 503,
        data: { reason: { code: "feature_disabled", params: {} } },
      })
    );

    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    await waitFor(() => expect(result.current.repositories.status).toBe("blocked"));
    expect(result.current.repositories.error).toMatchObject({ code: "feature_disabled" });
    expect(JSON.stringify(result.current.repositories)).not.toContain("private/provider");
  });

  it("loads exact recovery-point context and a server-ordered directory page", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: asset }],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });

    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      sort: "name" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(result.current.recoveryPoints.status).toBe("ready"));
    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(result.current.selectedRecoveryPoint).toEqual(recoveryPoint);
    expect(result.current.state.result.rows[0]).toMatchObject({ source: "browse", asset });
    expect(listRecoveryPointsMock).toHaveBeenCalledWith(
      "test-token",
      repository.id,
      expect.objectContaining({ sort: "captured_desc", signal: expect.any(AbortSignal) })
    );
    expect(listBackupAssetsMock).toHaveBeenCalledWith(
      "test-token",
      recoveryPoint.id,
      expect.objectContaining({ sort: "name_desc", signal: expect.any(AbortSignal) })
    );
  });

  it("filters a root file by its exact generation and clears the previous selection", async () => {
    const catalog = readyCatalogStatus();
    const generationId = catalog.value.generation.id;
    const point = { ...recoveryPoint, composedSource: true as const, catalog };
    const second = { ...asset, name: "unrelated.yaml", ref: { ...asset.ref, entryId: "d".repeat(64) } };
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: point });
    listBackupRepositoriesMock.mockResolvedValue({ items: [{ status: "available", value: repository }], nextCursor: null });
    listRecoveryPointsMock.mockResolvedValue({ items: [{ status: "available", value: point }], nextCursor: null });
    listComposedSourcesMock.mockResolvedValue({
      status: "available",
      value: { recoveryPointId: point.id, catalogGenerationId: generationId, sources: [{
        id: "single-file",
        kind: "files",
        output: asset.name,
        capturedAt: point.createdAt,
        verified: true,
        outputRef: asset.ref,
        outputType: "file",
        parentRef: null,
      }] },
    });
    listBackupAssetsMock.mockImplementation(async (_token, _pointId, options) => ({
      items: (options.onlyEntryId ? [asset] : [asset, second]).map((value) => ({ status: "available", value })),
      nextCursor: null,
      directory: rootDirectoryContext(),
    }));
    const route = { ...defaultBackupAssetsRouteState("data"), repositoryId: repository.id, recoveryPointId: point.id };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route, onSourceNavigate: vi.fn() }));
    await waitFor(() => expect(result.current.composedSources.status).toBe("ready"));
    await waitFor(() => expect(result.current.state.result.rows).toHaveLength(2));

    act(() => result.current.actions.toggleSelection(second.ref));
    expect(result.current.state.selection.size).toBe(1);
    act(() => result.current.composedSources.select("single-file"));
    await waitFor(() => expect(result.current.state.result.rows.map((row) => row.ref)).toEqual([asset.ref]));
    expect(result.current.state.selection.size).toBe(0);
    expect(listBackupAssetsMock).toHaveBeenLastCalledWith("test-token", point.id, expect.objectContaining({
      catalogGenerationId: generationId, onlyEntryId: asset.ref.entryId,
    }));
  });

  it("loads the exact opaque directory context again after a deep-link reload", async () => {
    const directoryId = "d".repeat(64);
    const directory = directChildDirectoryContext(directoryId, "empty-deep-link");
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({ items: [], nextCursor: null, directory });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      parentEntryId: directoryId,
    };

    const first = renderHook(() => useBackupAssetsState({ token: "test-token", route }));
    await waitFor(() => expect(first.result.current.state.result.directory).toEqual(directory));
    first.unmount();
    const reloaded = renderHook(() => useBackupAssetsState({ token: "test-token", route }));
    await waitFor(() => expect(reloaded.result.current.state.result.directory).toEqual(directory));

    expect(listBackupAssetsMock).toHaveBeenCalledTimes(2);
    expect(listBackupAssetsMock).toHaveBeenLastCalledWith(
      "test-token",
      recoveryPoint.id,
      expect.objectContaining({
        parent: { recoveryPointId: recoveryPoint.id, entryId: directoryId },
        signal: expect.any(AbortSignal),
      }),
    );
    expect(JSON.stringify(reloaded.result.current.state.result)).not.toContain("/");
  });

  it("aborts rapid directory navigation and ignores the late page", async () => {
    const firstId = "d".repeat(64);
    const secondId = "e".repeat(64);
    const firstPage = deferred<BackupAssetPage>();
    const secondPage = deferred<BackupAssetPage>();
    let firstSignal: AbortSignal | undefined;
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockImplementation(
      (_token: string, _recoveryPointId: string, options: { parent?: AssetRef; signal: AbortSignal }) => {
        if (options.parent?.entryId === firstId) {
          firstSignal = options.signal;
          return firstPage.promise;
        }
        return secondPage.promise;
      },
    );
    const firstRoute = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      parentEntryId: firstId,
    };
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", route }),
      { initialProps: { route: firstRoute } },
    );
    await waitFor(() => expect(listBackupAssetsMock).toHaveBeenCalledTimes(1));

    rerender({ route: { ...firstRoute, parentEntryId: secondId } });
    await waitFor(() => expect(listBackupAssetsMock).toHaveBeenCalledTimes(2));
    expect(firstSignal?.aborted).toBe(true);

    await act(async () => {
      secondPage.resolve({
        items: [],
        nextCursor: null,
        directory: directChildDirectoryContext(secondId, "second"),
      });
      await secondPage.promise;
    });
    await waitFor(() => expect(result.current.state.result.directory?.current?.ref.entryId).toBe(secondId));

    await act(async () => {
      firstPage.resolve({
        items: [],
        nextCursor: null,
        directory: directChildDirectoryContext(firstId, "first"),
      });
      await firstPage.promise;
    });
    expect(result.current.state.result.directory?.current?.ref.entryId).toBe(secondId);
  });

  it("does not reload directory results for entry, inspector, or layout-only route changes", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: asset }],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    getBackupAssetMock.mockResolvedValue({ status: "available", value: asset });

    const initialRoute = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", route }),
      { initialProps: { route: initialRoute } }
    );

    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(listBackupAssetsMock).toHaveBeenCalledTimes(1);

    rerender({ route: { ...initialRoute, entryId: asset.ref.entryId } });
    await waitFor(() => expect(result.current.selectedEntry.status).toBe("ready"));

    rerender({
      route: {
        ...initialRoute,
        entryId: asset.ref.entryId,
        inspectorTab: "metadata",
        layout: "grid",
      },
    });

    await waitFor(() => expect(result.current.state.route.layout).toBe("grid"));
    expect(listBackupAssetsMock).toHaveBeenCalledTimes(1);
  });

  it("preserves partial Catalog coverage for a zero-row directory", async () => {
    if (recoveryPoint.catalog.status !== "available") {
      throw new Error("synthetic recovery point must expose Catalog status");
    }
    const baseCatalog = recoveryPoint.catalog.value;
    const partialRecoveryPoint: BackupRecoveryPoint = {
      ...recoveryPoint,
      physicalAvailability: "offline",
      catalog: {
        status: "available",
        value: {
          ...baseCatalog,
          coverage: {
            ...baseCatalog.coverage,
            status: "partial",
            indexedEntries: 0,
            expectedEntries: 12,
          },
          contentAvailability: {
            available: false,
            reason: { code: "repository_offline", params: {} },
          },
        },
      },
    };
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: partialRecoveryPoint });
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: partialRecoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: partialRecoveryPoint.id,
    };

    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(result.current.state.result).toMatchObject({
      rows: [],
      coverage: "partial",
      authoritativeEmpty: false,
    });
  });

  it("blocks and repairs a repository/recovery-point mismatch before browsing", async () => {
    const mismatchedRecoveryPoint: BackupRecoveryPoint = {
      ...recoveryPoint,
      repositoryId: "d".repeat(32),
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({ items: [], nextCursor: null });
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: mismatchedRecoveryPoint });
    const onRouteRepair = vi.fn();
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      parentEntryId: "e".repeat(64),
      entryId: asset.ref.entryId,
    };

    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route, onRouteRepair })
    );

    await waitFor(() => expect(getRecoveryPointMock).toHaveBeenCalledWith(
      "test-token",
      recoveryPoint.id,
      expect.any(AbortSignal)
    ));
    await waitFor(() =>
      expect(onRouteRepair).toHaveBeenCalledWith({
        reason: "recovery_point_mismatch",
        translationKey: "backupAssets.errors.recoveryPointMismatch",
        patch: {
          recoveryPointId: undefined,
          parentEntryId: undefined,
          entryId: undefined,
        },
      })
    );
    expect(result.current.semanticIssue?.reason).toBe("recovery_point_mismatch");
    expect(listBackupAssetsMock).not.toHaveBeenCalled();
  });

  it("blocks an exact recovery point outside the legacy task context without choosing a replacement", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    const onRouteRepair = vi.fn();
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      taskId: 99,
      recoveryPointId: recoveryPoint.id,
      entryId: asset.ref.entryId,
    };

    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route, onRouteRepair })
    );

    await waitFor(() =>
      expect(onRouteRepair).toHaveBeenCalledWith({
        reason: "recovery_point_task_mismatch",
        translationKey: "backupAssets.errors.recoveryPointTaskMismatch",
        patch: {
          recoveryPointId: undefined,
          parentEntryId: undefined,
          entryId: undefined,
        },
      })
    );
    expect(result.current.semanticIssue?.reason).toBe("recovery_point_task_mismatch");
    expect(result.current.state.route.taskId).toBe(99);
    expect(listBackupAssetsMock).not.toHaveBeenCalled();
  });

  it.each(["retired", "expired"] as const)(
    "keeps exact %s recovery-point facts while repairing dependent asset state",
    async (lifecycle) => {
      const unavailableRecoveryPoint: BackupRecoveryPoint = {
        ...recoveryPoint,
        state: lifecycle,
      };
      listBackupRepositoriesMock.mockResolvedValue({
        items: [{ status: "available", value: repository }],
        nextCursor: null,
      });
      listRecoveryPointsMock.mockResolvedValue({
        items: [{ status: "available", value: unavailableRecoveryPoint }],
        nextCursor: null,
      });
      getRecoveryPointMock.mockResolvedValue({ status: "available", value: unavailableRecoveryPoint });
      const onRouteRepair = vi.fn();
      const route = {
        ...defaultBackupAssetsRouteState("data"),
        repositoryId: repository.id,
        recoveryPointId: unavailableRecoveryPoint.id,
        parentEntryId: "e".repeat(64),
        entryId: asset.ref.entryId,
      };

      const { result } = renderHook(() =>
        useBackupAssetsState({ token: "test-token", route, onRouteRepair })
      );

      await waitFor(() =>
        expect(onRouteRepair).toHaveBeenCalledWith({
          reason: `recovery_point_${lifecycle}`,
          translationKey: `backupAssets.errors.recoveryPoint${lifecycle === "retired" ? "Retired" : "Expired"}`,
          patch: { parentEntryId: undefined, entryId: undefined },
        })
      );
      expect(result.current.selectedRecoveryPoint).toEqual(unavailableRecoveryPoint);
      expect(result.current.semanticIssue?.reason).toBe(`recovery_point_${lifecycle}`);
      expect(listBackupAssetsMock).not.toHaveBeenCalled();
    }
  );

  it("reports a missing exact recovery point without dropping it from the route", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({ items: [], nextCursor: null });
    getRecoveryPointMock.mockRejectedValue(
      new ApiError(404, "raw missing recovery point", { code: 404, data: null })
    );
    const onRouteRepair = vi.fn();
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: asset.ref.entryId,
    };

    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route, onRouteRepair })
    );

    await waitFor(() => expect(result.current.semanticIssue?.reason).toBe("recovery_point_missing"));
    expect(onRouteRepair).not.toHaveBeenCalled();
    expect(result.current.selectedRecoveryPoint).toBeNull();
    expect(getBackupAssetMock).not.toHaveBeenCalled();
    expect(listBackupAssetsMock).not.toHaveBeenCalled();
  });

  it.each([
    {
      state: "failed" as const,
      physicalAvailability: "online" as const,
      reason: "recovery_point_failed",
      translationKey: "backupAssets.errors.recoveryPointFailed",
    },
    {
      state: "purge_blocked" as const,
      physicalAvailability: "online" as const,
      reason: "recovery_point_purge_blocked",
      translationKey: "backupAssets.errors.recoveryPointPurgeBlocked",
    },
    {
      state: "committed" as const,
      physicalAvailability: "missing" as const,
      reason: "recovery_point_physical_missing",
      translationKey: "backupAssets.errors.recoveryPointPhysicalMissing",
    },
  ])("blocks $reason without substituting another point", async ({
    state,
    physicalAvailability,
    reason,
    translationKey,
  }) => {
    const blockedRecoveryPoint: BackupRecoveryPoint = {
      ...recoveryPoint,
      state,
      physicalAvailability,
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: blockedRecoveryPoint }],
      nextCursor: null,
    });
    getRecoveryPointMock.mockResolvedValue({ status: "available", value: blockedRecoveryPoint });
    const onRouteRepair = vi.fn();
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: blockedRecoveryPoint.id,
      entryId: asset.ref.entryId,
    };

    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route, onRouteRepair })
    );

    await waitFor(() =>
      expect(onRouteRepair).toHaveBeenCalledWith({
        reason,
        translationKey,
        patch: { parentEntryId: undefined, entryId: undefined },
      })
    );
    expect(result.current.selectedRecoveryPoint).toEqual(blockedRecoveryPoint);
    expect(listBackupAssetsMock).not.toHaveBeenCalled();
  });

  it("commits an exact entry after its directory page resolves first", async () => {
    const directoryRequest = deferred<{
      items: Array<{ status: "available"; value: BackupAsset }>;
      nextCursor: null;
      directory: ReturnType<typeof rootDirectoryContext>;
    }>();
    const entryRequest = deferred<{ status: "available"; value: BackupAsset }>();
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockReturnValue(directoryRequest.promise);
    getBackupAssetMock.mockReturnValue(entryRequest.promise);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: asset.ref.entryId,
    };

    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));
    await waitFor(() => expect(getBackupAssetMock).toHaveBeenCalledTimes(1));

    await act(async () => {
      directoryRequest.resolve({
        items: [{ status: "available", value: asset }],
        nextCursor: null,
        directory: rootDirectoryContext(),
      });
      await directoryRequest.promise;
    });
    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));

    await act(async () => {
      entryRequest.resolve({ status: "available", value: asset });
      await entryRequest.promise;
    });

    expect(result.current.selectedEntry).toEqual({ status: "ready", value: asset });
  });

  it("commits a same-context directory page after entry selection changes while rejecting the old entry", async () => {
    const nextAsset: BackupAsset = {
      ...asset,
      ref: { recoveryPointId: recoveryPoint.id, entryId: "d".repeat(64) },
      name: "synthetic-next.yaml",
    };
    const directoryRequest = deferred<{
      items: Array<{ status: "available"; value: BackupAsset }>;
      nextCursor: null;
      directory: ReturnType<typeof rootDirectoryContext>;
    }>();
    const oldEntryRequest = deferred<{ status: "available"; value: BackupAsset }>();
    const nextEntryRequest = deferred<{ status: "available"; value: BackupAsset }>();
    let oldEntrySignal: AbortSignal | undefined;
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockReturnValue(directoryRequest.promise);
    getBackupAssetMock
      .mockImplementationOnce((_token, _ref, signal: AbortSignal) => {
        oldEntrySignal = signal;
        return oldEntryRequest.promise;
      })
      .mockReturnValueOnce(nextEntryRequest.promise);
    const initialRoute = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: asset.ref.entryId,
    };
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", route }),
      { initialProps: { route: initialRoute } }
    );
    await waitFor(() => expect(getBackupAssetMock).toHaveBeenCalledTimes(1));

    rerender({ route: { ...initialRoute, entryId: nextAsset.ref.entryId } });
    await waitFor(() => expect(getBackupAssetMock).toHaveBeenCalledTimes(2));
    expect(oldEntrySignal?.aborted).toBe(true);

    await act(async () => {
      directoryRequest.resolve({
        items: [
          { status: "available", value: asset },
          { status: "available", value: nextAsset },
        ],
        nextCursor: null,
        directory: rootDirectoryContext(),
      });
      await directoryRequest.promise;
    });
    await waitFor(() => expect(result.current.state.result.rows).toHaveLength(2));

    await act(async () => {
      oldEntryRequest.resolve({ status: "available", value: asset });
      await oldEntryRequest.promise;
    });
    expect(result.current.selectedEntry).toEqual({ status: "loading", value: null });

    await act(async () => {
      nextEntryRequest.resolve({ status: "available", value: nextAsset });
      await nextEntryRequest.promise;
    });
    expect(result.current.selectedEntry).toEqual({ status: "ready", value: nextAsset });
    expect(listBackupAssetsMock).toHaveBeenCalledTimes(1);
  });

  it("executes an opaque saved search without serializing a raw query", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    searchMock.mockResolvedValue({
      status: "available",
      value: {
        queryGeneration: "d".repeat(64),
        indexes: [],
        items: [{ ref: asset.ref, asset, hitFields: ["name"], score: 1, snippet: null }],
        nextCursor: null,
        total: 1,
        totalRelation: "exact",
        authoritativeEmpty: false,
        coverage: { status: "complete" },
        suggestions: [],
        capabilities: { metadata: true, content: false },
        permissions: { list: true, secretReveal: false },
      },
    });
    const savedSearchId = "e".repeat(32);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      savedSearchId,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const historyReplace = vi.spyOn(window.history, "replaceState");
    const storageWrite = vi.spyOn(Storage.prototype, "setItem");
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({ savedSearchId, signal: expect.any(AbortSignal) })
    );
    expect(result.current.state.result.rows[0]).toMatchObject({ source: "search", asset });
    expect(historyReplace).not.toHaveBeenCalled();
    expect(storageWrite).not.toHaveBeenCalled();
    historyReplace.mockRestore();
    storageWrite.mockRestore();
  });

  it("executes a temporary current-point query from reducer memory", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock.mockResolvedValue({
      status: "available",
      value: {
        queryGeneration: "f".repeat(64),
        indexes: [],
        items: [{ ref: asset.ref, asset, hitFields: ["name"], score: 1, snippet: null }],
        nextCursor: null,
        total: 1,
        totalRelation: "exact",
        authoritativeEmpty: false,
        coverage: { status: "complete" },
        suggestions: [],
        capabilities: { metadata: true, content: false },
        permissions: { list: true, secretReveal: false },
      },
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    act(() => result.current.actions.executeSearch("synthetic term"));
    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        query: expect.objectContaining({
          schemaVersion: 1,
          root: nameOrPathRoot("synthetic term"),
          scope: {
            mode: "exact_points",
            repositoryIds: [],
            taskIds: [],
            recoveryPointIds: [recoveryPoint.id],
          },
          cursor: null,
        }),
        signal: expect.any(AbortSignal),
      })
    );
    expect(result.current.state.searchDraft).toBe("synthetic term");
    expect(result.current.state.submittedSearchQuery).toBe("synthetic term");
  });

  it("searches filenames with metadata name so docker matches docker-compose.yml without content coverage", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    const compose = { ...asset, name: "docker-compose.yml" };
    searchMock.mockResolvedValue({
      status: "available",
      value: {
        queryGeneration: "f".repeat(64),
        indexes: [],
        items: [{ ref: compose.ref, asset: compose, hitFields: ["name"], score: 1, snippet: null }],
        nextCursor: null,
        total: 1,
        totalRelation: "exact",
        authoritativeEmpty: false,
        coverage: { status: "complete" },
        suggestions: [],
        capabilities: { metadata: true, content: false },
        permissions: { list: true, secretReveal: false },
      },
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    act(() => result.current.actions.executeSearch("docker"));
    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        query: expect.objectContaining({
          root: nameOrPathRoot("docker"),
        }),
      }),
    );
    expect(result.current.state.result).toMatchObject({
      coverage: "complete",
      rows: [expect.objectContaining({ asset: expect.objectContaining({ name: "docker-compose.yml" }) })],
    });
  });

  it("searches directory path segments with metadata name-or-path so a path-only hit stays complete", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    const statement = { ...asset, name: "statement.txt" };
    searchMock.mockResolvedValue({
      status: "available",
      value: {
        queryGeneration: "f".repeat(64),
        indexes: [],
        items: [{ ref: statement.ref, asset: statement, hitFields: ["path"], score: 1, snippet: null }],
        nextCursor: null,
        total: 1,
        totalRelation: "exact",
        authoritativeEmpty: false,
        coverage: { status: "complete" },
        suggestions: [],
        capabilities: { metadata: true, content: false },
        permissions: { list: true, secretReveal: false },
      },
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    act(() => result.current.actions.executeSearch("payables"));
    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        query: expect.objectContaining({
          root: nameOrPathRoot("payables"),
        }),
      }),
    );
    expect(result.current.state.result).toMatchObject({
      coverage: "complete",
      rows: [expect.objectContaining({
        asset: expect.objectContaining({ name: "statement.txt" }),
        hitFields: ["path"],
      })],
    });
  });


  it("executes a type-only current-point search without inventing query text", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock.mockResolvedValue({
      status: "available",
      value: {
        queryGeneration: "1".repeat(64),
        indexes: [],
        items: [{ ref: asset.ref, asset, hitFields: ["type"], score: 1, snippet: null }],
        nextCursor: null,
        total: 1,
        totalRelation: "exact",
        authoritativeEmpty: false,
        coverage: { status: "complete" },
        suggestions: [],
        capabilities: { metadata: true, content: false },
        permissions: { list: true, secretReveal: false },
      },
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      types: ["file" as const],
      sort: "relevance" as const,
      direction: "desc" as const,
    };

    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        query: expect.objectContaining({
          root: { op: "type", values: ["file"] },
          cursor: null,
        }),
      })
    );
    expect(result.current.state.searchDraft).toBe("");
  });

  it("ands a name-or-path term with the selected type filter", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock.mockResolvedValue(availableSearchProjection(null));
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      types: ["file" as const],
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(searchMock).toHaveBeenCalled());
    searchMock.mockClear();
    act(() => result.current.actions.executeSearch("payables"));
    await waitFor(() => expect(searchMock).toHaveBeenCalled());
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        query: expect.objectContaining({
          root: {
            op: "and",
            children: [
              nameOrPathRoot("payables"),
              { op: "type", values: ["file"] },
            ],
          },
        }),
      }),
    );
  });

  it("includes node, backup set, and task identity in the result request key", () => {
    const base = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      nodeId: 3,
      backupSetId: "1".repeat(32),
      taskId: 7,
    };
    expect(backupAssetsResultRequestKey(base)).not.toEqual(
      backupAssetsResultRequestKey({ ...base, nodeId: 4 })
    );
    expect(backupAssetsResultRequestKey(base)).not.toEqual(
      backupAssetsResultRequestKey({ ...base, backupSetId: "2".repeat(32) })
    );
    expect(backupAssetsResultRequestKey(base)).not.toEqual(
      backupAssetsResultRequestKey({ ...base, taskId: 8 })
    );
  });

  it("does not commit a previous node's search response after the source context changes", async () => {
    const first = deferred<CatalogProjection<AssetSearchResponse>>();
    const composeAsset = {
      ...asset,
      name: "docker-compose.yml",
      ref: { ...asset.ref, entryId: "d".repeat(64) },
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: composeAsset }],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    searchMock.mockImplementationOnce(() => first.promise);
    const initialRoute = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      nodeId: 3,
      backupSetId: "1".repeat(32),
      taskId: 7,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", route }),
      { initialProps: { route: initialRoute } }
    );

    act(() => result.current.actions.executeSearch("docker"));
    rerender({
      route: { ...initialRoute, nodeId: 4, backupSetId: "2".repeat(32), taskId: 8 },
    });
    await act(async () => {
      first.resolve(availableSearchProjection(null));
      await first.promise;
    });

    expect(result.current.state.result.rows).toEqual([]);
    expect(result.current.state.result.status).not.toBe("ready");
  });

  it("clears a docker search and restores directory rows on the selected recovery point", async () => {
    const composeAsset = {
      ...asset,
      name: "docker-compose.yml",
      ref: { ...asset.ref, entryId: "d".repeat(64) },
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: composeAsset }],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    searchMock.mockRejectedValue(new ApiError(503, "raw index unavailable", null));
    const browseRoute = {
      ...defaultBackupAssetsRouteState("data"),
      nodeId: 3,
      backupSetId: "1".repeat(32),
      taskId: 7,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", route }),
      { initialProps: { route: browseRoute } }
    );

    await waitFor(() => expect(result.current.state.result.rows).toEqual([
      expect.objectContaining({ asset: expect.objectContaining({ name: "docker-compose.yml" }) }),
    ]));

    rerender({
      route: {
        ...browseRoute,
        view: "search" as const,
        sort: "relevance" as const,
        direction: "desc" as const,
      },
    });
    act(() => result.current.actions.executeSearch("docker"));
    await waitFor(() => expect(result.current.state.result.status).toBe("failed"));
    expect(result.current.state.result.error?.translationKey).toBe("backupAssets.errors.temporarilyUnavailable");
    expect(result.current.state.submittedSearchQuery).toBe("docker");

    act(() => result.current.actions.clearSearch());
    expect(result.current.state.submittedSearchQuery).toBeNull();
    expect(result.current.state.result.rows).toEqual([]);

    rerender({ route: browseRoute });
    await waitFor(() => expect(result.current.state.result.rows).toEqual([
      expect.objectContaining({ asset: expect.objectContaining({ name: "docker-compose.yml" }) }),
    ]));
  });

  it("paginates and recovers a stale cursor from the submitted query snapshot", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock
      .mockResolvedValueOnce(availableSearchProjection("stale-cursor"))
      .mockRejectedValueOnce(new ApiError(409, "raw stale cursor", { code: 409 }))
      .mockResolvedValueOnce(availableSearchProjection(null));
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    act(() => result.current.actions.executeSearch("docker"));
    await waitFor(() => expect(result.current.state.result.nextCursor).toBe("stale-cursor"));
    act(() => result.current.actions.setSearchDraft("compose"));
    act(() => result.current.actions.loadMore());
    await waitFor(() => expect(searchMock).toHaveBeenCalledTimes(3));
    expect(searchMock.mock.calls[1]?.[1]).toEqual(expect.objectContaining({
      query: expect.objectContaining({
        root: nameOrPathRoot("docker"),
        cursor: "stale-cursor",
      }),
    }));
    expect(searchMock.mock.calls[2]?.[1]).toEqual(expect.objectContaining({
      query: expect.objectContaining({
        root: nameOrPathRoot("docker"),
        cursor: null,
      }),
    }));
    expect(result.current.state.searchDraft).toBe("compose");
    expect(result.current.state.submittedSearchQuery).toBe("docker");
  });

  it("defers temporary execution until the saved route is no longer active", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock.mockResolvedValue(availableSearchProjection(null));
    const savedSearchId = "e".repeat(32);
    const savedRoute: BackupAssetsRouteState = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      savedSearchId,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", route }),
      { initialProps: { route: savedRoute } },
    );

    await waitFor(() => expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({ savedSearchId, signal: expect.any(AbortSignal) }),
    ));
    searchMock.mockClear();
    act(() => result.current.actions.executeSearch("docker", "current"));
    expect(searchMock).not.toHaveBeenCalled();
    expect(result.current.state.submittedSearchQuery).toBe("docker");

    rerender({
      route: {
        ...defaultBackupAssetsRouteState("data"),
        view: "search" as const,
        repositoryId: repository.id,
        recoveryPointId: recoveryPoint.id,
        sort: "relevance" as const,
        direction: "desc" as const,
      },
    });
    await waitFor(() => expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        query: expect.objectContaining({
          root: nameOrPathRoot("docker"),
          scope: expect.objectContaining({
            mode: "exact_points",
            recoveryPointIds: [recoveryPoint.id],
          }),
        }),
      }),
    ));
  });

  it("retains prior search rows and retries the exact cursor after a page failure", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock
      .mockResolvedValueOnce(availableSearchProjection("exact-cursor"))
      .mockRejectedValueOnce(new ApiError(503, "raw index unavailable", null))
      .mockResolvedValueOnce(availableSearchProjection(null));
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    act(() => result.current.actions.executeSearch("docker"));
    await waitFor(() => expect(result.current.state.result.nextCursor).toBe("exact-cursor"));
    const firstPageRows = result.current.state.result.rows;
    expect(firstPageRows.length).toBeGreaterThan(0);
    act(() => result.current.actions.loadMore());
    await waitFor(() => expect(result.current.state.result.status).toBe("failed"));
    expect(result.current.state.result.rows).toEqual(firstPageRows);
    expect(result.current.state.result.nextCursor).toBe("exact-cursor");

    act(() => result.current.actions.loadMore());
    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(searchMock.mock.calls[1]?.[1]).toEqual(expect.objectContaining({
      query: expect.objectContaining({ cursor: "exact-cursor" }),
    }));
    expect(searchMock.mock.calls[2]?.[1]).toEqual(expect.objectContaining({
      query: expect.objectContaining({ cursor: "exact-cursor" }),
    }));
  });

  it("retries a first-page temporary search failure through refreshResults", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock
      .mockRejectedValueOnce(new ApiError(503, "raw index unavailable", null))
      .mockResolvedValueOnce(availableSearchProjection(null));
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    act(() => result.current.actions.executeSearch("docker"));
    await waitFor(() => expect(result.current.state.result.status).toBe("failed"));
    act(() => result.current.actions.setSearchDraft("unfinished edit"));
    act(() => result.current.actions.refreshResults());
    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(searchMock).toHaveBeenCalledTimes(2);
    expect(result.current.state.submittedSearchQuery).toBe("docker");
    expect(result.current.state.searchDraft).toBe("unfinished edit");
    expect(searchMock.mock.calls[1]?.[1]).toEqual(expect.objectContaining({ query: expect.objectContaining({ root: nameOrPathRoot("docker") }) }));
  });
  it("reloads the active result when the global refresh generation advances", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: asset }],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const { result, rerender } = renderHook(
      ({ refreshVersion }) => useBackupAssetsState({ token: "test-token", route, refreshVersion }),
      { initialProps: { refreshVersion: 0 } }
    );
    await waitFor(() => expect(result.current.state.result.rows).toHaveLength(1));
    listBackupAssetsMock.mockClear();
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: asset }],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    rerender({ refreshVersion: 1 });
    await waitFor(() => expect(listBackupAssetsMock).toHaveBeenCalled());
    expect(listBackupAssetsMock.mock.calls.at(-1)?.[2]).not.toHaveProperty("cursor");
    expect(listBackupRepositoriesMock).toHaveBeenCalledTimes(2);
    expect(listRecoveryPointsMock).toHaveBeenCalledTimes(2);
    expect(getRecoveryPointMock).toHaveBeenCalledTimes(2);
  });

  it("derives browse coverage only after the selected recovery point is refreshed", async () => {
    if (recoveryPoint.catalog.status !== "available") {
      throw new Error("synthetic recovery point must expose Catalog status");
    }
    const partialPoint: BackupRecoveryPoint = {
      ...recoveryPoint,
      catalog: {
        status: "available",
        value: {
          ...recoveryPoint.catalog.value,
          coverage: {
            ...recoveryPoint.catalog.value.coverage,
            status: "partial",
            indexedEntries: 1,
            expectedEntries: 4,
          },
        },
      },
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: asset }],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const { result, rerender } = renderHook(
      ({ refreshVersion }) => useBackupAssetsState({ token: "test-token", route, refreshVersion }),
      { initialProps: { refreshVersion: 0 } },
    );
    await waitFor(() => expect(result.current.state.result.coverage).toBe("complete"));

    const pointRefresh = deferred<{ status: "available"; value: BackupRecoveryPoint }>();
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: partialPoint }],
      nextCursor: null,
    });
    getRecoveryPointMock.mockReturnValue(pointRefresh.promise);
    listBackupAssetsMock.mockClear();
    rerender({ refreshVersion: 1 });

    await waitFor(() => expect(getRecoveryPointMock).toHaveBeenCalledTimes(2));
    expect(listBackupAssetsMock).not.toHaveBeenCalled();
    expect(result.current.state.result.status).toBe("loading");

    await act(async () => {
      pointRefresh.resolve({ status: "available", value: partialPoint });
    });
    await waitFor(() => expect(listBackupAssetsMock).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(result.current.state.result.coverage).toBe("partial"));
    expect(result.current.selectedRecoveryPoint?.catalog).toEqual(partialPoint.catalog);
  });

  it("prepares the exact preview source before the first ordinary safe ticket", async () => {
    const freshAsset: BackupAsset = { ...asset, size: 48, name: "synthetic-config.yaml" };
    prepareSelectedAssetRequests(asset);
    getBackupAssetMock.mockResolvedValue({ status: "available", value: freshAsset });
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));

    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(1);
    expect(preparePreviewSourceMock).toHaveBeenCalledWith("test-token", asset.ref, expect.any(AbortSignal));
    expect(connectBackupRepositoryMock).not.toHaveBeenCalled();
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    const previewSignal = preparePreviewSourceMock.mock.calls[0]?.[2];
    expect(getBackupAssetMock).toHaveBeenCalledWith("test-token", asset.ref, previewSignal);
    expect(issueTicketMock.mock.calls[0]?.[2].signal).toBe(previewSignal);
    expect(issueTicketMock).toHaveBeenCalledWith(
      "test-token",
      asset.ref,
      expect.objectContaining({ previewIntent: "safePreviewV1" }),
    );
    expect(result.current.selectedEntry).toEqual({ status: "ready", value: freshAsset });
  });

  it("does not prepare preview-source or issue a ticket for a directory", async () => {
    const directory: BackupAsset = {
      ...asset,
      name: "synthetic-directory",
      entryType: "directory",
      mimeType: "",
    };
    prepareSelectedAssetRequests(directory);
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(directory),
    }));

    await waitFor(() => expect(result.current.selectedEntry).toEqual({ status: "ready", value: directory }));
    expect(preparePreviewSourceMock).not.toHaveBeenCalled();
    expect(issueTicketMock).not.toHaveBeenCalled();
    expect(result.current.content.status).toBe("idle");
  });

  it("holds ticket and entry loading until a building catalog becomes current", async () => {
    prepareSelectedAssetRequests(asset);
    const catalogReady = deferred<CatalogProjection<CatalogStatus>>();
    preparePreviewSourceMock
      .mockResolvedValueOnce(buildingCatalogStatus())
      .mockResolvedValueOnce(readyCatalogStatus());
    getRecoveryPointCatalogStatusMock.mockReturnValue(catalogReady.promise);
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));

    await waitFor(() => expect(getRecoveryPointCatalogStatusMock).toHaveBeenCalledTimes(1));
    expect(result.current.content.status).toBe("loading");
    expect(result.current.content.value).toBeNull();
    expect(result.current.selectedEntry).toEqual({ status: "ready", value: asset });
    expect(issueTicketMock).not.toHaveBeenCalled();
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(1);

    await act(async () => {
      catalogReady.resolve(readyCatalogStatus());
    });
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    expect(getRecoveryPointCatalogStatusMock).toHaveBeenCalledWith(
      "test-token",
      recoveryPoint.id,
      expect.any(AbortSignal),
    );
    expect(result.current.selectedEntry).toEqual({ status: "ready", value: asset });
  });

  it("does not treat a superseded building catalog as a missing file", async () => {
    prepareSelectedAssetRequests(asset);
    const catalogReady = deferred<CatalogProjection<CatalogStatus>>();
    preparePreviewSourceMock
      .mockResolvedValueOnce(staleCatalogStatus("building"))
      .mockResolvedValueOnce(readyCatalogStatus());
    getRecoveryPointCatalogStatusMock.mockReturnValue(catalogReady.promise);
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      route: selectedAssetRoute(asset),
    }));

    await waitFor(() => expect(result.current.content.status).toBe("loading"));
    expect(result.current.selectedEntry).toEqual({ status: "ready", value: asset });
    expect(result.current.content.value).toBeNull();
    expect(result.current.content.error?.code).not.toBe("not_found");
    expect(issueTicketMock).not.toHaveBeenCalled();

    await act(async () => {
      catalogReady.resolve(readyCatalogStatus());
    });
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    expect(connectBackupRepositoryMock).not.toHaveBeenCalled();
  });

  it("treats a post-refresh prepare that is still pending as retryable, not missing", async () => {
    prepareSelectedAssetRequests(asset);
    const catalogReady = deferred<CatalogProjection<CatalogStatus>>();
    preparePreviewSourceMock
      .mockResolvedValueOnce(buildingCatalogStatus())
      .mockResolvedValueOnce(buildingCatalogStatus());
    getRecoveryPointCatalogStatusMock.mockReturnValue(catalogReady.promise);
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));

    await waitFor(() => expect(getRecoveryPointCatalogStatusMock).toHaveBeenCalledTimes(1));
    await act(async () => {
      catalogReady.resolve(readyCatalogStatus());
    });
    await waitFor(() => expect(result.current.content.status).toBe("error"));
    expect(result.current.content.error?.retryable).toBe(true);
    expect(result.current.content.error?.code).not.toBe("not_found");
    expect(result.current.selectedEntry).toEqual({ status: "ready", value: asset });
    expect(result.current.canRetryPreview).toBe(true);
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock).not.toHaveBeenCalled();
    expect(getBackupAssetMock).toHaveBeenCalledTimes(1);
  });

  it("does not automatically retry a failing preview-source POST", async () => {
    prepareSelectedAssetRequests(asset);
    preparePreviewSourceMock
      .mockRejectedValueOnce(new ApiError(503, "raw provider /private/path", {
        code: 503,
        message: "raw provider /private/path",
        data: { reason: { code: "preview_source_changed", params: {} }, correlation_id: "safe-correlation" },
      }))
      .mockResolvedValue(readyCatalogStatus());
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));

    await waitFor(() => expect(result.current.content.status).toBe("error"));
    expect(result.current.content.error?.sourceStage).toBe("changed");
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(1);
    expect(issueTicketMock).not.toHaveBeenCalled();

    act(() => result.current.actions.retryPreview());
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    expect(connectBackupRepositoryMock).not.toHaveBeenCalled();
  });

  it("retries a source-open failure through preview-source for admin and operator", async () => {
    prepareSelectedAssetRequests(asset);
    issueTicketMock
      .mockRejectedValueOnce(new ApiError(503, "raw provider /private/path", {
        code: 503,
        message: "raw provider /private/path",
        data: { reason: { code: "preview_source_open_failed", params: {} }, correlation_id: "safe-correlation" },
      }))
      .mockResolvedValueOnce({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));

    await waitFor(() => expect(result.current.content.status).toBe("error"));
    expect(result.current.content.error?.sourceStage).toBe("open");
    act(() => result.current.actions.retryPreview());
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(connectBackupRepositoryMock).not.toHaveBeenCalled();
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock).toHaveBeenCalledTimes(2);
  });

  it("waits for the exact point catalog before a repaired retry issues", async () => {
    prepareSelectedAssetRequests(asset);
    const otherPointId = "9".repeat(32);
    preparePreviewSourceMock
      .mockResolvedValueOnce(readyCatalogStatus())
      .mockResolvedValueOnce(buildingCatalogStatus());
    getRecoveryPointCatalogStatusMock
      .mockResolvedValueOnce(buildingCatalogStatus())
      .mockResolvedValueOnce(readyCatalogStatus());
    issueTicketMock
      .mockRejectedValueOnce(new ApiError(503, "raw provider /private/path", {
        code: 503,
        message: "raw provider /private/path",
        data: { reason: { code: "preview_source_open_failed", params: {} }, correlation_id: "safe-correlation" },
      }))
      .mockResolvedValueOnce({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      route: selectedAssetRoute(asset),
    }));
    await waitFor(() => expect(result.current.content.status).toBe("error"));
    vi.useFakeTimers();
    act(() => result.current.actions.retryPreview());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(result.current.content.status).toBe("loading");
    expect(getRecoveryPointCatalogStatusMock).toHaveBeenCalledWith(
      "test-token",
      recoveryPoint.id,
      expect.any(AbortSignal),
    );
    expect(getRecoveryPointCatalogStatusMock).not.toHaveBeenCalledWith(
      "test-token",
      otherPointId,
      expect.any(AbortSignal),
    );
    expect(issueTicketMock).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });
    vi.useRealTimers();
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(issueTicketMock).toHaveBeenCalledTimes(2);
  });

  it("fails honestly when exact catalog readiness times out", async () => {
    prepareSelectedAssetRequests(asset);
    preparePreviewSourceMock
      .mockResolvedValueOnce(readyCatalogStatus())
      .mockResolvedValue(buildingCatalogStatus());
    getRecoveryPointCatalogStatusMock.mockImplementation(() => new Promise(() => undefined));
    issueTicketMock.mockRejectedValueOnce(new ApiError(503, "raw provider /private/path", {
      code: 503,
      message: "raw provider /private/path",
      data: { reason: { code: "preview_source_open_failed", params: {} }, correlation_id: "safe-correlation" },
    }));

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      route: selectedAssetRoute(asset),
    }));
    await waitFor(() => expect(result.current.content.status).toBe("error"));
    vi.useFakeTimers();
    act(() => result.current.actions.retryPreview());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(result.current.content.status).toBe("loading");
    expect(result.current.selectedEntry).toEqual({ status: "ready", value: asset });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000);
    });
    vi.useRealTimers();
    await waitFor(() => expect(result.current.content.status).toBe("error"));
    expect(result.current.content.error?.retryable).toBe(true);
    expect(result.current.selectedEntry).toEqual({ status: "ready", value: asset });
    expect(result.current.canRetryPreview).toBe(true);
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
  });

  it("aborts in-flight preview-source preparation when the selection changes", async () => {
    const nextAsset: BackupAsset = {
      ...asset,
      ref: { ...asset.ref, entryId: "d".repeat(64) },
      name: "next-config.yaml",
    };
    prepareSelectedAssetRequests(asset, nextAsset);
    let firstSignal: AbortSignal | undefined;
    preparePreviewSourceMock.mockImplementation((_token: string, ref: BackupAsset["ref"], signal: AbortSignal) => {
      if (ref.entryId === asset.ref.entryId) {
        firstSignal = signal;
        return new Promise(() => undefined);
      }
      return Promise.resolve(readyCatalogStatus());
    });
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });
    const initialRoute = selectedAssetRoute(asset);
    const { result, rerender } = renderHook(
      ({ route, token }) => useBackupAssetsState({ token, role: "admin", route }),
      { initialProps: { route: initialRoute, token: "test-token" } },
    );
    await waitFor(() => expect(firstSignal).toBeInstanceOf(AbortSignal));
    expect(firstSignal?.aborted).toBe(false);
    expect(issueTicketMock).not.toHaveBeenCalled();

    rerender({ route: selectedAssetRoute(nextAsset), token: "test-token" });
    await waitFor(() => expect(firstSignal?.aborted).toBe(true));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(issueTicketMock.mock.calls.every((call) => call[1]?.entryId === nextAsset.ref.entryId)).toBe(true);
  });

  it("fails a pending catalog honestly when latestBuild is failed", async () => {
    prepareSelectedAssetRequests(asset);
    preparePreviewSourceMock.mockResolvedValue(staleCatalogStatus("failed"));
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      route: selectedAssetRoute(asset),
    }));
    await waitFor(() => expect(result.current.content.status).toBe("error"));
    expect(result.current.content.error?.retryable).toBe(true);
    expect(connectBackupRepositoryMock).not.toHaveBeenCalled();
    expect(issueTicketMock).not.toHaveBeenCalled();
  });

  it("retries through preview-source while the recovery point is refreshing", async () => {
    prepareSelectedAssetRequests(asset);
    issueTicketMock
      .mockRejectedValueOnce(new ApiError(503, "raw provider /private/path", {
        code: 503,
        message: "raw provider /private/path",
        data: { reason: { code: "preview_source_open_failed", params: {} }, correlation_id: "safe-correlation" },
      }))
      .mockResolvedValueOnce({ status: "available", value: buildContentTicket("plain_text") });

    const { result, rerender } = renderHook(
      ({ refreshVersion }) => useBackupAssetsState({
        token: "test-token",
        role: "admin",
        route: selectedAssetRoute(asset),
        refreshVersion,
      }),
      { initialProps: { refreshVersion: 0 } },
    );
    await waitFor(() => expect(result.current.content.status).toBe("error"));

    const pointRefresh = deferred<{ status: "available"; value: BackupRecoveryPoint }>();
    getRecoveryPointMock.mockReturnValue(pointRefresh.promise);
    rerender({ refreshVersion: 1 });
    await waitFor(() => expect(result.current.selectedRecoveryPoint).toBeNull());

    act(() => result.current.actions.retryPreview());
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(connectBackupRepositoryMock).not.toHaveBeenCalled();
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock).toHaveBeenCalledTimes(2);

    await act(async () => {
      pointRefresh.resolve({ status: "available", value: recoveryPoint });
    });
  });

  it("keeps a genuine deleted file unavailable without guessing another entry", async () => {
    const otherAsset: BackupAsset = {
      ...asset,
      ref: { ...asset.ref, entryId: "d".repeat(64) },
      name: "synthetic-config.yaml",
    };
    prepareSelectedAssetRequests(asset, otherAsset);
    getBackupAssetMock.mockImplementation((_token: string, ref: BackupAsset["ref"]) => {
      if (ref.entryId !== asset.ref.entryId) {
        return Promise.resolve({ status: "available" as const, value: otherAsset });
      }
      return Promise.reject(new ApiError(404, "not found", { code: 404 }));
    });

    renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));

    await waitFor(() => expect(getBackupAssetMock).toHaveBeenCalled());
    expect(preparePreviewSourceMock).not.toHaveBeenCalled();
    expect(issueTicketMock).not.toHaveBeenCalled();
    expect(getBackupAssetMock.mock.calls.every((call) => call[1]?.entryId === asset.ref.entryId)).toBe(true);
    expect(JSON.stringify(getBackupAssetMock.mock.calls)).not.toMatch(otherAsset.ref.entryId);
  });

  it("does not apply a late preparation to a switched token or node", async () => {
    prepareSelectedAssetRequests(asset);
    const first = deferred<CatalogProjection<CatalogStatus>>();
    let firstSignal: AbortSignal | undefined;
    preparePreviewSourceMock.mockImplementation((token: string, _ref: BackupAsset["ref"], signal: AbortSignal) => {
      if (token === "test-token") {
        firstSignal = signal;
        if (signal.aborted) return Promise.reject(new DOMException("Aborted", "AbortError"));
        return first.promise;
      }
      return Promise.resolve(readyCatalogStatus());
    });
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });
    const { result, rerender } = renderHook(
      ({ token, route }) => useBackupAssetsState({ token, role: "operator", route }),
      { initialProps: { token: "test-token", route: { ...selectedAssetRoute(asset), nodeId: 3 } } },
    );
    await waitFor(() => expect(firstSignal).toBeInstanceOf(AbortSignal));
    expect(issueTicketMock).not.toHaveBeenCalled();

    rerender({ token: "next-session-token", route: { ...selectedAssetRoute(asset), nodeId: 4 } });
    await waitFor(() => expect(firstSignal?.aborted).toBe(true));
    await act(async () => {
      first.resolve(readyCatalogStatus());
    });
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(issueTicketMock.mock.calls.every((call) => call[0] === "next-session-token")).toBe(true);
  });




  it("reports a truthful unavailable state for a favorite filter the search API cannot express", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      favoriteOnly: true,
      sort: "relevance" as const,
      direction: "desc" as const,
    };

    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(result.current.selectedRecoveryPoint?.id).toBe(recoveryPoint.id));
    expect(result.current).toMatchObject({
      filterIssue: {
        reason: "favorite_filter_unavailable",
        translationKey: "backupAssets.errors.favoriteFilterUnavailable",
        patch: { favoriteOnly: false },
      },
    });
    expect(searchMock).not.toHaveBeenCalled();
  });

  it("appends a cursor page without replacing existing selection", async () => {
    const secondAsset = {
      ...asset,
      ref: { ...asset.ref, entryId: "d".repeat(64) },
      name: "second.yaml",
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock
      .mockResolvedValueOnce({
        items: [{ status: "available", value: asset }],
        nextCursor: "cursor-1",
        directory: rootDirectoryContext(),
      })
      .mockResolvedValueOnce({
        items: [{ status: "available", value: secondAsset }],
        nextCursor: null,
        directory: rootDirectoryContext(),
      });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(result.current.state.result.rows).toHaveLength(1));
    act(() => result.current.actions.toggleSelection(asset.ref));
    act(() => result.current.actions.loadMore());
    await waitFor(() => expect(result.current.state.result.rows).toHaveLength(2));
    expect(result.current.state.selection.has(`${asset.ref.recoveryPointId}:${asset.ref.entryId}`)).toBe(true);
    expect(listBackupAssetsMock).toHaveBeenLastCalledWith(
      "test-token",
      recoveryPoint.id,
      expect.objectContaining({ cursor: "cursor-1", signal: expect.any(AbortSignal) })
    );
  });

  it("discards a stale cursor chain and automatically reloads page one", async () => {
    const refreshedAsset = {
      ...asset,
      ref: { ...asset.ref, entryId: "7".repeat(64) },
      name: "refreshed.yaml",
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock
      .mockResolvedValueOnce({
        items: [{ status: "available", value: asset }],
        nextCursor: "stale-cursor",
        directory: rootDirectoryContext(),
      })
      .mockRejectedValueOnce(new ApiError(409, "raw stale cursor", { code: 409 }))
      .mockResolvedValueOnce({
        items: [{ status: "available", value: refreshedAsset }],
        nextCursor: null,
        directory: rootDirectoryContext(),
      });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(result.current.state.result.nextCursor).toBe("stale-cursor"));
    act(() => result.current.actions.loadMore());
    await waitFor(() => expect(result.current.state.result.rows).toEqual([
      expect.objectContaining({ asset: refreshedAsset }),
    ]));
    expect(listBackupAssetsMock).toHaveBeenCalledTimes(3);
    expect(listBackupAssetsMock.mock.calls[2][2]).not.toHaveProperty("cursor");
  });

  it("lazily loads favorites and toggles a composite asset reference", async () => {
    const favorite: BackupAssetFavorite = {
      id: "f".repeat(32),
      ref: asset.ref,
      label: asset.name,
      state: "active",
      tombstoneReason: null,
      version: 1,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listFavoritesMock.mockResolvedValue({
      status: "available",
      value: { items: [], nextCursor: null },
    });
    addFavoriteMock.mockResolvedValue({ status: "available", value: favorite });
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("favorites"));
    await waitFor(() => expect(result.current.overlays.favorites.status).toBe("ready"));
    act(() => result.current.actions.toggleFavorite(asset.ref, asset.name));
    await waitFor(() => expect(result.current.overlays.favorites.items).toEqual([favorite]));
    expect(addFavoriteMock).toHaveBeenCalledWith(
      "test-token",
      asset.ref,
      asset.name,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
    expect(JSON.stringify(result.current.overlays.favorites)).not.toContain("synthetic-config.yaml/");
  });

  it("accumulates favorite cursor pages before membership becomes complete", async () => {
    const favorite: BackupAssetFavorite = {
      id: "f".repeat(32),
      ref: asset.ref,
      label: asset.name,
      state: "active",
      tombstoneReason: null,
      version: 1,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listFavoritesMock
      .mockResolvedValueOnce({
        status: "available",
        value: { items: [], nextCursor: "favorites-page-2" },
      })
      .mockResolvedValueOnce({
        status: "available",
        value: { items: [favorite], nextCursor: null },
      });
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("favorites"));

    await waitFor(() => expect(result.current.overlays.favorites).toEqual({
      status: "ready",
      items: [favorite],
      nextCursor: null,
    }));
    expect(listFavoritesMock).toHaveBeenNthCalledWith(
      2,
      "test-token",
      100,
      "favorites-page-2",
      expect.any(AbortSignal)
    );
  });

  it("bounds favorite cursor accumulation and preserves an incomplete cursor", async () => {
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listFavoritesMock.mockImplementation(
      (_token: string, _limit: number, cursor: string | undefined) => {
        const page = cursor ? Number(cursor.slice(cursor.lastIndexOf("-") + 1)) + 1 : 1;
        return Promise.resolve({
          status: "available" as const,
          value: { items: [], nextCursor: `favorites-page-${page}` },
        });
      }
    );
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("favorites"));

    await waitFor(() => expect(listFavoritesMock).toHaveBeenCalledTimes(10));
    expect(result.current.overlays.favorites).toEqual({
      status: "ready",
      items: [],
      nextCursor: "favorites-page-10",
    });
  });

  it("removes a favorite tombstone instead of recreating the missing source", async () => {
    const tombstone: BackupAssetFavorite = {
      id: "f".repeat(32),
      ref: asset.ref,
      label: asset.name,
      state: "tombstone",
      tombstoneReason: "source_missing",
      version: 2,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T01:00:00Z",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listFavoritesMock.mockResolvedValue({
      status: "available",
      value: { items: [tombstone], nextCursor: null },
    });
    removeFavoriteMock.mockResolvedValue(undefined);
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("favorites"));
    await waitFor(() => expect(result.current.overlays.favorites.items).toEqual([tombstone]));
    act(() => result.current.actions.toggleFavorite(tombstone.ref, tombstone.label));

    await waitFor(() => expect(result.current.overlays.favorites.items).toEqual([]));
    expect(removeFavoriteMock).toHaveBeenCalledWith(
      "test-token",
      tombstone.ref,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
    expect(addFavoriteMock).not.toHaveBeenCalled();
  });

  it("refetches the affected overlay collection after a mutation conflict", async () => {
    const reconciliation = deferred<{
      status: "available";
      value: { items: BackupAssetFavorite[]; nextCursor: null };
    }>();
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listFavoritesMock
      .mockResolvedValueOnce({
        status: "available",
        value: { items: [], nextCursor: null },
      })
      .mockReturnValueOnce(reconciliation.promise);
    addFavoriteMock.mockRejectedValue(new ApiError(409, "raw conflict", { code: 409 }));
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("favorites"));
    await waitFor(() => expect(result.current.overlays.favorites.status).toBe("ready"));
    act(() => result.current.actions.toggleFavorite(asset.ref, asset.name));
    await waitFor(() => expect(result.current.overlayError?.code).toBe("conflict"));
    expect(result.current.state.overlay.status).toBe("reconciling");
    expect(result.current.overlays.favorites.status).toBe("loading");
    await waitFor(() => expect(listFavoritesMock).toHaveBeenCalledTimes(2));

    reconciliation.resolve({
      status: "available",
      value: { items: [], nextCursor: null },
    });
    await act(async () => reconciliation.promise);

    await waitFor(() => expect(result.current.overlays.favorites.status).toBe("ready"));
    expect(result.current.state.overlay.status).toBe("failed");
    expect(JSON.stringify(result.current.overlayError)).not.toContain("raw conflict");
  });

  it("creates, updates, and deletes a saved search through its opaque identity and exact version", async () => {
    const query: SavedAssetSearch["query"] = {
      schemaVersion: 1,
      root: { op: "type", values: ["file"] },
      scope: {
        mode: "all_retained",
        repositoryIds: [],
        taskIds: [],
        recoveryPointIds: [],
      },
      sort: "name_asc",
      limit: 200,
      cursor: null,
    };
    const savedSearch: SavedAssetSearch = {
      id: "5".repeat(32),
      query,
      version: 1,
      state: "active",
      stateReason: null,
      brokenAt: null,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    const updatedSearch: SavedAssetSearch = {
      ...savedSearch,
      version: 2,
      updatedAt: "2026-07-19T01:00:00Z",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listSavedSearchesMock.mockResolvedValue({
      status: "available",
      value: { items: [], nextCursor: null },
    });
    searchMock.mockResolvedValue({
      status: "available",
      value: {
        queryGeneration: "a".repeat(64),
        indexes: [],
        items: [],
        nextCursor: null,
        total: 0,
        totalRelation: "exact",
        authoritativeEmpty: true,
        coverage: { status: "complete" },
        suggestions: [],
        capabilities: { metadata: true, content: false },
        permissions: { list: true, secretReveal: false },
      },
    });
    createSavedSearchMock.mockResolvedValue({ status: "available", value: savedSearch });
    updateSavedSearchMock.mockResolvedValue({ status: "available", value: updatedSearch });
    deleteSavedSearchMock.mockResolvedValue(undefined);
    const route: BackupAssetsRouteState = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search",
      scope: "all_retained",
      types: ["file"],
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    act(() => result.current.actions.loadOverlaySection("saved"));
    await waitFor(() => expect(result.current.overlays.savedSearches.status).toBe("ready"));
    act(() => result.current.actions.createSavedSearch());
    await waitFor(() => expect(result.current.overlays.savedSearches.items).toEqual([savedSearch]));
    expect(createSavedSearchMock).toHaveBeenCalledWith(
      "test-token",
      query,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );

    act(() => result.current.actions.updateSavedSearch(savedSearch));
    await waitFor(() => expect(result.current.overlays.savedSearches.items).toEqual([updatedSearch]));
    expect(updateSavedSearchMock).toHaveBeenCalledWith(
      "test-token",
      savedSearch.id,
      query,
      savedSearch.version,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );

    act(() => result.current.actions.deleteSavedSearch(updatedSearch));
    await waitFor(() => expect(result.current.overlays.savedSearches.items).toEqual([]));
    expect(deleteSavedSearchMock).toHaveBeenCalledWith(
      "test-token",
      savedSearch.id,
      updatedSearch.version,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
  });

  it("persists the submitted name-or-path AST when creating or updating a saved search", async () => {
    const query: SavedAssetSearch["query"] = {
      schemaVersion: 1,
      root: nameOrPathRoot("payables"),
      scope: {
        mode: "all_retained",
        repositoryIds: [],
        taskIds: [],
        recoveryPointIds: [],
      },
      sort: "name_asc",
      limit: 200,
      cursor: null,
    };
    const savedSearch: SavedAssetSearch = {
      id: "5".repeat(32),
      query,
      version: 1,
      state: "active",
      stateReason: null,
      brokenAt: null,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    const updatedSearch: SavedAssetSearch = {
      ...savedSearch,
      version: 2,
      updatedAt: "2026-07-19T01:00:00Z",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listSavedSearchesMock.mockResolvedValue({
      status: "available",
      value: { items: [], nextCursor: null },
    });
    searchMock.mockResolvedValue(availableSearchProjection(null));
    createSavedSearchMock.mockResolvedValue({ status: "available", value: savedSearch });
    updateSavedSearchMock.mockResolvedValue({ status: "available", value: updatedSearch });
    const route: BackupAssetsRouteState = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search",
      scope: "all_retained",
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    act(() => result.current.actions.loadOverlaySection("saved"));
    await waitFor(() => expect(result.current.overlays.savedSearches.status).toBe("ready"));
    act(() => result.current.actions.executeSearch("payables"));
    await waitFor(() => expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        query: expect.objectContaining({
          root: nameOrPathRoot("payables"),
          scope: expect.objectContaining({ mode: "all_retained" }),
        }),
      }),
    ));
    act(() => result.current.actions.createSavedSearch());
    await waitFor(() => expect(result.current.overlays.savedSearches.items).toEqual([savedSearch]));
    expect(createSavedSearchMock).toHaveBeenCalledWith(
      "test-token",
      query,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );

    act(() => result.current.actions.updateSavedSearch(savedSearch));
    await waitFor(() => expect(result.current.overlays.savedSearches.items).toEqual([updatedSearch]));
    expect(updateSavedSearchMock).toHaveBeenCalledWith(
      "test-token",
      savedSearch.id,
      query,
      savedSearch.version,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
  });

  it("creates a tag with a new idempotency key and updates the typed collection", async () => {
    const tag = {
      id: "1".repeat(32),
      name: "investigate",
      version: 1,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listTagsMock.mockResolvedValue({ status: "available", value: { items: [], nextCursor: null } });
    createTagMock.mockResolvedValue({ status: "available", value: tag });
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("tags"));
    await waitFor(() => expect(result.current.overlays.tags.status).toBe("ready"));
    act(() => result.current.actions.createTag(" investigate "));
    await waitFor(() => expect(result.current.overlays.tags.items).toEqual([tag]));
    expect(createTagMock).toHaveBeenCalledWith(
      "test-token",
      "investigate",
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
  });

  it("updates, assigns, and deletes a tag without inventing complete assignment state", async () => {
    const tag: BackupAssetTag = {
      id: "1".repeat(32),
      name: "investigate",
      version: 1,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    const updatedTag: BackupAssetTag = {
      ...tag,
      name: "reviewed",
      version: 2,
      updatedAt: "2026-07-19T01:00:00Z",
    };
    const assignment: BackupAssetTagAssignment = {
      id: "2".repeat(32),
      tagId: tag.id,
      ref: asset.ref,
      state: "active",
      tombstoneReason: null,
      version: 1,
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listTagsMock.mockResolvedValue({
      status: "available",
      value: { items: [tag], nextCursor: null },
    });
    updateTagMock.mockResolvedValue({ status: "available", value: updatedTag });
    assignTagMock.mockResolvedValue({ status: "available", value: assignment });
    deleteTagMock.mockResolvedValue(undefined);
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("tags"));
    await waitFor(() => expect(result.current.overlays.tags.items).toEqual([tag]));

    act(() => result.current.actions.updateTag(tag, " reviewed "));
    await waitFor(() => expect(result.current.overlays.tags.items).toEqual([updatedTag]));
    expect(updateTagMock).toHaveBeenCalledWith(
      "test-token",
      tag.id,
      "reviewed",
      tag.version,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );

    act(() => result.current.actions.assignTag(updatedTag.id, asset.ref));
    await waitFor(() => expect(result.current.state.overlay.status).toBe("idle"));
    expect(assignTagMock).toHaveBeenCalledWith(
      "test-token",
      updatedTag.id,
      asset.ref,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
    expect(result.current.overlays.tags.items).toEqual([updatedTag]);

    act(() => result.current.actions.deleteTag(updatedTag));
    await waitFor(() => expect(result.current.overlays.tags.items).toEqual([]));
    expect(deleteTagMock).toHaveBeenCalledWith(
      "test-token",
      updatedTag.id,
      updatedTag.version,
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
  });

  it("clears recent access through the typed mutation and exact collection", async () => {
    const recentAccess: BackupAssetRecentAccess = {
      id: "4".repeat(32),
      ref: asset.ref,
      accessCount: 2,
      lastAccessedAt: "2026-07-19T00:00:00Z",
      expiresAt: "2026-08-19T00:00:00Z",
      version: 1,
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listRecentMock.mockResolvedValue({
      status: "available",
      value: { items: [recentAccess], nextCursor: null },
    });
    clearRecentMock.mockResolvedValue(1);
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("recent"));
    await waitFor(() => expect(result.current.overlays.recent.items).toEqual([recentAccess]));
    act(() => result.current.actions.clearRecent());
    await waitFor(() => expect(result.current.overlays.recent.items).toEqual([]));
    expect(clearRecentMock).toHaveBeenCalledWith(
      "test-token",
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
  });

  it("locks overlay mutations synchronously before React can render pending state", async () => {
    const pending = deferred<{
      status: "available";
      value: BackupAssetTag;
    }>();
    const tag: BackupAssetTag = {
      id: "1".repeat(32),
      name: "first",
      version: 1,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    createTagMock.mockReturnValue(pending.promise);
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => {
      result.current.actions.createTag("first");
      result.current.actions.createTag("second");
    });

    expect(createTagMock).toHaveBeenCalledTimes(1);
    expect(createTagMock).toHaveBeenCalledWith(
      "test-token",
      "first",
      expect.stringMatching(/^asset-overlay-[0-9]+-[0-9a-f]+$/),
      expect.any(AbortSignal)
    );
    pending.resolve({ status: "available", value: tag });
    await act(async () => pending.promise);
    await waitFor(() => expect(result.current.state.overlay.status).toBe("idle"));
  });

  it("maps an overlay permission failure to a closed blocked collection", async () => {
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listTagsMock.mockRejectedValue(new ApiError(403, "raw denied", { code: "secret" }));
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadOverlaySection("tags"));

    await waitFor(() => expect(result.current.overlays.tags.status).toBe("blocked"));
    expect(result.current.overlays.tags.error?.code).toBe("permission_denied");
    expect(JSON.stringify(result.current.overlays.tags)).not.toContain("raw denied");
    expect(JSON.stringify(result.current.overlays.tags)).not.toContain("secret");
  });

  it("reuses an idempotency key for the same uncertain retry and rotates it after an edit", async () => {
    const tag = {
      id: "1".repeat(32),
      name: "investigate",
      version: 1,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    createTagMock
      .mockRejectedValueOnce(new Error("uncertain transport failure"))
      .mockRejectedValueOnce(new Error("uncertain transport failure"))
      .mockResolvedValueOnce({ status: "available", value: tag });
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.createTag("investigate"));
    await waitFor(() => expect(result.current.state.overlay.status).toBe("failed"));
    const firstKey = createTagMock.mock.calls[0][2];
    act(() => result.current.actions.createTag("investigate"));
    await waitFor(() => expect(createTagMock).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(result.current.state.overlay.status).toBe("failed"));
    expect(createTagMock.mock.calls[1][2]).toBe(firstKey);

    act(() => result.current.actions.createTag("changed-edit"));
    await waitFor(() => expect(result.current.state.overlay.status).toBe("idle"));
    expect(createTagMock.mock.calls[2][2]).not.toBe(firstKey);
  });

  it("loads the exact selected entry and recovery-point evidence", async () => {
    const evidence = {
      recoveryPointId: recoveryPoint.id,
      lineage: {
        status: "recorded" as const,
        taskId: 7,
        taskRunId: 21,
        taskName: "Synthetic task",
        nodeId: 3,
        nodeName: "synthetic-node",
        trigger: "cron" as const,
        runStatus: "success" as const,
        startedAt: "2026-07-19T00:00:00Z",
        finishedAt: "2026-07-19T00:05:00Z",
      },
      manifest: {
        status: "recorded" as const,
        id: "manifest-1",
        revision: 1,
        digestAlgorithm: "sha256",
        digest: "synthetic",
        entryCount: 1,
        logicalBytes: 12,
        generator: "xirang",
        generatorVersion: "0.45.0",
        completeness: "complete" as const,
        createdAt: "2026-07-19T00:05:00Z",
        updatedAt: "2026-07-19T00:05:00Z",
      },
      publicationVerification: {
        status: "recorded" as const,
        provider: "restic" as const,
        completion: "known_exit_zero" as const,
        failureCode: null,
        captureStartedAt: "2026-07-19T00:00:00Z",
        captureFinishedAt: "2026-07-19T00:05:00Z",
        filesProcessed: 1,
        logicalBytes: 12,
        commitRecorded: true,
      },
      restoreDrills: { status: "not_recorded" as const, items: [] },
    };
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: asset }],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    getBackupAssetMock.mockResolvedValue({ status: "available", value: asset });
    getRecoveryPointEvidenceMock.mockResolvedValue({ status: "available", value: evidence });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: asset.ref.entryId,
      inspectorTab: "evidence" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({ token: "test-token", route }));

    await waitFor(() => expect(result.current.selectedEntry.status).toBe("ready"));
    await waitFor(() => expect(result.current.evidence.status).toBe("ready"));
    expect(result.current.selectedEntry.value).toEqual(asset);
    expect(result.current.evidence.value).toEqual(evidence);
    expect(getBackupAssetMock).toHaveBeenCalledWith("test-token", asset.ref, expect.any(AbortSignal));
    expect(getRecoveryPointEvidenceMock).toHaveBeenCalledWith(
      "test-token",
      recoveryPoint.id,
      expect.any(AbortSignal)
    );
  });

  it("runs only an exact two-point diff with distinct recovery points", async () => {
    const comparePointId = "9".repeat(32);
    const diff = {
      items: [],
      nextCursor: null,
      providerEvidence: { status: "unavailable" as const, reason: null },
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    diffRecoveryPointsMock.mockResolvedValue({ status: "available", value: diff });
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.compareRecoveryPoints(recoveryPoint.id, recoveryPoint.id));
    expect(diffRecoveryPointsMock).not.toHaveBeenCalled();
    act(() => result.current.actions.compareRecoveryPoints(recoveryPoint.id, comparePointId));
    await waitFor(() => expect(result.current.diff.status).toBe("ready"));
    expect(result.current.diff.value).toEqual(diff);
    expect(diffRecoveryPointsMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        baseRecoveryPointId: recoveryPoint.id,
        compareRecoveryPointId: comparePointId,
        sort: "path_asc",
      }),
      expect.any(AbortSignal)
    );
  });

  it("issues exactly one safe-preview attempt for the selected file in StrictMode", async () => {
    const resolved = buildContentTicket("plain_text");
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockResolvedValue({ status: "available", value: resolved });
    const route = selectedAssetRoute(asset);

    const { result } = renderHook(
      () => useBackupAssetsState({ token: "test-token", role: "operator", route }),
      { wrapper: ({ children }: { children: ReactNode }) => <StrictMode>{children}</StrictMode> },
    );

    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(1);
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    expect(issueTicketMock).toHaveBeenCalledWith(
      "test-token",
      asset.ref,
      expect.objectContaining({
        schemaVersion: 1,
        action: "preview",
        previewIntent: "safePreviewV1",
        signal: expect.any(AbortSignal),
      }),
    );
    expect(issueTicketMock.mock.calls[0]?.[2]).not.toHaveProperty("renderer");
    expect(issueTicketMock.mock.calls[0]?.[2]).not.toHaveProperty("profile");
  });

  it("aborts A before B can attach and ignores A when it resolves late", async () => {
    const first = deferred<{ status: "available"; value: BackupContentTicket }>();
    const second = deferred<{ status: "available"; value: BackupContentTicket }>();
    const nextAsset: BackupAsset = {
      ...asset,
      ref: { ...asset.ref, entryId: "d".repeat(64) },
      name: "next-config.yaml",
    };
    let firstSignal: AbortSignal | undefined;
    prepareSelectedAssetRequests(asset, nextAsset);
    issueTicketMock.mockImplementation(
      (_token: string, ref: BackupAsset["ref"], input: { signal?: AbortSignal }) => {
        if (ref.entryId === asset.ref.entryId) {
          firstSignal = input.signal;
          return first.promise;
        }
        return second.promise;
      },
    );
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", role: "operator", route }),
      { initialProps: { route: selectedAssetRoute(asset) } },
    );
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(1));

    rerender({ route: selectedAssetRoute(nextAsset) });

    await waitFor(() => expect(firstSignal?.aborted).toBe(true));
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(2));
    expect(result.current.content).toEqual({ status: "loading", value: null });
    second.resolve({
      status: "available",
      value: buildContentTicket("safe_raster", {
        contentUrl: `/api/v1/asset-content/${"9".repeat(32)}`,
        profile: "raster_v1",
        contentType: "image/png",
        range: "single",
      }),
    });
    await waitFor(() => expect(result.current.content.value?.contentUrl).toBe(
      `/api/v1/asset-content/${"9".repeat(32)}`,
    ));
    first.resolve({
      status: "available",
      value: buildContentTicket("plain_text", {
        contentUrl: `/api/v1/asset-content/${"8".repeat(32)}`,
      }),
    });
    await act(async () => first.promise);
    expect(result.current.content.value?.contentUrl).toBe(`/api/v1/asset-content/${"9".repeat(32)}`);
  });

  it.each([
    ["node", { nodeId: 4, entryId: undefined }],
    ["backup set", { backupSetId: "e".repeat(32), entryId: undefined }],
    ["version", { recoveryPointId: "f".repeat(32), entryId: undefined }],
    ["directory", { parentEntryId: "9".repeat(64), entryId: undefined }],
  ] as const)("detaches a pending preview silently when the %s selection changes", async (_label, patch) => {
    const pending = deferred<{ status: "available"; value: BackupContentTicket }>();
    let signal: AbortSignal | undefined;
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockImplementation(
      (_token: string, _ref: BackupAsset["ref"], input: { signal?: AbortSignal }) => {
        signal = input.signal;
        return pending.promise;
      },
    );
    const initialRoute = {
      ...selectedAssetRoute(asset),
      nodeId: 3,
      backupSetId: "d".repeat(32),
    };
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", role: "operator", route }),
      { initialProps: { route: initialRoute } },
    );
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(1));

    rerender({ route: { ...initialRoute, ...patch } });

    await waitFor(() => expect(signal?.aborted).toBe(true));
    expect(result.current.content).toEqual({ status: "idle", value: null });
    pending.resolve({ status: "available", value: buildContentTicket("plain_text") });
    await act(async () => pending.promise);
    expect(result.current.content).toEqual({ status: "idle", value: null });
  });

  it("detaches on leaving Preview and does not start a hidden attempt", async () => {
    const first = deferred<{ status: "available"; value: BackupContentTicket }>();
    const second = deferred<{ status: "available"; value: BackupContentTicket }>();
    let firstSignal: AbortSignal | undefined;
    prepareSelectedAssetRequests(asset);
    issueTicketMock
      .mockImplementationOnce((_token, _ref, input: { signal?: AbortSignal }) => {
        firstSignal = input.signal;
        return first.promise;
      })
      .mockReturnValueOnce(second.promise);
    const initialRoute = selectedAssetRoute(asset);
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({ token: "test-token", role: "operator", route }),
      { initialProps: { route: initialRoute } },
    );
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(1));

    rerender({ route: { ...initialRoute, inspectorTab: "metadata" } });

    await waitFor(() => expect(firstSignal?.aborted).toBe(true));
    expect(result.current.content).toEqual({ status: "idle", value: null });
    expect(issueTicketMock).toHaveBeenCalledTimes(1);

    rerender({ route: initialRoute });
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(2));
    expect(result.current.state.ticket).toMatchObject({
      status: "issuing",
      bindingKey: expect.stringMatching(/:safePreviewV1:0$/),
    });
  });

  it("hides attached content during layout before a newer selection's passive detach runs", async () => {
    const observeLayout = vi.fn();
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });
    const initialRoute = selectedAssetRoute(asset);
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsStateWithLayoutObservation("test-token", route, observeLayout),
      { initialProps: { route: initialRoute } },
    );
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    observeLayout.mockClear();

    await act(async () => { rerender({ route: { ...initialRoute, parentEntryId: "9".repeat(64), entryId: undefined } }); });

    expect(observeLayout).toHaveBeenCalled();
    expect(observeLayout.mock.calls[0]?.[0]).toEqual({ status: "idle", value: null });
  });

  it("aborts and hides an old ticket when the auth token changes", async () => {
    const pending = deferred<{ status: "available"; value: BackupContentTicket }>();
    let signal: AbortSignal | undefined;
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockImplementation(
      (_token: string, _ref: BackupAsset["ref"], input: { signal?: AbortSignal }) => {
        signal = input.signal;
        return pending.promise;
      },
    );
    const route = selectedAssetRoute(asset);
    const { result, rerender } = renderHook(
      ({ token }) => useBackupAssetsState({ token, role: "operator", route }),
      { initialProps: { token: "test-token" as string | null } },
    );
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(1));

    rerender({ token: null });

    await waitFor(() => expect(signal?.aborted).toBe(true));
    expect(result.current.content).toEqual({ status: "idle", value: null });
    pending.resolve({ status: "available", value: buildContentTicket("plain_text") });
    await act(async () => pending.promise);
    expect(result.current.content).toEqual({ status: "idle", value: null });
  });

  it("does not issue under a new token until that token reloads the selected asset", async () => {
    const refreshedEntry = deferred<{ status: "available"; value: BackupAsset }>();
    prepareSelectedAssetRequests(asset);
    getBackupAssetMock.mockImplementation((requestToken: string) =>
      requestToken === "next-session-token"
        ? refreshedEntry.promise
        : Promise.resolve({ status: "available" as const, value: asset })
    );
    issueTicketMock.mockResolvedValue({ status: "available", value: buildContentTicket("plain_text") });
    const route = selectedAssetRoute(asset);
    const { result, rerender } = renderHook(
      ({ token }) => useBackupAssetsState({ token, role: "operator", route }),
      { initialProps: { token: "first-session-token" } },
    );
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(issueTicketMock).toHaveBeenCalledTimes(1);

    rerender({ token: "next-session-token" });

    await waitFor(() => expect(getBackupAssetMock).toHaveBeenCalledWith(
      "next-session-token",
      asset.ref,
      expect.any(AbortSignal),
    ));
    expect(result.current.selectedEntry.value).toBeNull();
    expect(result.current.content.value).toBeNull();
    expect(issueTicketMock).toHaveBeenCalledTimes(1);

    refreshedEntry.resolve({ status: "available", value: asset });
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(2));
    expect(issueTicketMock.mock.calls[1]?.[0]).toBe("next-session-token");
    await waitFor(() => expect(result.current.selectedEntry).toEqual({ status: "ready", value: asset }));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
  });

  it("renews the current safe resolution as an exact product instead of re-selecting by MIME", async () => {
    const resolved = buildContentTicket("plain_text");
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockResolvedValue({ status: "available", value: resolved });
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));

    act(() => result.current.actions.renewPreview());

    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(2));
    expect(issueTicketMock.mock.calls[1]?.[2]).toEqual(expect.objectContaining({
      action: "preview",
      renderer: "plain_text",
      profile: "text_v2",
      signal: expect.any(AbortSignal),
    }));
    expect(issueTicketMock.mock.calls[1]?.[2]).not.toHaveProperty("previewIntent");
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(1);
  });

  it("keeps a server-confirmed thumbnail bound to the derived image until the original is chosen again", async () => {
    const typeless = { ...asset, mimeType: "" };
    const raster = buildContentTicket("safe_raster", { profile: "raster_v1", contentType: "image/png", range: "single" });
    prepareSelectedAssetRequests(typeless);
    issueTicketMock.mockResolvedValue({ status: "available", value: raster });
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(typeless),
    }));
    const ready = (count: number) => waitFor(() => {
      expect(issueTicketMock).toHaveBeenCalledTimes(count);
      expect(result.current.content.status).toBe("ready");
    });
    await ready(1);
    act(() => result.current.actions.renewPreview());
    await ready(2);
    act(() => result.current.actions.loadExactPreview(typeless, "derived"));
    await ready(3);
    act(() => result.current.actions.renewPreview());
    await ready(4);
    act(() => result.current.actions.loadExactPreview(typeless, "native"));
    await ready(5);
    act(() => result.current.actions.renewPreview());
    await ready(6);

    const signal = expect.any(AbortSignal);
    const safe = { schemaVersion: 1, action: "preview", previewIntent: "safePreviewV1", signal };
    const original = { schemaVersion: 1, action: "preview", renderer: "safe_raster", profile: "raster_v1", signal };
    const derived = { ...original, requireDerived: true };
    expect(issueTicketMock.mock.calls.map((call) => call[2])).toEqual([
      safe, original, derived, derived, safe, original,
    ]);
    expect(result.current.selectedEntry.value?.mimeType).toBe("");
  });

  it("keeps requiring the derived image through step-up and a manual retry", async () => {
    const ensureStepUpProof = vi.fn().mockResolvedValue("proof-secret");
    const typeless = { ...asset, mimeType: "" };
    prepareSelectedAssetRequests(typeless);
    issueTicketMock
      .mockResolvedValueOnce({ status: "available", value: buildContentTicket("plain_text") })
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockRejectedValueOnce(new ApiError(503, "temporarily unavailable"))
      .mockResolvedValue({ status: "available", value: buildContentTicket("safe_raster", {
        profile: "raster_v1", contentType: "image/png", range: "single", classification: "unknown",
      }) });
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      route: selectedAssetRoute(typeless),
      ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
    }));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    act(() => result.current.actions.loadExactPreview(typeless, "derived"));
    await waitFor(() => expect(result.current.content.status).toBe("error"));
    act(() => result.current.actions.retryPreview());
    await waitFor(() => expect(result.current.content.status).toBe("ready"));

    expect(issueTicketMock.mock.calls.slice(1).map((call) => [call[2].requireDerived, call[2].stepUpProof])).toEqual([
      [true, undefined], [true, "proof-secret"], [true, "proof-secret"],
    ]);
  });

  it("prompts Admin once and retries the same safe-preview intent once", async () => {
    const ensureStepUpProof = vi.fn().mockResolvedValue("proof-secret");
    prepareSelectedAssetRequests(asset);
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: buildContentTicket("plain_text", {
        classification: "secret",
      }) });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      route: selectedAssetRoute(asset),
      ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
    }));

    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(1);
    expect(issueTicketMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock.mock.calls[0]?.[2]).toEqual(expect.objectContaining({
      previewIntent: "safePreviewV1",
    }));
    expect(issueTicketMock.mock.calls[1]?.[2]).toEqual(expect.objectContaining({
      previewIntent: "safePreviewV1",
      stepUpProof: "proof-secret",
    }));
  });

  it("retains the central Admin proof when the proof retry needs a manual retry", async () => {
    const ensureStepUpProof = vi.fn().mockImplementation(async () => {
      saveStepUpProof(STEP_UP_ACTIONS.assetSecretReveal, "proof-secret", Date.now() + 45 * 60_000);
      return "proof-secret";
    });
    prepareSelectedAssetRequests(asset);
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockRejectedValueOnce(new ApiError(503, "raw provider unavailable", null))
      .mockResolvedValueOnce({ status: "available", value: buildContentTicket("plain_text", {
        classification: "secret",
      }) });

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      route: selectedAssetRoute(asset),
      ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
    }));

    await waitFor(() => expect(result.current.content.status).toBe("error"));
    expect(issueTicketMock).toHaveBeenCalledTimes(2);
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);

    act(() => result.current.actions.retryPreview());

    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(issueTicketMock).toHaveBeenCalledTimes(3);
    expect(issueTicketMock.mock.calls[2]?.[2]).toEqual(expect.objectContaining({
      previewIntent: "safePreviewV1",
      stepUpProof: "proof-secret",
      signal: expect.any(AbortSignal),
    }));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
  });

  it("drops a pending Admin proof when logout changes the ticket owner", async () => {
    const proof = deferred<string>();
    const ensureStepUpProof = vi.fn().mockReturnValue(proof.promise);
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockRejectedValueOnce(secretRevealRequiredError());
    const route = selectedAssetRoute(asset);
    const { result, rerender } = renderHook(
      ({ token }) => useBackupAssetsState({
        token,
        role: "admin",
        route,
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
      }),
      { initialProps: { token: "test-token" as string | null } },
    );
    await waitFor(() => expect(ensureStepUpProof).toHaveBeenCalledTimes(1));

    rerender({ token: null });
    await act(async () => {
      proof.resolve("proof-secret");
      await proof.promise;
    });

    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    expect(result.current.content).toEqual({ status: "idle", value: null });
  });

  it("never prompts Operator after a typed safe-preview secret denial", async () => {
    const ensureStepUpProof = vi.fn().mockResolvedValue("proof-secret");
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockRejectedValue(secretRevealRequiredError());

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
      ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
    }));

    await waitFor(() => expect(result.current.content.status).toBe("blocked"));
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(result.current.content.error?.code).toBe("secret_reveal_required");
  });

  it("retries only the current failed safe intent with a newer attempt key", async () => {
    prepareSelectedAssetRequests(asset);
    issueTicketMock
      .mockRejectedValueOnce(new ApiError(503, "raw provider unavailable", null))
      .mockResolvedValueOnce({ status: "available", value: buildContentTicket("plain_text") });
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));
    await waitFor(() => expect(result.current.content.status).toBe("error"));
    expect(result.current.state.ticket).toMatchObject({
      status: "failed",
      bindingKey: expect.stringMatching(/:safePreviewV1:0$/),
    });

    act(() => result.current.actions.retryPreview());

    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(issueTicketMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock.mock.calls[1]?.[2]).toEqual(expect.objectContaining({
      action: "preview",
      previewIntent: "safePreviewV1",
      signal: expect.any(AbortSignal),
    }));
    expect(result.current.state.ticket).toMatchObject({
      status: "ready",
      bindingKey: expect.stringMatching(/:safePreviewV1:1$/),
    });
  });

  it("does not retry a failed ticket during a source-owner transition", async () => {
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockRejectedValue(new ApiError(503, "raw provider unavailable", null));
    const initialRoute = { ...selectedAssetRoute(asset), nodeId: 3 };
    const { result, rerender } = renderHook(
      ({ route, retryDuringTransition }) =>
        useBackupAssetsStateWithTransitionRetry(route, retryDuringTransition),
      { initialProps: { route: initialRoute, retryDuringTransition: false } },
    );
    await waitFor(() => expect(result.current.content.status).toBe("error"));
    expect(issueTicketMock).toHaveBeenCalledTimes(1);

    rerender({
      route: { ...initialRoute, nodeId: 4 },
      retryDuringTransition: true,
    });

    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(2));
    expect(result.current.content.error?.retryable).toBe(true);
  });

  it("maps an exact renderer rejection to a closed non-retryable preview state", async () => {
    prepareSelectedAssetRequests(asset);
    issueTicketMock.mockRejectedValue(new ApiError(422, "raw /private/config.yaml", {
      data: { reason: { code: "preview_renderer_unsupported", params: {} } },
    }));
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "operator",
      route: selectedAssetRoute(asset),
    }));

    await waitFor(() => expect(result.current.content.status).toBe("blocked"));
    expect(result.current.content.error).toEqual({
      code: "preview_renderer_unsupported",
      translationKey: "backupAssets.errors.previewRendererUnsupported",
      retryable: false,
      action: "none",
    });
    act(() => result.current.actions.retryPreview());
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
    expect(JSON.stringify(result.current.content)).not.toMatch(/private|config\.yaml/);
  });

  it("issues an exact ordinary preview ticket without unnecessary step-up", async () => {
    const ensureStepUpProof = vi.fn();
    const previewTicket = buildContentTicket("escaped_text");
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock.mockResolvedValue({ status: "available", value: previewTicket });
    const { result } = renderHook(() =>
      useBackupAssetsState({
        token: "test-token",
        route: defaultBackupAssetsRouteState("data"),
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
      })
    );

    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(issueTicketMock).toHaveBeenCalledWith(
      "test-token",
      asset.ref,
      expect.objectContaining({
        schemaVersion: 1,
        action: "preview",
        renderer: "escaped_text",
        profile: "text_v1",
        signal: expect.any(AbortSignal),
      })
    );
    expect(issueTicketMock.mock.calls[0][2]).not.toHaveProperty("stepUpProof");
    expect(result.current.content.value).toEqual(previewTicket);
  });

  it("retries secret preview once after Admin secret-reveal step-up", async () => {
    const ensureStepUpProof = vi.fn().mockResolvedValue("proof-secret");
    const previewTicket = buildContentTicket("escaped_text");
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock
      .mockRejectedValueOnce(
        new ApiError(403, "需要二次验证", {
          code: 403,
          message: "需要二次验证",
          data: { reason: { code: "secret_reveal_required", params: {} } },
        })
      )
      .mockResolvedValueOnce({ status: "available", value: previewTicket });
    const { result } = renderHook(() =>
      useBackupAssetsState({
        token: "test-token",
        role: "admin",
        route: defaultBackupAssetsRouteState("data"),
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
      })
    );

    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(ensureStepUpProof).toHaveBeenCalledWith(STEP_UP_ACTIONS.assetSecretReveal, {
      persist: true,
      reuseCached: true,
    });
    expect(issueTicketMock).toHaveBeenCalledTimes(2);
    expect(issueTicketMock.mock.calls[1][2]).toEqual(
      expect.objectContaining({
        action: "preview",
        stepUpProof: "proof-secret",
      })
    );
    expect(result.current.content.value).toEqual(previewTicket);
  });
  it("reuses the central in-session secret-reveal proof on preview renew", async () => {
    const ensureStepUpProof = vi.fn().mockImplementation(async () => {
      saveStepUpProof(STEP_UP_ACTIONS.assetSecretReveal, "proof-secret", Date.now() + 45 * 60_000);
      return "proof-secret";
    });
    const previewTicket = buildContentTicket("escaped_text", { classification: "secret" });
    prepareSelectedAssetRequests(asset);
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: previewTicket })
      .mockResolvedValueOnce({ status: "available", value: previewTicket })
      .mockResolvedValueOnce({ status: "available", value: previewTicket });
    const { result } = renderHook(() =>
      useBackupAssetsState({
        token: "test-token",
        role: "admin",
        route: selectedAssetRoute(asset),
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
      })
    );

    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(preparePreviewSourceMock).toHaveBeenCalledTimes(1);
    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(3));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);

    act(() => result.current.actions.renewPreview());
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(4));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(issueTicketMock.mock.calls[3][2]).toEqual(
      expect.objectContaining({
        action: "preview",
        stepUpProof: "proof-secret",
      })
    );
  });

  it("re-prompts secret-reveal after logout token change", async () => {
    const ensureStepUpProof = vi.fn().mockResolvedValue("proof-secret");
    const previewTicket = buildContentTicket("escaped_text");
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: previewTicket })
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: previewTicket });
    const { result, rerender } = renderHook(
      ({ token }) =>
        useBackupAssetsState({
          token,
          role: "admin",
          route: defaultBackupAssetsRouteState("data"),
          ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
        }),
      { initialProps: { token: "test-token" } }
    );

    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);

    rerender({ token: "next-session-token" });
    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(ensureStepUpProof).toHaveBeenCalledTimes(2));
    expect(issueTicketMock.mock.calls[3][0]).toBe("next-session-token");
    expect(issueTicketMock.mock.calls[3][2]).toEqual(
      expect.objectContaining({ action: "preview", stepUpProof: "proof-secret" })
    );
  });

  it("reuses the central secret-reveal proof when the source owner changes", async () => {
    const ensureStepUpProof = vi.fn().mockImplementation(async () => {
      saveStepUpProof(STEP_UP_ACTIONS.assetSecretReveal, "proof-secret", Date.now() + 45 * 60_000);
      return "proof-secret";
    });
    const secretTicket = buildContentTicket("plain_text", { classification: "secret" });
    prepareSelectedAssetRequests(asset);
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: secretTicket })
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: secretTicket });
    const initialRoute = { ...selectedAssetRoute(asset), nodeId: 3 };
    const { result, rerender } = renderHook(
      ({ route }) => useBackupAssetsState({
        token: "test-token",
        role: "admin",
        route,
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
      }),
      { initialProps: { route: initialRoute } },
    );

    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);

    rerender({ route: { ...initialRoute, nodeId: 4 } });

    await waitFor(() => expect(ensureStepUpProof).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(issueTicketMock).toHaveBeenCalledTimes(4));
    expect(issueTicketMock.mock.calls[2]?.[2]).not.toHaveProperty("stepUpProof");
    expect(issueTicketMock.mock.calls[3]?.[2]).toEqual(expect.objectContaining({
      previewIntent: "safePreviewV1",
      stepUpProof: "proof-secret",
    }));
    expect(ensureStepUpProof).not.toHaveBeenCalledWith(
      STEP_UP_ACTIONS.assetSecretReveal,
      expect.objectContaining({ reuseCached: false }),
    );
  });

  it("reuses the central secret-reveal proof after the selected version changes", async () => {
    const ensureStepUpProof = vi.fn().mockImplementation(async () => {
      saveStepUpProof(STEP_UP_ACTIONS.assetSecretReveal, "proof-secret", Date.now() + 45 * 60_000);
      return "proof-secret";
    });
    const previewTicket = buildContentTicket("escaped_text");
    const nextAsset: BackupAsset = {
      ...asset,
      ref: { recoveryPointId: asset.ref.recoveryPointId, entryId: "d".repeat(64) },
      name: "synthetic-next.yaml",
    };
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: previewTicket })
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: previewTicket });
    const { result } = renderHook(() =>
      useBackupAssetsState({
        token: "test-token",
        role: "admin",
        route: defaultBackupAssetsRouteState("data"),
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
      })
    );

    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);

    act(() => result.current.actions.loadExactPreview(nextAsset));
    await waitFor(() => expect(ensureStepUpProof).toHaveBeenCalledTimes(2));
    expect(issueTicketMock.mock.calls[2][2]).not.toHaveProperty("stepUpProof");
    expect(issueTicketMock.mock.calls[3][2]).toEqual(
      expect.objectContaining({ action: "preview", stepUpProof: "proof-secret" })
    );
    expect(ensureStepUpProof).not.toHaveBeenCalledWith(
      STEP_UP_ACTIONS.assetSecretReveal,
      expect.objectContaining({ reuseCached: false }),
    );
  });

  it("clears a rejected cached proof and permits only one fresh Admin prompt and retry", async () => {
    saveStepUpProof(
      STEP_UP_ACTIONS.assetSecretReveal,
      "cached-proof-secret",
      Date.now() + 45 * 60 * 1000,
    );
    const ensureStepUpProof = vi.fn()
      .mockResolvedValueOnce("cached-proof-secret")
      .mockResolvedValueOnce("fresh-proof-secret");
    const clearStepUpProof = vi.fn((action?: StepUpAction) => {
      clearStoredStepUpProof(action);
    });
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockRejectedValueOnce(secretRevealRequiredError());
    const { result } = renderHook(() =>
      useBackupAssetsState({
        token: "test-token",
        role: "admin",
        route: defaultBackupAssetsRouteState("data"),
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
        clearStepUpProof,
      })
    );

    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("blocked"));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(2);
    expect(ensureStepUpProof).toHaveBeenNthCalledWith(1, STEP_UP_ACTIONS.assetSecretReveal, {
      persist: true,
      reuseCached: true,
    });
    expect(ensureStepUpProof).toHaveBeenNthCalledWith(2, STEP_UP_ACTIONS.assetSecretReveal, {
      persist: true,
      reuseCached: false,
    });
    expect(issueTicketMock).toHaveBeenCalledTimes(3);
    expect(issueTicketMock.mock.calls[1]?.[2]).toEqual(expect.objectContaining({
      stepUpProof: "cached-proof-secret",
    }));
    expect(issueTicketMock.mock.calls[2]?.[2]).toEqual(expect.objectContaining({
      stepUpProof: "fresh-proof-secret",
    }));
    expect(clearStepUpProof).toHaveBeenCalledTimes(2);
    expect(result.current.content.error?.code).toBe("secret_reveal_required");
  });

  it.each(["operator", "viewer"] as const)(
    "does not request secret-reveal step-up for %s even when the helper is passed",
    async (role) => {
      const ensureStepUpProof = vi.fn().mockResolvedValue("proof-secret");
      listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
      issueTicketMock.mockRejectedValue(secretRevealRequiredError());
      const { result } = renderHook(() =>
        useBackupAssetsState({
          token: "test-token",
          role,
          route: defaultBackupAssetsRouteState("data"),
          ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
        })
      );

      act(() => result.current.actions.loadExactPreview(asset));
      await waitFor(() => expect(result.current.content.status).toBe("blocked"));
      expect(ensureStepUpProof).not.toHaveBeenCalled();
      expect(issueTicketMock).toHaveBeenCalledTimes(1);
      expect(issueTicketMock.mock.calls[0][2]).not.toHaveProperty("stepUpProof");
      expect(result.current.content.error?.code).toBe("secret_reveal_required");
    }
  );

  it("forwards the same secret-reveal proof on later search pages and saved-search reload", async () => {
    const ensureStepUpProof = vi.fn().mockImplementation(async () => {
      saveStepUpProof(STEP_UP_ACTIONS.assetSecretReveal, "proof-secret", Date.now() + 45 * 60_000);
      return "proof-secret";
    });
    const previewTicket = buildContentTicket("escaped_text");
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: previewTicket });
    searchMock.mockResolvedValue(availableSearchProjection("cursor-page-2"));
    const initialRoute = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      types: ["file" as const],
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result, rerender } = renderHook(
      ({ route }) =>
        useBackupAssetsState({
          token: "test-token",
          role: "admin",
          route,
          ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
        }),
      { initialProps: { route: initialRoute } }
    );

    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));

    searchMock.mockClear();
    searchMock.mockResolvedValue(availableSearchProjection("cursor-page-2"));
    act(() => result.current.actions.executeSearch("synthetic term"));
    await waitFor(() => expect(searchMock).toHaveBeenCalled());
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({ secretRevealProof: "proof-secret" })
    );

    await waitFor(() => expect(result.current.state.result.nextCursor).toBe("cursor-page-2"));
    searchMock.mockClear();
    searchMock.mockResolvedValue(availableSearchProjection(null));
    act(() => result.current.actions.loadMore());
    await waitFor(() => expect(searchMock).toHaveBeenCalled());
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        query: expect.objectContaining({ cursor: "cursor-page-2" }),
        secretRevealProof: "proof-secret",
      })
    );

    const savedSearchId = "e".repeat(32);
    searchMock.mockClear();
    searchMock.mockResolvedValue(availableSearchProjection(null, 2));
    rerender({ route: { ...initialRoute, savedSearchId } });
    await waitFor(() => expect(searchMock).toHaveBeenCalled());
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({
        savedSearchId,
        secretRevealProof: "proof-secret",
      })
    );
  });

  it("clears the central secret-reveal proof after a typed search rejection", async () => {
    saveStepUpProof(
      STEP_UP_ACTIONS.assetSecretReveal,
      "rejected-search-proof",
      Date.now() + 45 * 60_000,
    );
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock.mockRejectedValue(secretRevealRequiredError());
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      types: ["file" as const],
      sort: "relevance" as const,
      direction: "desc" as const,
    };

    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      totpEnabled: true,
      authTransitioning: false,
      route,
    }));

    await waitFor(() => expect(result.current.state.result.status).toBe("failed"));
    expect(searchMock).toHaveBeenCalledWith(
      "test-token",
      expect.objectContaining({ secretRevealProof: "rejected-search-proof" }),
    );
    expect(sessionStorage.getItem("xirang-step-up-proofs-v2")).toBeNull();
  });

  it("reuses the central secret-reveal proof after a file-center remount", async () => {
    saveStepUpProof(
      STEP_UP_ACTIONS.assetSecretReveal,
      "proof-after-refresh",
      Date.now() + 45 * 60_000,
    );
    const ensureStepUpProof = vi.fn().mockResolvedValue("proof-after-refresh");
    const previewTicket = buildContentTicket("escaped_text");
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: previewTicket })
      .mockRejectedValueOnce(secretRevealRequiredError())
      .mockResolvedValueOnce({ status: "available", value: previewTicket });
    const options = {
      token: "test-token",
      role: "admin" as const,
      route: defaultBackupAssetsRouteState("data"),
      ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
    };

    const firstMount = renderHook(() => useBackupAssetsState(options));
    act(() => firstMount.result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(firstMount.result.current.content.status).toBe("ready"));
    firstMount.unmount();

    const secondMount = renderHook(() => useBackupAssetsState(options));
    act(() => secondMount.result.current.actions.loadExactPreview({
      ...asset,
      ref: { ...asset.ref, entryId: "f".repeat(64) },
    }));
    await waitFor(() => expect(secondMount.result.current.content.status).toBe("ready"));

    expect(ensureStepUpProof).toHaveBeenCalledTimes(2);
    expect(ensureStepUpProof).not.toHaveBeenCalledWith(
      STEP_UP_ACTIONS.assetSecretReveal,
      expect.objectContaining({ reuseCached: false }),
    );
    expect(issueTicketMock.mock.calls[1]?.[2]).toEqual(expect.objectContaining({
      stepUpProof: "proof-after-refresh",
    }));
    expect(issueTicketMock.mock.calls[3]?.[2]).toEqual(expect.objectContaining({
      stepUpProof: "proof-after-refresh",
    }));
  });

  it("keeps retainedVersionCount on search and saved-search result rows", async () => {
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock.mockResolvedValue(availableSearchProjection(null, 2));
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      types: ["file" as const],
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result, rerender } = renderHook(
      ({ currentRoute }) => useBackupAssetsState({ token: "test-token", role: "admin", route: currentRoute }),
      { initialProps: { currentRoute: route } }
    );

    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(result.current.state.result.rows[0]).toMatchObject({
      source: "search",
      retainedVersionCount: 2,
    });

    const savedSearchId = "e".repeat(32);
    rerender({ currentRoute: { ...route, savedSearchId } });
    await waitFor(() =>
      expect(searchMock).toHaveBeenCalledWith(
        "test-token",
        expect.objectContaining({ savedSearchId })
      )
    );
    await waitFor(() => expect(result.current.state.result.rows[0]?.retainedVersionCount).toBe(2));
  });

  it("does not renew an old preview during the route-to-selection transition", async () => {
    const nextAsset: BackupAsset = {
      ...asset,
      ref: { recoveryPointId: recoveryPoint.id, entryId: "d".repeat(64) },
      name: "synthetic-next.yaml",
    };
    const previewTicket = buildContentTicket("escaped_text");
    listBackupRepositoriesMock.mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    listBackupAssetsMock.mockResolvedValue({
      items: [
        { status: "available", value: asset },
        { status: "available", value: nextAsset },
      ],
      nextCursor: null,
      directory: rootDirectoryContext(),
    });
    getBackupAssetMock.mockImplementation(
      (_token: string, ref: BackupAsset["ref"]) =>
        Promise.resolve({
          status: "available" as const,
          value: ref.entryId === nextAsset.ref.entryId ? nextAsset : asset,
        })
    );
    issueTicketMock.mockResolvedValue({ status: "available", value: previewTicket });
    const initialRoute: BackupAssetsRouteState = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: asset.ref.entryId,
    };
    const { result, rerender } = renderHook(
      ({ route, renewDuringTransition }) =>
        useBackupAssetsStateWithTransitionRenew(route, renewDuringTransition),
      { initialProps: { route: initialRoute, renewDuringTransition: false } }
    );
    await waitFor(() => expect(result.current.selectedEntry.value).toEqual(asset));
    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(issueTicketMock).toHaveBeenCalledTimes(1);

    rerender({
      route: { ...initialRoute, entryId: nextAsset.ref.entryId },
      renewDuringTransition: true,
    });

    await waitFor(() => expect(result.current.selectedEntry.value).toEqual(nextAsset));
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
  });

  it("uses one-shot asset.download proof for an exact attachment ticket", async () => {
    const ensureStepUpProof = vi.fn().mockResolvedValue("proof-download");
    const downloadTicket = buildContentTicket("attachment", {
      action: "download",
      profile: "original_v1",
      contentType: "application/octet-stream",
      range: "single",
      classification: "secret",
    });
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock.mockResolvedValue({ status: "available", value: downloadTicket });
    const { result } = renderHook(() =>
      useBackupAssetsState({
        token: "test-token",
        route: defaultBackupAssetsRouteState("data"),
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
      })
    );

    act(() => result.current.actions.prepareDownload(asset));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));
    expect(ensureStepUpProof).toHaveBeenCalledWith(STEP_UP_ACTIONS.assetDownload, {
      persist: false,
      reuseCached: false,
    });
    expect(issueTicketMock).toHaveBeenCalledWith(
      "test-token",
      asset.ref,
      expect.objectContaining({
        action: "download",
        renderer: "attachment",
        profile: "original_v1",
        stepUpProof: "proof-download",
        signal: expect.any(AbortSignal),
      })
    );
  });

  it("leaves the open preview untouched when download verification is cancelled", async () => {
    const ensureStepUpProof = vi.fn().mockRejectedValue(new Error("cancelled"));
    const previewTicket = buildContentTicket("escaped_text");
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock.mockResolvedValue({ status: "available", value: previewTicket });
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      totpEnabled: true,
      authTransitioning: false,
      route: defaultBackupAssetsRouteState("data"),
      ensureStepUpProof,
    }));
    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("ready"));

    await act(async () => result.current.actions.prepareDownload(asset));
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(result.current.content).toEqual({ status: "ready", value: previewTicket });
    expect(issueTicketMock).toHaveBeenCalledTimes(1);
  });

  it("keeps the failure of the exact selected file visible without provider details", async () => {
    listBackupRepositoriesMock.mockResolvedValue({ items: [{ status: "available", value: repository }], nextCursor: null });
    listRecoveryPointsMock.mockResolvedValue({ items: [{ status: "available", value: recoveryPoint }], nextCursor: null });
    listBackupAssetsMock.mockResolvedValue({
      items: [{ status: "available", value: asset }], nextCursor: null, directory: rootDirectoryContext(),
    });
    getBackupAssetMock.mockRejectedValue(new ApiError(503, "raw provider /secret/path"));
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      route: {
        ...defaultBackupAssetsRouteState("data"),
        repositoryId: repository.id,
        recoveryPointId: recoveryPoint.id,
        entryId: asset.ref.entryId,
      },
    }));

    await waitFor(() => expect(result.current.selectedEntry.status).toBe("error"));
    expect(result.current.selectedEntry.error?.translationKey).toMatch(/^backupAssets\.errors\./);
    expect(JSON.stringify(result.current.selectedEntry)).not.toContain("secret/path");
  });

  it("does not attach cached secret proof or request secret step-up when step-up is disabled", async () => {
    saveStepUpProof(STEP_UP_ACTIONS.assetSecretReveal, "cached-secret", Date.now() + 45 * 60_000);
    const ensureStepUpProof = vi.fn();
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    listRecoveryPointsMock.mockResolvedValue({
      items: [{ status: "available", value: recoveryPoint }],
      nextCursor: null,
    });
    searchMock.mockResolvedValue({
      status: "available",
      value: {
        queryGeneration: "d".repeat(64),
        indexes: [],
        items: [],
        nextCursor: null,
        total: 0,
        totalRelation: "exact",
        authoritativeEmpty: true,
        coverage: { status: "complete" },
        suggestions: [],
        capabilities: { metadata: true, content: false },
        permissions: { list: true, secretReveal: false },
      },
    });
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      types: ["file" as const],
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      totpEnabled: false,
      authTransitioning: false,
      route,
      ensureStepUpProof,
    }));
    await waitFor(() => expect(result.current.state.result.status).toBe("ready"));
    expect(searchMock).toHaveBeenCalled();
    expect(JSON.stringify(searchMock.mock.calls)).not.toContain("cached-secret");
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    act(() => result.current.actions.prepareDownload(asset));
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(issueTicketMock).not.toHaveBeenCalled();
  });

  it("does not issue a download ticket after the auth generation changes", async () => {
    const ensureStepUpProof = vi.fn(async () => {
      bumpAuthSessionGeneration();
      return "stale-download";
    });
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    const { result } = renderHook(() => useBackupAssetsState({
      token: "test-token",
      role: "admin",
      totpEnabled: true,
      authTransitioning: false,
      route: defaultBackupAssetsRouteState("data"),
      ensureStepUpProof,
    }));
    act(() => result.current.actions.prepareDownload(asset));
    await waitFor(() => expect(ensureStepUpProof).toHaveBeenCalled());
    expect(issueTicketMock).not.toHaveBeenCalled();
  });

  it("fails closed on an untyped preview denial without guessing secret step-up", async () => {
    const ensureStepUpProof = vi.fn();
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock.mockRejectedValue(new ApiError(400, "raw provider /secret/path", { code: 400 }));
    const { result } = renderHook(() =>
      useBackupAssetsState({
        token: "test-token",
        route: defaultBackupAssetsRouteState("data"),
        ensureStepUpProof,
      totpEnabled: true,
      authTransitioning: false,
      })
    );

    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("blocked"));
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(JSON.stringify(result.current.content)).not.toContain("secret/path");
  });

  it("aborts ticket issuance and locally detaches without a revoke claim", async () => {
    let signal: AbortSignal | undefined;
    const pending = deferred<{ status: "available"; value: BackupContentTicket }>();
    listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
    issueTicketMock.mockImplementation(
      (_token: string, _ref: BackupAsset["ref"], input: { signal?: AbortSignal }) => {
        signal = input.signal;
        return pending.promise;
      }
    );
    const { result } = renderHook(() =>
      useBackupAssetsState({ token: "test-token", route: defaultBackupAssetsRouteState("data") })
    );

    act(() => result.current.actions.loadExactPreview(asset));
    await waitFor(() => expect(result.current.content.status).toBe("loading"));
    act(() => result.current.actions.detachContent());
    expect(signal?.aborted).toBe(true);
    expect(result.current.content).toEqual({ status: "idle", value: null });
    pending.resolve({ status: "available", value: buildContentTicket("escaped_text") });
    await act(async () => pending.promise);
    expect(result.current.content.status).toBe("idle");
  });
});

function secretRevealRequiredError(): ApiError {
  return new ApiError(403, "需要二次验证", {
    code: 403,
    message: "需要二次验证",
    data: { reason: { code: "secret_reveal_required", params: {} } },
  });
}

function availableSearchProjection(nextCursor: string | null, retainedVersionCount?: number) {
  return {
    status: "available" as const,
    value: {
      queryGeneration: "f".repeat(64),
      indexes: [],
      items: [
        {
          ref: asset.ref,
          asset,
          hitFields: ["name" as const],
          score: 1,
          snippet: null,
          ...(retainedVersionCount === undefined ? {} : { retainedVersionCount }),
        },
      ],
      nextCursor,
      total: 1,
      totalRelation: "exact" as const,
      authoritativeEmpty: false,
      coverage: { status: "complete" as const },
      suggestions: [],
      capabilities: { metadata: true, content: false },
      permissions: { list: true, secretReveal: false },
    },
  };
}

function nameOrPathRoot(text: string) {
  return {
    op: "or" as const,
    children: [
      { op: "term" as const, field: "name" as const, text },
      { op: "term" as const, field: "path" as const, text },
    ],
  };
}

function buildContentTicket(
  renderer: BackupContentTicket["renderer"],
  overrides: Partial<BackupContentTicket> = {}
): BackupContentTicket {
  const now = Date.now();
  return {
    schemaVersion: 1,
    contentUrl: `/api/v1/asset-content/${"8".repeat(32)}`,
    action: "preview",
    renderer,
    profile: renderer === "escaped_text" ? "text_v1" : renderer === "plain_text" ? "text_v2" : "hex_v1",
    contentType: "text/plain; charset=utf-8",
    contentLength: 12,
    truncated: false,
    etag: '"synthetic"',
    lastModified: null,
    range: "none",
    classification: "non_secret",
    expiresAt: new Date(now + 10 * 60_000).toISOString(),
    idleExpiresAt: new Date(now + 5 * 60_000).toISOString(),
    capabilityReason: null,
    fallbackActions: [],
    ...overrides,
  };
}

function selectedAssetRoute(selectedAsset: BackupAsset): BackupAssetsRouteState {
  return {
    ...defaultBackupAssetsRouteState("data"),
    repositoryId: repository.id,
    recoveryPointId: selectedAsset.ref.recoveryPointId,
    entryId: selectedAsset.ref.entryId,
  };
}

function prepareSelectedAssetRequests(...assets: BackupAsset[]): void {
  listBackupRepositoriesMock.mockResolvedValue({ items: [], nextCursor: null });
  listRecoveryPointsMock.mockResolvedValue({
    items: [{ status: "available", value: recoveryPoint }],
    nextCursor: null,
  });
  listBackupAssetsMock.mockResolvedValue({
    items: assets.map((value) => ({ status: "available" as const, value })),
    nextCursor: null,
    directory: rootDirectoryContext(),
  });
  getBackupAssetMock.mockImplementation((_token: string, ref: BackupAsset["ref"]) => {
    const value = assets.find((candidate) => candidate.ref.entryId === ref.entryId);
    return Promise.resolve(value
      ? { status: "available" as const, value }
      : { status: "blocked" as const, reason: { code: "unknown_internal_state" as const, params: {} } });
  });
}
