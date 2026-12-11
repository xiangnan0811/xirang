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

    expect(await screen.findByText(i18n.t("backupAssets.guided.progress.error.unavailable"))).toBeInTheDocument();
    expect(screen.getByText(i18n.t("backupAssets.guided.progress.summary.receiving"))).toBeInTheDocument();
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "1024");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();

    expect(await screen.findByText(
      i18n.t("backupAssets.guided.progress.appReadiness.ready"), undefined, { timeout: 3_000 },
    )).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("backupAssets.guided.progress.error.unavailable"))).not.toBeInTheDocument();
    expect(jobReads).toHaveLength(3);
    expect(jobReads[2] - jobReads[1]).toBeGreaterThanOrEqual(950);
    expect(reads.some((read) => read.startsWith("unexpected"))).toBe(false);
  });
});
