import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AuthContext } from "@/context/auth-context.shared";
import i18n from "@/i18n";
import fixture from "@/lib/api/__fixtures__/backup-assets.fixture.json";
import { bumpAuthSessionGeneration, RECOVERY_PLAN_REQUESTS_KEY } from "@/lib/api/core";
import { BackupsRecoveryPage } from "@/pages/backups-page.recovery";
import { server } from "@/test/mocks/server";

import { backupTestAuth, renderBackupSurface } from "./__tests__/test-utils";
import { GuidedRecoveryProgress } from "./guided-recovery-progress";
import { createBatchRow, type RecoveryBatchRow } from "./recovery-batch-model";
import { RecoveryBatchResultRow } from "./recovery-batch-result-row";
import { RecoveryBatchWizard } from "./recovery-batch-wizard";
import { RecoveryFollowupReceiptPanel } from "./recovery-followup-receipt";

const API = "/api/v1";
const F = "backupAssets.batch.followup";
const B = "backupAssets.batch";
const task = {
  id: 1,
  name: "App A",
  executor_type: "composed",
  status: "success",
  node_id: 1,
  node: { id: 1, name: "source-A" },
  enabled: true,
  source: "manual",
};
const point = {
  ...fixture.recoveryPoints.online[0],
  semantics: "xirang_manifest", composed_source: true,
  id: "1".repeat(32),
  producing_task_name: "App A",
  lineage: { producing_task_id: 1, producing_task_run_id: 10 },
  source_proof_stored: true,
};
const planId = point.id;
const jobId = "6".repeat(32);

const ok = (data: unknown) => HttpResponse.json({ code: 200, message: "ok", data });
const t = (key: string, values?: Record<string, string | number>) => i18n.t(key, values);

afterEach(() => {
  cleanup();
  bumpAuthSessionGeneration();
});

function rawJob(state = "succeeded") {
  return {
    schema_version: 1,
    id: jobId,
    plan_id: planId,
    state,
    revision: "3",
    target_mode: "isolated",
    target_node_id: 8,
    target_root_id: "safe-root",
    estimated_items: 3,
    estimated_bytes: 2048,
    progress: {
      total_items: 3,
      completed_items: 3,
      succeeded_items: 3,
      skipped_items: 0,
      failed_items: 0,
      bytes_written: 2048,
    },
    created_at: "2026-12-07T01:00:00Z",
    updated_at: "2026-12-07T01:02:00Z",
  };
}

function rawDelivery(phase = "succeeded", overrides: Record<string, unknown> = {}) {
  return {
    schema_version: 1,
    job_id: jobId,
    phase,
    files_published: phase === "succeeded",
    start_requested: false,
    destination: "app-restored",
    finished_at: phase === "succeeded" ? "2026-12-07T01:02:00Z" : null,
    ...overrides,
  };
}

function serveGuidedJob(delivery: Record<string, unknown> = rawDelivery()) {
  server.use(
    http.get(`${API}/nodes`, () => ok([{ id: 8, name: "target-X", host: "x.local" }])),
    http.get(`${API}/settings/backup-assets/recovery/target-roots`, () => ok({
      schema_version: 1,
      items: [{ node_id: 8, root_id: "safe-root", safe_label: "Restore staging" }],
    })),
    http.get(`${API}/recovery-jobs/:id`, () => ok(delivery.phase === "succeeded" ? rawJob() : {
      ...rawJob("needs_attention"), failure_category: "guided_delivery_failed",
    })),
    http.get(`${API}/recovery-jobs/:id/delivery`, () => ok(delivery)),
  );
}

function serveWizardToDelivered(followupPost: () => Response | Promise<Response>, followupGet: () => Response | Promise<Response>) {
  const posts: unknown[] = [];
  const gets: string[] = [];
  server.use(
    http.get(`${API}/tasks`, () => HttpResponse.json({
      code: 200,
      message: "ok",
      data: [task],
      total: 1,
      page: 1,
      page_size: 50,
    })),
    http.get(`${API}/nodes`, () => ok([{ id: 8, name: "target-X", host: "x.local" }])),
    http.get(`${API}/backup-repositories`, () => ok({ items: [{ ...fixture.repositories[0], provider_kind: "rsync" }], next_cursor: null })),
    http.get(`${API}/backup-repositories/:id/recovery-points`, () => ok({ items: [point], next_cursor: null })),
    http.get(`${API}/settings/backup-assets/recovery/target-roots`, () => ok({
      schema_version: 1,
      items: [{ node_id: 8, root_id: "safe-root", safe_label: "Restore staging" }],
    })),
    http.post(`${API}/recovery-plans/guided/launch-options`, () => ok({
      schema_version: 1,
      status: "supported",
      method: "docker_compose",
    })),
    http.post(`${API}/recovery-plans/guided`, async ({ request }) => {
      const body = await request.json() as { recovery_point_id: string; target_node_id: number };
      return ok({
        schema_version: 1,
        id: body.recovery_point_id,
        state: "draft",
        revision: "1",
        repository_id: point.repository_id,
        recovery_point_id: body.recovery_point_id,
        target_mode: "isolated",
        target_node_id: body.target_node_id,
        target_root_id: "safe-root",
        conflict_policy: "fail_on_conflict",
        security_decision: "allow_clean",
        selection_digest: "a".repeat(64),
        operation_set_digest: "b".repeat(64),
        delete_set_digest: "c".repeat(64),
        estimated_items: 3,
        estimated_bytes: 2048,
        created_at: "2026-12-07T01:00:00Z",
        updated_at: "2026-12-07T01:00:00Z",
      });
    }),
    http.post(`${API}/recovery-plans/:id/preflights`, ({ params }) => ok({
      schema_version: 1,
      plan_id: params.id,
      persisted: true,
      plan_revision: "2",
      eligible: true,
      preferred: true,
      reasons: [],
      preflight_id: params.id,
      preflight_revision: "p1",
      target_mode: "isolated",
      conflict_policy: "fail_on_conflict",
      operation_set_digest: "b".repeat(64),
      delete_set_digest: "c".repeat(64),
      impact: { create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0, estimated_items: 3, estimated_bytes: 2048 },
      security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] },
      observed_at: "2026-12-07T01:00:01Z",
      expires_at: "2026-12-07T01:05:01Z",
    })),
    http.post(`${API}/recovery-batches/preflight`, async ({ request }) => {
      const { items } = await request.json() as { items: Array<{ task_id: number; plan_id: string }> };
      return ok({
        schema_version: 1,
        items: items.map(({ task_id, plan_id }) => ({
          task_id,
          plan_id,
          target_node_id: 8,
          task_revision: "rev-1",
          blocked: false,
          issues: [],
        })),
      });
    }),
    http.post(`${API}/recovery-plans/:id/guided-intent`, () => ok({
      schema_version: 1,
      intent_digest: "a".repeat(64),
    })),
    http.post(`${API}/recovery-plans/:id/guided-start`, ({ params }) => ok({
      schema_version: 1,
      plan_id: params.id,
      job_id: jobId,
      replay: false,
    })),
    http.get(`${API}/recovery-jobs/:id`, () => ok(rawJob("succeeded"))),
    http.get(`${API}/recovery-jobs/:id/delivery`, () => ok(rawDelivery("succeeded"))),
    http.post(`${API}/recovery-jobs/:id/followup`, async ({ request }) => {
      posts.push(await request.json());
      return followupPost();
    }),
    http.get(`${API}/recovery-jobs/:id/followup`, ({ params }) => {
      gets.push(String(params.id));
      return followupGet();
    }),
  );
  return { posts, gets };
}

async function advanceWizardToMigrateSubmit(user: UserEvent) {
  const node = await screen.findByLabelText(t(`${B}.fields.nodeLabel`, { name: task.name }));
  await waitFor(() => expect(node).toBeEnabled());
  await user.selectOptions(node, "8");
  const root = screen.getByLabelText(t(`${B}.fields.rootLabel`, { name: task.name }));
  await waitFor(() => expect(root).toBeEnabled());
  await user.selectOptions(root, "safe-root");
  await user.click(screen.getByRole("button", { name: t(`${B}.check.runButton`) }));
  const proceed = screen.getByRole("button", { name: t(`${B}.check.proceedButton`) });
  await waitFor(() => expect(proceed).toBeEnabled());
  await user.click(proceed);
  await user.click(screen.getByRole("button", { name: t(`${B}.confirm.submitButton`) }));

  const migrateRadio = await screen.findByRole("radio", { name: t(`${F}.options.migrate`) });
  await waitFor(() => expect(migrateRadio).toBeEnabled());
  await user.click(migrateRadio);
  await user.click(screen.getByRole("button", { name: t(`${F}.submitButton`) }));
}

function makeAcceptedRow(overrides: Partial<RecoveryBatchRow> = {}): RecoveryBatchRow {
  return {
    ...createBatchRow(
      { id: 1, name: "App A", nodeId: 1, nodeName: "source-A", revision: "rev-1" },
      null,
    ),
    targetNodeId: 8,
    targetRootId: "safe-root",
    planId,
    execStatus: "accepted",
    jobId,
    deliveryPhase: "succeeded",
    deliveryPublished: true,
    deliveryFinishedAt: Date.parse("2026-12-07T01:02:00Z"),
    deliveryLoaded: true,
    ...overrides,
  };
}

function renderHistoryJobRoute() {
  return render(
    <MemoryRouter initialEntries={[`/app/backups/recovery?planId=${planId}&jobId=${jobId}&guided=1`]}>
      <AuthContext.Provider value={backupTestAuth()}>
        <Routes>
          <Route path="/app/backups/recovery" element={<BackupsRecoveryPage />} />
        </Routes>
      </AuthContext.Provider>
    </MemoryRouter>,
  );
}

describe("RecoveryFollowupReceiptPanel and history detail route", () => {
  it("queries follow-up receipts read-only on history detail without local wizard state or resend", async () => {
    const getCalls = vi.fn();
    const postCalls = vi.fn();
    serveGuidedJob(rawDelivery("succeeded"));
    server.use(
      http.get(`${API}/recovery-jobs/:id/followup`, () => {
        getCalls();
        return ok({
          schema_version: 1,
          action: "migrate",
          task_id: 42,
          replay: true,
          schedule_pending: true,
        });
      }),
      http.post(`${API}/recovery-jobs/:id/followup`, () => {
        postCalls();
        return HttpResponse.error();
      }),
    );

    renderHistoryJobRoute();
    await screen.findByText(t(`${F}.historySubtitle`));
    await waitFor(() => expect(screen.getByText(t(`${F}.schedulePendingMigrate`, { taskId: 42 }))).toBeVisible());
    expect(screen.queryByText(t(`${F}.confirmedMigrate`, { taskId: 42 }))).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: t(`${F}.openTask`, { taskId: 42 }) }))
      .toHaveAttribute("href", "/app/tasks?taskIds=42");
    expect(screen.queryByRole("button", { name: t(`${F}.submitButton`) })).not.toBeInTheDocument();
    expect(getCalls).toHaveBeenCalledTimes(1);
    expect(postCalls).not.toHaveBeenCalled();

    server.use(
      http.get(`${API}/recovery-jobs/:id/followup`, () => {
        getCalls();
        return ok({
          schema_version: 1,
          action: "migrate",
          task_id: 42,
          replay: true,
          schedule_pending: false,
        });
      }),
    );
    await userEvent.setup().click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(await screen.findByText(t(`${F}.confirmedMigrate`, { taskId: 42 }))).toBeVisible();
    expect(getCalls).toHaveBeenCalledTimes(2);
    expect(postCalls).not.toHaveBeenCalled();
  });

  it("keeps unconfirmed history receipts retryable read-only and preserves schedule-pending context across GET errors", async () => {
    const user = userEvent.setup();
    const responses = [
      () => ok({ schema_version: 1, action: "unconfirmed", replay: false }),
      () => ok({ schema_version: 1, action: "migrate", task_id: 42, replay: true, schedule_pending: true }),
      () => HttpResponse.json({ code: 503, message: "down" }, { status: 503 }),
      () => ok({ schema_version: 1, action: "create", task_id: 99, replay: true }),
    ];
    let index = 0;
    const postCalls = vi.fn();
    server.use(
      http.get(`${API}/recovery-jobs/:id/followup`, () => responses[index++]!()),
      http.post(`${API}/recovery-jobs/:id/followup`, () => {
        postCalls();
        return HttpResponse.error();
      }),
    );

    renderBackupSurface(<RecoveryFollowupReceiptPanel jobId={jobId} />);
    expect(await screen.findByText(t(`${F}.historyUnconfirmedNotice`))).toBeVisible();

    await user.click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(await screen.findByText(t(`${F}.schedulePendingMigrate`, { taskId: 42 }))).toBeVisible();

    await user.click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(await screen.findByText(t(`${F}.checkErrorNotice`))).toBeVisible();
    expect(screen.getByText(t(`${F}.schedulePendingMigrate`, { taskId: 42 }))).toBeVisible();

    await user.click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(await screen.findByText(t(`${F}.confirmedCreate`, { taskId: 99 }))).toBeVisible();
    expect(postCalls).not.toHaveBeenCalled();
  });

  it("does not query follow-up receipts on failed history jobs or inside batch progress embeds", async () => {
    const getCalls = vi.fn();
    serveGuidedJob(rawDelivery("failed", { files_published: false, failure_code: "execution_timeout" }));
    server.use(
      http.get(`${API}/recovery-jobs/:id/followup`, () => {
        getCalls();
        return ok({ schema_version: 1, action: "unconfirmed", replay: false });
      }),
    );

    renderHistoryJobRoute();
    // The route fades in independently of the delivery read that decides whether to load a receipt.
    expect(await screen.findByText(t("backupAssets.guided.progress.failure.execution_timeout"))).toBeInTheDocument();
    expect(screen.queryByText(t(`${F}.historySubtitle`))).not.toBeInTheDocument();
    expect(getCalls).not.toHaveBeenCalled();

    cleanup();
    serveGuidedJob(rawDelivery("succeeded"));
    renderBackupSurface(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);
    await waitFor(() => expect(screen.getByText(t("backupAssets.guided.progress.title"))).toBeVisible());
    expect(screen.queryByText(t(`${F}.historySubtitle`))).not.toBeInTheDocument();
    expect(getCalls).not.toHaveBeenCalled();
  });
});

describe("RecoveryBatchResultRow follow-up receipt states", () => {
  it("shows schedule-pending warning with read-only check and never renders submit", async () => {
    serveGuidedJob(rawDelivery("succeeded"));
    const onCheckFollowup = vi.fn();
    const onSubmitFollowup = vi.fn();
    renderBackupSurface(
      <RecoveryBatchResultRow
        row={makeAcceptedRow({
          followupChoice: "migrate",
          followupStatus: "unconfirmed",
          followupResult: { action: "migrate", taskId: 42, replay: false, schedulePending: true },
        })}
        onCheckOutcome={vi.fn()}
        onDeliveryState={vi.fn()}
        onFollowupChoiceChange={vi.fn()}
        onSubmitFollowup={onSubmitFollowup}
        onCheckFollowup={onCheckFollowup}
      />,
    );

    expect(screen.getByText(t(`${F}.schedulePendingMigrate`, { taskId: 42 }))).toBeVisible();
    expect(screen.queryByText(t(`${F}.confirmedMigrate`, { taskId: 42 }))).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: t(`${F}.submitButton`) })).not.toBeInTheDocument();

    await userEvent.setup().click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(onCheckFollowup).toHaveBeenCalledWith(1);
    expect(onSubmitFollowup).not.toHaveBeenCalled();
  });

  it("exposes read-only receipt check on 409 conflict and scope_unverified without resend", async () => {
    serveGuidedJob(rawDelivery("succeeded"));
    const onCheckFollowup = vi.fn();
    const onSubmitFollowup = vi.fn();
    const { rerender } = renderBackupSurface(
      <RecoveryBatchResultRow
        row={makeAcceptedRow({
          followupChoice: "migrate",
          followupStatus: "conflict",
          followupError: "conflict",
        })}
        onCheckOutcome={vi.fn()}
        onDeliveryState={vi.fn()}
        onFollowupChoiceChange={vi.fn()}
        onSubmitFollowup={onSubmitFollowup}
        onCheckFollowup={onCheckFollowup}
      />,
    );

    expect(screen.getByText(t(`${F}.conflictNotice`))).toBeVisible();
    expect(screen.queryByRole("button", { name: t(`${F}.submitButton`) })).not.toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(onCheckFollowup).toHaveBeenCalledWith(1);
    expect(onSubmitFollowup).not.toHaveBeenCalled();

    rerender(
      <RecoveryBatchResultRow
        row={makeAcceptedRow({
          followupChoice: "migrate",
          followupStatus: "conflict",
          followupError: "scope_unverified",
        })}
        onCheckOutcome={vi.fn()}
        onDeliveryState={vi.fn()}
        onFollowupChoiceChange={vi.fn()}
        onSubmitFollowup={onSubmitFollowup}
        onCheckFollowup={onCheckFollowup}
      />,
    );
    expect(screen.getByText(t(`${F}.scopeUnverified`))).toBeVisible();
    expect(screen.getByRole("button", { name: t(`${F}.checkReceipt`) })).toBeVisible();
  });

  it("keeps receipt alert visible during checking instead of flashing radio choices", () => {
    serveGuidedJob(rawDelivery("succeeded"));
    renderBackupSurface(
      <RecoveryBatchResultRow
        row={makeAcceptedRow({
          followupChoice: "migrate",
          followupStatus: "checking",
          followupResult: { action: "migrate", taskId: 42, replay: true, schedulePending: true },
        })}
        onCheckOutcome={vi.fn()}
        onDeliveryState={vi.fn()}
        onFollowupChoiceChange={vi.fn()}
        onSubmitFollowup={vi.fn()}
        onCheckFollowup={vi.fn()}
      />,
    );

    expect(screen.getByText(t(`${F}.schedulePendingMigrate`, { taskId: 42 }))).toBeVisible();
    expect(screen.queryByRole("radio", { name: t(`${F}.options.migrate`) })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: t(`${F}.checkReceipt`) })).toBeDisabled();
  });
});

describe("RecoveryBatchWizard follow-up reconciliation", () => {
  it.each(["success", "network", "drift", "overlap", "unverified", "missing_ports", "mapped", "limited", "missing_fidelity"])("keeps the app and database under one authorization (%s)", async (mode) => {
    const user = userEvent.setup();
    const proof = vi.fn(async () => "header.payload.signature");
    const { posts } = serveWizardToDelivered(() => ok({ schema_version: 1, action: "migrate", task_id: 54, replay: false }), () => HttpResponse.error());
    const xPath = "/srv/apps/shop";
    const yPath = "/srv/db/orders";
    const database = { absolute_destination: xPath, database_target_node_id: 9, database_absolute_destination: yPath };
    const cancel = vi.fn();
    let retired = false;
    const created = vi.fn();
    const joint = vi.fn();
    const intent = vi.fn();
    const start = vi.fn();
    server.use(
      http.get(`${API}/nodes`, () => ok([{ id: 8, name: "app-X", host: "app.local" }, { id: 9, name: "db-Y", host: "db.local" }])),
      http.get(`${API}/recovery-plan-receipts/guided/${point.id}`, () => ok({
        schema_version: 1, kind: "guided", recovery_point_id: point.id, plan_id: planId,
      })),
      http.get(`${API}/recovery-plans/${planId}`, () => ok({
        schema_version: 1, id: planId, state: retired ? "canceled" : "preflight_ready", revision: retired ? "3" : "2",
        repository_id: point.repository_id, recovery_point_id: point.id, target_mode: "isolated", target_node_id: 8,
        target_root_id: "g-root", conflict_policy: "fail_on_conflict", security_decision: "allow_clean",
        selection_digest: "a".repeat(64), operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64),
        estimated_items: 3, estimated_bytes: 2048, created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:00:00Z", ...database,
      })),
      http.get(`${API}/recovery-plans/${planId}/guided-job`, () => ok({ schema_version: 1, plan_id: planId, job_id: null })),
      http.get(`${API}/recovery-plans/${planId}/guided-preflight`, () => ok({
        schema_version: 1, plan_id: planId, plan_revision: "2", status: "ready", preflight_id: planId, remaining_ms: 60000, ...database,
      })),
      http.post(`${API}/recovery-plans/${planId}/cancel`, async ({ request }) => {
        cancel(await request.json());
        retired = true;
        return ok({ schema_version: 1, plan_id: planId, state: "canceled", replay: false });
      }),
      http.post(`${API}/recovery-plans/guided`, async ({ request }) => {
        created(await request.json());
        if (mode === "network") return HttpResponse.json({ code: 409, message: "private network detail",
          data: { reason: { code: "split_target_unavailable", params: {} } } }, { status: 409 });
        return ok({
          schema_version: 1, id: planId, state: "draft", revision: "1", repository_id: point.repository_id,
          recovery_point_id: point.id, target_mode: "isolated", target_node_id: 8, target_root_id: "g-root",
          conflict_policy: "fail_on_conflict", security_decision: "allow_clean", selection_digest: "a".repeat(64),
          operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64), estimated_items: 3,
          estimated_bytes: 2048, created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:00:00Z", ...database,
        });
      }),
      http.post(`${API}/recovery-plans/:id/preflights`, () => ok({
        schema_version: 1, plan_id: planId, persisted: true, plan_revision: "2", eligible: true, preferred: true,
        reasons: [], preflight_id: planId, preflight_revision: "p1", target_mode: "isolated", conflict_policy: "fail_on_conflict",
        operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64),
        impact: { create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0, estimated_items: 3, estimated_bytes: 2048 },
        security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] },
        observed_at: "2026-12-07T01:00:01Z", expires_at: "2026-12-07T01:05:01Z", ...database,
        ...(mode === "drift" ? { database_absolute_destination: "/srv/db/other" } : {}),
      })),
      http.post(`${API}/recovery-plans/:id/launch-preview`, () => ok({
        schema_version: 1, compose_available: true, ports_available: true, platform_compatible: true,
        ...(mode === "missing_ports" ? {} : { application_bridge_services: mode === "mapped" ? ["shop-dns", "shop-web"] : [], application_ports: mode === "mapped" ? [
          { service: "shop-web", host_ip: "", host_port: 18080, container_port: 80, protocol: "tcp" },
          { service: "shop-dns", host_ip: "::1", host_port: 1053, container_port: 53, protocol: "udp" },
        ] : [] }),
      })),
      http.post(`${API}/recovery-batches/preflight`, async ({ request }) => {
        joint(await request.json());
        return ok({ schema_version: 1, items: [{ task_id: 1, plan_id: planId, target_node_id: 8, task_revision: "rev-1",
          database_target_node_id: 9, blocked: mode === "overlap", issues: mode === "overlap" ? [{ code: "database_target_unavailable" }] : [],
        }] });
      }),
      http.post(`${API}/recovery-plans/:id/guided-intent`, async ({ request }) => {
        intent(await request.json());
        return ok({ schema_version: 1, intent_digest: "a".repeat(64) });
      }),
      http.post(`${API}/recovery-plans/:id/guided-start`, async ({ request }) => {
        start(await request.json());
        return ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false });
      }),
      http.get(`${API}/recovery-jobs/:id`, () => ok({ ...rawJob(), target_root_id: "g-root" })),
      http.get(`${API}/recovery-jobs/:id/delivery`, () => ok(rawDelivery("succeeded", {
        ...database, start_requested: true, app_started: true, destination: "shop",
        database_files_published: true, database_phase: "succeeded", database_status: "imported",
        database_connection_verified: mode !== "unverified", business_status: "unverified",
        ...(mode === "missing_fidelity" ? {} : { fidelity_limited: mode === "limited" }),
      }))),
    );
    renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />, { ensureStepUpProof: proof });
    const node = await screen.findByLabelText(t(`${B}.fields.nodeLabel`, { name: task.name }));
    await waitFor(() => expect(node).toBeEnabled());
    await user.selectOptions(node, "8");
    await user.click(await screen.findByRole("checkbox", { name: /PostgreSQL/ }));
    const y = await screen.findByRole("combobox", { name: /数据库机器|Database machine/i });
    expect(y.querySelector('option[value="8"]')).toBeNull();
    await user.selectOptions(y, "9");
    const check = screen.getByRole("button", { name: t(`${B}.check.runButton`) });
    expect(check).toBeDisabled();
    await user.type(screen.getByLabelText(t(`${B}.fields.pathLabel`, { name: task.name })), xPath);
    await user.type(screen.getByRole("textbox", { name: /数据库文件夹|database folder/i }), yPath);
    await user.click(check);
    const next = screen.getByRole("button", { name: t(`${B}.check.proceedButton`) });
    await waitFor(() => expect(created).toHaveBeenCalledWith(expect.objectContaining({
      recovery_point_id: point.id, target_node_id: 8, absolute_destination: xPath,
      database_target: { target_node_id: 9, absolute_destination: yPath },
    })));
    expect(created).toHaveBeenCalledTimes(1);
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY) ?? "").not.toContain("/srv/");
    if (mode === "network" || mode === "drift" || mode === "overlap" || mode === "missing_ports") {
      await screen.findByText(t(`${B}.check.blockedSummary`));
      expect(next).toBeDisabled();
      expect(joint).toHaveBeenCalledTimes(mode === "overlap" ? 1 : 0);
      expect(screen.queryByText(/private network detail/)).toBeNull();
      if (mode === "missing_ports") expect(screen.getByText(t("backupAssets.guided.split.ports.missing"))).toBeVisible();
      if (mode === "drift") {
        const recheck = screen.getByRole("button", { name: t(`${B}.check.recheckButton`) });
        expect(recheck).toBeDisabled();
        expect(screen.getByRole("button", { name: t(`${B}.fields.removeTask`, { name: task.name }) })).toBeDisabled();
        const retire = await screen.findByRole("button", { name: t("backupAssets.recovery.replan.retire") });
        expect(cancel).not.toHaveBeenCalled();
        await user.click(retire);
        await user.click(await screen.findByRole("button", { name: t("common.close") }));
        expect(recheck).toBeEnabled();
        expect(cancel).toHaveBeenCalledTimes(1);
        expect(cancel).toHaveBeenCalledWith(expect.objectContaining({ expected_revision: "2" }));
        expect(created).toHaveBeenCalledTimes(1);
      }
      if (mode === "network") {
        await user.click(screen.getByRole("checkbox", { name: /PostgreSQL/ }));
        expect(screen.queryByRole("combobox", { name: /数据库机器|Database machine/i })).toBeNull();
        expect(screen.getByRole("checkbox", { name: t(`${B}.fields.startToggle`) })).not.toBeChecked();
        expect(screen.getByLabelText(t(`${B}.fields.rootLabel`, { name: task.name }))).toBeEnabled();
        expect(created).toHaveBeenCalledTimes(1);
      }
      expect(proof).not.toHaveBeenCalled();
      expect(intent).not.toHaveBeenCalled();
      expect(start).not.toHaveBeenCalled();
      return;
    }
    await waitFor(() => expect(next).toBeEnabled());
    expect(joint).toHaveBeenCalledWith(expect.objectContaining({ items: [{ task_id: 1, plan_id: planId, recovery_point_id: point.id,
      preflight_id: planId, destination: "shop", management: "compose", database_scope: "database", start_after_restore: true }] }));
    await user.click(next);
    expect(document.body).toHaveTextContent(xPath);
    expect(document.body).toHaveTextContent(yPath);
    expect(screen.getByText(t("backupAssets.guided.split.ports.databaseNone"))).toBeVisible();
    if (mode === "mapped") {
      expect(screen.getAllByText(t("backupAssets.guided.split.ports.bridge"))).toHaveLength(2);
      expect(document.body).toHaveTextContent(/shop-web.*18080.*80.*TCP/);
      expect(document.body).toHaveTextContent(/shop-dns.*::1.*1053.*53.*UDP/);
      expect(screen.queryByRole("button", { name: t(`${B}.confirm.submitButton`) })).toBeNull();
    }
    await user.click(screen.getByRole("button", { name: t(mode === "mapped" ? "backupAssets.guided.split.ports.batchSubmit" : `${B}.confirm.submitButton`) }));
    await waitFor(() => expect(start).toHaveBeenCalledTimes(1));
    expect(intent).toHaveBeenCalledTimes(1);
    expect(proof).toHaveBeenCalledTimes(1);
    expect(start.mock.calls).toEqual(intent.mock.calls);
    expect(start).toHaveBeenCalledWith({ schema_version: 1, expected_plan_revision: "2", preflight_id: planId,
      destination: "shop", start_after_restore: true, management: "compose", database_scope: "database" });
    expect(posts).toEqual([]);
    expect(screen.queryByRole("radio", { name: t(`${F}.options.create`) })).toBeNull();
    if (mode === "success" || mode === "mapped") {
      await waitFor(() => expect(screen.getByRole("radio", { name: t(`${F}.options.migrate`) })).toBeEnabled());
      expect(screen.getByText(t(`${B}.result.summary`, { completed: 1, failed: 0, unknown: 0, waiting: 0 }))).toBeVisible();
      expect(screen.getByRole("radio", { name: t(`${F}.options.restore_only`) })).toBeChecked();
      await user.click(screen.getByRole("radio", { name: t(`${F}.options.migrate`) }));
      await user.click(screen.getByRole("button", { name: t(`${F}.submitButton`) }));
      await waitFor(() => expect(posts).toHaveLength(1));
      expect(posts[0]).toMatchObject({ action: "migrate", expected_task_revision: "rev-1" });
    } else {
      if (mode === "limited" || mode === "missing_fidelity") {
        expect(await screen.findByText(t(`${B}.split.fidelityRequired`))).toBeVisible();
        expect(screen.getByText(t(`${B}.result.summary`, { completed: 1, failed: 0, unknown: 0, waiting: 0 }))).toBeVisible();
        await user.click(screen.getByRole("radio", { name: t(`${F}.options.migrate`) }));
        expect(screen.queryByRole("button", { name: t(`${F}.submitButton`) })).toBeNull();
        expect(posts).toEqual([]);
      }
      await waitFor(() => expect(screen.getByRole("radio", { name: t(`${F}.options.migrate`) })).toBeDisabled());
    }
  });
  it("never reports success on schedule_pending:true from POST or GET until cleared by GET", async () => {
    const user = userEvent.setup();
    const getScript = [
      () => ok({ schema_version: 1, action: "migrate", task_id: 42, replay: true, schedule_pending: true }),
      () => ok({ schema_version: 1, action: "migrate", task_id: 42, replay: true, schedule_pending: false }),
    ];
    let getIndex = 0;
    const { posts, gets } = serveWizardToDelivered(
      () => ok({ schema_version: 1, action: "migrate", task_id: 42, replay: false, schedule_pending: true }),
      () => getScript[getIndex++]!(),
    );

    renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />, {
      ensureStepUpProof: async () => "header.payload.signature",
    });
    await advanceWizardToMigrateSubmit(user);

    expect(await screen.findByText(t(`${F}.schedulePendingMigrate`, { taskId: 42 }))).toBeVisible();
    expect(screen.queryByText(t(`${F}.confirmedMigrate`, { taskId: 42 }))).not.toBeInTheDocument();
    expect(posts).toHaveLength(1);

    await user.click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(await screen.findByText(t(`${F}.schedulePendingMigrate`, { taskId: 42 }))).toBeVisible();
    expect(screen.queryByText(t(`${F}.confirmedMigrate`, { taskId: 42 }))).not.toBeInTheDocument();
    expect(posts).toHaveLength(1);
    expect(gets).toEqual([jobId]);

    await user.click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(await screen.findByText(t(`${F}.confirmedMigrate`, { taskId: 42 }))).toBeVisible();
    expect(posts).toHaveLength(1);
    expect(gets).toEqual([jobId, jobId]);
  });

  it("reconciles 503 schedule sync failure and 409 different-action conflict via GET without resending POST", async () => {
    const user = userEvent.setup();
    const { posts, gets } = serveWizardToDelivered(
      () => HttpResponse.json({ code: 503, message: "schedule pending" }, { status: 503 }),
      () => ok({ schema_version: 1, action: "migrate", task_id: 42, replay: true, schedule_pending: true }),
    );
    renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />, {
      ensureStepUpProof: async () => "header.payload.signature",
    });
    await advanceWizardToMigrateSubmit(user);

    expect(await screen.findByText(t(`${F}.unconfirmedNotice`))).toBeVisible();
    expect(posts).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(await screen.findByText(t(`${F}.schedulePendingMigrate`, { taskId: 42 }))).toBeVisible();
    expect(posts).toHaveLength(1);
    expect(gets).toEqual([jobId]);

    cleanup();
    const conflictRun = serveWizardToDelivered(
      () => HttpResponse.json({ code: 409, message: "different action" }, { status: 409 }),
      () => ok({ schema_version: 1, action: "create", task_id: 99, replay: true }),
    );
    renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />, {
      ensureStepUpProof: async () => "header.payload.signature",
    });
    await advanceWizardToMigrateSubmit(user);

    expect(await screen.findByText(t(`${F}.conflictNotice`))).toBeVisible();
    expect(conflictRun.posts).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: t(`${F}.checkReceipt`) }));
    expect(await screen.findByText(t(`${F}.confirmedCreate`, { taskId: 99 }))).toBeVisible();
    expect(conflictRun.posts).toHaveLength(1);
    expect(conflictRun.gets).toEqual([jobId]);
  });

  it("recovers a lost POST response after closing the wizard by opening the history job route", async () => {
    const user = userEvent.setup();
    const { posts, gets } = serveWizardToDelivered(
      () => HttpResponse.json({ code: 504, message: "timeout" }, { status: 504 }),
      () => ok({ schema_version: 1, action: "create", task_id: 77, replay: true }),
    );

    renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />, {
      ensureStepUpProof: async () => "header.payload.signature",
    });
    await advanceWizardToMigrateSubmit(user);

    expect(await screen.findByText(t(`${F}.unconfirmedNotice`))).toBeVisible();
    expect(posts).toHaveLength(1);

    cleanup();
    renderHistoryJobRoute();
    await screen.findByText(t(`${F}.historySubtitle`));
    await waitFor(() => expect(screen.getByText(t(`${F}.confirmedCreate`, { taskId: 77 }))).toBeVisible());
    expect(posts).toHaveLength(1);
    expect(gets).toEqual([jobId]);
  });
});
