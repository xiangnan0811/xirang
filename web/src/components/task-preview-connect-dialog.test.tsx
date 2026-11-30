import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { setLanguage } from "@/i18n";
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

    expect(screen.getByText("目录仍在后台扫描，可稍后从任务再次打开。")).toBeInTheDocument();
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
    expect(screen.getByText("已连接存储，正在扫描文件目录…")).toBeInTheDocument();

    await vi.advanceTimersByTimeAsync(119_999);
    expect(screen.getByText("已连接存储，正在扫描文件目录…")).toBeInTheDocument();
    await vi.advanceTimersByTimeAsync(1);

    expect(catalogSignal?.aborted).toBe(true);
    expect(screen.getByText("目录仍在后台扫描，可稍后从任务再次打开。")).toBeInTheDocument();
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
});
