import { act, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, describe, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import type * as CoreModule from "@/lib/api/core";
import type { RequestOptions } from "@/lib/api/core";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { server } from "@/test/mocks/server";

import { renderBackupSurface as render } from "./__tests__/test-utils";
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
  server.use(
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
      return options.preflight?.() ?? ok(rawPreflight());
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

type DispatchProps = Pick<GuidedRecoveryFormProps, "sourceOnlyNodeId" | "onBeforeDispatch" | "onDispatchRejected" | "onCancel">;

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

    it("replans once when a reused plan's preflight meets an ordinary conflict", async () => {
      const user = userEvent.setup();
      const log: string[] = [];
      const preflights = [() => failure(503), () => failure(409)];
      serveWire(log, { preflight: () => preflights.shift()?.() ?? ok(rawPreflight()) });
      const { onRouteChange } = renderForm(log);

      await user.click(await readyToCheck());
      expect(await screen.findByText(i18n.t("backupAssets.recovery.preflight.unavailable"))).toBeInTheDocument();
      await checkAndConfirm(user);

      await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
      expect(log).toEqual([
        "launch-options", "create", "preflight", "preflight", "create", "preflight", "launch-preview",
        "intent", "proof", "start",
      ]);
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
      expect(log).toEqual(["launch-options", "create", "preflight", "launch-preview", "preflight", "launch-preview"]);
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

      it("refuses the stale review and checks again on request", async () => {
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
        await user.click(screen.getByRole("button", { name: i18n.t("guidedPreflight.review.recheck") }));

        await waitFor(() => expect(log.filter((name) => name === "preflight")).toHaveLength(2));
        await waitFor(() => expect(screen.getByRole("button", { name: confirmLabel(true) })).toBeEnabled());
        expect(screen.queryByText(i18n.t("guidedPreflight.review.expired"))).not.toBeInTheDocument();
        expect(log).not.toContain("intent");
        expect(ensureStepUpProof).not.toHaveBeenCalled();
      });
    });
  });
});
