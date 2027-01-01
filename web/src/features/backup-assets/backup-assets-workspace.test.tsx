import "@testing-library/jest-dom/vitest";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { useState } from "react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";

import { runAxe } from "@/test/a11y-helpers";
import type { AuthRole } from "@/context/auth-context.shared";
import { mapBackupAssetsError } from "@/lib/api/backup-assets-error";
import { ApiError, bumpAuthSessionGeneration, type SessionExpiryReturn } from "@/lib/api/core";
import { apiClient } from "@/lib/api/client";
import type { BackupAsset, BackupRecoveryPoint, SavedAssetSearch } from "@/types/domain";
import { server } from "@/test/mocks/server";

import { createInitialBackupAssetsState } from "./backup-assets-state";
import { defaultBackupAssetsRouteState, updateBackupAssetsRoute, type BackupAssetsRouteState } from "./backup-assets-route-state";
import { BackupAssetsWorkspace } from "./backup-assets-workspace";
import type { GuidedRecoveryFormProps } from "./guided-recovery-form";
import { forgetPlan, rememberPlan } from "./recovery-plan-requests";
import { useBackupAssetsState, type BackupAssetsController } from "./use-backup-assets-state";
import { buildAssetRows, recoveryPoint, renderBackupSurface as render, repository } from "./__tests__/test-utils";

const { coveragePanelRenderMock } = vi.hoisted(() => ({
  coveragePanelRenderMock: vi.fn(),
}));
const { exportPanelRenderMock, exportPanelGate } = vi.hoisted(() => {
  let pending: Promise<void> | null = null;
  let resolvePending: (() => void) | null = null;

  return {
    exportPanelRenderMock: vi.fn(),
    exportPanelGate: {
      arm() {
        pending = new Promise<void>((resolve) => {
          resolvePending = resolve;
        });
      },
      read() {
        return pending;
      },
      release() {
        const resolve = resolvePending;
        pending = null;
        resolvePending = null;
        resolve?.();
      },
      reset() {
        const resolve = resolvePending;
        pending = null;
        resolvePending = null;
        resolve?.();
      },
    },
  };
});
const { archivePanelRenderMock } = vi.hoisted(() => ({
  archivePanelRenderMock: vi.fn(),
}));

const { guidedForm } = vi.hoisted(() => ({
  guidedForm: { props: null as GuidedRecoveryFormProps | null },
}));

vi.mock("./processing-coverage-panel", () => ({
  ProcessingCoveragePanel: (props: unknown) => {
    coveragePanelRenderMock(props);
    return <section data-testid="synthetic-coverage-panel">Synthetic coverage panel</section>;
  },
}));

vi.mock("./export-job-panel", () => ({
  ExportJobPanel: (props: unknown) => {
    const pending = exportPanelGate.read();
    if (pending) throw pending;
    exportPanelRenderMock(props);
    return <section data-testid="synthetic-export-panel">Synthetic export panel</section>;
  },
}));

vi.mock("./backup-asset-processing-panel", () => ({
  BackupAssetProcessingPanel: ({ onBrowseArchive }: { onBrowseArchive?: () => void }) => (
    <button type="button" onClick={onBrowseArchive}>Open archive browser</button>
  ),
}));

vi.mock("./archive-member-panel", () => ({
  ArchiveMemberPanel: (props: { online?: boolean }) => {
    archivePanelRenderMock(props);
    return <section data-testid="synthetic-archive-panel">Synthetic archive panel</section>;
  },
}));



vi.mock("./guided-recovery-form", () => ({
  GuidedRecoveryForm: (props: GuidedRecoveryFormProps) => {
    guidedForm.props = props;
    return <section data-testid="synthetic-guided-form">Synthetic guided form</section>;
  },
}));

function controller(overrides: Partial<BackupAssetsController> = {}): BackupAssetsController {
  const route = { ...defaultBackupAssetsRouteState("data"), repositoryId: repository.id };
  return {
    state: createInitialBackupAssetsState(route),
    repositories: {
      status: "ready",
      items: [{ status: "available", value: repository }],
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

function setViewport(width: number) {
  Object.defineProperty(window, "innerWidth", { configurable: true, value: width });
  fireEvent(window, new Event("resize"));
}

function setElementRect(width: number) {
  Object.defineProperty(HTMLElement.prototype, "getBoundingClientRect", {
    configurable: true,
    value: () => ({
      x: 0,
      y: 0,
      top: 0,
      left: 0,
      right: width,
      bottom: 480,
      width,
      height: 480,
      toJSON: () => ({}),
    }) as DOMRect,
  });
}

function productionListOnlyRecoveryPoint(overrides: {
  list?: boolean;
  download?: boolean;
  contentAvailable?: boolean;
  openSequential?: boolean;
  openRange?: boolean;
} = {}): BackupRecoveryPoint {
  if (recoveryPoint.catalog.status !== "available") {
    throw new Error("expected the shared recovery-point fixture to expose a Catalog");
  }
  return {
    ...recoveryPoint,
    capabilities: {
      ...recoveryPoint.capabilities,
      openSequential: overrides.openSequential ?? true,
      download: overrides.download ?? true,
      openRange: overrides.openRange ?? false,
    },
    catalog: {
      status: "available",
      value: {
        ...recoveryPoint.catalog.value,
        contentAvailability: {
          available: overrides.contentAvailable ?? true,
          reason:
            overrides.contentAvailable === false
              ? { code: "catalog_unavailable", params: {} }
              : null,
        },
        permissions: {
          list: overrides.list ?? true,
          preview: false,
          download: false,
        },
      },
    },
  };
}

function renderPreviewEligibility(options: {
  token: string | null;
  role: AuthRole | null;
  recoveryPoint?: BackupRecoveryPoint | null;
  asset?: Partial<BackupAsset>;
}) {
  setViewport(1440);
  const row = buildAssetRows(1)[0];
  const asset: BackupAsset = {
    ...row.asset,
    entryType: "file",
    mimeType: "",
    ...options.asset,
    ref: row.asset.ref,
  };
  const point = options.recoveryPoint === undefined
    ? productionListOnlyRecoveryPoint()
    : options.recoveryPoint;
  const route = {
    ...defaultBackupAssetsRouteState("data"),
    repositoryId: repository.id,
    recoveryPointId: recoveryPoint.id,
    entryId: asset.ref.entryId,
  };
  const state = createInitialBackupAssetsState(route);
  state.result = {
    status: "ready",
    requestKey: "preview-eligibility",
    generation: 1,
    rows: [{ ...row, asset }],
    nextCursor: null,
    coverage: "complete",
    authoritativeEmpty: false,
    directory: null,
  };
  const loadExactPreview = vi.fn();
  render(
    <BackupAssetsWorkspace
      controller={controller({
        state,
        selectedRecoveryPoint: point,
        selectedEntry: { status: "ready", value: asset },
        actions: { ...controller().actions, loadExactPreview },
      })}
      processingRuntime={{
        token: options.token,
        role: options.role,
        ensureStepUpProof: vi.fn(),
      }}
      onRoutePatch={vi.fn()}
      onReturnOverview={vi.fn()}
    />
  );
  return { asset, loadExactPreview };
}

beforeAll(() => {
  setElementRect(800);
  Object.defineProperties(HTMLElement.prototype, {
    offsetHeight: { configurable: true, get: () => 480 },
    offsetWidth: { configurable: true, get: () => 800 },
    clientHeight: { configurable: true, get: () => 480 },
    clientWidth: { configurable: true, get: () => 800 },
  });
});

afterEach(() => {
  exportPanelGate.reset();
  setElementRect(800);
  Object.defineProperty(navigator, "onLine", { configurable: true, value: true });
});

describe("BackupAssetsWorkspace", () => {
  it("keeps selected Rsync entries in memory when opening guided recovery", async () => {
    setViewport(1440);
    guidedForm.props = null;
    const user = userEvent.setup();
    const rows = buildAssetRows(2);
    const selectedPoint = {
      ...recoveryPoint,
      recoveryEnabled: true,
      catalog: recoveryPoint.catalog.status === "available" ? {
        status: "available" as const,
        value: {
          ...recoveryPoint.catalog.value,
          generation: {
            id: "c".repeat(32), sequence: 4, state: "complete" as const,
            startedAt: "2026-08-16T12:00:00Z", finishedAt: "2026-08-16T12:01:00Z",
            errorCode: "" as const, correlationId: "recovery-generation",
          },
        },
      } : recoveryPoint.catalog,
    };
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: selectedPoint.id,
    });
    state.result = { status: "ready", requestKey: "recovery", generation: 1, rows, nextCursor: null, coverage: "complete", authoritativeEmpty: false, directory: null };
    state.selection = new Map(rows.map((row) => [`${row.ref.recoveryPointId}:${row.ref.entryId}`, row.ref]));
    render(
      <BackupAssetsWorkspace
        controller={controller({ state, selectedRecoveryPoint: selectedPoint, repositories: { status: "ready", items: [{ status: "available", value: { ...repository, providerKind: "rsync" } }], nextCursor: null } })}
        processingRuntime={{ token: "admin-token", role: "admin", userId: 17, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: /Recover selected|恢复所选/ }));
    await screen.findByTestId("synthetic-guided-form");
    expect(guidedForm.props).toMatchObject({ entryIds: rows.map((row) => row.ref.entryId) });
    // Read through a fresh reference: the reset above narrows `guidedForm.props` itself to null.
    const form: { props: GuidedRecoveryFormProps | null } = guidedForm;
    expect(form.props?.entryNames).toEqual(new Map(rows.map((row) => [row.ref.entryId, row.asset.name])));
    expect(window.location.search).not.toMatch(/entry|selection|secret|proof|reason/i);
  });

  it.each(["restic", "rclone", "rsync"] as const)("shows original-node restrictions only for applicable %s points", (providerKind) => {
    setViewport(1440);
    guidedForm.props = null;
    const row = buildAssetRows(1)[0];
    const selectedPoint = {
      ...recoveryPoint,
      semantics: providerKind === "restic" ? "native_snapshot" as const : "xirang_manifest" as const,
      sourceProofStored: false,
      catalog: recoveryPoint.catalog.status === "available" ? {
        status: "available" as const,
        value: {
          ...recoveryPoint.catalog.value,
          generation: {
            id: "c".repeat(32), sequence: 4, state: "complete" as const,
            startedAt: "2026-08-16T12:00:00Z", finishedAt: "2026-08-16T12:01:00Z",
            errorCode: "" as const, correlationId: "recovery-generation",
          },
        },
      } : recoveryPoint.catalog,
    };
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: selectedPoint.id,
      entryId: row.ref.entryId,
    });
    state.result = { status: "ready", requestKey: "inspected-recovery", generation: 1, rows: [row], nextCursor: null, coverage: "complete", authoritativeEmpty: false, directory: null };
    render(
      <BackupAssetsWorkspace
        controller={controller({ state, repositories: { status: "ready", items: [{ status: "available", value: { ...repository, providerKind } }], nextCursor: null }, selectedRecoveryPoint: selectedPoint, selectedEntry: { status: "ready", value: row.asset } })}
        processingRuntime={{ token: "admin-token", role: "admin", userId: 17, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    const sameNode = /Only the original node|只能选择原节点/;
    if (providerKind === "rsync") {
      expect(screen.getByText(sameNode)).toBeVisible();
      return;
    }
    expect(screen.queryByText(sameNode)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Recover this item|恢复此项/ })).not.toBeInTheDocument();
    expect(screen.queryByText(/native repository tools|原生工具/)).not.toBeInTheDocument();
    expect(screen.getByText(/暂不支持受管恢复与自动启动|Managed restore and automatic startup are not supported/)).toBeVisible();
    expect(screen.getByText(/下载需通过权限与安全检查|download requires permission and security checks/)).toBeVisible();
    expect(screen.getByText(/导出按所选文件单独核验|Export is checked separately for selected files/)).toBeVisible();
    expect(screen.queryByText(/\.Browse|\.Listing|\.Export/)).not.toBeInTheDocument();
  });

  it.each([
    ["operator with preview", "operator", true, true, /仅可浏览与预览；下载与导出需管理员|Browse and preview only; download and export require an administrator/],
    ["operator without preview", "operator", false, false, /仅可浏览列表；预览暂不可用，下载与导出需管理员|Listing only; preview is unavailable, and download and export require an administrator/],
    ["admin without download capability", "admin", true, false, /当前版本不支持下载|download is unavailable for this version/],
    ["admin without preview", "admin", false, false, /预览与下载暂不可用|preview and download are unavailable/],
  ] as const)("describes actual %s actions for restic without promising download or native-only retrieval", (_, role, contentAvailable, download, expected) => {
    setViewport(1440);
    setElementRect(1440);
    const row = buildAssetRows(1)[0];
    const selectedPoint = {
      ...productionListOnlyRecoveryPoint({ contentAvailable, download, openSequential: contentAvailable }),
      semantics: "native_snapshot" as const,
      sourceProofStored: false,
    };
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: selectedPoint.id,
      entryId: row.ref.entryId,
    });
    state.result = { status: "ready", requestKey: "restic-role", generation: 1, rows: [row], nextCursor: null, coverage: "complete", authoritativeEmpty: false, directory: null };
    render(
      <BackupAssetsWorkspace
        controller={controller({ state, repositories: { status: "ready", items: [{ status: "available", value: { ...repository, providerKind: "restic" } }], nextCursor: null }, selectedRecoveryPoint: selectedPoint, selectedEntry: { status: "ready", value: row.asset } })}
        processingRuntime={{ token: `${role}-token`, role, userId: 17, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    const summary = screen.getByText(expected);
    expect(summary).toBeVisible();
    expect(screen.queryByText(/native repository tools|原生工具/)).not.toBeInTheDocument();
    if (role === "operator") {
      expect(summary.textContent).not.toMatch(/受管恢复需管理员|managed restore requires an administrator|download, export and managed restore/i);
    } else {
      expect(summary).toHaveTextContent(/导出按所选文件单独核验|Export is checked separately for selected files/);
    }
    expect(screen.getByRole("region", { name: /File results|文件结果/ })).toHaveClass("min-h-0");
  });

  it("opens the lazy export dialog only from an Admin explicit selection", async () => {
    setViewport(1440);
    exportPanelRenderMock.mockClear();
    const user = userEvent.setup();
    const rows = buildAssetRows(1);
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    });
    state.result = { status: "ready", requestKey: "test", generation: 1, rows, nextCursor: null, coverage: "complete", authoritativeEmpty: false, directory: null };
    state.selection = new Map([[`${rows[0].ref.recoveryPointId}:${rows[0].ref.entryId}`, rows[0].ref]]);
    const onRoutePatch = vi.fn();
    render(
      <BackupAssetsWorkspace
        controller={controller({ state, selectedRecoveryPoint: recoveryPoint })}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: /导出所选|Export selected/ }));
    expect(await screen.findByRole("dialog", { name: /导出备份资产|Export backup assets/ })).toBeInTheDocument();
    expect(await screen.findByTestId("synthetic-export-panel")).toBeInTheDocument();
    expect(exportPanelRenderMock).toHaveBeenCalledWith(expect.objectContaining({
      open: true,
      exportJobId: undefined,
      selection: [{ ref: rows[0].ref, logicalBytes: rows[0].asset.size }],
    }));
    expect(onRoutePatch).not.toHaveBeenCalledWith(expect.objectContaining({ selection: expect.anything() }));
  });

  it("freezes explicit export refs before the lazy panel resolves", async () => {
    setViewport(1440);
    exportPanelRenderMock.mockClear();
    exportPanelGate.arm();
    const user = userEvent.setup();
    const rows = buildAssetRows(2);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const initialState = createInitialBackupAssetsState(route);
    initialState.result = {
      status: "ready",
      requestKey: "initial-export-selection",
      generation: 1,
      rows,
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };
    initialState.selection = new Map([[`${rows[0].ref.recoveryPointId}:${rows[0].ref.entryId}`, rows[0].ref]]);
    const rendered = render(
      <BackupAssetsWorkspace
        controller={controller({ state: initialState, selectedRecoveryPoint: recoveryPoint })}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: /导出所选|Export selected/ }));
    expect(await screen.findByRole("dialog", { name: /导出备份资产|Export backup assets/ })).toBeInTheDocument();
    expect(exportPanelRenderMock).not.toHaveBeenCalled();

    const replacementState = createInitialBackupAssetsState({
      ...route,
      parentEntryId: rows[1].ref.entryId,
    });
    replacementState.result = {
      status: "ready",
      requestKey: "replaced-export-selection",
      generation: 2,
      rows: [rows[1]],
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };
    replacementState.selection = new Map([[`${rows[1].ref.recoveryPointId}:${rows[1].ref.entryId}`, rows[1].ref]]);
    rendered.rerender(
      <BackupAssetsWorkspace
        controller={controller({ state: replacementState, selectedRecoveryPoint: recoveryPoint })}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    await act(async () => {
      exportPanelGate.release();
      await Promise.resolve();
    });

    await waitFor(() => expect(exportPanelRenderMock).toHaveBeenCalledWith(expect.objectContaining({
      open: true,
      selection: [{ ref: rows[0].ref, logicalBytes: rows[0].asset.size }],
    })));
  });

  it.each(["operator", "viewer"] as const)("does not expose bulk export to the %s role", (role) => {
    setViewport(1440);
    const rows = buildAssetRows(1);
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    });
    state.result = { status: "ready", requestKey: "role-matrix", generation: 1, rows, nextCursor: null, coverage: "complete", authoritativeEmpty: false, directory: null };
    state.selection = new Map([[`${rows[0].ref.recoveryPointId}:${rows[0].ref.entryId}`, rows[0].ref]]);
    render(
      <BackupAssetsWorkspace
        controller={controller({ state, selectedRecoveryPoint: recoveryPoint })}
        processingRuntime={{ token: `${role}-token`, role, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    expect(screen.queryByRole("button", { name: /Export selected|导出所选/ })).not.toBeInTheDocument();
  });

  it("closes a direct-route export on context reset and focuses the results fallback", async () => {
    setViewport(1440);
    const exportJobId = "d".repeat(32);
    const directRoute = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      exportJobId,
    };
    const directState = createInitialBackupAssetsState(directRoute);
    const runtime = { token: "admin-token", role: "admin" as const, ensureStepUpProof: vi.fn() };
    const rendered = render(
      <BackupAssetsWorkspace
        controller={controller({ state: directState })}
        processingRuntime={runtime}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    expect(await screen.findByRole("dialog", { name: /导出备份资产|Export backup assets/ })).toBeInTheDocument();

    rendered.rerender(
      <BackupAssetsWorkspace
        controller={controller({ state: createInitialBackupAssetsState({ ...directRoute, exportJobId: undefined }) })}
        processingRuntime={runtime}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    await waitFor(() => expect(screen.queryByRole("dialog", { name: /导出备份资产|Export backup assets/ })).not.toBeInTheDocument());
    expect(screen.getByRole("region", { name: /File results|文件结果/ })).toHaveFocus();
  });

  it("loads the Admin processing surface only after an authorized interaction", async () => {
    setViewport(1440);
    coveragePanelRenderMock.mockClear();
    const user = userEvent.setup();
    const ensureStepUpProof = vi.fn();
    render(
      <BackupAssetsWorkspace
        controller={controller()}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    const trigger = screen.getByRole("button", { name: /File processing progress|文件处理进度/ });
    expect(screen.queryByTestId("synthetic-coverage-panel")).not.toBeInTheDocument();
    expect(coveragePanelRenderMock).not.toHaveBeenCalled();
    await user.click(trigger);
    expect(await screen.findByRole("dialog", { name: /File processing progress|文件处理进度/ })).toBeInTheDocument();
    expect(await screen.findByTestId("synthetic-coverage-panel")).toBeInTheDocument();
    expect(coveragePanelRenderMock).toHaveBeenCalledWith(expect.objectContaining({
      token: "admin-token",
      role: "admin",
      ensureStepUpProof,
    }));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(trigger).toHaveFocus());
  });

  it("keeps the lazy Admin processing dialog axe-clean", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    render(
      <BackupAssetsWorkspace
        controller={controller()}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    await user.click(screen.getByRole("button", { name: /File processing progress|文件处理进度/ }));
    expect(await screen.findByRole("dialog", { name: /File processing progress|文件处理进度/ })).toBeInTheDocument();
    expect(await runAxe(document.body)).toHaveNoViolations();
  });

  it("does not expose the processing administration trigger to operators", () => {
    setViewport(1440);
    render(
      <BackupAssetsWorkspace
        controller={controller()}
        processingRuntime={{ token: "operator-token", role: "operator", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    expect(screen.queryByRole("button", { name: /File processing progress|文件处理进度/ })).not.toBeInTheDocument();
  });

  it("gives the result list the full width until file detail opens, then splits browser and preview", () => {
    setViewport(1440);
    setElementRect(1440);
    const row = buildAssetRows(1)[0];
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const { container, rerender } = render(
      <BackupAssetsWorkspace controller={controller()} onRoutePatch={vi.fn()} onReturnOverview={vi.fn()} />
    );

    expect(screen.getByTestId("backup-assets-workspace")).toHaveAttribute("data-viewport", "desktop");
    expect(screen.getByRole("region", { name: /File results|文件结果/ })).toBeInTheDocument();
    expect(screen.queryByRole("separator")).not.toBeInTheDocument();
    expect(screen.queryByRole("complementary", { name: /File inspector|文件检查器/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Focused reading|专注阅读/ })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Open file context|打开文件上下文/ })).toBeInTheDocument();
    expect(screen.queryByLabelText(/Repository|仓库/)).not.toBeInTheDocument();
    expect(container.querySelectorAll('[data-component="data-surface"], [data-component="card"]')).toHaveLength(0);

    rerender(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState({ ...route, entryId: row.ref.entryId }),
          selectedRecoveryPoint: recoveryPoint,
          selectedEntry: { status: "ready", value: row.asset },
        })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );
    expect(screen.getByRole("region", { name: /File results|文件结果/ })).toBeInTheDocument();
    expect(screen.getByRole("separator")).toHaveAttribute("aria-valuenow", "42");
    expect(screen.getByRole("complementary", { name: /File inspector|文件检查器/ })).toHaveTextContent(row.asset.name);
  });

  it("keeps the opened desktop result focused and scrolled while detail opens and closes", async () => {
    setViewport(1440);
    setElementRect(1440);
    const user = userEvent.setup();
    const rows = buildAssetRows(24);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      layout: "list" as const,
    };
    const onRoutePatch = vi.fn();
    const renderWorkspace = (selected: boolean) => {
      const state = createInitialBackupAssetsState(selected ? { ...route, entryId: rows[2].ref.entryId } : route);
      state.result = {
        status: "ready", requestKey: "desktop-detail", generation: 1, rows, nextCursor: null,
        coverage: "complete", authoritativeEmpty: false, directory: null,
      };
      return (
        <BackupAssetsWorkspace
          controller={controller({
            state,
            selectedRecoveryPoint: recoveryPoint,
            selectedEntry: selected ? { status: "ready", value: rows[2].asset } : { status: "idle", value: null },
          })}
          onRoutePatch={onRoutePatch}
          onReturnOverview={vi.fn()}
        />
      );
    };
    const rendered = render(renderWorkspace(false));
    (await screen.findByRole("list")).scrollTop = 88;

    await user.click(screen.getByRole("button", { name: new RegExp(rows[2].asset.name) }));
    expect(onRoutePatch).toHaveBeenCalledWith({ entryId: rows[2].ref.entryId });
    rendered.rerender(renderWorkspace(true));
    expect(screen.getByRole("separator")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("list").scrollTop).toBe(88));
    await waitFor(() => expect(screen.getByRole("button", { name: new RegExp(rows[2].asset.name) })).toHaveFocus());

    await user.click(screen.getByRole("button", { name: /Close file inspector|关闭文件检查器/ }));
    rendered.rerender(renderWorkspace(false));
    expect(screen.queryByRole("separator")).not.toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("list").scrollTop).toBe(88));
    await waitFor(() => expect(screen.getByRole("button", { name: new RegExp(rows[2].asset.name) })).toHaveFocus());
  });

  it.each([390, 1440])(
    "detaches preview and selection before directory navigation, then restores the valid origin at %ipx",
    async (viewport) => {
    setViewport(viewport);
    const user = userEvent.setup();
    const row = buildAssetRows(1)[0];
    row.asset.entryType = "directory";
    row.asset.name = "nested-directory";
    const rootRoute = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    };
    const nestedRoute = { ...rootRoute, parentEntryId: row.ref.entryId };
    const rootState = createInitialBackupAssetsState(rootRoute);
    rootState.result = {
      status: "ready", requestKey: "directory-root", generation: 1, rows: [row], nextCursor: null,
      coverage: "complete", authoritativeEmpty: false,
      directory: { current: null, parent: null, breadcrumb: [] },
    };
    rootState.selection = new Map([[`${row.ref.recoveryPointId}:${row.ref.entryId}`, row.ref]]);
    const nestedState = createInitialBackupAssetsState(nestedRoute);
    nestedState.result = {
      status: "ready", requestKey: "directory-child", generation: 2, rows: [], nextCursor: null,
      coverage: "complete", authoritativeEmpty: true,
      directory: {
        current: { ref: row.ref, name: row.asset.name },
        parent: null,
        breadcrumb: [{ ref: row.ref, name: row.asset.name }],
      },
    };
    const detachContent = vi.fn();
    const clearSelection = vi.fn();
    const actions = { ...controller().actions, detachContent, clearSelection };
    const onRoutePatch = vi.fn();
    const renderWorkspace = (state: typeof rootState) => (
      <BackupAssetsWorkspace
        controller={controller({ state, selectedRecoveryPoint: recoveryPoint, actions })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />
    );
    const rendered = render(renderWorkspace(rootState));
    const list = await screen.findByRole("list");
    list.scrollTop = 88;

    await user.click(screen.getByRole("button", { name: new RegExp(row.asset.name) }));
    expect(detachContent).toHaveBeenCalledTimes(1);
    expect(clearSelection).toHaveBeenCalledTimes(1);
    expect(detachContent.mock.invocationCallOrder[0]).toBeLessThan(onRoutePatch.mock.invocationCallOrder[0]);
    expect(clearSelection.mock.invocationCallOrder[0]).toBeLessThan(onRoutePatch.mock.invocationCallOrder[0]);
    expect(onRoutePatch).toHaveBeenLastCalledWith({ parentEntryId: row.ref.entryId, entryId: undefined });

    rendered.rerender(renderWorkspace(nestedState));
    await user.click(screen.getByRole("button", { name: /Up one directory|返回上级目录/ }));
    expect(detachContent).toHaveBeenCalledTimes(2);
    expect(clearSelection).toHaveBeenCalledTimes(2);
    expect(onRoutePatch).toHaveBeenLastCalledWith({ parentEntryId: undefined, entryId: undefined });

    rendered.rerender(renderWorkspace(rootState));
    const restoredList = await screen.findByRole("list");
    await waitFor(() => expect(restoredList.scrollTop).toBe(88));
    await waitFor(() => expect(screen.getByRole("button", { name: new RegExp(row.asset.name) })).toHaveFocus());
    },
  );

  it("keeps the mobile context toolbar controls at 44px touch targets", () => {
    setViewport(390);
    render(
      <BackupAssetsWorkspace
        controller={controller()}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    const touchTargets = [
      screen.getByRole("button", { name: /Open file context|打开文件上下文/ }),
      screen.getByRole("button", { name: /Saved searches|保存搜索/ }),
      screen.getByRole("button", { name: /Favorites|收藏/ }),
      screen.getByRole("button", { name: /Tags|标签/ }),
      screen.getByRole("button", { name: /Recent|最近/ }),
      screen.getByRole("button", { name: /File processing progress|文件处理进度/ }),
    ];
    for (const target of touchTargets) expect(target).toHaveClass("min-h-11", "touch-target");
  });

  it("folds the workspace tools and point details away on a phone until asked for", async () => {
    setViewport(390);
    const user = userEvent.setup();
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"), repositoryId: repository.id, recoveryPointId: recoveryPoint.id,
    });
    render(
      <BackupAssetsWorkspace
        controller={controller({ state, selectedRecoveryPoint: recoveryPoint })}
        processingRuntime={{ token: "admin-token", role: "admin", userId: 17, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    const tools = screen.getByRole("button", { name: /More tools|更多工具/ });
    const folded = screen.getByRole("button", { name: /Saved searches|保存搜索/ }).closest(".col-span-full");
    expect(tools).toHaveAttribute("aria-expanded", "false");
    expect(folded).toHaveClass("hidden");
    await user.click(tools);
    expect(tools).toHaveAttribute("aria-expanded", "true");
    expect(folded).not.toHaveClass("hidden");

    const facts = screen.getByRole("button", { name: /restic/ });
    expect(facts).toHaveClass("min-h-11", "touch-target");
    const history = screen.getByText(/Restores of this point|此恢复点的恢复记录/);
    expect(history).not.toBeVisible();
    await user.click(facts);
    expect(facts).toHaveAttribute("aria-expanded", "true");
    expect(history).toBeVisible();
  });

  it("does not persist presentation widths through legacy workspace preferences", () => {
    setViewport(1440);
    setElementRect(1440);
    const row = buildAssetRows(1)[0];
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: row.ref.entryId,
    };

    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState(route),
          selectedRecoveryPoint: recoveryPoint,
          selectedEntry: { status: "ready", value: row.asset },
        })}
        preferences={{ version: 1, layout: "list", contextWidth: 320, inspectorWidth: 480 }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    expect(screen.getByRole("separator")).toHaveAttribute("aria-valuenow", "42");
  });

  it("uses the sequential layout before the AppShell can contain all desktop track minima", () => {
    setViewport(700);

    render(
      <BackupAssetsWorkspace controller={controller()} onRoutePatch={vi.fn()} onReturnOverview={vi.fn()} />
    );

    expect(screen.getByTestId("backup-assets-workspace")).toHaveAttribute(
      "data-viewport",
      "intermediate"
    );
    expect(screen.getByRole("button", { name: /Open file context|打开文件上下文/ })).toBeInTheDocument();
    expect(
      screen.queryByRole("complementary", { name: /File inspector|文件检查器/ })
    ).not.toBeInTheDocument();
  });

  it("bounds the workspace to the available viewport above mobile navigation", () => {
    setViewport(1440);
    const desktop = render(
      <BackupAssetsWorkspace controller={controller()} onRoutePatch={vi.fn()} onReturnOverview={vi.fn()} />
    );
    expect(screen.getByTestId("backup-assets-workspace")).toHaveStyle({
      height: "calc(100dvh - 14.25rem)",
    });
    desktop.unmount();

    setViewport(375);
    render(
      <BackupAssetsWorkspace controller={controller()} onRoutePatch={vi.fn()} onReturnOverview={vi.fn()} />
    );
    expect(screen.getByTestId("backup-assets-workspace")).toHaveStyle({
      height: "calc(100dvh - 20.5rem)",
    });
    expect(screen.getByTestId("backup-assets-workspace")).toHaveClass("min-h-[20rem]");
  });

  it("keeps mobile workspace height stable when selecting files while reserving list space above Load more", () => {
    setViewport(320);
    setElementRect(320);
    const rows = buildAssetRows(2);
    const baseState = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
    });
    baseState.result = { status: "ready", requestKey: "mobile-select", generation: 1, rows, nextCursor: "next-page", coverage: "complete", authoritativeEmpty: false, directory: null };

    const rendered = render(
      <BackupAssetsWorkspace
        controller={controller({ state: baseState, selectedRecoveryPoint: recoveryPoint })}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    const workspace = screen.getByTestId("backup-assets-workspace");
    expect(workspace).toHaveStyle({ height: "calc(100dvh - 20.5rem)" });
    const listOuter = screen.getByRole("list").parentElement;
    const loadMore = screen.getByRole("button", { name: /Load more|加载更多/ });
    expect(listOuter).toHaveClass("min-h-[14rem]", "overflow-hidden");
    expect(listOuter!.compareDocumentPosition(loadMore) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    const selectedState = {
      ...baseState,
      selection: new Map([[`${rows[0].ref.recoveryPointId}:${rows[0].ref.entryId}`, rows[0].ref]]),
    };
    rendered.rerender(
      <BackupAssetsWorkspace
        controller={controller({ state: selectedState, selectedRecoveryPoint: recoveryPoint })}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    expect(workspace).toHaveStyle({ height: "calc(100dvh - 20.5rem)" });
    const bulkBar = screen.getByTestId("asset-bulk-bar");
    expect(bulkBar.compareDocumentPosition(screen.getByRole("list")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(listOuter).toHaveClass("min-h-[14rem]", "overflow-hidden");
    expect(listOuter!.compareDocumentPosition(screen.getByRole("button", { name: /Load more|加载更多/ })) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("renders the repositories view as read-only server facts with a permission-backed browse command", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "repositories" as const,
      repositoryId: repository.id,
    };
    const state = createInitialBackupAssetsState(route);

    render(
      <BackupAssetsWorkspace
        controller={controller({ state })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />
    );

    const management = await screen.findByRole("region", {
      name: /Repository management|仓库管理/,
    });
    expect(management).toHaveTextContent(repository.displayName);
    expect(management).toHaveTextContent(/Restic/);
    expect(management).toHaveTextContent(/Native snapshot|原生快照/);
    expect(management).toHaveTextContent(/Backend versioned|后端版本化/);
    expect(management).toHaveTextContent(/File list|文件列表/);
    expect(management).toHaveTextContent(/Capabilities|能力/);
    expect(management).toHaveTextContent(/Permissions|权限/);
    expect(within(management).queryByRole("button", { name: /reconnect|重连|purge|清除/i })).not.toBeInTheDocument();

    await user.click(
      within(management).getByRole("button", {
        name: /Browse .*Synthetic Primary Repository|浏览.*Synthetic Primary Repository/,
      })
    );
    expect(onRoutePatch).toHaveBeenCalledWith({
      view: "browse",
      repositoryId: repository.id,
    });
  });

  it("shows Admin lifecycle actions on the repositories view and keeps operators read-only", async () => {
    setViewport(1440);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "repositories" as const,
      repositoryId: repository.id,
    };
    const state = createInitialBackupAssetsState(route);
    const { rerender } = render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          recoveryPoints: {
            status: "ready",
            items: [{ status: "available", value: recoveryPoint }],
            nextCursor: null,
          },
        })}
        processingRuntime={{ token: "admin-token", role: "admin", userId: 7, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    const management = await screen.findByRole("region", { name: /Repository management|仓库管理/ });
    expect(within(management).getByRole("button", { name: /Reconnect|重连/ })).toBeInTheDocument();
    expect(within(management).getByRole("button", { name: /Reconcile|重新探测/ })).toBeInTheDocument();
    expect(await screen.findByRole("region", { name: /Retention policies|保留策略/ })).toBeInTheDocument();
    expect(screen.getByLabelText(/Hold recovery point|冻结恢复点/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Create hold|创建冻结/ })).toBeInTheDocument();

    rerender(
      <BackupAssetsWorkspace
        controller={controller({ state })}
        processingRuntime={{ token: "operator-token", role: "operator", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );
    expect(within(screen.getByRole("region", { name: /Repository management|仓库管理/ }))
      .queryByRole("button", { name: /Reconnect|重连/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /Retention policies|保留策略/ })).not.toBeInTheDocument();
  });

  it("uses a context dialog at intermediate width and returns focus to its trigger", async () => {
    setViewport(768);
    const user = userEvent.setup();
    render(<BackupAssetsWorkspace controller={controller()} onRoutePatch={vi.fn()} onReturnOverview={vi.fn()} />);

    expect(screen.getByTestId("backup-assets-workspace")).toHaveAttribute("data-viewport", "intermediate");
    const trigger = screen.getByRole("button", { name: /Open file context|打开文件上下文/ });
    await user.click(trigger);
    expect(screen.getByRole("dialog", { name: /File context|文件上下文/ })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
    expect(screen.queryByRole("complementary", { name: /File inspector|文件检查器/ })).not.toBeInTheDocument();
  });

  it("renders a closed feature-disabled region without asset probes or fake data", () => {
    setViewport(1440);
    const onReturnOverview = vi.fn();
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState({
            ...defaultBackupAssetsRouteState("data"), view: "repositories", repositoryId: repository.id,
          }),
          repositories: {
            status: "blocked",
            items: [],
            nextCursor: null,
            error: {
              code: "feature_disabled",
              translationKey: "backupAssets.errors.featureDisabled",
              retryable: false,
              action: "return_overview",
            },
          },
        })}
        processingRuntime={{ token: "operator-token", role: "operator", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={onReturnOverview}
      />,
    );

    expect(screen.getByRole("alert")).toHaveTextContent(/not enabled|未启用/);
    expect(screen.queryByRole("link", { name: /View service status|查看服务状态/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: /File results|文件结果/ })).not.toBeInTheDocument();
    expect(screen.queryByText(repository.displayName)).not.toBeInTheDocument();
  });

  it("gives Admin a CTA from the disabled workspace to the readiness panel", () => {
    setViewport(1440);
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState({
            ...defaultBackupAssetsRouteState("data"), view: "repositories", repositoryId: repository.id,
          }),
          repositories: {
            status: "blocked",
            items: [],
            nextCursor: null,
            error: {
              code: "feature_disabled",
              translationKey: "backupAssets.errors.featureDisabled",
              retryable: false,
              action: "return_overview",
            },
          },
        })}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    const cta = screen.getByRole("link", { name: /View service status|查看服务状态/ });
    expect(cta).toHaveAttribute("href", "/app/backups/overview#backup-assets-ga");
    expect(screen.queryByText(/command_unsupported|shared_restic_identity/)).not.toBeInTheDocument();
  });

  it("renders a repository load error instead of an empty management panel", () => {
    setViewport(1440);
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState({
            ...defaultBackupAssetsRouteState("data"), view: "repositories", repositoryId: repository.id,
          }),
          repositories: {
            status: "error",
            items: [],
            nextCursor: null,
            error: {
              code: "unknown",
              translationKey: "backupAssets.errors.unknown",
              retryable: true,
              action: "retry",
            },
          },
        })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(/could not be loaded|无法加载/);
    expect(screen.queryByRole("region", { name: /Repository management|仓库管理/ })).not.toBeInTheDocument();
  });

  it("keeps Files browsing usable when optional repository context fails to load", () => {
    setViewport(1440);
    render(
      <BackupAssetsWorkspace
        controller={controller({
          repositories: {
            status: "error",
            items: [],
            nextCursor: null,
            error: {
              code: "unknown",
              translationKey: "backupAssets.errors.unknown",
              retryable: true,
              action: "retry",
            },
          },
        })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    expect(screen.getByRole("region", { name: /File results|文件结果/ })).toBeInTheDocument();
    expect(screen.getByTestId("backup-assets-workspace")).toBeInTheDocument();
  });

  it("renders an exact recovery-point blocked state without mounting asset controls", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const expiredRecoveryPoint = { ...recoveryPoint, state: "expired" as const };
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: expiredRecoveryPoint.id,
    };

    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState(route),
          selectedRecoveryPoint: expiredRecoveryPoint,
          semanticIssue: {
            reason: "recovery_point_expired",
            translationKey: "backupAssets.errors.recoveryPointExpired",
            patch: { parentEntryId: undefined, entryId: undefined },
          },
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />
    );

    const results = screen.getByRole("region", { name: /File results|文件结果/ });
    expect(within(results).getByRole("alert")).toHaveTextContent(/expired|已过期/i);
    expect(results).toHaveTextContent(expiredRecoveryPoint.producingTaskName);
    expect(screen.queryByRole("searchbox", { name: /Search files|搜索文件/ })).not.toBeInTheDocument();

    await user.click(
      within(results).getByRole("button", { name: /Return to repository context|返回仓库上下文/ })
    );
    expect(onRoutePatch).toHaveBeenCalledWith({
      recoveryPointId: undefined,
      parentEntryId: undefined,
      entryId: undefined,
    });
  });

  it("blocks an unavailable route filter without showing unfiltered results", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      favoriteOnly: true,
      sort: "relevance" as const,
      direction: "desc" as const,
    };

    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState(route),
          selectedRecoveryPoint: recoveryPoint,
          filterIssue: {
            reason: "favorite_filter_unavailable",
            translationKey: "backupAssets.errors.favoriteFilterUnavailable",
            patch: { favoriteOnly: false },
          },
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />
    );

    const results = screen.getByRole("region", { name: /File results|文件结果/ });
    expect(within(results).getByRole("alert")).toHaveTextContent(/favorite filter|收藏筛选/i);
    expect(within(results).queryByRole("searchbox")).not.toBeInTheDocument();
    await user.click(
      within(results).getByRole("button", { name: /Clear unavailable filter|清除不可用筛选/ })
    );
    expect(onRoutePatch).toHaveBeenCalledWith({ favoriteOnly: false });
  });

  it("composes the browser with controller-owned temporary search state", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const setSearchDraft = vi.fn();
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState({
            ...defaultBackupAssetsRouteState("data"),
            repositoryId: repository.id,
            recoveryPointId: recoveryPoint.id,
          }),
          selectedRecoveryPoint: recoveryPoint,
          actions: {
            refreshRepositories: vi.fn(),
            refreshRecoveryPoints: vi.fn(),
            refreshResults: vi.fn(),
            setSearchDraft,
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
        })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    await user.type(
      screen.getByRole("searchbox", { name: /Search files|搜索文件/ }),
      "term"
    );
    expect(setSearchDraft).toHaveBeenCalled();
  });

  it("restores the captured browse snapshot after clearing a temporary all-retained search", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const directoryId = "c".repeat(64);
    const backupSetId = "1".repeat(32);
    const tagId = "2".repeat(32);
    const browseRows = buildAssetRows(2);
    const listedFile = browseRows[1];
    listedFile.asset.name = "retained-browse-file.yaml";
    const browseRoute: BackupAssetsRouteState = {
      ...defaultBackupAssetsRouteState("data"),
      nodeId: 3,
      backupSetId,
      repositoryId: repository.id,
      taskId: 7,
      recoveryPointId: recoveryPoint.id,
      parentEntryId: directoryId,
      types: ["file"],
      tagId,
      favoriteOnly: true,
      sort: "size",
      direction: "desc",
      layout: "grid",
    };
    let currentRoute = browseRoute;

    function StatefulWorkspace() {
      const [route, setRoute] = useState(browseRoute);
      const [searchDraft, setSearchDraft] = useState("");
      const [submittedSearchQuery, setSubmittedSearchQuery] = useState<string | null>(null);

      const applyPatch = (patch: Partial<BackupAssetsRouteState>) => {
        const result = updateBackupAssetsRoute(route, patch);
        if (result.status !== "valid") return;
        currentRoute = result.state;
        setRoute(result.state);
      };

      const state = createInitialBackupAssetsState(route);
      state.searchDraft = searchDraft;
      state.submittedSearchQuery = submittedSearchQuery;
      if (route.view === "browse") {
        state.result = {
          status: "ready",
          requestKey: "browse:retained-directory",
          generation: 1,
          rows: browseRows,
          nextCursor: null,
          coverage: "complete",
          authoritativeEmpty: false,
          directory: {
            current: {
              name: "retained-browse-directory",
              ref: { recoveryPointId: recoveryPoint.id, entryId: directoryId },
            },
            parent: null,
            breadcrumb: [
              {
                name: "retained-browse-directory",
                ref: { recoveryPointId: recoveryPoint.id, entryId: directoryId },
              },
            ],
          },
        };
      } else {
        state.result = {
          status: "ready",
          requestKey: "search:all-retained",
          generation: 2,
          rows: [],
          nextCursor: null,
          coverage: "complete",
          authoritativeEmpty: true,
          directory: null,
        };
      }

      return (
        <BackupAssetsWorkspace
          controller={controller({
            state,
            selectedRecoveryPoint: recoveryPoint,
            actions: {
              ...controller().actions,
              setSearchDraft,
              executeSearch: (query?: string) => {
                const normalized = (query ?? searchDraft).trim();
                setSearchDraft(normalized);
                setSubmittedSearchQuery(normalized);
              },
              clearSearch: () => {
                setSearchDraft("");
                setSubmittedSearchQuery(null);
              },
            },
          })}
          onRoutePatch={applyPatch}
          onReturnOverview={vi.fn()}
        />
      );
    }

    render(<StatefulWorkspace />);

    expect(screen.getByRole("button", { name: "retained-browse-directory" })).toHaveAttribute("aria-current", "page");
    expect(
      screen.getByRole("button", {
        name: /Open file or directory retained-browse-file.yaml|打开文件或目录 retained-browse-file.yaml/,
      }),
    ).toBeInTheDocument();

    await user.type(screen.getByRole("searchbox", { name: /Search files|搜索文件/ }), "term");
    await user.selectOptions(screen.getByRole("combobox", { name: /Search scope|搜索范围/ }), "all_retained");
    expect(currentRoute.view).toBe("browse");
    expect(currentRoute.scope).toBe("current");
    expect(currentRoute.recoveryPointId).toBe(recoveryPoint.id);
    await user.click(screen.getByRole("button", { name: /^(Search|搜索)$/ }));
    expect(currentRoute.view).toBe("search");
    expect(currentRoute.scope).toBe("all_retained");
    expect(currentRoute.recoveryPointId).toBeUndefined();
    expect(currentRoute.parentEntryId).toBeUndefined();
    expect(
      screen.queryByRole("button", {
        name: /Open file or directory retained-browse-file.yaml|打开文件或目录 retained-browse-file.yaml/,
      }),
    ).not.toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: /Search scope|搜索范围/ }), "current");
    await user.click(screen.getByRole("button", { name: /^(Search|搜索)$/ }));
    expect(currentRoute).toMatchObject({
      view: "search",
      scope: "current",
      nodeId: 3,
      backupSetId,
      repositoryId: repository.id,
      taskId: 7,
      recoveryPointId: recoveryPoint.id,
    });

    await user.click(screen.getByRole("button", { name: /Clear query|清空条件/ }));

    expect(currentRoute).toMatchObject({
      view: "browse",
      scope: "current",
      nodeId: 3,
      backupSetId,
      repositoryId: repository.id,
      taskId: 7,
      recoveryPointId: recoveryPoint.id,
      parentEntryId: directoryId,
      types: ["file"],
      tagId,
      favoriteOnly: true,
      sort: "size",
      direction: "desc",
      layout: "grid",
    });
    expect(screen.getByRole("button", { name: "retained-browse-directory" })).toHaveAttribute("aria-current", "page");
    expect(
      screen.getByRole("button", {
        name: /Open file or directory retained-browse-file.yaml|打开文件或目录 retained-browse-file.yaml/,
      }),
    ).toBeInTheDocument();
  });

  it("falls back to valid browse defaults after clearing a cold-loaded all-retained search", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const backupSetId = "1".repeat(32);
    const tagId = "2".repeat(32);
    const searchRoute: BackupAssetsRouteState = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search",
      scope: "all_retained",
      nodeId: 3,
      backupSetId,
      repositoryId: repository.id,
      taskId: 7,
      types: ["file"],
      tagId,
      favoriteOnly: true,
      sort: "relevance",
      direction: "desc",
      layout: "grid",
    };
    let currentRoute = searchRoute;

    function StatefulWorkspace() {
      const [route, setRoute] = useState(searchRoute);
      const [searchDraft, setSearchDraft] = useState("term");
      const [submittedSearchQuery, setSubmittedSearchQuery] = useState<string | null>("term");

      const applyPatch = (patch: Partial<BackupAssetsRouteState>) => {
        const result = updateBackupAssetsRoute(route, patch);
        if (result.status !== "valid") return;
        currentRoute = result.state;
        setRoute(result.state);
      };

      const state = createInitialBackupAssetsState(route);
      state.searchDraft = searchDraft;
      state.submittedSearchQuery = submittedSearchQuery;
      if (route.view === "browse") {
        state.result = {
          status: "ready",
          requestKey: "browse:cold-fallback",
          generation: 2,
          rows: [],
          nextCursor: null,
          coverage: "complete",
          authoritativeEmpty: true,
          directory: null,
        };
      } else {
        state.result = {
          status: "ready",
          requestKey: "search:all-retained",
          generation: 1,
          rows: [],
          nextCursor: null,
          coverage: "complete",
          authoritativeEmpty: true,
          directory: null,
        };
      }

      return (
        <BackupAssetsWorkspace
          controller={controller({
            state,
            selectedRecoveryPoint: recoveryPoint,
            actions: {
              ...controller().actions,
              setSearchDraft,
              executeSearch: (query?: string) => {
                const normalized = (query ?? searchDraft).trim();
                setSearchDraft(normalized);
                setSubmittedSearchQuery(normalized);
              },
              clearSearch: () => {
                setSearchDraft("");
                setSubmittedSearchQuery(null);
              },
            },
          })}
          onRoutePatch={applyPatch}
          onReturnOverview={vi.fn()}
        />
      );
    }

    render(<StatefulWorkspace />);

    expect(currentRoute.view).toBe("search");
    expect(currentRoute.scope).toBe("all_retained");
    await user.click(screen.getByRole("button", { name: /Clear query|清空条件/ }));

    expect(currentRoute).toMatchObject({
      view: "browse",
      scope: "current",
      nodeId: 3,
      backupSetId,
      repositoryId: repository.id,
      taskId: 7,
      types: [],
      favoriteOnly: false,
      sort: "name",
      direction: "asc",
    });
    expect(currentRoute.tagId).toBeUndefined();
    expect(currentRoute.recoveryPointId).toBeUndefined();
    expect(currentRoute.parentEntryId).toBeUndefined();
    expect(currentRoute.entryId).toBeUndefined();
  });


  it("opens an all-retained search hit onto browse at the exact recovery point", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const hitPointId = "f".repeat(32);
    const fileHit = buildAssetRows(2)[1];
    const directoryHit = {
      ...buildAssetRows(1)[0],
      source: "search" as const,
      ref: { ...buildAssetRows(1)[0].ref, recoveryPointId: hitPointId },
      asset: {
        ...buildAssetRows(1)[0].asset,
        ref: { ...buildAssetRows(1)[0].ref, recoveryPointId: hitPointId },
        entryType: "directory" as const,
        name: "retained-directory",
      },
    };
    const searchFile = {
      ...fileHit,
      source: "search" as const,
      ref: { ...fileHit.ref, recoveryPointId: hitPointId },
      asset: {
        ...fileHit.asset,
        ref: { ...fileHit.ref, recoveryPointId: hitPointId },
        name: "retained-file.yaml",
        parentRef: { recoveryPointId: hitPointId, entryId: directoryHit.ref.entryId },
      },
    };
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      scope: "all_retained" as const,
      sort: "relevance" as const,
      direction: "desc" as const,
      nodeId: 3,
      backupSetId: "1".repeat(32),
      repositoryId: repository.id,
      taskId: 7,
    };
    const state = createInitialBackupAssetsState(route);
    state.result = {
      status: "ready",
      requestKey: "search:all-retained",
      generation: 1,
      rows: [directoryHit, searchFile],
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          selectedRecoveryPoint: recoveryPoint,
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />
    );

    await user.click(screen.getByRole("button", { name: /Open file or directory retained-file.yaml|打开文件或目录 retained-file.yaml/ }));
    expect(onRoutePatch).toHaveBeenCalledWith({
      view: "browse",
      scope: "current",
      nodeId: undefined,
      backupSetId: undefined,
      repositoryId: undefined,
      taskId: undefined,
      recoveryPointId: hitPointId,
      parentEntryId: directoryHit.ref.entryId,
      entryId: searchFile.ref.entryId,
    });

    onRoutePatch.mockClear();
    await user.click(screen.getByRole("button", { name: /Open file or directory retained-directory|打开文件或目录 retained-directory/ }));
    expect(onRoutePatch).toHaveBeenCalledWith({
      view: "browse",
      scope: "current",
      nodeId: undefined,
      backupSetId: undefined,
      repositoryId: undefined,
      taskId: undefined,
      recoveryPointId: hitPointId,
      parentEntryId: directoryHit.ref.entryId,
      entryId: undefined,
    });
  });

  it.each(["file", "directory"] as const)("opens the matched versions of a grouped %s hit at its exact point and parent", async (entryType) => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const hitPointId = "f".repeat(32);
    const [base] = buildAssetRows(1);
    const ref = { ...base.ref, recoveryPointId: hitPointId };
    const parentRef = { recoveryPointId: hitPointId, entryId: "9".repeat(64) };
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"), view: "search", scope: "all_retained", sort: "relevance", direction: "desc",
    });
    state.result = {
      status: "ready",
      requestKey: "search:grouped",
      generation: 1,
      rows: [{ ...base, source: "search", ref, retainedVersionCount: 3, asset: { ...base.asset, ref, parentRef, entryType } }],
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };
    render(<BackupAssetsWorkspace controller={controller({ state })} onRoutePatch={onRoutePatch} onReturnOverview={vi.fn()} />);

    await user.click(await screen.findByRole("button", { name: /命中 3 个版本|In 3 versions/ }));
    expect(onRoutePatch).toHaveBeenCalledExactlyOnceWith({
      view: "browse",
      scope: "current",
      nodeId: undefined,
      backupSetId: undefined,
      repositoryId: undefined,
      taskId: undefined,
      recoveryPointId: hitPointId,
      parentEntryId: parentRef.entryId,
      entryId: ref.entryId,
      inspectorTab: "versions",
    });
  });

  it("says why the selected file could not be loaded and lets the user close it", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const row = buildAssetRows(1)[0];
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"), repositoryId: repository.id, recoveryPointId: recoveryPoint.id, entryId: row.ref.entryId,
    });
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          selectedRecoveryPoint: recoveryPoint,
          selectedEntry: {
            status: "error",
            value: null,
            error: mapBackupAssetsError(new ApiError(503, "private storage details"), "entry"),
          },
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />,
    );

    const pane = screen.getByRole("complementary", { name: /File inspector|文件检查器/ });
    expect(within(pane).getByRole("alert")).not.toBeEmptyDOMElement();
    expect(pane).not.toHaveTextContent("private storage details");
    await user.click(within(pane).getByRole("button", { name: /Close file inspector|关闭文件检查器/ }));
    expect(onRoutePatch).toHaveBeenCalledWith({ entryId: undefined });
  });

  it("prepares an original download from the metadata view without loading a preview", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const row = buildAssetRows(2)[1];
    const actions = controller().actions;
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"), repositoryId: repository.id, recoveryPointId: recoveryPoint.id,
      entryId: row.ref.entryId, inspectorTab: "metadata",
    });
    const workspace = (role: AuthRole) => (
      <BackupAssetsWorkspace
        controller={controller({
          state, actions, selectedRecoveryPoint: recoveryPoint, selectedEntry: { status: "ready", value: row.asset },
        })}
        processingRuntime={{ token: "token", role, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );
    const { rerender } = render(workspace("admin"));

    const panel = screen.getByRole("tabpanel", { name: /Metadata|元数据/ });
    await user.click(within(panel).getByRole("button", { name: /Prepare download|准备下载/ }));
    expect(actions.prepareDownload).toHaveBeenCalledExactlyOnceWith(row.asset);
    expect(actions.loadExactPreview).not.toHaveBeenCalled();

    rerender(workspace("operator"));
    expect(screen.queryByRole("button", { name: /Prepare download|准备下载/ })).not.toBeInTheDocument();
  });

  it("opens a saved-search hit from another source by clearing unverified hierarchy", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const hitPointId = "f".repeat(32);
    const fileHit = buildAssetRows(2)[1];
    const searchFile = {
      ...fileHit,
      source: "search" as const,
      ref: { ...fileHit.ref, recoveryPointId: hitPointId },
      asset: {
        ...fileHit.asset,
        ref: { ...fileHit.ref, recoveryPointId: hitPointId },
        name: "saved-search-file.yaml",
        parentRef: { recoveryPointId: hitPointId, entryId: "9".repeat(64) },
      },
    };
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      scope: "current" as const,
      savedSearchId: "e".repeat(32),
      sort: "relevance" as const,
      direction: "desc" as const,
      nodeId: 3,
      backupSetId: "1".repeat(32),
      repositoryId: repository.id,
      taskId: 7,
      recoveryPointId: recoveryPoint.id,
    };
    const state = createInitialBackupAssetsState(route);
    state.result = {
      status: "ready",
      requestKey: "search:saved",
      generation: 1,
      rows: [searchFile],
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          selectedRecoveryPoint: recoveryPoint,
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />
    );

    await user.click(screen.getByRole("button", { name: /Open file or directory saved-search-file.yaml|打开文件或目录 saved-search-file.yaml/ }));
    expect(onRoutePatch).toHaveBeenCalledWith({
      view: "browse",
      scope: "current",
      nodeId: undefined,
      backupSetId: undefined,
      repositoryId: undefined,
      taskId: undefined,
      recoveryPointId: hitPointId,
      parentEntryId: "9".repeat(64),
      entryId: searchFile.ref.entryId,
    });
  });


  it("opens an overlay portal, loads its collection, and restores trigger focus", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const loadOverlaySection = vi.fn();
    render(
      <BackupAssetsWorkspace
        controller={controller({
          actions: {
            ...controller().actions,
            loadOverlaySection,
          },
        })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    const trigger = screen.getByRole("button", { name: /Favorites.*0|收藏.*0/ });
    await user.click(trigger);
    expect(loadOverlaySection).toHaveBeenCalledWith("favorites");
    expect(screen.getByRole("dialog", { name: /Favorites|收藏/ })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(trigger).toHaveFocus();
  });

  it("opens a composite overlay ref without retaining a conflicting repository context", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const ref = buildAssetRows(1)[0].ref;
    render(
      <BackupAssetsWorkspace
        controller={controller({
          overlays: {
            ...controller().overlays,
            favorites: {
              status: "ready",
              items: [
                {
                  id: "f".repeat(32),
                  ref,
                  label: "synthetic cross-context asset",
                  state: "active",
                  tombstoneReason: null,
                  version: 1,
                  createdAt: "2026-07-19T00:00:00Z",
                  updatedAt: "2026-07-19T00:00:00Z",
                },
              ],
              nextCursor: null,
            },
          },
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />
    );

    await user.click(screen.getByRole("button", { name: /Favorites.*1|收藏.*1/ }));
    await user.click(screen.getByRole("button", { name: /Open file or directory|打开文件或目录/ }));

    expect(onRoutePatch).toHaveBeenCalledWith({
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
  });

  it("locks saved-search editing while Clear remains available", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const clearSearch = vi.fn();
    const savedSearchId = "e".repeat(32);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      savedSearchId,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const state = createInitialBackupAssetsState(route);
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          actions: {
            ...controller().actions,
            clearSearch,
          },
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />,
    );

    expect(screen.getByRole("searchbox", { name: /Search files|搜索文件/ })).toBeDisabled();
    expect(screen.queryByRole("combobox", { name: /Search scope|搜索范围/ })).not.toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /Sort|排序/ })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: /Clear query|清空条件/ }));
    expect(clearSearch).toHaveBeenCalledTimes(1);
    expect(onRoutePatch).toHaveBeenCalledWith(expect.objectContaining({
      view: "browse",
      scope: "current",
    }));
  });

  it("hides temporary scope while running a saved exact-point search pre-version and restores all-retained search after clearing", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const rows = buildAssetRows(3);
    const savedHitAsset = { ...rows[1].asset, name: "exact-point-hit.yaml" };
    const allRetainedHitAsset = { ...rows[2].asset, name: "all-retained-hit.yaml" };
    const savedSearch: SavedAssetSearch = {
      id: "e".repeat(32),
      query: {
        schemaVersion: 1,
        root: { op: "term", field: "name", text: "exact-point-hit" },
        scope: {
          mode: "exact_points",
          repositoryIds: [],
          taskIds: [],
          recoveryPointIds: [recoveryPoint.id],
        },
        sort: "relevance",
        limit: 200,
        cursor: null,
      },
      version: 1,
      state: "active",
      stateReason: null,
      brokenAt: null,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };

    const repositoriesSpy = vi.spyOn(apiClient, "listBackupRepositories").mockResolvedValue({
      items: [{ status: "available", value: repository }],
      nextCursor: null,
    });
    const savedSearchesSpy = vi.spyOn(apiClient, "listSavedSearches").mockResolvedValue({
      status: "available",
      value: { items: [savedSearch], nextCursor: null },
    });
    const searchSpy = vi.spyOn(apiClient, "search")
      .mockResolvedValueOnce({
        status: "available",
        value: {
          queryGeneration: "f".repeat(64),
          indexes: [],
          items: [
            {
              ref: savedHitAsset.ref,
              asset: savedHitAsset,
              hitFields: ["name"],
              score: 1,
              snippet: null,
            },
          ],
          nextCursor: null,
          total: 1,
          totalRelation: "exact",
          authoritativeEmpty: false,
          coverage: { status: "complete" },
          suggestions: [],
          capabilities: { metadata: true, content: false },
          permissions: { list: true, secretReveal: false },
        },
      })
      .mockResolvedValueOnce({
        status: "available",
        value: {
          queryGeneration: "0".repeat(64),
          indexes: [],
          items: [
            {
              ref: allRetainedHitAsset.ref,
              asset: allRetainedHitAsset,
              hitFields: ["name"],
              score: 1,
              snippet: null,
            },
          ],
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

    let currentRoute = defaultBackupAssetsRouteState("data");
    function RealStateWorkspace() {
      const [route, setRoute] = useState(currentRoute);
      const applyPatch = (patch: Partial<BackupAssetsRouteState>) => {
        const result = updateBackupAssetsRoute(route, patch);
        if (result.status !== "valid") return;
        currentRoute = result.state;
        setRoute(result.state);
      };
      const liveController = useBackupAssetsState({
        token: "token",
        role: "admin",
        route,
      });
      return (
        <BackupAssetsWorkspace
          controller={liveController}
          processingRuntime={{ token: "token", role: "admin", userId: 1, ensureStepUpProof: vi.fn() }}
          onRoutePatch={applyPatch}
          onReturnOverview={vi.fn()}
        />
      );
    }

    try {
      render(<RealStateWorkspace />);

      const initialScope = screen.getByRole("combobox", { name: /Search scope|搜索范围/ });
      expect(initialScope).toHaveValue("all_retained");
      expect(screen.getByRole("option", { name: /Current version|当前恢复点/ })).toBeDisabled();

      await user.click(screen.getByRole("button", { name: /Saved searches.*0|保存搜索.*0/ }));
      await user.click(await screen.findByRole("button", { name: /Run saved search|执行保存搜索/ }));

      await waitFor(() =>
        expect(searchSpy).toHaveBeenCalledWith(
          "token",
          expect.objectContaining({
            savedSearchId: savedSearch.id,
            limit: 200,
          }),
        ),
      );
      expect(searchSpy.mock.calls[0]?.[1]).not.toHaveProperty("query");
      expect(
        await screen.findByRole("button", {
          name: /Open file or directory exact-point-hit\.yaml|打开文件或目录 exact-point-hit\.yaml/,
        }),
      ).toBeInTheDocument();
      expect(screen.queryByRole("combobox", { name: /Search scope|搜索范围/ })).not.toBeInTheDocument();
      expect(screen.getByRole("searchbox", { name: /Search files|搜索文件/ })).toBeDisabled();
      expect(screen.getByRole("button", { name: /^(Search|搜索)$/ })).toBeDisabled();
      expect(screen.getByRole("combobox", { name: /Sort|排序/ })).toBeDisabled();

      await user.click(screen.getByRole("button", { name: /Clear query|清空条件/ }));

      await waitFor(() => {
        expect(currentRoute.view).toBe("browse");
        expect(currentRoute.savedSearchId).toBeUndefined();
      });
      expect(
        screen.queryByRole("button", {
          name: /Open file or directory exact-point-hit\.yaml|打开文件或目录 exact-point-hit\.yaml/,
        }),
      ).not.toBeInTheDocument();
      const restoredScope = screen.getByRole("combobox", { name: /Search scope|搜索范围/ });
      expect(restoredScope).toBeEnabled();
      expect(restoredScope).toHaveValue("all_retained");
      expect(screen.getByRole("option", { name: /Current version|当前恢复点/ })).toBeDisabled();

      await user.type(
        screen.getByRole("searchbox", { name: /Search files|搜索文件/ }),
        "all-retained-hit.yaml",
      );
      await user.click(screen.getByRole("button", { name: /^(Search|搜索)$/ }));

      await waitFor(() =>
        expect(searchSpy).toHaveBeenNthCalledWith(
          2,
          "token",
          expect.objectContaining({
            query: expect.objectContaining({
              root: {
                op: "or",
                children: [
                  { op: "term", field: "name", text: "all-retained-hit.yaml" },
                  { op: "term", field: "path", text: "all-retained-hit.yaml" },
                ],
              },
              scope: {
                mode: "all_retained",
                repositoryIds: [],
                taskIds: [],
                recoveryPointIds: [],
              },
            }),
          }),
        ),
      );
      expect(
        await screen.findByRole("button", {
          name: /Open file or directory all-retained-hit\.yaml|打开文件或目录 all-retained-hit\.yaml/,
        }),
      ).toBeInTheDocument();
      expect(screen.getByRole("combobox", { name: /Search scope|搜索范围/ })).toHaveValue("all_retained");
    } finally {
      repositoriesSpy.mockRestore();
      savedSearchesSpy.mockRestore();
      searchSpy.mockRestore();
    }
  });

  it("refreshes the same active saved search instead of re-patching the route", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const refreshResults = vi.fn();
    const savedSearch: SavedAssetSearch = {
      id: "e".repeat(32),
      query: {
        schemaVersion: 1,
        root: { op: "term", field: "name", text: "synthetic" },
        scope: { mode: "all_retained", repositoryIds: [], taskIds: [], recoveryPointIds: [] },
        sort: "relevance",
        limit: 100,
        cursor: null,
      },
      version: 1,
      state: "active",
      stateReason: null,
      brokenAt: null,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      savedSearchId: savedSearch.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const state = createInitialBackupAssetsState(route);
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          overlays: {
            ...controller().overlays,
            savedSearches: { status: "ready", items: [savedSearch], nextCursor: null },
          },
          actions: {
            ...controller().actions,
            refreshResults,
          },
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: /Saved searches.*1|保存搜索.*1/ }));
    await user.click(screen.getByRole("button", { name: /Run saved search|执行保存搜索/ }));
    expect(refreshResults).toHaveBeenCalledTimes(1);
    expect(onRoutePatch).not.toHaveBeenCalled();
  });

  it("exits the active saved search immediately when it is deleted", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const onRoutePatch = vi.fn();
    const deleteSavedSearch = vi.fn();
    const savedSearch: SavedAssetSearch = {
      id: "e".repeat(32),
      query: {
        schemaVersion: 1,
        root: { op: "term", field: "name", text: "synthetic" },
        scope: { mode: "all_retained", repositoryIds: [], taskIds: [], recoveryPointIds: [] },
        sort: "relevance",
        limit: 100,
        cursor: null,
      },
      version: 1,
      state: "active",
      stateReason: null,
      brokenAt: null,
      createdAt: "2026-07-19T00:00:00Z",
      updatedAt: "2026-07-19T00:00:00Z",
    };
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      view: "search" as const,
      savedSearchId: savedSearch.id,
      sort: "relevance" as const,
      direction: "desc" as const,
    };
    const state = createInitialBackupAssetsState(route);
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          overlays: {
            ...controller().overlays,
            savedSearches: { status: "ready", items: [savedSearch], nextCursor: null },
          },
          actions: {
            ...controller().actions,
            deleteSavedSearch,
          },
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: /Saved searches.*1|保存搜索.*1/ }));
    await user.click(screen.getByRole("button", { name: /Delete saved search|删除保存搜索/ }));
    expect(deleteSavedSearch).toHaveBeenCalledWith(savedSearch);
    expect(onRoutePatch).toHaveBeenCalledWith(expect.objectContaining({
      view: "browse",
      scope: "current",
    }));
  });
  it("renders the exact selected entry in the desktop inspector and emits reversible route patches", async () => {
    setViewport(1440);
    const user = userEvent.setup();
    const rows = buildAssetRows(2);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: rows[0].ref.entryId,
    };
    const state = createInitialBackupAssetsState(route);
    state.result = {
      status: "ready",
      requestKey: "synthetic-results",
      generation: 1,
      rows,
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };
    const onRoutePatch = vi.fn();

    render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          recoveryPoints: {
            status: "ready",
            items: [{ status: "available", value: recoveryPoint }],
            nextCursor: null,
          },
          selectedRecoveryPoint: recoveryPoint,
          selectedEntry: { status: "ready", value: rows[0].asset },
        })}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />
    );

    expect(screen.getByRole("complementary", { name: /File inspector|文件检查器/ })).toHaveTextContent(
      rows[0].asset.name
    );
    await user.click(screen.getByRole("tab", { name: /Metadata|元数据/ }));
    expect(onRoutePatch).toHaveBeenCalledWith({ inspectorTab: "metadata" });
    await user.click(screen.getByRole("button", { name: /Next file|下一个文件/ }));
    expect(onRoutePatch).toHaveBeenCalledWith({
      recoveryPointId: rows[1].ref.recoveryPointId,
      entryId: rows[1].ref.entryId,
    });
    await user.click(screen.getByRole("button", { name: /Close file inspector|关闭文件检查器/ }));
    expect(onRoutePatch).toHaveBeenCalledWith({ entryId: undefined });
  });

  it("opens another version at its own parent, resolving its source afresh", async () => {
    setViewport(1440);
    const row = buildAssetRows(1)[0];
    const targetRef = { recoveryPointId: "c".repeat(32), entryId: "d".repeat(64) };
    const parentRef = { recoveryPointId: targetRef.recoveryPointId, entryId: "e".repeat(64) };
    const target = { ...row.asset, ref: targetRef, parentRef };
    const versions = vi.spyOn(apiClient, "listAssetVersions").mockResolvedValue({ status: "available", value: { items: [
      { ref: targetRef, capturedAt: recoveryPoint.capturedAt, size: 1, entryType: "file" },
    ] } });
    const lookup = vi.spyOn(apiClient, "getBackupAsset").mockResolvedValue({ status: "available", value: target });
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"), nodeId: 7, backupSetId: "a".repeat(32),
      repositoryId: repository.id, recoveryPointId: recoveryPoint.id, entryId: row.ref.entryId, inspectorTab: "versions",
    });
    const onRoutePatch = vi.fn();
    render(<BackupAssetsWorkspace controller={controller({ state, selectedRecoveryPoint: recoveryPoint,
      selectedEntry: { status: "ready", value: row.asset } })}
      processingRuntime={{ token: "token", role: "admin", ensureStepUpProof: vi.fn() }}
      onRoutePatch={onRoutePatch} onReturnOverview={vi.fn()} />);
    await userEvent.click(await screen.findByRole("button", { name: new RegExp(targetRef.recoveryPointId) }));
    await waitFor(() => expect(onRoutePatch).toHaveBeenCalledWith(expect.objectContaining({
      view: "browse", scope: "current", nodeId: undefined, backupSetId: undefined,
      repositoryId: undefined, taskId: undefined, recoveryPointId: targetRef.recoveryPointId,
      parentEntryId: parentRef.entryId, entryId: targetRef.entryId, inspectorTab: "versions",
    })));
    versions.mockRestore();
    lookup.mockRestore();
  });

  it("loads favorite membership for a manageable exact asset and waits for a complete list", async () => {
    setViewport(1440);
    const row = buildAssetRows(1)[0];
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: row.ref.entryId,
    };
    const state = createInitialBackupAssetsState(route);
    const loadOverlaySection = vi.fn();
    const actions = { ...controller().actions, loadOverlaySection };
    const buildController = (
      favorites: BackupAssetsController["overlays"]["favorites"]
    ): BackupAssetsController =>
      controller({
        state,
        selectedRecoveryPoint: recoveryPoint,
        selectedEntry: { status: "ready", value: row.asset },
        overlays: {
          ...controller().overlays,
          favorites,
        },
        actions,
      });
    const { rerender } = render(
      <BackupAssetsWorkspace
        controller={buildController({ status: "idle", items: [], nextCursor: null })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    await waitFor(() => expect(loadOverlaySection).toHaveBeenCalledWith("favorites"));
    expect(screen.queryByRole("button", { name: /Add favorite|添加收藏/ })).not.toBeInTheDocument();

    rerender(
      <BackupAssetsWorkspace
        controller={buildController({ status: "ready", items: [], nextCursor: "more-favorites" })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );
    expect(screen.queryByRole("button", { name: /Add favorite|添加收藏/ })).not.toBeInTheDocument();

    rerender(
      <BackupAssetsWorkspace
        controller={buildController({ status: "ready", items: [], nextCursor: null })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );
    expect(screen.getByRole("button", { name: /Add favorite|添加收藏/ })).toBeInTheDocument();
  });

  it("switches mobile results to a full-height inspector without compressing columns", () => {
    setViewport(390);
    const row = buildAssetRows(1)[0];
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: row.ref.entryId,
    };
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState(route),
          selectedRecoveryPoint: recoveryPoint,
          selectedEntry: { status: "ready", value: row.asset },
        })}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    expect(screen.getByTestId("backup-assets-mobile-inspector")).toHaveTextContent(row.asset.name);
    expect(screen.queryByRole("region", { name: /File results|文件结果/ })).not.toBeInTheDocument();
  });

  it.each(["admin", "operator"] as const)(
    "allows %s ordinary automatic preview from a list-only Catalog without exposing exact controls",
    (role) => {
      const { loadExactPreview } = renderPreviewEligibility({
        token: `${role}-token`,
        role,
      });

      expect(screen.getByText(/Preview has not been loaded|尚未加载预览/)).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /Load preview|加载预览/ })).not.toBeInTheDocument();
      expect(loadExactPreview).not.toHaveBeenCalled();
    }
  );

  it.each([
    ["operator", "operator", "token", {}],
    ["viewer", "viewer", "token", {}],
    ["unknown role", null, "token", {}],
    ["no login", "admin", null, {}],
    ["no list", "admin", "token", { list: false }],
    ["offline", "admin", "token", { contentAvailable: false }],
    ["no download capability", "admin", "token", { download: false }],
    ["no sequential reader", "admin", "token", { openSequential: false }],
  ] as const)("does not offer an original download for %s", (_, role, token, options) => {
    renderPreviewEligibility({ role, token, recoveryPoint: productionListOnlyRecoveryPoint(options) });
    expect(screen.queryByRole("button", { name: /Prepare download|准备下载/ })).not.toBeInTheDocument();
  });

  it("fails closed when safe automatic preview lacks sequential-read capability", () => {
    const { loadExactPreview } = renderPreviewEligibility({
      token: "operator-token",
      role: "operator",
      recoveryPoint: productionListOnlyRecoveryPoint({
        openSequential: false,
        openRange: true,
      }),
      asset: { mimeType: "image/png" },
    });

    expect(screen.getByText(/Content actions are unavailable|内容操作不可用/)).toBeInTheDocument();
    expect(loadExactPreview).not.toHaveBeenCalled();
  });

  it("keeps Retry on the authorized file when preview source is retryable without exposing ticket bytes", async () => {
    const user = userEvent.setup();
    const row = buildAssetRows(1)[0];
    const retryPreview = vi.fn();
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: row.asset.ref.entryId,
    };
    const state = createInitialBackupAssetsState(route);
    state.result = {
      status: "ready",
      requestKey: "retry-preview",
      generation: 1,
      rows: [row],
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          selectedRecoveryPoint: recoveryPoint,
          selectedEntry: { status: "ready", value: row.asset },
          content: {
            status: "error",
            value: null,
            error: {
              code: "temporarily_unavailable",
              translationKey: "backupAssets.errors.temporarilyUnavailable",
              retryable: true,
              action: "retry",
            },
          },
          canRetryPreview: true,
          actions: { ...controller().actions, retryPreview },
        })}
        processingRuntime={{ token: "operator-token", role: "operator", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    expect(screen.getByRole("alert")).toBeInTheDocument();
    expect(screen.queryByTitle(/Preview|预览/)).not.toBeInTheDocument();
    const retry = screen.getByRole("button", { name: /Retry preview|重试预览/ });
    await user.click(retry);
    expect(retryPreview).toHaveBeenCalledTimes(1);
  });

  it.each([
    {
      name: "missing token",
      token: null,
      role: "admin" as const,
      point: productionListOnlyRecoveryPoint(),
      asset: {},
    },
    {
      name: "Viewer role",
      token: "viewer-token",
      role: "viewer" as const,
      point: productionListOnlyRecoveryPoint(),
      asset: {},
    },
    {
      name: "unknown or missing role normalized to null",
      token: "unknown-role-token",
      role: null,
      point: productionListOnlyRecoveryPoint(),
      asset: {},
    },
    {
      name: "Catalog list permission denied",
      token: "admin-token",
      role: "admin" as const,
      point: productionListOnlyRecoveryPoint({ list: false }),
      asset: {},
    },
    {
      name: "content unavailable",
      token: "admin-token",
      role: "admin" as const,
      point: productionListOnlyRecoveryPoint({ contentAvailable: false }),
      asset: {},
    },
    {
      name: "sequential capability unavailable for metadata hex",
      token: "admin-token",
      role: "admin" as const,
      point: productionListOnlyRecoveryPoint({ openSequential: false, openRange: true }),
      asset: {},
    },
    {
      name: "selected recovery point missing",
      token: "admin-token",
      role: "admin" as const,
      point: null,
      asset: {},
    },
  ])("hides native preview and does not request a ticket when $name", ({ token, role, point, asset }) => {
    const { loadExactPreview } = renderPreviewEligibility({
      token,
      role,
      recoveryPoint: point,
      asset,
    });

    expect(screen.queryByRole("button", { name: /Load preview|加载预览/ })).not.toBeInTheDocument();
    expect(loadExactPreview).not.toHaveBeenCalled();
  });

  it.each([
    { layout: "list" as const, containerRole: "list" },
    { layout: "grid" as const, containerRole: "grid" },
  ])("restores the exact $layout result focus and virtual scroll after closing the mobile inspector", async ({
    layout,
    containerRole,
  }) => {
    setViewport(390);
    const user = userEvent.setup();
    const rows = buildAssetRows(24);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      layout,
    };
    const resultState = createInitialBackupAssetsState(route);
    resultState.result = {
      status: "ready",
      requestKey: "synthetic-mobile-results",
      generation: 1,
      rows,
      nextCursor: null,
      coverage: "complete",
      authoritativeEmpty: false,
      directory: null,
    };
    const onRoutePatch = vi.fn();
    const renderWorkspace = (selected: boolean) => {
      const state = {
        ...resultState,
        route: selected ? { ...route, entryId: rows[2].ref.entryId } : route,
      };
      return (
        <BackupAssetsWorkspace
          controller={controller({
            state,
            selectedRecoveryPoint: recoveryPoint,
            selectedEntry: selected ? { status: "ready", value: rows[2].asset } : { status: "idle", value: null },
          })}
          onRoutePatch={onRoutePatch}
          onReturnOverview={vi.fn()}
        />
      );
    };
    const { rerender } = render(renderWorkspace(false));
    const resultContainer = await screen.findByRole(containerRole);
    resultContainer.scrollTop = 88;
    const target = screen.getByRole("button", { name: new RegExp(rows[2].asset.name) });

    await user.click(target);
    expect(onRoutePatch).toHaveBeenCalledWith({ entryId: rows[2].ref.entryId });

    rerender(renderWorkspace(true));
    await waitFor(() => expect(screen.getByRole("heading", { name: rows[2].asset.name })).toHaveFocus());
    await user.click(screen.getByRole("button", { name: /Close file inspector|关闭文件检查器/ }));
    rerender(renderWorkspace(false));

    const restoredResultContainer = await screen.findByRole(containerRole);
    await waitFor(() => expect(restoredResultContainer.scrollTop).toBe(88));
    const restoredTarget = screen.getByRole("button", { name: new RegExp(rows[2].asset.name) });
    await waitFor(() => expect(restoredTarget).toHaveFocus());
  });

  it("falls back to the mobile results container when the originating result was deleted", async () => {
    setViewport(390);
    const user = userEvent.setup();
    const rows = buildAssetRows(24);
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      layout: "list" as const,
    };
    const onRoutePatch = vi.fn();
    const renderWorkspace = (selected: boolean, resultRows: typeof rows) => {
      const state = createInitialBackupAssetsState(
        selected ? { ...route, entryId: rows[2].ref.entryId } : route,
      );
      state.result = {
        status: "ready",
        requestKey: "deleted-mobile-origin",
        generation: 1,
        rows: resultRows,
        nextCursor: null,
        coverage: "complete",
        authoritativeEmpty: false,
        directory: null,
      };
      return (
        <BackupAssetsWorkspace
          controller={controller({
            state,
            selectedRecoveryPoint: recoveryPoint,
            selectedEntry: selected ? { status: "ready", value: rows[2].asset } : { status: "idle", value: null },
          })}
          onRoutePatch={onRoutePatch}
          onReturnOverview={vi.fn()}
        />
      );
    };

    const rendered = render(renderWorkspace(false, rows));
    const results = await screen.findByRole("list");
    results.scrollTop = 88;
    await user.click(screen.getByRole("button", { name: new RegExp(rows[2].asset.name) }));
    rendered.rerender(renderWorkspace(true, rows));
    await waitFor(() => expect(screen.getByRole("heading", { name: rows[2].asset.name })).toHaveFocus());
    await user.click(screen.getByRole("button", { name: /Close file inspector|关闭文件检查器/ }));

    const remainingRows = rows.filter((row) => row.ref.entryId !== rows[2].ref.entryId);
    rendered.rerender(renderWorkspace(false, remainingRows));
    const restoredResults = await screen.findByRole("list");
    await waitFor(() => expect(restoredResults.scrollTop).toBe(88));
    await waitFor(() => expect(restoredResults).toHaveFocus());
    expect(screen.queryByRole("button", { name: new RegExp(rows[2].asset.name) })).not.toBeInTheDocument();
  });

  it("keeps the original attachment action off directories", () => {
    renderPreviewEligibility({ token: "admin-token", role: "admin", asset: { entryType: "directory" } });
    expect(screen.queryByRole("button", { name: /Prepare download|准备下载/ })).not.toBeInTheDocument();
  });

  it.each(["restic", "rclone"] as const)("offers the selected %s file through a list-only Catalog and detaches the preview", async (providerKind) => {
    setViewport(1440);
    const user = userEvent.setup();
    const row = buildAssetRows(2)[1];
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: row.ref.entryId,
    };
    const loadExactPreview = vi.fn();
    const prepareDownload = vi.fn();
    const detachContent = vi.fn();
    const { unmount } = render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState(route),
          repositories: { status: "ready", items: [{ status: "available", value: { ...repository, providerKind } }], nextCursor: null },
          selectedRecoveryPoint: productionListOnlyRecoveryPoint(),
          selectedEntry: { status: "ready", value: row.asset },
          actions: {
            ...controller().actions,
            loadExactPreview,
            prepareDownload,
            detachContent,
          },
        })}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />
    );

    expect(screen.queryByRole("button", { name: /Load preview|加载预览/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /Prepare download|准备下载/ }));
    expect(loadExactPreview).not.toHaveBeenCalled();
    expect(prepareDownload).toHaveBeenCalledWith(row.asset);
    unmount();
    await waitFor(() => expect(detachContent).toHaveBeenCalledTimes(1));
  });

  it("passes live browser connectivity to the archive fallback panel", async () => {
    setViewport(1440);
    archivePanelRenderMock.mockClear();
    Object.defineProperty(navigator, "onLine", { configurable: true, value: false });
    const user = userEvent.setup();
    const row = buildAssetRows(1)[0];
    const route = {
      ...defaultBackupAssetsRouteState("data"),
      repositoryId: repository.id,
      recoveryPointId: recoveryPoint.id,
      entryId: row.ref.entryId,
    };
    render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState(route),
          selectedRecoveryPoint: recoveryPoint,
          selectedEntry: { status: "ready", value: row.asset },
        })}
        processingRuntime={{ token: "admin-token", role: "admin", ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: /处理状态|Processing status/ }));
    await user.click(await screen.findByRole("button", { name: "Open archive browser" }));
    await screen.findByTestId("synthetic-archive-panel");
    expect(archivePanelRenderMock.mock.calls.at(-1)?.[0]).toMatchObject({ online: false });

    Object.defineProperty(navigator, "onLine", { configurable: true, value: true });
    await act(async () => {
      window.dispatchEvent(new Event("online"));
      await Promise.resolve();
    });
    await waitFor(() => expect(archivePanelRenderMock.mock.calls.at(-1)?.[0]).toMatchObject({ online: true }));
  });
});

describe("BackupAssetsWorkspace restore gate", () => {
  const generationId = "c".repeat(32);
  const rsync = { ...repository, providerKind: "rsync" as const };
  const wholePoint = /^(Restore this version|恢复此版本)$/;
  const selected = /^(Recover selected|恢复所选)$/;

  function renderPoint(overrides: Partial<BackupRecoveryPoint>, width = 1440) {
    setViewport(width);
    if (recoveryPoint.catalog.status !== "available") throw new Error("expected a Catalog");
    const row = buildAssetRows(1)[0];
    const point: BackupRecoveryPoint = {
      ...recoveryPoint,
      semantics: "xirang_manifest",
      sourceProofStored: true,
      catalog: {
        status: "available",
        value: {
          ...recoveryPoint.catalog.value,
          generation: {
            id: generationId, sequence: 4, state: "complete",
            startedAt: "2026-08-16T12:00:00Z", finishedAt: "2026-08-16T12:01:00Z",
            errorCode: "", correlationId: "gate-generation",
          },
        },
      },
      ...overrides,
    };
    const state = createInitialBackupAssetsState({
      ...defaultBackupAssetsRouteState("data"), repositoryId: rsync.id, recoveryPointId: point.id,
    });
    state.result = {
      status: "ready", requestKey: "gate", generation: 1, rows: [row], nextCursor: null,
      coverage: "complete", authoritativeEmpty: false, directory: null,
    };
    state.selection = new Map([[`${row.ref.recoveryPointId}:${row.ref.entryId}`, row.ref]]);
    return render(
      <BackupAssetsWorkspace
        controller={controller({
          state,
          repositories: { status: "ready", items: [{ status: "available", value: rsync }], nextCursor: null },
          selectedRecoveryPoint: point,
        })}
        processingRuntime={{ token: "token", role: "admin", userId: 17, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
      { userId: 17 },
    );
  }

  it.each([
    ["enabled", true, null],
    ["disabled", false, /Managed restore is disabled|受管恢复未启用/],
    ["unknown", undefined, /Can't confirm that restore is enabled|无法确认恢复功能是否已启用/],
  ] as const)("offers a new restore only while it is known to be enabled (%s)", (_label, recoveryEnabled, note) => {
    renderPoint({ recoveryEnabled });

    const offered = recoveryEnabled === true ? 1 : 0;
    expect(screen.queryAllByRole("button", { name: wholePoint })).toHaveLength(offered);
    expect(screen.queryAllByRole("button", { name: selected })).toHaveLength(offered);
    if (note !== null) expect(screen.getByText(note)).toBeVisible();
  });

  it("offers nothing for an offline point even when restore is enabled", () => {
    renderPoint({ recoveryEnabled: true, physicalAvailability: "offline" });
    expect(screen.queryByRole("button", { name: wholePoint })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: selected })).not.toBeInTheDocument();
  });

  it("still restores a selection of a point that is too large to restore whole", () => {
    renderPoint({ recoveryEnabled: true, recoveryMaxItems: 100, entryCount: 101 });
    expect(screen.queryByRole("button", { name: wholePoint })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: selected })).toBeEnabled();
    expect(screen.getByText(/Select smaller batches|分批选择/)).toBeVisible();
  });

  it("names the blocking reason on a phone without opening the details", () => {
    renderPoint({ recoveryEnabled: true, recoveryMaxItems: 100, entryCount: 101 }, 390);
    expect(screen.getByRole("button", { name: /Rsync.*(Over limit|整点超限)/ })).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps an earlier request reachable after restore was turned off", async () => {
    const receipts = vi.fn();
    server.use(http.get(`/api/v1/recovery-plan-receipts/guided/${recoveryPoint.id}`, () => {
      receipts();
      return HttpResponse.json({ code: 404, message: "not found" }, { status: 404 });
    }));
    const item = rememberPlan(17, "guided", "original-key-for-guided-plan", {
      repositoryId: rsync.id, recoveryPointId: recoveryPoint.id, catalogGenerationId: generationId,
    });
    try {
      renderPoint({ recoveryEnabled: false });
      expect(await screen.findByRole("button", { name: /View original plan request|查看原计划请求/ })).toBeEnabled();
      await waitFor(() => expect(receipts).toHaveBeenCalled());
      expect(screen.queryByRole("button", { name: wholePoint })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: selected })).not.toBeInTheDocument();
    } finally {
      act(() => forgetPlan(item));
    }
  });
});

describe("BackupAssetsWorkspace guided Start dispatch", () => {
  const planId = "e".repeat(32);
  const filesHref = `/app/backups/data?repositoryId=${"a".repeat(32)}&exportJobId=job-1#entry`;
  const filesState = { usr: null, key: "files-entry", idx: 3 };
  const currentHref = () => `${window.location.pathname}${window.location.search}${window.location.hash}`;

  async function renderGuided(options: { composedSource?: boolean } = {}) {
    setViewport(1440);
    window.history.replaceState(filesState, "", filesHref);
    guidedForm.props = null;
    const onRoutePatch = vi.fn();
    const selectedPoint = {
      ...recoveryPoint,
      ...(options.composedSource ? { composedSource: true as const } : {}),
      recoveryEnabled: true,
      catalog: recoveryPoint.catalog.status === "available" ? {
        status: "available" as const,
        value: {
          ...recoveryPoint.catalog.value,
          generation: {
            id: "c".repeat(32), sequence: 4, state: "complete" as const,
            startedAt: "2026-08-16T12:00:00Z", finishedAt: "2026-08-16T12:01:00Z",
            errorCode: "" as const, correlationId: "guided-generation",
          },
        },
      } : recoveryPoint.catalog,
    };
    const rsync = { ...repository, providerKind: "rsync" as const };
    const view = render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState({
            ...defaultBackupAssetsRouteState("data"), repositoryId: rsync.id, recoveryPointId: selectedPoint.id,
          }),
          repositories: { status: "ready", items: [{ status: "available", value: rsync }], nextCursor: null },
          selectedRecoveryPoint: selectedPoint,
        })}
        processingRuntime={{ token: "admin-token", role: "admin", userId: 17, ensureStepUpProof: vi.fn() }}
        onRoutePatch={onRoutePatch}
        onReturnOverview={vi.fn()}
      />,
    );
    await userEvent.setup().click(screen.getByRole("button", { name: /Restore this version|恢复此版本/ }));
    await screen.findByTestId("synthetic-guided-form");
    const props = guidedForm.props!;
    let expiry!: SessionExpiryReturn;
    act(() => {
      expiry = props.onBeforeDispatch!(planId) as SessionExpiryReturn;
    });
    return { props, expiry, onRoutePatch, unmount: view.unmount };
  }

  afterEach(() => {
    window.history.replaceState(null, "", "/");
  });

  it("hands Start the plan-only route it wrote and the Files route it replaced", async () => {
    const { expiry } = await renderGuided();

    expect(expiry).toEqual({ at: currentHref(), path: filesHref });
    expect(expiry.at).toContain(`planId=${planId}`);
    expect(window.history.state).toMatchObject(filesState);
  });

  it("restores the exact Files entry after a definite rejection while it still owns it", async () => {
    const { props } = await renderGuided();

    act(() => props.onDispatchRejected!(planId));

    expect(currentHref()).toBe(filesHref);
    expect(window.history.state).toEqual(filesState);
  });

  it.each([
    ["a newer entry", () => window.history.pushState({ key: "overview" }, "", "/app/backups/overview")],
    ["a router replace of the same href", () => window.history.replaceState({ key: "replaced" }, "", currentHref())],
  ])("never rewrites %s after a late rejection", async (_label, move) => {
    const { props } = await renderGuided();
    move();
    const movedHref = currentHref();
    const movedState: unknown = window.history.state;

    act(() => props.onDispatchRejected!(planId));

    expect(currentHref()).toBe(movedHref);
    expect(window.history.state).toEqual(movedState);
  });

  it("leaves the entry to the login redirect once the session expired", async () => {
    const { props, expiry } = await renderGuided();
    bumpAuthSessionGeneration();

    act(() => props.onDispatchRejected!(planId));

    expect(currentHref()).toBe(expiry.at);
  });

  it("neither rolls back nor navigates from a callback that outlives the workspace", async () => {
    const { props, expiry, onRoutePatch, unmount } = await renderGuided();
    unmount();

    props.onRouteChange({ planId, jobId: "f".repeat(32) });
    props.onDispatchRejected!(planId);

    expect(onRoutePatch).not.toHaveBeenCalled();
    expect(currentHref()).toBe(expiry.at);
  });

  it("passes composedSource only when the selected recovery point is composed", async () => {
    const single = await renderGuided();
    expect(single.props.composedSource).toBeUndefined();
    single.unmount();

    const composed = await renderGuided({ composedSource: true });
    expect(composed.props.composedSource).toBe(true);
  });

  it("follows an accepted Start only from the entry it owns", async () => {
    const jobId = "f".repeat(32);
    const owned = await renderGuided();
    act(() => owned.props.onRouteChange({ planId, jobId }));
    expect(owned.onRoutePatch).toHaveBeenCalledWith(
      expect.objectContaining({ page: "recovery", guided: true, planId, jobId }), { replace: true },
    );
    owned.unmount();

    const moved = await renderGuided();
    window.history.pushState({ key: "overview" }, "", "/app/backups/overview");
    act(() => moved.props.onRouteChange({ planId, jobId }));
    expect(moved.onRoutePatch).not.toHaveBeenCalled();
    expect(currentHref()).toBe("/app/backups/overview");
  });
});

describe("BackupAssetsWorkspace restore history entry", () => {
  function renderWithRole(role: AuthRole) {
    setViewport(1440);
    return render(
      <BackupAssetsWorkspace
        controller={controller({
          state: createInitialBackupAssetsState({
            ...defaultBackupAssetsRouteState("data"), repositoryId: repository.id, recoveryPointId: recoveryPoint.id,
          }),
          selectedRecoveryPoint: recoveryPoint,
        })}
        processingRuntime={{ token: `${role}-token`, role, userId: 17, ensureStepUpProof: vi.fn() }}
        onRoutePatch={vi.fn()}
        onReturnOverview={vi.fn()}
      />,
    );
  }

  it("links an admin to the restores of the selected point, keeping the point and its task", () => {
    renderWithRole("admin");

    expect(screen.getByRole("link", { name: /Restores of this point|此恢复点的恢复记录/ })).toHaveAttribute(
      "href",
      `/app/backups/recovery?taskId=7&recoveryPointId=${recoveryPoint.id}`,
    );
  });

  it.each(["operator", "viewer"] as const)("offers %s no restore history entry", (role) => {
    renderWithRole(role);

    expect(screen.queryByRole("link", { name: /Restores of this point|此恢复点的恢复记录/ })).not.toBeInTheDocument();
  });
});
