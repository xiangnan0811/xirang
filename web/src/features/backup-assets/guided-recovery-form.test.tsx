import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, describe, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import type * as CoreModule from "@/lib/api/core";
import { bumpAuthSessionGeneration, RECOVERY_PLAN_REQUESTS_KEY, type RequestOptions } from "@/lib/api/core";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { server } from "@/test/mocks/server";

import { renderBackupSurface as render } from "./__tests__/test-utils";
import { PlanReceipt } from "./plan-receipt";
import { beginPlanCancellation, forgetPlan, pendingPlan, rememberPlan } from "./recovery-plan-requests";
import { GuidedRecoveryForm, type GuidedRecoveryFormProps } from "./guided-recovery-form";
import type { GuidedFinish } from "./use-guided-recovery-start";

const { requestSpy } = vi.hoisted(() => ({ requestSpy: vi.fn() }));
vi.mock("@/lib/api/core", async (importOriginal) => {
  const actual = await importOriginal<typeof CoreModule>();
  return {
    ...actual,
    request: (path: string, options?: RequestOptions) => {
      requestSpy(path, options);
      return actual.request(path, options);
    },
  };
});

const API = "/api/v1";
const repositoryId = "2".repeat(32);
const recoveryPointId = "3".repeat(32);
const generationId = "4".repeat(32);
const planId = "1".repeat(32);
const preflightId = "5".repeat(32);
const jobId = "6".repeat(32);
const intentDigest = "8".repeat(64);
const proof = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl";

const ok = (data: unknown, status = 200) => HttpResponse.json({ code: status, message: "ok", data }, { status });
const failure = (status: number) => HttpResponse.json({ code: status, message: "failed" }, { status });

function rawPlan(revision = "1", targetRootId = "safe-root") {
  return {
    schema_version: 1, id: planId, state: "draft", revision, repository_id: repositoryId,
    recovery_point_id: recoveryPointId, target_mode: "isolated", target_node_id: 9, target_root_id: targetRootId,
    conflict_policy: "fail_on_conflict", security_decision: "allow_clean", selection_digest: "a".repeat(64),
    operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64), estimated_items: 3,
    estimated_bytes: 2048, created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:00:00Z",
  };
}

function rawPreflight(overrides: Record<string, unknown> = {}) {
  return {
    schema_version: 1, plan_id: planId, persisted: true, plan_revision: "2", eligible: true, preferred: true,
    reasons: [], preflight_id: preflightId, preflight_revision: "p1", target_mode: "isolated",
    conflict_policy: "fail_on_conflict", operation_set_digest: "b".repeat(64), delete_set_digest: "c".repeat(64),
    impact: { create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0, estimated_items: 3, estimated_bytes: 2048 },
    security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] },
    observed_at: "2026-12-07T01:00:01Z", expires_at: "2026-12-07T01:05:01Z",
    ...overrides,
  };
}

interface WireCall {
  name: string;
  body: unknown;
  idempotencyKey: string | null;
  stepUp: string | null;
}

interface WireOptions {
  launch?: Record<string, unknown> | (() => Response);
  /** Answers the launch preview; defaults to a target without Compose v2 and no further facts. */
  preview?: Record<string, unknown> | (() => Response);
  /** Nodes offered as targets; defaults to one node, 9. */
  nodes?: Array<{ id: number; name: string }>;
  /** Registered roots answered per node ID; defaults to one root on every node. */
  roots?: (nodeId: number) => Response;
  planRootId?: string;
  /** Answers plan creation; returning nothing falls back to the created plan. */
  create?: () => Response | undefined;
  preflight?: () => Response;
  start?: () => Response | Promise<Response>;
  guidedJob?: Array<() => Response>;
}

/** Serves the real guided wire through MSW and records every request in arrival order. */
function serveWire(log: string[], options: WireOptions = {}) {
  const calls: WireCall[] = [];
  const record = async (name: string, request: Request) => {
    const text = await request.text();
    log.push(name);
    calls.push({
      name, body: text ? JSON.parse(text) : undefined,
      idempotencyKey: request.headers.get("idempotency-key"), stepUp: request.headers.get("x-xirang-step-up"),
    });
  };
  const lookups = [...(options.guidedJob ?? [])];
  let checked = false;
  server.use(
    http.get(`${API}/recovery-plans/${planId}`, () => ok({
      ...rawPlan(checked ? "2" : "1", options.planRootId), state: checked ? "preflight_ready" : "draft",
    })),
    http.get(`${API}/recovery-plans/${planId}/guided-preflight`, () => ok({
      schema_version: 1, plan_id: planId, plan_revision: checked ? "2" : "1", remaining_ms: 60_000,
      ...(checked ? { status: "ready", preflight_id: preflightId } : { status: "draft" }),
    })),
    http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, () => failure(404)),
    http.get(`${API}/nodes`, () => ok((options.nodes ?? [{ id: 9, name: "nas-east" }])
      .map((node) => ({ ...node, host: `10.0.0.${node.id}` })))),
    http.get(`${API}/settings/backup-assets/recovery/target-roots`, ({ request }) => {
      const nodeId = Number(new URL(request.url).searchParams.get("node_id"));
      return options.roots?.(nodeId) ?? ok({
        schema_version: 1, items: [{ node_id: nodeId, root_id: "safe-root", safe_label: "Restore staging" }],
      });
    }),
    http.post(`${API}/recovery-plans/guided/launch-options`, async ({ request }) => {
      await record("launch-options", request);
      if (typeof options.launch === "function") return options.launch();
      return ok(options.launch ?? { schema_version: 1, status: "supported", method: "docker_compose" });
    }),
    http.post(`${API}/recovery-plans/guided`, async ({ request }) => {
      await record("create", request);
      return options.create?.() ?? ok(rawPlan("1", options.planRootId), 201);
    }),
    http.post(`${API}/recovery-plans/:id/preflights`, async ({ request }) => {
      await record("preflight", request);
      const response = options.preflight?.() ?? ok(rawPreflight());
      checked = response.ok && (await response.clone().json()).data?.persisted === true;
      return response;
    }),
    http.post(`${API}/recovery-plans/:id/launch-preview`, async ({ request }) => {
      await record("launch-preview", request);
      if (typeof options.preview === "function") return options.preview();
      return ok(options.preview ?? { schema_version: 1, compose_available: false });
    }),
    http.post(`${API}/recovery-plans/:id/guided-intent`, async ({ request }) => {
      await record("intent", request);
      return ok({ schema_version: 1, intent_digest: intentDigest });
    }),
    http.post(`${API}/recovery-plans/:id/guided-start`, async ({ request }) => {
      await record("start", request);
      return (await options.start?.()) ?? ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 202);
    }),
    http.get(`${API}/recovery-plans/:id/guided-job`, async ({ request }) => {
      await record("guided-job", request);
      return lookups.shift()?.() ?? ok({ schema_version: 1, plan_id: planId, job_id: null });
    }),
  );
  return calls;
}

type DispatchProps = Pick<GuidedRecoveryFormProps, "entryNames" | "sourceOnlyNodeId" | "onBeforeDispatch" | "onDispatchRejected" | "onCancel">;

function renderForm(log: string[], entryIds?: string[], dispatch: DispatchProps = {}) {
  const onRouteChange = vi.fn();
  const ensureStepUpProof = vi.fn(async () => {
    log.push("proof");
    return proof;
  });
  const view = render(
    <GuidedRecoveryForm
      repositoryId={repositoryId}
      recoveryPointId={recoveryPointId}
      generationId={generationId}
      recoveryPointLabel="Nightly 2026-12-06"
      entryIds={entryIds}
      onRouteChange={onRouteChange}
      {...dispatch}
    />,
    { ensureStepUpProof },
  );
  return { onRouteChange, ensureStepUpProof, unmount: view.unmount };
}

const checkLabel = () => i18n.t("guidedPreflight.form.submitCheck");
const confirmLabel = (start: boolean) =>
  i18n.t(start ? "backupAssets.guided.form.submitStart" : "backupAssets.guided.form.submitFiles");
const finishLabel = (finish: GuidedFinish) => i18n.t(`guidedPreflight.finish.${finish}`);
const reviewRegion = () => screen.findByRole("region", { name: i18n.t("guidedPreflight.review.title") });

async function readyToCheck() {
  const button = await screen.findByRole("button", { name: checkLabel() });
  await waitFor(() => expect(button).toBeEnabled());
  return button;
}

/** Chooses how the shown review finishes, then sends its confirmation. */
async function confirmReview(user: UserEvent, finish: GuidedFinish = "engine") {
  await user.click(await screen.findByRole("radio", { name: finishLabel(finish) }));
  const confirm = screen.getByRole("button", { name: confirmLabel(finish !== "files") });
  await waitFor(() => expect(confirm).toBeEnabled());
  await user.click(confirm);
}

async function checkAndConfirm(user: UserEvent, finish?: GuidedFinish) {
  await user.click(await readyToCheck());
  await confirmReview(user, finish);
}

describe("GuidedRecoveryForm", () => {
  afterEach(() => {
    // Unsubscribe the form and receipt before invalidating pending plans.
    cleanup();
    bumpAuthSessionGeneration();
  });

  it("does not fetch a plan or publish its handle when auth changes A-B-A during lookup", async () => {
    const item = rememberPlan(1, "guided", "original-key-for-guided-plan", {
      repositoryId, recoveryPointId, catalogGenerationId: generationId,
    });
    let release!: () => void;
    let received!: () => void;
    const response = new Promise<void>((resolve) => { release = resolve; });
    const request = new Promise<void>((resolve) => { received = resolve; });
    const requests: string[] = [];
    server.use(
      http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, async () => {
        received();
        await response;
        return ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId });
      }),
      http.get(`${API}/recovery-plans/${planId}`, () => { requests.push(planId); return ok(rawPlan()); }),
    );
    render(<PlanReceipt item={item} onResume={vi.fn()} />);
    await request;
    await act(async () => { bumpAuthSessionGeneration(); bumpAuthSessionGeneration(); release(); });
    expect(await screen.findByText(i18n.t("backupAssets.recovery.receipt.gone"))).toBeVisible();
    expect(requests).toEqual([]);
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
  });

  it("offers no way on for a draft plan where the restore form cannot open", async () => {
    const item = rememberPlan(1, "guided", "original-key-for-guided-plan", {
      repositoryId, recoveryPointId, catalogGenerationId: generationId,
    });
    serveWire([]);
    server.use(http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, () =>
      ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId })));
    render(<PlanReceipt item={item} />);

    expect(await screen.findByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") })).toBeEnabled();
    expect(screen.queryByRole("button", { name: i18n.t("backupAssets.recovery.receipt.continue") })).not.toBeInTheDocument();
  });

  it("requires both a retired guided plan and a confirmed empty job read before releasing it", async () => {
    const item = rememberPlan(1, "guided", "original-key-for-guided-plan", {
      repositoryId, recoveryPointId, catalogGenerationId: generationId,
    });
    let confirmed = false;
    server.use(
      http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, () =>
        ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId })),
      http.get(`${API}/recovery-plans/${planId}`, () => ok({ ...rawPlan(), state: "expired" })),
      http.get(`${API}/recovery-plans/${planId}/guided-job`, () =>
        confirmed ? ok({ schema_version: 1, plan_id: planId, job_id: null }) : failure(503)),
    );
    const user = userEvent.setup();
    render(<PlanReceipt item={item} onResume={vi.fn()} />);
    await screen.findByText(i18n.t("backupAssets.recovery.planningUnknown.body"));
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toContain(item.key);
    confirmed = true;
    await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.recovery.receipt.check") }));
    await user.click(await screen.findByRole("button", { name: i18n.t("common.close") }));
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
  });

  it.each(["canceled", "execution wins", "unknown", "revision changes"])("retires only the expired draft after exact reconciliation (%s)", async (outcome) => {
    const item = rememberPlan(1, "guided", "original-key-for-guided-plan", {
      repositoryId, recoveryPointId, catalogGenerationId: generationId,
    });
    const log: string[] = [];
    let state = "draft";
    let revision = "1";
    let found = false;
    const cancellations: unknown[] = [];
    serveWire(log);
    server.use(
      http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, () =>
        ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId })),
      http.get(`${API}/recovery-plans/${planId}`, () => ok({ ...rawPlan(revision), state })),
      http.get(`${API}/recovery-plans/${planId}/guided-preflight`, () =>
        ok({ schema_version: 1, plan_id: planId, plan_revision: revision, status: "expired", remaining_ms: 0 })),
      http.get(`${API}/recovery-plans/${planId}/guided-job`, () =>
        ok({ schema_version: 1, plan_id: planId, job_id: found ? jobId : null })),
      http.post(`${API}/recovery-plans/${planId}/cancel`, async ({ request }) => {
        cancellations.push(await request.json());
        if (outcome === "canceled") state = "canceled";
        if (outcome === "execution wins") { state = "executed"; found = true; }
        return outcome === "execution wins" ? failure(409) : HttpResponse.error();
      }),
    );
    const user = userEvent.setup();
    renderForm(log);
    await screen.findByText(i18n.t("backupAssets.recovery.receipt.expired"));
    if (outcome === "revision changes") revision = "2";
    await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") }));
    if (outcome === "canceled") {
      await screen.findByText(i18n.t("backupAssets.recovery.receipt.retired"));
      await user.click(screen.getByRole("button", { name: i18n.t("common.close") }));
    } else if (outcome === "execution wins") {
      await user.click(await screen.findByRole("button", { name: i18n.t("backupAssets.recovery.receipt.continue") }));
    } else {
      await screen.findByText(i18n.t(outcome === "revision changes"
        ? "backupAssets.recovery.receipt.retireNotSent" : "backupAssets.recovery.receipt.retireUnknown"));
    }
    expect(cancellations).toEqual(outcome === "revision changes" ? [] : [{ schema_version: 1, expected_revision: "1" }]);
    expect(log).not.toContain("preflight");
    expect(log).not.toContain("create");
    expect(log).not.toContain("start");
    if (outcome === "unknown" || outcome === "revision changes") {
      expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toContain(item.key);
    } else expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
  });

  it.each(["target", "revision", "security"])("does not resume a ready check with an inconsistent %s", async (change) => {
    const log: string[] = [];
    serveWire(log);
    const user = userEvent.setup();
    const view = renderForm(log);
    await user.click(await readyToCheck());
    await reviewRegion();
    await user.click(screen.getByRole("button", { name: i18n.t("guidedPreflight.review.edit") }));
    server.use(
      http.get(`${API}/recovery-plans/${planId}`, () => ok({ ...rawPlan("2"), state: "preflight_ready",
        target_node_id: change === "target" ? 12 : 9, security_decision: change === "security" ? "block" : "allow_clean" })),
      http.get(`${API}/recovery-plans/${planId}/guided-preflight`, () => ok({ schema_version: 1,
        plan_id: planId, plan_revision: change === "revision" ? "3" : "2", remaining_ms: 50_000,
        status: "ready", preflight_id: preflightId })),
    );
    await user.click(await readyToCheck());
    await screen.findByText(i18n.t("backupAssets.recovery.planningUnknown.body"));
    expect(view.ensureStepUpProof).not.toHaveBeenCalled();
    expect(log).toEqual(["launch-options", "create", "preflight", "launch-preview"]);
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toContain(recoveryPointId);
  });

  it("retains a blocked draft through reopening and a successful review until the job is confirmed", async () => {
    const log: string[] = [];
    const user = userEvent.setup();
    let blocked = true;
    const calls = serveWire(log, { preflight: () => blocked ? ok({
      schema_version: 1, plan_id: planId, persisted: false, eligible: false, preferred: false,
      reasons: ["mount_invalid"], impact: rawPreflight().impact, security: rawPreflight().security,
    }) : ok(rawPreflight()) });
    server.use(http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, () =>
      ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId })));
    const first = renderForm(log);
    await user.click(await readyToCheck());
    await screen.findByText(i18n.t("backupAssets.recovery.preflight.reasons.mount_invalid"));
    const key = calls.find((call) => call.name === "create")!.idempotencyKey!;
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toContain(key);
    first.unmount();
    blocked = false;
    for (const confirm of [false, true]) {
      const next = renderForm(log);
      await user.click(await screen.findByRole("button", { name: i18n.t("backupAssets.recovery.receipt.continue") }));
      await user.type(await screen.findByLabelText(i18n.t("backupAssets.guided.form.directory")), "original");
      expect(screen.getByLabelText(i18n.t("backupAssets.recovery.target.node"))).toBeDisabled();
      await user.click(await readyToCheck());
      await reviewRegion();
      expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toContain(key);
      expect(next.ensureStepUpProof).not.toHaveBeenCalled();
      if (confirm) {
        await confirmReview(user);
        await waitFor(() => expect(next.onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
        expect(next.ensureStepUpProof).toHaveBeenCalledTimes(1);
      }
      next.unmount();
    }
    expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
    expect(log.filter((name) => name === "create")).toHaveLength(1);
    expect(log.filter((name) => name === "preflight")).toHaveLength(2);
    expect(log.filter((name) => name === "start")).toHaveLength(1);
    expect(calls.find((call) => call.name === "start")?.body).toMatchObject({ expected_plan_revision: "2", preflight_id: preflightId });
  });

  it("keeps a lost direct-path request scoped to its original selected entries after reopening", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    const calls = serveWire(log, { roots: () => ok({ schema_version: 1, items: [] }), create: () => failure(408) });
    const entry = "8".repeat(64);
    const view = renderForm(log, [entry]);
    await user.type(await screen.findByLabelText(i18n.t("backupAssets.guided.form.path")), "/private/sample-name");
    await user.click(await readyToCheck());
    await screen.findByText(i18n.t("backupAssets.recovery.planningUnknown.body"));
    const stored = sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)!;
    expect(stored).not.toMatch(/private|sample-name|token|proof|rootId/);
    view.unmount();
    const key = calls.find((call) => call.name === "create")!.idempotencyKey;
    const keys: Array<string | null> = [];
    server.use(
      http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, ({ request }) => {
        keys.push(request.headers.get("Idempotency-Key"));
        return ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId });
      }),
      http.get(`${API}/recovery-plans/${planId}`, () => ok(rawPlan("1", "guided-" + "a".repeat(25)))),
    );
    renderForm(log);
    await user.click(await screen.findByRole("button", { name: i18n.t("backupAssets.recovery.receipt.continue") }));
    expect(keys).toEqual([key]);
    const leaf = await screen.findByLabelText(i18n.t("backupAssets.guided.form.directory"));
    expect(leaf).toHaveValue("");
    await user.type(leaf, "sample-name");
    await user.click(await readyToCheck());
    await reviewRegion();
    expect(calls.filter((call) => call.name === "launch-options").at(-1)?.body).toMatchObject({ entry_ids: [entry] });
    expect(log.filter((name) => name === "create")).toHaveLength(1);
    expect(log).not.toContain("start");
  });

  it("checks and reviews before anything is authorized, then sends a files-only choice with one bound proof", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    const calls = serveWire(log);
    const { onRouteChange, ensureStepUpProof } = renderForm(log);

    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    const directory = await screen.findByLabelText(i18n.t("backupAssets.guided.form.directory"));
    await user.clear(directory);
    await user.type(directory, "apps/kuma-restored");

    await user.click(await readyToCheck());

    const review = await reviewRegion();
    expect(log).toEqual(["launch-options", "create", "preflight", "launch-preview"]);
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(onRouteChange).not.toHaveBeenCalled();
    // Engine is the default; Compose is not offered by a target without it.
    expect(screen.getByRole("radio", { name: finishLabel("engine") })).toBeChecked();
    expect(screen.queryByRole("radio", { name: finishLabel("compose") })).not.toBeInTheDocument();
    expect(review).toHaveTextContent("Restore staging / apps/kuma-restored");
    expect(screen.getByRole("textbox", { name: i18n.t("backupAssets.guided.form.directory") })).toBeDisabled();

    await confirmReview(user, "files");

    await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
    expect(onRouteChange).toHaveBeenCalledTimes(1);
    expect(log).toEqual(["launch-options", "create", "preflight", "launch-preview", "intent", "proof", "start"]);
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    expect(ensureStepUpProof).toHaveBeenCalledWith(STEP_UP_ACTIONS.assetGuidedRecover, {
      intentDigest, signal: expect.any(AbortSignal), returnFocus: expect.any(HTMLElement),
    });

    const create = calls.find((call) => call.name === "create")!;
    expect(create.body).toEqual({
      schema_version: 1, repository_id: repositoryId, recovery_point_id: recoveryPointId,
      catalog_generation_id: generationId, target_node_id: 9, target_root_id: "safe-root",
    });
    const intent = calls.find((call) => call.name === "intent")!;
    const start = calls.find((call) => call.name === "start")!;
    expect(intent.body).toEqual({
      schema_version: 1, expected_plan_revision: "2", preflight_id: preflightId,
      destination: "apps/kuma-restored", start_after_restore: false,
    });
    expect(start.body).toEqual(intent.body);
    expect(start.idempotencyKey).toBe(intent.idempotencyKey);
    expect(intent.stepUp).toBeNull();
    expect(start.stepUp).toBe(proof);
    expect(await screen.findByText(i18n.t("backupAssets.guided.accepted"))).toBeInTheDocument();
  });

  it("offers files only for an unrecognized selection and sends the chosen subset", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    const entryId = "7".repeat(64);
    const calls = serveWire(log, { launch: { schema_version: 1, status: "unrecognized" } });
    renderForm(log, [entryId]);

    expect(await screen.findByText(i18n.t("backupAssets.guided.launch.filesOnly"))).toBeInTheDocument();
    await user.click(await readyToCheck());
    await reviewRegion();
    expect(screen.getAllByRole("radio").map((radio) => radio.getAttribute("value"))).toEqual(["files"]);
    expect(screen.getByText(i18n.t("guidedPreflight.preview.skipped"))).toBeInTheDocument();
    await confirmReview(user, "files");

    await waitFor(() => expect(log).toContain("start"));
    expect(log).not.toContain("launch-preview");
    expect(calls.find((call) => call.name === "launch-options")!.body).toMatchObject({ entry_ids: [entryId] });
    expect(calls.find((call) => call.name === "create")!.body).toMatchObject({ entry_ids: [entryId] });
    expect(calls.find((call) => call.name === "start")!.body).toMatchObject({ start_after_restore: false });
  });

  it("names the selected entries before and in the review, and says that nothing is overwritten", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    const known = "7".repeat(64);
    const calls = serveWire(log);
    renderForm(log, [known, "8".repeat(64)], {
      entryNames: new Map([[known, "kuma.db"], ["9".repeat(64), "not-selected.txt"]]),
    });

    const names = await screen.findByRole("list", { name: i18n.t("guidedPreflight.review.selectedNames") });
    expect(names).toHaveTextContent("kuma.db");
    expect(names).toHaveTextContent(i18n.t("guidedPreflight.review.moreNames", { count: 1 }));
    expect(screen.queryByText("not-selected.txt")).not.toBeInTheDocument();

    await user.click(await readyToCheck());
    const review = await reviewRegion();
    expect(within(review).getByText("kuma.db")).toBeInTheDocument();
    expect(screen.getAllByText("kuma.db")).toHaveLength(1);
    expect(within(review).getByText(i18n.t("guidedPreflight.review.newFolderOnly"))).toBeInTheDocument();
    expect(JSON.stringify(calls)).not.toContain("kuma.db");
    expect(JSON.stringify({ ...sessionStorage })).not.toContain("kuma.db");
  });

  it("stops at a preflight denial before any intent, proof or Start", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    serveWire(log, {
      preflight: () => ok(rawPreflight({ eligible: false, preferred: false, reasons: ["node_offline", "insufficient_bytes"] })),
    });
    const { ensureStepUpProof, onRouteChange } = renderForm(log);

    await user.click(await readyToCheck());

    expect(await screen.findByText(i18n.t("backupAssets.recovery.preflight.reasons.node_offline"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.recovery.preflight.reasons.insufficient_bytes"))).toBeInTheDocument();
    expect(log).toEqual(["launch-options", "create", "preflight"]);
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(onRouteChange).not.toHaveBeenCalled();
  });

  it("rechecks an unpersisted external denial on the original target without authorizing", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    const denied = {
      schema_version: 1, plan_id: planId, persisted: false, eligible: false, preferred: false,
      reasons: ["mount_invalid"],
      impact: { create_count: 3, overwrite_count: 0, skip_count: 0, delete_count: 0, estimated_items: 3, estimated_bytes: 2048 },
      security: { decision: "allow_clean", finding_count: 0, overridable_categories: [] },
    };
    const responses = [() => ok(denied), () => ok(rawPreflight())];
    const calls = serveWire(log, { preflight: () => responses.shift()!() });
    const { ensureStepUpProof } = renderForm(log);
    const directory = await screen.findByLabelText(i18n.t("backupAssets.guided.form.directory"));
    await user.clear(directory);
    await user.type(directory, "apps/original");
    await user.click(await readyToCheck());
    expect(await screen.findByText(i18n.t("backupAssets.recovery.preflight.reasons.mount_invalid"))).toBeInTheDocument();
    expect(directory).toHaveValue("apps/original");
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    await user.click(await readyToCheck());
    expect(await reviewRegion()).toHaveTextContent("apps/original");
    expect(calls.filter((call) => call.name === "create")).toHaveLength(1);
    expect(calls.filter((call) => call.name === "preflight").map((call) => call.body)).toEqual([
      expect.objectContaining({ expected_revision: "1" }), expect.objectContaining({ expected_revision: "1" }),
    ]);
  });

  it("only offers the producing node for ordinary points without offline proof", async () => {
    const log: string[] = [];
    serveWire(log, { nodes: [{ id: 9, name: "source" }, { id: 12, name: "other node" }] });
    renderForm(log, undefined, { sourceOnlyNodeId: 9 });
    expect(await screen.findByRole("option", { name: "source" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "other node" })).not.toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.pointFacts.sameNode"))).toBeVisible();
  });

  describe("for a recovery point without its source proof", () => {
    const serverMessage = "此备份缺少恢复所需的来源信息，无法执行引导恢复";
    const missingProofCodes = ["composed_source_namespace_missing", "rsync_source_namespace_missing"];
    const proofMissing = (code: string, params: unknown = {}, status = 409) => HttpResponse.json(
      { code: status, message: serverMessage, data: { reason: { code, params } } },
      { status },
    );
    const expectProofMissingAlert = async () => {
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent(i18n.t("backupAssets.guided.sourceProofMissing.title"));
      expect(alert).toHaveTextContent(i18n.t("backupAssets.guided.sourceProofMissing.body"));
      expect(alert).not.toHaveTextContent(serverMessage);
    };

    it.each(missingProofCodes)("explains %s at planning before preflight, verification or Start", async (code) => {
      const user = userEvent.setup();
      const log: string[] = [];
      serveWire(log, { create: () => proofMissing(code) });
      const { ensureStepUpProof, onRouteChange } = renderForm(log);

      await user.click(await readyToCheck());

      await expectProofMissingAlert();
      expect(log).toEqual(["launch-options", "create"]);
      expect(ensureStepUpProof).not.toHaveBeenCalled();
      expect(onRouteChange).not.toHaveBeenCalled();
    });

    it.each([
      ["with unexpected params", () => proofMissing("composed_source_namespace_missing", { point: "x" }), "backupAssets.guided.error.conflict"],
      ["with unexpected Rsync params", () => proofMissing("rsync_source_namespace_missing", { point: "x" }), "backupAssets.guided.error.conflict"],
      ["without the reason", () => failure(409), "backupAssets.guided.error.conflict"],
      ["on a 503", () => proofMissing("composed_source_namespace_missing", {}, 503), "backupAssets.recovery.planningUnknown.body"],
    ])("keeps the generic message for a refusal %s", async (_label, create, key) => {
      const user = userEvent.setup();
      const log: string[] = [];
      serveWire(log, { create });
      renderForm(log);

      await user.click(await readyToCheck());

      expect(await screen.findByText(i18n.t(key))).toBeInTheDocument();
      expect(screen.queryByText(i18n.t("backupAssets.guided.sourceProofMissing.title"))).not.toBeInTheDocument();
      expect(screen.queryByText(serverMessage)).not.toBeInTheDocument();
    });

    it.each(missingProofCodes)("stops at a reused plan's preflight on %s without replanning", async (code) => {
      const user = userEvent.setup();
      const log: string[] = [];
      const preflights = [() => failure(503), () => proofMissing(code)];
      serveWire(log, { preflight: () => preflights.shift()?.() ?? ok(rawPreflight()) });
      const { ensureStepUpProof, onRouteChange } = renderForm(log);

      // An ambiguous preflight failure keeps the drafted plan for the next explicit check.
      await user.click(await readyToCheck());
      expect(await screen.findByText(i18n.t("backupAssets.recovery.preflight.unavailable"))).toBeInTheDocument();
      await user.click(await readyToCheck());

      await expectProofMissingAlert();
      expect(log).toEqual(["launch-options", "create", "preflight", "preflight"]);
      expect(ensureStepUpProof).not.toHaveBeenCalled();
      expect(onRouteChange).not.toHaveBeenCalled();
    });

    it("retains the original request when a rechecked draft conflicts", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const preflights = [() => failure(503), () => failure(409)];
      serveWire(log, { preflight: () => preflights.shift()?.() ?? ok(rawPreflight()) });
      const { onRouteChange } = renderForm(log);
      await user.click(await readyToCheck());
      await screen.findByText(i18n.t("backupAssets.recovery.preflight.unavailable"));
      await user.click(await readyToCheck());
      expect(await screen.findByText(i18n.t("backupAssets.recovery.planningUnknown.body"))).toBeVisible();
      expect(log).toEqual(["launch-options", "create", "preflight", "preflight"]);
      expect(onRouteChange).not.toHaveBeenCalled();
      expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toContain(recoveryPointId);
    });
  });

  it("resolves an uncertain Start only by reading the plan's guided job, never by resending", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    serveWire(log, {
      start: () => failure(502),
      guidedJob: [
        () => failure(503),
        () => ok({ schema_version: 1, plan_id: planId, job_id: null }),
        () => ok({ schema_version: 1, plan_id: planId, job_id: jobId }),
      ],
    });
    const { onRouteChange, ensureStepUpProof } = renderForm(log);
    const check = () => screen.getByRole("button", { name: i18n.t("backupAssets.guided.unknown.check") });

    await checkAndConfirm(user);

    expect(await screen.findByText(i18n.t("backupAssets.guided.unknown.body"))).toBeInTheDocument();
    expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId: null });
    expect(screen.getByRole("button", { name: checkLabel() })).toBeDisabled();

    // No job yet after a sent Start is not proof of no effect: keep the read-only check, offer no resubmit.
    await user.click(check());
    expect(await screen.findByText(i18n.t("backupAssets.guided.unknown.noJobYet"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("backupAssets.guided.nothingWritten"))).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: checkLabel() })).toBeDisabled();
    expect(onRouteChange).toHaveBeenLastCalledWith({ planId, jobId: null });

    await user.click(check());

    await waitFor(() => expect(onRouteChange).toHaveBeenLastCalledWith({ planId, jobId }));
    expect(log.filter((name) => name === "start")).toHaveLength(1);
    expect(log.slice(-4)).toEqual(["start", "guided-job", "guided-job", "guided-job"]);
    expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
  });

  it("records only the opaque plan handle before Start is sent and reports a Start that outlives the form", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    let release!: () => void;
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    serveWire(log, {
      start: async () => {
        await held;
        return ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 202);
      },
    });
    const onBeforeDispatch = vi.fn((id: string) => {
      log.push(`handle:${id}`);
    });
    const { onRouteChange, unmount } = renderForm(log, undefined, { onBeforeDispatch });

    await checkAndConfirm(user);
    await waitFor(() => expect(log).toContain("start"));

    expect(log.slice(-3)).toEqual(["proof", `handle:${planId}`, "start"]);
    expect(onBeforeDispatch.mock.calls).toEqual([[planId]]);
    expect(onRouteChange).not.toHaveBeenCalled();

    // Dismissal or navigation unmounts the form while Start is in flight; its outcome is still reported.
    unmount();
    release();

    await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
    expect(onRouteChange).toHaveBeenCalledTimes(1);
    expect(log.filter((name) => name === "start")).toHaveLength(1);
    expect(log).not.toContain("guided-job");
  });

  it("hands the owner's session-expiry return to the Start request alone", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    serveWire(log);
    requestSpy.mockClear();
    const sessionExpiryReturn = { at: `/app/backups/recovery?planId=${planId}&guided=1`, path: "/app/backups/data" };
    const { onRouteChange } = renderForm(log, undefined, { onBeforeDispatch: () => sessionExpiryReturn });

    await checkAndConfirm(user);
    await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));

    const carrying = requestSpy.mock.calls.filter(([, options]) => options?.sessionExpiryReturn !== undefined);
    expect(carrying).toEqual([[`/recovery-plans/${planId}/guided-start`, expect.objectContaining({ sessionExpiryReturn })]]);
  });

  it("sends no Start when the plan handle cannot be recorded first", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    serveWire(log);
    const onBeforeDispatch = vi.fn(() => {
      throw new Error("history unavailable");
    });
    const { onRouteChange } = renderForm(log, undefined, { onBeforeDispatch });

    await checkAndConfirm(user);

    expect(await screen.findByText(i18n.t("backupAssets.guided.error.unavailable"))).toBeInTheDocument();
    expect(log).not.toContain("start");
    expect(onRouteChange).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: checkLabel() })).toBeEnabled();
  });

  it("treats a rate-limited Start as rejected, then allows one explicit fresh retry after Retry-After", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    let startCount = 0;
    const calls = serveWire(log, {
      start: () => {
        startCount += 1;
        return startCount === 1
          ? HttpResponse.json({ code: 429, message: "too many requests" }, { status: 429, headers: { "Retry-After": "1" } })
          : ok({ schema_version: 1, plan_id: planId, job_id: jobId, replay: false }, 202);
      },
    });
    const onBeforeDispatch = vi.fn();
    const onDispatchRejected = vi.fn();
    const { onRouteChange, ensureStepUpProof } = renderForm(log, undefined, { onBeforeDispatch, onDispatchRejected });

    await checkAndConfirm(user);

    expect(await screen.findByText(i18n.t("backupAssets.guided.error.rate_limited", { count: 1 }))).toBeInTheDocument();
    expect(onDispatchRejected).toHaveBeenCalledWith(planId);
    expect(onRouteChange).not.toHaveBeenCalled();
    expect(log).not.toContain("guided-job");
    const submit = screen.getByRole("button", { name: checkLabel() });
    expect(submit).toBeDisabled();

    await waitFor(() => expect(submit).toBeEnabled(), { timeout: 3_000 });
    expect(log.filter((name) => name === "start")).toHaveLength(1);

    await user.click(submit);
    await confirmReview(user);

    await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
    expect(log).not.toContain("guided-job");
    expect(ensureStepUpProof).toHaveBeenCalledTimes(2);
    expect(onBeforeDispatch).toHaveBeenCalledTimes(2);
    const starts = calls.filter((call) => call.name === "start");
    expect(starts).toHaveLength(2);
    expect(starts[1]!.idempotencyKey).not.toBe(starts[0]!.idempotencyKey);
  });

  describe("while the selected files are being scanned", () => {
    const pending = () => HttpResponse.json(
      { code: 202, message: "ok", data: { schema_version: 1, status: "scan_pending", poll_after_seconds: 5 } },
      { status: 202, headers: { "Retry-After": "5" } },
    );
    const scanningText = () => i18n.t("backupAssets.guided.step.scanning");
    const count = (log: string[], name: string) => log.filter((entry) => entry === name).length;
    const advance = (ms: number) => act(async () => {
      await vi.advanceTimersByTimeAsync(ms);
    });

    /** Fake timers that still flow with real time, so MSW and user events run while waits can be skipped. */
    function scanClock() {
      vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout", "Date"] });
      return userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    }

    afterEach(() => {
      vi.useRealTimers();
    });

    it("repeats the identical plan request until the plan exists, then verifies once and sends one Start", async () => {
      const user = scanClock();
      const log: string[] = [];
      const answers = [pending, pending];
      const calls = serveWire(log, { create: () => answers.shift()?.() });
      const { onRouteChange, ensureStepUpProof } = renderForm(log);

      await user.click(await readyToCheck());

      expect(await screen.findByText(scanningText())).toBeInTheDocument();
      expect(screen.getByText(i18n.t("backupAssets.guided.scan.hint"))).toBeInTheDocument();
      // Never sooner than five seconds, then backing off.
      await advance(4_000);
      expect(count(log, "create")).toBe(1);
      await advance(1_000);
      await waitFor(() => expect(count(log, "create")).toBe(2));
      await advance(8_000);
      expect(count(log, "create")).toBe(2);
      expect(log).not.toContain("preflight");
      expect(ensureStepUpProof).not.toHaveBeenCalled();
      await advance(2_000);
      await confirmReview(user);

      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
      expect(log).toEqual([
        "launch-options", "create", "create", "create", "preflight", "launch-preview", "intent", "proof", "start",
      ]);
      expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
      const creates = calls.filter((call) => call.name === "create");
      expect(new Set(creates.map((call) => call.idempotencyKey)).size).toBe(1);
      expect(creates[0]!.idempotencyKey).toMatch(/^guided-plan-/);
      expect(creates.every((call) => JSON.stringify(call.body) === JSON.stringify(creates[0]!.body))).toBe(true);
    });

    it("stops waiting when the form closes without verifying, planning or claiming the scan was cancelled", async () => {
      const user = scanClock();
      const log: string[] = [];
      serveWire(log, { create: pending });
      const onCancel = vi.fn();
      const { ensureStepUpProof, unmount } = renderForm(log, undefined, { onCancel });

      await user.click(await readyToCheck());
      expect(await screen.findByText(scanningText())).toBeInTheDocument();
      const cancel = screen.getByRole("button", { name: i18n.t("common.cancel") });
      expect(cancel).toBeEnabled();
      await user.click(cancel);
      expect(onCancel).toHaveBeenCalledTimes(1);

      unmount();
      await advance(120_000);

      expect(count(log, "create")).toBe(1);
      expect(log).not.toContain("preflight");
      expect(ensureStepUpProof).not.toHaveBeenCalled();
    });

    it("keeps waiting past ten minutes at a capped cadence, then plans, checks, verifies once and starts", async () => {
      const user = scanClock();
      const log: string[] = [];
      const stamps: number[] = [];
      let scanned = false;
      const calls = serveWire(log, {
        create: () => {
          stamps.push(Date.now());
          return scanned ? undefined : pending();
        },
      });
      const { onRouteChange, ensureStepUpProof } = renderForm(log, undefined, { onCancel: vi.fn() });

      await user.click(await readyToCheck());
      expect(await screen.findByText(scanningText())).toBeInTheDocument();
      // Cross the former ten-minute client cut-off with room for one more poll; the bound only stops a broken loop.
      for (let poll = 0; poll < 40 && Date.now() - stamps[0]! <= 10 * 60_000 + 30_000; poll += 1) {
        const before = count(log, "create");
        await advance(30_000);
        await waitFor(() => expect(count(log, "create")).toBeGreaterThan(before));
      }

      expect(stamps.at(-1)! - stamps[0]!).toBeGreaterThan(10 * 60_000);
      const gaps = stamps.slice(1).map((at, index) => at - stamps[index]!);
      // Never sooner than five seconds and never slower than the 30-second cap: well below 30 requests a minute.
      expect(Math.min(...gaps)).toBeGreaterThanOrEqual(5_000);
      expect(Math.max(...gaps)).toBeLessThan(32_000);
      expect(screen.getByText(scanningText())).toBeInTheDocument();
      expect(screen.getByText(i18n.t("backupAssets.guided.scan.hint"))).toBeInTheDocument();
      expect(screen.queryByText(i18n.t("backupAssets.guided.error.unavailable"))).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: i18n.t("common.cancel") })).toBeEnabled();
      expect(log).not.toContain("preflight");
      expect(ensureStepUpProof).not.toHaveBeenCalled();
      const polled = count(log, "create");

      scanned = true;
      await advance(30_000);
      await confirmReview(user);

      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
      expect(log.slice(polled + 1)).toEqual(["create", "preflight", "launch-preview", "intent", "proof", "start"]);
      expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
      const creates = calls.filter((call) => call.name === "create");
      expect(creates).toHaveLength(polled + 1);
      expect(new Set(creates.map((call) => call.idempotencyKey)).size).toBe(1);
    });

    it("stops on a failed scan and retries with a fresh plan request only when asked", async () => {
      const user = scanClock();
      const log: string[] = [];
      const failed = () => HttpResponse.json({
        code: 409, message: "private server message", data: { reason: { code: "guided_scan_failed", params: {} } },
      }, { status: 409 });
      const answers = [pending, failed];
      const calls = serveWire(log, { create: () => answers.shift()?.() });
      const { onRouteChange, ensureStepUpProof } = renderForm(log);

      await user.click(await readyToCheck());
      expect(await screen.findByText(scanningText())).toBeInTheDocument();
      await advance(5_000);
      expect(await screen.findByText(i18n.t("backupAssets.guided.error.guided_scan_failed"))).toBeInTheDocument();
      expect(screen.queryByText("private server message")).not.toBeInTheDocument();
      await advance(60_000);
      expect(count(log, "create")).toBe(2);
      expect(log).not.toContain("preflight");
      expect(ensureStepUpProof).not.toHaveBeenCalled();

      await checkAndConfirm(user);
      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
      const creates = calls.filter((call) => call.name === "create");
      expect(creates).toHaveLength(3);
      expect(creates[0]!.idempotencyKey).toBe(creates[1]!.idempotencyKey);
      expect(creates[2]!.idempotencyKey).not.toBe(creates[1]!.idempotencyKey);
      expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
    });

    it.each([
      ["scan limit", 409, { code: "guided_scan_limit", params: {} }, "guided_scan_limit"],
      ["permission denied", 409, { code: "target_permission", params: {} }, "target_permission"],
      ["protected directory", 409, { code: "target_protected", params: {} }, "target_protected"],
      ["selection size", 413, {}, "selection_limit"],
      ["unexpected parameters", 409, { code: "guided_scan_failed", params: { file: "private" } }, "conflict"],
      ["an unexpected reason field", 409, { code: "guided_scan_failed", params: {}, detail: "private" }, "conflict"],
    ])("shows only the allowed guidance for %s", async (_label, status, reason, expected) => {
      const user = scanClock();
      const log: string[] = [];
      serveWire(log, { create: () => HttpResponse.json({ code: status, message: "private", data: { reason } }, { status }) });
      renderForm(log);

      await user.click(await readyToCheck());
      expect(await screen.findByText(i18n.t(`backupAssets.guided.error.${expected}`))).toBeInTheDocument();
      await advance(60_000);
      expect(count(log, "create")).toBe(1);
    });

    it("stops at a rate-limited poll, then an explicit Start resumes the same plan key without verifying early", async () => {
      const user = scanClock();
      const log: string[] = [];
      const limited = () => HttpResponse.json(
        { code: 429, message: "too many requests" }, { status: 429, headers: { "Retry-After": "5" } },
      );
      const answers = [pending, limited];
      const calls = serveWire(log, { create: () => answers.shift()?.() });
      const { onRouteChange, ensureStepUpProof } = renderForm(log);

      await user.click(await readyToCheck());
      expect(await screen.findByText(scanningText())).toBeInTheDocument();
      await advance(5_000);

      expect(await screen.findByText(i18n.t("backupAssets.guided.error.rate_limited", { count: 5 }))).toBeInTheDocument();
      await advance(60_000);
      expect(count(log, "create")).toBe(2);
      expect(ensureStepUpProof).not.toHaveBeenCalled();
      const submit = screen.getByRole("button", { name: checkLabel() });
      await waitFor(() => expect(submit).toBeEnabled());

      await user.click(submit);
      await confirmReview(user);

      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
      expect(log.slice(1)).toEqual([
        "create", "create", "create", "preflight", "launch-preview", "intent", "proof", "start",
      ]);
      expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
      const creates = calls.filter((call) => call.name === "create");
      expect(new Set(creates.map((call) => call.idempotencyKey)).size).toBe(1);
    });

    it.each([
      ["a malformed pending product", () => ok({ schema_version: 1, status: "scan_pending", poll_after_seconds: 0 }, 202),
        "backupAssets.recovery.planningUnknown.body"],
      ["a 408 timeout", () => failure(408), "backupAssets.recovery.planningUnknown.body"],
      ["a legacy 503", () => HttpResponse.json(
        { code: 503, message: "unavailable" }, { status: 503, headers: { "Retry-After": "5" } },
      ), "backupAssets.recovery.planningUnknown.body"],
    ])("does not wait for a scan after %s", async (_label, create, message) => {
      const user = scanClock();
      const log: string[] = [];
      serveWire(log, { create });
      const { ensureStepUpProof } = renderForm(log);

      await user.click(await readyToCheck());

      expect(await screen.findByText(i18n.t(message))).toBeInTheDocument();
      expect(screen.getByRole("button", { name: checkLabel() })).toBeDisabled();
      expect(screen.queryByText(scanningText())).not.toBeInTheDocument();
      await advance(60_000);
      expect(count(log, "create")).toBe(1);
      expect(log).not.toContain("preflight");
      expect(ensureStepUpProof).not.toHaveBeenCalled();
    });
  });

  describe("on a node without registered destinations", () => {
    const noRoots = () => ok({ schema_version: 1, items: [] });
    const pathLabel = () => i18n.t("backupAssets.guided.form.path");

    it("restores to a full path with one verification, no destination registration and no ask-admin detour", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const calls = serveWire(log, { roots: noRoots, planRootId: "g-5f1c2a" });
      const { onRouteChange, ensureStepUpProof } = renderForm(log);

      const path = await screen.findByLabelText(pathLabel());
      expect(screen.queryByLabelText(i18n.t("backupAssets.recovery.target.root"))).not.toBeInTheDocument();
      expect(screen.queryByLabelText(i18n.t("backupAssets.guided.form.directory"))).not.toBeInTheDocument();
      expect(screen.queryByText(i18n.t("backupAssets.recovery.target.rootsEmpty"))).not.toBeInTheDocument();
      expect(screen.queryByText(/administrator|管理员/i)).not.toBeInTheDocument();
      expect(screen.getByText(i18n.t("backupAssets.guided.form.pathHint", { node: "nas-east" }))).toBeInTheDocument();
      const submit = await screen.findByRole("button", { name: checkLabel() });
      expect(submit).toBeDisabled();

      // The parent may not be `/`; the message says what to do and Start stays unavailable.
      await user.type(path, "/kuma-restored");
      expect(path).toHaveAttribute("aria-invalid", "true");
      expect(screen.getByText(i18n.t("backupAssets.guided.form.pathIssue.top_level"))).toBeInTheDocument();
      expect(submit).toBeDisabled();

      await user.clear(path);
      await user.type(path, "/opt/kuma-restored");
      expect(path).toHaveAttribute("aria-invalid", "false");
      expect(screen.getByText("nas-east · /opt/kuma-restored")).toBeInTheDocument();
      await waitFor(() => expect(submit).toBeEnabled());
      await user.click(submit);
      expect(await reviewRegion()).toHaveTextContent("nas-east · /opt/kuma-restored");
      await confirmReview(user);

      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
      expect(log).toEqual(["launch-options", "create", "preflight", "launch-preview", "intent", "proof", "start"]);
      expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
      expect(calls.find((call) => call.name === "create")!.body).toEqual({
        schema_version: 1, repository_id: repositoryId, recovery_point_id: recoveryPointId,
        catalog_generation_id: generationId, target_node_id: 9, absolute_destination: "/opt/kuma-restored",
      });
      const intent = calls.find((call) => call.name === "intent")!;
      const start = calls.find((call) => call.name === "start")!;
      expect(intent.body).toEqual({
        schema_version: 1, expected_plan_revision: "2", preflight_id: preflightId,
        destination: "kuma-restored", start_after_restore: true, management: "engine",
      });
      expect(start.body).toEqual(intent.body);
      expect(start.stepUp).toBe(proof);
      expect(await screen.findByText(i18n.t("backupAssets.guided.accepted"))).toBeInTheDocument();
      // The typed path is held in memory only.
      expect(JSON.stringify({ ...window.localStorage })).not.toContain("kuma-restored");
      expect(JSON.stringify({ ...window.sessionStorage })).not.toContain("kuma-restored");
      expect(window.location.href).not.toContain("kuma-restored");
    });

    it("switches between a path and the registered destinations as the node changes", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const calls = serveWire(log, {
        nodes: [{ id: 9, name: "nas-east" }, { id: 12, name: "racknerd" }],
        roots: (nodeId) => nodeId === 12 ? noRoots() : ok({
          schema_version: 1, items: [{ node_id: nodeId, root_id: "safe-root", safe_label: "Restore staging" }],
        }),
      });
      renderForm(log);
      const node = await screen.findByLabelText(i18n.t("backupAssets.recovery.target.node"));

      await user.selectOptions(node, "racknerd");
      await user.type(await screen.findByLabelText(pathLabel()), "/srv/kuma");

      await user.selectOptions(node, "nas-east");
      const root = await screen.findByLabelText(i18n.t("backupAssets.recovery.target.root"));
      await waitFor(() => expect(root).toHaveValue("safe-root"));
      expect(screen.queryByLabelText(pathLabel())).not.toBeInTheDocument();
      expect(screen.getByLabelText(i18n.t("backupAssets.guided.form.directory"))).toBeInTheDocument();

      await checkAndConfirm(user);
      await waitFor(() => expect(log).toContain("start"));
      expect(calls.find((call) => call.name === "create")!.body).toMatchObject({
        target_node_id: 9, target_root_id: "safe-root",
      });
      expect(calls.find((call) => call.name === "create")!.body).not.toHaveProperty("absolute_destination");
    });

    it("offers neither folder field while the destination list failed, only a retry that keeps focus in place", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      let reads = 0;
      serveWire(log, {
        roots: () => {
          reads += 1;
          return reads === 1 ? failure(503) : noRoots();
        },
      });
      renderForm(log);

      expect(await screen.findByText(i18n.t("backupAssets.recovery.target.rootsError"))).toBeInTheDocument();
      expect(screen.queryByLabelText(pathLabel())).not.toBeInTheDocument();
      // A folder typed now would be discarded if the node turns out to be restored to by path.
      expect(screen.queryByLabelText(i18n.t("backupAssets.guided.form.directory"))).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: checkLabel() })).toBeDisabled();

      await user.click(screen.getByRole("button", { name: i18n.t("common.retry") }));

      expect(await screen.findByLabelText(pathLabel())).toBeInTheDocument();
      expect(screen.getByRole("group", { name: i18n.t("backupAssets.guided.form.targetLegend") })).toHaveFocus();
      expect(log).not.toContain("create");
    });

    it("names a failed automatic-start check and restores files only after the explicit choice", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const calls = serveWire(log, { roots: noRoots, launch: () => failure(503) });
      const { ensureStepUpProof } = renderForm(log);

      expect(await screen.findByText(i18n.t("guidedPreflight.launch.error"))).toBeInTheDocument();
      const check = screen.getByRole("button", { name: checkLabel() });
      expect(check).toBeDisabled();
      await user.type(screen.getByLabelText(pathLabel()), "/opt/kuma-restored");
      expect(check).toBeEnabled();
      expect(log).toEqual(["launch-options"]);

      await user.click(check);

      // Without launch options nothing is previewed and only files are offered; nothing is sent until confirmed.
      await reviewRegion();
      expect(screen.getByText(i18n.t("guidedPreflight.preview.notChecked"))).toBeInTheDocument();
      expect(screen.getAllByRole("radio").map((radio) => radio.getAttribute("value"))).toEqual(["files"]);
      expect(log).toEqual(["launch-options", "create", "preflight"]);
      expect(ensureStepUpProof).not.toHaveBeenCalled();

      await confirmReview(user, "files");

      await waitFor(() => expect(log).toContain("start"));
      expect(calls.find((call) => call.name === "start")!.body).toEqual({
        schema_version: 1, expected_plan_revision: "2", preflight_id: preflightId,
        destination: "kuma-restored", start_after_restore: false,
      });
    });
  });

  describe("launch preview", () => {
    it("prefers native Compose v2 where the target has it, names the files it adds and binds it into intent and Start", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const calls = serveWire(log, {
        preview: {
          schema_version: 1, compose_available: true, ports_available: true, images_cached: false,
          available_bytes: 8 * 1024 * 1024, services: ["kuma", "db"],
        },
      });
      const { onRouteChange } = renderForm(log);

      await user.click(await readyToCheck());
      const review = await reviewRegion();
      expect(calls.find((call) => call.name === "launch-preview")!.body).toEqual({});
      expect(screen.getAllByRole("radio").map((radio) => radio.getAttribute("value"))).toEqual(["compose", "engine", "files"]);
      expect(screen.getByRole("radio", { name: finishLabel("compose") })).toBeChecked();
      expect(review).toHaveTextContent(i18n.t("guidedPreflight.finish.composeFiles"));
      expect(review).toHaveTextContent(i18n.t("guidedPreflight.finish.composeKeeps"));
      expect(review).toHaveTextContent(i18n.t("guidedPreflight.preview.portsOk"));
      expect(review).toHaveTextContent(i18n.t("guidedPreflight.preview.imagesMissing"));
      expect(review).toHaveTextContent("kuma, db");
      expect(review).toHaveTextContent(i18n.t("guidedPreflight.review.spaceValue", { available: "8.0 MB", needed: "2.0 KB" }));
      expect(review).toHaveTextContent(i18n.t("guidedPreflight.review.entriesValue", { count: 3, size: "2.0 KB" }));

      await confirmReview(user, "compose");

      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
      const intent = calls.find((call) => call.name === "intent")!;
      expect(intent.body).toEqual({
        schema_version: 1, expected_plan_revision: "2", preflight_id: preflightId,
        destination: expect.any(String), start_after_restore: true, management: "compose",
      });
      expect(calls.find((call) => call.name === "start")!.body).toEqual(intent.body);
    });

    it("allows no start on a confirmed port conflict until a fresh check finds the port free", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const previews = [() => ok({ schema_version: 1, compose_available: false, ports_available: false })];
      serveWire(log, {
        preview: () => previews.shift()?.() ?? ok({ schema_version: 1, compose_available: false, ports_available: true }),
      });
      const { ensureStepUpProof } = renderForm(log);

      await user.click(await readyToCheck());
      const review = await reviewRegion();

      expect(screen.getAllByRole("radio").map((radio) => radio.getAttribute("value"))).toEqual(["files"]);
      expect(screen.getByRole("radio", { name: finishLabel("files") })).toBeChecked();
      expect(review).toHaveTextContent(i18n.t("guidedPreflight.preview.portsConflict"));
      expect(review).toHaveTextContent(i18n.t("guidedPreflight.finish.portsConflict"));
      expect(screen.queryByRole("button", { name: confirmLabel(true) })).not.toBeInTheDocument();
      // Space, images, services and duration had no basis.
      const unknowns = review.textContent!.split(i18n.t("guidedPreflight.review.unknown")).length - 1;
      expect(unknowns).toBe(4);

      await user.click(screen.getByRole("button", { name: i18n.t("guidedPreflight.review.recheck") }));

      expect(await screen.findByRole("radio", { name: finishLabel("engine") })).toBeChecked();
      expect(screen.queryByText(i18n.t("guidedPreflight.finish.portsConflict"))).not.toBeInTheDocument();
      expect(log).toEqual(["launch-options", "create", "preflight", "launch-preview", "launch-preview"]);
      expect(ensureStepUpProof).not.toHaveBeenCalled();
    });

    it("never guesses from a failed preview: files by default, Engine only as a flagged choice, Compose after a retry", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const previews = [() => failure(503), () => ok({ schema_version: 1, compose_available: "yes" })];
      serveWire(log, {
        preview: () => previews.shift()?.() ?? ok({ schema_version: 1, compose_available: true }),
      });
      const { ensureStepUpProof } = renderForm(log);

      await user.click(await readyToCheck());
      await reviewRegion();
      expect(screen.getByText(i18n.t("guidedPreflight.preview.unknown"))).toBeInTheDocument();
      expect(screen.getAllByRole("radio").map((radio) => radio.getAttribute("value"))).toEqual(["engine", "files"]);
      expect(screen.getByRole("radio", { name: finishLabel("files") })).toBeChecked();
      expect(screen.queryByText(i18n.t("guidedPreflight.finish.engineUnchecked"))).not.toBeInTheDocument();
      await user.click(screen.getByRole("radio", { name: finishLabel("engine") }));
      expect(screen.getByText(i18n.t("guidedPreflight.finish.engineUnchecked"))).toBeInTheDocument();

      // A malformed answer is as unknown as a failed one.
      await user.click(screen.getByRole("button", { name: i18n.t("common.retry") }));
      await waitFor(() => expect(log.filter((name) => name === "launch-preview")).toHaveLength(2));
      expect(await screen.findByText(i18n.t("guidedPreflight.preview.unknown"))).toBeInTheDocument();
      expect(screen.queryByRole("radio", { name: finishLabel("compose") })).not.toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: i18n.t("common.retry") }));
      expect(await screen.findByRole("radio", { name: finishLabel("compose") })).toBeInTheDocument();
      // The explicit Engine choice survives the retry; nothing switched it to Compose behind the owner's back.
      expect(screen.getByRole("radio", { name: finishLabel("engine") })).toBeChecked();
      expect(screen.queryByText(i18n.t("guidedPreflight.finish.engineUnchecked"))).not.toBeInTheDocument();
      expect(log).toEqual(["launch-options", "create", "preflight", "launch-preview", "launch-preview", "launch-preview"]);
      expect(ensureStepUpProof).not.toHaveBeenCalled();
    });

    it("sends the existing Engine start when the owner explicitly chooses it despite a failed preview", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const calls = serveWire(log, { preview: () => failure(503) });
      const { onRouteChange } = renderForm(log);

      await checkAndConfirm(user, "engine");

      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
      expect(calls.find((call) => call.name === "intent")!.body).toMatchObject({
        start_after_restore: true, management: "engine",
      });
    });

    it.each(["registered", "direct"])("retires in place, preserves the selection, and authorizes only the replacement %s target", async (mode) => {
      const user = userEvent.setup();
      const log: string[] = [];
      const entry = "7".repeat(64);
      const direct = mode === "direct";
      const nextPlan = "b".repeat(32);
      const nextPreflight = "c".repeat(32);
      const calls = serveWire(log, {
        nodes: [{ id: 9, name: "nas-east" }, { id: 12, name: "new-node" }],
        roots: (nodeId) => ok({ schema_version: 1, items: direct ? [] : [
          { node_id: nodeId, root_id: "safe-root", safe_label: "Original" },
          { node_id: nodeId, root_id: "other-root", safe_label: "Replacement" },
        ] }),
      });
      const { ensureStepUpProof, onRouteChange, ...view } = renderForm(log, [entry]);
      const node = await screen.findByLabelText(i18n.t("backupAssets.recovery.target.node"));
      await user.selectOptions(node, "nas-east");
      const rootLabel = i18n.t("backupAssets.recovery.target.root");
      if (!direct) {
        await screen.findByRole("option", { name: "Original" });
        await user.selectOptions(screen.getByLabelText(rootLabel), "safe-root");
      }
      const input = await screen.findByLabelText(i18n.t(direct ? "backupAssets.guided.form.path" : "backupAssets.guided.form.directory"));
      const old = direct ? "/srv/old-location" : "old-location";
      await user.clear(input);
      await user.type(input, old);
      await user.click(await readyToCheck());
      await reviewRegion();
      let canceled = false;
      const revisions: unknown[] = [];
      server.use(
        http.get(`${API}/recovery-plans/${planId}`, () => ok({ ...rawPlan(canceled ? "3" : "2"), state: canceled ? "canceled" : "preflight_ready" })),
        http.post(`${API}/recovery-plans/${planId}/cancel`, async ({ request }) => {
          revisions.push(await request.json());
          canceled = true;
          return HttpResponse.error();
        }),
      );
      await user.click(screen.getByRole("button", { name: i18n.t("guidedPreflight.review.edit") }));
      const retire = screen.getByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") });
      expect(retire).toHaveFocus();
      expect(node).toBeDisabled();
      expect(revisions).toEqual([]);
      await user.keyboard("{Enter}");
      await waitFor(() => expect(node).toHaveFocus());
      expect(node).toBeEnabled();
      expect(node).toHaveValue("9");
      expect(input).toHaveValue(old);
      expect(input).not.toHaveAttribute("readonly");
      if (!direct) {
        expect(screen.getByLabelText(rootLabel)).toBeEnabled();
        expect(screen.getByLabelText(rootLabel)).toHaveValue("safe-root");
      }
      expect(revisions).toEqual([{ schema_version: 1, expected_revision: "2" }]);
      expect(log.filter((name) => name === "guided-job")).toHaveLength(2);
      expect(ensureStepUpProof).not.toHaveBeenCalled();
      expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
      await user.selectOptions(node, "new-node");
      if (!direct) {
        await screen.findByRole("option", { name: "Replacement" });
        await user.selectOptions(screen.getByLabelText(rootLabel), "other-root");
      }
      const updated = await screen.findByLabelText(i18n.t(direct ? "backupAssets.guided.form.path" : "backupAssets.guided.form.directory"));
      await user.clear(updated);
      await user.type(updated, direct ? "/new/new-location" : "new-location");
      const writes: Array<{ path: string; body: unknown; key: string | null }> = [];
      server.use(http.post(`${API}/recovery-plans/*`, async ({ request }) => {
        const path = new URL(request.url).pathname.slice(`${API}/recovery-plans/`.length);
        writes.push({ path, body: await request.json(), key: request.headers.get("idempotency-key") });
        if (path === "guided") return ok({ ...rawPlan("1", "other-root"), id: nextPlan, target_node_id: 12 }, 201);
        if (path.endsWith("/preflights")) return ok({ ...rawPreflight(), plan_id: nextPlan, preflight_id: nextPreflight });
        if (path.endsWith("/launch-preview")) return ok({ schema_version: 1, compose_available: false });
        if (path.endsWith("/guided-intent")) return ok({ schema_version: 1, intent_digest: intentDigest });
        if (path.endsWith("/guided-start")) return ok({ schema_version: 1, plan_id: nextPlan, job_id: jobId, replay: false }, 202);
        return failure(409);
      }));
      await checkAndConfirm(user);
      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId: nextPlan, jobId }));
      expect(writes.map((write) => write.path)).toEqual(["guided", ...["preflights", "launch-preview", "guided-intent", "guided-start"]
        .map((step) => `${nextPlan}/${step}`)]);
      expect(writes[0]?.key).not.toEqual(calls.find((call) => call.name === "create")?.idempotencyKey);
      expect(writes[0]?.body).toEqual({ schema_version: 1, repository_id: repositoryId, recovery_point_id: recoveryPointId,
        catalog_generation_id: generationId, entry_ids: [entry], target_node_id: 12,
        ...(direct ? { absolute_destination: "/new/new-location" } : { target_root_id: "other-root" }) });
      expect(writes.at(-1)?.body).toMatchObject({ preflight_id: nextPreflight, destination: "new-location" });
      expect(writes.at(-1)?.body).toEqual(writes.at(-2)?.body);
      expect(ensureStepUpProof).toHaveBeenCalledTimes(1);
      view.unmount();
    });

    describe.each(["edit", "receipt"])("%s retirement dispatch boundary", (entry) => {
      const retire = () => screen.getByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") });
      const recheck = () => screen.getByRole("button", { name: i18n.t("backupAssets.recovery.receipt.check") });
      const notSent = () => screen.findByText(i18n.t("backupAssets.recovery.receipt.retireNotSent"));
      const unknown = () => screen.findByText(i18n.t("backupAssets.recovery.receipt.retireUnknown"));
      async function prepare() {
        const user = userEvent.setup();
        const log: string[] = [];
        serveWire(log);
        const first = renderForm(log);
        await user.click(await readyToCheck());
        await reviewRegion();
        const reads: string[] = [];
        const writes: unknown[] = [];
        const wire = { revision: "2", root: "safe-root", retired: false,
          before: null as "plan" | "job" | null, after: null as "plan" | "job" | null };
        server.use(
          http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, () =>
            ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId })),
          http.get(`${API}/recovery-plans/${planId}`, () => {
            reads.push("plan");
            if ((writes.length ? wire.after : wire.before) === "plan") return HttpResponse.error();
            return ok({ ...rawPlan(wire.revision, wire.root), state: wire.retired ? "canceled" : "preflight_ready" });
          }),
          http.get(`${API}/recovery-plans/${planId}/guided-job`, () => {
            reads.push("job");
            if ((writes.length ? wire.after : wire.before) === "job") return ok({ schema_version: 1, plan_id: planId });
            return ok({ schema_version: 1, plan_id: planId, job_id: null });
          }),
          http.post(`${API}/recovery-plans/${planId}/cancel`, async ({ request }) => {
            writes.push(await request.json());
            wire.retired = true;
            return HttpResponse.error();
          }),
        );
        let view = first;
        if (entry === "edit") {
          await user.click(screen.getByRole("button", { name: i18n.t("guidedPreflight.review.edit") }));
        } else {
          first.unmount();
          view = renderForm(log);
          await screen.findByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") });
        }
        reads.length = 0;
        return { user, log, view, wire, reads, writes };
      }

      async function expectReleased() {
        if (entry === "receipt") {
          await screen.findByText(i18n.t("backupAssets.recovery.receipt.retired"));
          await userEvent.setup().click(screen.getByRole("button", { name: i18n.t("common.close") }));
        } else {
          await waitFor(() => expect(screen.getByLabelText(i18n.t("backupAssets.recovery.target.node"))).toHaveFocus());
        }
        expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
      }

      const limited = (seconds = 1) => HttpResponse.json({ code: 429, message: "稍后重试", data: { retry_after: seconds } },
        { status: 429, headers: { "Retry-After": String(seconds) } });

      it("releases only a refused cancellation, waits, and repeats both reads on a new click", async () => {
        const { user, reads, writes, wire } = await prepare();
        const before = sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY);
        server.use(http.post(`${API}/recovery-plans/${planId}/cancel`, async ({ request }) => {
          writes.push(await request.json());
          return limited(2);
        }, { once: true }));
        await user.click(retire());
        await screen.findByText(i18n.t("backupAssets.recovery.receipt.retireLimited", { seconds: 2 }));
        expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toEqual(before);
        expect(retire()).toBeDisabled();
        await user.click(retire());
        expect(reads).toEqual(["plan", "job"]);
        await screen.findByText(i18n.t("backupAssets.recovery.receipt.retireRetry"), {}, { timeout: 3500 });
        expect(retire()).toBeEnabled();
        expect(writes).toHaveLength(1);
        expect(reads).toEqual(["plan", "job"]);
        wire.root = "other-root";
        await user.click(retire());
        await notSent();
        expect(writes).toHaveLength(1);
        wire.root = "safe-root";
        await user.click(retire());
        await expectReleased();
        expect(writes).toEqual(Array(2).fill({ schema_version: 1, expected_revision: "2" }));
        expect(reads.slice(-4)).toEqual(["plan", "job", "plan", "job"]);
      });

      it.each(["proxy", "mismatch", "body only", "5xx", "post-commit 404", "read refused", "bad payload"])(
        "keeps the attempt read-only after %s", async (outcome) => {
          const { user, writes, view } = await prepare();
          const headers = { "Retry-After": "1" };
          const body = { code: 429, message: "Please wait", data: { retry_after: 1 } };
          server.use(http.post(`${API}/recovery-plans/${planId}/cancel`, async ({ request }) => {
            writes.push(await request.json());
            if (outcome === "read refused") {
              server.use(http.get(`${API}/recovery-plans/${planId}`, () => limited()));
              return ok({ ...rawPlan("3"), state: "canceled" });
            }
            if (outcome === "proxy") return HttpResponse.html("<p>Busy</p>", { status: 429, headers });
            if (outcome === "mismatch") return HttpResponse.json(body, { status: 429, headers: { "Retry-After": "3" } });
            if (outcome === "body only") return HttpResponse.json(body, { status: 429 });
            if (outcome === "bad payload") return HttpResponse.json({ ...body, data: { retry_after: 1, proxy: true } }, { status: 429, headers });
            return HttpResponse.json(body, { status: outcome === "5xx" ? 503 : 404, headers });
          }));
          await user.click(retire());
          await unknown();
          await user.click(recheck());
          await unknown();
          view.unmount();
          renderForm([]);
          await unknown();
          expect(JSON.parse(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)!)[0].cancelPlanId).toBe(planId);
          expect(writes).toHaveLength(1);
        },
      );

      it.each(["same", "replacement", "A-B-A"])("reconciles a late refusal only for the original handle (%s)", async (owner) => {
        const { user, view, writes } = await prepare();
        let release!: () => void;
        const held = new Promise<void>((resolve) => { release = resolve; });
        server.use(http.post(`${API}/recovery-plans/${planId}/cancel`, async ({ request }) => {
          writes.push(await request.json());
          await held;
          return limited();
        }, { once: true }));
        await user.click(retire());
        await waitFor(() => expect(writes).toHaveLength(1));
        view.unmount();
        const original = pendingPlan(1, "guided", recoveryPointId)!;
        if (owner !== "same") {
          if (owner === "A-B-A") { bumpAuthSessionGeneration(); bumpAuthSessionGeneration(); }
          else forgetPlan(original);
          const next = rememberPlan(1, "guided", original.key, original);
          expect(beginPlanCancellation(next, planId)).toBe(true);
        }
        const sameId = sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY);
        renderForm([]);
        await unknown();
        await act(async () => { release(); });
        if (owner === "same") {
          await screen.findByText(i18n.t("backupAssets.recovery.receipt.retireLimited", { seconds: 1 }));
          expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).not.toContain("cancelPlanId");
          await waitFor(() => expect(retire()).toBeEnabled(), { timeout: 2500 });
          await user.click(retire());
          await screen.findByText(i18n.t("backupAssets.recovery.receipt.retired"));
          expect(writes).toHaveLength(2);
        } else {
          await user.click(recheck());
          await unknown();
          expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toEqual(sameId);
          expect(writes).toHaveLength(1);
        }
      });

      it.each(["plan", "job"] as const)("rechecks both bindings on explicit retry after an incomplete %s read", async (failed) => {
        const { user, log, wire, reads, writes } = await prepare();
        wire.before = failed;
        await user.click(retire());
        await notSent();
        expect(writes).toEqual([]);
        expect(reads).toEqual(failed === "plan" ? ["plan"] : ["plan", "job"]);
        expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).not.toContain("cancelPlanId");
        wire.before = null;
        reads.length = 0;
        await user.click(retire());
        await expectReleased();
        expect(reads).toEqual(["plan", "job", "plan", "job"]);
        expect(writes).toEqual([{ schema_version: 1, expected_revision: "2" }]);
        expect(log.filter((name) => name === "create")).toHaveLength(1);
        expect(log).not.toContain("start");
      });

      it.each(["plan", "job"] as const)("never resends after a lost cancellation and failed %s read, even on reopen", async (failed) => {
        const { user, view, wire, writes } = await prepare();
        wire.after = failed;
        await user.click(retire());
        await unknown();
        expect(JSON.parse(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)!)[0].cancelPlanId).toBe(planId);
        wire.after = null;
        wire.retired = false;
        await user.click(recheck());
        await unknown();
        view.unmount();
        renderForm([]);
        await unknown();
        expect(screen.queryByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") })).toBeNull();
        expect(screen.queryByRole("button", { name: i18n.t("backupAssets.recovery.receipt.continue") })).toBeNull();
        wire.retired = true;
        await user.click(recheck());
        await screen.findByText(i18n.t("backupAssets.recovery.receipt.retired"));
        expect(writes).toHaveLength(1);
      });

      it.each(["revision", "root"] as const)("never adopts another %s after a failed read", async (changed) => {
        const { user, wire, writes } = await prepare();
        wire.before = "plan";
        await user.click(retire());
        await notSent();
        wire.before = null;
        wire[changed] = changed === "revision" ? "3" : "another-root";
        for (let click = 0; click < 2; click++) {
          await user.click(retire());
          await notSent();
        }
        expect(writes).toEqual([]);
        expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toContain(recoveryPointId);
      });

      it("does not cancel without permission or without a durable dispatch marker", async () => {
        const { user, writes } = await prepare();
        let denied = true;
        server.use(http.get(`${API}/recovery-plans/${planId}/guided-job`, () =>
          denied ? failure(403) : ok({ schema_version: 1, plan_id: planId, job_id: null })));
        await user.click(retire());
        await notSent();
        expect(writes).toEqual([]);
        denied = false;
        const storage = vi.spyOn(Storage.prototype, "setItem").mockImplementationOnce(() => {
          throw new DOMException("full", "QuotaExceededError");
        });
        try {
          await user.click(retire());
          await notSent();
          expect(writes).toEqual([]);
        } finally {
          storage.mockRestore();
        }
        await user.click(retire());
        await expectReleased();
        expect(writes).toHaveLength(1);
      });

      it("invalidates a retry during an auth change before cancellation", async () => {
        const { user, wire, writes, view } = await prepare();
        wire.before = "job";
        await user.click(retire());
        await notSent();
        let release!: () => void;
        const held = new Promise<void>((resolve) => { release = resolve; });
        let reading = false;
        server.use(http.get(`${API}/recovery-plans/${planId}/guided-job`, async () => {
          reading = true;
          await held;
          return ok({ schema_version: 1, plan_id: planId, job_id: null });
        }));
        await user.click(retire());
        await waitFor(() => expect(reading).toBe(true));
        await act(async () => { bumpAuthSessionGeneration(); bumpAuthSessionGeneration(); release(); });
        expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toBeNull();
        expect(writes).toEqual([]);
        expect(view.onRouteChange).not.toHaveBeenCalled();
      });
    });

    it.each(["unknown", "execution", "identity"])("holds the original target when retirement races %s", async (outcome) => {
      const user = userEvent.setup();
      const log: string[] = [];
      let cancels = 0;
      let jobs = 0;
      let released = false;
      let finish!: () => void;
      const delay = new Promise<void>((resolve) => { finish = resolve; });
      serveWire(log);
      const { ensureStepUpProof, onRouteChange } = renderForm(log);
      await user.click(await readyToCheck());
      await reviewRegion();
      server.use(
        http.get(`${API}/recovery-plans/${planId}`, () => ok({ ...rawPlan("2"), state: released ? "canceled" : "preflight_ready" })),
        http.get(`${API}/recovery-plans/${planId}/guided-job`, () => {
          jobs++;
          return ok({ schema_version: 1, plan_id: planId, job_id: outcome === "execution" && cancels ? jobId : null });
        }),
        http.post(`${API}/recovery-plans/${planId}/cancel`, async () => {
          cancels++;
          await delay;
          return failure(409);
        }),
      );
      await user.click(screen.getByRole("button", { name: i18n.t("guidedPreflight.review.edit") }));
      await user.click(screen.getByRole("button", { name: i18n.t("backupAssets.recovery.replan.retire") }));
      await waitFor(() => expect(cancels).toBe(1));
      expect(screen.getByRole("button", { name: checkLabel() })).toBeDisabled();
      if (outcome === "identity") {
        await act(async () => { bumpAuthSessionGeneration(); bumpAuthSessionGeneration(); finish(); });
        expect(jobs).toBe(1);
        expect(onRouteChange).not.toHaveBeenCalled();
      } else {
        finish();
        if (outcome === "execution") {
          await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
          expect(jobs).toBe(2);
        } else {
          const retry = await screen.findByRole("button", { name: i18n.t("backupAssets.recovery.receipt.check") });
          expect(retry).toHaveFocus();
          expect(screen.getByRole("button", { name: checkLabel() })).toBeDisabled();
          expect(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY)).toContain(recoveryPointId);
          released = true;
          await user.click(retry);
          await waitFor(() => expect(screen.getByLabelText(i18n.t("backupAssets.recovery.target.node"))).toBeEnabled());
          expect(jobs).toBe(3);
          expect(cancels).toBe(1);
        }
      }
      expect(log.filter((name) => name === "create")).toHaveLength(1);
      expect(log).not.toContain("start");
      expect(ensureStepUpProof).not.toHaveBeenCalled();
    });

    it("returns to the editable form from the review without authorizing anything", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      serveWire(log);
      const { ensureStepUpProof, onRouteChange } = renderForm(log);

      await user.click(await readyToCheck());
      await reviewRegion();
      await user.click(screen.getByRole("button", { name: i18n.t("guidedPreflight.review.edit") }));

      expect(screen.queryByRole("region", { name: i18n.t("guidedPreflight.review.title") })).not.toBeInTheDocument();
      expect(screen.getByLabelText(i18n.t("backupAssets.guided.form.directory"))).toBeEnabled();
      expect(screen.getByRole("button", { name: checkLabel() })).toBeEnabled();
      expect(log).toEqual(["launch-options", "create", "preflight", "launch-preview"]);
      expect(ensureStepUpProof).not.toHaveBeenCalled();
      expect(onRouteChange).not.toHaveBeenCalled();
    });

    describe("once the check window has passed", () => {
      afterEach(() => {
        vi.useRealTimers();
      });

      it("offers retirement after expiry without submitting another preflight", async () => {
        vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout", "Date"] });
        const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
        const log: string[] = [];
        serveWire(log);
        const { ensureStepUpProof } = renderForm(log);

        await user.click(await readyToCheck());
        await reviewRegion();
        // The server's check window is five minutes.
        await act(async () => {
          await vi.advanceTimersByTimeAsync(5 * 60_000 + 1_000);
        });

        expect(await screen.findByText(i18n.t("guidedPreflight.review.expired"))).toBeInTheDocument();
        expect(screen.getByRole("button", { name: confirmLabel(true) })).toBeDisabled();
        server.use(
          http.get(`${API}/recovery-plan-receipts/guided/${recoveryPointId}`, () =>
            ok({ schema_version: 1, kind: "guided", recovery_point_id: recoveryPointId, plan_id: planId })),
          http.get(`${API}/recovery-plans/${planId}/guided-preflight`, () =>
            ok({ schema_version: 1, plan_id: planId, plan_revision: "2", status: "expired", remaining_ms: 0 })),
        );
        await user.click(screen.getByRole("button", { name: i18n.t("guidedPreflight.review.recheck") }));
        expect(await screen.findByText(i18n.t("backupAssets.recovery.receipt.expired"))).toBeVisible();
        expect(log.filter((name) => name === "preflight")).toHaveLength(1);
        expect(log.filter((name) => name === "create")).toHaveLength(1);
        expect(log).not.toContain("intent");
        expect(ensureStepUpProof).not.toHaveBeenCalled();
      });
    });
  });
});
