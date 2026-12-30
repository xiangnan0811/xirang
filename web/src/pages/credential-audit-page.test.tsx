import "@testing-library/jest-dom/vitest";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { CredentialAuditPage } from "./credential-audit-page";
import type { CredentialAuditEventRecord } from "@/types/domain";
import i18n from "@/i18n";
import en from "@/i18n/locales/en";
import zh from "@/i18n/locales/zh";

const {
  authState,
  getCredentialAuditEventsMock,
  exportCredentialAuditEventsCSVMock,
  toastSuccessMock,
  toastErrorMock,
  ApiErrorMock,
} = vi.hoisted(() => {
  class HoistedApiError extends Error {
    status: number;

    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  }

  return {
    authState: { token: "test-token", role: "admin" },
    getCredentialAuditEventsMock: vi.fn(),
    exportCredentialAuditEventsCSVMock: vi.fn(),
    toastSuccessMock: vi.fn(),
    toastErrorMock: vi.fn(),
    ApiErrorMock: HoistedApiError,
  };
});

function createMemoryStorage() {
  const store = new Map<string, string>();
  return {
    clear: () => store.clear(),
    getItem: (key: string) => store.get(key) ?? null,
    key: (index: number) => Array.from(store.keys())[index] ?? null,
    removeItem: (key: string) => store.delete(key),
    setItem: (key: string, value: string) => store.set(key, value),
    get length() {
      return store.size;
    },
  } satisfies Storage;
}

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => authState,
}));

vi.mock("@/lib/api/client", () => ({
  ApiError: ApiErrorMock,
  apiClient: {
    getCredentialAuditEvents: getCredentialAuditEventsMock,
    exportCredentialAuditEventsCSV: exportCredentialAuditEventsCSVMock,
  },
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    success: toastSuccessMock,
    error: toastErrorMock,
  },
}));

function createCredentialAuditEvent(id: number, overrides: Partial<CredentialAuditEventRecord> = {}): CredentialAuditEventRecord {
  return {
    id,
    userId: 1,
    username: "admin",
    role: "admin",
    action: "ssh_key.export",
    rawAction: "ssh_key.export",
    purpose: "ssh_key_export",
    credentialKind: "ssh_key",
    credentialSource: "ssh_key_id=9",
    sshKeyId: 9,
    nodeId: 10,
    taskId: undefined,
    taskRunId: undefined,
    policyId: undefined,
    outcome: "success",
    errorMessage: "",
    metadata: { format: "json", path_hash: "abc123", count: 2 },
    clientIP: "127.0.0.1",
    userAgent: "Vitest",
    createdAt: "2026-05-20 08:20:00",
    ...overrides,
  };
}

describe("CredentialAuditPage", () => {
  beforeEach(() => {
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: createMemoryStorage(),
    });
    window.localStorage.clear();
    authState.token = "test-token";
    authState.role = "admin";
    getCredentialAuditEventsMock.mockReset();
    exportCredentialAuditEventsCSVMock.mockReset();
    toastSuccessMock.mockReset();
    toastErrorMock.mockReset();
    exportCredentialAuditEventsCSVMock.mockResolvedValue(new Blob(["id,action\n1,ssh_key.export"]));
    getCredentialAuditEventsMock.mockResolvedValue({
      items: [createCredentialAuditEvent(1)],
      total: 1,
      page: 1,
      pageSize: 30,
    });
  });

  it("names the scrollable table region with the credential audit title and accepts focus", async () => {
    render(<CredentialAuditPage />);

    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalledTimes(1);
    });

    const region = await screen.findByRole("region", { name: i18n.t("credentialAudit.pageTitle") });
    region.focus();
    expect(region).toHaveFocus();
  });

  it("筛选参数变更后会带入查询请求", async () => {
    const user = userEvent.setup();
    render(<CredentialAuditPage />);

    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalledTimes(1);
    });
    expect(screen.queryByRole("button", { name: "查询" })).not.toBeInTheDocument();

    getCredentialAuditEventsMock.mockClear();
    fireEvent.change(screen.getByPlaceholderText("按用户名过滤"), { target: { value: "  admin  " } });
    await user.selectOptions(screen.getByLabelText("按凭据审计动作过滤"), "ssh_key.export");
    await user.selectOptions(screen.getByLabelText("按凭据审计结果过滤"), "success");

    const moreButton = screen.getByRole("button", { name: new RegExp(i18n.t("common.moreFilters")) });
    expect(moreButton).toHaveAttribute("aria-expanded", "false");
    await user.click(moreButton);
    expect(moreButton).toHaveAttribute("aria-expanded", "true");

    await user.selectOptions(screen.getByLabelText("按角色过滤凭据审计事件"), "admin");
    fireEvent.change(screen.getByPlaceholderText("用户 ID"), { target: { value: "1" } });
    fireEvent.change(screen.getByPlaceholderText("按用途过滤"), { target: { value: "ssh_key_export" } });
    await user.selectOptions(screen.getByLabelText("按凭据类型过滤凭据审计事件"), "ssh_key");
    fireEvent.change(screen.getByPlaceholderText("按凭据来源过滤"), { target: { value: "ssh_key_id=9" } });
    fireEvent.change(screen.getByPlaceholderText("节点 ID"), { target: { value: "10" } });
    fireEvent.change(screen.getByPlaceholderText("SSH Key ID"), { target: { value: "9" } });
    fireEvent.change(screen.getByPlaceholderText("任务 ID"), { target: { value: "30" } });
    fireEvent.change(screen.getByPlaceholderText("任务运行 ID"), { target: { value: "40" } });
    fireEvent.change(screen.getByPlaceholderText("策略 ID"), { target: { value: "50" } });

    expect(moreButton).toHaveTextContent("10");

    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalled();
    });
    expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith(
      "test-token",
      expect.objectContaining({
        username: "admin",
        role: "admin",
        userId: 1,
        action: "ssh_key.export",
        purpose: "ssh_key_export",
        credentialKind: "ssh_key",
        credentialSource: "ssh_key_id=9",
        outcome: "success",
        nodeId: 10,
        sshKeyId: 9,
        taskId: 30,
        taskRunId: 40,
        policyId: 50,
        page: 1,
        pageSize: 30,
      }),
    );
  });

  it("omits query action, keeps refresh on current page, and resets to page 1 when filters change", async () => {
    const user = userEvent.setup();
    getCredentialAuditEventsMock.mockImplementation(async (_token: string, options?: { page?: number }) => ({
      items: [createCredentialAuditEvent(options?.page === 2 ? 31 : 1)],
      total: 60,
      page: options?.page ?? 1,
      pageSize: 30,
    }));

    render(<CredentialAuditPage />);
    expect(await screen.findByText("第 1 页 · 共 60 条")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "查询" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "下一页" }));
    expect(await screen.findByText("第 2 页 · 共 60 条")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "刷新" }));
    await waitFor(() => expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ page: 2 })));

    await user.selectOptions(screen.getByLabelText("按凭据审计结果过滤"), "blocked");
    await waitFor(() => expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ outcome: "blocked", page: 1 })));
  });

  it("offers a first-page action from page 2 onward while keeping active filters and refresh semantics", async () => {
    const user = userEvent.setup();
    getCredentialAuditEventsMock.mockImplementation(async (_token: string, options?: { page?: number; outcome?: "success" | "blocked" | "failure" }) => ({
      items: [createCredentialAuditEvent((options?.page ?? 1) * 10, { outcome: options?.outcome ?? "success" })],
      total: 90,
      page: options?.page ?? 1,
      pageSize: 30,
    }));

    render(<CredentialAuditPage />);
    expect(await screen.findByText("第 1 页 · 共 90 条")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "首页" })).not.toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("按凭据审计结果过滤"), "blocked");
    await waitFor(() => expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ outcome: "blocked", page: 1 })));
    expect(await screen.findByText("第 1 页 · 共 90 条")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "首页" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "下一页" }));
    expect(await screen.findByText("第 2 页 · 共 90 条")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "首页" })).toBeEnabled();

    await user.click(screen.getByRole("button", { name: "下一页" }));
    expect(await screen.findByText("第 3 页 · 共 90 条")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "刷新" }));
    await waitFor(() => expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ outcome: "blocked", page: 3 })));

    await user.click(await screen.findByRole("button", { name: "首页" }));
    expect(await screen.findByText("第 1 页 · 共 90 条")).toBeInTheDocument();
    expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ outcome: "blocked", page: 1 }));
    expect(screen.queryByRole("button", { name: "首页" })).not.toBeInTheDocument();
  });

  it("freezes the time window for paging, retry and export until explicit refresh", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      const user = userEvent.setup();
      const first = "2026-12-01T10:00:00.000Z";
      const later = "2026-12-01T10:05:00.000Z";
      vi.setSystemTime(new Date(first));
      getCredentialAuditEventsMock.mockResolvedValueOnce({ items: [createCredentialAuditEvent(1)], total: 60, page: 1, pageSize: 30 })
        .mockRejectedValueOnce(new Error("offline"))
        .mockResolvedValue({ items: [createCredentialAuditEvent(31)], total: 60, page: 2, pageSize: 30 });
      exportCredentialAuditEventsCSVMock.mockRejectedValueOnce(new Error("offline"));
      render(<CredentialAuditPage />);
      await screen.findByText("第 1 页 · 共 60 条");
      vi.setSystemTime(new Date(later));
      await user.click(screen.getByRole("button", { name: "下一页" }));
      await user.click(await screen.findByRole("button", { name: "重试" }));
      await screen.findByText("第 2 页 · 共 60 条");
      expect(getCredentialAuditEventsMock.mock.calls.map(([, filters]) => filters.to)).toEqual([first, first, first]);
      await user.click(screen.getByRole("button", { name: "导出 CSV" }));
      expect(exportCredentialAuditEventsCSVMock).toHaveBeenCalledWith("test-token", expect.objectContaining({ to: first }));
      await user.click(screen.getByRole("button", { name: "刷新" }));
      expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ to: later }));
    } finally {
      vi.useRealTimers();
    }
  });

  it("支持分页操作", async () => {
    const user = userEvent.setup();
    getCredentialAuditEventsMock.mockImplementation(async (_token: string, options?: { page?: number }) => {
      if (options?.page === 2) {
        return {
          items: [createCredentialAuditEvent(31, { rawAction: "terminal.open", action: "terminal.open" })],
          total: 60,
          page: 2,
          pageSize: 30,
        };
      }
      return {
        items: [createCredentialAuditEvent(1)],
        total: 60,
        page: 1,
        pageSize: 30,
      };
    });

    render(<CredentialAuditPage />);
    expect(await screen.findByText("第 1 页 · 共 60 条")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "下一页" }));

    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith(
        "test-token",
        expect.objectContaining({ page: 2, pageSize: 30 }),
      );
    });
    expect(screen.getByText("第 2 页 · 共 60 条")).toBeInTheDocument();
  });

  it("详情只渲染安全 metadata", async () => {
    const user = userEvent.setup();
    getCredentialAuditEventsMock.mockResolvedValue({
      items: [
        createCredentialAuditEvent(1, {
          metadata: { stage: "open", path_hash: "abc123" },
        }),
      ],
      total: 1,
      page: 1,
      pageSize: 30,
    });

    render(<CredentialAuditPage />);
    await screen.findAllByText("ssh_key.export");
    await user.click(screen.getAllByRole("button", { name: "查看详情" })[0]);

    expect(await screen.findByText("凭据审计详情")).toBeInTheDocument();
    expect(screen.getByText("path_hash")).toBeInTheDocument();
    expect(screen.getByText("abc123")).toBeInTheDocument();
    expect(screen.queryByText(/FAKE_PRIVATE_KEY_FOR_TEST_ONLY/)).not.toBeInTheDocument();
    expect(screen.queryByText(/FAKE_REMOTE_OUTPUT_FOR_TEST_ONLY/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /删除|停用|旋转|修复/ })).not.toBeInTheDocument();
  });

  it("导出 CSV 成功时触发成功提示", async () => {
    const user = userEvent.setup();
    const createObjectURLSpy = vi.fn(() => "blob:test");
    const revokeObjectURLSpy = vi.fn();
    const linkClickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);

    Object.defineProperty(URL, "createObjectURL", {
      configurable: true,
      writable: true,
      value: createObjectURLSpy,
    });
    Object.defineProperty(URL, "revokeObjectURL", {
      configurable: true,
      writable: true,
      value: revokeObjectURLSpy,
    });

    render(<CredentialAuditPage />);
    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalledTimes(1);
    });

    await user.click(screen.getByRole("button", { name: "导出 CSV" }));

    await waitFor(() => {
      expect(exportCredentialAuditEventsCSVMock).toHaveBeenCalledWith(
        "test-token",
        expect.objectContaining({ pageSize: 5000, sortBy: "created_at", sortOrder: "desc" }),
      );
    });
    expect(createObjectURLSpy).toHaveBeenCalledTimes(1);
    expect(revokeObjectURLSpy).toHaveBeenCalledWith("blob:test");
    expect(linkClickSpy).toHaveBeenCalledTimes(1);
    expect(toastSuccessMock).toHaveBeenCalledWith("凭据审计 CSV 导出成功。");

    linkClickSpy.mockRestore();
  });

  it("导出 CSV 遇到 403 时提示权限错误", async () => {
    const user = userEvent.setup();
    exportCredentialAuditEventsCSVMock.mockRejectedValue(new ApiErrorMock(403, "forbidden"));

    render(<CredentialAuditPage />);
    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalledTimes(1);
    });

    await user.click(screen.getByRole("button", { name: "导出 CSV" }));

    await waitFor(() => {
      expect(toastErrorMock).toHaveBeenCalledWith("当前账号无权导出凭据审计（仅管理员可读）。");
    });
  });

  it.each(["operator", "viewer"])("非管理员 %s 直接访问页面时不会加载数据并跳转回概览", async (role) => {
    authState.role = role;

    render(
      <MemoryRouter initialEntries={["/app/credential-audit"]}>
        <Routes>
          <Route path="/app/credential-audit" element={<CredentialAuditPage />} />
          <Route path="/app/overview" element={<p>Overview destination</p>} />
        </Routes>
      </MemoryRouter>,
    );

    expect(await screen.findByText("Overview destination")).toBeInTheDocument();
    expect(getCredentialAuditEventsMock).not.toHaveBeenCalled();
    expect(exportCredentialAuditEventsCSVMock).not.toHaveBeenCalled();
    expect(screen.queryByText("凭据使用审计")).not.toBeInTheDocument();
  });

  it("hides stale details on a failed filtered read and retries with the same filters", async () => {
    const user = userEvent.setup();
    getCredentialAuditEventsMock.mockRejectedValueOnce(new Error("sensitive server error"));
    getCredentialAuditEventsMock.mockResolvedValueOnce({ items: [createCredentialAuditEvent(1)], total: 1, page: 1, pageSize: 30 });
    render(<CredentialAuditPage />);
    expect(await screen.findByRole("alert")).toHaveTextContent("无法加载凭据审计事件，请重试。");
    expect(screen.queryByText(/sensitive server error/)).not.toBeInTheDocument();
    expect(screen.queryByText("当前筛选条件下没有凭据审计事件。")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "重试" }));
    await screen.findByRole("table");
    await user.click(screen.getAllByRole("button", { name: "查看详情" })[0]);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    getCredentialAuditEventsMock.mockRejectedValueOnce(new ApiErrorMock(403, "sensitive"));
    fireEvent.change(screen.getByLabelText("按用户名过滤凭据审计事件"), { target: { value: "alice" } });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(await screen.findByRole("alert")).toHaveTextContent("当前账号无权访问凭据审计（仅管理员可读）。");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    getCredentialAuditEventsMock.mockResolvedValueOnce({ items: [], total: 0, page: 1, pageSize: 30 });
    await user.click(screen.getByRole("button", { name: "重试" }));
    expect((await screen.findAllByText("当前筛选条件下没有凭据审计事件。")).length).toBeGreaterThan(0);
    expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith("test-token", expect.objectContaining({ username: "alice", page: 1 }));
  });

  it("ignores superseded credential reads and exports", async () => {
    const user = userEvent.setup();
    let resolveOld!: (value: { items: CredentialAuditEventRecord[]; total: number; page: number; pageSize: number }) => void;
    let resolveExport!: (value: Blob) => void;
    getCredentialAuditEventsMock.mockImplementationOnce(() => new Promise((resolve) => { resolveOld = resolve; }));
    getCredentialAuditEventsMock.mockResolvedValue({ items: [createCredentialAuditEvent(2, { username: "new-user" })], total: 1, page: 1, pageSize: 30 });
    exportCredentialAuditEventsCSVMock.mockImplementationOnce(() => new Promise((resolve) => { resolveExport = resolve; }));
    const originalCreate = URL.createObjectURL;
    const createObjectURL = vi.fn(() => "blob:stale");
    Object.defineProperty(URL, "createObjectURL", { configurable: true, writable: true, value: createObjectURL });
    render(<CredentialAuditPage />);
    fireEvent.change(screen.getByLabelText("按用户名过滤凭据审计事件"), { target: { value: "new" } });
    const table = await screen.findByRole("table");
    expect(within(table).getByText("new-user")).toBeInTheDocument();
    await act(async () => { resolveOld({ items: [createCredentialAuditEvent(1, { username: "old-user" })], total: 1, page: 1, pageSize: 30 }); });
    expect(screen.queryByText("old-user")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "导出 CSV" }));
    fireEvent.change(screen.getByLabelText("按用户名过滤凭据审计事件"), { target: { value: "newer" } });
    await act(async () => { resolveExport(new Blob(["old"])); });
    expect(createObjectURL).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();
    Object.defineProperty(URL, "createObjectURL", { configurable: true, writable: true, value: originalCreate });
  });

  it("keeps a safe export error visible and retries only when requested", async () => {
    const user = userEvent.setup();
    exportCredentialAuditEventsCSVMock.mockRejectedValueOnce(new Error("sensitive export detail"));
    const originalCreate = URL.createObjectURL;
    const originalRevoke = URL.revokeObjectURL;
    Object.defineProperty(URL, "createObjectURL", { configurable: true, writable: true, value: vi.fn(() => "blob:retry") });
    Object.defineProperty(URL, "revokeObjectURL", { configurable: true, writable: true, value: vi.fn() });
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
    try {
      render(<CredentialAuditPage />);
      await screen.findByRole("table");
      await user.click(screen.getByRole("button", { name: "导出 CSV" }));
      expect(await screen.findByRole("alert")).toHaveTextContent("无法导出凭据审计事件，请重试。");
      expect(screen.queryByText(/sensitive export detail/)).not.toBeInTheDocument();
      expect(exportCredentialAuditEventsCSVMock).toHaveBeenCalledTimes(1);
      await user.click(screen.getByRole("button", { name: "重试" }));
      await waitFor(() => expect(toastSuccessMock).toHaveBeenCalledWith("凭据审计 CSV 导出成功。"));
      expect(exportCredentialAuditEventsCSVMock).toHaveBeenCalledTimes(2);
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    } finally {
      click.mockRestore();
      Object.defineProperty(URL, "createObjectURL", { configurable: true, writable: true, value: originalCreate });
      Object.defineProperty(URL, "revokeObjectURL", { configurable: true, writable: true, value: originalRevoke });
    }
  });

  it("does not publish an export after the admin identity changes", async () => {
    const user = userEvent.setup();
    let rejectExport!: (error: Error) => void;
    exportCredentialAuditEventsCSVMock.mockImplementationOnce(() => new Promise((_resolve, reject) => { rejectExport = reject; }));
    const view = render(<CredentialAuditPage />);
    await screen.findByRole("table");
    await user.click(screen.getByRole("button", { name: "导出 CSV" }));
    authState.token = "new-token";
    view.rerender(<CredentialAuditPage />);
    await screen.findByRole("table");
    await act(async () => { rejectExport(new ApiErrorMock(403, "private")); });
    expect(toastErrorMock).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("批量命令重试是独立筛选，未知动作不能当成创建或重试", async () => {
    const user = userEvent.setup();
    render(<CredentialAuditPage />);

    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalledTimes(1);
    });

    const filter = screen.getByLabelText("按凭据审计动作过滤") as HTMLSelectElement;
    const options = Array.from(filter.options);
    const retry = options.find((option) => option.value === "batch_command.retry");
    const create = options.find((option) => option.value === "batch_command.create");
    const batchTrigger = options.find((option) => option.value === "task.batch_trigger");

    expect(retry).toBeDefined();
    expect(create).toBeDefined();
    expect(batchTrigger).toBeDefined();
    expect(retry?.label).toBe("批量命令重试 · batch_command.retry");
    expect(en.credentialAudit.actions.batchCommandRetry).toBe("Batch command retry");
    expect(retry?.label).not.toBe(create?.label);
    expect(retry?.value).not.toBe(create?.value);
    expect(batchTrigger?.label).toBe("批量触发任务 · task.batch_trigger");
    expect(batchTrigger?.label).not.toBe(retry?.label);
    expect(options.some((option) => option.value === "batch_command")).toBe(false);
    expect(options.some((option) => option.value === "batch_command.retry.extra")).toBe(false);

    getCredentialAuditEventsMock.mockClear();
    await user.selectOptions(filter, "batch_command.retry");

    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalled();
    });
    expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith(
      "test-token",
      expect.objectContaining({ action: "batch_command.retry" }),
    );
    const queried = getCredentialAuditEventsMock.mock.lastCall?.[1] as { action?: string };
    expect(queried.action).not.toBe("batch_command.create");
  });

  it("names every known action in the filter and records, and shows an unknown one as recorded", async () => {
    getCredentialAuditEventsMock.mockResolvedValue({
      items: [
        createCredentialAuditEvent(1, { action: "terminal.open", rawAction: "terminal.open" }),
        createCredentialAuditEvent(2, { action: "other", rawAction: "constructor" }),
      ],
      total: 2, page: 1, pageSize: 30,
    });
    render(<CredentialAuditPage />);

    const table = await screen.findByRole("table");
    expect(within(table).getByText("打开终端").closest("td")).toHaveTextContent("打开终端terminal.open");
    expect(within(table).getByText("constructor").closest("td")).toHaveTextContent(/^constructor$/);

    const labels = Object.values(zh.credentialAudit.actions);
    const options = Array.from((screen.getByLabelText("按凭据审计动作过滤") as HTMLSelectElement).options).slice(1);
    expect(options).toHaveLength(27);
    expect(new Set(options.map((option) => option.label.split(" · ")[0]))).toEqual(new Set(labels));
    for (const option of options) expect(option.label.endsWith(` · ${option.value}`)).toBe(true);
  });

  it("系统数据库备份下载动作以精确值筛选并显示本地化名称", async () => {
    const user = userEvent.setup();
    render(<CredentialAuditPage />);

    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalledTimes(1);
    });

    const filter = screen.getByLabelText("按凭据审计动作过滤") as HTMLSelectElement;
    const download = Array.from(filter.options).find((option) => option.value === "system.backup_download");
    expect(download?.label).toBe("系统数据库备份下载 · system.backup_download");
    expect(en.credentialAudit.actions.systemBackupDownload).toBe("System database backup download");

    getCredentialAuditEventsMock.mockClear();
    await user.selectOptions(filter, "system.backup_download");

    await waitFor(() => {
      expect(getCredentialAuditEventsMock).toHaveBeenCalled();
    });
    expect(getCredentialAuditEventsMock).toHaveBeenLastCalledWith(
      "test-token",
      expect.objectContaining({ action: "system.backup_download" }),
    );
  });

  it.each(["escape", "close"] as const)("详情弹窗在 %s 关闭后将焦点归还给查看详情按钮", async (dismiss) => {
    const user = userEvent.setup();
    render(<CredentialAuditPage />);

    const [viewButton] = await screen.findAllByRole("button", { name: "查看详情" });
    viewButton.focus();
    await user.keyboard("{Enter}");
    const dialog = await screen.findByRole("dialog");

    if (dismiss === "escape") {
      await user.keyboard("{Escape}");
    } else {
      await user.click(within(dialog).getByText("关闭", { selector: "button" }));
    }

    await waitFor(() => expect(viewButton).toHaveFocus());
  });

  it("详情弹窗打开期间行按钮被移除时回焦到同区块可用控件", async () => {
    const user = userEvent.setup();
    getCredentialAuditEventsMock
      .mockResolvedValueOnce({ items: [createCredentialAuditEvent(1)], total: 1, page: 1, pageSize: 30 })
      .mockRejectedValueOnce(new ApiErrorMock(403, "forbidden"));

    render(<CredentialAuditPage />);
    const [viewButton] = await screen.findAllByRole("button", { name: "查看详情" });
    viewButton.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("dialog")).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("按用户名过滤凭据审计事件"), { target: { value: "alice" } });
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(viewButton).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "查看详情" })).not.toBeInTheDocument();

    await waitFor(() => expect(screen.getByRole("button", { name: "重试" })).toHaveFocus());
  });
});
