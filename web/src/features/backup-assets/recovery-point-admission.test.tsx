import { cleanup, screen, waitFor } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { afterEach, describe, expect, it, vi } from "vitest";

import { bumpAuthSessionGeneration } from "@/lib/api/core";
import fixture from "@/lib/api/__fixtures__/backup-assets.fixture.json";
import { server } from "@/test/mocks/server";
import type { BackupRecoveryPoint, BackupRepository } from "@/types/domain";
import {
  buildAssetRows,
  recoveryPoint,
  renderBackupSurface,
  repository,
} from "./__tests__/test-utils";
import { defaultBackupAssetsRouteState } from "./backup-assets-route-state";
import { createInitialBackupAssetsState } from "./backup-assets-state";
import { BackupAssetsWorkspace } from "./backup-assets-workspace";
import { createBatchRow, toBatchPointOption } from "./recovery-batch-model";
import {
  evaluateRecoveryPointAdmission,
  isRepositoryRestoreCapable,
} from "./recovery-point-admission";
import type { BackupAssetsController } from "./use-backup-assets-state";
import {
  useRecoveryBatchPoints,
  type RecoveryBatchInventory,
} from "./use-recovery-batch-points";

const API = "/api/v1";
const ok = (data: unknown) => HttpResponse.json({ code: 200, message: "ok", data });
const GENERATION_ID = "c".repeat(32);

afterEach(() => {
  cleanup();
  bumpAuthSessionGeneration();
});

function makeRsyncRepo(overrides: Partial<BackupRepository> = {}): BackupRepository {
  return {
    ...repository,
    id: "1".repeat(32),
    providerKind: "rsync",
    status: "online",
    accessActive: true,
    capabilities: { ...repository.capabilities, restore: true },
    ...overrides,
  };
}

function makeCompletePoint(overrides: Partial<BackupRecoveryPoint> = {}): BackupRecoveryPoint {
  if (recoveryPoint.catalog.status !== "available") {
    throw new Error("expected available catalog fixture");
  }
  return {
    ...recoveryPoint,
    id: "2".repeat(32),
    repositoryId: "1".repeat(32),
    semantics: "xirang_manifest",
    state: "committed",
    physicalAvailability: "online",
    producingNodeId: 7,
    producingNodeName: "node-7",
    sourceProofStored: true,
    capabilities: { ...recoveryPoint.capabilities, restore: true },
    catalog: {
      status: "available",
      value: {
        ...recoveryPoint.catalog.value,
        generation: {
          id: GENERATION_ID,
          sequence: 2,
          state: "complete",
          startedAt: "2026-08-16T12:00:00Z",
          finishedAt: "2026-08-16T12:01:00Z",
          errorCode: "",
          correlationId: "admission-gen",
        },
        coverage: {
          ...recoveryPoint.catalog.value.coverage,
          status: "complete",
        },
        contentAvailability: { available: true, reason: null },
      },
    },
    ...overrides,
  };
}

function makeController(overrides: Partial<BackupAssetsController> = {}): BackupAssetsController {
  const route = { ...defaultBackupAssetsRouteState("data"), repositoryId: "1".repeat(32) };
  return {
    state: createInitialBackupAssetsState(route),
    repositories: {
      status: "ready",
      items: [{ status: "available", value: makeRsyncRepo() }],
      nextCursor: null,
    },
    recoveryPoints: { status: "idle", items: [], nextCursor: null },
    selectedRecoveryPoint: null,
    selectedEntry: { status: "idle", value: null },
    evidence: { status: "idle", value: null },
    diff: { status: "idle", value: null },
    content: { status: "idle", value: null },
    overlays: {
      savedSearches: { status: "idle", items: [], nextCursor: null },
      favorites: { status: "idle", items: [], nextCursor: null },
      tags: { status: "idle", items: [], nextCursor: null },
      recent: { status: "idle", items: [], nextCursor: null },
    },
    semanticIssue: null,
    composedSources: {
      applicable: false,
      status: "unavailable",
      sources: [],
      selectedSource: null,
      scope: { kind: "none", epoch: 0 },
      scopeKey: "default",
      select: vi.fn(),
      leaveIfOutside: vi.fn(() => false),
    },
    filterIssue: null,
    canRetryPreview: false,
    actions: {
      refreshRepositories: vi.fn(),
      refreshRecoveryPoints: vi.fn(),
      refreshResults: vi.fn(),
      setSearchDraft: vi.fn(),
      executeSearch: vi.fn(),
      clearSearch: vi.fn(),
      toggleSelection: vi.fn(),
      clearSelection: vi.fn(),
      loadMore: vi.fn(),
      loadOverlaySection: vi.fn(),
      toggleFavorite: vi.fn(),
      createSavedSearch: vi.fn(),
      updateSavedSearch: vi.fn(),
      deleteSavedSearch: vi.fn(),
      createTag: vi.fn(),
      updateTag: vi.fn(),
      deleteTag: vi.fn(),
      assignTag: vi.fn(),
      clearRecent: vi.fn(),
      compareRecoveryPoints: vi.fn(),
      loadExactPreview: vi.fn(),
      retryPreview: vi.fn(),
      renewPreview: vi.fn(),
      prepareDownload: vi.fn(),
      detachContent: vi.fn(),
    },
    ...overrides,
  };
}

describe("evaluateRecoveryPointAdmission", () => {
  it("rejects non-Rsync repositories", () => {
    const restic = makeRsyncRepo({ providerKind: "restic" });
    const rclone = makeRsyncRepo({ providerKind: "rclone" });
    const point = makeCompletePoint();

    expect(isRepositoryRestoreCapable(restic)).toBe(false);
    expect(isRepositoryRestoreCapable(rclone)).toBe(false);
    expect(evaluateRecoveryPointAdmission(restic, point).restoreCapable).toBe(false);
    expect(evaluateRecoveryPointAdmission(rclone, point).restoreCapable).toBe(false);
    expect(toBatchPointOption(point, restic)).toBeNull();
    expect(toBatchPointOption(point, rclone)).toBeNull();
  });

  it("rejects offline repositories, offline points, and unavailable content or incomplete coverage", () => {
    const onlineRepo = makeRsyncRepo();
    const offlineRepo = makeRsyncRepo({ status: "offline" });
    const inactiveRepo = makeRsyncRepo({ accessActive: false });
    const noRestoreRepo = makeRsyncRepo({ capabilities: { ...onlineRepo.capabilities, restore: false } });
    const point = makeCompletePoint();
    const offlinePoint = makeCompletePoint({ physicalAvailability: "offline" });
    const degradedPoint = makeCompletePoint({ state: "degraded" });
    const noRestorePoint = makeCompletePoint({ capabilities: { ...point.capabilities, restore: false } });
    const partialCoveragePoint = makeCompletePoint({
      catalog: point.catalog.status === "available"
        ? {
          status: "available",
          value: {
            ...point.catalog.value,
            coverage: { ...point.catalog.value.coverage, status: "partial" },
          },
        }
        : point.catalog,
    });
    const unavailableContentPoint = makeCompletePoint({
      catalog: point.catalog.status === "available"
        ? {
          status: "available",
          value: {
            ...point.catalog.value,
            contentAvailability: { available: false, reason: { code: "repository_offline", params: {} } },
          },
        }
        : point.catalog,
    });
    const buildingGenerationPoint = makeCompletePoint({
      catalog: point.catalog.status === "available" && point.catalog.value.generation !== null
        ? {
          status: "available",
          value: {
            ...point.catalog.value,
            generation: { ...point.catalog.value.generation, state: "building" },
          },
        }
        : point.catalog,
    });

    for (const repo of [offlineRepo, inactiveRepo, noRestoreRepo]) {
      expect(toBatchPointOption(point, repo)).toBeNull();
    }
    for (const candidate of [
      offlinePoint,
      degradedPoint,
      noRestorePoint,
      partialCoveragePoint,
      unavailableContentPoint,
      buildingGenerationPoint,
    ]) {
      expect(toBatchPointOption(candidate, onlineRepo)).toBeNull();
    }
  });

  it("rejects composed points missing source proof without marking them source-only", () => {
    const repo = makeRsyncRepo();
    for (const semantics of ["xirang_manifest", "native_snapshot"] as const) {
      const point = makeCompletePoint({
        semantics,
        composedSource: true,
        sourceProofStored: false,
        producingNodeId: 7,
      });
      const admission = evaluateRecoveryPointAdmission(repo, point);
      expect(admission.composedMissingProof).toBe(true);
      expect(admission.sourceOnly).toBe(false);
      expect(admission.restoreCapable).toBe(false);
      expect(toBatchPointOption(point, repo)).toBeNull();
    }
  });

  it("treats ordinary legacy points as original-node only when producingNodeId is known", () => {
    const repo = makeRsyncRepo();
    const legacy = makeCompletePoint({
      semantics: "native_snapshot",
      sourceProofStored: true,
      producingNodeId: 12,
    });
    const legacyNoNode = makeCompletePoint({
      semantics: "imported_baseline",
      sourceProofStored: true,
      producingNodeId: 0,
    });
    const manifestNoProof = makeCompletePoint({
      semantics: "xirang_manifest",
      sourceProofStored: false,
      producingNodeId: 9,
    });

    const legacyOption = toBatchPointOption(legacy, repo);
    expect(legacyOption?.sourceOnlyNodeId).toBe(12);
    expect(createBatchRow({ id: 1, name: "legacy", nodeId: 12, nodeName: "n12" }, legacyOption).targetNodeId).toBe(12);

    const noProofOption = toBatchPointOption(manifestNoProof, repo);
    expect(noProofOption?.sourceOnlyNodeId).toBe(9);
    expect(toBatchPointOption(legacyNoNode, repo)).toBeNull();
  });

  it("rejects explicitly disabled or over-limit points while allowing omitted recoveryEnabled from list endpoints", () => {
    const repo = makeRsyncRepo();
    const fromList = makeCompletePoint({ recoveryEnabled: undefined, sourceProofStored: true });
    const disabled = makeCompletePoint({ recoveryEnabled: false });
    const overItems = makeCompletePoint({ recoveryMaxItems: 10, entryCount: 11 });
    const overBytes = makeCompletePoint({ recoveryMaxBytes: 1024, logicalBytes: 2048 });

    expect(toBatchPointOption(fromList, repo)?.sourceOnlyNodeId).toBeUndefined();
    expect(toBatchPointOption(disabled, repo)).toBeNull();
    expect(toBatchPointOption(overItems, repo)).toBeNull();
    expect(toBatchPointOption(overBytes, repo)).toBeNull();
  });
});

describe("useRecoveryBatchPoints admission and fallback selection", () => {
  it("skips ineligible repos/points and selects the newest eligible earlier point", async () => {
    const rsyncRepoId = "11111111111111111111111111111111";
    const resticRepoId = "22222222222222222222222222222222";
    const offlineRsyncRepoId = "33333333333333333333333333333333";

    const rawRepos = [
      {
        ...fixture.repositories[0],
        id: rsyncRepoId,
        provider_kind: "rsync",
        status: "online",
        access_active: true,
        capabilities: { ...fixture.repositories[0].capabilities, restore: true },
      },
      {
        ...fixture.repositories[0],
        id: resticRepoId,
        provider_kind: "restic",
        status: "online",
        access_active: true,
      },
      {
        ...fixture.repositories[0],
        id: offlineRsyncRepoId,
        provider_kind: "rsync",
        status: "offline",
        access_active: true,
      },
    ];

    const basePoint = fixture.recoveryPoints.online[0];
    const newestComposedNoProof = {
      ...basePoint,
      id: "a".repeat(32),
      repository_id: rsyncRepoId,
      lineage: { producing_task_id: 10, producing_task_run_id: 103 },
      semantics: "xirang_manifest",
      state: "committed",
      physical_availability: "online",
      composed_source: true,
      source_proof_stored: false,
      producing_node_id: 5,
      producing_node_name: "node-5",
      captured_at: "2026-08-20T03:00:00Z",
      committed_at: "2026-08-20T03:05:00Z",
    };
    const middleOffline = {
      ...basePoint,
      id: "b".repeat(32),
      repository_id: rsyncRepoId,
      lineage: { producing_task_id: 10, producing_task_run_id: 102 },
      semantics: "xirang_manifest",
      state: "committed",
      physical_availability: "offline",
      source_proof_stored: true,
      captured_at: "2026-08-20T02:00:00Z",
      committed_at: "2026-08-20T02:05:00Z",
    };
    const earlierEligible = {
      ...basePoint,
      id: "c".repeat(32),
      repository_id: rsyncRepoId,
      lineage: { producing_task_id: 10, producing_task_run_id: 101 },
      semantics: "xirang_manifest",
      state: "committed",
      physical_availability: "online",
      composed_source: true,
      source_proof_stored: true,
      producing_node_id: 5,
      producing_node_name: "node-5",
      captured_at: "2026-08-20T01:00:00Z",
      committed_at: "2026-08-20T01:05:00Z",
    };
    const legacyOrdinary = {
      ...basePoint,
      id: "d".repeat(32),
      repository_id: rsyncRepoId,
      lineage: { producing_task_id: 11, producing_task_run_id: 201 },
      semantics: "native_snapshot",
      state: "committed",
      physical_availability: "online",
      composed_source: false,
      source_proof_stored: true,
      producing_node_id: 6,
      producing_node_name: "node-6",
      captured_at: "2026-08-20T01:00:00Z",
      committed_at: "2026-08-20T01:05:00Z",
    };

    const fetchedRepos: string[] = [];
    server.use(
      http.get(`${API}/tasks`, () => HttpResponse.json({
        code: 200,
        message: "ok",
        data: [
          { id: 10, name: "composed-app", executor_type: "composed", status: "success", node_id: 5, node: { id: 5, name: "node-5" }, enabled: true, source: "manual" },
          { id: 11, name: "legacy-app", executor_type: "rsync", status: "success", node_id: 6, node: { id: 6, name: "node-6" }, enabled: true, source: "manual" },
        ],
        total: 2,
        page: 1,
        page_size: 50,
      })),
      http.get(`${API}/backup-repositories`, () => ok({ items: rawRepos, next_cursor: null })),
      http.get(`${API}/backup-repositories/:id/recovery-points`, ({ params }) => {
        fetchedRepos.push(String(params.id));
        return ok({
          items: [newestComposedNoProof, middleOffline, earlierEligible, legacyOrdinary],
          next_cursor: null,
        });
      }),
    );

    const snapshotRef: { current: RecoveryBatchInventory | null } = { current: null };
    function Probe() {
      const value = useRecoveryBatchPoints(true);
      snapshotRef.current = value;
      return <div data-testid="status">{value.status}</div>;
    }

    renderBackupSurface(<Probe />);
    await waitFor(() => expect(screen.getByTestId("status")).toHaveTextContent("ready"));

    expect(fetchedRepos).toEqual([rsyncRepoId]);
    expect(snapshotRef.current?.partialPointsError).toBe(false);

    const task10Points = snapshotRef.current?.pointsByTask.get(10) ?? [];
    expect(task10Points.map((item) => item.recoveryPointId)).toEqual(["c".repeat(32)]);
    expect(task10Points[0]?.sourceOnlyNodeId).toBeUndefined();

    const task11Points = snapshotRef.current?.pointsByTask.get(11) ?? [];
    expect(task11Points.map((item) => item.recoveryPointId)).toEqual(["d".repeat(32)]);
    expect(task11Points[0]?.sourceOnlyNodeId).toBe(6);
  });
});

describe("BackupAssetsWorkspace composed missing proof", () => {
  it("never prompts same-node restore and hides restore buttons for composed points missing proof", () => {
    const row = buildAssetRows(1)[0];
    const point = makeCompletePoint({
      composedSource: true,
      sourceProofStored: false,
      recoveryEnabled: true,
      producingNodeId: 7,
    });
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: "1".repeat(32),
      recoveryPointId: point.id,
      entryId: row.ref.entryId,
    });
    state.result = {
      status: "ready",
      requestKey: "composed-no-proof",
      generation: 1,
      rows: [row],
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };

    renderBackupSurface(
      <BackupAssetsWorkspace
        controller={makeController({
          state,
          selectedRecoveryPoint: point,
          selectedEntry: { status: "ready", value: row.asset },
        })}
        processingRuntime={{ token: "admin-token", role: "admin", userId: 17, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
      { userId: 17 },
    );

    expect(screen.queryByText(/Only the original node|只能选择原节点/)).not.toBeInTheDocument();
    expect(screen.getByText(/Source proof missing|缺少来源证明/)).toBeVisible();
    expect(screen.queryByRole("button", { name: /^(Restore this version|恢复此版本)$/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^(Recover selected|恢复所选)$/ })).not.toBeInTheDocument();
  });
});
