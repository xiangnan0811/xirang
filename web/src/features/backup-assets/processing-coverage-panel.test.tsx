import "@testing-library/jest-dom/vitest";
import { useLayoutEffect } from "react";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { runAxe } from "@/test/a11y-helpers";
import type {
  BackupProcessingAdminControl,
  BackupProcessingBackfillPolicy,
  BackupProcessingCoverageSummary,
  BackupProcessingUpdaterCandidate,
  BackupProcessingUpdaterStatus,
} from "@/types/domain";

import {
  ProcessingCoveragePanel,
  type BackupProcessingAdminClient,
} from "./processing-coverage-panel";

const revision = "1".repeat(64);
const candidateId = "2".repeat(32);

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}

function control(): BackupProcessingAdminControl {
  return {
    schemaVersion: 1,
    configured: true,
    localEnabled: true,
    remoteEnabled: false,
    backfillPolicy: {
      schemaVersion: 1,
      revision,
      paused: true,
      batchSize: 50,
      jobsPerHour: 500,
      bytesPerHour: 1_073_741_824,
      providerConcurrency: 2,
      capabilityConcurrency: 2,
    },
  };
}

function coverage(): BackupProcessingCoverageSummary {
  return {
    schemaVersion: 1,
    generatedAt: new Date(Date.now() - 60_000).toISOString(),
    eligible: 12,
    completed: 8,
    partial: 1,
    queued: 2,
    failed: 1,
    unsupported: 0,
    notDeployed: 0,
    stale: 1,
    backlogAgeBucket: "under_1h",
    estimatedSeconds: 60,
    byCapability: [{
      capability: "image.thumbnail",
      profile: "raster_thumbnail_v1",
      eligible: 12,
      completed: 8,
      partial: 1,
      queued: 2,
      failed: 1,
      unsupported: 0,
      notDeployed: 0,
      stale: 1,
    }],
  };
}

function candidate(): BackupProcessingUpdaterCandidate {
  return {
    candidateId,
    sourceKind: "admin_registered",
    sourceId: "offline-2026-07",
    version: "1.2.3",
    manifestDigest: "3".repeat(64),
    signingKeyFingerprint: "4".repeat(64),
    bundleFingerprint: "5".repeat(64),
    state: "verified",
    reason: null,
    verifiedAt: new Date(Date.now() - 5 * 60_000).toISOString(),
    activatedAt: null,
    capabilityChanges: [{
      capability: "image.thumbnail",
      capabilitySchema: "image.thumbnail.v1",
      profiles: ["raster_thumbnail_v1"],
    }],
  };
}

function updater(): BackupProcessingUpdaterStatus {
  return { schemaVersion: 1, enabled: true, onlineEnabled: false, active: null, bundledDefinitions: null };
}

function client(): BackupProcessingAdminClient {
  return {
    getAdminControl: vi.fn(async () => control()),
    getCoverage: vi.fn(async () => coverage()),
    getUpdaterStatus: vi.fn(async () => updater()),
    listOfflineCandidates: vi.fn(async () => [candidate()]),
    scanOfflineCandidates: vi.fn(async () => undefined),
    activateOfflineCandidate: vi.fn(async () => undefined),
    updateBackfillPolicy: vi.fn(async (_token, policy) => ({ ...policy, revision: "6".repeat(64) })),
  };
}

function renderPanel(api: BackupProcessingAdminClient, role: "admin" | "operator" = "admin") {
  const props = { token: "token", role, loadApi: async () => api };
  return render(<ProcessingCoveragePanel {...props} />);
}

describe("ProcessingCoveragePanel", () => {
  let api: BackupProcessingAdminClient;

  beforeEach(() => {
    api = client();
  });

  it("renders bounded coverage and verified candidate metadata without import transports", async () => {
    const { container } = renderPanel(api);

    expect(await screen.findByText(/8 of 12|12 项中已完成 8 项/)).toBeInTheDocument();
    expect(screen.getByText("1.2.3")).toBeInTheDocument();
    expect(screen.getAllByText("image.thumbnail")).toHaveLength(2);
    expect(document.querySelector('input[type="file"]')).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/URL|Path|路径|地址/)).not.toBeInTheDocument();
    expect(await runAxe(container)).toHaveNoViolations();
  });

  it("omits definition health when the updater does not report it", async () => {
    renderPanel(api);

    await screen.findByText(/8 of 12|12 项中已完成 8 项/);
    expect(screen.queryByRole("heading", { name: /ClamAV/ })).not.toBeInTheDocument();
  });

  it("shows built-in definitions on their own, before limits, without the standalone updater", async () => {
    vi.mocked(api.getUpdaterStatus).mockResolvedValue({
      schemaVersion: 1,
      enabled: false,
      onlineEnabled: false,
      active: null,
      bundledDefinitions: {
        state: "current",
        dailyVersion: 27_480,
        builtAt: "2026-12-13T08:12:00Z",
        checkedAt: "2026-12-14T02:00:00Z",
        nextCheck: "2026-12-14T08:00:00Z",
        lastUpdateFailed: true,
      },
    });
    const { container } = renderPanel(api);

    const definitions = await screen.findByRole("heading", { name: /ClamAV/ });
    const limits = screen.getByRole("heading", { name: /Background processing limits|后台处理限额/ });
    expect(definitions.compareDocumentPosition(limits) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByText("27480")).toBeInTheDocument();
    expect(screen.getByText(/\(failed\)|（失败）/)).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/verified active definitions|已验证的生效病毒库/);
    expect(screen.queryByRole("heading", { name: /Worker updater|Worker 更新器/ })).not.toBeInTheDocument();
    expect(screen.queryByText(/Updater disabled|更新器未启用/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Offline only|仅离线/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Scan inbox|扫描收件箱/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Activate|激活/ })).not.toBeInTheDocument();
    expect(await runAxe(container)).toHaveNoViolations();
  });

  it("keeps standalone updater actions unavailable while the updater is disabled", async () => {
    vi.mocked(api.getUpdaterStatus).mockResolvedValue({ ...updater(), enabled: false });
    renderPanel(api);

    expect(await screen.findByRole("button", { name: /Scan inbox|扫描收件箱/ })).toBeDisabled();
    expect(screen.getByRole("button", { name: /Activate 1.2.3|激活 1.2.3/ })).toBeDisabled();
    expect(screen.queryByRole("heading", { name: /ClamAV/ })).not.toBeInTheDocument();
  });

  it("reports expired definitions as unusable for scanning", async () => {
    vi.mocked(api.getUpdaterStatus).mockResolvedValue({
      ...updater(),
      enabled: false,
      bundledDefinitions: {
        state: "expired",
        dailyVersion: 27_400,
        builtAt: "2026-12-01T08:12:00Z",
        checkedAt: "2026-12-14T02:00:00Z",
        nextCheck: null,
        lastUpdateFailed: true,
      },
    });
    renderPanel(api);

    expect(await screen.findByRole("alert")).toHaveTextContent(/Virus scanning is paused|病毒扫描已暂停/);
    expect(screen.queryByText(/verified active definitions|已验证的生效病毒库/)).not.toBeInTheDocument();
  });

  it("uses JSON-only scan and activation controls with the current active fingerprint", async () => {
    const user = userEvent.setup();
    const active = { ...candidate(), state: "active" as const, bundleFingerprint: "7".repeat(64) };
    vi.mocked(api.getUpdaterStatus).mockResolvedValue({ ...updater(), active });
    renderPanel(api);

    await user.click(await screen.findByRole("button", { name: /Scan inbox|扫描收件箱/ }));
    await waitFor(() => expect(api.scanOfflineCandidates).toHaveBeenCalledWith("token", expect.any(AbortSignal)));
    await user.click(screen.getByRole("button", { name: /Activate 1.2.3|激活 1.2.3/ }));
    await waitFor(() => expect(api.activateOfflineCandidate).toHaveBeenCalledWith(
      "token",
      candidateId,
      "7".repeat(64),
      expect.any(AbortSignal)
    ));
  });

  it("updates the paused policy through the current revision", async () => {
    const user = userEvent.setup();
    renderPanel(api);

    const pause = await screen.findByRole("switch", { name: /Pause background processing|暂停后台处理/ });
    expect(pause).toBeChecked();
    await user.click(pause);
    await user.click(screen.getByRole("button", { name: /Save limits|保存限额/ }));
    await waitFor(() => expect(api.updateBackfillPolicy).toHaveBeenCalledWith(
      "token",
      expect.objectContaining({ revision, paused: false, jobsPerHour: 500 }),
      expect.any(AbortSignal)
    ));
  });

  it("isolates a deferred mutation from a new token and role generation", async () => {
    const user = userEvent.setup();
    const oldMutation = deferred<BackupProcessingBackfillPolicy>();
    let oldMutationSignal: AbortSignal | undefined;
    vi.mocked(api.updateBackfillPolicy).mockImplementation((_token, _policy, signal) => {
      oldMutationSignal = signal;
      return oldMutation.promise;
    });
    const nextApi = client();
    const nextMutation = deferred<BackupProcessingBackfillPolicy>();
    vi.mocked(nextApi.updateBackfillPolicy).mockReturnValue(nextMutation.promise);
    const nextRevision = "8".repeat(64);
    vi.mocked(nextApi.getAdminControl).mockResolvedValue({
      ...control(),
      backfillPolicy: {
        ...control().backfillPolicy,
        revision: nextRevision,
        paused: false,
        jobsPerHour: 900,
      },
    });
    const firstProps = { token: "token-a", role: "admin" as const, loadApi: async () => api };
    const operatorProps = { token: "token-b", role: "operator" as const, loadApi: async () => nextApi };
    const nextProps = { token: "token-b", role: "admin" as const, loadApi: async () => nextApi };
    const { rerender } = render(<ProcessingCoveragePanel {...firstProps} />);

    const pause = await screen.findByRole("switch", { name: /Pause background processing|暂停后台处理/ });
    await user.click(pause);
    await user.click(screen.getByRole("button", { name: /Save limits|保存限额/ }));
    await waitFor(() => expect(api.updateBackfillPolicy).toHaveBeenCalledTimes(1));
    expect(oldMutationSignal?.aborted).toBe(false);

    rerender(<ProcessingCoveragePanel {...operatorProps} />);
    expect(oldMutationSignal?.aborted).toBe(true);
    rerender(<ProcessingCoveragePanel {...nextProps} />);

    const jobsPerHour = await screen.findByLabelText(/Jobs per hour|每小时任务数/);
    expect(jobsPerHour).toHaveValue(900);
    expect(screen.getByRole("switch", { name: /Pause background processing|暂停后台处理/ })).toBeEnabled();
    const nextSave = screen.getByRole("button", { name: /Save limits|保存限额/ });
    expect(nextSave).toBeEnabled();
    await user.click(nextSave);
    await waitFor(() => expect(nextApi.updateBackfillPolicy).toHaveBeenCalledTimes(1));
    expect(nextSave).toBeDisabled();

    await act(async () => {
      oldMutation.resolve({
        ...control().backfillPolicy,
        revision: "9".repeat(64),
        paused: true,
        jobsPerHour: 111,
      });
      await oldMutation.promise;
    });

    expect(jobsPerHour).toHaveValue(900);
    expect(screen.getByRole("switch", { name: /Pause background processing|暂停后台处理/ })).not.toBeChecked();
    expect(nextSave).toBeDisabled();

    await act(async () => {
      nextMutation.resolve({
        ...control().backfillPolicy,
        revision: "a".repeat(64),
        paused: false,
        jobsPerHour: 901,
      });
      await nextMutation.promise;
    });
    expect(jobsPerHour).toHaveValue(901);
    expect(nextSave).toBeEnabled();
  });

  it("binds ready resource rendering to the current Admin token before effects run", async () => {
    const observations: boolean[] = [];
    const nextClient = deferred<BackupProcessingAdminClient>();
    const loadApi = (token: string) => token === "token-a" ? Promise.resolve(api) : nextClient.promise;
    function ObservedPanel({ token }: { token: string }) {
      useLayoutEffect(() => {
        if (token === "token-b") {
          observations.push(screen.queryByLabelText(/Jobs per hour|每小时任务数/) !== null);
        }
      }, [token]);
      const props = { token, role: "admin" as const, loadApi: () => loadApi(token) };
      return <ProcessingCoveragePanel {...props} />;
    }
    const { rerender } = render(<ObservedPanel token="token-a" />);
    await screen.findByLabelText(/Jobs per hour|每小时任务数/);
    rerender(<ObservedPanel token="token-b" />);
    expect(observations).toEqual([false]);
    expect(screen.queryByLabelText(/Jobs per hour|每小时任务数/)).not.toBeInTheDocument();
  });

  it("does not load Admin data for a non-Admin role", () => {
    const { container } = renderPanel(api, "operator");

    expect(container).toBeEmptyDOMElement();
    expect(api.getCoverage).not.toHaveBeenCalled();
  });
});
