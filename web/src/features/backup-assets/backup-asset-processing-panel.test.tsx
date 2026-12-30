import "@testing-library/jest-dom/vitest";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { runAxe } from "@/test/a11y-helpers";
import type { BackupAsset, BackupProcessingProduct } from "@/types/domain";

import { buildAssetRows } from "./__tests__/test-utils";
import { BackupAssetProcessingPanel } from "./backup-asset-processing-panel";

const { cancelMock, requestMock, useProcessingMock } = vi.hoisted(() => ({
  cancelMock: vi.fn(),
  requestMock: vi.fn(),
  useProcessingMock: vi.fn(),
}));

vi.mock("./use-backup-asset-processing", () => ({
  useBackupAssetProcessing: useProcessingMock,
}));

function asset(overrides: Partial<BackupAsset> = {}): BackupAsset {
  return { ...buildAssetRows(1)[0].asset, mimeType: "image/png", ...overrides };
}

function product(overrides: Partial<BackupProcessingProduct> = {}): BackupProcessingProduct {
  return {
    schemaVersion: 1,
    jobId: null,
    state: "not_deployed",
    representation: "thumbnail",
    capability: "image.thumbnail",
    profile: "raster_thumbnail_v1",
    coverage: null,
    freshness: "current",
    scanStatus: "not_scanned",
    sensitivityStatus: "unknown",
    reason: "worker_not_deployed",
    retryable: false,
    fallbackActions: ["native_preview", "download"],
    pollAfterSeconds: 0,
    terminal: true,
    ...overrides,
  };
}

function setHookState(current: BackupProcessingProduct, status: "ready" | "error" = "ready") {
  useProcessingMock.mockReturnValue({
    state: {
      revision: 1,
      status,
      products: [current],
      active: current.jobId ? current : null,
      error: status === "error" ? new Error("/private/provider/path") : null,
    },
    request: requestMock,
    cancel: cancelMock,
  });
}

function renderPanel(overrides: Partial<React.ComponentProps<typeof BackupAssetProcessingPanel>> = {}) {
  const props: React.ComponentProps<typeof BackupAssetProcessingPanel> = {
    token: "token",
    asset: asset(),
    canNativePreview: true,
    canDownload: true,
    onOpenPreview: vi.fn(),
    onPrepareDownload: vi.fn(),
    ...overrides,
  };
  return { ...render(<BackupAssetProcessingPanel {...props} />), props };
}

describe("BackupAssetProcessingPanel", () => {
  beforeEach(() => {
    cancelMock.mockReset();
    requestMock.mockReset();
    useProcessingMock.mockReset();
    setHookState(product());
  });

  it("announces queued work politely and cancels the active public interest", async () => {
    const user = userEvent.setup();
    setHookState(product({ jobId: "5".repeat(32), state: "queued", terminal: false, pollAfterSeconds: 2 }));
    renderPanel();

    expect(document.querySelector('[aria-live="polite"]')).toHaveTextContent(/Queued|排队/);
    await user.click(screen.getByRole("button", { name: /Cancel processing|取消处理/ }));
    expect(cancelMock).toHaveBeenCalledTimes(1);
  });

  it("uses only server-allowed fallback commands and retries the closed representation", async () => {
    const user = userEvent.setup();
    const current = product({ state: "failed", retryable: true, fallbackActions: ["download"] });
    setHookState(current);
    const onOpenPreview = vi.fn();
    const onPrepareDownload = vi.fn();
    renderPanel({ onOpenPreview, onPrepareDownload });

    expect(screen.queryByRole("button", { name: /Native preview|原生预览/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /Download|下载/ }));
    expect(onPrepareDownload).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: /Retry processing|重试处理/ }));
    expect(requestMock).toHaveBeenCalledWith("thumbnail");
    expect(onOpenPreview).not.toHaveBeenCalled();
  });

  it("starts a closed enhanced-preview request when the Worker is ready", async () => {
    const user = userEvent.setup();
    setHookState(product({ state: "native", reason: null }));
    renderPanel();

    await user.click(screen.getByRole("button", { name: /Generate enhanced preview|生成增强预览/ }));
    expect(requestMock).toHaveBeenCalledWith("thumbnail");
  });

  it("keeps not-scanned distinct from no-finding in an axe-clean derived preview", async () => {
    const user = userEvent.setup();
    setHookState(product({ state: "derived", scanStatus: "not_scanned", reason: null }));
    const onOpenPreview = vi.fn();
    const { container } = renderPanel({ onOpenPreview });

    expect(screen.getByText(/Not scanned|未扫描/)).toBeInTheDocument();
    expect(screen.queryByText(/No finding|未发现/)).not.toBeInTheDocument();
    expect(await runAxe(container)).toHaveNoViolations();
    await user.click(screen.getByRole("button", { name: /Open enhanced preview|打开增强预览/ }));
    expect(onOpenPreview).toHaveBeenCalledWith("derived");
  });

  it("keeps the native fallback distinct from the derived preview", async () => {
    const user = userEvent.setup();
    setHookState(product({ state: "derived", reason: null, fallbackActions: ["native_preview"] }));
    const onOpenPreview = vi.fn();
    renderPanel({ onOpenPreview });

    await user.click(screen.getByRole("button", { name: /Native preview|原生预览/ }));
    expect(onOpenPreview).toHaveBeenCalledWith("native");
  });

  it("opens the archive member browser only for a ready archive index", async () => {
    const user = userEvent.setup();
    setHookState(product({
      state: "derived",
      representation: "archive_index",
      capability: "archive.inspect",
      profile: "archive_index_v1",
      reason: null,
    }));
    const onBrowseArchive = vi.fn();
    renderPanel({
      asset: asset({ mimeType: "application/zip" }),
      onBrowseArchive,
    });

    await user.click(screen.getByRole("button", { name: /Browse archive contents|浏览归档内容/ }));
    expect(onBrowseArchive).toHaveBeenCalledTimes(1);
  });

  it("renders a safe generic error without exposing raw request detail", () => {
    setHookState(product(), "error");
    renderPanel();

    expect(screen.getByRole("alert")).toHaveTextContent(/Processing status is unavailable|处理状态不可用/);
    expect(screen.getByRole("alert")).not.toHaveTextContent("/private/provider/path");
  });
});

describe("BackupAssetProcessingPanel for a file with no recorded type", () => {
  const refreshMock = vi.fn();
  const typeless = asset({ mimeType: "", name: "photo" });
  const unrecognized = product({ state: "unsupported", capability: null, profile: null, scanStatus: null });
  const offered = product({ state: "native", scanStatus: "not_scanned", reason: null });
  const scan = product({
    jobId: "5".repeat(32), state: "queued", capability: "malware.scan", profile: "signature_scan_v1",
    terminal: false, pollAfterSeconds: 2, reason: null,
  });

  function setState(
    current: BackupProcessingProduct,
    status: "ready" | "loading" | "error" = "ready",
    extra: { cancel?: "pending" | "failed" | "unknown"; continuing?: boolean } = {}
  ) {
    useProcessingMock.mockReturnValue({
      state: { revision: 1, status, products: [current], active: null, error: null, cancel: "idle", continuing: false, ...extra },
      request: requestMock, cancel: cancelMock, refresh: refreshMock,
    });
  }

  beforeEach(() => {
    cancelMock.mockReset();
    requestMock.mockReset();
    refreshMock.mockReset();
    useProcessingMock.mockReset();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("offers no thumbnail until the server recognizes the image", () => {
    setState(unrecognized);
    renderPanel({ asset: typeless });

    expect(screen.queryByRole("button", { name: /thumbnail|缩略图|Generate|生成/i })).not.toBeInTheDocument();
    expect(requestMock).not.toHaveBeenCalled();
    expect(screen.getByText(/^(Type not confirmed|类型未确认)$/)).toBeInTheDocument();
    expect(screen.queryByText(/Bounded text|受限文本/)).not.toBeInTheDocument();
  });

  it.each(["before", "after"])("re-reads a bounded number of times when opened %s the original PNG loads", async (when) => {
    vi.useFakeTimers();
    setState(unrecognized);
    const { props, rerender } = renderPanel({ asset: typeless, deliveredPngKey: when === "before" ? null : "first" });
    if (when === "before") {
      await act(async () => vi.advanceTimersByTimeAsync(60_000));
      expect(refreshMock).not.toHaveBeenCalled();
      rerender(<BackupAssetProcessingPanel {...props} deliveredPngKey="first" />);
    }
    expect(screen.getAllByText(/^(Confirming|确认中)$/)).not.toHaveLength(0);
    expect(screen.queryByText(/^(Unsupported|不支持)$/)).not.toBeInTheDocument();
    await act(async () => vi.advanceTimersByTimeAsync(300));
    await act(async () => vi.advanceTimersByTimeAsync(700));
    expect(refreshMock).toHaveBeenCalledTimes(2);
    for (let step = 0; step < 30; step += 1) await act(async () => vi.advanceTimersByTimeAsync(2_000));
    const bounded = refreshMock.mock.calls.length;
    expect(bounded).toBeLessThanOrEqual(5);

    act(() => screen.getByRole("button", { name: /Check status again|重新查看状态/ }).click());
    await act(async () => vi.advanceTimersByTimeAsync(60_000));
    expect(refreshMock).toHaveBeenCalledTimes(bounded + 1);
    expect(requestMock).not.toHaveBeenCalled();
  });

  it.each(["recognized", "a changed ticket", "closed"])("stops re-reading once %s", async (reason) => {
    vi.useFakeTimers();
    setState(unrecognized);
    const { props, rerender, unmount } = renderPanel({ asset: typeless, deliveredPngKey: "first" });
    await act(async () => vi.advanceTimersByTimeAsync(300));
    expect(refreshMock).toHaveBeenCalledTimes(1);

    if (reason === "closed") unmount();
    else {
      if (reason === "recognized") setState(offered);
      rerender(<BackupAssetProcessingPanel {...props} deliveredPngKey={reason === "recognized" ? "first" : null} />);
    }
    await act(async () => vi.advanceTimersByTimeAsync(60_000));
    expect(refreshMock).toHaveBeenCalledTimes(1);
    expect(requestMock).not.toHaveBeenCalled();
  });

  it("scans only on an explicit click and blocks a second click while the request is pending", async () => {
    const user = userEvent.setup();
    setState(offered);
    const { props, rerender } = renderPanel({ asset: typeless });
    const start = screen.getByRole("button", { name: /Scan and generate thumbnail|扫描并生成缩略图/ });
    expect(requestMock).not.toHaveBeenCalled();
    await user.click(start);
    expect(requestMock).toHaveBeenCalledExactlyOnceWith("thumbnail");

    setState(offered, "loading");
    rerender(<BackupAssetProcessingPanel {...props} />);
    expect(screen.getByRole("button", { name: /Scan and generate thumbnail|扫描并生成缩略图/ })).toBeDisabled();
  });

  it("names each step politely and keeps cancel available between them", async () => {
    const user = userEvent.setup();
    setState(scan);
    const { container, props, rerender } = renderPanel({ asset: typeless });
    const live = document.querySelector('[aria-live="polite"]');
    expect(live).toHaveTextContent(/Scanning the file|正在扫描文件/);
    expect(await runAxe(container)).toHaveNoViolations();

    setState({ ...scan, state: "native", scanStatus: "no_finding", terminal: true, pollAfterSeconds: 0 }, "loading", { continuing: true });
    rerender(<BackupAssetProcessingPanel {...props} />);
    expect(live).toHaveTextContent(/Requesting the thumbnail|正在请求生成缩略图/);
    expect(screen.queryByText(/^(Native|原生)$/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Generate enhanced preview|生成增强预览/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /Cancel processing|取消处理/ }));
    expect(cancelMock).toHaveBeenCalledTimes(1);

    setState(product({ jobId: "6".repeat(32), state: "queued", terminal: false, pollAfterSeconds: 2, reason: null }));
    rerender(<BackupAssetProcessingPanel {...props} />);
    expect(live).toHaveTextContent(/Generating the thumbnail|正在生成缩略图/);
  });

  it("blocks repeated cancels while one is pending and lets a failed one be retried", async () => {
    const user = userEvent.setup();
    setState(scan, "ready", { cancel: "pending" });
    const { props, rerender } = renderPanel({ asset: typeless });
    const live = document.querySelector('[aria-live="polite"]');
    const button = () => screen.getByRole("button", { name: /Cancel processing|取消处理/ });
    expect(button()).toBeDisabled();
    expect(live).toHaveTextContent(/Canceling|正在取消/);

    setState(scan, "ready", { cancel: "failed" });
    rerender(<BackupAssetProcessingPanel {...props} />);
    expect(live).toHaveTextContent(/Canceling failed|取消失败/);
    expect(live).not.toHaveTextContent(/Scanning the file|正在扫描文件/);
    await user.click(button());
    expect(cancelMock).toHaveBeenCalledTimes(1);
  });

  it("says when the cancel outcome is unknown", () => {
    setState(offered, "error", { cancel: "unknown" });
    renderPanel({ asset: typeless });

    expect(screen.getByRole("alert")).toHaveTextContent(/could not be confirmed|无法确认取消结果/);
  });

  it("shows a finding without any way to generate or open a thumbnail", () => {
    setState({ ...scan, state: "unsupported", scanStatus: "finding", terminal: true, pollAfterSeconds: 0 });
    renderPanel({ asset: typeless });

    expect(screen.getByText(/^(Finding|发现风险)$/)).toBeInTheDocument();
    expect(screen.getByText(/no thumbnail will be generated|不会生成缩略图/)).toBeInTheDocument();
    expect(screen.queryByText(/^(Unsupported|不支持)$/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /generate|open enhanced|生成|打开增强/i })).not.toBeInTheDocument();
  });

  it("opens both images as server-confirmed products", async () => {
    const user = userEvent.setup();
    setState(product({ state: "derived", scanStatus: "no_finding", reason: null }));
    const onOpenPreview = vi.fn();
    renderPanel({ asset: typeless, onOpenPreview });

    await user.click(screen.getByRole("button", { name: /Open enhanced preview|打开增强预览/ }));
    await user.click(screen.getByRole("button", { name: /Native preview|原生预览/ }));
    expect(onOpenPreview.mock.calls).toEqual([["derived", true], ["native", true]]);
  });

  it("can re-read the state after a failure", async () => {
    const user = userEvent.setup();
    setState(offered, "error");
    renderPanel({ asset: typeless });

    await user.click(screen.getByRole("button", { name: /Check status again|重新查看状态/ }));
    expect(refreshMock).toHaveBeenCalledTimes(1);
  });
});
