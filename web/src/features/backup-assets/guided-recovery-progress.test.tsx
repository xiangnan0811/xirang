import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import { formatBytes } from "@/lib/utils";
import { server } from "@/test/mocks/server";

import { renderBackupSurface as render } from "./__tests__/test-utils";
import { GuidedRecoveryProgress } from "./guided-recovery-progress";

const API = "/api/v1";
const planId = "1".repeat(32);
const jobId = "6".repeat(32);

const ok = (data: unknown) => HttpResponse.json({ code: 0, message: "ok", data });

function rawJob(state: string, progress: Record<string, number> = {}, overrides: Record<string, unknown> = {}) {
  return {
    schema_version: 1, id: jobId, plan_id: planId, state, revision: "3", target_mode: "isolated",
    target_node_id: 9, target_root_id: "safe-root", estimated_items: 4, estimated_bytes: 4096,
    progress: {
      total_items: 4, completed_items: 0, succeeded_items: 0, skipped_items: 0, failed_items: 0, bytes_written: 0,
      ...progress,
    },
    created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:01:00Z",
    ...overrides,
  };
}

const done = { completed_items: 4, succeeded_items: 4, bytes_written: 4096 };

function rawDelivery(phase: string, overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    schema_version: 1, job_id: jobId, phase, files_published: !["awaiting_files", "publishing"].includes(phase),
    start_requested: true, destination: "apps/kuma-restored", ...overrides,
  };
}

/**
 * Serves each read from a script; the last entry repeats once the script runs out. Delivery reads after
 * the first wait for `gate`, so the test observes each persisted phase before the next one is served.
 */
function serveProgress(jobs: unknown[], deliveries: unknown[], lookups: unknown[] = [], gate?: () => Promise<void>) {
  const reads: string[] = [];
  const next = (script: unknown[]) => (script.length > 1 ? script.shift() : script[0]);
  server.use(
    http.get(`${API}/nodes`, () => ok([{ id: 9, name: "nas-east", host: "10.0.0.9" }])),
    http.get(`${API}/settings/backup-assets/recovery/target-roots`, () => ok({
      schema_version: 1, items: [{ node_id: 9, root_id: "safe-root", safe_label: "Restore staging" }],
    })),
    http.get(`${API}/recovery-plans/:id/guided-job`, () => {
      reads.push("guided-job");
      return ok(next(lookups));
    }),
    http.get(`${API}/recovery-jobs/:id/delivery`, async () => {
      const served = reads.filter((read) => read === "delivery").length;
      reads.push("delivery");
      if (gate && served > 0) await gate();
      return ok(next(deliveries));
    }),
    http.get(`${API}/recovery-jobs/:id`, () => {
      reads.push("job");
      return ok(next(jobs));
    }),
    http.all(`${API}/recovery-plans/*`, ({ request }) => {
      if (request.method !== "GET") reads.push(`unexpected:${request.method}`);
      return HttpResponse.json({ code: 404, message: "missing" }, { status: 404 });
    }),
  );
  return reads;
}

/** Releases one gated delivery read per call. */
function stepper() {
  let release!: () => void;
  let opened = new Promise<void>((resolve) => { release = resolve; });
  return {
    gate: () => opened,
    step: () => {
      const current = release;
      opened = new Promise<void>((resolve) => { release = resolve; });
      current();
    },
  };
}

const P = "backupAssets.guided.progress";
/** The current language's copy as a pattern; every `ANY` value matches any text. */
const copy = (key: string, values: Record<string, string | number> = {}) => new RegExp(
  i18n.t(`${P}.${key}`, values).replace(/[.*+?^${}()|[\]\\]/g, "\\$&").replaceAll("ANY", ".+?"),
);
/** The page's own status: the first live status in the region, holding the status badge. */
const statusBadge = () => screen.getAllByRole("status")[0]!;
const showsStatus = (key: string) => waitFor(() => expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.${key}`)));
const cancelButton = () => screen.queryByRole("button", { name: i18n.t(`${P}.cancel.action`) });
const details = async () => (await screen.findByText(i18n.t(`${P}.details.title`))).closest("details")!;
const managePanel = async () => (await screen.findByText(i18n.t(`${P}.manage.title`))).closest("details")!;
const filesBar = () => screen.getByRole("progressbar", { name: i18n.t(`${P}.transfer.label`) });
const transferText = (done: number, total: number, completed: number, items: number) => i18n.t(`${P}.transfer.value`, {
  done: formatBytes(done), total: formatBytes(total), completed: String(completed), items: String(items),
});
const stepStatuses = () => within(screen.getByRole("list", { name: i18n.t(`${P}.stepsLabel`) }))
  .getAllByRole("listitem")
  .map((item) => ["done", "failed", "unknown", "active", "partial", "pending"]
    .find((status) => item.textContent?.includes(` — ${i18n.t(`${P}.stepStatus.${status}`)}`)));

describe("GuidedRecoveryProgress", () => {
  it("reattaches a plan-only route read-only, then shows files and app readiness from persisted phases", async () => {
    const { gate, step } = stepper();
    const reads = serveProgress(
      [rawJob("running", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }), rawJob("succeeded", done)],
      [rawDelivery("awaiting_files"), rawDelivery("checking"), rawDelivery("succeeded")],
      [{ schema_version: 1, plan_id: planId, job_id: jobId }],
      gate,
    );
    const onRouteChange = vi.fn();
    render(<GuidedRecoveryProgress planId={planId} jobId={null} onRouteChange={onRouteChange} pollIntervalMs={5} />);

    await showsStatus("receiving");
    expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId });
    expect(filesBar()).toHaveAttribute("aria-valuenow", "1024");
    expect(filesBar()).toHaveAttribute("aria-valuetext", transferText(1024, 4096, 2, 4));
    expect(screen.getByText(transferText(1024, 4096, 2, 4))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t(`${P}.app`))).not.toBeInTheDocument();

    step();
    await showsStatus("checking");
    expect(stepStatuses().slice(0, 4)).toEqual(["done", "done", "done", "done"]);
    step();
    await showsStatus("running");
    expect(screen.getByText(i18n.t(`${P}.verifyBusiness`))).toBeVisible();
    // The badge already says it; no app row repeats it.
    expect(screen.queryByText(i18n.t(`${P}.app`))).not.toBeInTheDocument();
    expect(screen.getByText(/Restore staging \/ apps\/kuma-restored/)).toBeInTheDocument();
    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();

    const settled = reads.length;
    await new Promise((resolve) => setTimeout(resolve, 40));
    expect(reads).toHaveLength(settled);
    expect(reads.filter((read) => read === "guided-job")).toHaveLength(1);
    expect(reads.some((read) => read.startsWith("unexpected"))).toBe(false);
  });

  it("distinguishes a missing workspace from a failed guided delivery without claiming cleanup", async () => {
    serveProgress(
      [rawJob("needs_attention", {}, {
        failure_category: "guided_delivery_failed",
        workspace_cleanup: { status: "retry", reason: "workspace_missing", retry_at: "2026-12-07T09:00:00Z" },
      })],
      [rawDelivery("failed", { failure_code: "unavailable", files_published: false })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);
    expect(await screen.findByText(i18n.t("backupAssets.recovery.job.workspace.workspace_missing"))).toBeInTheDocument();
    expect(screen.getByText(/Automatic recheck|自动复查/)).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("backupAssets.recovery.job.workspace.cleaned"))).not.toBeInTheDocument();
    expect(screen.queryByText(i18n.t("backupAssets.recovery.job.workspace.identity_changed"))).not.toBeInTheDocument();
  });

  it("stops cleanup polling on R09 stopped+workspace_missing without claiming cleanup", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout", "Date"] });
    const reads = serveProgress(
      [rawJob("needs_attention", {}, {
        failure_category: "guided_delivery_failed",
        workspace_cleanup: { status: "stopped", reason: "workspace_missing" },
      })],
      [rawDelivery("failed", { failure_code: "unavailable", files_published: false })],
    );
    const view = render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);
    try {
      const stopped = await screen.findByText(i18n.t(`${P}.workspaceStopped`));
      const failure = screen.getByText(i18n.t(`${P}.failure.unavailable`));
      expect(failure.compareDocumentPosition(stopped) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(screen.getByText(i18n.t("backupAssets.recovery.job.workspace.title"))).toBeInTheDocument();
      expect(screen.queryByText(i18n.t("backupAssets.recovery.job.workspace.workspace_missing"))).not.toBeInTheDocument();
      expect(screen.queryByText(i18n.t("backupAssets.recovery.job.workspace.cleaned"))).not.toBeInTheDocument();
      expect(screen.queryByText(/Automatic recheck no earlier than|系统最早于.*自动复查/)).not.toBeInTheDocument();
      await act(async () => { await vi.advanceTimersByTimeAsync(600_000); });
      expect(reads.filter((read) => read === "job")).toHaveLength(1);
    } finally {
      view.unmount();
      vi.useRealTimers();
    }
  });

  it("stops cleanup polling when a retry transitions to R09 stopped+workspace_missing", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout", "Date"] });
    const retry = { status: "retry", reason: "workspace_missing", retry_at: new Date(Date.now() + 90_000).toISOString() };
    const reads = serveProgress(
      [
        rawJob("needs_attention", {}, { failure_category: "guided_delivery_failed", workspace_cleanup: retry }),
        rawJob("needs_attention", {}, {
          failure_category: "guided_delivery_failed",
          workspace_cleanup: { status: "stopped", reason: "workspace_missing" },
        }),
      ],
      [rawDelivery("failed", { failure_code: "unavailable", files_published: false })],
    );
    const view = render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);
    try {
      expect(await screen.findByText(/Automatic recheck|自动复查/)).toBeInTheDocument();
      await act(async () => { await vi.advanceTimersByTimeAsync(90_000); });
      expect(await screen.findByText(i18n.t(`${P}.workspaceStopped`))).toBeInTheDocument();
      expect(screen.queryByText(i18n.t("backupAssets.recovery.job.workspace.cleaned"))).not.toBeInTheDocument();
      await act(async () => { await vi.advanceTimersByTimeAsync(600_000); });
      expect(reads.filter((read) => read === "job")).toHaveLength(2);
    } finally {
      view.unmount();
      vi.useRealTimers();
    }
  });

  it("shows the fidelity limitation without suggesting a business login after database failure", async () => {
    serveProgress(
      [rawJob("needs_attention", done, { failure_category: "guided_delivery_failed" })],
      [rawDelivery("failed", {
        failure_code: "launch_failed",
        database_status: "failed",
        business_status: "unverified",
        fidelity_limited: true,
        app_started: false,
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    const evidence = within(await screen.findByTestId("guided-evidence"));
    expect(evidence.getByText(i18n.t(`${P}.evidence.files`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.delivered`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.database`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.failed`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.start`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.not_started`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.readiness`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.not_started`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.business`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.unverified`));
    expect(screen.getByText(i18n.t(`${P}.fidelityLimited`))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t(`${P}.verifyBusiness`))).toBeNull();
  });

  it("shows legacy receipts without database_status as not reported and offers read-only recheck on unknown outcomes without POSTing", async () => {
    const user = userEvent.setup();
    const reads = serveProgress(
      [rawJob("succeeded", done)],
      [rawDelivery("unknown", { failure_code: "dispatch_unknown" })],
    );
    const mutations: string[] = [];
    server.use(
      http.post(`${API}/recovery-jobs/:id/*`, ({ request }) => {
        mutations.push(new URL(request.url).pathname);
        return HttpResponse.json({ code: 500, message: "unexpected" }, { status: 500 });
      }),
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    const evidence = within(await screen.findByTestId("guided-evidence"));
    expect(evidence.getByText(i18n.t(`${P}.evidence.database`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.not_reported`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.business`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.unverified`));

    const before = reads.filter((read) => read === "delivery").length;
    await user.click(screen.getByRole("button", { name: i18n.t(`${P}.readOnlyRecheck.action`) }));
    await waitFor(() => expect(reads.filter((read) => read === "delivery").length).toBeGreaterThan(before));
    expect(mutations).toEqual([]);
  });

  it("keeps a failed delivery's real cause and published files visible", async () => {
    serveProgress(
      [rawJob("succeeded", done, {
        workspace_cleanup: { status: "retry", reason: "marker_missing", retry_at: "2026-12-07T02:00:00Z" },
      })],
      [rawDelivery("failed", { failure_code: "launch_failed" })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t(`${P}.failure.launch_failed`))).toBeInTheDocument();
    expect(screen.getByText(i18n.t(`${P}.filesKept`))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.recovery.job.workspace.marker_missing"))).toBeInTheDocument();
    expect(screen.getByText(/Automatic recheck|自动复查/)).toBeInTheDocument();
    // An older server sends no progress: nothing observational is invented.
    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
    expect(screen.queryByText(copy("current.uploading", { position: "ANY" }))).not.toBeInTheDocument();
  });

  it("shows no-start delivered files with PG import failure, role dependency reason, and no startup blame", async () => {
    serveProgress(
      [rawJob("needs_attention", done, { failure_category: "guided_delivery_failed" })],
      [rawDelivery("failed", {
        files_published: true,
        start_requested: false,
        failure_code: "launch_failed",
        database_status: "failed",
        database_reason: "pg_role_blocked",
        business_status: "unverified",
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    // Single primary alert using the role dependency explanation, never generic app launch failure.
    expect(await screen.findAllByText(i18n.t("backupAssets.guided.error.pg_role_blocked"))).toHaveLength(1);
    expect(screen.queryByText(i18n.t(`${P}.failure.launch_failed`))).not.toBeInTheDocument();
    expect(screen.getByText(i18n.t(`${P}.filesKept`))).toBeInTheDocument();
    expect(stepStatuses()).toEqual(["done", "done", "done", "done", "failed"]);

    const evidence = within(screen.getByTestId("guided-evidence"));
    expect(evidence.getByText(i18n.t(`${P}.evidence.files`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.delivered`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.database`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.failed`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.start`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.not_requested`));
  });

  it("keeps database imported and exposes container-ID commands when app startup fails after import", async () => {
    const pgId = "a".repeat(64);
    serveProgress(
      [rawJob("needs_attention", done, { failure_category: "guided_delivery_failed" })],
      [rawDelivery("failed", {
        files_published: true,
        start_requested: true,
        app_started: false,
        failure_code: "launch_failed",
        database_status: "imported",
        database_container_ids: [pgId],
        business_status: "unverified",
        management: "compose",
        project_name: `xirang-${jobId}`,
        services: [],
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t(`${P}.failure.database_imported_launch_failed`))).toBeInTheDocument();
    expect(stepStatuses()).toEqual(["done", "done", "done", "done", "done", "failed", "pending"]);

    const evidence = within(screen.getByTestId("guided-evidence"));
    expect(evidence.getByText(i18n.t(`${P}.evidence.files`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.delivered`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.database`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.imported`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.start`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.not_started`));

    const manage = await managePanel();
    expect(manage).toHaveTextContent(i18n.t(`${P}.manage.commandsDatabaseContainers`));
    expect(manage).toHaveTextContent(`docker ps -a --filter id=${pgId}`);
    expect(manage).toHaveTextContent(`docker logs --tail 200 ${pgId}`);
    expect(manage).not.toHaveTextContent("docker compose");
  });

  it("does not infer a Compose management file from an imported database without container evidence", async () => {
    serveProgress([rawJob("needs_attention", done, { failure_category: "guided_delivery_failed" })], [rawDelivery("failed", {
      app_started: false, failure_code: "launch_failed", database_status: "imported",
      management: "compose", project_name: `xirang-${jobId}`, services: [],
    })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} />);
    expect(await screen.findByText(i18n.t(`${P}.failure.database_imported_launch_failed`))).toBeVisible();
    expect(screen.queryByText(i18n.t(`${P}.manage.title`))).toBeNull();
  });
  it("shows database unknown with read-only recheck when dispatch outcome is unknown without app start", async () => {
    serveProgress(
      [rawJob("needs_attention", done, { failure_category: "partial_write" })],
      [rawDelivery("unknown", {
        files_published: true,
        start_requested: false,
        failure_code: "dispatch_unknown",
        database_status: "unknown",
        business_status: "unverified",
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    expect(await screen.findByText(i18n.t(`${P}.failure.dispatch_unknown_database`))).toBeInTheDocument();
    expect(stepStatuses()).toEqual(["done", "done", "done", "done", "unknown"]);
    expect(screen.getByRole("button", { name: i18n.t(`${P}.readOnlyRecheck.action`) })).toBeInTheDocument();

    const evidence = within(screen.getByTestId("guided-evidence"));
    expect(evidence.getByText(i18n.t(`${P}.evidence.files`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.delivered`));
    expect(evidence.getByText(i18n.t(`${P}.evidence.database`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.unknown`));
  });

  it("projects historical whole-package PostgreSQL management commands by container ID without management metadata", async () => {
    const pgId = "c".repeat(64);
    serveProgress(
      [rawJob("succeeded", done)],
      [rawDelivery("succeeded", {
        files_published: true,
        start_requested: false,
        database_status: "imported",
        database_container_ids: [pgId],
        business_status: "unverified",
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await showsStatus("published");
    expect(stepStatuses()).toEqual(["done", "done", "done", "done", "done"]);
    const manage = await managePanel();
    expect(manage).toHaveTextContent(i18n.t(`${P}.manage.databaseContainers`));
    expect(manage).toHaveTextContent(`docker stop ${pgId}`);
    expect(manage).toHaveTextContent(`docker start ${pgId}`);
    expect(manage).not.toHaveTextContent("docker compose");
  });

  it("shows canceled database as failed instead of pending when canceled before dispatch", async () => {
    serveProgress(
      [rawJob("canceled")],
      [rawDelivery("awaiting_files", {
        files_published: false,
        start_requested: true,
        database_status: "pending",
        business_status: "unverified",
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await showsStatus("canceled");
    const evidence = within(screen.getByTestId("guided-evidence"));
    expect(evidence.getByText(i18n.t(`${P}.evidence.database`)).nextElementSibling)
      .toHaveTextContent(i18n.t(`${P}.evidence.status.failed`));
    expect(screen.queryByRole("button", { name: i18n.t(`${P}.readOnlyRecheck.action`) })).not.toBeInTheDocument();
  });

  it.each([
    { published: false, startRequested: true },
    { published: true, startRequested: true },
    { published: true, startRequested: false },
  ])("shows the execution limit with files published=$published and start requested=$startRequested", async ({ published, startRequested }) => {
    serveProgress(
      [{ ...rawJob("needs_attention", published ? done : {}), failure_category: "guided_delivery_failed" }],
      [rawDelivery("failed", { failure_code: "execution_timeout", files_published: published, start_requested: startRequested })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t(`${P}.failure.execution_timeout`))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t(`${P}.failure.generic`))).not.toBeInTheDocument();
    expect(stepStatuses()[3]).toBe(published ? "done" : "pending");
    expect(Boolean(screen.queryByText(i18n.t(`${P}.filesKept`)))).toBe(published);
  });

  it("provides the execution limit message in both supported languages", async () => {
    await i18n.loadLanguages(["en", "zh"]);
    expect(i18n.getFixedT("en")(`${P}.failure.execution_timeout`)).toBe("The job reached its execution time limit.");
    expect(i18n.getFixedT("zh")(`${P}.failure.execution_timeout`)).toBe("作业已达到执行时限。");
  });

  it("shows the actual full path of a restore planned by path after a reload", async () => {
    serveProgress(
      [{ ...rawJob("succeeded", done), target_root_id: "g-5f1c2a" }],
      [rawDelivery("published", {
        start_requested: false, destination: "kuma-restored", absolute_destination: "/opt/kuma-restored",
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    await showsStatus("published");
    const folder = screen.getByText(i18n.t(`${P}.folder`)).nextElementSibling!;
    await waitFor(() => expect(folder).toHaveTextContent(/^nas-east · \/opt\/kuma-restored$/));
  });

  it("marks only the unconfirmed start as unknown and keeps the delivered steps done", async () => {
    serveProgress(
      [rawJob("succeeded", done)],
      [rawDelivery("unknown", { failure_code: "dispatch_unknown" })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t(`${P}.failure.dispatch_unknown`))).toBeInTheDocument();
    expect(stepStatuses()).toEqual(["done", "done", "done", "done", "unknown", "pending"]);
  });

  it("explains a capacity failure before any files were written", async () => {
    serveProgress(
      [rawJob("queued")],
      [rawDelivery("failed", { failure_code: "insufficient_space", files_published: false })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t(`${P}.failure.insufficient_space`))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t(`${P}.filesKept`))).not.toBeInTheDocument();
  });

  it("shows an unconfirmed plan-only route as no job yet and re-reads only on Check status", async () => {
    const user = userEvent.setup();
    const reads = serveProgress(
      [rawJob("queued")],
      [rawDelivery("awaiting_files")],
      [{ schema_version: 1, plan_id: planId, job_id: null }, { schema_version: 1, plan_id: planId, job_id: jobId }],
    );
    const onRouteChange = vi.fn();
    render(<GuidedRecoveryProgress planId={planId} jobId={null} onRouteChange={onRouteChange} pollIntervalMs={5} />);

    const check = await screen.findByRole("button", { name: i18n.t("backupAssets.guided.unknown.check") });
    expect(screen.getByText(i18n.t("backupAssets.guided.unknown.noJobYet"))).toBeInTheDocument();
    expect(screen.getAllByRole("button")).toHaveLength(1);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(reads).toEqual(["guided-job"]);

    await user.click(check);

    await showsStatus("preparing");
    expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId });
    expect(reads.filter((read) => read === "guided-job")).toHaveLength(2);
    expect(reads.some((read) => read.startsWith("unexpected"))).toBe(false);
  });

  const iso = (offsetMs: number) => new Date(Date.now() + offsetMs).toISOString();
  const live = (overrides: Record<string, unknown> = {}) => ({
    stage: "uploading", started_at: iso(-497_000), deadline_at: iso(7_200_000 - 497_000), updated_at: iso(-2_000),
    item_index: 3, item_bytes: 4_000_000, transferred_bytes: 1_000_000, bytes_per_second: 51_200, ssh_connect_ms: 1_840,
    attempt_id: "b".repeat(32),
    ...overrides,
  });
  const running = rawJob("running", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }, { estimated_bytes: 8_000_000 });
  const networkCopy = new RegExp(["slow_connection", "disconnected", "timeout"]
    .map((issue) => copy(`network.${issue}`, { time: "ANY" }).source).join("|"));

  it("adds the uploading item to the files bar, names it, and keeps rate and connection setup in the details", async () => {
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live({ network_issue: "slow_connection" }) })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await showsStatus("receiving");
    const shown = transferText(1_001_024, 8_000_000, 2, 4);
    expect(filesBar()).toHaveAttribute("aria-valuenow", "1001024");
    expect(filesBar()).toHaveAttribute("aria-valuetext", shown);
    expect(screen.getByText(shown)).toBeInTheDocument();
    expect(screen.getByText(
      `${i18n.t(`${P}.current.uploading`, { position: "3/4" })} · ${formatBytes(1_000_000)} / ${formatBytes(4_000_000)}`,
    )).toBeInTheDocument();
    expect(screen.getByText(i18n.t(`${P}.timing.elapsed`)).nextElementSibling)
      .toHaveTextContent(copy("live.duration.minutes", { minutes: 8, seconds: "ANY" }));
    expect(screen.queryByText(i18n.t(`${P}.timing.total`))).not.toBeInTheDocument();

    const panel = await details();
    expect(panel).not.toHaveAttribute("open");
    expect(panel).toHaveTextContent(i18n.t(`${P}.live.rateValue`, { rate: formatBytes(51_200) }));
    expect(panel).toHaveTextContent(copy("live.sshValue", { ms: "ANY" }));
    expect(panel).toHaveTextContent(copy("timing.limitLeft", {
      time: "ANY", left: i18n.t(`${P}.live.duration.hours`, { hours: 1, minutes: 51, seconds: "ANY" }),
    }));
    // Slow is information, never an alert.
    expect(screen.getByText(i18n.t(`${P}.network.slow_connection`))).toBeInTheDocument();
    const region = screen.getByRole("region", { name: i18n.t(`${P}.title`) });
    expect(within(region).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the reported verification as the item's own size and never a stale operation", async () => {
    const total = 199_602_755;
    const job = rawJob(
      "running", { total_items: 7, completed_items: 5, succeeded_items: 5, bytes_written: 197 },
      { estimated_items: 7, estimated_bytes: total },
    );
    serveProgress([job], [rawDelivery("awaiting_files", {
      progress: live({
        stage: "verifying", item_index: 6, item_bytes: 199_602_176, transferred_bytes: 199_602_176,
        verified_bytes: 598_806_528, operation: "prepare", bytes_per_second: null,
      }),
    })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await showsStatus("verifying");
    const shown = transferText(197 + 199_602_176, total, 5, 7);
    expect(shown).toContain("190.4 MB");
    expect(filesBar()).toHaveAttribute("aria-valuetext", shown);
    expect(screen.getByText(shown)).toBeInTheDocument();
    expect(screen.getByText(`${i18n.t(`${P}.current.verifying`, { position: "6/7" })} · 190.4 MB`)).toBeInTheDocument();
    // Neither the cumulative read-back volume nor the operation left from an earlier stage appears anywhere.
    expect(document.body).not.toHaveTextContent("571.1 MB");
    expect(document.body).not.toHaveTextContent("197 B");
    expect(document.body).not.toHaveTextContent(i18n.t(`${P}.live.operations.prepare`));
    // Receiving is not complete as a batch, and verification of this item is under way.
    expect(stepStatuses().slice(0, 4)).toEqual(["done", "partial", "active", "pending"]);
  });

  it("never counts the committed item twice nor moves the files bar back across reads", async () => {
    const { gate, step } = stepper();
    const job = (completed: number, bytes: number) => rawJob(
      "running", { completed_items: completed, succeeded_items: completed, bytes_written: bytes }, { estimated_bytes: 8_000_000 },
    );
    const reads = serveProgress(
      [job(2, 2_000_000), job(3, 5_000_000), job(2, 2_000_000)],
      [
        rawDelivery("awaiting_files", { progress: live({ item_bytes: 3_000_000, transferred_bytes: 1_000_000 }) }),
        // The job read already includes item 3; the delivery still reports it.
        rawDelivery("awaiting_files", { progress: live({ stage: "verifying", item_bytes: 3_000_000, transferred_bytes: 3_000_000 }) }),
        // A lagging job read beside the next item.
        rawDelivery("awaiting_files", { progress: live({ stage: "preparing", item_index: 4, item_bytes: null, transferred_bytes: null }) }),
      ],
      [],
      gate,
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    await waitFor(() => expect(filesBar()).toHaveAttribute("aria-valuenow", "3000000"));
    step();
    await waitFor(() => expect(filesBar()).toHaveAttribute("aria-valuenow", "5000000"));
    step();
    await waitFor(() => expect(reads.filter((read) => read === "delivery").length).toBeGreaterThan(3));
    // The lagging read is not consistent with the next item, so no current item is named from it.
    expect(screen.queryByText(copy("current.preparing", { position: "ANY" }))).not.toBeInTheDocument();
    expect(filesBar()).toHaveAttribute("aria-valuenow", "5000000");
    expect(filesBar()).toHaveAttribute("aria-valuetext", transferText(5_000_000, 8_000_000, 2, 4));
  });

  it("drops the previous attempt's unconfirmed upload after a takeover with the same acceptance time", async () => {
    const { gate, step } = stepper();
    const job = rawJob("running", { completed_items: 2, succeeded_items: 2, bytes_written: 2_000_000 }, { estimated_bytes: 8_000_000 });
    serveProgress(
      [job],
      [
        rawDelivery("awaiting_files", { progress: live({ item_bytes: 3_000_000, transferred_bytes: 2_900_000 }) }),
        // The new worker attempt keeps `started_at` but reports its own attempt, still preparing item 3.
        rawDelivery("awaiting_files", {
          progress: live({ stage: "preparing", attempt_id: "c".repeat(32), item_bytes: 3_000_000, transferred_bytes: null }),
        }),
      ],
      [],
      gate,
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    await waitFor(() => expect(filesBar()).toHaveAttribute("aria-valuenow", "4900000"));
    step();
    expect(await screen.findByText(i18n.t(`${P}.current.preparing`, { position: "3/4" }))).toBeInTheDocument();
    expect(filesBar()).toHaveAttribute("aria-valuenow", "2000000");
    expect(filesBar()).toHaveAttribute("aria-valuetext", transferText(2_000_000, 8_000_000, 2, 4));
  });

  it("names a quiet period without claiming a connection problem", async () => {
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live({ updated_at: iso(-120_000) }) })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    expect(await screen.findByText(copy("quiet", { time: "ANY" }))).toBeInTheDocument();
    expect(screen.queryByText(networkCopy)).not.toBeInTheDocument();
  });

  it("keeps the last view as a last observation when this browser cannot refresh, without blaming the node", async () => {
    const reads = serveProgress([running], [rawDelivery("awaiting_files", { progress: live({ updated_at: iso(-120_000) }) })]);
    let deliveryReads = 0;
    server.use(http.get(`${API}/recovery-jobs/:id/delivery`, () => {
      deliveryReads += 1;
      reads.push("delivery");
      return deliveryReads === 1
        ? ok(rawDelivery("awaiting_files", { progress: live({ updated_at: iso(-120_000) }) }))
        : HttpResponse.json({ code: 503, message: "unavailable" }, { status: 503 });
    }));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(copy("stale", { time: "ANY" }))).toBeInTheDocument();
    // Nothing is claimed as happening now: no current item, no current operation, no quiet period.
    expect(screen.queryByText(copy("current.uploading", { position: "ANY" }))).not.toBeInTheDocument();
    expect(await details()).toHaveTextContent(i18n.t(`${P}.live.lastRate`));
    expect(screen.queryByText(copy("quiet", { time: "ANY" }))).not.toBeInTheDocument();
    expect(screen.queryByText(networkCopy)).not.toBeInTheDocument();
  });

  it("shows a real disconnect and the stage where a failed restore stopped", async () => {
    serveProgress(
      [{ ...rawJob("needs_attention", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }), failure_category: "guided_delivery_failed" }],
      [rawDelivery("failed", {
        files_published: false, failure_code: "execution_timeout", stopped_stage: "uploading",
        finished_at: iso(-1_000), progress: live({ network_issue: "disconnected" }),
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t(`${P}.failure.execution_timeout`))).toBeInTheDocument();
    expect(await details()).toHaveTextContent(`${i18n.t(`${P}.timing.stopped`)}${i18n.t(`${P}.live.stages.uploading`)}`);
    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
    // Worded as something that happened during the restore, not as a restore still going on.
    expect(screen.getByText(copy("networkStopped.disconnected", { time: "ANY" }))).toBeInTheDocument();
    expect(screen.queryByText(copy("network.disconnected", { time: "ANY" }))).not.toBeInTheDocument();
    expect(cancelButton()).not.toBeInTheDocument();
  });

  it.each([
    { outcome: "succeeded", overrides: {}, summary: "published" },
    { outcome: "failed", overrides: { failure_code: "unavailable" }, summary: "failed" },
  ])("keeps following a files-only restore after delivery until the server settles it as $outcome", async ({ outcome, overrides, summary }) => {
    const { gate, step } = stepper();
    const reads = serveProgress(
      [rawJob("succeeded", done)],
      [
        rawDelivery("published", { start_requested: false }),
        rawDelivery("published", { start_requested: false }),
        rawDelivery(outcome, { start_requested: false, ...overrides }),
      ],
      [],
      gate,
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    // Delivered is shown, but it is not the final result: the page keeps reading and keeps counting time.
    await showsStatus("published");
    expect(screen.getByText(i18n.t(`${P}.timing.elapsed`))).toBeInTheDocument();
    await waitFor(() => expect(reads.filter((read) => read === "delivery")).toHaveLength(2));
    step();
    await waitFor(() => expect(reads.filter((read) => read === "delivery")).toHaveLength(3));
    expect(screen.getByText(i18n.t(`${P}.timing.elapsed`))).toBeInTheDocument();
    step();

    // Settled: the running clock stops. This older server recorded no finish, so no total is claimed either.
    await waitFor(() => expect(screen.queryByText(i18n.t(`${P}.timing.elapsed`))).not.toBeInTheDocument());
    expect(screen.queryByText(i18n.t(`${P}.timing.total`))).not.toBeInTheDocument();
    await showsStatus(summary);
    if (outcome === "failed") {
      expect(screen.getByText(i18n.t(`${P}.failure.unavailable`))).toBeInTheDocument();
      expect(screen.getByText(i18n.t(`${P}.filesKept`))).toBeInTheDocument();
    }
    const settled = reads.length;
    await new Promise((resolve) => setTimeout(resolve, 40));
    expect(reads).toHaveLength(settled);
  });

  it("drops the slow-link hint once the restore has stopped", async () => {
    serveProgress([rawJob("succeeded", done)], [rawDelivery("succeeded", {
      start_requested: false, progress: live({ stage: "publishing", network_issue: "slow_connection" }),
    })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await showsStatus("published");
    expect(screen.queryByText(networkCopy)).not.toBeInTheDocument();
  });

  it("does not offer Cancel once publication has been dispatched, nor show a per-item position for it", async () => {
    serveProgress([rawJob("succeeded", done)], [rawDelivery("publishing", { progress: live({ stage: "publishing" }) })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await showsStatus("publishing");
    expect(cancelButton()).not.toBeInTheDocument();
    expect(await details()).toHaveTextContent(i18n.t(`${P}.live.stages.publishing`));
    expect(screen.queryByText(copy("current.uploading", { position: "ANY" }))).not.toBeInTheDocument();
  });

  it("clears an unconfirmed cancel answer once a fresh read confirms the cancellation", async () => {
    const user = userEvent.setup();
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    server.use(http.post(`${API}/recovery-jobs/:id/cancel`, () => {
      // The request reached the server but its answer was lost.
      server.use(http.get(`${API}/recovery-jobs/:id`, () => ok(
        rawJob("canceled", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }, { estimated_bytes: 8_000_000 }),
      )));
      return HttpResponse.error();
    }));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.cancel.action`) }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: i18n.t(`${P}.cancel.confirm`) }));

    await showsStatus("canceled");
    expect(screen.queryByText(i18n.t(`${P}.cancel.unconfirmed`))).not.toBeInTheDocument();
  });

  const canceledJob = rawJob("canceled", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 });
  const failedJob = { ...rawJob("needs_attention", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }), failure_category: "partial_write" };
  it.each([
    {
      label: "a confirmed cancellation, then a late conflict",
      job: canceledJob, delivery: rawDelivery("awaiting_files"), summary: "canceled",
      late: () => HttpResponse.json({ code: 409, message: "conflict" }, { status: 409 }),
    },
    {
      label: "a pending cancellation whose next read fails, then a late stale job",
      job: rawJob("cancel_requested", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }),
      delivery: rawDelivery("awaiting_files"), summary: "canceling", failAfter: true,
      late: () => ok(running),
    },
    {
      label: "a success, then a late lost answer",
      job: rawJob("succeeded", done), delivery: rawDelivery("succeeded", { start_requested: false }), summary: "published",
      late: () => HttpResponse.error(),
    },
    {
      label: "a failure, then a late canceled job",
      job: failedJob, delivery: rawDelivery("failed", { files_published: false, failure_code: "unavailable" }), summary: "failed",
      late: () => ok(canceledJob),
    },
    {
      label: "an unknown outcome whose next read fails, then a late canceled job",
      job: failedJob, delivery: rawDelivery("unknown", { files_published: false, failure_code: "dispatch_unknown" }),
      summary: "unknown", failAfter: true, late: () => ok(canceledJob),
    },
  ])("ignores the cancel answer that arrives after a read showing $label", async ({ job, delivery, summary, failAfter, late }) => {
    const user = userEvent.setup();
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    let posted = false;
    let settledReads = 0;
    let release!: () => void;
    const answered = new Promise<void>((resolve) => { release = resolve; });
    server.use(
      http.get(`${API}/recovery-jobs/:id/delivery`, () => ok(posted ? delivery : rawDelivery("awaiting_files", { progress: live() }))),
      http.get(`${API}/recovery-jobs/:id`, () => {
        if (!posted) return ok(running);
        settledReads += 1;
        return failAfter && settledReads > 1 ? HttpResponse.json({ code: 503, message: "unavailable" }, { status: 503 }) : ok(job);
      }),
      http.post(`${API}/recovery-jobs/:id/cancel`, async () => {
        posted = true;
        await answered;
        return late();
      }),
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.cancel.action`) }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: i18n.t(`${P}.cancel.confirm`) }));
    await showsStatus(summary);
    // The settled read already ended the request's pending state.
    expect(screen.queryByText(i18n.t(`${P}.cancel.sending`))).not.toBeInTheDocument();

    await act(async () => {
      release();
      // Observe late replies across the following poll and its backoff.
      await new Promise((resolve) => setTimeout(resolve, 60));
    });
    expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.${summary}`));
    for (const answer of ["conflict", "forbidden", "not_found", "unconfirmed"]) {
      expect(screen.queryByText(i18n.t(`${P}.cancel.${answer}`))).not.toBeInTheDocument();
    }
    if (summary !== "canceling") expect(cancelButton()).not.toBeInTheDocument();
  });

  it("keeps keyboard focus on Cancel when the request fails and can be retried", async () => {
    const user = userEvent.setup();
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    server.use(http.post(`${API}/recovery-jobs/:id/cancel`, () => HttpResponse.json({ code: 409, message: "conflict" }, { status: 409 })));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    const trigger = await screen.findByRole("button", { name: i18n.t(`${P}.cancel.action`) });
    trigger.focus();
    await user.keyboard("{Enter}");
    const dialog = await screen.findByRole("alertdialog");
    within(dialog).getByRole("button", { name: i18n.t(`${P}.cancel.confirm`) }).focus();
    await user.keyboard("{Enter}");

    expect(await screen.findByText(i18n.t(`${P}.cancel.conflict`))).toBeInTheDocument();
    const retry = screen.getByRole("button", { name: i18n.t(`${P}.cancel.action`) });
    expect(retry).toHaveFocus();
    expect(retry).not.toHaveAttribute("aria-disabled", "true");
  });

  it("cancels at the read revision after confirmation and then shows the server's canceled projection", async () => {
    const user = userEvent.setup();
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    const bodies: unknown[] = [];
    let rereads = 0;
    const canceled = rawJob("canceled", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }, { estimated_bytes: 8_000_000 });
    server.use(http.post(`${API}/recovery-jobs/:id/cancel`, async ({ request }) => {
      bodies.push(await request.json());
      // A pristine cancel: the job is canceled and the delivery stays awaiting files without a failure.
      server.use(http.get(`${API}/recovery-jobs/:id`, () => {
        rereads += 1;
        return ok(canceled);
      }));
      return ok(canceled);
    }));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.cancel.action`) }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent(i18n.t(`${P}.cancel.confirmBody`));
    expect(bodies).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: i18n.t(`${P}.cancel.confirm`) }));

    await showsStatus("canceled");
    expect(bodies).toEqual([{ schema_version: 1, expected_revision: "3" }]);
    expect(cancelButton()).not.toBeInTheDocument();
    // The confirmed state is read again right away instead of trusting the cancel response alone.
    await waitFor(() => expect(rereads).toBeGreaterThan(0));
    expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.canceled`));
    // A canceled job's bar shows only what was confirmed, never the interrupted item.
    expect(screen.getByText(transferText(1024, 8_000_000, 2, 4))).toBeInTheDocument();
  });

  it("shows an unconfirmed outcome, not a cancellation, when the server cannot confirm the remote effect", async () => {
    const user = userEvent.setup();
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    server.use(http.post(`${API}/recovery-jobs/:id/cancel`, () => {
      server.use(
        http.get(`${API}/recovery-jobs/:id`, () => ok({ ...rawJob("needs_attention", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }), failure_category: "partial_write" })),
        http.get(`${API}/recovery-jobs/:id/delivery`, () => ok(rawDelivery("unknown", { files_published: false, failure_code: "dispatch_unknown" }))),
      );
      return ok({ ...rawJob("needs_attention", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }), failure_category: "partial_write" });
    }));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.cancel.action`) }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: i18n.t(`${P}.cancel.confirm`) }));

    expect(await screen.findByText(i18n.t(`${P}.failure.dispatch_unknown`))).toBeInTheDocument();
    expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.unknown`));
    expect(statusBadge()).not.toHaveTextContent(i18n.t(`${P}.badge.canceled`));
  });

  it("reports a cancel that lost a revision race without assuming it worked", async () => {
    const user = userEvent.setup();
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    server.use(http.post(`${API}/recovery-jobs/:id/cancel`, () => HttpResponse.json({ code: 409, message: "conflict" }, { status: 409 })));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.cancel.action`) }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: i18n.t(`${P}.cancel.confirm`) }));

    expect(await screen.findByText(i18n.t(`${P}.cancel.conflict`))).toBeInTheDocument();
    expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.receiving`));
  });

  it("keeps the last progress through a rate-limited read and waits the server's Retry-After before reading again", async () => {
    const reads = serveProgress([], [rawDelivery("awaiting_files"), rawDelivery("succeeded")]);
    const jobReads: number[] = [];
    const jobs = [
      () => ok(rawJob("running", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 })),
      () => HttpResponse.json(
        { code: 429, message: "too many requests", data: { retry_after: 1 } },
        { status: 429, headers: { "Retry-After": "1" } },
      ),
      () => ok(rawJob("succeeded", done)),
    ];
    server.use(http.get(`${API}/recovery-jobs/:id`, () => {
      jobReads.push(Date.now());
      reads.push("job");
      return (jobs.length > 1 ? jobs.shift()! : jobs[0])();
    }));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    // A view was already read, so the failed refresh names when it was read instead of a bare error.
    expect(await screen.findByText(copy("stale", { time: "ANY" }))).toBeInTheDocument();
    expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.receiving`));
    expect(filesBar()).toHaveAttribute("aria-valuenow", "1024");
    expect(screen.queryByRole("button", { name: i18n.t("common.retry") })).not.toBeInTheDocument();

    await waitFor(() => expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.running`)), { timeout: 3_000 });
    expect(screen.queryByText(copy("stale", { time: "ANY" }))).not.toBeInTheDocument();
    expect(jobReads).toHaveLength(3);
    expect(jobReads[2] - jobReads[1]).toBeGreaterThanOrEqual(950);
    expect(reads.some((read) => read.startsWith("unexpected"))).toBe(false);
  });

  it("keeps explanatory notes off the page", async () => {
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await showsStatus("receiving");
    const region = screen.getByRole("region", { name: i18n.t(`${P}.title`) });
    // One files bar; secondary detail is closed.
    expect(within(region).getAllByRole("progressbar")).toHaveLength(1);
    expect(region.querySelectorAll("details")).toHaveLength(1);
    expect(region.querySelectorAll("details[open]")).toHaveLength(0);
  });

  describe("settled detail", () => {
    // The reported restore: accepted 21:45:46, started 23:20:40, checking from 23:21:05, settled at D+14s.
    const accepted = Date.parse("2026-12-12T21:45:46Z");
    const at = (seconds: number) => new Date(accepted + seconds * 1_000).toISOString();
    const containerId = "a".repeat(64);
    const timedOutJob = (overrides: Record<string, unknown> = {}) => ({
      ...rawJob("needs_attention", done), failure_category: "guided_delivery_failed", created_at: at(0), updated_at: at(7_214),
      ...overrides,
    });
    const checkingProgress = {
      stage: "checking", started_at: at(0), deadline_at: at(7_200), updated_at: at(5_719), heartbeat_at: at(5_719),
      checks: 3, operation: "check",
      events: [
        { stage: "preparing", at: at(2) }, { stage: "uploading", at: at(9) }, { stage: "verifying", at: at(5_600) },
        { stage: "publishing", at: at(5_680) }, { stage: "starting", at: at(5_694) }, { stage: "checking", at: at(5_719) },
      ],
    };
    const timedOut = (overrides: Record<string, unknown> = {}) => rawDelivery("failed", {
      failure_code: "execution_timeout", app_started: true, stopped_stage: "checking", finished_at: at(7_214),
      recheck_available: true,
      management: "compose", project_name: `xirang-${jobId}`,
      services: [{
        name: "uptime-kuma", container_id: containerId, image: "louislam/uptime-kuma:1",
        ports: [{ host_port: 3001, container_port: 3001, host_ip: "0.0.0.0" }], restart: "unless-stopped",
        mounts: [{ source: "data", target: "/app/data" }],
      }],
      progress: checkingProgress,
      ...overrides,
    });
    const totalTime = i18n.t(`${P}.live.duration.hours`, { hours: 2, minutes: 0, seconds: 14 });
    const logEntries = async () => within(await details()).getAllByRole("listitem").map((item) => item.textContent);
    const openRow = () => screen.queryByText(i18n.t(`${P}.manage.open`))?.nextElementSibling ?? null;

    it("shows a readiness timeout after a confirmed start as started, with the real total time", async () => {
      serveProgress([timedOutJob()], [timedOut()]);
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await showsStatus("startedUnconfirmed");
      // The start had an exact receipt: only the readiness check stopped short.
      expect(stepStatuses()).toEqual(["done", "done", "done", "done", "done", "failed"]);
      expect(screen.queryByText(i18n.t(`${P}.app`))).not.toBeInTheDocument();
      // One sentence: the started app already shows the files are there.
      const alert = screen.getByText(i18n.t(`${P}.failure.execution_timeout`)).closest("[role='alert']")!;
      expect(alert).not.toHaveTextContent(i18n.t(`${P}.filesKept`));
      expect(await details()).toHaveTextContent(`${i18n.t(`${P}.timing.stopped`)}${i18n.t(`${P}.live.stages.checking`)}`);
      expect(screen.getByRole("button", { name: i18n.t(`${P}.recheck.action`) })).toBeInTheDocument();
      expect(screen.getByText(i18n.t(`${P}.timing.total`)).nextElementSibling).toHaveTextContent(totalTime);
      expect(screen.queryByText(i18n.t(`${P}.timing.elapsed`))).not.toBeInTheDocument();
      expect(await details()).toHaveTextContent(i18n.t(`${P}.timing.overrun`, {
        duration: i18n.t(`${P}.live.duration.seconds`, { seconds: 14 }),
      }));
      expect(await details()).toHaveTextContent(`${i18n.t(`${P}.live.checks`)}3`);

      const entries = await logEntries();
      expect(entries).toHaveLength(8);
      expect(entries[0]).toContain(i18n.t(`${P}.log.accepted`));
      expect(entries[6]).toContain(i18n.t(`${P}.live.stages.checking`));
      expect(entries[7]).toContain(i18n.t(`${P}.log.finished`, { outcome: i18n.t(`${P}.failure.execution_timeout`) }));
    });

    it("keeps an older settled restore without start evidence unconfirmed instead of failed", async () => {
      const {
        finished_at: _finished, app_started: _started, stopped_stage: _stopped,
        management: _m, project_name: _p, services: _s, recheck_available: _available, ...older
      } =
        timedOut({ failure_code: "launch_failed", progress: { ...checkingProgress, heartbeat_at: undefined, events: undefined } });
      serveProgress([timedOutJob()], [older]);
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      expect(await screen.findByText(i18n.t(`${P}.failure.launch_failed`))).toBeInTheDocument();
      expect(stepStatuses()).toEqual(["done", "done", "done", "done", "unknown", "pending"]);
      expect(screen.getByText(i18n.t(`${P}.appState.unconfirmed`))).toBeInTheDocument();
      // Only a lower bound to the last observation, never presented as the total.
      expect(screen.getByText(i18n.t(`${P}.timing.total`)).nextElementSibling)
        .toHaveTextContent(copy("timing.observed", { duration: "ANY" }));
      const panel = await details();
      expect(panel).toHaveTextContent(i18n.t(`${P}.timing.finishedUnknown`));
      expect(panel).toHaveTextContent(i18n.t(`${P}.timing.notReported`));
      expect(screen.queryByRole("button", { name: i18n.t(`${P}.recheck.action`) })).not.toBeInTheDocument();
      expect(screen.queryByText(i18n.t(`${P}.manage.title`))).not.toBeInTheDocument();
    });

    it("treats a recorded readiness failure as a confirmed start", async () => {
      const { app_started: _started, ...delivery } = timedOut({ failure_code: "readiness_failed" });
      serveProgress([timedOutJob()], [delivery]);
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      expect(await screen.findByText(i18n.t(`${P}.failure.readiness_failed`))).toBeInTheDocument();
      expect(stepStatuses()).toEqual(["done", "done", "done", "done", "done", "failed"]);
    });

    it("refreshes only the terminal job at cleanup retry time while preserving the readiness action", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout", "Date"] });
      const retry = { status: "retry", reason: "workspace_missing", retry_at: iso(90_000) };
      const reads = serveProgress([
        timedOutJob({ workspace_cleanup: retry }),
        timedOutJob({ workspace_cleanup: { status: "cleaned" } }),
      ], [timedOut()]);
      const recheck = vi.fn();
      server.use(http.post(`${API}/recovery-jobs/:id/recheck`, () => {
        recheck();
        return ok({ schema_version: 1, checked_at: readyAt, status: "ready" });
      }));
      const view = render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);
      try {
        expect(await screen.findByText(i18n.t("backupAssets.recovery.job.workspace.workspace_missing"))).toBeInTheDocument();
        await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
        expect(reads.filter((read) => read === "job")).toHaveLength(1);
        await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
        expect(await screen.findByText(i18n.t("backupAssets.recovery.job.workspace.cleaned"))).toBeInTheDocument();
        await act(async () => { await vi.advanceTimersByTimeAsync(600_000); });
        expect(reads.filter((read) => read === "job")).toHaveLength(2);
        expect(reads.filter((read) => read === "delivery")).toHaveLength(1);
        expect(recheck).not.toHaveBeenCalled();
        const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
        await user.click(screen.getByRole("button", { name: i18n.t(`${P}.recheck.action`) }));
        await showsStatus("running");
        expect(recheck).toHaveBeenCalledTimes(1);
      } finally {
        view.unmount();
        vi.useRealTimers();
      }
    });

    it("offers a recheck only when the server says it accepts one", async () => {
      serveProgress([timedOutJob()], [timedOut({ recheck_available: false })]);
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await showsStatus("startedUnconfirmed");
      expect(screen.queryByRole("button", { name: i18n.t(`${P}.recheck.action`) })).not.toBeInTheDocument();
    });

    const readyAt = at(9_904);
    const readiness = (status: string, seconds = 9_904) => ({ status, checked_at: at(seconds) });

    it("shows a restore whose readiness was later confirmed as running, keeping the original timeout as history", async () => {
      serveProgress(
        [timedOutJob({ guided_readiness: readiness("ready") })],
        [timedOut({
          failure_code: "readiness_timeout", guided_readiness: readiness("ready"), last_check: readiness("ready"),
          progress: { ...checkingProgress, network_issue: "timeout" },
        })],
      );
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await showsStatus("running");
      expect(stepStatuses()).toEqual(["done", "done", "done", "done", "done", "done"]);
      expect(screen.queryByText(i18n.t(`${P}.failure.readiness_timeout`))).not.toBeInTheDocument();
      // A success keeps no stale connection warning, stage or operation.
      expect(screen.queryByText(copy("networkStopped.timeout", { time: "ANY" }))).not.toBeInTheDocument();
      const panel = await details();
      for (const key of ["timing.stageSince", "timing.stopped", "live.lastOperation"]) {
        expect(panel).not.toHaveTextContent(i18n.t(`${P}.${key}`));
      }
      const region = screen.getByRole("region", { name: i18n.t(`${P}.title`) });
      expect(within(region).queryByRole("alert")).not.toBeInTheDocument();
      expect(screen.getAllByText(copy("recheck.last", { status: i18n.t(`${P}.recheck.status.ready`), time: "ANY" })))
        .toHaveLength(1);
      // The total still ends at the original finish; the later check is listed at its own time.
      expect(screen.getByText(i18n.t(`${P}.timing.total`)).nextElementSibling).toHaveTextContent(totalTime);
      const entries = await logEntries();
      expect(entries.at(-2)).toContain(i18n.t(`${P}.log.finished`, { outcome: i18n.t(`${P}.failure.readiness_timeout`) }));
      expect(entries.at(-1)).toContain(i18n.t(`${P}.log.recheck`, { status: i18n.t(`${P}.recheck.status.ready`) }));
      expect(await screen.findByRole("link", { name: /http:\/\/10\.0\.0\.9:3001\// })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: i18n.t(`${P}.recheck.action`) })).toBeInTheDocument();
    });

    it("withdraws an earlier success when the newest check finds the app not ready", async () => {
      serveProgress(
        [rawJob("succeeded", done, { guided_readiness: readiness("not_ready") })],
        [timedOut({
          phase: "succeeded", failure_code: undefined, stopped_stage: undefined, guided_readiness: readiness("not_ready"),
        })],
      );
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await showsStatus("notReady");
      expect(stepStatuses()).toEqual(["done", "done", "done", "done", "done", "failed"]);
      await waitFor(() => expect(openRow()).toHaveTextContent(i18n.t(`${P}.manage.access.pending`, { port: 3001 })));
      expect(screen.queryByRole("link", { name: /http:/ })).not.toBeInTheDocument();
    });

    it.each(["execution_timeout", "unavailable"] as const)("updates after checking ended with %s and reads the result without resending", async (code) => {
      const user = userEvent.setup();
      const reads = serveProgress([timedOutJob()], [timedOut({ failure_code: code })]);
      const posts: unknown[] = [];
      server.use(http.post(`${API}/recovery-jobs/:id/recheck`, async ({ request }) => {
        posts.push(await request.json());
        return ok({ schema_version: 1, checked_at: readyAt, status: "ready" });
      }));
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.recheck.action`) }));

      // The page can see this restore qualifies: delivered, started, stopped only while checking.
      await showsStatus("running");
      expect(stepStatuses()).toEqual(["done", "done", "done", "done", "done", "done"]);
      expect(screen.queryByText(i18n.t(`${P}.failure.${code}`))).not.toBeInTheDocument();
      expect(screen.getByText(copy("recheck.last", { status: i18n.t(`${P}.recheck.status.ready`), time: "ANY" })))
        .toBeInTheDocument();
      expect(posts).toEqual([{}]);
      await waitFor(() => expect(reads.filter((read) => read === "delivery").length).toBeGreaterThan(1));
      // An older server's reread without the projection does not take the confirmed answer back.
      expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.running`));
      await new Promise((resolve) => setTimeout(resolve, 40));
      expect(posts).toHaveLength(1);
    });

    it.each([
      { label: "an older persisted result does not roll it back", persisted: readiness("not_ready", 9_000), badge: "running" },
      { label: "a newer persisted result replaces it", persisted: readiness("not_ready", 9_999), badge: "notReady" },
    ])("after a ready answer, $label", async ({ persisted, badge }) => {
      const user = userEvent.setup();
      let posted = false;
      serveProgress([timedOutJob()], [timedOut()]);
      server.use(
        http.get(`${API}/recovery-jobs/:id/delivery`, () => ok(posted ? timedOut({ guided_readiness: persisted }) : timedOut())),
        http.post(`${API}/recovery-jobs/:id/recheck`, () => {
          posted = true;
          return ok({ schema_version: 1, checked_at: readyAt, status: "ready" });
        }),
      );
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.recheck.action`) }));
      await waitFor(() => expect(screen.getByText(copy("recheck.last", {
        status: i18n.t(`${P}.recheck.status.${persisted.checked_at > readyAt ? "not_ready" : "ready"}`), time: "ANY",
      }))).toBeInTheDocument());
      await showsStatus(badge);
    });

    it.each(["launch_failed", "unavailable"] as const)("never turns a startup failure (%s) green from a recheck answer", async (code) => {
      const user = userEvent.setup();
      serveProgress([timedOutJob()], [timedOut({ failure_code: code, stopped_stage: "starting" })]);
      server.use(http.post(`${API}/recovery-jobs/:id/recheck`, () => ok({ schema_version: 1, checked_at: readyAt, status: "ready" })));
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.recheck.action`) }));

      expect(await screen.findByText(copy("recheck.last", { status: i18n.t(`${P}.recheck.status.ready`), time: "ANY" })))
        .toBeInTheDocument();
      expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.startedUnconfirmed`));
      expect(screen.getByText(i18n.t(`${P}.failure.${code}`))).toBeInTheDocument();
      expect(stepStatuses()[5]).not.toBe("done");
      // Neither the answer nor the recorded check opens the app: only the trusted current state does.
      expect(openRow()).toHaveTextContent(i18n.t(`${P}.manage.access.pending`, { port: 3001 }));
      expect(screen.queryByRole("link", { name: /http:/ })).not.toBeInTheDocument();
    });

    it("never links from a recorded check alone", async () => {
      serveProgress([timedOutJob()], [timedOut({ failure_code: "launch_failed", stopped_stage: "starting", last_check: readiness("ready") })]);
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await waitFor(() => expect(openRow()).toHaveTextContent(i18n.t(`${P}.manage.access.pending`, { port: 3001 })));
      expect(screen.queryByRole("link", { name: /http:/ })).not.toBeInTheDocument();
      expect(statusBadge()).toHaveTextContent(i18n.t(`${P}.badge.startedUnconfirmed`));
    });

    it("reports an ineligible recheck, reads the restore again and never retries it", async () => {
      const user = userEvent.setup();
      const reads = serveProgress([timedOutJob()], [timedOut({ last_check: { checked_at: at(7_300), status: "not_ready" } })]);
      let posts = 0;
      server.use(http.post(`${API}/recovery-jobs/:id/recheck`, () => {
        posts += 1;
        return HttpResponse.json({ code: 409, message: "conflict" }, { status: 409 });
      }));
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      expect(await screen.findByText(copy("recheck.last", {
        status: i18n.t(`${P}.recheck.status.not_ready`), time: "ANY",
      }))).toBeInTheDocument();
      const before = reads.filter((read) => read === "delivery").length;
      await user.click(screen.getByRole("button", { name: i18n.t(`${P}.recheck.action`) }));

      expect(await screen.findByText(i18n.t(`${P}.recheck.conflict`))).toBeInTheDocument();
      await waitFor(() => expect(reads.filter((read) => read === "delivery").length).toBeGreaterThan(before));
      await new Promise((resolve) => setTimeout(resolve, 40));
      expect(posts).toBe(1);
    });

    it("gives safe copyable Compose commands for the generated manifest, closed by default", async () => {
      serveProgress([timedOutJob()], [timedOut()]);
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      const manage = await managePanel();
      expect(manage).not.toHaveAttribute("open");
      expect(manage).toHaveTextContent(
        `docker compose --env-file /dev/null -p xirang-${jobId} -f .xirang-compose-${jobId}.json ps`,
      );
      expect(manage).toHaveTextContent(copy("manage.commandsCompose", { folder: "ANY", manifest: `.xirang-compose-${jobId}.json` }));
      expect(manage).toHaveTextContent(containerId.slice(0, 12));
      expect(manage).toHaveTextContent(i18n.t(`${P}.manage.port`, { host: "0.0.0.0:3001", container: 3001 }));
      expect(manage).not.toHaveTextContent(/compose up|\bup -d\b|\bdown\b/);
    });

    it("quotes the absolute manifest path and manages an Engine start by container ID", async () => {
      serveProgress([timedOutJob()], [
        timedOut({ destination: "kuma it's", absolute_destination: "/opt/kuma it's" }),
        timedOut({ management: "engine", project_name: undefined }),
      ]);
      const { unmount } = render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

      expect(await managePanel()).toHaveTextContent(`-f '/opt/kuma it'\\''s/.xirang-compose-${jobId}.json' ps`);
      unmount();

      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);
      const engine = await managePanel();
      expect(engine).toHaveTextContent(`docker stop ${containerId}`);
      expect(engine).toHaveTextContent(i18n.t(`${P}.manage.commandsEngine`));
      expect(engine).not.toHaveTextContent("docker compose");
    });

    it("links a ready Kuma on the first screen, only on the node's verified address", async () => {
      // Undefined overrides are dropped from the served JSON.
      serveProgress([rawJob("succeeded", done)], [timedOut({ phase: "succeeded", failure_code: undefined, stopped_stage: undefined })]);
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      const link = await screen.findByRole("link", { name: /http:\/\/10\.0\.0\.9:3001\// });
      expect(link).toHaveAttribute("href", "http://10.0.0.9:3001/");
      expect(link).toHaveAttribute("rel", "noopener noreferrer");
      expect(link.closest("details")).toBeNull();
    });

    it("shows only the port until a recheck confirms the started app is ready, then links it", async () => {
      const user = userEvent.setup();
      serveProgress([timedOutJob()], [timedOut()]);
      server.use(http.post(`${API}/recovery-jobs/:id/recheck`, () => ok({
        schema_version: 1, checked_at: new Date().toISOString(), status: "ready",
      })));
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await waitFor(() => expect(openRow()).toHaveTextContent(i18n.t(`${P}.manage.access.pending`, { port: 3001 })));
      expect(screen.queryByRole("link", { name: /http:/ })).not.toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: i18n.t(`${P}.recheck.action`) }));
      expect(await screen.findByRole("link", { name: /http:\/\/10\.0\.0\.9:3001\// })).toBeInTheDocument();
    });

    it.each([
      { label: "a loopback bind", hostIp: "127.0.0.1", nodeHost: "10.0.0.9", kind: "local" },
      { label: "a node known only by name", hostIp: "0.0.0.0", nodeHost: "nas-east", kind: "no_address" },
      { label: "a loopback node address", hostIp: "0.0.0.0", nodeHost: "127.0.0.1", kind: "no_address" },
    ])("never links $label", async ({ hostIp, nodeHost, kind }) => {
      serveProgress([rawJob("succeeded", done)], [timedOut({
        phase: "succeeded", failure_code: undefined, stopped_stage: undefined,
        services: [{
          name: "uptime-kuma", container_id: containerId, image: "louislam/uptime-kuma:1",
          ports: [{ host_port: 3001, container_port: 3001, host_ip: hostIp }],
        }],
      })]);
      server.use(http.get(`${API}/nodes`, () => ok([{ id: 9, name: "nas-east", host: nodeHost }])));
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await waitFor(() => expect(openRow()).toHaveTextContent(i18n.t(`${P}.manage.access.${kind}`, { port: 3001 })));
      expect(screen.queryByRole("link", { name: /http:/ })).not.toBeInTheDocument();
    });

    it("copies a link that reopens this restore's detail", async () => {
      const user = userEvent.setup();
      serveProgress([timedOutJob()], [timedOut()]);
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

      await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.copyLink`) }));

      const link = new URL(await navigator.clipboard.readText());
      expect(link.origin).toBe(window.location.origin);
      expect(link.pathname).toBe("/app/backups/recovery");
      expect(Object.fromEntries(link.searchParams)).toEqual({ planId, jobId, guided: "1" });
    });
  });

  it("separates heartbeat, data progress and stage entry in the details while running", async () => {
    serveProgress([running], [rawDelivery("awaiting_files", {
      progress: live({
        updated_at: iso(-120_000), heartbeat_at: iso(-3_000),
        events: [{ stage: "preparing", at: iso(-490_000) }, { stage: "uploading", at: iso(-480_000) }],
      }),
    })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    const panel = await details();
    for (const key of ["heartbeat", "dataProgress", "stageSince", "refreshed"]) {
      expect(panel).toHaveTextContent(i18n.t(`${P}.timing.${key}`));
    }
    expect(panel).toHaveTextContent(copy("timing.stageSinceValue", { stage: i18n.t(`${P}.live.stages.uploading`), time: "ANY" }));
    // No data for two minutes, but a current heartbeat: still being worked on, and no connection claim.
    expect(screen.getByText(copy("quietAlive", { time: "ANY" }))).toBeInTheDocument();
    expect(screen.queryByText(copy("quiet", { time: "ANY" }))).not.toBeInTheDocument();
    expect(screen.queryByText(networkCopy)).not.toBeInTheDocument();
  });

  describe("split-target results", () => {
    const appId = "b".repeat(64);
    const pgId = "a".repeat(64);
    const expectedDatabaseTarget = { targetNodeId: 12, absoluteDestination: "/srv/app-db" };

    function serveSplitNodes() {
      server.use(
        http.get(`${API}/nodes`, () => ok([
          { id: 9, name: "app-01", host: "10.0.0.9" },
          { id: 12, name: "db-01", host: "10.0.0.12" },
          { id: 15, name: "db-02", host: "10.0.0.15" },
        ])),
      );
    }

    function rawSplitDelivery(phase: string, overrides: Record<string, unknown> = {}) {
      return rawDelivery(phase, {
        destination: "app",
        absolute_destination: "/srv/app",
        database_target_node_id: 12,
        database_absolute_destination: "/srv/app-db",
        database_files_published: true,
        database_phase: "succeeded",
        database_connection_verified: true,
        database_status: "imported",
        database_container_ids: [pgId],
        business_status: "unverified",
        ...overrides,
      });
    }

    it("renders two-column cards without linear steps and separates X and Y management commands on success", async () => {
      serveProgress(
        [{ ...rawJob("succeeded", done), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("succeeded", {
          app_started: true,
          management: "compose",
          project_name: `xirang-${jobId}`,
          services: [
            { name: "web", container_id: appId, image: "nginx:1", ports: [], restart: "unless-stopped", mounts: [] },
          ],
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("running");
      expect(screen.queryByRole("list", { name: i18n.t(`${P}.stepsLabel`) })).not.toBeInTheDocument();
      expect(screen.queryByTestId("guided-evidence")).not.toBeInTheDocument();

      const appCard = within(screen.getByTestId("guided-split-card-app"));
      expect(await appCard.findByRole("heading", { name: i18n.t(`${P}.split.appCardTitle`, { node: "app-01" }) })).toBeInTheDocument();
      expect(appCard.getByText(/\/srv\/app/)).toBeInTheDocument();
      expect(appCard.getByText(i18n.t(`${P}.split.status.verified`))).toBeInTheDocument();
      expect(appCard.getByText(i18n.t(`${P}.evidence.status.ready`))).toBeInTheDocument();

      const dbCard = within(screen.getByTestId("guided-split-card-database"));
      expect(await dbCard.findByRole("heading", { name: i18n.t(`${P}.split.databaseCardTitle`, { node: "db-01" }) })).toBeInTheDocument();
      expect(dbCard.getByText(/\/srv\/app-db/)).toBeInTheDocument();
      expect(dbCard.getByText(i18n.t(`${P}.evidence.status.imported`))).toBeInTheDocument();

      const business = screen.getByTestId("guided-split-business");
      expect(business).toHaveTextContent(i18n.t(`${P}.evidence.status.unverified`));
      expect(screen.getByText(i18n.t(`${P}.verifyBusiness`))).toBeInTheDocument();

      const grid = screen.getByTestId("guided-split-results").firstElementChild!;
      expect(grid.className).toContain("md:grid-cols-2");

      const manageApp = within(screen.getByTestId("guided-manage-app"));
      expect(manageApp.getByText(new RegExp(`^docker compose .*\\.xirang-compose-${jobId}\\.json.* stop$`))).toBeInTheDocument();
      expect(screen.getByTestId("guided-manage-app")).not.toHaveTextContent(pgId);

      const manageDb = within(screen.getByTestId("guided-manage-database"));
      expect(manageDb.getByText(`docker stop ${pgId}`)).toBeInTheDocument();
      expect(screen.getByTestId("guided-manage-database")).not.toHaveTextContent("docker compose");
      expect(screen.getByTestId("guided-manage-database")).not.toHaveTextContent(appId);
    });

    it("renders historical split receipts without an expected target", async () => {
      serveProgress(
        [{ ...rawJob("succeeded", done), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("succeeded", { app_started: true })],
      );
      serveSplitNodes();

      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

      await showsStatus("running");
      expect(screen.getByTestId("guided-split-card-app")).toBeInTheDocument();
      expect(screen.getByTestId("guided-split-card-database")).toBeInTheDocument();
      expect(screen.queryByTestId("guided-split-drift")).not.toBeInTheDocument();
    });

    it("blocks success and offers only read-only recheck when Y is unknown", async () => {
      const user = userEvent.setup();
      const mutations: string[] = [];
      const reads = serveProgress(
        [{ ...rawJob("needs_attention", done, { failure_category: "partial_write" }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("unknown", {
          failure_code: "dispatch_unknown",
          database_phase: "unknown",
          database_status: "unknown",
          database_connection_verified: false,
          database_container_ids: undefined,
          app_started: null,
        })],
      );
      serveSplitNodes();
      server.use(
        http.post(`${API}/recovery-jobs/:id/*`, ({ request }) => {
          mutations.push(new URL(request.url).pathname);
          return HttpResponse.json({ code: 500, message: "unexpected" }, { status: 500 });
        }),
      );

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("unknown");
      await waitFor(() => expect(screen.getByTestId("guided-split-headline"))
        .toHaveTextContent(i18n.t(`${P}.split.headline.databaseUnknown`, { node: "db-01" })));
      expect(screen.getByTestId("guided-split-headline")).not.toHaveTextContent(i18n.t(`${P}.split.appNotStarted`));
      expect(screen.queryByText(i18n.t(`${P}.verifyBusiness`))).not.toBeInTheDocument();

      const before = reads.filter((read) => read === "delivery").length;
      await user.click(screen.getByRole("button", { name: i18n.t(`${P}.readOnlyRecheck.action`) }));
      await waitFor(() => expect(reads.filter((read) => read === "delivery").length).toBeGreaterThan(before));
      expect(mutations).toEqual([]);
    });

    it("appends app-not-started only when app_started is explicitly false and preserves Y imported when X fails", async () => {
      serveProgress(
        [{ ...rawJob("needs_attention", {}, { failure_category: "guided_delivery_failed" }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("failed", {
          failure_code: "unavailable",
          files_published: false,
          database_connection_verified: false,
          app_started: false,
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("failed");
      const headline = screen.getByTestId("guided-split-headline");
      expect(headline).toHaveTextContent(i18n.t(`${P}.split.headline.connectionUnverified`));
      expect(headline).toHaveTextContent(i18n.t(`${P}.split.appNotStarted`));

      const appCard = within(screen.getByTestId("guided-split-card-app"));
      expect(appCard.getByText(i18n.t(`${P}.evidence.status.failed`))).toBeInTheDocument();
      expect(appCard.getByText(i18n.t(`${P}.split.status.unverified`))).toBeInTheDocument();

      const dbCard = within(screen.getByTestId("guided-split-card-database"));
      expect(dbCard.getByText(i18n.t(`${P}.evidence.status.imported`))).toBeInTheDocument();

      // Y management commands stay available even though X files were not delivered.
      expect(screen.queryByTestId("guided-manage-app")).not.toBeInTheDocument();
      expect(screen.getByTestId("guided-manage-database")).toHaveTextContent(`docker stop ${pgId}`);
      expect(screen.queryByText(i18n.t(`${P}.verifyBusiness`))).not.toBeInTheDocument();
    });

    it("surfaces database import failure distinctly from X", async () => {
      serveProgress(
        [{ ...rawJob("needs_attention", done, { failure_category: "guided_delivery_failed" }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("failed", {
          failure_code: "launch_failed",
          database_phase: "failed",
          database_status: "failed",
          database_connection_verified: false,
          database_container_ids: undefined,
          app_started: false,
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("failed");
      await waitFor(() => expect(screen.getByTestId("guided-split-headline"))
        .toHaveTextContent(i18n.t(`${P}.split.headline.databaseFailed`, { node: "db-01" })));
      expect(screen.queryByText(i18n.t(`${P}.verifyBusiness`))).not.toBeInTheDocument();
    });

    it("detects missing and mismatched database targets against expectedDatabaseTarget", async () => {
      serveProgress(
        [{ ...rawJob("succeeded", done), target_root_id: "g-5f1c2a" }],
        [rawDelivery("succeeded", { destination: "app", absolute_destination: "/srv/app", database_status: "imported" })],
      );
      serveSplitNodes();

      const view = render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("unknown");
      await waitFor(() => {
        expect(screen.getByTestId("guided-split-drift")).toHaveTextContent(i18n.t(`${P}.split.drift.missing`));
        expect(screen.getByTestId("guided-split-drift")).toHaveTextContent("db-01 · /srv/app-db");
      });
      expect(screen.queryByText(i18n.t(`${P}.verifyBusiness`))).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: i18n.t(`${P}.readOnlyRecheck.action`) })).toBeInTheDocument();
      view.unmount();

      serveProgress(
        [{ ...rawJob("succeeded", done), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("succeeded", {
          database_target_node_id: 15,
          database_absolute_destination: "/srv/other-db",
          app_started: true,
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("unknown");
      await waitFor(() => {
        const drift = screen.getByTestId("guided-split-drift");
        expect(drift).toHaveTextContent(i18n.t(`${P}.split.drift.mismatch`));
        expect(drift).toHaveTextContent("db-01 · /srv/app-db");
        expect(drift).toHaveTextContent("db-02 · /srv/other-db");
      });
      expect(screen.queryByText(i18n.t(`${P}.verifyBusiness`))).not.toBeInTheDocument();
    });

    it("rejects partial split-target receipts missing required fields", async () => {
      serveProgress(
        [{ ...rawJob("succeeded", done), target_root_id: "g-5f1c2a" }],
        [rawDelivery("succeeded", {
          destination: "app",
          absolute_destination: "/srv/app",
          database_target_node_id: 12,
          database_absolute_destination: "/srv/app-db",
          database_files_published: true,
          database_phase: "succeeded",
          // database_connection_verified intentionally omitted
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      expect(await screen.findByText(i18n.t(`${P}.error.invalid_response`))).toBeInTheDocument();
      expect(screen.queryByText(i18n.t(`${P}.verifyBusiness`))).not.toBeInTheDocument();
    });

    it("hides X Compose commands on real S20 failure receipt (X published, Y imported, connection unverified, no X project/services) and keeps Y", async () => {
      serveProgress(
        [{ ...rawJob("needs_attention", done, { failure_category: "guided_delivery_failed" }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("failed", {
          failure_code: "launch_failed",
          files_published: true,
          database_connection_verified: false,
          app_started: false,
          management: "compose",
          services: [],
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("failed");
      const headline = screen.getByTestId("guided-split-headline");
      expect(headline).toHaveTextContent(i18n.t(`${P}.split.headline.connectionUnverified`));
      expect(headline).toHaveTextContent(i18n.t(`${P}.split.appNotStarted`));
      expect(within(screen.getByTestId("guided-split-card-app")).getAllByText(i18n.t(`${P}.evidence.status.not_started`))).toHaveLength(2);
      expect(screen.queryByTestId("guided-manage-app")).not.toBeInTheDocument();
      expect(screen.getByTestId("guided-manage-database")).toHaveTextContent(`docker stop ${pgId}`);
      expect(screen.getByTestId("guided-manage-database")).not.toHaveTextContent("docker compose");
    });

    it("keeps the database after lost connection probe effects without claiming the app was dispatched", async () => {
      serveProgress(
        [{ ...rawJob("needs_attention", done, { failure_category: "partial_write" }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("unknown", {
          failure_code: "dispatch_unknown", files_published: true, database_connection_verified: false,
          management: "compose", app_started: false, services: [],
        })],
      );
      serveSplitNodes();
      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} expectedDatabaseTarget={expectedDatabaseTarget} />);
      await showsStatus("unknown");
      expect(screen.getByTestId("guided-split-headline")).toHaveTextContent(i18n.t(`${P}.split.appNotStarted`));
      expect(screen.queryByTestId("guided-manage-app")).toBeNull();
      expect(screen.getByTestId("guided-manage-database")).toHaveTextContent(`docker stop ${pgId}`);
    });

    it("keeps probe-unknown and dispatched-unknown (#9) unconfirmed without X management commands and keeps Y", async () => {
      serveProgress(
        [{ ...rawJob("needs_attention", done, { failure_category: "guided_delivery_failed" }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("failed", {
          failure_code: "launch_failed",
          files_published: true,
          database_connection_verified: false,
          management: "compose",
          services: [],
        })],
      );
      serveSplitNodes();

      const first = render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("failed");
      expect(screen.getByTestId("guided-split-headline")).toHaveTextContent(i18n.t(`${P}.split.headline.connectionUnverified`));
      expect(screen.getByTestId("guided-split-headline")).not.toHaveTextContent(i18n.t(`${P}.split.appNotStarted`));
      expect(screen.getByText(i18n.t(`${P}.appState.unconfirmed`))).toBeInTheDocument();
      expect(screen.queryByTestId("guided-manage-app")).not.toBeInTheDocument();
      expect(screen.getByTestId("guided-manage-database")).toHaveTextContent(`docker stop ${pgId}`);
      first.unmount();

      serveProgress(
        [{ ...rawJob("needs_attention", done, { failure_category: "guided_delivery_failed" }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("unknown", {
          failure_code: "dispatch_unknown",
          files_published: true,
          database_connection_verified: true,
          management: "compose",
          project_name: `xirang-${jobId}`,
          services: [
            { name: "web", container_id: appId, image: "nginx:1", ports: [], restart: "unless-stopped", mounts: [] },
          ],
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("unknown");
      expect(screen.getByTestId("guided-split-headline")).toHaveTextContent(i18n.t(`${P}.split.headline.appUnknown`, { node: "app-01" }));
      expect(screen.getByTestId("guided-split-headline")).not.toHaveTextContent(i18n.t(`${P}.split.appNotStarted`));
      expect(screen.queryByTestId("guided-manage-app")).not.toBeInTheDocument();
      expect(screen.getByTestId("guided-manage-database")).toHaveTextContent(`docker stop ${pgId}`);
    });

    it("renders early preparation failure receipt (#8 positive4) without X or Y management commands", async () => {
      serveProgress(
        [{ ...rawJob("needs_attention", {}, { failure_category: "guided_delivery_failed" }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("failed", {
          failure_code: "launch_failed",
          files_published: false,
          database_files_published: false,
          database_phase: "failed",
          database_status: "failed",
          database_connection_verified: false,
          database_container_ids: undefined,
          app_started: false,
          fidelity_limited: false,
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("failed");
      const headline = screen.getByTestId("guided-split-headline");
      expect(headline).toHaveTextContent(i18n.t(`${P}.split.headline.databaseFailed`, { node: "db-01" }));
      expect(headline).toHaveTextContent(i18n.t(`${P}.split.appNotStarted`));
      expect(screen.queryByTestId("guided-manage-app")).not.toBeInTheDocument();
      expect(screen.queryByTestId("guided-manage-database")).not.toBeInTheDocument();
      expect(screen.queryByText(i18n.t(`${P}.fidelityLimited`))).not.toBeInTheDocument();
      expect(screen.queryByText(i18n.t(`${P}.error.invalid_response`))).not.toBeInTheDocument();
      expect(screen.queryByText(i18n.t(`${P}.verifyBusiness`))).not.toBeInTheDocument();
    });

    it("shows the 8th physical file without a 14-item denominator, separates logical items, and keeps polling on fidelity_limited=false (S16)", async () => {
      const splitJob = (completed: number, written: number, confirmed: number) => ({
        ...rawJob(
          "running",
          {
            total_items: 14,
            completed_items: completed,
            succeeded_items: completed,
            bytes_written: written,
            transfer_total_bytes: 175,
            transfer_confirmed_bytes: confirmed,
          },
          { estimated_items: 14, estimated_bytes: 176, target_root_id: "g-5f1c2a" },
        ),
      });
      const splitUploadDelivery = (itemIndex: number, itemBytes: number, transferredBytes: number, confirmedBytes: number) =>
        rawSplitDelivery("awaiting_files", {
          files_published: false,
          database_files_published: false,
          database_phase: "awaiting_files",
          database_status: "pending",
          database_connection_verified: false,
          database_container_ids: undefined,
          fidelity_limited: false,
          progress: live({
            stage: "uploading",
            item_index: itemIndex,
            item_bytes: itemBytes,
            transferred_bytes: transferredBytes,
            transfer_confirmed_bytes: confirmedBytes,
          }),
        });
      const reads = serveProgress(
        [splitJob(12, 115, 114), splitJob(13, 145, 144)],
        [splitUploadDelivery(7, 30, 10, 114), splitUploadDelivery(8, 31, 11, 144)],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={5}
        />,
      );

      await showsStatus("receiving");
      await waitFor(() => expect(
        screen.getByText(`${i18n.t(`${P}.currentFile.uploading`, { position: "8" })} · ${formatBytes(11)} / ${formatBytes(31)}`),
      ).toBeInTheDocument());
      expect(reads.filter((read) => read === "delivery").length).toBeGreaterThanOrEqual(2);
      expect(screen.queryByText(/8\/14/)).not.toBeInTheDocument();
      expect(screen.queryByText(i18n.t(`${P}.error.invalid_response`))).not.toBeInTheDocument();
      expect(screen.queryByText(i18n.t(`${P}.fidelityLimited`))).not.toBeInTheDocument();

      const bytesText = `${formatBytes(155)} / ${formatBytes(175)}`;
      const logicalText = i18n.t(`${P}.transfer.logicalItems`, { completed: "13", items: "14" });
      expect(screen.getByText(bytesText)).toBeInTheDocument();
      expect(screen.getByText(logicalText)).toBeInTheDocument();
      expect(filesBar()).toHaveAttribute("aria-valuenow", "155");
      expect(filesBar()).toHaveAttribute("aria-valuemax", "175");
      expect(filesBar()).toHaveAttribute("aria-valuetext", `${bytesText} · ${logicalText}`);
    });

    it("overrides split readiness timeout headline with ready recheck, keeps fidelity warning and access link, and blocks link on unknown drift (S11)", async () => {
      const checkedAt = "2026-12-07T01:10:00Z";
      const kumaServices = [{
        name: "uptime-kuma",
        container_id: appId,
        image: "louislam/uptime-kuma:1",
        ports: [{ host_port: 3001, container_port: 3001, host_ip: "0.0.0.0" }],
        restart: "unless-stopped",
        mounts: [],
      }];
      serveProgress(
        [{ ...rawJob("needs_attention", done, {
          failure_category: "guided_delivery_failed",
          guided_readiness: { status: "ready", checked_at: checkedAt },
        }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("failed", {
          failure_code: "readiness_timeout",
          stopped_stage: "checking",
          finished_at: "2026-12-07T01:02:00Z",
          fidelity_limited: true,
          app_started: true,
          management: "compose",
          project_name: `xirang-${jobId}`,
          services: kumaServices,
          recheck_available: true,
          last_check: { status: "ready", checked_at: checkedAt },
          guided_readiness: { status: "ready", checked_at: checkedAt },
        })],
      );
      serveSplitNodes();

      const first = render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("running");
      expect(screen.queryByTestId("guided-split-headline")).not.toBeInTheDocument();
      expect(screen.getByText(i18n.t(`${P}.fidelityLimited`))).toBeInTheDocument();
      expect(await screen.findByRole("link", { name: /http:\/\/10\.0\.0\.9:3001\// })).toBeInTheDocument();
      expect(await details()).toHaveTextContent(i18n.t(`${P}.failure.readiness_timeout`));
      first.unmount();

      serveProgress(
        [{ ...rawJob("needs_attention", done, {
          failure_category: "guided_delivery_failed",
          guided_readiness: { status: "unknown", checked_at: checkedAt },
        }), target_root_id: "g-5f1c2a" }],
        [rawSplitDelivery("failed", {
          failure_code: "readiness_timeout",
          stopped_stage: "checking",
          finished_at: "2026-12-07T01:02:00Z",
          app_started: true,
          management: "compose",
          project_name: `xirang-${jobId}`,
          services: kumaServices,
          recheck_available: true,
          last_check: { status: "unknown", checked_at: checkedAt },
          guided_readiness: { status: "unknown", checked_at: checkedAt },
        })],
      );
      serveSplitNodes();

      render(
        <GuidedRecoveryProgress
          planId={planId}
          jobId={jobId}
          expectedDatabaseTarget={expectedDatabaseTarget}
          pollIntervalMs={60_000}
        />,
      );

      await showsStatus("startedUnconfirmed");
      expect(screen.queryByRole("link", { name: /http:/ })).not.toBeInTheDocument();
      expect(screen.getByText(i18n.t(`${P}.manage.access.pending`, { port: 3001 }))).toBeInTheDocument();
    });

    it("keeps single-machine evidence and linear steps unchanged when no split target exists", async () => {
      serveProgress(
        [rawJob("succeeded", done)],
        [rawDelivery("succeeded", { app_started: true, database_status: "not_requested" })],
      );

      render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

      await showsStatus("running");
      expect(screen.getByTestId("guided-evidence")).toBeInTheDocument();
      expect(screen.getByRole("list", { name: i18n.t(`${P}.stepsLabel`) })).toBeInTheDocument();
      expect(screen.queryByTestId("guided-split-results")).not.toBeInTheDocument();
    });
  });
});
