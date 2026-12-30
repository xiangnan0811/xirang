import { act, fireEvent, render as rtlRender, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AuthProvider } from "@/context/auth-context-provider";
import { useAuth } from "@/context/auth-context.hooks";
import type { AuthContextValue } from "@/context/auth-context.shared";
import i18n from "@/i18n";
import { apiClient } from "@/lib/api/client";
import {
  ApiError,
  AUTH_ROLE_KEY,
  AUTH_TOKEN_KEY,
  AUTH_TOTP_ENABLED_KEY,
  AUTH_USER_ID_KEY,
  AUTH_USERNAME_KEY,
} from "@/lib/api/core";
import { StepUpPausedError } from "@/lib/sensitive-step-up";
import { runAxe } from "@/test/a11y-helpers";
import type { BackupExportJob } from "@/types/domain";
import type { BackupAssetExportApi } from "./use-backup-asset-export";

import { renderBackupSurface as render } from "./__tests__/test-utils";
import { ExportJobPanel } from "./export-job-panel";

const ref = { recoveryPointId: "1".repeat(32), entryId: "2".repeat(64) };
const jobId = "3".repeat(32);

function readyJob(): BackupExportJob {
  return {
    schemaVersion: 1,
    id: jobId,
    selectionDigest: "4".repeat(64),
    archiveFormat: "zip",
    archiveProfile: "zip_deflate_v1",
    executionState: "ready",
    resultKind: "complete",
    cleanupState: "none",
    itemCount: 1,
    packedCount: 1,
    skippedCount: 0,
    failedCount: 0,
    logicalBytes: 1234,
    providerBytes: 700,
    artifactBytes: 812,
    errorCategory: null,
    createdAt: new Date(Date.now() - 2_000).toISOString(),
    absoluteDeadline: new Date(Date.now() + 120_000).toISOString(),
    readyAt: new Date(Date.now() - 1_000).toISOString(),
    expiresAt: new Date(Date.now() + 60_000).toISOString(),
    attempt: null,
    items: [{ id: "5".repeat(32), ordinal: 0, state: "packed", logicalBytes: 1234, providerBytes: 700, errorCategory: null }],
    nextCursor: null,
    pollAfterSeconds: 0,
    canCancel: true,
    canDownload: true,
  };
}

function api(): BackupAssetExportApi {
  return {
    create: vi.fn().mockResolvedValue({ job: readyJob(), replay: false }),
    status: vi.fn(), cancel: vi.fn(), issueDownloadTicket: vi.fn(),
  };
}

const runtime: Pick<AuthContextValue, "token" | "role" | "ensureStepUpProof" | "totpEnabled" | "authTransitioning"> = {
  token: "token",
  role: "admin",
  ensureStepUpProof: vi.fn().mockResolvedValue("fresh-proof"),
  totpEnabled: true,
  authTransitioning: false,
};

describe("ExportJobPanel", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    sessionStorage.clear();
  });

  it("renders the Admin transport action only for the exact export ticket denial", async () => {
    const user = userEvent.setup();
    const exportApi = api();
    vi.mocked(exportApi.issueDownloadTicket).mockRejectedValue(new ApiError(503, "private/export/path", {
      data: { reason: { code: "secure_transport_required", params: {} } },
    }));
    const rendered = render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    await user.click(await screen.findByRole("button", { name: /下载归档|Download archive/ }));

    expect(await screen.findByRole("link", { name: /content transport|内容传输/i })).toHaveAttribute(
      "href", "/app/backups/overview#backup-assets-content-transport",
    );
    expect(rendered.container.textContent).not.toContain("private/export/path");
  });

  it("warns about an incomplete archive and counts what its download really contains", async () => {
    const user = userEvent.setup();
    const exportApi = api();
    const partial = { ...readyJob(), resultKind: "partial" as const, itemCount: 3, packedCount: 1, skippedCount: 1, failedCount: 1 };
    vi.mocked(exportApi.create).mockResolvedValue({ job: partial, replay: false });
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));

    expect(await screen.findByRole("button", { name: /下载不完整归档（1\/3）|Download incomplete archive \(1\/3\)/ })).toBeEnabled();
    expect(screen.getByText(/^(归档不完整|Incomplete archive)$/)).toBeVisible();
    expect(screen.getByText(/归档仅含 1\/3 项|contains 1 of 3 items/)).toBeVisible();
  });

  it("keeps the two-factor prerequisite inside the export dialog", () => {
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={{ ...runtime, totpEnabled: false }}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={api()}
      />,
      { totpEnabled: false },
    );
    expect(screen.getAllByRole("link", { name: /启用两步验证|two-factor/i })).toHaveLength(1);
  });

  it("replaces a local estimate with authoritative totals after create", async () => {
    const user = userEvent.setup();
    const onRouteChange = vi.fn();
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={onRouteChange}
        onDismiss={vi.fn()}
        api={api()}
      />,
    );

    expect(screen.getByTestId("export-estimate")).toHaveTextContent("77");
    expect(screen.queryByTestId("export-authoritative")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));

    await waitFor(() => expect(screen.getByTestId("export-authoritative")).toHaveTextContent("1.2 KB"));
    expect(screen.getByTestId("export-selection-digest")).toHaveTextContent("4".repeat(64));
    expect(onRouteChange).toHaveBeenCalledWith(jobId, { replace: false });
  });

  it("keeps the frozen review selection armed when live selection props change", async () => {
    const exportApi = api();
    const user = userEvent.setup();
    const rendered = render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );

    await waitFor(() => expect(screen.getByRole("button", { name: /创建导出|Create export/ })).toBeEnabled());
    rendered.rerender(
      <ExportJobPanel
        open
        selection={[]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );

    const create = screen.getByRole("button", { name: /创建导出|Create export/ });
    expect(create).toBeEnabled();
    await user.click(create);

    expect(exportApi.create).toHaveBeenCalledWith(
      "token",
      expect.objectContaining({ selection: { schemaVersion: 1, kind: "explicit", refs: [ref] } }),
      "fresh-proof",
      expect.any(AbortSignal),
    );
  });

  it("shows the original selection and unknown outcome without offering create or cancel", async () => {
    const exportApi = api();
    vi.mocked(exportApi.create).mockRejectedValue(new TypeError("network unavailable"));
    const user = userEvent.setup();
    const rendered = render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77, name: "original.txt" }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/状态未知|status is unknown/);
    expect(alert).toHaveTextContent("original.txt");
    expect(alert).toHaveTextContent(ref.entryId);
    rendered.rerender(
      <ExportJobPanel open selection={[]} runtime={runtime} onRouteChange={vi.fn()} onDismiss={vi.fn()} api={exportApi} />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(ref.entryId);
    expect(screen.getByRole("button", { name: /创建导出|Create export/ })).toBeDisabled();
    expect(screen.queryByRole("button", { name: /取消导出|Cancel export/ })).not.toBeInTheDocument();
    expect(exportApi.create).toHaveBeenCalledTimes(1);
    expect(exportApi.cancel).not.toHaveBeenCalled();
  });

  it.each(["receipt", "unknown"] as const)("retains a pending export across closing and reopening when the result is %s", async (outcome) => {
    let resolve!: (value: Awaited<ReturnType<BackupAssetExportApi["create"]>>) => void;
    let reject!: (error: Error) => void;
    const pending = new Promise<Awaited<ReturnType<BackupAssetExportApi["create"]>>>((resolvePromise, rejectPromise) => {
      resolve = resolvePromise;
      reject = rejectPromise;
    });
    const exportApi = api();
    vi.mocked(exportApi.create).mockReturnValue(pending);
    const onRouteChange = vi.fn();
    const onDismiss = vi.fn();
    const user = userEvent.setup();
    vi.mocked(exportApi.status).mockResolvedValue(readyJob());
    const props = { selection: [{ ref, logicalBytes: 77 }], runtime, onRouteChange, onDismiss, api: exportApi,
      receiptKey: "current-selection", receipts: new Map<string, Promise<string | null>>() };
    const rendered = render(<ExportJobPanel open {...props} />);
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    await waitFor(() => expect(exportApi.create).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("button", { name: /关闭导出|Close export/ }));
    expect(onDismiss).toHaveBeenCalledTimes(1);
    rendered.unmount();
    await act(async () => {
      if (outcome === "receipt") resolve({ job: readyJob(), replay: false });
      else reject(new TypeError("network unavailable"));
      await pending.catch(() => undefined);
    });
    expect(onRouteChange).not.toHaveBeenCalled();
    expect(exportApi.cancel).not.toHaveBeenCalled();
    const reopened = render(<ExportJobPanel open {...props} />);
    if (outcome === "receipt") {
      expect(await screen.findByTestId("export-authoritative")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: /下载归档|Download archive/ })).toBeEnabled();
      reopened.unmount();
      render(<ExportJobPanel open {...props} />);
      expect(await screen.findByTestId("export-authoritative")).toBeInTheDocument();
      expect(exportApi.status).toHaveBeenCalledTimes(2);
    } else {
      expect(await screen.findByRole("alert")).toHaveTextContent(ref.entryId);
      expect(screen.getByRole("button", { name: /创建导出|Create export/ })).toBeDisabled();
    }
    expect(exportApi.create).toHaveBeenCalledTimes(1);
  });

  it("reopens an accepted packing job and offers an explicit new export for its frozen selection", async () => {
    const user = userEvent.setup();
    const exportApi = api();
    const packing = { ...readyJob(), executionState: "running" as const, resultKind: null, canDownload: false, pollAfterSeconds: 300 };
    vi.mocked(exportApi.create).mockResolvedValue({ job: packing, replay: false });
    vi.mocked(exportApi.status).mockResolvedValue(packing);
    const receipts = new Map<string, Promise<string | null>>();
    const onRouteChange = vi.fn();
    const props = { selection: [{ ref, logicalBytes: 77 }], runtime, onRouteChange, onDismiss: vi.fn(), api: exportApi };
    const first = render(<ExportJobPanel open {...props} receiptKey="selection" receipts={receipts} />);
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    expect(await screen.findByTestId("export-authoritative")).toBeInTheDocument();
    first.unmount();

    const second = render(<ExportJobPanel open {...props} receiptKey="selection" receipts={receipts} />);
    expect(await screen.findByTestId("export-authoritative")).toBeInTheDocument();
    expect(exportApi.status).toHaveBeenCalledWith("token", jobId, expect.objectContaining({ limit: 100 }));
    expect(exportApi.create).toHaveBeenCalledTimes(1);
    // The workspace clears the review key after routing to the accepted job.
    second.rerender(<ExportJobPanel open {...props} exportJobId={jobId} receipts={receipts} />);
    await user.click(screen.getByRole("button", { name: /新建导出|New export/ }));
    expect(screen.getByTestId("export-estimate")).toHaveTextContent("77");
    expect(exportApi.create).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    await waitFor(() => expect(exportApi.create).toHaveBeenCalledTimes(2));
    expect(vi.mocked(exportApi.create).mock.calls[1]?.[1].selection).toEqual({ schemaVersion: 1, kind: "explicit", refs: [ref] });
  });

  it("keeps a lost replacement uncertain when the prior routed job is reloaded and reopened", async () => {
    const user = userEvent.setup();
    let rejectReplacement!: (error: Error) => void;
    const pending = new Promise<Awaited<ReturnType<BackupAssetExportApi["create"]>>>((_, reject) => {
      rejectReplacement = reject;
    });
    const exportApi = api();
    vi.mocked(exportApi.create).mockResolvedValueOnce({ job: readyJob(), replay: false }).mockReturnValueOnce(pending);
    vi.mocked(exportApi.status).mockResolvedValue(readyJob());
    const receipts = new Map<string, Promise<string | null>>();
    const props = { selection: [{ ref, logicalBytes: 77 }], runtime, onRouteChange: vi.fn(), onDismiss: vi.fn(), api: exportApi, receipts };
    const panel = render(<ExportJobPanel open {...props} receiptKey="selection" />);
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    await screen.findByTestId("export-authoritative");
    panel.rerender(<ExportJobPanel open {...props} exportJobId={jobId} />);
    await waitFor(() => expect(exportApi.status).toHaveBeenCalled());
    await user.click(screen.getByRole("button", { name: /新建导出|New export/ }));
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    await waitFor(() => expect(exportApi.create).toHaveBeenCalledTimes(2));
    const readsBeforeRoute = vi.mocked(exportApi.status).mock.calls.length;
    panel.rerender(<ExportJobPanel open {...props} />);
    panel.rerender(<ExportJobPanel open {...props} exportJobId={jobId} />);
    expect(exportApi.status).toHaveBeenCalledTimes(readsBeforeRoute);
    await act(async () => { rejectReplacement(new TypeError("response lost")); await pending.catch(() => undefined); });
    expect(await screen.findByRole("alert")).toHaveTextContent(/状态未知|status is unknown/);
    await user.click(screen.getByRole("button", { name: /重新加载|Reload/ }));
    expect(await screen.findByTestId("export-authoritative")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/状态未知|status is unknown/);
    expect(screen.queryByRole("button", { name: /新建导出|New export/ })).not.toBeInTheDocument();
    expect(exportApi.create).toHaveBeenCalledTimes(2);
    panel.unmount();
    render(<ExportJobPanel open {...props} receiptKey="selection" />);
    expect(await screen.findByRole("alert")).toHaveTextContent(/状态未知|status is unknown/);
    expect(screen.getByRole("button", { name: /创建导出|Create export/ })).toBeDisabled();
    expect(exportApi.create).toHaveBeenCalledTimes(2);
  });

  it("keeps the accepted receipt if a new export is opened but not submitted", async () => {
    const user = userEvent.setup();
    const exportApi = api();
    vi.mocked(exportApi.status).mockResolvedValue(readyJob());
    const receipts = new Map<string, Promise<string | null>>();
    const props = { selection: [{ ref, logicalBytes: 77 }], runtime, onRouteChange: vi.fn(), onDismiss: vi.fn(), api: exportApi, receiptKey: "selection", receipts };
    const first = render(<ExportJobPanel open {...props} />);
    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    await screen.findByTestId("export-authoritative");
    await user.click(screen.getByRole("button", { name: /新建导出|New export/ }));
    first.unmount();
    render(<ExportJobPanel open {...props} />);
    expect(await screen.findByTestId("export-authoritative")).toBeInTheDocument();
    expect(exportApi.create).toHaveBeenCalledTimes(1);
  });

  it("honors the server-approved cancel action for a ready artifact", async () => {
    const user = userEvent.setup();
    const exportApi = api();
    vi.mocked(exportApi.cancel).mockResolvedValue({
      ...readyJob(),
      executionState: "canceled",
      canCancel: false,
      canDownload: false,
    });
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );

    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    await user.click(await screen.findByRole("button", { name: /取消导出|Cancel export/ }));

    expect(exportApi.cancel).toHaveBeenCalledWith("token", jobId, expect.any(AbortSignal));
    await waitFor(() => expect(screen.getByTestId("export-authoritative")).toHaveTextContent(/已取消|Canceled/));
  });

  it("keeps the continuation visible at the DOM cap so ordinal 249 remains reachable", async () => {
    const jobSnapshot = readyJob();
    const firstPage = readyJobPage(jobSnapshot, 0, 100, "page-two");
    const secondPage = readyJobPage(jobSnapshot, 100, 100, "page-three");
    const thirdPage = readyJobPage(jobSnapshot, 200, 50, null);
    const exportApi: BackupAssetExportApi = {
      create: vi.fn().mockResolvedValue({ job: firstPage, replay: false }),
      status: vi.fn()
        .mockResolvedValueOnce(secondPage)
        .mockResolvedValueOnce(thirdPage),
      cancel: vi.fn(),
      issueDownloadTicket: vi.fn(),
    };
    const user = userEvent.setup();
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );

    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    expect(await screen.findAllByRole("listitem")).toHaveLength(100);
    await user.click(screen.getByRole("button", { name: /加载更多导出项|Load more export items/ }));

    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(200));
    expect(screen.getAllByRole("listitem").at(-1)).toHaveTextContent("200");
    await user.click(screen.getByRole("button", { name: /加载更多导出项|Load more export items/ }));

    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(200));
    expect(screen.getAllByRole("listitem")[0]).toHaveTextContent("51");
    expect(screen.getAllByRole("listitem").at(-1)).toHaveTextContent("250");
    expect(screen.getByText(/当前显示第 51–250 项|Showing items 51–250/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /加载更多导出项|Load more export items/ })).not.toBeInTheDocument();
  });

  it("keeps export results as a named status list without a fake button tab stop", async () => {
    const firstPage = readyJobPage(readyJob(), 0, 100, "page-two");
    const user = userEvent.setup();
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={{ ...api(), create: vi.fn().mockResolvedValue({ job: firstPage, replay: false }) }}
      />,
    );

    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));

    const items = await screen.findByRole("list");
    expect(items).toHaveAttribute("aria-labelledby", "backup-export-items-title");
    expect(items).not.toHaveAttribute("tabindex");
    expect(items).not.toHaveAttribute("role", "button");
    expect(items).toHaveClass("max-h-64", "overflow-y-auto");
    expect(screen.queryByRole("button", { name: /^逐项结果$|^Per-item results$/ })).not.toBeInTheDocument();
    expect(screen.getAllByRole("listitem")).toHaveLength(100);
    await act(async () => {
      expect(await runAxe(screen.getByTestId("export-job-panel"))).toHaveNoViolations();
    });
  });
  it("reports authoritative partial counts and each closed item failure", async () => {
    const partialJob: BackupExportJob = {
      ...readyJob(),
      resultKind: "partial",
      itemCount: 3,
      packedCount: 1,
      skippedCount: 1,
      failedCount: 1,
      items: [
        { id: "5".repeat(32), ordinal: 0, state: "packed", logicalBytes: 10, providerBytes: 10, errorCategory: null },
        { id: "6".repeat(32), ref, ordinal: 1, state: "skipped", logicalBytes: 0, providerBytes: 0, errorCategory: "link_metadata_unavailable" },
        { id: "7".repeat(32), ref: { ...ref, entryId: "9".repeat(64) }, ordinal: 2, state: "failed", logicalBytes: 0, providerBytes: 0, errorCategory: "source_changed" },
      ],
    };
    const exportApi: BackupAssetExportApi = {
      create: vi.fn().mockResolvedValue({ job: partialJob, replay: false }),
      status: vi.fn(),
      cancel: vi.fn(),
      issueDownloadTicket: vi.fn(),
    };
    const user = userEvent.setup();
    const rendered = render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77, name: "known-selected-name" }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );

    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));

    expect(await screen.findByText(/部分结果|Partial result/)).toBeInTheDocument();
    expect(screen.getAllByText("known-selected-name")).toHaveLength(1);
    expect(screen.getByText(/已打包 1.*已跳过 1.*失败 1|1 packed.*1 skipped.*1 failed/)).toBeInTheDocument();
    expect(screen.getByText(/链接元数据不可用|Link metadata unavailable/)).toBeInTheDocument();
    expect(screen.getByText(/来源已变化|Source changed/)).toBeInTheDocument();
    expect(screen.getByText(new RegExp(ref.entryId))).toHaveTextContent(ref.recoveryPointId);
    expect(screen.getByText(new RegExp("9".repeat(64)))).toHaveTextContent(ref.recoveryPointId);
    expect(screen.getByText(/检查来源并重新创建导出|Review the source and create a new export/)).toBeInTheDocument();
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "3");
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuemax", "3");
    rendered.rerender(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77, name: "known-selected-name" }]}
        runtime={{ ...runtime, authTransitioning: true }}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );
    expect(screen.queryByText("known-selected-name")).not.toBeInTheDocument();
  });

  it("renders a second-granular ready TTL outside the polite live region", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-07-23T00:00:00Z"));
    const ttlJob: BackupExportJob = {
      ...readyJob(),
      readyAt: new Date(Date.now() - 1_000).toISOString(),
      expiresAt: new Date(Date.now() + 61_000).toISOString(),
      absoluteDeadline: new Date(Date.now() + 120_000).toISOString(),
    };
    const exportApi: BackupAssetExportApi = {
      create: vi.fn().mockResolvedValue({ job: ttlJob, replay: false }),
      status: vi.fn(),
      cancel: vi.fn(),
      issueDownloadTicket: vi.fn(),
    };
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );

    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
      await Promise.resolve();
    });
    const countdown = screen.getByTestId("export-ttl");
    expect(countdown).toHaveTextContent("1:01");
    expect(countdown).not.toHaveAttribute("aria-live");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
    expect(countdown).toHaveTextContent("1:00");
  });

  it("describes retry_wait as an automatic retry without a manual retry command", async () => {
    const retryJob: BackupExportJob = {
      ...readyJob(),
      executionState: "retry_wait",
      resultKind: null,
      packedCount: 0,
      logicalBytes: 77,
      providerBytes: 0,
      artifactBytes: 0,
      readyAt: null,
      expiresAt: null,
      items: [{ id: "5".repeat(32), ordinal: 0, state: "pending", logicalBytes: 0, providerBytes: 0, errorCategory: null }],
      pollAfterSeconds: 2,
      canCancel: true,
      canDownload: false,
    };
    const user = userEvent.setup();
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={runtime}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={{ ...api(), create: vi.fn().mockResolvedValue({ job: retryJob, replay: false }) }}
      />,
    );

    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));

    expect(await screen.findAllByText(/将自动重试|Retrying automatically/)).not.toHaveLength(0);
    expect(screen.queryByRole("button", { name: /手动重试|Retry manually/ })).not.toBeInTheDocument();
  });

  it("returns to review with selection, format and profile intact when the step-up prompt is canceled, then retries", async () => {
    sessionStorage.setItem(AUTH_TOKEN_KEY, "token");
    sessionStorage.setItem(AUTH_USERNAME_KEY, "admin");
    sessionStorage.setItem(AUTH_ROLE_KEY, "admin");
    sessionStorage.setItem(AUTH_USER_ID_KEY, "1");
    sessionStorage.setItem(AUTH_TOTP_ENABLED_KEY, "true");
    vi.spyOn(apiClient, "requestStepUpProof").mockResolvedValueOnce({
      proof: "verified-proof",
      expiresAt: new Date(Date.now() + 60_000).toISOString(),
      proofTtlSeconds: 60,
    });
    const exportApi = api();
    vi.mocked(exportApi.create).mockResolvedValue({
      job: { ...readyJob(), archiveFormat: "tar", archiveProfile: "tar_none_v1" },
      replay: false,
    });
    const user = userEvent.setup();
    function Harness({ selection }: { selection: [{ ref: typeof ref; logicalBytes: number }] | [] }) {
      const auth = useAuth();
      return (
        <ExportJobPanel
          open
          selection={selection}
          runtime={auth}
          onRouteChange={vi.fn()}
          onDismiss={vi.fn()}
          api={exportApi}
        />
      );
    }
    const rendered = rtlRender(
      <MemoryRouter initialEntries={["/app/backups/data"]}>
        <AuthProvider>
          <Harness selection={[{ ref, logicalBytes: 77 }]} />
        </AuthProvider>
      </MemoryRouter>,
    );

    const formatSelect = screen.getByLabelText(/归档格式|Archive format/);
    const profileSelect = screen.getByLabelText(/压缩配置|Compression profile/);
    await user.selectOptions(formatSelect, "tar");
    await user.selectOptions(profileSelect, "tar_none_v1");

    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));
    expect(await screen.findByRole("dialog", { name: i18n.t("stepUp.title") })).toBeInTheDocument();

    rendered.rerender(
      <MemoryRouter initialEntries={["/app/backups/data"]}>
        <AuthProvider>
          <Harness selection={[]} />
        </AuthProvider>
      </MemoryRouter>,
    );

    await user.click(screen.getByRole("button", { name: i18n.t("common.cancel") }));

    await waitFor(() => expect(screen.queryByRole("dialog", { name: i18n.t("stepUp.title") })).not.toBeInTheDocument());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(formatSelect).toHaveValue("tar");
    expect(formatSelect).toBeEnabled();
    expect(profileSelect).toHaveValue("tar_none_v1");
    expect(profileSelect).toBeEnabled();
    expect(screen.getByTestId("export-estimate")).toHaveTextContent("77");
    expect(exportApi.create).not.toHaveBeenCalled();

    const createButton = screen.getByRole("button", { name: /创建导出|Create export/ });
    expect(createButton).toBeEnabled();
    await user.click(createButton);
    expect(await screen.findByRole("dialog", { name: i18n.t("stepUp.title") })).toBeInTheDocument();
    await user.type(screen.getByLabelText(i18n.t("stepUp.codeLabel")), "123456");
    await user.click(screen.getByRole("button", { name: i18n.t("stepUp.verify") }));

    expect(await screen.findByTestId("export-authoritative")).toBeInTheDocument();
    expect(exportApi.create).toHaveBeenCalledTimes(1);
    expect(exportApi.create).toHaveBeenCalledWith(
      "token",
      expect.objectContaining({
        selection: { schemaVersion: 1, kind: "explicit", refs: [ref] },
        archiveFormat: "tar",
        archiveProfile: "tar_none_v1",
      }),
      "verified-proof",
      expect.any(AbortSignal),
    );
  });

  it.each([
    ["untyped cancelled message", new Error(i18n.t("stepUp.cancelled"))],
    ["auth transition", new StepUpPausedError()],
    ["real error", new TypeError("proof dialog failed")],
  ] as const)("shows an alert and disables create on %s before create dispatch", async (_label, error) => {
    const exportApi = api();
    const user = userEvent.setup();
    render(
      <ExportJobPanel
        open
        selection={[{ ref, logicalBytes: 77 }]}
        runtime={{ ...runtime, ensureStepUpProof: vi.fn().mockRejectedValue(error) }}
        onRouteChange={vi.fn()}
        onDismiss={vi.fn()}
        api={exportApi}
      />,
    );

    await user.click(screen.getByRole("button", { name: /创建导出|Create export/ }));

    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /创建导出|Create export/ })).toBeDisabled();
    expect(exportApi.create).not.toHaveBeenCalled();
  });
});

function readyJobPage(
  jobSnapshot: BackupExportJob,
  start: number,
  count: number,
  nextCursor: string | null,
): BackupExportJob {
  return {
    ...jobSnapshot,
    itemCount: 250,
    packedCount: 250,
    logicalBytes: 250,
    providerBytes: 250,
    items: Array.from({ length: count }, (_, offset) => ({
      id: (start + offset + 1).toString(16).padStart(32, "0"),
      ordinal: start + offset,
      state: "packed" as const,
      logicalBytes: 1,
      providerBytes: 1,
      errorCategory: null,
    })),
    nextCursor,
  };
}
