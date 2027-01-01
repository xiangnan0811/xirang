import "@testing-library/jest-dom/vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, describe, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import { bumpAuthSessionGeneration, RECOVERY_PLAN_REQUESTS_KEY } from "@/lib/api/core";
import { server } from "@/test/mocks/server";
import type { BackupRecoveryPoint } from "@/types/domain";

import { createInitialBackupAssetsState } from "./backup-assets-state";
import { defaultBackupAssetsRouteState } from "./backup-assets-route-state";
import { BackupAssetsWorkspace } from "./backup-assets-workspace";
import type { BackupAssetsController } from "./use-backup-assets-state";
import { recoveryPoint, renderBackupSurface as render, repository } from "./__tests__/test-utils";

const API = "/api/v1";
const repositoryId = repository.id;
const recoveryPointId = recoveryPoint.id;
const generationId = "c".repeat(32);
const planId = "e".repeat(32);
const preflightId = "5".repeat(32);
const jobId = "6".repeat(32);
const intentDigest = "8".repeat(64);
const proof = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl";
const appPath = "/srv/old/shop";
const dbPath = "/srv/db/orders";
const filesHref = `/app/backups/data?repositoryId=${repositoryId}&recoveryPointId=${recoveryPointId}`;
const filesState = { usr: null, key: "files-entry", idx: 2 };

const ok = (data: unknown, status = 200) => HttpResponse.json({ code: status, message: "ok", data }, { status });
const failure = (status: number) => HttpResponse.json({ code: status, message: "failed" }, { status });
const splitUnavailable = () => HttpResponse.json(
  { code: 409, message: "private server detail", data: { reason: { code: "split_target_unavailable", params: {} } } },
  { status: 409 },
);
const currentHref = () => `${window.location.pathname}${window.location.search}${window.location.hash}`;

const rsyncRepo = { ...repository, providerKind: "rsync" as const };
const composedPoint: BackupRecoveryPoint = {
  ...recoveryPoint,
  semantics: "xirang_manifest",
  composedSource: true,
  sourceProofStored: true,
  recoveryEnabled: true,
  catalog: recoveryPoint.catalog.status === "available"
    ? {
        status: "available",
        value: {
          ...recoveryPoint.catalog.value,
          generation: {
            id: generationId,
            sequence: 4,
            state: "complete",
            startedAt: "2026-08-16T12:00:00Z",
            finishedAt: "2026-08-16T12:01:00Z",
            errorCode: "",
            correlationId: "files-route-generation",
          },
        },
      }
    : recoveryPoint.catalog,
};

function makeController(): BackupAssetsController {
  const route = { ...defaultBackupAssetsRouteState("data"), repositoryId, recoveryPointId };
  return {
    state: createInitialBackupAssetsState(route),
    repositories: {
      status: "ready",
      items: [{ status: "available", value: rsyncRepo }],
      nextCursor: null,
    },
    recoveryPoints: { status: "idle", items: [], nextCursor: null },
    selectedRecoveryPoint: composedPoint,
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
  };
}

function rawPlan(revision = "1", state = "draft") {
  return {
    schema_version: 1,
    id: planId,
    state,
    revision,
    repository_id: repositoryId,
    recovery_point_id: recoveryPointId,
    target_mode: "isolated",
    target_node_id: 9,
    target_root_id: "g-root",
    absolute_destination: appPath,
    database_target_node_id: 12,
    database_absolute_destination: dbPath,
    conflict_policy: "fail_on_conflict",
    security_decision: "allow_clean",
    selection_digest: "a".repeat(64),
    operation_set_digest: "b".repeat(64),
    delete_set_digest: "c".repeat(64),
    estimated_items: 3,
    estimated_bytes: 2048,
    created_at: "2026-12-07T01:00:00Z",
    updated_at: "2026-12-07T01:00:00Z",
  };
}

function rawPreflight() {
  return {
    schema_version: 1,
    plan_id: planId,
    persisted: true,
    plan_revision: "2",
    eligible: true,
    preferred: true,
    reasons: [],
    preflight_id: preflightId,
    preflight_revision: "p1",
    target_mode: "isolated",
    conflict_policy: "fail_on_conflict",
    operation_set_digest: "b".repeat(64),
    delete_set_digest: "c".repeat(64),
    absolute_destination: appPath,
    database_target_node_id: 12,
    database_absolute_destination: dbPath,
    impact: { create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0, estimated_items: 3, estimated_bytes: 2048 },
    security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] },
    observed_at: "2026-12-07T01:00:01Z",
    expires_at: "2026-12-07T01:05:01Z",
  };
}

function serveFilesRouteWire(
  log: string[],
  overrides: {
    start?: () => Response;
    guidedJob?: Array<() => Response>;
    getPlan?: () => Response;
    cancel?: (body: unknown) => Response;
  } = {},
) {
  let checked = false;
  const cancels: unknown[] = [];
  const intents: unknown[] = [];
  const starts: unknown[] = [];
  server.use(
    http.get(`${API}/nodes`, () => ok([
      { id: 9, name: "app-01", host: "10.0.0.9" },
      { id: 12, name: "db-01", host: "10.0.0.12" },
    ])),
    http.get(`${API}/settings/backup-assets/recovery/target-roots`, ({ request }) => {
      const nodeId = Number(new URL(request.url).searchParams.get("node_id"));
      return ok({ schema_version: 1, items: [{ node_id: nodeId, root_id: "safe-root", safe_label: "Restore staging" }] });
    }),
    http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, () =>
      ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId })),
    http.post(`${API}/recovery-plans/guided/launch-options`, () => {
      log.push("launch-options");
      return ok({ schema_version: 1, status: "supported", method: "docker_compose" });
    }),
    http.post(`${API}/recovery-plans/guided`, () => {
      log.push("create");
      return ok(rawPlan("1", "draft"), 201);
    }),
    http.get(`${API}/recovery-plans/${planId}`, () => {
      log.push("get-plan");
      return overrides.getPlan?.() ?? ok(rawPlan(checked ? "2" : "1", checked ? "preflight_ready" : "draft"));
    }),
    http.post(`${API}/recovery-plans/${planId}/preflights`, () => {
      log.push("preflight");
      checked = true;
      return ok(rawPreflight());
    }),
    http.get(`${API}/recovery-plans/${planId}/guided-preflight`, () => {
      log.push("get-preflight");
      return ok({
        schema_version: 1,
        plan_id: planId,
        plan_revision: checked ? "2" : "1",
        remaining_ms: 120_000,
        absolute_destination: appPath,
        database_target_node_id: 12,
        database_absolute_destination: dbPath,
        ...(checked ? { status: "ready", preflight_id: preflightId } : { status: "draft" }),
      });
    }),
    http.post(`${API}/recovery-plans/${planId}/launch-preview`, () => {
      log.push("launch-preview");
      return ok({ schema_version: 1, compose_available: true, ports_available: true, available_bytes: 100, application_ports: [], application_bridge_services: [] });
    }),
    http.post(`${API}/recovery-plans/${planId}/guided-intent`, async ({ request }) => {
      log.push("intent");
      intents.push(await request.json());
      return ok({ schema_version: 1, intent_digest: intentDigest });
    }),
    http.post(`${API}/recovery-plans/${planId}/guided-start`, async ({ request }) => {
      log.push("start");
      starts.push(await request.json());
      return overrides.start?.() ?? ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 202);
    }),
    http.get(`${API}/recovery-plans/${planId}/guided-job`, () => {
      log.push("guided-job");
      return overrides.guidedJob?.shift()?.() ?? ok({ schema_version: 1, plan_id: planId, job_id: null });
    }),
    http.post(`${API}/recovery-plans/${planId}/cancel`, async ({ request }) => {
      const body = await request.json();
      log.push("cancel");
      cancels.push(body);
      return overrides.cancel?.(body) ?? ok({ ...rawPlan("3", "canceled") });
    }),
  );
  return { cancels, intents, starts };
}

function renderWorkspace(onRoutePatch = vi.fn()) {
  window.history.replaceState(filesState, "", filesHref);
  const ensureStepUpProof = vi.fn(async () => proof);
  const runtime = {
    token: "admin-token",
    role: "admin" as const,
    userId: 17,
    totpEnabled: true,
    authTransitioning: false,
    ensureStepUpProof,
  };
  const view = render(
    <BackupAssetsWorkspace
      controller={makeController()}
      processingRuntime={runtime}
      onRoutePatch={onRoutePatch}
      onReturnOverview={vi.fn()}
    />,
    runtime,
  );
  return { ...view, onRoutePatch, ensureStepUpProof };
}

async function openAndSubmitSplitStart(user: UserEvent) {
  await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.guided.restorePoint") }));
  await user.selectOptions(await screen.findByLabelText(i18n.t("backupAssets.recovery.target.node")), "app-01");
  await user.click(await screen.findByRole("checkbox", { name: i18n.t("backupAssets.guided.split.toggle") }));
  await user.type(await screen.findByLabelText(i18n.t("backupAssets.guided.form.path")), appPath);
  await user.selectOptions(screen.getByLabelText(i18n.t("backupAssets.guided.split.databaseNode")), "db-01");
  await user.type(screen.getByLabelText(i18n.t("backupAssets.guided.split.databasePath")), dbPath);
  await user.click(await screen.findByRole("button", { name: i18n.t("guidedPreflight.form.submitCheck") }));
  await screen.findByRole("region", { name: i18n.t("guidedPreflight.review.title") });
  await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.guided.form.submitStart") }));
}

describe("BackupAssetsWorkspace real Files route (S21/S22)", () => {
  afterEach(() => {
    bumpAuthSessionGeneration();
    sessionStorage.clear();
    window.history.replaceState(null, "", "/");
  });

  it("restores the Files route and keeps the refused split handle across reopen until retired", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    let retired = false;
    const { cancels } = serveFilesRouteWire(log, {
      start: splitUnavailable,
      getPlan: () => ok(rawPlan(retired ? "3" : "2", retired ? "canceled" : "preflight_ready")),
      guidedJob: [
        () => ok({ schema_version: 1, plan_id: planId, job_id: null }),
        () => ok({ schema_version: 1, plan_id: planId, job_id: null }),
        () => ok({ schema_version: 1, plan_id: planId, job_id: null }),
      ],
      cancel: () => {
        retired = true;
        return ok(rawPlan("3", "canceled"));
      },
    });
    const first = renderWorkspace();
    await openAndSubmitSplitStart(user);

    expect(await screen.findByText(i18n.t("backupAssets.guided.split.rejectedTitle"))).toBeInTheDocument();
    expect(currentHref()).toBe(filesHref);
    expect(window.history.state).toEqual(filesState);
    expect(first.onRoutePatch).not.toHaveBeenCalled();
    expect(log.filter((name) => name === "start")).toHaveLength(1);
    const stored = sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY) ?? "";
    expect(stored).not.toContain(appPath);
    expect(stored).not.toContain(dbPath);
    expect(JSON.parse(stored)[0]).toMatchObject({ splitRefusedPlanId: planId, splitRefusedRevision: "2" });

    // Simulate closing/remounting on the restored Files route.
    first.unmount();
    renderWorkspace();
    expect(await screen.findByText(i18n.t("backupAssets.guided.split.rejectedTitle"))).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: i18n.t("backupAssets.recovery.receipt.continue") })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") }));
    await screen.findByText(i18n.t("backupAssets.recovery.receipt.retired"));
    expect(cancels).toEqual([{ schema_version: 1, expected_revision: "2" }]);
    expect(log.filter((name) => name === "start")).toHaveLength(1);
  });

  it("follows a concurrently started job during retirement after a released split refusal", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    serveFilesRouteWire(log, {
      start: splitUnavailable,
      getPlan: () => ok(rawPlan("2", "preflight_ready")),
      guidedJob: [
        () => ok({ schema_version: 1, plan_id: planId, job_id: null }),
        () => ok({ schema_version: 1, plan_id: planId, job_id: jobId }),
      ],
    });
    const { onRoutePatch } = renderWorkspace();
    await openAndSubmitSplitStart(user);

    expect(await screen.findByText(i18n.t("backupAssets.guided.split.rejectedTitle"))).toBeInTheDocument();
    expect(currentHref()).toBe(filesHref);

    await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.guided.split.changeDatabaseNode") }));
    await waitFor(() => expect(onRoutePatch).toHaveBeenCalledWith(
      expect.objectContaining({ page: "recovery", guided: true, recoveryPointId, planId, jobId }),
      { replace: true },
    ));
    expect(log).not.toContain("cancel");
  });

  it("keeps the plan-only route and stays read-only on 503 job lookup after 409 split_target_unavailable", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    serveFilesRouteWire(log, {
      start: splitUnavailable,
      getPlan: () => ok(rawPlan("2", "preflight_ready")),
      guidedJob: [
        () => failure(503),
        () => ok({ schema_version: 1, plan_id: planId, job_id: null }),
      ],
    });
    const { onRoutePatch } = renderWorkspace();
    await openAndSubmitSplitStart(user);

    expect(await screen.findByText(i18n.t("backupAssets.guided.unknown.body"))).toBeInTheDocument();
    expect(currentHref()).toContain(`planId=${planId}`);
    expect(screen.queryByRole("button", { name: i18n.t("backupAssets.guided.split.changeDatabaseNode") })).not.toBeInTheDocument();
    const stored = sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)!;
    expect(JSON.parse(stored)[0]).toMatchObject({ splitRefusedPlanId: planId, splitRefusedRevision: "2" });
    expect(stored).not.toContain(appPath);
    expect(stored).not.toContain(dbPath);
    expect(onRoutePatch).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.guided.unknown.check") }));
    expect(await screen.findByText(i18n.t("backupAssets.guided.split.rejectedTitle"))).toBeInTheDocument();
    expect(currentHref()).toBe(filesHref);
    expect(log.filter((name) => name === "start")).toHaveLength(1);
  });

  it("reopens a split plan on the Files route with read-only full X and Y paths and sends the frozen leaf", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    const { intents, starts } = serveFilesRouteWire(log, {
      getPlan: () => ok(rawPlan("2", "preflight_ready")),
      guidedJob: [() => ok({ schema_version: 1, plan_id: planId, job_id: null })],
    });
    const { onRoutePatch } = renderWorkspace();
    await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.guided.restorePoint") }));
    await user.selectOptions(await screen.findByLabelText(i18n.t("backupAssets.recovery.target.node")), "app-01");
    await user.click(await screen.findByRole("checkbox", { name: i18n.t("backupAssets.guided.split.toggle") }));
    await user.type(await screen.findByLabelText(i18n.t("backupAssets.guided.form.path")), appPath);
    await user.selectOptions(screen.getByLabelText(i18n.t("backupAssets.guided.split.databaseNode")), "db-01");
    await user.type(screen.getByLabelText(i18n.t("backupAssets.guided.split.databasePath")), dbPath);
    await user.click(await screen.findByRole("button", { name: i18n.t("guidedPreflight.form.submitCheck") }));
    await screen.findByRole("region", { name: i18n.t("guidedPreflight.review.title") });

    await user.click(screen.getByRole("button", { name: i18n.t("common.cancel") }));
    await user.click(await screen.findByRole("button", { name: i18n.t("backupAssets.recovery.receipt.continue") }));

    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(`app-01 · ${appPath}`)).toBeInTheDocument();
    expect(within(dialog).getByText(`db-01 · ${dbPath}`)).toBeInTheDocument();
    expect(within(dialog).queryByLabelText(i18n.t("backupAssets.guided.form.directory"))).not.toBeInTheDocument();
    expect(within(dialog).queryByLabelText(i18n.t("backupAssets.guided.form.path"))).not.toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: i18n.t("guidedPreflight.form.submitCheck") }));
    const review = await within(dialog).findByRole("region", { name: i18n.t("guidedPreflight.review.title") });
    expect(review).toHaveTextContent(`app-01 · ${appPath}`);
    expect(review).toHaveTextContent(`db-01 · ${dbPath}`);
    await user.click(within(dialog).getByRole("button", { name: i18n.t("backupAssets.guided.form.submitStart") }));

    await waitFor(() => expect(onRoutePatch).toHaveBeenCalledWith(
      expect.objectContaining({ page: "recovery", guided: true, recoveryPointId, planId, jobId }),
      { replace: true },
    ));
    expect(intents[0]).toMatchObject({ destination: "shop" });
    expect(starts[0]).toMatchObject({ destination: "shop" });
    expect(currentHref()).not.toContain(appPath);
    expect(currentHref()).not.toContain(dbPath);
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
  });
});
