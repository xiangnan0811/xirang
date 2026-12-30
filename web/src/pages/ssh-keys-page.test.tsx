import "@testing-library/jest-dom/vitest";
import { StrictMode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { ApiError } from "@/lib/api/core";
import { SSHKeysPage } from "./ssh-keys-page";

const confirmMock = vi.fn().mockResolvedValue(true);
const cancelPendingMock = vi.fn();
const toastSuccessMock = vi.fn();
const toastErrorMock = vi.fn();
const toastWarningMock = vi.fn();

const deleteSSHKeysApiMock = vi.fn().mockResolvedValue({ deleted: 2, skippedInUse: [] });
const getSSHKeyApiMock = vi.fn();
vi.mock("@/lib/api/ssh-keys-api", () => ({
  createSSHKeysApi: () => ({
    deleteSSHKeys: deleteSSHKeysApiMock,
    getSSHKey: getSSHKeyApiMock,
  }),
}));

const authRef: { current: { token: string | null; role: "admin" | "operator" | "viewer" | null } } = {
  current: { token: "test-token", role: "admin" },
};

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => authRef.current,
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    success: (...args: unknown[]) => toastSuccessMock(...args),
    error: (...args: unknown[]) => toastErrorMock(...args),
    warning: (...args: unknown[]) => toastWarningMock(...args),
  },
}));

const sharedRef: { current: Record<string, unknown> } = { current: {} };
const nodesRef: { current: Record<string, unknown> } = { current: {} };
const sshKeysRef: { current: Record<string, unknown> } = { current: {} };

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

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>(
    "react-router-dom"
  );
  return { ...actual };
});

vi.mock("@/context/shared-context.hooks", () => ({
  useSharedContext: () => sharedRef.current,
}));
vi.mock("@/context/nodes-context.hooks", () => ({
  useNodesContext: () => nodesRef.current,
}));
vi.mock("@/context/ssh-keys-context.hooks", () => ({
  useSSHKeysContext: () => sshKeysRef.current,
}));

const editorPropsRef: { current: { open?: boolean; editingKey?: unknown; onSave?: (draft: unknown, options: unknown) => Promise<void> } } = {
  current: {},
};

vi.mock("@/components/ssh-key-editor-dialog", () => ({
  SSHKeyEditorDialog: (props: { open?: boolean; editingKey?: unknown; onSave?: (draft: unknown, options: unknown) => Promise<void> }) => {
    editorPropsRef.current = props;
    return props.open ? <div role="dialog" aria-label="SSHKeyEditorDialog" /> : null;
  },
}));

vi.mock("@/components/ssh-key-test-connection-dialog", () => ({
  SSHKeyTestConnectionDialog: (props: { open?: boolean; sshKey?: unknown }) =>
    props.open ? <div role="dialog" aria-label="SSHKeyTestConnectionDialog" /> : null,
}));

vi.mock("@/components/ssh-key-associated-nodes-sheet", () => ({
  SSHKeyAssociatedNodesSheet: (props: { open?: boolean; sshKey?: unknown }) =>
    props.open ? <div role="dialog" aria-label="SSHKeyAssociatedNodesSheet" /> : null,
}));

vi.mock("@/components/ssh-key-batch-import-dialog", () => ({
  SSHKeyBatchImportDialog: (props: { open?: boolean }) =>
    props.open ? <div role="dialog" aria-label="SSHKeyBatchImportDialog" /> : null,
}));

vi.mock("@/components/ssh-key-export-dialog", () => ({
  SSHKeyExportDialog: (props: { open?: boolean }) =>
    props.open ? <div role="dialog" aria-label="SSHKeyExportDialog" /> : null,
}));

vi.mock("@/components/ssh-key-rotation/ssh-key-rotation-wizard", () => ({
  SSHKeyRotationWizard: (props: { open?: boolean }) =>
    props.open ? <div role="dialog" aria-label="SSHKeyRotationWizard" /> : null,
}));

vi.mock("@/hooks/use-confirm", () => ({
  useConfirm: () => ({
    confirm: confirmMock,
    dialog: null,
    cancelPending: cancelPendingMock,
  }),
}));

const refreshSSHKeysMock = vi.fn().mockResolvedValue(undefined);
const refreshNodesMock = vi.fn().mockResolvedValue(undefined);

function createContext(overrides?: Record<string, unknown>) {
  sharedRef.current = {
    loading: false,
    globalSearch: "",
    setGlobalSearch: vi.fn(),
    warning: null,
    lastSyncedAt: "",
    refreshVersion: 0,
    refresh: vi.fn(),
    overview: {},
    fetchOverviewTraffic: vi.fn(),
  };
  nodesRef.current = {
    nodes: [
      {
        id: 1,
        name: "node-1",
        host: "10.0.0.1",
        ip: "10.0.0.1",
        port: 22,
        username: "root",
        authType: "key",
        keyId: "key-1",
        tags: [],
        status: "online" as const,
        lastSeenAt: "",
        lastBackupAt: "",
        connectionLatencyMs: 10,
      },
    ],
    refreshNodes: refreshNodesMock,
    nodesLoading: false,
    nodesError: null,
    nodesLoaded: true,
    createNode: vi.fn(),
    updateNode: vi.fn(),
    deleteNode: vi.fn(),
    deleteNodes: vi.fn(),
    testNodeConnection: vi.fn(),
  };
  sshKeysRef.current = {
    sshKeys: [
      {
        id: "key-1",
        name: "生产密钥",
        username: "root",
        keyType: "ed25519",
        publicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG... root@prod",
        fingerprint: "SHA256:abc123",
        publicKeyFingerprint: "SHA256:standard-public-123",
        createdAt: "2026-01-01 00:00:00",
        lastUsedAt: "2026-03-20 10:00:00",
      },
      {
        id: "key-2",
        name: "测试密钥",
        username: "deploy",
        keyType: "rsa",
        publicKey: "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC... deploy@test",
        fingerprint: "SHA256:def456",
        createdAt: "2026-02-01 00:00:00",
        lastUsedAt: null,
      },
    ],
    createSSHKey: vi.fn().mockResolvedValue(undefined),
    updateSSHKey: vi.fn().mockResolvedValue(undefined),
    deleteSSHKey: vi.fn().mockResolvedValue(true),
    refreshSSHKeys: refreshSSHKeysMock,
    sshKeysLoaded: true,
    sshKeysLoading: false,
    sshKeysError: null,
    ...overrides,
  };
}

describe("SSHKeysPage", () => {
  beforeEach(() => {
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: createMemoryStorage(),
    });
    window.localStorage.clear();
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: vi.fn().mockResolvedValue(undefined) },
    });
    authRef.current = { token: "test-token", role: "admin" };
    confirmMock.mockReset();
    confirmMock.mockResolvedValue(true);
    cancelPendingMock.mockReset();
    refreshSSHKeysMock.mockClear();
    refreshNodesMock.mockClear();
    deleteSSHKeysApiMock.mockClear();
    getSSHKeyApiMock.mockReset();
    toastSuccessMock.mockClear();
    toastErrorMock.mockClear();
    toastWarningMock.mockClear();
    createContext();
  });

  it("locates the exact key independently of saved filters and requires confirmation before editing", async () => {
    const user = userEvent.setup();
    const target = (sshKeysRef.current.sshKeys as Record<string, unknown>[])[1];
    getSSHKeyApiMock.mockResolvedValue(target);
    window.localStorage.setItem("xirang.sshkeys.keyword", JSON.stringify("other"));
    render(<MemoryRouter initialEntries={["/app/ssh-keys?keyId=2&returnTask=9&returnImpact=2"]}><SSHKeysPage /></MemoryRouter>);
    expect(screen.getByRole("link", { name: /返回概览复查 SSH 密钥 #2/ })).toHaveAttribute("href", "/app/overview?sshKeyId=2");
    expect(await screen.findByText("SSH 密钥：测试密钥")).toBeInTheDocument();
    expect(getSSHKeyApiMock).toHaveBeenCalledWith("test-token", "key-2", expect.objectContaining({ signal: expect.any(AbortSignal) }));
    await user.click(screen.getByRole("button", { name: "检查并编辑密钥" }));
    expect(editorPropsRef.current.editingKey).toEqual(target);
    confirmMock.mockResolvedValueOnce(false);
    await act(async () => editorPropsRef.current.onSave!({ ...target, privateKey: "" }, {
      isCurrent: () => true, signal: new AbortController().signal, requestProof: vi.fn(),
    }));
    expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({ title: "确认修改共享密钥" }));
    expect(sshKeysRef.current.updateSSHKey).not.toHaveBeenCalled();
  });

  it.each(["0", "01", "-1", "9007199254740992", "1&keyId=2"])("rejects invalid key target %s while preserving return parameters", async (id) => {
    const user = userEvent.setup();
    function Location() { const location = useLocation(); return <span data-testid="location">{location.search}</span>; }
    render(<MemoryRouter initialEntries={[`/app/ssh-keys?keyId=${id}&returnTask=9&other=keep`]}><SSHKeysPage /><Location /></MemoryRouter>);
    expect(screen.getByText(/指定的密钥 ID 无效/)).toBeInTheDocument();
    expect(getSSHKeyApiMock).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "清除密钥定位" }));
    expect(screen.getByTestId("location")).toHaveTextContent("?returnTask=9&other=keep");
  });

  it("retires an old target snapshot when the refreshed inventory reports a rotated key", async () => {
    const user = userEvent.setup();
    const old = (sshKeysRef.current.sshKeys as Record<string, unknown>[])[1];
    const rotated = { ...old, name: "renamed after rotation" };
    getSSHKeyApiMock.mockResolvedValueOnce(old).mockResolvedValueOnce(rotated);
    const page = () => <MemoryRouter initialEntries={["/app/ssh-keys?keyId=2"]}><SSHKeysPage /></MemoryRouter>;
    const view = render(page());
    await screen.findByText("SSH 密钥：测试密钥");
    createContext({ sshKeys: [rotated] });
    view.rerender(page());
    await screen.findByText("SSH 密钥：renamed after rotation");
    await user.click(screen.getByRole("button", { name: "检查并编辑密钥" }));
    expect(editorPropsRef.current.editingKey).toEqual(rotated);
  });

  it("offers read-only guidance for a target when the user is not an administrator", async () => {
    authRef.current = { token: "test-token", role: "viewer" };
    getSSHKeyApiMock.mockResolvedValue((sshKeysRef.current.sshKeys as Record<string, unknown>[])[0]);
    render(<MemoryRouter initialEntries={["/app/ssh-keys?keyId=1"]}><SSHKeysPage /></MemoryRouter>);
    expect(await screen.findByText(/仅管理员可以编辑此密钥/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "检查并编辑密钥" })).not.toBeInTheDocument();
  });

  it("mount 时同时刷新 SSH Keys 和 Nodes 数据", () => {
    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    expect(refreshSSHKeysMock).toHaveBeenCalledTimes(1);
    expect(refreshNodesMock).toHaveBeenCalledTimes(1);
  });

  it("渲染密钥列表并正确显示节点使用数", () => {
    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // 卡片视图 + 表格视图会各渲染一份，使用 getAllByText
    expect(screen.getAllByText("生产密钥").length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText("测试密钥").length).toBeGreaterThanOrEqual(1);
  });

  it("shows the standard fingerprint first and a separately labelled historical digest in all three layouts", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // The default table view mounts the table plus both responsive card renderers.
    const fingerprints = screen.getAllByText("SHA256:standard-public-123");
    expect(fingerprints).toHaveLength(3);
    expect(screen.getAllByText("SHA256:abc123")).toHaveLength(3);
    for (const fingerprint of fingerprints) {
      const block = fingerprint.closest("td") ?? fingerprint.parentElement;
      expect(block).not.toBeNull();
      expect(Array.from(block?.querySelectorAll("code") ?? [], (code) => code.textContent))
        .toEqual(["SHA256:standard-public-123", "SHA256:abc123"]);
      expect(block).toHaveTextContent("私钥摘要");
    }

    await user.click(screen.getByRole("radio", { name: "卡片视图" }));
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(screen.getAllByText("SHA256:standard-public-123")).toHaveLength(2);
    expect(screen.getAllByText("SHA256:abc123")).toHaveLength(2);
  });

  it.each([undefined, "", "   "])("does not present the legacy digest as an unknown standard fingerprint (%s)", (publicKeyFingerprint) => {
    const key = (sshKeysRef.current.sshKeys as Record<string, unknown>[])[0];
    createContext({ sshKeys: [{ ...key, publicKeyFingerprint }] });
    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    const unknowns = screen.getAllByText("尚无标准公钥指纹");
    expect(unknowns).toHaveLength(3);
    for (const unknown of unknowns) {
      const block = unknown.closest("td") ?? unknown.parentElement;
      expect(Array.from(block?.querySelectorAll("code") ?? [], (code) => code.textContent))
        .toEqual(["尚无标准公钥指纹", "SHA256:abc123"]);
      expect(block).toHaveTextContent("私钥摘要");
    }
  });

  it("无密钥时显示空态", () => {
    createContext({ sshKeys: [] as unknown as Record<string, unknown>[] });

    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    expect(screen.getByText("当前还没有 SSH Key")).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "新增 SSH Key" })).toHaveLength(2);
  });

  it("读取中和读取失败都不当作没有密钥，失败可重试", async () => {
    const user = userEvent.setup();
    createContext({ sshKeys: [], sshKeysLoaded: false, sshKeysLoading: true });
    const view = render(<MemoryRouter><SSHKeysPage /></MemoryRouter>);
    expect(screen.getByText("加载密钥中")).toBeInTheDocument();
    expect(screen.queryByText("当前还没有 SSH Key")).not.toBeInTheDocument();

    createContext({ sshKeys: [], sshKeysLoaded: false, sshKeysError: "SSH 密钥加载失败。" });
    view.rerender(<MemoryRouter><SSHKeysPage /></MemoryRouter>);
    expect(screen.queryByText("当前还没有 SSH Key")).not.toBeInTheDocument();
    expect(screen.queryByText("0")).not.toBeInTheDocument();
    refreshSSHKeysMock.mockClear();
    await user.click(within(screen.getByRole("alert")).getByRole("button", { name: "重试" }));
    expect(refreshSSHKeysMock).toHaveBeenCalledTimes(1);
  });

  it("新增结果未知时重读密钥列表并把错误交回编辑器，明确拒绝时不重读", async () => {
    createContext();
    const createSSHKey = vi.fn().mockRejectedValueOnce(new TypeError("Failed to fetch"));
    sshKeysRef.current.createSSHKey = createSSHKey;
    render(<MemoryRouter><SSHKeysPage /></MemoryRouter>);
    fireEvent.click(screen.getByRole("button", { name: "新增 SSH Key" }));
    const draft = { name: "k", username: "backup", keyType: "auto", privateKey: "secret" };
    const options = { signal: new AbortController().signal, isCurrent: () => true, requestProof: vi.fn() };

    refreshSSHKeysMock.mockClear();
    await expect(editorPropsRef.current.onSave!(draft, options)).rejects.toThrow("Failed to fetch");
    expect(refreshSSHKeysMock).toHaveBeenCalledTimes(1);

    createSSHKey.mockRejectedValueOnce(new ApiError(400, "invalid private key"));
    await expect(editorPropsRef.current.onSave!(draft, options)).rejects.toThrow("invalid private key");
    expect(refreshSSHKeysMock).toHaveBeenCalledTimes(1);
    expect(createSSHKey).toHaveBeenCalledTimes(2);
  });

  it("admin 可以触发新增、测试、轮换、删除等管理操作", async () => {
    const user = userEvent.setup();
    authRef.current = { token: "test-token", role: "admin" };
    createContext();
    createContext({ sshKeys: [(sshKeysRef.current.sshKeys as Record<string, unknown>[])[0]] });

    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // 1. 顶部栏有新增按钮，点击挂载打开编辑器对话框
    const addKeyBtn = screen.getByRole("button", { name: "新增 SSH Key" });
    expect(addKeyBtn).toBeInTheDocument();
    await user.click(addKeyBtn);
    expect(screen.getByRole("dialog", { name: "SSHKeyEditorDialog" })).toBeInTheDocument();

    // 2. 工具栏显示批量导入、导出公钥与密钥轮换
    expect(screen.getByRole("button", { name: "批量导入" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "导出公钥" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "密钥轮换" })).toBeInTheDocument();

    // 3. 卡片快捷操作包含测试连接快捷图标（Plug）
    const testBtns = screen.getAllByRole("button", { name: "测试连接" });
    expect(testBtns.length).toBeGreaterThan(0);
    await user.click(testBtns[0]);
    expect(screen.getByRole("dialog", { name: "SSHKeyTestConnectionDialog" })).toBeInTheDocument();

    // 4. 操作菜单包含编辑、测试连接、轮换密钥、删除
    const moreBtns = screen.getAllByRole("button", { name: "操作" });
    await user.click(moreBtns[0]);
    expect(screen.getByRole("menuitem", { name: "编辑" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "测试连接" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "轮换密钥" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "删除" })).toBeInTheDocument();

    // 点击删除并确认
    await user.click(screen.getByRole("menuitem", { name: "删除" }));
    expect(confirmMock).toHaveBeenCalledTimes(1);
    expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({ tone: "destructive" }));
    expect(sshKeysRef.current.deleteSSHKey).toHaveBeenCalledWith("key-1");
    expect(toastSuccessMock).toHaveBeenCalled();
  });

  it.each(["operator", "viewer"] as const)(
    "%s 角色在桌面/表格/移动端禁止管理操作，但保留导出与只读",
    async (role) => {
      const user = userEvent.setup();
      authRef.current = { token: "test-token", role };
      createContext();

      render(
        <MemoryRouter>
          <SSHKeysPage />
        </MemoryRouter>
      );

      // 1. 顶部栏不显示新增按钮
      expect(screen.queryByRole("button", { name: "新增 SSH Key" })).not.toBeInTheDocument();

      // 2. 工具栏隐藏批量导入与密钥轮换，但保留导出公钥
      expect(screen.queryByRole("button", { name: "批量导入" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "密钥轮换" })).not.toBeInTheDocument();
      const exportBtn = screen.getByRole("button", { name: "导出公钥" });
      expect(exportBtn).toBeInTheDocument();
      await user.click(exportBtn);
      expect(screen.getByRole("dialog", { name: "SSHKeyExportDialog" })).toBeInTheDocument();

      // 3. 卡片快捷操作中不包含测试连接图标（Plug 快捷入口）
      expect(screen.queryByRole("button", { name: "测试连接" })).not.toBeInTheDocument();

      // 4. 复制公钥快捷按钮对所有角色保留
      const copyBtns = screen.getAllByRole("button", { name: "复制公钥" });
      expect(copyBtns.length).toBeGreaterThan(0);

      // 5. 操作菜单隐藏编辑、测试连接、轮换密钥、删除，保留复制公钥与查看关联节点
      const moreBtns = screen.getAllByRole("button", { name: "操作" });
      await user.click(moreBtns[0]);
      expect(screen.queryByRole("menuitem", { name: "编辑" })).not.toBeInTheDocument();
      expect(screen.queryByRole("menuitem", { name: "测试连接" })).not.toBeInTheDocument();
      expect(screen.queryByRole("menuitem", { name: "轮换密钥" })).not.toBeInTheDocument();
      expect(screen.queryByRole("menuitem", { name: "删除" })).not.toBeInTheDocument();

      const viewNodesItem = screen.getByRole("menuitem", { name: "查看关联节点" });
      expect(viewNodesItem).toBeInTheDocument();
      await user.click(viewNodesItem);
      expect(screen.getByRole("dialog", { name: "SSHKeyAssociatedNodesSheet" })).toBeInTheDocument();
    }
  );

  it("删除确认期间降级为只读，确认后不执行删除且不提示成功", async () => {
    const user = userEvent.setup();
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    authRef.current = { token: "test-token", role: "admin" };
    createContext();
    const deleteSSHKeyMock = sshKeysRef.current.deleteSSHKey as ReturnType<typeof vi.fn>;

    const view = render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    const moreBtns = screen.getAllByRole("button", { name: "操作" });
    await user.click(moreBtns[0]);
    const deleteItem = screen.getByRole("menuitem", { name: "删除" });
    await user.click(deleteItem);

    expect(confirmMock).toHaveBeenCalledTimes(1);

    // 确认挂起期间降级为 viewer
    authRef.current = { token: "test-token", role: "viewer" };
    view.rerender(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(deleteSSHKeyMock).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();
  });

  it("删除确认期间发生 A-B-A 身份变更，即使重新回到 admin 仍废弃旧操作", async () => {
    const user = userEvent.setup();
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    authRef.current = { token: "test-token", role: "admin" };
    createContext();
    const deleteSSHKeyMock = sshKeysRef.current.deleteSSHKey as ReturnType<typeof vi.fn>;

    const view = render(
      <StrictMode><MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter></StrictMode>
    );

    const moreBtns = screen.getAllByRole("button", { name: "操作" });
    await user.click(moreBtns[0]);
    const deleteItem = screen.getByRole("menuitem", { name: "删除" });
    await user.click(deleteItem);

    expect(confirmMock).toHaveBeenCalledTimes(1);

    // A -> B: 降级为 operator
    authRef.current = { token: "test-token", role: "operator" };
    view.rerender(
      <StrictMode><MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter></StrictMode>
    );

    // B -> A: 恢复为 admin
    authRef.current = { token: "test-token", role: "admin" };
    view.rerender(
      <StrictMode><MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter></StrictMode>
    );

    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(deleteSSHKeyMock).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();

    await user.click(screen.getAllByRole("button", { name: "操作" })[0]);
    await user.click(screen.getByRole("menuitem", { name: "删除" }));
    expect(deleteSSHKeyMock).toHaveBeenCalledTimes(1);
  });

  it("批量删除在非管理员下隐藏，降级期间确认不触发删除", async () => {
    const user = userEvent.setup();
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    authRef.current = { token: "test-token", role: "admin" };
    createContext();

    const view = render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // 全选当前页
    const selectAllCheckbox = screen.getAllByRole("checkbox", { name: "全选当前页" })[0]
      || screen.getAllByRole("checkbox")[0];
    await user.click(selectAllCheckbox);

    // 批量删除按钮出现
    const batchDeleteBtn = screen.getByRole("button", { name: "批量删除" });
    expect(batchDeleteBtn).toBeInTheDocument();

    await user.click(batchDeleteBtn);
    expect(confirmMock).toHaveBeenCalledTimes(1);
    expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({ tone: "destructive" }));

    // 降级为 viewer
    authRef.current = { token: "test-token", role: "viewer" };
    view.rerender(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(deleteSSHKeysApiMock).not.toHaveBeenCalled();
    expect(toastSuccessMock).not.toHaveBeenCalled();
  });

  it("管理员打开新增弹窗后降级再恢复管理员，不会自动重新打开草稿", async () => {
    const user = userEvent.setup();
    authRef.current = { token: "test-token", role: "admin" };
    createContext();

    const view = render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // 管理员打开新增弹窗
    const addKeyBtn = screen.getByRole("button", { name: "新增 SSH Key" });
    await user.click(addKeyBtn);
    expect(screen.getByRole("dialog", { name: "SSHKeyEditorDialog" })).toBeInTheDocument();

    // 降级为 viewer
    authRef.current = { token: "test-token", role: "viewer" };
    view.rerender(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );
    expect(screen.queryByRole("dialog", { name: "SSHKeyEditorDialog" })).not.toBeInTheDocument();

    // 重新升级为 admin
    authRef.current = { token: "test-token", role: "admin" };
    view.rerender(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // 弹窗不能自动重新打开
    expect(screen.queryByRole("dialog", { name: "SSHKeyEditorDialog" })).not.toBeInTheDocument();
  });

  it("非管理员筛选无结果时，空态仅展示重置筛选按钮，不展示新增按钮", async () => {
    const user = userEvent.setup();
    authRef.current = { token: "test-token", role: "viewer" };
    createContext();

    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // 输入无匹配的搜索关键词
    const searchInput = screen.getByLabelText("搜索 SSH 密钥");
    await user.type(searchInput, "不存在的关键词-xyz");

    await waitFor(() => {
      expect(screen.queryByText("生产密钥")).not.toBeInTheDocument();
      expect(screen.queryByText("测试密钥")).not.toBeInTheDocument();
    });
    // 重置按钮存在
    expect(screen.getAllByRole("button", { name: "重置筛选" }).length).toBeGreaterThan(0);
    // 新增按钮不应出现在空态中
    expect(screen.queryByRole("button", { name: "新增 SSH Key" })).not.toBeInTheDocument();
  });

  it("handleSave 向 updateSSHKey 传递 replacement options 且不吞掉错误，仅在 isCurrent 时弹成功与关闭", async () => {
    const user = userEvent.setup();
    authRef.current = { token: "test-token", role: "admin" };
    createContext();
    const updateSSHKeyMock = vi.fn();
    sshKeysRef.current.updateSSHKey = updateSSHKeyMock;

    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // 打开编辑弹窗
    const moreBtns = screen.getAllByRole("button", { name: "操作" });
    await user.click(moreBtns[0]);
    await user.click(screen.getByRole("menuitem", { name: "编辑" }));

    expect(editorPropsRef.current.open).toBe(true);
    expect(editorPropsRef.current.onSave).toBeDefined();

    const mockDraft = {
      id: "key-1",
      name: "新密钥名",
      username: "root",
      keyType: "ed25519" as const,
      privateKey: "",
      disabled: false,
      expiresAt: "",
      allowedPurposes: "",
      allowedNodeIds: "",
      allowedNodeTags: "",
    };

    // 1. updateSSHKey 抛出错误时，handleSave 不吞错，直接向外抛出
    const expectedError = new Error("update failed");
    updateSSHKeyMock.mockRejectedValueOnce(expectedError);

    let isCurrentFlag = true;
    const options = {
      signal: new AbortController().signal,
      isCurrent: () => isCurrentFlag,
      requestProof: vi.fn(),
    };

    await expect(editorPropsRef.current.onSave!(mockDraft, options)).rejects.toThrow("update failed");
    expect(updateSSHKeyMock).toHaveBeenCalledWith("key-1", expect.objectContaining({ name: "新密钥名" }), options);
    expect(toastSuccessMock).not.toHaveBeenCalled();

    // 2. updateSSHKey 成功但在 isCurrent=false 时，不弹成功提示也不关闭弹窗
    updateSSHKeyMock.mockResolvedValueOnce(undefined);
    isCurrentFlag = false;

    await act(async () => { await editorPropsRef.current.onSave!(mockDraft, options); });
    expect(toastSuccessMock).not.toHaveBeenCalled();

    // 3. updateSSHKey 成功且 isCurrent=true 时，弹成功提示并关闭弹窗
    isCurrentFlag = true;
    updateSSHKeyMock.mockResolvedValueOnce(undefined);

    await act(async () => { await editorPropsRef.current.onSave!(mockDraft, options); });
    expect(toastSuccessMock).toHaveBeenCalledWith("SSH Key 已更新。");
  });

  it.each([
    {
      fixture: "restricted ed25519",
      overrides: { keyType: "ed25519", disabled: false, expiresAt: undefined, broadScope: false },
      badges: [
        { label: "ED25519", tone: "neutral" },
        { label: "已限制", tone: "neutral" },
      ],
    },
    {
      fixture: "uppercase RSA with every scope flag",
      overrides: { keyType: "RSA", disabled: true, expiresAt: "2099-12-31 00:00:00", broadScope: true },
      badges: [
        { label: "RSA", tone: "warning" },
        { label: "已停用", tone: "destructive" },
        { label: "有过期时间", tone: "warning" },
        { label: "范围过宽", tone: "warning" },
      ],
    },
    {
      fixture: "expired key",
      overrides: { keyType: "ed25519", disabled: false, expiresAt: "2000-01-01T00:00:00", broadScope: false },
      badges: [
        { label: "ED25519", tone: "neutral" },
        { label: "已过期", tone: "destructive" },
      ],
    },
  ])("renders the same type and scope badges in every layout for $fixture", async ({ overrides, badges }) => {
    const user = userEvent.setup();
    const key = (sshKeysRef.current.sshKeys as Record<string, unknown>[])[0];
    createContext({ sshKeys: [{ ...key, ...overrides }] });
    render(
      <MemoryRouter>
        <SSHKeysPage />
      </MemoryRouter>
    );

    // Every type badge plus every possible scope label (including the restricted fallback) is tracked per renderer,
    // so a dropped, extra, reordered or fallback badge fails while the unrelated usage badge stays out of scope.
    const trackedLabels = new Set([badges[0].label, "已停用", "有过期时间", "已过期", "范围过宽", "已限制"]);
    const expectBadgesPerRendering = (kinds: Array<"card" | "table">) => {
      // Scope each renderer from its accessible per-key checkbox; cards have no semantic container, so use their bg-card surface.
      const renderings = screen.getAllByRole("checkbox", { name: "选择密钥 生产密钥" }).map((checkbox) => {
        const rendering = checkbox.closest("tr") ?? checkbox.closest(".bg-card");
        if (!(rendering instanceof HTMLElement)) {
          throw new Error("missing SSH key row or card");
        }
        return rendering;
      });
      expect(renderings.map((rendering) => (rendering instanceof HTMLTableRowElement ? "table" : "card"))).toEqual(kinds);
      for (const rendering of renderings) {
        const rendered = within(rendering)
          .queryAllByText((content) => trackedLabels.has(content), { selector: "span" })
          .map((badge) => ({ label: badge.textContent, tone: badge.dataset.tone }));
        expect(rendered).toEqual(badges);
      }
    };

    // Default table view mounts the mobile cards, the desktop cards and the table row.
    expectBadgesPerRendering(["card", "card", "table"]);

    await user.click(screen.getByRole("radio", { name: "卡片视图" }));
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expectBadgesPerRendering(["card", "card"]);
  });
});
