import "@testing-library/jest-dom/vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { TaskEditorDialog } from "@/components/task-create-dialog";
import { TaskComposedSetupDialog } from "@/components/task-composed-setup-dialog";
import { ComposedSourceCheck } from "@/components/task-composed-source-status";
import { ApiError } from "@/lib/api/core";
import { runAxe } from "@/test/a11y-helpers";
import type { AppCredential, BackupSourcesConfig, NodeRecord, TaskRecord } from "@/types/domain";

const mocks = vi.hoisted(() => ({
  getCredentials: vi.fn(),
  preflight: vi.fn(),
  activate: vi.fn(),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: { getCredentials: mocks.getCredentials },
}));

vi.mock("@/lib/api/composed-task-api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/api/composed-task-api")>();
  return {
    ...actual,
    createComposedTaskApi: () => ({ preflight: mocks.preflight, activate: mocks.activate }),
  };
});

// A real modal around a stand-in form, so stacking, focus return and submit bubbling behave as in the app.
vi.mock("@/components/credential-editor-dialog", async () => {
  const { Dialog, DialogContent, DialogTitle } = await vi.importActual<typeof import("@/components/ui/dialog")>("@/components/ui/dialog");
  return {
    CredentialEditorDialog: (props: {
      initialType?: string;
      allowedTypes?: readonly string[];
      requirePostgresUser?: boolean;
      onOpenChange: (open: boolean) => void;
      onSaved: () => void;
      onCreated?: (credential: unknown) => void;
    }) => (
      <Dialog open onOpenChange={props.onOpenChange}>
        <DialogContent aria-describedby={undefined} data-contract={JSON.stringify([props.initialType, props.allowedTypes, props.requirePostgresUser])}>
          <DialogTitle>credential editor</DialogTitle>
          <form
            onSubmit={(event) => {
              event.preventDefault();
              props.onCreated?.({ ...credential(31, "fresh", "docker-postgres") });
              props.onSaved();
              props.onOpenChange(false);
            }}
          >
            <button type="submit">save credential</button>
            <button type="button" onClick={() => props.onOpenChange(false)}>cancel credential</button>
          </form>
        </DialogContent>
      </Dialog>
    ),
  };
});

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

function createNode(id: number, name: string): NodeRecord {
  return {
    id,
    name,
    host: `${name}.example.com`,
    address: `10.0.0.${id}`,
    ip: `10.0.0.${id}`,
    port: 22,
    username: "root",
    authType: "key",
    keyId: "key-1",
    basePath: "/",
    status: "online",
    tags: [],
    lastSeenAt: "2026-03-10 10:00:00",
    lastBackupAt: "2026-03-10 09:30:00",
    connectionLatencyMs: 12,
    backupDir: name,
  };
}

function credential(id: number, name: string, type: string): AppCredential {
  return {
    id,
    name,
    type,
    description: "",
    config: {},
    hasPassword: true,
    referenceCount: 0,
    createdAt: "",
    updatedAt: "",
  };
}

const savedSources: BackupSourcesConfig = {
  version: 1,
  sources: [
    { id: "files-1", kind: "files", path: "/srv/app", output: "files/app", excludes: ["*.tmp"] },
    { id: "postgres-1", kind: "postgres", credentialId: 4, database: "app", output: "postgres/app.sql" },
  ],
};

function composedTask(patch: Partial<TaskRecord> = {}): TaskRecord {
  return {
    id: 77,
    name: "app-sources",
    policyName: "app-sources",
    nodeName: "node-1",
    nodeId: 1,
    status: "pending",
    progress: 0,
    startedAt: "—",
    executorType: "composed",
    revision: "12",
    cronSpec: "",
    speedMbps: 0,
    enabled: false,
    backupSources: savedSources,
    ...patch,
  };
}

function renderCreate(onCreate = vi.fn().mockResolvedValue(undefined), canEditComposedSources = true) {
  render(
    <TaskEditorDialog
      open
      onOpenChange={vi.fn()}
      nodes={[createNode(1, "node-1")]}
      policies={[]}
      onCreate={onCreate}
      authToken="token"
      canEditComposedSources={canEditComposedSources}
    />,
  );
  return onCreate;
}

describe("composed task editor", () => {
  beforeEach(() => {
    mocks.getCredentials.mockReset().mockResolvedValue([
      credential(4, "app-db", "docker-postgres"),
      credential(5, "metrics", "mysql"),
    ]);
    mocks.preflight.mockReset();
    mocks.activate.mockReset();
  });

  it("offers the composed executor only to source writers on create", () => {
    renderCreate(vi.fn(), false);
    expect(screen.getByRole("radio", { name: "一个应用" })).toBeDisabled();
    expect(screen.getByRole("radio", { name: "文件和数据库一起" })).toBeDisabled();
    expect(screen.getByRole("radio", { name: "数据库" })).toBeDisabled();
  });

  it("creates typed rows and submits the closed config without rsync fields", async () => {
    const user = userEvent.setup();
    const onCreate = renderCreate();

    await user.type(screen.getByLabelText("任务名称"), "app-sources");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.click(screen.getByRole("radio", { name: "文件和数据库一起" }));

    await user.click(screen.getByRole("button", { name: "添加文件" }));
    const pathField = screen.getByRole("textbox", { name: "文件或目录" });
    expect(pathField).toHaveFocus();
    await user.type(pathField, "/srv/app");
    await user.type(screen.getByLabelText("排除规则"), "*.tmp");

    await user.click(screen.getByRole("button", { name: "添加 PostgreSQL" }));
    const credentialSelect = await screen.findByLabelText("数据库连接凭据");
    await waitFor(() => expect(within(credentialSelect).getByRole("option", { name: /app-db/ })).toBeInTheDocument());
    expect(within(credentialSelect).queryByRole("option", { name: /metrics/ })).toBeNull();
    await user.selectOptions(credentialSelect, "4");
    await user.type(screen.getByLabelText("数据库名称"), "app");

    await user.click(screen.getByRole("button", { name: "创建任务" }));

    expect(onCreate).toHaveBeenCalledTimes(1);
    const input = onCreate.mock.calls[0][0];
    expect(input).toMatchObject({ name: "app-sources", nodeId: 1, executorType: "composed" });
    expect(input.rsyncSource).toBeUndefined();
    expect(input.executorConfig).toBeUndefined();
    expect(input.backupSources).toEqual({
      version: 1,
      sources: [
        { id: "files-1", kind: "files", path: "/srv/app", output: "files/files-1", excludes: ["*.tmp"] },
        { id: "postgres-1", kind: "postgres", credentialId: 4, database: "app", output: "postgres/postgres-1" },
      ],
    });
  });

  it.each([
    ["一个 PostgreSQL 数据库", async (user: ReturnType<typeof userEvent.setup>) => {
      const select = screen.getByLabelText("数据库连接凭据");
      await waitFor(() => expect(within(select).getByRole("option", { name: /app-db/ })).toBeInTheDocument());
      await user.selectOptions(select, "4");
      await user.type(screen.getByLabelText("数据库名称"), "app");
    }, { id: "postgres-1", kind: "postgres", credentialId: 4, database: "app", output: "postgres/postgres-1" }],
    ["一个 SQLite 文件", async (user: ReturnType<typeof userEvent.setup>) => {
      await user.type(screen.getByLabelText("数据库文件"), "/srv/app.db");
    }, { id: "sqlite-1", kind: "sqlite", path: "/srv/app.db", output: "sqlite/sqlite-1" }],
  ])("submits %s as exactly one source", async (kind, fill, source) => {
    const user = userEvent.setup();
    const onCreate = renderCreate();
    await user.type(screen.getByLabelText("任务名称"), "single");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.click(screen.getByRole("radio", { name: "数据库" }));
    await user.click(screen.getByRole("radio", { name: kind }));
    expect(screen.queryByRole("button", { name: "添加文件" })).toBeNull();
    await fill(user);
    // Another object in between must neither lose this row nor leak into it.
    await user.click(screen.getByRole("radio", { name: "文件或目录" }));
    await user.type(screen.getByRole("textbox", { name: "要备份的目录" }), "/srv/files");
    await user.click(screen.getByRole("radio", { name: "数据库" }));
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenCalledWith({
      name: "single", nodeId: 1, policyId: null, dependsOnTaskId: null, cronSpec: "",
      executorType: "composed", backupSources: { version: 1, sources: [source] },
    });
  });

  it("creates a credential for one row, selecting it by the returned ID without submitting the task", async () => {
    const user = userEvent.setup();
    mocks.getCredentials.mockResolvedValue([]);
    const onCreate = renderCreate();
    await user.type(screen.getByLabelText("任务名称"), "kept");
    await user.click(screen.getByRole("radio", { name: "文件和数据库一起" }));
    await user.click(screen.getByRole("button", { name: "添加 PostgreSQL" }));
    await user.click(screen.getByRole("button", { name: "添加 PostgreSQL" }));
    const create = () => screen.getAllByRole("button", { name: "新建连接凭据" })[1];
    await waitFor(() => expect(create()).toBeEnabled());

    await user.click(create());
    expect(screen.getByRole("dialog", { name: "credential editor" })).toHaveAttribute(
      "data-contract", JSON.stringify(["postgres", ["postgres", "docker-postgres"], true]),
    );
    await user.click(screen.getByRole("button", { name: "cancel credential" }));
    const selects = () => screen.getAllByLabelText("数据库连接凭据");
    expect(selects()[1]).toHaveValue("");
    await waitFor(() => expect(create()).toHaveFocus());

    await user.click(create());
    await user.click(screen.getByRole("button", { name: "save credential" }));
    expect(onCreate).not.toHaveBeenCalled();
    expect(selects()[0]).toHaveValue("");
    expect(selects()[1]).toHaveValue("31");
    expect(within(selects()[1]).getByRole("option", { name: /fresh/ })).toBeInTheDocument();
    await waitFor(() => expect(selects()[1]).toHaveFocus());
    expect(screen.getByLabelText("任务名称")).toHaveValue("kept");
  });

  it("keeps a created credential selected while the credential list cannot be read", async () => {
    const user = userEvent.setup();
    mocks.getCredentials.mockRejectedValue(new Error("offline"));
    renderCreate();
    await user.click(screen.getByRole("radio", { name: "数据库" }));
    await user.click(screen.getByRole("button", { name: "新建连接凭据" }));
    await user.click(screen.getByRole("button", { name: "save credential" }));
    await user.click(await screen.findByRole("button", { name: "重试" }));
    expect(await screen.findByText("凭据加载失败。")).toBeInTheDocument();
    expect(screen.getByLabelText("数据库连接凭据")).toHaveValue("31");
  });

  it("does not claim a composed task runs before it is set up, and offers no policy", async () => {
    const user = userEvent.setup();
    renderCreate();
    await user.click(screen.getByRole("radio", { name: "文件和数据库一起" }));
    expect(screen.getByText(/创建后先检查来源，再启用/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /高级设置/ })).toBeNull();
    expect(screen.queryByRole("radio", { name: "另一任务成功后" })).toBeNull();
  });

  it("blocks save with field-level errors linked to the inputs", async () => {
    const user = userEvent.setup();
    const onCreate = renderCreate();
    await user.type(screen.getByLabelText("任务名称"), "bad");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.click(screen.getByRole("radio", { name: "文件和数据库一起" }));
    await user.click(screen.getByRole("button", { name: "添加 SQLite" }));
    await user.type(screen.getByLabelText("数据库文件"), "relative/app.db");
    const output = screen.getByLabelText("备份内位置");
    await user.clear(output);
    await user.type(output, ".xirang-sources.json");

    await user.click(screen.getByRole("button", { name: "创建任务" }));

    expect(onCreate).not.toHaveBeenCalled();
    const path = screen.getByLabelText("数据库文件");
    expect(path).toHaveAttribute("aria-invalid", "true");
    expect(path).toHaveAccessibleDescription(/规范绝对路径/);
    expect(screen.getByLabelText("备份内位置")).toHaveAccessibleDescription(/保留给来源清单/);
  });

  it("checks draft sources on the node, shows specific codes and hides stale results after edits", async () => {
    const user = userEvent.setup();
    mocks.preflight.mockResolvedValue({
      ready: false,
      sources: [{ id: "sqlite-1", status: "blocked", code: "tool_unavailable" }],
    });
    renderCreate();
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.click(screen.getByRole("radio", { name: "文件和数据库一起" }));
    await user.click(screen.getByRole("button", { name: "添加 SQLite" }));
    await user.type(screen.getByLabelText("数据库文件"), "/srv/app.db");

    await user.click(screen.getByRole("button", { name: "检查来源" }));

    expect(mocks.preflight).toHaveBeenCalledWith(
      "token",
      { nodeId: 1, backupSources: { version: 1, sources: [{ id: "sqlite-1", kind: "sqlite", path: "/srv/app.db", output: "sqlite/sqlite-1" }] } },
      expect.any(AbortSignal),
    );
    expect(await screen.findByText(/缺少所需工具/)).toBeInTheDocument();
    expect(screen.getByText("受阻")).toBeInTheDocument();

    await user.type(screen.getByLabelText("数据库文件"), "x");
    expect(screen.queryByText(/缺少所需工具/)).toBeNull();
  });

  it("reports an unavailable check service without losing the draft", async () => {
    const user = userEvent.setup();
    const unavailable = new ApiError(503, "down");
    unavailable.httpStatus = 503;
    mocks.preflight.mockRejectedValue(unavailable);
    renderCreate();
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.click(screen.getByRole("radio", { name: "文件和数据库一起" }));
    await user.click(screen.getByRole("button", { name: "添加文件" }));
    await user.type(screen.getByRole("textbox", { name: "文件或目录" }), "/srv");
    await user.click(screen.getByRole("button", { name: "检查来源" }));

    expect(await screen.findByText("来源检查服务不可用")).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "文件或目录" })).toHaveValue("/srv");
  });

  it("keeps the executor locked when editing and sends sources only when they change", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask()}
        authToken="token"
        canEditComposedSources
      />,
    );
    expect(screen.getByText("1 个文件来源、1 个 PostgreSQL 数据库")).toBeInTheDocument();
    expect(screen.queryByRole("radio", { name: "文件或目录" })).toBeNull();
    expect(screen.queryByRole("radio", { name: "另一任务成功后" })).toBeNull();
    await user.type(screen.getByLabelText("任务名称"), "-v2");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({ expectedRevision: "12", name: "app-sources-v2" });
  });

  it("locks the node of an activated task while keeping its sources editable", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1"), createNode(2, "node-2")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask({
          rsyncPublication: {
            mode: "versioned_full_copy",
            state: "committed",
            reasonCode: "ready",
            capabilityRevision: 1,
            taskRevision: "12",
            seedFullCopyRequired: false,
          },
        })}
        authToken="token"
        canEditComposedSources
      />,
    );
    const node = screen.getByLabelText("数据在哪台节点上");
    expect(node).toBeDisabled();
    expect(node).toHaveAccessibleDescription(/来源激活后不能更改节点/);

    await user.click(screen.getByRole("button", { name: "添加 SQLite" }));
    await user.type(screen.getByLabelText("数据库文件"), "/srv/app.db");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    await waitFor(() => expect(onUpdate).toHaveBeenCalledTimes(1));
    const input = onUpdate.mock.calls[0][0];
    expect(input).not.toHaveProperty("nodeId");
    expect(input.backupSources.sources).toHaveLength(3);
  });

  it("leaves the node editable before activation and hides the legacy default summary", async () => {
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1"), createNode(2, "node-2")]}
        policies={[]}
        onUpdate={vi.fn()}
        editingTask={composedTask({
          rsyncPublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            capabilityRevision: 1,
            taskRevision: "12",
            seedFullCopyRequired: false,
          },
        })}
        authToken="token"
        canEditComposedSources
      />,
    );
    await screen.findByRole("option", { name: /app-db/ });
    expect(screen.getByLabelText("数据在哪台节点上")).toBeEnabled();
    expect(screen.queryByText(/来源激活后不能更改节点/)).toBeNull();
    expect(screen.queryByText("当前保存方式")).toBeNull();
  });

  it("fails closed on an unreadable saved config", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask({ backupSources: null })}
        authToken="token"
        canEditComposedSources
      />,
    );
    expect(screen.getByText("无法显示已保存的来源")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "添加文件" })).toBeNull();
    await user.type(screen.getByLabelText("任务名称"), "!");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate.mock.calls[0][0]).not.toHaveProperty("backupSources");
  });

  it("shows saved sources read-only to a non-admin editor without credential reads or checks", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask()}
        authToken="token"
        canEditComposedSources={false}
      />,
    );

    expect(screen.getByText("仅管理员可修改备份来源，其他任务设置仍可编辑。")).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "文件或目录" })).toHaveValue("/srv/app");
    expect(screen.getByRole("textbox", { name: "文件或目录" })).toBeDisabled();
    const credentialSelect = screen.getByLabelText("数据库连接凭据");
    expect(credentialSelect).toBeDisabled();
    expect(credentialSelect).toHaveDisplayValue("凭据 #4");
    expect(screen.getByLabelText("数据库名称")).toHaveValue("app");
    expect(mocks.getCredentials).not.toHaveBeenCalled();
    expect(screen.queryByText("凭据加载失败。")).toBeNull();
    expect(screen.queryByRole("button", { name: "检查来源" })).toBeNull();
    expect(screen.queryByRole("button", { name: "添加文件" })).toBeNull();

    await user.type(screen.getByLabelText("任务名称"), "-v2");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenLastCalledWith({ expectedRevision: "12", name: "app-sources-v2" });
    expect(mocks.preflight).not.toHaveBeenCalled();
  });

  it("creates a v2 cross-node task with preflight-driven per-service pause targets and keeps candidates visible", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue(undefined);
    const tokenA = "a".repeat(64);
    const tokenB = "b".repeat(64);
    mocks.preflight
      .mockResolvedValueOnce({
        ready: false,
        sources: [
          {
            id: "files-1",
            status: "blocked",
            code: "application_incomplete",
            compose: {
              projects: 1,
              services: 2,
              namedVolumes: 1,
              images: 2,
              ready: false,
              imageBytes: 900712,
              imageBytesScope: "project_images",
              imageStatus: "download_required",
              configFiles: 2,
              secretFiles: 1,
              encryptionAvailable: true,
              configStatus: "seal_planned",
              missing: ["config", "secret", "mount", "image", "architecture", "dependency", "encryption", "project"],
            },
          },
          { id: "postgres-1", status: "ready" },
        ],
      })
      .mockResolvedValueOnce({
        ready: true,
        sources: [
          {
            id: "files-1",
            status: "ready",
            compose: {
              projects: 1,
              services: 2,
              namedVolumes: 1,
              images: 2,
              ready: true,
              pauseCandidates: [
                { service: "web", token: tokenB },
                { service: "worker", token: tokenA },
              ],
            },
          },
          { id: "postgres-1", status: "ready" },
        ],
      });
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1"), createNode(2, "node-2")]}
        policies={[]}
        onCreate={onCreate}
        authToken="token"
        canEditComposedSources
      />,
    );

    await user.type(screen.getByLabelText("任务名称"), "multi-node-app");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.click(screen.getByRole("radio", { name: "一个应用" }));
    expect(screen.getByRole("radio", { name: "一个应用" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "文件和数据库一起" })).not.toBeChecked();
    expect(screen.queryByRole("checkbox", { name: /跨节点与停写设置/ })).toBeNull();

    await user.click(screen.getByRole("button", { name: "添加文件" }));
    const fileRow = screen.getByRole("listitem", { name: /来源 1：文件/ });
    await user.type(within(fileRow).getByRole("textbox", { name: "文件或目录" }), "/srv/app");
    // Old one-click pause checkbox must not exist before preflight.
    expect(within(fileRow).queryByRole("checkbox", { name: /备份时短暂停写/ })).toBeNull();

    await user.click(screen.getByRole("button", { name: "添加 PostgreSQL" }));
    const pgRow = screen.getByRole("listitem", { name: /来源 2：PostgreSQL/ });
    await user.selectOptions(within(pgRow).getByLabelText("所属节点"), "2");
    const credentialSelect = within(pgRow).getByLabelText("数据库连接凭据");
    await waitFor(() => expect(within(credentialSelect).getByRole("option", { name: /app-db/ })).toBeInTheDocument());
    await user.selectOptions(credentialSelect, "4");
    await user.type(within(pgRow).getByLabelText("数据库名称"), "app");

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText("Compose 应用摘要")).toBeInTheDocument();
    expect(screen.getByText(/应用完整性检查未通过/)).toBeInTheDocument();
    expect(screen.getByText(/仅估算镜像大小/)).toBeInTheDocument();
    expect(screen.getByText(/缺本地镜像，须先补取/)).toBeInTheDocument();
    expect(screen.getByText(/仅统计环境文件数量/)).toBeInTheDocument();
    expect(screen.getByText("备份时加密保存")).toBeInTheDocument();
    expect(screen.getByText("加密和解密检查通过")).toBeInTheDocument();
    expect(screen.queryByText("已确认加密")).toBeNull();
    expect(screen.queryByText("未加密保全")).toBeNull();
    for (const label of ["配置", "环境文件/密钥", "挂载", "镜像", "架构", "依赖", "加密能力", "项目"]) {
      expect(screen.getByText(label)).toBeInTheDocument();
    }

    // Second check succeeds with pause_candidates; tokens must never appear in DOM.
    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText("只选择由此任务独占、允许短暂停止的应用服务。不要选择数据库或共享服务。容器重建后须重新确认。")).toBeInTheDocument();
    expect(document.body.innerHTML).not.toContain(tokenA);
    expect(document.body.innerHTML).not.toContain(tokenB);

    const webBox = within(fileRow).getByRole("checkbox", { name: "web" });
    const workerBox = within(fileRow).getByRole("checkbox", { name: "worker" });
    expect(webBox).not.toBeChecked();
    expect(workerBox).not.toBeChecked();

    // Checking one service must NOT hide the remaining candidates.
    await user.click(webBox);
    expect(webBox).toBeChecked();
    expect(workerBox).toBeVisible();
    await user.click(workerBox);
    expect(workerBox).toBeChecked();
    expect(screen.getByText(/已更新短暂停写服务选择（共 2 个）/)).toBeInTheDocument();

    // Switching back to legacy composed (v1) warns and preserves v2 cross-node/pause settings on return.
    await user.click(screen.getByRole("radio", { name: "文件和数据库一起" }));
    expect(screen.getByRole("radio", { name: "文件和数据库一起" })).toBeChecked();
    expect(screen.getByText(/已保留跨节点或停写设置/)).toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: "一个应用" }));
    expect(screen.getByRole("radio", { name: "一个应用" })).toBeChecked();
    expect(within(screen.getByRole("listitem", { name: /来源 2：PostgreSQL/ })).getByLabelText("所属节点")).toHaveValue("2");
    expect(within(screen.getByRole("listitem", { name: /来源 1：文件/ })).getByRole("checkbox", { name: "web" })).toBeChecked();

    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(onCreate).toHaveBeenCalledTimes(1);
    expect(onCreate.mock.calls[0][0].backupSources).toEqual({
      version: 2,
      sources: [
        {
          id: "files-1",
          kind: "files",
          nodeId: 1,
          path: "/srv/app",
          output: "files/files-1",
          excludes: [],
          pauseWriters: true,
          pauseTargets: [tokenA, tokenB],
        },
        { id: "postgres-1", kind: "postgres", nodeId: 2, credentialId: 4, database: "app", output: "postgres/postgres-1" },
      ],
    });
  });

  it("handles legacy pause_writers without targets and clears selection on re-probe without auto-confirm", async () => {
    const user = userEvent.setup();
    const tokenC = "c".repeat(64);
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    const legacyV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [], pauseWriters: true },
      ],
    };
    mocks.preflight.mockResolvedValue({
      ready: true,
      sources: [
        {
          id: "files-1",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            namedVolumes: 0,
            images: 1,
            ready: true,
            pauseCandidates: [{ service: "api", token: tokenC }],
          },
        },
      ],
    });

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask({ backupSources: legacyV2 })}
        authToken="token"
        canEditComposedSources
      />,
    );

    expect(screen.getByText(/旧停写设置缺少服务目标/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(mocks.preflight).toHaveBeenCalledWith(
      "token",
      {
        nodeId: 1,
        backupSources: {
          version: 2,
          sources: [{ id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [] }],
        },
      },
      expect.any(AbortSignal),
    );
    const apiBox = await screen.findByRole("checkbox", { name: "api" });
    expect(apiBox).not.toBeChecked();
    expect(screen.queryByText("所有来源均已通过检查。")).toBeNull();
    expect(screen.queryByText("就绪")).toBeNull();
    expect(screen.queryByText("已就绪")).toBeNull();
    expect(screen.getByText("待重新确认停写")).toBeInTheDocument();
    expect(screen.getByText("待确认停写目标")).toBeInTheDocument();
    expect(screen.getByText("项目数")).toBeInTheDocument();
    expect(screen.getByText(/候选服务已刷新.*须逐项重新确认或关闭停写后才能保存/)).toBeInTheDocument();
    expect(screen.getByText(/停写目标尚未确认：请重新检查来源并逐项确认服务，或明确关闭停写后再保存。/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeDisabled();
    expect(document.body.innerHTML).not.toContain(tokenC);
    await user.click(screen.getByRole("button", { name: "关闭停写" }));
    expect(screen.getByText("已关闭停写，所有来源均已通过检查。")).toBeInTheDocument();
    expect(screen.getByText("就绪")).toBeInTheDocument();
    expect(screen.getByText("已就绪")).toBeInTheDocument();
    expect(screen.queryByText(/停写目标尚未确认/)).toBeNull();
    expect(screen.queryByText(/缺少已确认的服务目标/)).toBeNull();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeEnabled();
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "12",
      backupSources: {
        version: 2,
        sources: [{ id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [] }],
      },
    });
  });

  it("clears existing pause targets on re-probe with refreshed candidates, blocks unconfirmed save, and never auto-replaces", async () => {
    const user = userEvent.setup();
    const tokenA = "a".repeat(64);
    const tokenB = "b".repeat(64);
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    const savedV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [], pauseWriters: true, pauseTargets: [tokenA] },
      ],
    };
    mocks.preflight.mockResolvedValueOnce({
      ready: true,
      sources: [
        {
          id: "files-1",
          status: "ready",
          compose: {
            projects: 1,
            services: 2,
            namedVolumes: 0,
            images: 1,
            imageBytes: 2048,
            imageBytesScope: "project_images",
            ready: true,
            pauseCandidates: [
              { service: "old-web", token: tokenA },
              { service: "new-web", token: tokenB },
            ],
          },
        },
      ],
    });

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask({ backupSources: savedV2 })}
        authToken="token"
        canEditComposedSources
      />,
    );

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    const oldBox = await screen.findByRole("checkbox", { name: "old-web" });
    const newBox = screen.getByRole("checkbox", { name: "new-web" });
    expect(oldBox).not.toBeChecked();
    expect(newBox).not.toBeChecked();
    expect(screen.getByText(/已重新探测并清空原停写选择/)).toBeInTheDocument();
    expect(screen.queryByText("所有来源均已通过检查。")).toBeNull();
    expect(screen.queryByText("就绪")).toBeNull();
    expect(screen.queryByText("已就绪")).toBeNull();
    expect(screen.getByText("待重新确认停写")).toBeInTheDocument();
    expect(screen.getByText("待确认停写目标")).toBeInTheDocument();
    expect(screen.getByText("镜像容量估算")).toBeInTheDocument();
    expect(screen.getByText(/候选服务已刷新.*须逐项重新确认或关闭停写后才能保存/)).toBeInTheDocument();
    expect(screen.getByText(/停写目标尚未确认：请重新检查来源并逐项确认服务，或明确关闭停写后再保存。/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeDisabled();
    expect(document.body.innerHTML).not.toContain(tokenA);
    expect(document.body.innerHTML).not.toContain(tokenB);

    await user.click(newBox);
    expect(screen.getByText(/已更新短暂停写服务选择（共 1 个）/)).toBeInTheDocument();
    expect(screen.getByText("就绪")).toBeInTheDocument();
    expect(screen.getByText("已就绪")).toBeInTheDocument();
    expect(screen.queryByText(/停写目标尚未确认/)).toBeNull();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeEnabled();
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "12",
      backupSources: {
        version: 2,
        sources: [
          { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [], pauseWriters: true, pauseTargets: [tokenB] },
        ],
      },
    });
  });

  it("blocks save and never reports all ready when re-probe returns no candidates for existing pause targets", async () => {
    const user = userEvent.setup();
    const tokenA = "a".repeat(64);
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    const savedV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [], pauseWriters: true, pauseTargets: [tokenA] },
      ],
    };
    mocks.preflight.mockResolvedValueOnce({
      ready: true,
      sources: [
        {
          id: "files-1",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            namedVolumes: 0,
            images: 1,
            imageBytes: 4096,
            imageBytesScope: "project_images",
            ready: true,
            pauseCandidates: [],
          },
        },
      ],
    });

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask({ backupSources: savedV2 })}
        authToken="token"
        canEditComposedSources
      />,
    );

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText(/本次检查未返回可暂停的候选服务，已清空原停写选择/)).toBeInTheDocument();
    expect(screen.queryByText("所有来源均已通过检查。")).toBeNull();
    expect(screen.queryByText("就绪")).toBeNull();
    expect(screen.queryByText("已就绪")).toBeNull();
    expect(screen.getByText("无可用停写候选")).toBeInTheDocument();
    expect(screen.getByText("停写目标未确认")).toBeInTheDocument();
    expect(screen.getByText("镜像容量估算")).toBeInTheDocument();
    expect(screen.getByText(/未返回可用候选且已清空原选择.*目前无法保存/)).toBeInTheDocument();
    expect(screen.getByText(/停写目标尚未确认：请重新检查来源并逐项确认服务，或明确关闭停写后再保存。/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeDisabled();

    await user.click(screen.getByRole("button", { name: "关闭停写" }));
    expect(screen.getByText("停写已关闭。")).toBeInTheDocument();
    expect(screen.getByText("已关闭停写，所有来源均已通过检查。")).toBeInTheDocument();
    expect(screen.getByText("就绪")).toBeInTheDocument();
    expect(screen.getByText("已就绪")).toBeInTheDocument();
    expect(screen.queryByText(/停写目标尚未确认/)).toBeNull();
    expect(screen.queryByText(/缺少已确认的服务目标/)).toBeNull();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeEnabled();

    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "12",
      backupSources: {
        version: 2,
        sources: [{ id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [] }],
      },
    });
  });

  it("clears existing pause targets even on partial preflight failure so stale authorization cannot be saved", async () => {
    const user = userEvent.setup();
    const tokenA = "a".repeat(64);
    const tokenB = "b".repeat(64);
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    const savedV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app-1", output: "files/app-1", excludes: [], pauseWriters: true, pauseTargets: [tokenA] },
        { id: "files-2", kind: "files", nodeId: 1, path: "/srv/app-2", output: "files/app-2", excludes: [], pauseWriters: true, pauseTargets: [tokenB] },
      ],
    };
    mocks.preflight.mockResolvedValueOnce({
      ready: false,
      sources: [
        { id: "files-1", status: "blocked", code: "source_unavailable" },
        {
          id: "files-2",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            namedVolumes: 0,
            images: 1,
            imageBytes: 1024,
            imageBytesScope: "project_images",
            ready: true,
            pauseCandidates: [{ service: "worker", token: tokenB }],
          },
        },
      ],
    });

    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask({ backupSources: savedV2 })}
        authToken="token"
        canEditComposedSources
      />,
    );

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText(/本次检查未通过，已清空原停写选择/)).toBeInTheDocument();
    expect(screen.getByText(/受阻来源：1 个。2 个文件来源的停写选择已清空或待重新确认/)).toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "worker" })).not.toBeChecked();
    expect(screen.queryByText("所有来源均已通过检查。")).toBeNull();
    expect(screen.queryByText("就绪")).toBeNull();
    expect(screen.queryByText("已就绪")).toBeNull();
    expect(screen.getByText("待重新确认停写")).toBeInTheDocument();
    expect(screen.getByText("待确认停写目标")).toBeInTheDocument();
    expect(screen.getByText("镜像容量估算")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeDisabled();

    const disableButtons = screen.getAllByRole("button", { name: "关闭停写" });
    expect(disableButtons).toHaveLength(2);
    await user.click(disableButtons[0]);
    expect(screen.getByText(/受阻来源：1 个。1 个文件来源的停写选择已清空或待重新确认/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "关闭停写" }));
    expect(screen.getByText("已关闭停写。受阻来源：1 个，修正后请重新检查。")).toBeInTheDocument();
    expect(screen.getByText("就绪")).toBeInTheDocument();
    expect(screen.getByText("已就绪")).toBeInTheDocument();
    expect(screen.queryByText(/停写目标尚未确认/)).toBeNull();
    expect(screen.getByRole("button", { name: "保存修改" })).toBeEnabled();
  });

  it("keeps create enabled without preflight for a new v2 application task with pausing off", async () => {
    const user = userEvent.setup();
    renderCreate();
    await user.type(screen.getByLabelText("任务名称"), "no-check-needed");
    await user.selectOptions(screen.getByLabelText("数据在哪台节点上"), "1");
    await user.click(screen.getByRole("radio", { name: "一个应用" }));
    await user.click(screen.getByRole("button", { name: "添加文件" }));
    await user.type(screen.getByRole("textbox", { name: "文件或目录" }), "/srv/app");
    expect(screen.queryByText(/停写目标尚未确认/)).toBeNull();
    expect(screen.getByRole("button", { name: "创建任务" })).toBeEnabled();
    expect(mocks.preflight).not.toHaveBeenCalled();
  });

  it("preserves incomplete Compose warning while overriding green ready badge for unresolved pause status", () => {
    const { rerender } = render(
      <ComposedSourceCheck
        sourceKind="files"
        showComposeEvidence
        pauseStatus="reconfirm"
        result={{
          id: "files-1",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            namedVolumes: 0,
            images: 1,
            imageBytes: 1024,
            imageBytesScope: "project_images",
            ready: false,
            missing: ["image"],
          },
        }}
      />,
    );
    expect(screen.getByText("待重新确认停写")).toBeInTheDocument();
    expect(screen.queryByText("就绪")).toBeNull();
    expect(screen.getByText("存在缺项")).toBeInTheDocument();
    expect(screen.getByText("镜像容量估算")).toBeInTheDocument();

    rerender(
      <ComposedSourceCheck
        sourceKind="files"
        showComposeEvidence
        pauseStatus="no_candidates"
        result={{
          id: "files-1",
          status: "ready",
          compose: {
            projects: 1,
            services: 1,
            namedVolumes: 0,
            images: 1,
            imageBytes: 2048,
            imageBytesScope: "project_images",
            ready: true,
          },
        }}
      />,
    );
    expect(screen.getByText("无可用停写候选")).toBeInTheDocument();
    expect(screen.getByText("停写目标未确认")).toBeInTheDocument();
    expect(screen.queryByText("就绪")).toBeNull();
    expect(screen.queryByText("已就绪")).toBeNull();
    expect(screen.getByText("镜像容量估算")).toBeInTheDocument();
  });

  it("preserves existing valid pause targets after a failed probe when saving unrelated edits", async () => {
    const user = userEvent.setup();
    const tokenA = "a".repeat(64);
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    const savedV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [], pauseWriters: true, pauseTargets: [tokenA] },
      ],
    };
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask({ backupSources: savedV2 })}
        authToken="token"
        canEditComposedSources
      />,
    );

    mocks.preflight.mockRejectedValueOnce(new ApiError(503, "unavailable"));
    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText(/本次检查失败，未清空已保存的停写目标/)).toBeInTheDocument();
    expect(screen.getByText(/已选定 1 个独占应用服务/)).toBeInTheDocument();
    expect(screen.queryByText("所有来源均已通过检查。")).toBeNull();
    expect(document.body.innerHTML).not.toContain(tokenA);
    await user.type(screen.getByLabelText("任务名称"), "-renamed");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({ expectedRevision: "12", name: "app-sources-renamed" });
    expect(mocks.preflight).toHaveBeenCalledTimes(1);
  });

  it("keeps the v2 upgrade checkbox when editing an existing v1 composed task", async () => {
    const user = userEvent.setup();
    const onUpdate = vi.fn().mockResolvedValue(undefined);
    render(
      <TaskEditorDialog
        open
        onOpenChange={vi.fn()}
        nodes={[createNode(1, "node-1"), createNode(2, "node-2")]}
        policies={[]}
        onUpdate={onUpdate}
        editingTask={composedTask()}
        authToken="token"
        canEditComposedSources
      />,
    );

    const upgradeToggle = screen.getByRole("checkbox", { name: /跨节点与停写设置/ });
    expect(upgradeToggle).not.toBeChecked();
    await user.click(upgradeToggle);
    expect(upgradeToggle).toBeChecked();
    expect(within(screen.getByRole("listitem", { name: /来源 1：文件/ })).getByLabelText("所属节点")).toHaveValue("1");
    expect(within(screen.getByRole("listitem", { name: /来源 2：PostgreSQL/ })).getByLabelText("所属节点")).toHaveValue("1");
    await user.click(screen.getByRole("button", { name: "保存修改" }));
    expect(onUpdate).toHaveBeenCalledWith({
      expectedRevision: "12",
      backupSources: {
        version: 2,
        sources: [
          { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: ["*.tmp"] },
          { id: "postgres-1", kind: "postgres", nodeId: 1, credentialId: 4, database: "app", output: "postgres/app.sql" },
        ],
      },
    });
  });

  it("has no axe violations with composed rows and errors", async () => {
    const user = userEvent.setup();
    renderCreate();
    await user.click(screen.getByRole("radio", { name: "文件和数据库一起" }));
    await user.click(screen.getByRole("button", { name: "添加文件" }));
    await user.click(screen.getByRole("button", { name: "添加 PostgreSQL" }));
    await user.click(screen.getByRole("button", { name: "创建任务" }));
    expect(await runAxe(document.body)).toHaveNoViolations();
  });
});

function renderInRouter(ui: ReactNode) {
  return render(<MemoryRouter>{ui}</MemoryRouter>);
}

describe("composed setup dialog", () => {
  beforeEach(() => {
    mocks.preflight.mockReset();
    mocks.activate.mockReset();
  });

  it("checks saved sources, activates with the revision, then offers resume only on request", async () => {
    const user = userEvent.setup();
    const onActivated = vi.fn();
    const onResume = vi.fn().mockResolvedValue(undefined);
    const onOpenChange = vi.fn();
    mocks.preflight.mockResolvedValue({
      ready: true,
      sources: [{ id: "files-1", status: "ready" }, { id: "postgres-1", status: "ready" }],
    });
    mocks.activate.mockResolvedValue(composedTask({ revision: "13" }));

    renderInRouter(
      <TaskComposedSetupDialog
        open
        onOpenChange={onOpenChange}
        task={composedTask()}
        token="token"
        justCreated
        onActivated={onActivated}
        onResume={onResume}
      />,
    );

    expect(screen.getByText(/先检查每个来源能否在 node-1 上读取，再激活.*每次成功备份都会保存一个完整版本.*启用任务前，它会保持暂停/)).toBeInTheDocument();
    expect(screen.queryByText(/激活受管恢复点/)).not.toBeInTheDocument();
    expect(screen.getByText("任务 #77 已创建，当前为暂停状态。")).toBeInTheDocument();
    const activate = screen.getByRole("button", { name: "激活" });
    expect(activate).toBeDisabled();

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(mocks.preflight).toHaveBeenCalledWith("token", { nodeId: 1, backupSources: savedSources });
    await waitFor(() => expect(activate).toBeEnabled());

    await user.click(activate);
    expect(mocks.activate).toHaveBeenCalledWith("token", 77, { expectedRevision: "12" });
    expect(await screen.findByText("来源已激活")).toBeInTheDocument();
    expect(screen.getByText(/当前为手动任务，启用后不会立即发起执行/)).toBeInTheDocument();
    expect(screen.queryByText(/定时/)).not.toBeInTheDocument();
    expect(onActivated).toHaveBeenCalled();
    expect(onResume).not.toHaveBeenCalled();
    expect(screen.queryByText("所有来源均已就绪，可以激活。")).toBeNull();
    expect(screen.getByText(/\.xirang-sources\.json/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /隔离恢复/ })).toHaveAttribute("href", "/app/backups/recovery?taskId=77");

    await user.click(screen.getByRole("button", { name: "启用任务" }));
    expect(onResume).toHaveBeenCalledWith(77);
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("keeps the task paused and explains retry when activation is unavailable", async () => {
    const user = userEvent.setup();
    const unavailable = new ApiError(503, "down");
    unavailable.httpStatus = 503;
    mocks.preflight.mockResolvedValue({
      ready: true,
      sources: [{ id: "files-1", status: "ready" }, { id: "postgres-1", status: "ready" }],
    });
    mocks.activate.mockRejectedValue(unavailable);

    renderInRouter(
      <TaskComposedSetupDialog open onOpenChange={vi.fn()} task={composedTask()} token="token" onActivated={vi.fn()} />,
    );
    await user.click(screen.getByRole("button", { name: "检查来源" }));
    await user.click(await screen.findByRole("button", { name: "激活" }));

    expect(await screen.findByText(/任务已保存并保持暂停/)).toBeInTheDocument();
    expect(screen.queryByText("来源已激活")).toBeNull();
    expect(screen.getByRole("button", { name: "重新检查" })).toBeEnabled();
  });

  it("does not offer activation while any source is blocked and has no axe violations", async () => {
    const user = userEvent.setup();
    mocks.preflight.mockResolvedValue({
      ready: false,
      sources: [{ id: "files-1", status: "ready" }, { id: "postgres-1", status: "blocked", code: "credential_unavailable" }],
    });
    renderInRouter(
      <TaskComposedSetupDialog open onOpenChange={vi.fn()} task={composedTask()} token="token" onActivated={vi.fn()} />,
    );
    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText(/凭据缺失/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "激活" })).toBeDisabled();
    expect(await runAxe(document.body)).toHaveNoViolations();
  });

  it("locks dismissal while a check is in flight", async () => {
    const user = userEvent.setup();
    const onOpenChange = vi.fn();
    // The ES2022 lib configured for web/ has no Promise.withResolvers.
    let finish!: (value: unknown) => void;
    mocks.preflight.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    renderInRouter(
      <TaskComposedSetupDialog open onOpenChange={onOpenChange} task={composedTask()} token="token" onActivated={vi.fn()} />,
    );

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    const close = screen.getByRole("button", { name: "关闭" });
    expect(close).toBeDisabled();
    await user.keyboard("{Escape}");
    expect(onOpenChange).not.toHaveBeenCalled();

    finish({ ready: true, sources: [{ id: "files-1", status: "ready" }, { id: "postgres-1", status: "ready" }] });
    await waitFor(() => expect(close).toBeEnabled());
  });

  it.each([
    ["scheduled", "0 2 * * *", /准备好按定时计划运行时再启用；启用后不会立即发起执行/],
    ["unknown", undefined, /启用后只改变任务状态，不会立即发起执行/],
  ] as const)("explains paused state accurately after activation for %s schedule", async (_label, cronSpec, expected) => {
    const user = userEvent.setup();
    mocks.preflight.mockResolvedValue({
      ready: true,
      sources: [{ id: "files-1", status: "ready" }, { id: "postgres-1", status: "ready" }],
    });
    mocks.activate.mockResolvedValue(composedTask({ revision: "13", cronSpec }));
    renderInRouter(
      <TaskComposedSetupDialog
        open
        onOpenChange={vi.fn()}
        task={composedTask({ cronSpec })}
        token="token"
        onActivated={vi.fn()}
      />,
    );
    await user.click(screen.getByRole("button", { name: "检查来源" }));
    await user.click(await screen.findByRole("button", { name: "激活" }));
    expect(await screen.findByText(expected)).toBeInTheDocument();
  });

  it("shows per-source nodes, selected pause count without false drift, and unconfirmed Compose evidence for v2 tasks", async () => {
    const user = userEvent.setup();
    const tokenA = "a".repeat(64);
    const tokenB = "b".repeat(64);
    const sourcesV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        {
          id: "files-1",
          kind: "files",
          nodeId: 1,
          path: "/srv/app",
          output: "files/app",
          excludes: [],
          pauseWriters: true,
          pauseTargets: [tokenA, tokenB],
        },
        { id: "postgres-1", kind: "postgres", nodeId: 2, credentialId: 4, database: "app", output: "postgres/app.sql" },
      ],
    };
    mocks.preflight.mockResolvedValue({
      ready: true,
      sources: [
        { id: "files-1", status: "ready" },
        { id: "postgres-1", status: "ready" },
      ],
    });
    renderInRouter(
      <TaskComposedSetupDialog
        open
        onOpenChange={vi.fn()}
        task={composedTask({ backupSources: sourcesV2 })}
        token="token"
        nodes={[createNode(1, "node-1"), createNode(2, "node-2")]}
        onActivated={vi.fn()}
      />,
    );

    expect(screen.getByText(/node-1 \(node-1\.example\.com\)/)).toBeInTheDocument();
    expect(screen.getByText(/node-2 \(node-2\.example\.com\)/)).toBeInTheDocument();
    expect(screen.getByText("短暂停写 2 个已选服务")).toBeInTheDocument();
    expect(document.body.innerHTML).not.toContain(tokenA);
    expect(document.body.innerHTML).not.toContain(tokenB);

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText(/未返回 Compose 探测摘要/)).toBeInTheDocument();
    expect(screen.queryByText(/已失效/)).toBeNull();
    expect(screen.queryByText(/请先编辑任务/)).toBeNull();
    expect(await runAxe(document.body)).toHaveNoViolations();
  });

  it("warns on legacy pause_writers without targets in setup dialog", () => {
    const legacyV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [], pauseWriters: true },
      ],
    };
    renderInRouter(
      <TaskComposedSetupDialog
        open
        onOpenChange={vi.fn()}
        task={composedTask({ backupSources: legacyV2 })}
        token="token"
        nodes={[createNode(1, "node-1")]}
        onActivated={vi.fn()}
      />,
    );
    expect(screen.getByText(/旧停写设置（缺少服务目标/)).toBeInTheDocument();
    expect(screen.getByText(/请先编辑任务：重新检查来源并逐项确认独占应用服务/)).toBeInTheDocument();
  });

  it("shows unconfirmed values when Compose summary omits optional 10.md fields", async () => {
    const user = userEvent.setup();
    const sourcesV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [] },
      ],
    };
    mocks.preflight.mockResolvedValue({
      ready: true,
      sources: [
        {
          id: "files-1",
          status: "ready",
          compose: {
            projects: 1,
            services: 2,
            namedVolumes: 1,
            images: 2,
            ready: true,
          },
        },
      ],
    });
    renderInRouter(
      <TaskComposedSetupDialog
        open
        onOpenChange={vi.fn()}
        task={composedTask({ backupSources: sourcesV2 })}
        token="token"
        nodes={[createNode(1, "node-1")]}
        onActivated={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText("Compose 应用摘要")).toBeInTheDocument();
    expect(screen.getAllByText("未确认").length).toBeGreaterThanOrEqual(6);
    expect(screen.getByText(/未提供配置、环境文件\/密钥、挂载、镜像、架构、依赖、加密能力或项目缺项证据/)).toBeInTheDocument();
    expect(screen.queryByText("已确认加密")).toBeNull();
    expect(screen.queryByText("备份时加密保存")).toBeNull();
  });

  it("renders copy_planned, unavailable sealing, false encryption probe, and unconfirmed image scope", async () => {
    const user = userEvent.setup();
    const sourcesV2: BackupSourcesConfig = {
      version: 2,
      sources: [
        { id: "files-1", kind: "files", nodeId: 1, path: "/srv/app", output: "files/app", excludes: [] },
      ],
    };
    mocks.preflight.mockResolvedValue({
      ready: false,
      sources: [
        {
          id: "files-1",
          status: "blocked",
          code: "application_incomplete",
          compose: {
            projects: 1,
            services: 1,
            namedVolumes: 0,
            images: 1,
            ready: false,
            imageBytes: 1024,
            imageBytesScope: "unknown",
            imageStatus: "copy_planned",
            configFiles: 1,
            secretFiles: 0,
            encryptionAvailable: false,
            configStatus: "unavailable",
            missing: [],
          },
        },
      ],
    });
    renderInRouter(
      <TaskComposedSetupDialog
        open
        onOpenChange={vi.fn()}
        task={composedTask({ backupSources: sourcesV2 })}
        token="token"
        nodes={[createNode(1, "node-1")]}
        onActivated={vi.fn()}
      />,
    );

    await user.click(screen.getByRole("button", { name: "检查来源" }));
    expect(await screen.findByText("源端本地可取，计划随备份保全")).toBeInTheDocument();
    expect(screen.getByText("镜像容量估算范围未确认。")).toBeInTheDocument();
    expect(screen.getByText("无法加密保存")).toBeInTheDocument();
    expect(screen.getByText("无法确认配置可加密和解密")).toBeInTheDocument();
    expect(screen.getByText("无缺项")).toBeInTheDocument();
    expect(screen.getByText(/尚未保存镜像或加密配置/)).toBeInTheDocument();
  });
});
