import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import type * as CoreModule from "@/lib/api/core";
import type { RequestOptions } from "@/lib/api/core";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { server } from "@/test/mocks/server";

import { renderBackupSurface as render } from "./__tests__/test-utils";
import { GuidedRecoveryForm, type GuidedRecoveryFormProps } from "./guided-recovery-form";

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

function rawPlan(revision = "1") {
  return {
    schema_version: 1, id: planId, state: "draft", revision, repository_id: repositoryId,
    recovery_point_id: recoveryPointId, target_mode: "isolated", target_node_id: 9, target_root_id: "safe-root",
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
  launch?: Record<string, unknown>;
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
    http.get(`${API}/nodes`, () => ok([{ id: 9, name: "nas-east", host: "10.0.0.9" }])),
    http.get(`${API}/settings/backup-assets/recovery/target-roots`, () => ok({
      schema_version: 1, items: [{ node_id: 9, root_id: "safe-root", safe_label: "Restore staging" }],
    })),
    http.post(`${API}/recovery-plans/guided/launch-options`, async ({ request }) => {
      await record("launch-options", request);
      return ok(options.launch ?? { schema_version: 1, status: "supported", method: "docker_compose" });
    }),
    http.post(`${API}/recovery-plans/guided`, async ({ request }) => {
      await record("create", request);
      return ok(rawPlan(), 201);
    }),
    http.post(`${API}/recovery-plans/:id/preflights`, async ({ request }) => {
      await record("preflight", request);
      return options.preflight?.() ?? ok(rawPreflight());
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

type DispatchProps = Pick<GuidedRecoveryFormProps, "onBeforeDispatch" | "onDispatchRejected">;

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

const submitLabel = (start: boolean) =>
  i18n.t(start ? "backupAssets.guided.form.submitStart" : "backupAssets.guided.form.submitFiles");

async function readyToSubmit(start: boolean) {
  const button = await screen.findByRole("button", { name: submitLabel(start) });
  await waitFor(() => expect(button).toBeEnabled());
  return button;
}

describe("GuidedRecoveryForm", () => {
  it("lets a detected Compose start be turned off, then asks for one bound proof between intent and Start", async () => {
    const user = userEvent.setup();
    const log: string[] = [];
    const calls = serveWire(log);
    const { onRouteChange, ensureStepUpProof } = renderForm(log);

    const startBox = await screen.findByRole("checkbox", { name: i18n.t("backupAssets.guided.launch.start") });
    expect(startBox).toBeChecked();
    await user.click(startBox);
    expect(startBox).not.toBeChecked();
    const directory = screen.getByLabelText(i18n.t("backupAssets.guided.form.directory"));
    await user.clear(directory);
    await user.type(directory, "apps/kuma-restored");

    await user.click(await readyToSubmit(false));

    await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
    expect(onRouteChange).toHaveBeenCalledTimes(1);
    expect(log).toEqual(["launch-options", "create", "preflight", "intent", "proof", "start"]);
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
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    await user.click(await readyToSubmit(false));

    await waitFor(() => expect(log).toContain("start"));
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

    await user.click(await readyToSubmit(true));

    expect(await screen.findByText(i18n.t("backupAssets.guided.blocked.node"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.guided.blocked.space"))).toBeInTheDocument();
    expect(log).toEqual(["launch-options", "create", "preflight"]);
    expect(ensureStepUpProof).not.toHaveBeenCalled();
    expect(onRouteChange).not.toHaveBeenCalled();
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

    await user.click(await readyToSubmit(true));

    expect(await screen.findByText(i18n.t("backupAssets.guided.unknown.body"))).toBeInTheDocument();
    expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId: null });
    expect(screen.getByRole("button", { name: submitLabel(true) })).toBeDisabled();

    // No job yet after a sent Start is not proof of no effect: keep the read-only check, offer no resubmit.
    await user.click(check());
    expect(await screen.findByText(i18n.t("backupAssets.guided.unknown.noJobYet"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("backupAssets.guided.nothingWritten"))).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: submitLabel(true) })).toBeDisabled();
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

    await user.click(await readyToSubmit(true));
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

    await user.click(await readyToSubmit(true));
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

    await user.click(await readyToSubmit(true));

    expect(await screen.findByText(i18n.t("backupAssets.guided.error.unavailable"))).toBeInTheDocument();
    expect(log).not.toContain("start");
    expect(onRouteChange).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: submitLabel(true) })).toBeEnabled();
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

    await user.click(await readyToSubmit(true));

    expect(await screen.findByText(i18n.t("backupAssets.guided.error.rate_limited", { count: 1 }))).toBeInTheDocument();
    expect(onDispatchRejected).toHaveBeenCalledWith(planId);
    expect(onRouteChange).not.toHaveBeenCalled();
    expect(log).not.toContain("guided-job");
    const submit = screen.getByRole("button", { name: submitLabel(true) });
    expect(submit).toBeDisabled();

    await waitFor(() => expect(submit).toBeEnabled(), { timeout: 3_000 });
    expect(log.filter((name) => name === "start")).toHaveLength(1);

    await user.click(submit);

    await waitFor(() => expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId }));
    expect(log).not.toContain("guided-job");
    expect(ensureStepUpProof).toHaveBeenCalledTimes(2);
    expect(onBeforeDispatch).toHaveBeenCalledTimes(2);
    const starts = calls.filter((call) => call.name === "start");
    expect(starts).toHaveLength(2);
    expect(starts[1]!.idempotencyKey).not.toBe(starts[0]!.idempotencyKey);
  });
});
