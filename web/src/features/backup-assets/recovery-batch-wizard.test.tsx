import { act, cleanup, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import fixture from "@/lib/api/__fixtures__/backup-assets.fixture.json";
import { bumpAuthSessionGeneration } from "@/lib/api/core";
import { AuthContext } from "@/context/auth-context.shared";
import { runAxe } from "@/test/a11y-helpers";
import { server } from "@/test/mocks/server";
import { backupTestAuth, renderBackupSurface } from "./__tests__/test-utils";
import { useRecoveryBatch } from "./use-recovery-batch";
import { useRecoveryBatchPoints } from "./use-recovery-batch-points";
import { RecoveryBatchWizard } from "./recovery-batch-wizard";

const API = "/api/v1";
const ok = (data: unknown) => HttpResponse.json({ code: 200, message: "ok", data });
const tasks = ["A", "B", "C"].map((name, index) => ({
  id: index + 1, name, executor_type: "composed", status: "success", node_id: index + 1,
  node: { id: index + 1, name: `source-${name}` }, enabled: true, source: "manual",
}));
const points = tasks.map(({ id, name }) => ({
  ...fixture.recoveryPoints.online[0], id: String(id).repeat(32), producing_task_name: name,
  semantics: "xirang_manifest", composed_source: true,
  lineage: { producing_task_id: id, producing_task_run_id: id * 10 }, source_proof_stored: true,
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  bumpAuthSessionGeneration();
});

function serveBatch(mode: "conflict" | "expires" | "dependency" | "unknown" = "conflict") {
  const keys: string[] = [];
  const plans = new Map<string, Record<string, unknown>>();
  const targets = new Map<string, number>();
  const submitted = vi.fn();
  const dispatched = vi.fn();
  server.use(
    http.get(`${API}/tasks`, () => HttpResponse.json({ code: 200, message: "ok", data: tasks, total: tasks.length, page: 1, page_size: 50 })),
    http.get(`${API}/nodes`, () => ok([{ id: 8, name: "target-X", host: "x.local" }, { id: 9, name: "target-Y", host: "y.local" }])),
    http.get(`${API}/backup-repositories`, () => ok({ items: [{ ...fixture.repositories[0], provider_kind: "rsync" }], next_cursor: null })),
    http.get(`${API}/backup-repositories/:id/recovery-points`, () => ok({ items: points, next_cursor: null })),
    http.get(`${API}/settings/backup-assets/recovery/target-roots`, ({ request }) => ok({
      schema_version: 1, items: [{ node_id: Number(new URL(request.url).searchParams.get("node_id")), root_id: "safe-root", safe_label: "Restore staging" }],
    })),
    http.post(`${API}/recovery-plans/guided/launch-options`, () => ok({ schema_version: 1, status: "supported", method: "docker_compose" })),
    http.post(`${API}/recovery-plans/guided`, async ({ request }) => {
      const body = await request.json() as { recovery_point_id: string; target_node_id: number };
      const id = targets.has(body.recovery_point_id) ? "e".repeat(32) : body.recovery_point_id;
      keys.push(request.headers.get("Idempotency-Key") ?? "");
      targets.set(id, body.target_node_id);
      const plan = {
        schema_version: 1, id, state: "draft", revision: "1", repository_id: points[0]!.repository_id,
        recovery_point_id: body.recovery_point_id, target_mode: "isolated", target_node_id: body.target_node_id, target_root_id: "safe-root",
        conflict_policy: "fail_on_conflict", security_decision: "allow_clean", selection_digest: "a".repeat(64),
        operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64), estimated_items: 3,
        estimated_bytes: 2048, created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:00:00Z",
      };
      plans.set(id, plan);
      return ok(plan);
    }),
    http.post(`${API}/recovery-plans/:id/preflights`, ({ params }) => ok({
      schema_version: 1, plan_id: params.id, persisted: true, plan_revision: "2", eligible: true, preferred: true,
      reasons: [], preflight_id: params.id, preflight_revision: "p1", target_mode: "isolated",
      conflict_policy: "fail_on_conflict", operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64),
      impact: { create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0, estimated_items: 3, estimated_bytes: 2048 },
      security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] },
      observed_at: "2026-12-07T01:00:01Z", expires_at: mode === "expires" && params.id === points[1]!.id
        ? "2026-12-07T01:01:01Z" : "2026-12-07T01:05:01Z",
    })),
    http.post(`${API}/recovery-batches/preflight`, async ({ request }) => {
      const { items } = await request.json() as { items: Array<{ task_id: number; plan_id: string }> };
      submitted(items);
      return ok({ schema_version: 1, items: items.map(({ task_id, plan_id }) => ({
        task_id, plan_id, target_node_id: targets.get(plan_id), task_revision: "rev-1",
        blocked: mode === "conflict" && items.length > 1 && task_id !== 3,
        issues: mode === "dependency" && task_id === 2 ? [{ code: "dependency_selected", task_id: 1 }]
          : mode === "conflict" && items.length > 1 && task_id !== 3 ? [{ code: "path_conflict", task_id: 3 - task_id }] : [],
      })) });
    }),
    http.post(`${API}/recovery-plans/:id/guided-intent`, () => { dispatched(); return HttpResponse.error(); }),
    http.post(`${API}/recovery-jobs/:id/followup`, () => { dispatched(); return HttpResponse.error(); }),
  );
  return { targets, submitted, dispatched, plans, keys };
}

const label = (key: string) => i18n.t(`backupAssets.batch.${key}`);

it("checks A and B together on X and C on Y before allowing any authorization or schedule change", async () => {
  const { targets, submitted, dispatched } = serveBatch();
  const user = userEvent.setup();
  const proof = vi.fn();
  const { container } = renderBackupSurface(
    <RecoveryBatchWizard initialTaskIds={[1, 2, 3]} onClose={vi.fn()} />,
    { ensureStepUpProof: proof },
  );
  for (const [index, { name }] of tasks.entries()) {
    const node = await screen.findByLabelText(i18n.t("backupAssets.batch.fields.nodeLabel", { name }));
    await waitFor(() => expect(node).toBeEnabled());
    await user.selectOptions(node, index < 2 ? "8" : "9");
    const root = screen.getByLabelText(i18n.t("backupAssets.batch.fields.rootLabel", { name }));
    await waitFor(() => expect(root).toBeEnabled());
    await user.selectOptions(root, "safe-root");
  }
  const check = screen.getByRole("button", { name: label("check.runButton") });
  await waitFor(() => expect(check).toBeEnabled());
  await user.click(check);
  await waitFor(() => expect(submitted).toHaveBeenCalledTimes(1));
  expect([...targets.values()]).toEqual([8, 8, 9]);
  expect(submitted).toHaveBeenCalledWith(points.map((point, index) => expect.objectContaining({
    task_id: index + 1, recovery_point_id: point.id, start_after_restore: false,
  })));
  expect(await screen.findByText(i18n.t("backupAssets.batch.issues.path_conflict", { taskId: 2 }))).toBeVisible();
  expect(screen.getByText(label("check.blockedSummary"))).toBeVisible();
  expect(screen.queryByText(i18n.t("backupAssets.batch.check.readySummary", { count: 3 }))).toBeNull();
  expect(screen.getByRole("button", { name: label("check.proceedButton") })).toBeDisabled();
  expect(proof).not.toHaveBeenCalled();
  expect(dispatched).not.toHaveBeenCalled();
  expect(await runAxe(container)).toHaveNoViolations();
});

it("checks the original job after a lost start response without resending or changing the schedule", async () => {
  const { dispatched } = serveBatch();
  const user = userEvent.setup();
  const start = vi.fn();
  const lookup = vi.fn();
  const proof = vi.fn(async () => "header.payload.signature");
  server.use(
    http.post(`${API}/recovery-plans/:id/guided-intent`, () => ok({ schema_version: 1, intent_digest: "a".repeat(64) })),
    http.post(`${API}/recovery-plans/:id/guided-start`, async ({ request }) => {
      start(await request.json());
      return HttpResponse.json({ code: 504, message: "timeout" }, { status: 504 });
    }),
    http.get(`${API}/recovery-plans/:id/guided-job`, ({ params }) => {
      lookup(params.id);
      return ok({ schema_version: 1, plan_id: params.id, job_id: null });
    }),
  );
  renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />, { ensureStepUpProof: proof });
  const node = await screen.findByLabelText(i18n.t("backupAssets.batch.fields.nodeLabel", { name: "A" }));
  await waitFor(() => expect(node).toBeEnabled());
  await user.selectOptions(node, "8");
  const root = screen.getByLabelText(i18n.t("backupAssets.batch.fields.rootLabel", { name: "A" }));
  await waitFor(() => expect(root).toBeEnabled());
  await user.selectOptions(root, "safe-root");
  await user.click(screen.getByRole("button", { name: label("check.runButton") }));
  const proceed = screen.getByRole("button", { name: label("check.proceedButton") });
  await waitFor(() => expect(proceed).toBeEnabled());
  await user.click(proceed);
  await user.click(screen.getByRole("button", { name: label("confirm.submitButton") }));
  await user.click(await screen.findByRole("button", { name: label("result.checkOutcome") }));
  await waitFor(() => expect(lookup).toHaveBeenCalledTimes(2));
  expect(lookup.mock.calls).toEqual([[points[0]!.id], [points[0]!.id]]);
  expect(proof).toHaveBeenCalledTimes(1);
  expect(start).toHaveBeenCalledTimes(1);
  expect(start).toHaveBeenCalledWith(expect.objectContaining({ start_after_restore: false }));
  expect(dispatched).not.toHaveBeenCalled();
});

async function chooseTarget(user: UserEvent, name: string, id: string) {
  const node = await screen.findByLabelText(i18n.t("backupAssets.batch.fields.nodeLabel", { name }));
  await waitFor(() => expect(node).toBeEnabled());
  await user.selectOptions(node, id);
  const root = screen.getByLabelText(i18n.t("backupAssets.batch.fields.rootLabel", { name }));
  await waitFor(() => expect(root).toBeEnabled());
  await user.selectOptions(root, "safe-root");
}

async function checkAndStart(user: UserEvent) {
  await user.click(screen.getByRole("button", { name: label("check.runButton") }));
  const proceed = screen.getByRole("button", { name: label("check.proceedButton") });
  await waitFor(() => expect(proceed).toBeEnabled());
  await user.click(proceed);
  await user.click(screen.getByRole("button", { name: label("confirm.submitButton") }));
}

async function confirmOnlyB(expectedTarget?: string) {
  const heading = await screen.findByRole("heading", { name: label("confirm.title") });
  const confirm = heading.closest("section");
  expect(confirm).not.toBeNull();
  const scope = within(confirm!);
  expect(scope.getAllByRole("article")).toHaveLength(1);
  expect(scope.getAllByRole("heading", { level: 4 }).map((item) => item.textContent?.trim())).toEqual(["B #2"]);
  expect(scope.queryByText(/#1/)).toBeNull();
  expect(scope.queryByText(/#3/)).toBeNull();
  if (expectedTarget !== undefined) {
    expect(scope.getByText(new RegExp(expectedTarget))).toBeVisible();
    expect(scope.queryByText(/target-Y/)).toBeNull();
  }
}

it.each(["expires", "dependency", "unknown", "start_unknown", "delivery_unknown"] as const)("keeps independent C running and never replays A when B is blocked (%s)", async (mode) => {
  const retarget = mode === "start_unknown" || mode === "delivery_unknown";
  const { submitted, dispatched, plans, keys, targets } = serveBatch(retarget ? "expires" : mode);
  const intents: string[] = [];
  const user = userEvent.setup();
  const starts: string[] = [];
  const canceled: string[] = [];
  const first = points[0]!.id;
  const second = points[1]!.id;
  const proof = vi.fn(async () => "header.payload.signature");
  const now = Date.now();
  const clock = vi.spyOn(Date, "now").mockReturnValue(now);
  const date = "2026-12-07T01:00:00Z";
  server.use(
    http.post(`${API}/recovery-plans/:id/guided-intent`, ({ params }) => {
      intents.push(String(params.id));
      return ok({ schema_version: 1, intent_digest: "a".repeat(64) });
    }),
    http.post(`${API}/recovery-plans/:id/guided-start`, ({ params }) => {
      starts.push(String(params.id));
      if (params.id === first && retarget) {
        clock.mockReturnValue(now + 65_000);
        if (mode === "start_unknown") return HttpResponse.json({ code: 504, message: "timeout" }, { status: 504 });
      }
      return ok({ schema_version: 1, plan_id: params.id, job_id: params.id, replay: false });
    }),
    http.get(`${API}/recovery-jobs/:id`, ({ params }) => ok({
      schema_version: 1, id: params.id, plan_id: params.id, revision: "3", target_mode: "isolated",
      ...(params.id === first && mode === "delivery_unknown" ? { state: "needs_attention", failure_category: "partial_write" } : { state: "succeeded" }),
      target_node_id: targets.get(String(params.id)), target_root_id: "safe-root", estimated_items: 3, estimated_bytes: 2048,
      progress: { total_items: 3, completed_items: 3, succeeded_items: 3, failed_items: 0, skipped_items: 0, bytes_written: 2048 },
      created_at: date, updated_at: date,
    })),
    http.get(`${API}/recovery-jobs/:id/delivery`, ({ params }) => {
      if (params.id === first && mode === "expires") clock.mockReturnValue(now + 65_000);
      const failed = params.id === first && mode === "dependency";
      const unknown = params.id === first && (mode === "unknown" || mode === "delivery_unknown");
      return ok({ schema_version: 1, job_id: params.id, phase: failed ? "failed" : unknown ? "unknown" : "succeeded",
        files_published: true, start_requested: false, destination: "restored", finished_at: date,
        ...(failed ? { failure_code: "launch_failed", database_status: "failed" } : {}),
        ...(unknown ? { failure_code: "dispatch_unknown", database_status: "unknown" } : {}),
      });
    }),
    http.get(`${API}/recovery-plan-receipts/guided/:id`, ({ params }) => ok({ schema_version: 1, kind: "guided", recovery_point_id: params.id, plan_id: params.id })),
    http.get(`${API}/recovery-plans/:id`, ({ params }) => ok({ ...plans.get(String(params.id)), state: canceled.length ? "canceled" : "preflight_ready", revision: canceled.length ? "3" : "2" })),
    http.get(`${API}/recovery-plans/:id/guided-job`, ({ params }) => ok({ schema_version: 1, plan_id: params.id, job_id: null })),
    http.get(`${API}/recovery-plans/:id/guided-preflight`, ({ params }) => ok({ schema_version: 1, plan_id: params.id, plan_revision: "2", status: "expired", remaining_ms: 0 })),
    http.post(`${API}/recovery-plans/:id/cancel`, ({ params }) => {
      canceled.push(String(params.id));
      return ok({ schema_version: 1, plan_id: params.id, state: "canceled", replay: false });
    }),
  );
  renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1, 2, 3]} onClose={vi.fn()} />, { ensureStepUpProof: proof });
  await chooseTarget(user, "A", "8");
  await chooseTarget(user, "B", retarget ? "9" : "8");
  await chooseTarget(user, "C", "9");
  await checkAndStart(user);
  await waitFor(() => expect(starts).toEqual([first, points[2]!.id]));
  expect(proof).toHaveBeenCalledTimes(2);
  expect(dispatched).not.toHaveBeenCalled();
  if (!retarget && mode !== "expires") {
    expect(screen.getByText(label(mode === "dependency" ? "result.blockedDependencyNotice" : "result.waitingNodeNotice"))).toBeVisible();
    expect(screen.queryByRole("button", { name: new RegExp(label("check.resume")) })).toBeNull();
    return;
  }
  const resume = await screen.findByRole("button", { name: `${label("check.resume")} · B` });
  await waitFor(() => expect(resume).toBeEnabled());
  const aState = mode === "start_unknown" ? i18n.t("backupAssets.guided.unknown.noJobYet")
    : mode === "delivery_unknown" ? i18n.t("backupAssets.guided.progress.failure.dispatch_unknown_database") : null;
  if (aState) expect(await screen.findByText(aState)).toBeVisible();
  await user.click(resume);
  expect(screen.queryByLabelText(label("inventory.addTaskLabel"))).toBeNull();
  for (const name of ["A", "C"]) {
    expect(screen.queryByLabelText(i18n.t("backupAssets.batch.fields.nodeLabel", { name }))).toBeNull();
    expect(screen.queryByLabelText(i18n.t("backupAssets.batch.fields.pointLabel", { name }))).toBeNull();
  }
  expect(screen.getAllByRole("checkbox", { name: label("fields.startToggle") })).toHaveLength(1);
  expect(screen.getByRole("button", { name: label("check.recheckButton") })).toBeDisabled();
  await user.click(await screen.findByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") }));
  await user.click(await screen.findByRole("button", { name: i18n.t("common.close") }));
  if (retarget) await chooseTarget(user, "B", "8");
  await user.click(screen.getByRole("button", { name: label("check.recheckButton") }));
  expect(await screen.findByText(i18n.t("backupAssets.batch.check.readySummary", { count: 1 }))).toBeVisible();
  expect(screen.queryByText(i18n.t("backupAssets.batch.check.readySummary", { count: 3 }))).toBeNull();
  const proceed = screen.getByRole("button", { name: label("check.proceedButton") });
  await waitFor(() => expect(proceed).toBeEnabled());
  await user.click(proceed);
  await confirmOnlyB("target-X");
  await user.click(screen.getByRole("button", { name: label("confirm.submitButton") }));
  if (aState) {
    expect(await screen.findByText(label("result.waitingNodeNotice"))).toBeVisible();
    expect(await screen.findByText(aState)).toBeVisible();
    expect(intents).toEqual([first, points[2]!.id]);
    expect(starts).toEqual(intents);
    expect(proof).toHaveBeenCalledTimes(2);
  } else {
    await waitFor(() => expect(starts).toEqual([first, points[2]!.id, "e".repeat(32)]));
    expect(proof).toHaveBeenCalledTimes(3);
  }
  expect(canceled).toEqual([second]);
  expect(keys[1]).toBeTruthy();
  expect(keys[3]).not.toBe(keys[1]);
  expect(submitted).toHaveBeenLastCalledWith([expect.objectContaining({ task_id: 2 })]);
});

it("ignores edits from old controls and other task IDs while only B is under review", async () => {
  serveBatch("expires");
  const now = Date.now();
  const clock = vi.spyOn(Date, "now").mockReturnValue(now);
  const auth = backupTestAuth({ ensureStepUpProof: async () => "header.payload.signature" });
  server.use(
    http.post(`${API}/recovery-plans/:id/guided-intent`, () => ok({ schema_version: 1, intent_digest: "a".repeat(64) })),
    http.post(`${API}/recovery-plans/:id/guided-start`, () => {
      clock.mockReturnValue(now + 65_000);
      return HttpResponse.json({ code: 504, message: "timeout" }, { status: 504 });
    }),
    http.get(`${API}/recovery-plans/:id/guided-job`, ({ params }) => ok({ schema_version: 1, plan_id: params.id, job_id: null })),
  );
  const { result } = renderHook(() => {
    const inventory = useRecoveryBatchPoints(true);
    return useRecoveryBatch([1, 2], inventory.tasks, inventory.pointsByTask);
  }, { wrapper: ({ children }) => <AuthContext.Provider value={auth}>{children}</AuthContext.Provider> });
  await waitFor(() => expect(result.current.rows).toHaveLength(2));
  const original = result.current;
  act(() => {
    original.updateRow(1, { targetNodeId: 8, targetRootId: "safe-root" });
    original.updateRow(2, { targetNodeId: 9, targetRootId: "safe-root" });
  });
  await act(() => result.current.runChecks());
  act(() => result.current.setStep("confirm"));
  await act(() => result.current.startBatch());
  const [a] = result.current.rows;
  expect(a).toMatchObject({ execStatus: "unknown", targetNodeId: 8 });
  act(() => result.current.resumeRow(2));
  act(() => {
    original.updateRow(1, { targetNodeId: 9 });
    result.current.setFinish(1, "compose");
    result.current.retireRowPlan(1);
    result.current.removeTask(1);
    result.current.updateRow(2, { targetNodeId: 8 });
  });
  expect(result.current.rows).toMatchObject([{ taskId: 2, targetNodeId: 8 }]);
  act(() => result.current.returnToResults());
  expect(result.current.rows[0]).toEqual(a);
});

it.each([false, true, undefined])("checks the target platform before allowing application startup (%s)", async (compatible) => {
  const { submitted } = serveBatch();
  const user = userEvent.setup();
  server.use(http.post(`${API}/recovery-plans/:id/launch-preview`, () => ok({
    schema_version: 1, compose_available: true, images_cached: false, images_bundled: true,
    ...(compatible === undefined ? {} : { platform_compatible: compatible }),
  })));
  renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />);
  await chooseTarget(user, "A", "8");
  const toggle = screen.getByRole("checkbox", { name: label("fields.startToggle") });
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: label("check.runButton") }));
  expect(await screen.findByText(i18n.t("guidedPreflight.preview.imagesFromBundle"))).toBeVisible();
  const proceed = screen.getByRole("button", { name: label("check.proceedButton") });
  if (compatible === false) {
    expect(screen.getByText(i18n.t("guidedPreflight.preview.platformIncompatible"))).toBeVisible();
    expect(toggle).toBeChecked();
    expect(proceed).toBeDisabled();
    expect(submitted).not.toHaveBeenCalled();
  } else {
    await waitFor(() => expect(proceed).toBeEnabled());
    expect(submitted).toHaveBeenCalledWith([expect.objectContaining({ start_after_restore: true, management: "compose" })]);
  }
});

it.each(["guided", "guided/launch-options"])("blocks an empty tree reported by %s without sending it for authorization", async (endpoint) => {
  const { dispatched, submitted } = serveBatch();
  const proof = vi.fn();
  const user = userEvent.setup();
  server.use(http.post(`${API}/recovery-plans/${endpoint}`, () => HttpResponse.json({
    code: 409, message: "private detail", data: { reason: { code: "empty_recovery_tree", params: {} } },
  }, { status: 409 })));
  renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />, { ensureStepUpProof: proof });
  await chooseTarget(user, "A", "8");
  await user.click(screen.getByRole("button", { name: label("check.runButton") }));
  const message = i18n.t("backupAssets.guided.error.empty_recovery_tree");
  expect(await screen.findByText(message)).toBeVisible();
  expect(screen.queryByText(/private detail/)).toBeNull();
  expect(screen.getByRole("button", { name: label("check.proceedButton") })).toBeDisabled();
  await user.click(screen.getByRole("checkbox", { name: label("fields.startToggle") }));
  expect(screen.getByText(message)).toBeVisible();
  expect(screen.getByRole("button", { name: label("check.recheckButton") })).toBeDisabled();
  expect(submitted).not.toHaveBeenCalled();
  expect(dispatched).not.toHaveBeenCalled();
  expect(proof).not.toHaveBeenCalled();
});

it("blocks the entire mixed batch when the second task would import a legacy cluster on its original node", async () => {
  const { plans, targets, dispatched } = serveBatch();
  const user = userEvent.setup();
  const proof = vi.fn();
  const start = vi.fn();
  const second = { ...points[1]!, composed_source: false, producing_node_id: 9, producing_node_name: "target-Y" };
  const submissions = vi.fn();
  server.use(
    http.get(`${API}/backup-repositories/:id/recovery-points`, () => ok({ items: [points[0], second], next_cursor: null })),
    http.post(`${API}/recovery-plans/guided/launch-options`, async ({ request }) => {
      const body = await request.json() as { recovery_point_id: string };
      return ok({ schema_version: 1, status: "supported", method: body.recovery_point_id === second.id ? "postgres_cluster" : "docker_compose" });
    }),
    http.get(`${API}/recovery-plans/:id`, ({ params }) => ok({ ...plans.get(String(params.id)), revision: "2", state: "preflight_ready" })),
    http.get(`${API}/recovery-plans/:id/guided-preflight`, ({ params }) => ok({
      schema_version: 1, plan_id: params.id, plan_revision: "2", status: "ready", remaining_ms: 600000, preflight_id: params.id,
    })),
    http.post(`${API}/recovery-batches/preflight`, async ({ request }) => {
      const { items } = await request.json() as { items: { task_id: number; plan_id: string; database_scope?: string }[] };
      submissions(items);
      return ok({ schema_version: 1, items: items.map(({ task_id, plan_id, database_scope }) => {
        const node = targets.get(plan_id);
        const blocked = plan_id === second.id && node === second.producing_node_id && database_scope === "cluster";
        return { task_id, plan_id, target_node_id: node, task_revision: "rev-1", blocked,
          issues: blocked ? [{ code: "database_scope_invalid" }] : [] };
      }) });
    }),
    http.post(`${API}/recovery-plans/:id/guided-start`, () => { start(); return HttpResponse.error(); }),
  );
  renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1, 2]} onClose={vi.fn()} />, { ensureStepUpProof: proof });
  await chooseTarget(user, "A", "8");
  await chooseTarget(user, "B", "9");
  await user.click(screen.getByRole("button", { name: label("check.runButton") }));
  const proceed = screen.getByRole("button", { name: label("check.proceedButton") });
  await waitFor(() => expect(proceed).toBeEnabled());
  await user.click(screen.getByRole("radio", { name: label("legacyCluster.import") }));
  expect(proceed).toBeDisabled();
  await user.click(screen.getByRole("button", { name: label("check.recheckButton") }));
  expect(await screen.findByText(label("issues.database_scope_invalid"))).toBeVisible();
  expect(submissions).toHaveBeenLastCalledWith([
    expect.objectContaining({ task_id: 1, start_after_restore: false }),
    expect.objectContaining({ task_id: 2, database_scope: "cluster", start_after_restore: false }),
  ]);
  expect(proceed).toBeDisabled();
  expect(screen.getByText(label("check.blockedSummary"))).toBeVisible();
  expect(dispatched).not.toHaveBeenCalled();
  expect(proof).not.toHaveBeenCalled();
  expect(start).not.toHaveBeenCalled();
});
it("lets the user correct a database scope refusal before authorization and sends the selected management mode", async () => {
  const { plans } = serveBatch();
  const id = points[0]!.id;
  const user = userEvent.setup();
  const proof = vi.fn();
  const submissions = vi.fn();
  server.use(
    http.post(`${API}/recovery-plans/:id/launch-preview`, () => ok({ schema_version: 1, compose_available: true })),
    http.get(`${API}/recovery-plans/:id`, () => ok({ ...plans.get(id), revision: "2", state: "preflight_ready" })),
    http.get(`${API}/recovery-plans/:id/guided-preflight`, () => ok({
      schema_version: 1, plan_id: id, plan_revision: "2", status: "ready", remaining_ms: 600000, preflight_id: id,
    })),
    http.post(`${API}/recovery-batches/preflight`, async ({ request }) => {
      const { items } = await request.json() as { items: { management?: string; database_scope?: string }[] };
      submissions(items);
      const blocked = items[0]?.database_scope !== "database";
      return ok({ schema_version: 1, items: [{ task_id: 1, plan_id: id, target_node_id: 8, task_revision: "rev-1",
        blocked, issues: blocked ? [{ code: "database_scope_invalid" }] : [],
      }] });
    }),
  );
  renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />, { ensureStepUpProof: proof });
  await chooseTarget(user, "A", "8");
  await user.click(screen.getByRole("checkbox", { name: label("fields.startToggle") }));
  await user.click(screen.getByRole("button", { name: label("check.runButton") }));
  expect(await screen.findByText(label("issues.database_scope_invalid"))).toBeVisible();
  const proceed = screen.getByRole("button", { name: label("check.proceedButton") });
  expect(proceed).toBeDisabled();
  await user.click(screen.getByRole("radio", { name: label("databaseScope.database") }));
  await user.click(screen.getByRole("button", { name: label("check.recheckButton") }));
  await waitFor(() => expect(proceed).toBeEnabled());
  expect(submissions).toHaveBeenLastCalledWith([expect.objectContaining({ management: "compose", database_scope: "database" })]);
  expect(proof).not.toHaveBeenCalled();
});

it("keeps a lost plan receipt bound to its original point and key after a point and machine change", async () => {
  serveBatch();
  const user = userEvent.setup();
  const create = vi.fn();
  const lookup = vi.fn();
  const older = { ...points[0]!, id: "f".repeat(32), captured_at: "2025-12-01T01:00:00Z" };
  server.use(
    http.get(`${API}/backup-repositories/:id/recovery-points`, () => ok({ items: [points[0], older], next_cursor: null })),
    http.post(`${API}/recovery-plans/guided`, ({ request }) => {
      create(request.headers.get("Idempotency-Key"));
      return HttpResponse.json({ code: 504, message: "timeout" }, { status: 504 });
    }),
    http.get(`${API}/recovery-plan-receipts/guided/:id`, ({ params, request }) => {
      lookup(params.id, request.headers.get("Idempotency-Key"));
      return HttpResponse.json({ code: 404, message: "missing" }, { status: 404 });
    }),
  );
  renderBackupSurface(<RecoveryBatchWizard initialTaskIds={[1]} onClose={vi.fn()} />);
  await chooseTarget(user, "A", "8");
  await user.click(screen.getByRole("button", { name: label("check.runButton") }));
  await waitFor(() => expect(lookup).toHaveBeenCalled());
  await user.selectOptions(screen.getByLabelText(i18n.t("backupAssets.batch.fields.pointLabel", { name: "A" })), older.id);
  await chooseTarget(user, "A", "9");
  expect(screen.getByRole("button", { name: label("check.recheckButton") })).toBeDisabled();
  expect(create).toHaveBeenCalledTimes(1);
  expect(create.mock.calls[0]![0]).toBeTruthy();
  expect(lookup).toHaveBeenLastCalledWith(points[0]!.id, create.mock.calls[0]![0]);
});

it("enforces split target fields, omits Y on joint preflight, blocks overlapping Y on unknown start, and keeps independent tasks running", async () => {
  const { plans, dispatched } = serveBatch("expires");
  const createBodies: Array<Record<string, unknown>> = [];
  const jointBodies: Array<Array<Record<string, unknown>>> = [];
  const starts: string[] = [];
  const dbTarget = { targetNodeId: 9, absoluteDestination: "/srv/app-db" };
  const proof = vi.fn(async () => "header.payload.signature");
  const auth = backupTestAuth({ ensureStepUpProof: proof });
  const now = Date.now();
  vi.spyOn(Date, "now").mockReturnValue(now);

  server.use(
    http.get(`${API}/nodes`, () => ok([
      { id: 8, name: "target-X", host: "x.local" },
      { id: 9, name: "target-Y", host: "y.local" },
      { id: 10, name: "target-Z", host: "z.local" },
    ])),
    http.post(`${API}/recovery-plans/guided`, async ({ request }) => {
      const body = await request.json() as Record<string, unknown> & {
        recovery_point_id: string;
        target_node_id: number;
        absolute_destination?: string;
        database_target?: { target_node_id: number; absolute_destination: string };
      };
      createBodies.push(body);
      const id = body.recovery_point_id;
      const plan = {
        schema_version: 1, id, state: "draft", revision: "1", repository_id: points[0]!.repository_id,
        recovery_point_id: body.recovery_point_id, target_mode: "isolated", target_node_id: body.target_node_id,
        target_root_id: "safe-root",
        ...(body.database_target ? {
          absolute_destination: body.absolute_destination,
          database_target_node_id: body.database_target.target_node_id,
          database_absolute_destination: body.database_target.absolute_destination,
        } : {}),
        conflict_policy: "fail_on_conflict", security_decision: "allow_clean", selection_digest: "a".repeat(64),
        operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64), estimated_items: 3,
        estimated_bytes: 2048, created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:00:00Z",
      };
      plans.set(id, plan);
      return ok(plan);
    }),
    http.post(`${API}/recovery-plans/:id/preflights`, ({ params }) => {
      const p = plans.get(String(params.id)) as Record<string, unknown> | undefined;
      return ok({
        schema_version: 1, plan_id: params.id, persisted: true, plan_revision: "2", eligible: true, preferred: true,
        reasons: [], preflight_id: params.id, preflight_revision: "p1", target_mode: "isolated",
        conflict_policy: "fail_on_conflict", operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64),
        ...(p?.database_target_node_id ? {
          absolute_destination: p.absolute_destination,
          database_target_node_id: p.database_target_node_id,
          database_absolute_destination: p.database_absolute_destination,
        } : {}),
        impact: { create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0, estimated_items: 3, estimated_bytes: 2048 },
        security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] },
        observed_at: "2026-12-07T01:00:01Z", expires_at: "2026-12-07T01:05:01Z",
      });
    }),
    http.post(`${API}/recovery-plans/:id/launch-preview`, () => ok({
      schema_version: 1, compose_available: true, ports_available: true, platform_compatible: true, application_ports: [], application_bridge_services: [],
    })),
    http.post(`${API}/recovery-batches/preflight`, async ({ request }) => {
      const { items } = await request.json() as { items: Array<Record<string, unknown> & { task_id: number; plan_id: string }> };
      jointBodies.push(items);
      return ok({
        schema_version: 1,
        items: items.map(({ task_id, plan_id }) => {
          const p = plans.get(plan_id) as Record<string, unknown>;
          return {
            task_id,
            plan_id,
            target_node_id: p.target_node_id,
            ...(p.database_target_node_id ? { database_target_node_id: p.database_target_node_id } : {}),
            task_revision: "rev-1",
            blocked: false,
            issues: [],
          };
        }),
      });
    }),
    http.post(`${API}/recovery-plans/:id/guided-intent`, () => ok({ schema_version: 1, intent_digest: "a".repeat(64) })),
    http.post(`${API}/recovery-plans/:id/guided-start`, ({ params }) => {
      starts.push(String(params.id));
      if (params.id === points[0]!.id) {
        return HttpResponse.json({ code: 504, message: "timeout" }, { status: 504 });
      }
      return ok({ schema_version: 1, plan_id: params.id, job_id: params.id, replay: false });
    }),
    http.get(`${API}/recovery-plans/:id/guided-job`, ({ params }) => ok({ schema_version: 1, plan_id: params.id, job_id: null })),
  );

  const { result } = renderHook(() => {
    const inventory = useRecoveryBatchPoints(true);
    return useRecoveryBatch([1, 2, 3], inventory.tasks, inventory.pointsByTask);
  }, { wrapper: ({ children }) => <AuthContext.Provider value={auth}>{children}</AuthContext.Provider> });

  await waitFor(() => expect(result.current.rows).toHaveLength(3));
  act(() => {
    result.current.updateRow(1, { targetNodeId: 8, absoluteDestination: "/srv/app", databaseTarget: dbTarget });
    result.current.updateRow(2, { targetNodeId: 9, targetRootId: "safe-root" });
    result.current.updateRow(3, { targetNodeId: 10, targetRootId: "safe-root" });
  });

  // Forced Compose + database + start + path mode while split is enabled.
  expect(result.current.rows[0]).toMatchObject({
    byPath: true, targetRootId: "", startAfterRestore: true, finish: "compose", databaseScope: "database",
  });
  act(() => {
    result.current.setFinish(1, "files");
    result.current.setDatabaseScope(1, null);
    result.current.updateRow(1, { startAfterRestore: false });
  });
  expect(result.current.rows[0]).toMatchObject({
    startAfterRestore: true, finish: "compose", databaseScope: "database",
  });

  // Unchecking split clears forced start and database import.
  act(() => {
    result.current.updateRow(1, { databaseTarget: undefined });
  });
  expect(result.current.rows[0]).toMatchObject({
    databaseTarget: undefined, startAfterRestore: false, finish: "files", databaseScope: null,
  });

  // Re-enable split and run checks + start.
  act(() => {
    result.current.updateRow(1, { absoluteDestination: "/srv/app", databaseTarget: dbTarget });
  });
  await act(() => result.current.runChecks());
  expect(result.current.batchStatus).toBe("ready");
  expect(createBodies[0]).toMatchObject({
    target_node_id: 8,
    absolute_destination: "/srv/app",
    database_target: { target_node_id: 9, absolute_destination: "/srv/app-db" },
  });
  expect(jointBodies[0]![0]).not.toHaveProperty("database_target");
  expect(jointBodies[0]![0]).not.toHaveProperty("database_target_node_id");
  expect(jointBodies[0]![0]).toMatchObject({ management: "compose", database_scope: "database", start_after_restore: true });

  // Follow-up create is blocked on split rows.
  act(() => {
    result.current.setFollowupChoice(1, "create");
  });
  expect(result.current.rows[0]!.followupChoice).toBe("restore_only");

  act(() => result.current.setStep("confirm"));
  await act(() => result.current.startBatch());

  // Task A (X=8, Y=9) is unknown -> Task B (X=9) overlaps A's Y and must stop; Task C (X=10) still runs.
  expect(starts).toEqual([points[0]!.id, points[2]!.id]);
  expect(result.current.rows.map((r) => r.execStatus)).toEqual(["unknown", "waiting_node", "accepted"]);
  expect(JSON.stringify(Object.values(window.sessionStorage))).not.toContain("/srv/app-db");
  expect(dispatched).not.toHaveBeenCalled();
});

it.each(["succeeded", "unknown", "failed"] as const)("waits across unpublished split receipts and handles a dependency ending in %s", async (outcome) => {
  let deliveryReads = 0;
  const { plans } = serveBatch("expires");
  const dbTarget = { targetNodeId: 9, absoluteDestination: "/srv/app-db" };
  const proof = vi.fn(async () => "header.payload.signature");
  const auth = backupTestAuth({ ensureStepUpProof: proof });
  const starts: string[] = [];
  const date = "2026-12-07T01:00:00Z";
  let jointMode: "blocked_no_y" | "ready" = "blocked_no_y";

  server.use(
    http.get(`${API}/nodes`, () => ok([
      { id: 8, name: "target-X", host: "x.local" },
      { id: 9, name: "target-Y", host: "y.local" },
    ])),
    http.post(`${API}/recovery-plans/guided`, async ({ request }) => {
      const body = await request.json() as {
        recovery_point_id: string;
        target_node_id: number;
        absolute_destination?: string;
        database_target?: { target_node_id: number; absolute_destination: string };
      };
      const id = body.recovery_point_id;
      const plan = {
        schema_version: 1, id, state: "draft", revision: "1", repository_id: points[0]!.repository_id,
        recovery_point_id: body.recovery_point_id, target_mode: "isolated", target_node_id: body.target_node_id,
        target_root_id: "safe-root",
        ...(body.database_target ? {
          absolute_destination: body.absolute_destination,
          database_target_node_id: body.database_target.target_node_id,
          database_absolute_destination: body.database_target.absolute_destination,
        } : {}),
        conflict_policy: "fail_on_conflict", security_decision: "allow_clean", selection_digest: "a".repeat(64),
        operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64), estimated_items: 3,
        estimated_bytes: 2048, created_at: date, updated_at: date,
      };
      plans.set(id, plan);
      return ok(plan);
    }),
    http.get(`${API}/recovery-plans/:id`, ({ params }) => {
      const p = plans.get(String(params.id)) as Record<string, unknown>;
      return ok({ ...p, state: "preflight_ready", revision: "2" });
    }),
    http.get(`${API}/recovery-plans/:id/guided-preflight`, ({ params }) => {
      const p = plans.get(String(params.id)) as Record<string, unknown>;
      return ok({
        schema_version: 1, plan_id: params.id, plan_revision: "2", status: "ready",
        remaining_ms: 600_000, preflight_id: params.id,
        ...(p.database_target_node_id ? {
          absolute_destination: p.absolute_destination,
          database_target_node_id: p.database_target_node_id,
          database_absolute_destination: p.database_absolute_destination,
        } : {}),
      });
    }),
    http.post(`${API}/recovery-plans/:id/preflights`, ({ params }) => {
      const p = plans.get(String(params.id)) as Record<string, unknown>;
      return ok({
        schema_version: 1, plan_id: params.id, persisted: true, plan_revision: "2", eligible: true, preferred: true,
        reasons: [], preflight_id: params.id, preflight_revision: "p1", target_mode: "isolated",
        conflict_policy: "fail_on_conflict", operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64),
        ...(p.database_target_node_id ? {
          absolute_destination: p.absolute_destination,
          database_target_node_id: p.database_target_node_id,
          database_absolute_destination: p.database_absolute_destination,
        } : {}),
        impact: { create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0, estimated_items: 3, estimated_bytes: 2048 },
        security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] },
        observed_at: "2026-12-07T01:00:01Z", expires_at: "2026-12-07T01:05:01Z",
      });
    }),
    http.post(`${API}/recovery-plans/:id/launch-preview`, () => ok({
      schema_version: 1, compose_available: true, ports_available: true, platform_compatible: true, application_ports: [], application_bridge_services: [],
    })),
    http.post(`${API}/recovery-batches/preflight`, async ({ request }) => {
      const { items } = await request.json() as { items: Array<{ task_id: number; plan_id: string }> };
      return ok({
        schema_version: 1,
        items: items.map(({ task_id, plan_id }) => {
          const p = plans.get(plan_id) as Record<string, unknown>;
          if (jointMode === "blocked_no_y" && task_id === 1) {
            return {
              task_id, plan_id, target_node_id: p.target_node_id, task_revision: "rev-1",
              blocked: true, issues: [{ code: "database_target_unavailable" }],
            };
          }
          return {
            task_id, plan_id, target_node_id: p.target_node_id,
            ...(p.database_target_node_id ? { database_target_node_id: p.database_target_node_id } : {}),
            task_revision: "rev-1",
            blocked: false,
            issues: task_id === 2 ? [{ code: "dependency_selected", task_id: 1 }] : [],
          };
        }),
      });
    }),
    http.post(`${API}/recovery-plans/:id/guided-intent`, () => ok({ schema_version: 1, intent_digest: "a".repeat(64) })),
    http.post(`${API}/recovery-plans/:id/guided-start`, ({ params }) => {
      starts.push(String(params.id));
      return ok({ schema_version: 1, plan_id: params.id, job_id: params.id, replay: false });
    }),
    http.get(`${API}/recovery-jobs/:id`, ({ params }) => ok({
      schema_version: 1, id: params.id, plan_id: params.id, revision: "3", target_mode: "isolated",
      state: "running", target_node_id: 8, target_root_id: "safe-root", estimated_items: 3, estimated_bytes: 2048,
      progress: { total_items: 3, completed_items: 0, succeeded_items: 0, failed_items: 0, skipped_items: 0, bytes_written: 0,
        transfer_total_bytes: 3072, transfer_confirmed_bytes: 0 },
      created_at: date, updated_at: date,
    })),
    http.get(`${API}/recovery-jobs/:id/delivery`, ({ params }) => {
      deliveryReads++;
      const complete = deliveryReads === 3;
      const published = complete && outcome === "succeeded";
      return ok({
        schema_version: 1, job_id: params.id, phase: complete ? outcome : "awaiting_files", files_published: published,
        database_target_node_id: 9, database_absolute_destination: "/srv/app-db", absolute_destination: "/srv/app",
        database_files_published: published, database_phase: complete ? outcome : "awaiting_files", database_connection_verified: published,
        database_status: published ? "imported" : complete ? outcome : "pending", business_status: "unverified",
        fidelity_limited: false, start_requested: true, destination: "app", recheck_available: false,
        ...(deliveryReads === 2 ? { progress: { stage: "uploading", item_index: 1, item_bytes: 1024, transferred_bytes: 512,
          transfer_confirmed_bytes: 0, started_at: date, updated_at: date, deadline_at: "2026-12-07T01:30:00Z" } } : {}),
        ...(complete ? { app_started: published, finished_at: date } : {}),
        ...(complete && !published ? { failure_code: outcome === "unknown" ? "dispatch_unknown" : "launch_failed" } : {}),
      });
    }),
  );

  const { result } = renderHook(() => {
    const inventory = useRecoveryBatchPoints(true);
    return useRecoveryBatch([1, 2], inventory.tasks, inventory.pointsByTask);
  }, { wrapper: ({ children }) => <AuthContext.Provider value={auth}>{children}</AuthContext.Provider> });

  await waitFor(() => expect(result.current.rows).toHaveLength(2));
  act(() => {
    result.current.updateRow(1, { targetNodeId: 8, absoluteDestination: "/srv/app", databaseTarget: dbTarget });
    result.current.updateRow(2, { targetNodeId: 9, targetRootId: "safe-root" });
  });

  // Blocked row without Y ID is accepted as consistent and stays blocked.
  await act(() => result.current.runChecks());
  expect(result.current.batchStatus).toBe("blocked");
  expect(result.current.canProceedToConfirm).toBe(false);
  expect(result.current.rows[0]!.batchResult?.issues).toEqual([{ code: "database_target_unavailable" }]);

  // The first two reads are ordinary waiting and upload. Neither can release B or end the poll.
  jointMode = "ready";
  await act(() => result.current.runChecks());
  expect(result.current.batchStatus).toBe("ready");
  act(() => result.current.setStep("confirm"));
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    await act(async () => {
      const execution = result.current.startBatch();
      for (const read of [1, 2]) {
        await vi.waitFor(() => expect(deliveryReads).toBe(read));
        expect(starts).toEqual([points[0]!.id]);
        expect(proof).toHaveBeenCalledTimes(1);
        await vi.advanceTimersByTimeAsync(3_000);
      }
      await execution;
    });
    expect(deliveryReads).toBe(3);
    expect(starts).toEqual(outcome === "succeeded" ? [points[0]!.id, points[1]!.id] : [points[0]!.id]);
    expect(result.current.rows[1]!.execStatus).toBe(outcome === "succeeded" ? "accepted" : "blocked_dependency");
  } finally {
    vi.useRealTimers();
  }
});
