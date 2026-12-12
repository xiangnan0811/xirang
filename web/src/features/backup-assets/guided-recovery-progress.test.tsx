import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import { server } from "@/test/mocks/server";

import { renderBackupSurface as render } from "./__tests__/test-utils";
import { GuidedRecoveryProgress } from "./guided-recovery-progress";

const API = "/api/v1";
const planId = "1".repeat(32);
const jobId = "6".repeat(32);

const ok = (data: unknown) => HttpResponse.json({ code: 0, message: "ok", data });

function rawJob(state: string, progress: Record<string, number> = {}) {
  return {
    schema_version: 1, id: jobId, plan_id: planId, state, revision: "3", target_mode: "isolated",
    target_node_id: 9, target_root_id: "safe-root", estimated_items: 4, estimated_bytes: 4096,
    progress: {
      total_items: 4, completed_items: 0, succeeded_items: 0, skipped_items: 0, failed_items: 0, bytes_written: 0,
      ...progress,
    },
    created_at: "2026-12-07T01:00:00Z", updated_at: "2026-12-07T01:01:00Z",
  };
}

const done = { completed_items: 4, succeeded_items: 4, bytes_written: 4096 };

function rawDelivery(phase: string, overrides: Record<string, unknown> = {}) {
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

describe("GuidedRecoveryProgress", () => {
  it("reattaches a plan-only route read-only, then shows files and app readiness from persisted phases", async () => {
    let release!: () => void;
    let opened = new Promise<void>((resolve) => { release = resolve; });
    const step = () => {
      const current = release;
      opened = new Promise<void>((resolve) => { release = resolve; });
      current();
    };
    const reads = serveProgress(
      [rawJob("running", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }), rawJob("succeeded", done)],
      [rawDelivery("awaiting_files"), rawDelivery("checking"), rawDelivery("succeeded")],
      [{ schema_version: 1, plan_id: planId, job_id: jobId }],
      () => opened,
    );
    const onRouteChange = vi.fn();
    render(<GuidedRecoveryProgress planId={planId} jobId={null} onRouteChange={onRouteChange} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.summary.receiving"))).toBeInTheDocument();
    expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId });
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "1024");
    expect(screen.getByText(i18n.t("backupAssets.guided.progress.filesPending"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("backupAssets.guided.progress.app"))).not.toBeInTheDocument();

    step();
    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.appReadiness.checking"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.guided.progress.filesPublished"))).toBeInTheDocument();
    step();
    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.appReadiness.ready"))).toBeInTheDocument();
    expect(screen.getByText(/Restore staging \/ apps\/kuma-restored/)).toBeInTheDocument();

    const settled = reads.length;
    await new Promise((resolve) => setTimeout(resolve, 40));
    expect(reads).toHaveLength(settled);
    expect(reads.filter((read) => read === "guided-job")).toHaveLength(1);
    expect(reads.some((read) => read.startsWith("unexpected"))).toBe(false);
  });

  it("keeps a failed delivery's real cause and published files visible", async () => {
    serveProgress(
      [rawJob("succeeded", done)],
      [rawDelivery("failed", { failure_code: "launch_failed" })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.failure.launch_failed"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.guided.progress.filesPublished"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.guided.progress.filesKept"))).toBeInTheDocument();
    // An older server sends no progress: nothing observational is invented.
    expect(screen.queryByText(i18n.t("backupAssets.guided.progress.live.title"))).not.toBeInTheDocument();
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

    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.failure.execution_timeout"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t(published ? "backupAssets.guided.progress.filesPublished" : "backupAssets.guided.progress.filesPending"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("backupAssets.guided.progress.failure.generic"))).not.toBeInTheDocument();
    if (published) {
      const publish = screen.getByText(i18n.t("backupAssets.guided.progress.step.publish")).closest("li")!;
      expect(within(publish).getByText(`— ${i18n.t("backupAssets.guided.progress.stepStatus.done")}`)).toBeInTheDocument();
    }
  });

  it("provides the execution limit message in both supported languages", async () => {
    await i18n.loadLanguages(["en", "zh"]);
    expect(i18n.getFixedT("en")("backupAssets.guided.progress.failure.execution_timeout"))
      .toBe("The job reached its execution time limit.");
    expect(i18n.getFixedT("zh")("backupAssets.guided.progress.failure.execution_timeout"))
      .toBe("作业已达到执行时间限制。");
  });

  it("shows the actual full path of a restore planned by path after a reload", async () => {
    serveProgress(
      [{ ...rawJob("succeeded", done), target_root_id: "g-5f1c2a" }],
      [rawDelivery("published", {
        start_requested: false, destination: "kuma-restored", absolute_destination: "/opt/kuma-restored",
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.filesPublished"))).toBeInTheDocument();
    const folder = screen.getByText(i18n.t("backupAssets.guided.progress.folder")).nextElementSibling!;
    await vi.waitFor(() => expect(folder).toHaveTextContent(/^nas-east · \/opt\/kuma-restored$/));
  });

  it("marks only the unconfirmed start as unknown and keeps the delivered steps done", async () => {
    serveProgress(
      [rawJob("succeeded", done)],
      [rawDelivery("unknown", { failure_code: "dispatch_unknown" })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.failure.dispatch_unknown"))).toBeInTheDocument();
    const status = (key: string) => ` — ${i18n.t(`backupAssets.guided.progress.stepStatus.${key}`)}`;
    const steps = within(screen.getByRole("list")).getAllByRole("listitem");
    expect(steps.map((step) => step.textContent?.includes(status("done")))).toEqual([true, true, true, true, false, false]);
    expect(steps[4]).toHaveTextContent(`${i18n.t("backupAssets.guided.progress.step.start")}${status("unknown")}`);
    expect(steps[5]).toHaveTextContent(status("pending"));
    expect(screen.getByRole("list")).not.toHaveTextContent(status("failed"));
  });

  it("explains a capacity failure before any files were written", async () => {
    serveProgress(
      [rawJob("queued")],
      [rawDelivery("failed", { failure_code: "insufficient_space", files_published: false })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.failure.insufficient_space"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.guided.progress.filesPending"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("backupAssets.guided.progress.filesKept"))).not.toBeInTheDocument();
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

    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.summary.preparing"))).toBeInTheDocument();
    expect(onRouteChange).toHaveBeenCalledWith({ planId, jobId });
    expect(reads.filter((read) => read === "guided-job")).toHaveLength(2);
    expect(reads.some((read) => read.startsWith("unexpected"))).toBe(false);
  });

  const iso = (offsetMs: number) => new Date(Date.now() + offsetMs).toISOString();
  const live = (overrides: Record<string, unknown> = {}) => ({
    stage: "uploading", started_at: iso(-497_000), deadline_at: iso(7_200_000 - 497_000), updated_at: iso(-2_000),
    item_index: 3, item_bytes: 4_000_000, transferred_bytes: 1_000_000, bytes_per_second: 51_200, ssh_connect_ms: 1_840,
    ...overrides,
  });
  const running = rawJob("running", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 });
  const P = "backupAssets.guided.progress";
  /** The current language's copy as a pattern; every `ANY` value matches any text. */
  const copy = (key: string, values: Record<string, string | number> = {}) => new RegExp(
    i18n.t(`${P}.${key}`, values).replace(/[.*+?^${}()|[\]\\]/g, "\\$&").replaceAll("ANY", ".+?"),
  );
  const cancelButton = () => screen.queryByRole("button", { name: i18n.t(`${P}.cancel.action`) });
  const livePanel = async () => (await screen.findByRole("heading", { name: i18n.t(`${P}.live.title`) })).closest("section")!;
  const networkCopy = new RegExp(["slow_connection", "disconnected", "timeout"]
    .map((issue) => copy(`network.${issue}`, { time: "ANY" }).source).join("|"));

  it("shows the observed stage, item, rate, connection setup and time left, and treats a slow link as normal", async () => {
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live({ network_issue: "slow_connection" }) })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    const panel = await livePanel();
    expect(panel).toHaveTextContent(i18n.t(`${P}.live.stage`));
    expect(panel).toHaveTextContent(`${i18n.t(`${P}.live.stages.uploading`)} · ${i18n.t(`${P}.live.itemOf`, { index: "3", total: "4" })}`);
    expect(panel).toHaveTextContent(i18n.t(`${P}.live.uploaded`, { transferred: "976.6 KB", size: "3.8 MB" }));
    expect(within(panel).getByRole("progressbar", { name: i18n.t(`${P}.live.currentItem`) })).toHaveAttribute("aria-valuenow", "1000000");
    expect(panel).toHaveTextContent(i18n.t(`${P}.live.rateValue`, { rate: "50.0 KB" }));
    expect(panel).toHaveTextContent(i18n.t(`${P}.live.sshHint`));
    expect(panel).toHaveTextContent(copy("live.duration.minutes", { minutes: 8, seconds: "ANY" }));
    expect(panel).toHaveTextContent(copy("live.limitLeft", {
      time: "ANY", left: i18n.t(`${P}.live.duration.hours`, { hours: 1, minutes: 51 }),
    }));
    // Slow is information, never an alert; confirmed steps stay as the job says.
    expect(screen.getByText(i18n.t(`${P}.network.slow_connection`))).toBeInTheDocument();
    const progressRegion = screen.getByRole("region", { name: i18n.t(`${P}.title`) });
    expect(within(progressRegion).queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByText(i18n.t(`${P}.summary.receiving`))).toBeInTheDocument();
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
    const panel = await livePanel();
    // Nothing is claimed as happening now: the stage is the last observed one and no quiet period is inferred.
    expect(within(panel).getByText(i18n.t(`${P}.live.lastStage`))).toBeInTheDocument();
    expect(within(panel).getByText(i18n.t(`${P}.live.lastItem`))).toBeInTheDocument();
    expect(within(panel).queryByRole("progressbar")).not.toBeInTheDocument();
    expect(screen.queryByText(copy("quiet", { time: "ANY" }))).not.toBeInTheDocument();
    expect(screen.queryByText(networkCopy)).not.toBeInTheDocument();
  });

  it("shows a real disconnect and the stage where a failed restore stopped", async () => {
    serveProgress(
      [{ ...rawJob("needs_attention", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }), failure_category: "guided_delivery_failed" }],
      [rawDelivery("failed", {
        files_published: false, failure_code: "execution_timeout", progress: live({ network_issue: "disconnected" }),
      })],
    );
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={5} />);

    expect(await screen.findByText(i18n.t(`${P}.failure.execution_timeout`))).toBeInTheDocument();
    const panel = await livePanel();
    expect(within(panel).getByText(i18n.t(`${P}.live.stoppedDuring`))).toBeInTheDocument();
    expect(within(panel).queryByRole("progressbar")).not.toBeInTheDocument();
    // Worded as something that happened during the restore, not as a restore still going on.
    expect(screen.getByText(copy("networkStopped.disconnected", { time: "ANY" }))).toBeInTheDocument();
    expect(screen.queryByText(copy("network.disconnected", { time: "ANY" }))).not.toBeInTheDocument();
    expect(cancelButton()).not.toBeInTheDocument();
  });

  it("drops the slow-link hint once the restore has stopped", async () => {
    serveProgress([rawJob("succeeded", done)], [rawDelivery("published", {
      start_requested: false, progress: live({ stage: "publishing", network_issue: "slow_connection" }),
    })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    expect(await screen.findByText(i18n.t(`${P}.summary.published`))).toBeInTheDocument();
    expect(screen.queryByText(networkCopy)).not.toBeInTheDocument();
  });

  it("does not offer Cancel once publication has been dispatched, nor show a per-item position for it", async () => {
    serveProgress([rawJob("succeeded", done)], [rawDelivery("publishing", { progress: live({ stage: "publishing" }) })]);
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    expect(await screen.findByText(i18n.t(`${P}.summary.publishing`))).toBeInTheDocument();
    expect(cancelButton()).not.toBeInTheDocument();
    const panel = await livePanel();
    expect(panel).toHaveTextContent(i18n.t(`${P}.live.stages.publishing`));
    expect(panel).not.toHaveTextContent(i18n.t(`${P}.live.itemOf`, { index: "3", total: "4" }));
  });

  it("clears an unconfirmed cancel answer once a fresh read confirms the cancellation", async () => {
    const user = userEvent.setup();
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    server.use(http.post(`${API}/recovery-jobs/:id/cancel`, () => {
      // The request reached the server but its answer was lost.
      server.use(http.get(`${API}/recovery-jobs/:id`, () => ok(rawJob("canceled", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 }))));
      return HttpResponse.error();
    }));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.cancel.action`) }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: i18n.t(`${P}.cancel.confirm`) }));

    expect(await screen.findByText(i18n.t(`${P}.summary.canceled`))).toBeInTheDocument();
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
      job: rawJob("succeeded", done), delivery: rawDelivery("published", { start_requested: false }), summary: "published",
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
    const confirmed = copy(`summary.${summary}`);
    expect(await screen.findByText(confirmed)).toBeInTheDocument();
    // The settled read already ended the request's pending state.
    expect(screen.queryByText(i18n.t(`${P}.cancel.sending`))).not.toBeInTheDocument();

    release();
    await new Promise((resolve) => setTimeout(resolve, 60));
    expect(screen.getByText(confirmed)).toBeInTheDocument();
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
    const canceled = rawJob("canceled", { completed_items: 2, succeeded_items: 2, bytes_written: 1024 });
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

    expect(await screen.findByText(i18n.t(`${P}.summary.canceled`))).toBeInTheDocument();
    expect(bodies).toEqual([{ schema_version: 1, expected_revision: "3" }]);
    expect(cancelButton()).not.toBeInTheDocument();
    // The confirmed state is read again right away instead of trusting the cancel response alone.
    await vi.waitFor(() => expect(rereads).toBeGreaterThan(0));
    expect(screen.getByText(i18n.t(`${P}.summary.canceled`))).toBeInTheDocument();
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
    expect(screen.getByText(i18n.t(`${P}.summary.unknown`))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t(`${P}.summary.canceled`))).not.toBeInTheDocument();
  });

  it("reports a cancel that lost a revision race without assuming it worked", async () => {
    const user = userEvent.setup();
    serveProgress([running], [rawDelivery("awaiting_files", { progress: live() })]);
    server.use(http.post(`${API}/recovery-jobs/:id/cancel`, () => HttpResponse.json({ code: 409, message: "conflict" }, { status: 409 })));
    render(<GuidedRecoveryProgress planId={planId} jobId={jobId} pollIntervalMs={60_000} />);

    await user.click(await screen.findByRole("button", { name: i18n.t(`${P}.cancel.action`) }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: i18n.t(`${P}.cancel.confirm`) }));

    expect(await screen.findByText(i18n.t(`${P}.cancel.conflict`))).toBeInTheDocument();
    expect(screen.getByText(i18n.t(`${P}.summary.receiving`))).toBeInTheDocument();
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
    // The last read is dated rather than presented as what is happening now.
    expect(screen.getByText(copy("summaryAsOf", { time: "ANY", summary: i18n.t(`${P}.summary.receiving`) }))).toBeInTheDocument();
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "1024");
    expect(screen.queryByRole("button", { name: i18n.t("common.retry") })).not.toBeInTheDocument();

    expect(await screen.findByText(
      i18n.t("backupAssets.guided.progress.appReadiness.ready"), undefined, { timeout: 3_000 },
    )).toBeInTheDocument();
    expect(screen.queryByText(copy("stale", { time: "ANY" }))).not.toBeInTheDocument();
    expect(jobReads).toHaveLength(3);
    expect(jobReads[2] - jobReads[1]).toBeGreaterThanOrEqual(950);
    expect(reads.some((read) => read.startsWith("unexpected"))).toBe(false);
  });
});
