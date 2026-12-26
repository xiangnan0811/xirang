import "@testing-library/jest-dom/vitest";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { setLanguage } from "@/i18n";
import { ApiError } from "@/lib/api/core";
import { runAxe } from "@/test/a11y-helpers";
import type { CatalogStatus, TaskRecord } from "@/types/domain";
import { TaskPreviewConnectDialog } from "./task-preview-connect-dialog";

function LocationDisplay() {
  const location = useLocation();
  return <div data-testid="router-location">{`${location.pathname}${location.search}`}</div>;
}

const { apiClientMock } = vi.hoisted(() => ({
  apiClientMock: {
    connectBackupRepository: vi.fn(),
    getRecoveryPointCatalogStatus: vi.fn(),
  },
}));

vi.mock("@/lib/api/client", () => ({ apiClient: apiClientMock }));

const pointId = "2".repeat(32);
const task: TaskRecord = {
  id: 7,
  name: "nightly-rsync",
  policyName: "nightly-rsync",
  nodeId: 1,
  nodeName: "backup-node",
  status: "success",
  progress: 100,
  startedAt: "-",
  speedMbps: 0,
  enabled: true,
  executorType: "rsync",
  rsyncPublication: {
    mode: "legacy_mutable",
    state: "legacy",
    reasonCode: "legacy",
    capabilityRevision: 1,
    taskRevision: "1",
    seedFullCopyRequired: false,
  },
};

function mutationResult() {
  return {
    status: "available" as const,
    value: {
      repository: {},
      mutablePoint: { id: pointId },
    },
  };
}

function catalogStatus(overrides: Partial<CatalogStatus> = {}) {
  return {
    status: "available" as const,
    value: {
      generation: {
        id: "3".repeat(32),
        sequence: 1,
        state: "complete" as const,
        startedAt: "2026-08-29T00:00:00.000Z",
        finishedAt: "2026-08-29T00:00:01.000Z",
        errorCode: "" as const,
        correlationId: "",
      },
      latestBuild: null,
      coverage: {
        status: "complete" as const,
        indexedEntries: 0,
        expectedEntries: 0,
        manifestDigest: "",
        observedAt: "2026-08-29T00:00:01.000Z",
      },
      staleness: { status: "fresh" as const, observedAt: null, reason: null },
      contentAvailability: { available: true, reason: null },
      permissions: { list: true, preview: false, download: false },
      ...overrides,
    },
  };
}

describe("TaskPreviewConnectDialog", () => {
  beforeEach(() => {
    apiClientMock.connectBackupRepository.mockReset();
    apiClientMock.getRecoveryPointCatalogStatus.mockReset();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("explains the read-only boundary, connects task-only, auto-navigates when ready, and keeps link fallback", async () => {
    apiClientMock.connectBackupRepository.mockResolvedValue(mutationResult());
    apiClientMock.getRecoveryPointCatalogStatus.mockResolvedValue(catalogStatus());
    const onConnected = vi.fn();
    const user = userEvent.setup();

    render(
      <MemoryRouter initialEntries={["/app/tasks"]}>
        <LocationDisplay />
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" onConnected={onConnected} />
      </MemoryRouter>,
    );

    expect(screen.getByText(/1\. 连接存储 → 2\. 扫描文件目录 → 3\. 准备就绪/)).toBeInTheDocument();
    expect(screen.getByText(/仅只读扫描，不会修改或删除任何备份文件/)).toBeInTheDocument();
    expect(screen.getByText("点击「开始扫描」后将生成可浏览的文件列表。").closest("[role=status]"))
      .toHaveAttribute("aria-live", "polite");
    expect(screen.getAllByRole("status")).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "开始扫描" }));

    await waitFor(() => {
      expect(apiClientMock.connectBackupRepository).toHaveBeenCalledWith(
        "token",
        { taskId: 7 },
        expect.any(AbortSignal),
      );
      expect(apiClientMock.getRecoveryPointCatalogStatus).toHaveBeenCalledWith(
        "token",
        pointId,
        expect.any(AbortSignal),
        true,
      );
    });
    expect(await screen.findByText("文件列表已准备就绪")).toBeInTheDocument();
    expect(onConnected).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(screen.getByTestId("router-location")).toHaveTextContent(`/app/backups/data?taskId=7&recoveryPointId=${pointId}`));
    expect(screen.getByRole("link", { name: "打开文件列表" })).toHaveAttribute(
      "href",
      `/app/backups/data?taskId=7&recoveryPointId=${pointId}`,
    );
    await expect(runAxe(document.body)).resolves.toHaveNoViolations();
  });

  it("rechecks the live task before connecting", async () => {
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" /></MemoryRouter>);
    expect(screen.getByRole("button", { name: "开始扫描" })).toBeEnabled();
    view.rerender(<MemoryRouter><TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={{ ...task, hasActiveRun: true }} token="token" /></MemoryRouter>);
    expect(screen.getByRole("button", { name: "开始扫描" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "开始扫描" }));
    expect(apiClientMock.connectBackupRepository).not.toHaveBeenCalled();
    view.rerender(<MemoryRouter><TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={{ ...task, archived: true }} token="token" /></MemoryRouter>);
    expect(screen.getByRole("button", { name: "开始扫描" })).toBeDisabled();
  });

  it.each([
    ["zh", "关闭"],
    ["en", "Close"],
  ] as const)("localizes both dialog close controls in %s", async (language, accessibleName) => {
    await setLanguage(language);
    render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );

    expect(screen.getAllByRole("button", { name: accessibleName })).toHaveLength(2);
    await setLanguage("zh");
  });

  it("fails closed for a blocked Connect result or a missing mutable point", async () => {
    const user = userEvent.setup();
    const { rerender } = render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );
    apiClientMock.connectBackupRepository.mockResolvedValueOnce({
      status: "blocked",
      reason: { code: "unknown_internal_state", params: {} },
    });
    await user.click(screen.getByRole("button", { name: "开始扫描" }));
    expect(await screen.findByText("暂时无法连接该任务的备份目录，请稍后重试或检查任务配置。")).toBeInTheDocument();
    expect(apiClientMock.getRecoveryPointCatalogStatus).not.toHaveBeenCalled();

    rerender(
      <MemoryRouter>
        <TaskPreviewConnectDialog open={false} onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );
    rerender(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );
    apiClientMock.connectBackupRepository.mockResolvedValueOnce({
      ...mutationResult(),
      value: { ...mutationResult().value, mutablePoint: null },
    });
    await user.click(screen.getByRole("button", { name: "开始扫描" }));
    expect(await screen.findByText("未找到可浏览的备份内容，请刷新任务后重试。")).toBeInTheDocument();
    expect(apiClientMock.getRecoveryPointCatalogStatus).not.toHaveBeenCalled();
  });

  it.each([
    ["failed", "扫描文件目录失败，请稍后重试。"],
    ["partial", "文件目录扫描未完整完成，请稍后重试。"],
    ["unavailable", "文件目录当前暂不可用，请稍后重试。"],
  ] as const)("uses a stable message for %s catalog coverage", async (coverage, message) => {
    apiClientMock.connectBackupRepository.mockResolvedValue(mutationResult());
    apiClientMock.getRecoveryPointCatalogStatus.mockResolvedValue(catalogStatus({
      generation: coverage === "failed" ? {
        ...catalogStatus().value.generation!,
        state: "failed",
        errorCode: "catalog_build_failed",
      } : null,
      coverage: { ...catalogStatus().value.coverage, status: coverage },
      contentAvailability: { available: false, reason: null },
    }));

    render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );
    await userEvent.click(screen.getByRole("button", { name: "开始扫描" }));

    expect(await screen.findByText(message)).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/catalog_build_failed|provider|database/i);
  });

  it("uses a stable request failure notice without exposing backend details", async () => {
    apiClientMock.connectBackupRepository.mockRejectedValue(new Error("PRIVATE database connection failed"));

    render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );
    await userEvent.click(screen.getByRole("button", { name: "开始扫描" }));

    expect(await screen.findByText("扫描备份目录失败，请稍后重试。")).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/PRIVATE|database connection failed/i);
  });

  it("times out in the foreground without disconnecting or claiming indexing failed", async () => {
    vi.useFakeTimers();
    apiClientMock.connectBackupRepository.mockResolvedValue(mutationResult());
    apiClientMock.getRecoveryPointCatalogStatus.mockResolvedValue(catalogStatus({
      generation: null,
      coverage: { ...catalogStatus().value.coverage, status: "building" },
      contentAvailability: { available: false, reason: null },
    }));

    render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("button", { name: "开始扫描" }));
    await vi.advanceTimersByTimeAsync(0);
    expect(apiClientMock.getRecoveryPointCatalogStatus).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(118_000);

    expect(screen.getByText("扫描可能需要一些时间，可关闭并在稍后从任务重新打开。")).toBeInTheDocument();
    expect(screen.queryByText("扫描文件目录失败，请稍后重试。")).not.toBeInTheDocument();
    expect(apiClientMock.getRecoveryPointCatalogStatus).toHaveBeenCalledTimes(60);
    expect(apiClientMock).not.toHaveProperty("disconnectBackupRepository");
  });

  it("uses a wall-clock deadline when a catalog request never settles", async () => {
    vi.useFakeTimers();
    let catalogSignal: AbortSignal | undefined;
    apiClientMock.connectBackupRepository.mockResolvedValue(mutationResult());
    apiClientMock.getRecoveryPointCatalogStatus.mockImplementation((...args: unknown[]) => {
      catalogSignal = args[2] as AbortSignal;
      return new Promise(() => undefined);
    });

    render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("button", { name: "开始扫描" }));
    await vi.advanceTimersByTimeAsync(0);
    expect(apiClientMock.getRecoveryPointCatalogStatus).toHaveBeenCalledTimes(1);
    expect(screen.getByText("已连接存储，目录扫描正在排队或进行中，可能需要一些时间。可关闭并稍后从任务重新打开。")).toBeInTheDocument();

    await vi.advanceTimersByTimeAsync(119_999);
    expect(screen.getByText("已连接存储，目录扫描正在排队或进行中，可能需要一些时间。可关闭并稍后从任务重新打开。")).toBeInTheDocument();
    await vi.advanceTimersByTimeAsync(1);

    expect(catalogSignal?.aborted).toBe(true);
    expect(screen.getByText("扫描可能需要一些时间，可关闭并在稍后从任务重新打开。")).toBeInTheDocument();
    expect(screen.queryByText("扫描备份目录失败，请稍后重试。")).not.toBeInTheDocument();
  });

  it.each(["task", "token"] as const)(
    "aborts an in-flight catalog request, clears its deadline, and ignores a late result when %s changes",
    async (changedValue) => {
      vi.useFakeTimers();
      let catalogSignal: AbortSignal | undefined;
      let resolveCatalog!: (value: ReturnType<typeof catalogStatus>) => void;
      apiClientMock.connectBackupRepository.mockResolvedValue(mutationResult());
      apiClientMock.getRecoveryPointCatalogStatus.mockImplementation((...args: unknown[]) => {
        catalogSignal = args[2] as AbortSignal;
        return new Promise((resolve) => {
          resolveCatalog = resolve;
        });
      });
      const view = render(
        <MemoryRouter>
          <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token-a" />
        </MemoryRouter>,
      );
      fireEvent.click(screen.getByRole("button", { name: "开始扫描" }));
      await vi.advanceTimersByTimeAsync(0);
      expect(catalogSignal?.aborted).toBe(false);
      expect(vi.getTimerCount()).toBe(1);

      const nextTask = changedValue === "task"
        ? { ...task, id: 8, name: "next-rsync", policyName: "next-rsync" }
        : task;
      const nextToken = changedValue === "token" ? "token-b" : "token-a";
      view.rerender(
        <MemoryRouter>
          <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={nextTask} token={nextToken} />
        </MemoryRouter>,
      );
      await vi.advanceTimersByTimeAsync(0);
      expect(catalogSignal?.aborted).toBe(true);
      expect(vi.getTimerCount()).toBe(0);

      resolveCatalog(catalogStatus());
      await vi.advanceTimersByTimeAsync(0);
      expect(screen.queryByText("文件列表已准备就绪")).not.toBeInTheDocument();
      expect(screen.getByText("点击「开始扫描」后将生成可浏览的文件列表。")).toBeInTheDocument();
    },
  );

  it("aborts the in-flight request when unmounted", async () => {
    let signal: AbortSignal | undefined;
    apiClientMock.connectBackupRepository.mockImplementation((...args: unknown[]) => {
      signal = args[2] as AbortSignal;
      return new Promise(() => undefined);
    });
    const user = userEvent.setup();
    const view = render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );
    await user.click(screen.getByRole("button", { name: "开始扫描" }));
    expect(signal?.aborted).toBe(false);

    view.unmount();

    expect(signal?.aborted).toBe(true);
  });

  it("aborts stale work when the task or token changes or the controlled dialog closes", async () => {
    const signals: AbortSignal[] = [];
    apiClientMock.connectBackupRepository.mockImplementation((...args: unknown[]) => {
      signals.push(args[2] as AbortSignal);
      return new Promise(() => undefined);
    });
    const user = userEvent.setup();
    const view = render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token-a" />
      </MemoryRouter>,
    );
    await user.click(screen.getByRole("button", { name: "开始扫描" }));

    view.rerender(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token-b" />
      </MemoryRouter>,
    );
    expect(signals[0].aborted).toBe(true);
    await user.click(screen.getByRole("button", { name: "开始扫描" }));

    const nextTask = { ...task, id: 8, name: "next-rsync", policyName: "next-rsync" };
    view.rerender(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={nextTask} token="token-b" />
      </MemoryRouter>,
    );
    expect(signals[1].aborted).toBe(true);
    await user.click(screen.getByRole("button", { name: "开始扫描" }));

    view.rerender(
      <MemoryRouter>
        <TaskPreviewConnectDialog open={false} onOpenChange={vi.fn()} task={nextTask} token="token-b" />
      </MemoryRouter>,
    );
    expect(signals[2].aborted).toBe(true);
  });

  it("polls from initial pending to ready and navigates when ready", async () => {
    vi.useFakeTimers();
    apiClientMock.connectBackupRepository.mockResolvedValue(mutationResult());
    apiClientMock.getRecoveryPointCatalogStatus
      .mockResolvedValueOnce(catalogStatus({
        generation: null,
        latestBuild: null,
        coverage: { ...catalogStatus().value.coverage, status: "unavailable" },
        staleness: { status: "unknown", observedAt: null, reason: null },
        contentAvailability: { available: true, reason: null },
        permissions: { list: true, preview: false, download: false },
      }))
      .mockResolvedValueOnce(catalogStatus());

    render(
      <MemoryRouter initialEntries={["/app/tasks"]}>
        <LocationDisplay />
        <TaskPreviewConnectDialog open onOpenChange={vi.fn()} task={task} token="token" />
      </MemoryRouter>,
    );

    fireEvent.click(screen.getByRole("button", { name: "开始扫描" }));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });

    expect(apiClientMock.getRecoveryPointCatalogStatus).toHaveBeenCalledTimes(1);
    expect(screen.getByText("已连接存储，目录扫描正在排队或进行中，可能需要一些时间。可关闭并稍后从任务重新打开。")).toBeInTheDocument();

    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });

    expect(apiClientMock.getRecoveryPointCatalogStatus).toHaveBeenCalledTimes(2);
    expect(screen.getByText("文件列表已准备就绪")).toBeInTheDocument();
    expect(screen.getByTestId("router-location")).toHaveTextContent(
      `/app/backups/data?taskId=7&recoveryPointId=${pointId}`,
    );
  });

  it("handles the exact single-file target outcome with close only and no retry or download", async () => {
    const user = userEvent.setup();
    const singleFileResult = {
      status: "blocked" as const,
      reason: {
        code: "rsync_single_file_target_unsupported",
        params: {},
      },
    };
    let resolveConnect!: (value: typeof singleFileResult) => void;
    // The configured ES2022 library does not include Promise.withResolvers.
    apiClientMock.connectBackupRepository.mockImplementation(() => new Promise((resolve) => {
      resolveConnect = resolve;
    }));

    const onOpenChange = vi.fn();
    render(
      <MemoryRouter>
        <TaskPreviewConnectDialog open onOpenChange={onOpenChange} task={task} token="token" />
      </MemoryRouter>,
    );

    const status = screen.getByRole("status");
    expect(status).toHaveAttribute("aria-live", "polite");
    expect(status).toHaveAttribute("aria-atomic", "true");
    await user.click(screen.getByRole("button", { name: "开始扫描" }));
    expect(screen.getByRole("status")).toBe(status);
    expect(status).toHaveTextContent("正在连接备份存储…");

    await act(async () => resolveConnect(singleFileResult));

    expect(screen.getByRole("status")).toBe(status);
    expect(status).toHaveTextContent("该备份仅包含单个文件，此视图用于浏览目录，无法浏览该备份。");
    const dialog = screen.getByRole("dialog", { name: "无法预览备份文件 — nightly-rsync" });
    expect(dialog).toHaveAccessibleDescription("该备份仅包含单个文件，此视图用于浏览目录，无法浏览该备份。");
    expect(screen.queryByText(/1\. 连接存储/)).not.toBeInTheDocument();
    expect(screen.queryByText(/首次查看需要先扫描/)).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "关闭" })[1]).toHaveFocus();
    expect(apiClientMock.getRecoveryPointCatalogStatus).not.toHaveBeenCalled();

    expect(screen.getAllByRole("button", { name: "关闭" })).toHaveLength(2);
    expect(screen.queryByRole("button", { name: "开始扫描" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /下载|download/i })).not.toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();

    await user.click(screen.getAllByRole("button", { name: "关闭" })[1]);
    expect(onOpenChange).toHaveBeenCalledWith(false);

    await expect(runAxe(document.body)).resolves.toHaveNoViolations();
  });

  describe("opened by View backup files", () => {
    const renderView = (props: Partial<React.ComponentProps<typeof TaskPreviewConnectDialog>> = {}) => render(
      <StrictMode>
        <MemoryRouter initialEntries={["/app/tasks"]}>
          <LocationDisplay />
          <TaskPreviewConnectDialog open autoStart onOpenChange={vi.fn()} task={task} token="token" {...props} />
        </MemoryRouter>
      </StrictMode>,
    );

    it("links, indexes and opens the files in one action with a single request", async () => {
      apiClientMock.connectBackupRepository.mockResolvedValue(mutationResult());
      apiClientMock.getRecoveryPointCatalogStatus.mockResolvedValue(catalogStatus());
      renderView();
      expect(screen.queryByRole("button", { name: "开始扫描" })).not.toBeInTheDocument();
      await waitFor(() => expect(screen.getByTestId("router-location"))
        .toHaveTextContent(`/app/backups/data?taskId=7&recoveryPointId=${pointId}`));
      expect(apiClientMock.connectBackupRepository).toHaveBeenCalledTimes(1);
      expect(apiClientMock.connectBackupRepository).toHaveBeenCalledWith("token", { taskId: 7 }, expect.any(AbortSignal));
    });

    it("waits for a copy that is already linked instead of linking it again", async () => {
      apiClientMock.getRecoveryPointCatalogStatus.mockResolvedValue(catalogStatus());
      renderView({
        task: { ...task, rsyncPublication: { ...task.rsyncPublication!, previewRecoveryPointId: pointId, previewBrowseState: "indexing" } },
      });
      await waitFor(() => expect(screen.getByTestId("router-location")).toHaveTextContent("/app/backups/data"));
      expect(apiClientMock.connectBackupRepository).not.toHaveBeenCalled();
    });

    it("does not start while the task is running or without a session", async () => {
      const running = renderView({ task: { ...task, hasActiveRun: true } });
      expect(await screen.findByRole("button", { name: "开始扫描" })).toBeDisabled();
      running.unmount();
      renderView({ token: null });
      expect(await screen.findByRole("button", { name: "开始扫描" })).toBeDisabled();
      expect(apiClientMock.connectBackupRepository).not.toHaveBeenCalled();
    });

    it.each([
      [503, { data: { reason: { code: "feature_disabled", params: {} } } }, "备份文件服务当前没有运行，暂时不能查看文件。"],
      [409, null, "此任务的备份存储关联存在冲突，未作更改。请先核对备份文件服务中的问题。"],
    ])("explains HTTP %i, links to the service status and retries on request", async (code, detail, message) => {
      apiClientMock.connectBackupRepository.mockRejectedValueOnce(new ApiError(code, "PRIVATE", detail));
      renderView();
      expect(await screen.findByText(message)).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "查看服务状态" })).toHaveAttribute("href", "/app/backups/overview#backup-assets-ga");
      expect(document.body).not.toHaveTextContent("PRIVATE");

      apiClientMock.connectBackupRepository.mockResolvedValue(mutationResult());
      apiClientMock.getRecoveryPointCatalogStatus.mockResolvedValue(catalogStatus());
      await userEvent.click(screen.getByRole("button", { name: "重试" }));
      await waitFor(() => expect(screen.getByTestId("router-location")).toHaveTextContent("/app/backups/data"));
    });
  });
});
