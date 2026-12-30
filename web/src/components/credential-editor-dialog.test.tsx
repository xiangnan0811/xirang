import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import { CredentialEditorDialog } from "./credential-editor-dialog";
import { mapAppCredential, type AppCredential } from "@/lib/api/credentials";

const auth = vi.hoisted(() => ({ token: "test-token", role: "admin", authTransitioning: false }));
const { updateMock, createMock, listMock, profileMock } = vi.hoisted(() => ({ updateMock: vi.fn(), createMock: vi.fn(), listMock: vi.fn(), profileMock: vi.fn() }));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: { error: vi.fn(), success: vi.fn() },
}));
vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => auth }));
vi.mock("@/lib/api/credentials", async (original) => ({
  ...await original<typeof import("@/lib/api/credentials")>(),
  createCredentialsApi: () => ({
    listProfiles: async () => profileMock() ?? [{ id: "db", name: "Database", credentialType: "db", isDocker: false,
      configSchema: [{ key: "password", label: "Test password", type: "password", required: false }] }],
    update: (...args: unknown[]) => updateMock(...args),
    create: (...args: unknown[]) => createMock(...args),
    list: (...args: unknown[]) => listMock(...args),
  }),
}));

it("keeps the draft through profile retry and requires consent for a shared password change", async () => {
  const user = userEvent.setup();
  updateMock.mockReset().mockRejectedValueOnce(new Error("request interrupted"));
  profileMock.mockRejectedValueOnce(new Error("unavailable"));
  const credential = mapAppCredential({ id: 1, type: "db", name: "First", config: {}, reference_count: 2, composed_reference_count: 3 });
  render(<CredentialEditorDialog open onOpenChange={vi.fn()} editingCredential={credential} onSaved={vi.fn()} />);
  const retry = await screen.findByRole("button", { name: "重试" });
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.type(screen.getByDisplayValue("First"), " draft");
  await user.click(retry);
  const password = await screen.findByLabelText("Test password");
  expect(screen.getByDisplayValue("First draft")).toBeInTheDocument();
  await user.type(password, "private");
  await user.click(screen.getByRole("button", { name: "保存" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent(/策略引用为 2，组合任务来源引用为 3/);
  expect(dialog).not.toHaveTextContent("private");
  await user.click(within(dialog).getByRole("button", { name: "取消" }));
  expect(updateMock).not.toHaveBeenCalled();
  await user.click(screen.getByRole("button", { name: "保存" }));
  await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "保存" }));
  expect(await screen.findByText(/保存结果未知/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  expect(updateMock).toHaveBeenCalledTimes(1);
});

it("drops unsaved passwords on controlled reopen and loads a different credential's defaults", async () => {
  const user = userEvent.setup();
  const credential = mapAppCredential({ id: 1, type: "db", name: "First", config: {}, reference_count: 0 });
  expect(credential.referenceCount).toBe(0);
  const props = { onOpenChange: vi.fn(), onSaved: vi.fn(), editingCredential: credential };
  const view = render(<CredentialEditorDialog open {...props} />);
  const password = await screen.findByLabelText("Test password");
  expect(password).toHaveAttribute("aria-describedby", "credential-password-impact-password");
  expect(document.getElementById("credential-password-impact-password")).toHaveTextContent(
    "更改密码会影响引用此凭据的策略，以及使用此凭据的组合任务数据库来源；留空将保留原密码。",
  );
  await user.type(password, "UNSAVED-TEST-PASSWORD");
  view.rerender(<CredentialEditorDialog open={false} {...props} />);
  view.rerender(<CredentialEditorDialog open {...props} />);
  expect(await screen.findByLabelText("Test password")).toHaveValue("");
  view.rerender(<CredentialEditorDialog open {...props} editingCredential={mapAppCredential({ id: 2, type: "db", name: "Second" })} />);
  expect(await screen.findByDisplayValue("Second")).toBeInTheDocument();
  expect(await screen.findByLabelText("Test password")).toHaveValue("");
  expect(document.getElementById("credential-password-impact-password")).toHaveTextContent(
    "更改密码会影响引用此凭据的策略，以及使用此凭据的组合任务数据库来源；留空将保留原密码。",
  );
});

it.each(["create", "update"] as const)("blocks %s until original inventory is read and editing is explicitly resumed", async (mode) => {
  const user = userEvent.setup();
  const credential = mapAppCredential({ id: 1, type: "db", name: "First", config: {} });
  updateMock.mockReset().mockRejectedValueOnce(new TypeError("network"));
  createMock.mockReset().mockRejectedValueOnce(new TypeError("network"));
  listMock.mockReset().mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce([
    credential, mapAppCredential({ id: 2, type: "db", name: "Other", config: {} }),
  ]);
  const onOpenChange = vi.fn();
  render(<CredentialEditorDialog open onOpenChange={onOpenChange} editingCredential={mode === "update" ? credential : null} onSaved={vi.fn()} />);
  if (mode === "create") {
    await user.type(screen.getByLabelText(/^名称/), "First");
    await screen.findByRole("option", { name: "Database" });
    await user.selectOptions(screen.getByLabelText(/^数据库/), "db");
  }
  await screen.findByLabelText("Test password");
  const submit = screen.getByRole("button", { name: mode === "update" ? "保存" : "新增" });
  await user.click(submit);
  expect(await screen.findByText(/保存结果未知/)).toBeInTheDocument();
  expect(submit).toBeDisabled();
  await user.click(screen.getByRole("button", { name: "核对已保存凭据" }));
  expect(await screen.findByText(/无法读取已保存的凭据/)).toBeInTheDocument();
  expect(submit).toBeDisabled();
  await user.click(screen.getByRole("button", { name: "核对已保存凭据" }));
  expect(await screen.findByText(/#1 · First · db/)).toBeInTheDocument();
  expect(screen.queryByText(/#2 · Other/)).not.toBeInTheDocument();
  expect(submit).toBeDisabled();
  await user.click(screen.getByRole("button", { name: "继续编辑此草稿" }));
  expect(submit).toBeEnabled();
  expect(mode === "update" ? updateMock : createMock).toHaveBeenCalledTimes(1);
});

it("discards an unconfirmed draft and ignores a late read in a reopened editor", async () => {
  const user = userEvent.setup();
  let resolve!: (rows: AppCredential[]) => void;
  const pending = new Promise<AppCredential[]>((done) => { resolve = done; });
  const credential = mapAppCredential({ id: 1, type: "db", name: "First", config: {} });
  updateMock.mockReset().mockRejectedValueOnce(new TypeError("network"));
  listMock.mockReset().mockReturnValueOnce(pending);
  const props = { onOpenChange: vi.fn(), onSaved: vi.fn(), editingCredential: credential };
  const view = render(<CredentialEditorDialog open {...props} />);
  await screen.findByLabelText("Test password");
  await user.click(screen.getByRole("button", { name: "保存" }));
  expect(await screen.findByText(/关闭将放弃此草稿/)).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "核对已保存凭据" }));
  const signal = listMock.mock.calls[0][1] as AbortSignal;
  await user.click(screen.getByRole("button", { name: "取消" }));
  expect(props.onOpenChange).toHaveBeenCalledWith(false);
  expect(signal.aborted).toBe(true);
  view.rerender(<CredentialEditorDialog open={false} {...props} />);
  view.rerender(<CredentialEditorDialog open {...props} />);
  await act(async () => resolve([credential]));
  expect(screen.queryByRole("button", { name: "继续编辑此草稿" })).not.toBeInTheDocument();
  expect(await screen.findByRole("button", { name: "保存" })).toBeEnabled();
  expect(updateMock).toHaveBeenCalledTimes(1);
});

it("keeps a definite validation rejection editable", async () => {
  const user = userEvent.setup();
  updateMock.mockReset().mockRejectedValueOnce(new ApiError(400, "invalid credential"));
  const credential = mapAppCredential({ id: 1, type: "db", name: "First", config: {} });
  render(<CredentialEditorDialog open onOpenChange={vi.fn()} editingCredential={credential} onSaved={vi.fn()} />);
  await screen.findByLabelText("Test password");
  await user.click(screen.getByRole("button", { name: "保存" }));
  expect(await screen.findByText("invalid credential")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "保存" })).toBeEnabled();
  expect(screen.queryByRole("button", { name: "核对已保存凭据" })).not.toBeInTheDocument();
});

it("ignores a late credential save after the authentication generation changes", async () => {
  const user = userEvent.setup();
  let reject!: (error: Error) => void;
  const promise = new Promise<unknown>((_resolve, fail) => { reject = fail; });
  updateMock.mockReset().mockReturnValueOnce(promise);
  const credential = mapAppCredential({ id: 1, type: "db", name: "First", config: {} });
  render(<CredentialEditorDialog open onOpenChange={vi.fn()} editingCredential={credential} onSaved={vi.fn()} />);
  await screen.findByLabelText("Test password");
  await user.click(screen.getByRole("button", { name: "保存" }));
  bumpAuthSessionGeneration();
  reject(new Error("late"));
  await Promise.resolve();
  expect(screen.queryByText(/保存结果未知/)).not.toBeInTheDocument();
});

it("keeps a blank edit password as the existing preserve-password update", async () => {
  const user = userEvent.setup();
  updateMock.mockResolvedValue({ id: 1 });
  const credential = mapAppCredential({ id: 1, type: "db", name: "First", config: {}, reference_count: 0 });
  const onOpenChange = vi.fn();
  render(
    <CredentialEditorDialog
      open
      onOpenChange={onOpenChange}
      onSaved={vi.fn()}
      editingCredential={credential}
    />,
  );
  const password = await screen.findByLabelText("Test password");
  await user.type(password, "temporary");
  await user.clear(password);
  await user.click(screen.getByRole("button", { name: "保存" }));
  expect(updateMock).toHaveBeenCalledWith("test-token", 1, expect.objectContaining({
    name: "First",
    type: "db",
    password: undefined,
  }));
});

const field = (key: string, label: string, required = false, type = "text") => ({ key, label, type, required });
const postgresProfiles = [
  { id: "mysql", name: "MySQL 全量 Dump", credentialType: "mysql", isDocker: false,
    configSchema: [field("host", "主机地址", true), field("port", "端口"), field("user", "用户名"), field("password", "密码", false, "password")] },
  { id: "postgres", name: "PostgreSQL 全量 Dump", credentialType: "postgres", isDocker: false,
    configSchema: [field("host", "主机地址", true), field("port", "端口"), field("user", "用户名"), field("password", "密码", false, "password")] },
  { id: "docker-postgres", name: "Docker PostgreSQL Dump", credentialType: "docker-postgres", isDocker: true,
    configSchema: [field("container_name", "容器名称", true), field("user", "用户名"), field("password", "密码", false, "password")] },
];

describe("creating from another editor", () => {
  const props = {
    open: true,
    initialType: "docker-postgres",
    allowedTypes: ["postgres", "docker-postgres"],
    requirePostgresUser: true,
  };

  beforeEach(() => {
    profileMock.mockReset().mockReturnValue(postgresProfiles);
    createMock.mockReset();
    auth.role = "admin";
  });
  afterEach(() => {
    profileMock.mockReset();
    auth.role = "admin";
  });

  it("offers only the allowed types and returns the server's credential once", async () => {
    const user = userEvent.setup();
    const created = mapAppCredential({ id: 9, type: "docker-postgres", name: "app-db", config: {} });
    createMock.mockResolvedValue(created);
    const onCreated = vi.fn();
    const onSaved = vi.fn();
    const onOpenChange = vi.fn();
    render(<CredentialEditorDialog {...props} onOpenChange={onOpenChange} onSaved={onSaved} onCreated={onCreated} />);

    const type = await screen.findByLabelText(/^数据库/);
    await waitFor(() => expect(type).toHaveValue("docker-postgres"));
    expect(within(type).getByRole("option", { name: "PostgreSQL" })).toBeInTheDocument();
    expect(within(type).queryByRole("option", { name: "MySQL" })).not.toBeInTheDocument();
    await user.type(screen.getByLabelText(/^名称/), "app-db");
    await user.type(screen.getByLabelText(/^容器名称/), "app-postgres-1");

    // The single-database dump needs an account even though the type marks it optional.
    await user.click(screen.getByRole("button", { name: "新增" }));
    expect(createMock).not.toHaveBeenCalled();
    expect(screen.getByLabelText(/^用户名/)).toHaveFocus();
    expect(screen.getByLabelText(/^用户名/)).toHaveAccessibleDescription(/为必填项/);

    await user.type(screen.getByLabelText(/^用户名/), "postgres");
    await user.click(screen.getByRole("button", { name: "新增" }));
    expect(createMock).toHaveBeenCalledWith("test-token", expect.objectContaining({
      type: "docker-postgres", name: "app-db", containerName: "app-postgres-1", user: "postgres", host: undefined,
    }));
    expect(onCreated).toHaveBeenCalledTimes(1);
    expect(onCreated).toHaveBeenCalledWith(created);
    expect(onSaved).toHaveBeenCalledTimes(1);
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("keeps each type's fields apart and restores them", async () => {
    const user = userEvent.setup();
    createMock.mockResolvedValue(mapAppCredential({ id: 9, type: "postgres", name: "db", config: {} }));
    render(<CredentialEditorDialog {...props} onOpenChange={vi.fn()} onSaved={vi.fn()} />);
    await user.type(await screen.findByLabelText(/^容器名称/), "app-1");
    await user.type(screen.getByLabelText(/^密码/), "container-secret");
    await user.selectOptions(screen.getByLabelText(/^数据库/), "postgres");
    expect(screen.getByLabelText(/^密码/)).toHaveValue("");
    await user.selectOptions(screen.getByLabelText(/^数据库/), "docker-postgres");
    expect(screen.getByLabelText(/^容器名称/)).toHaveValue("app-1");
    await user.selectOptions(screen.getByLabelText(/^数据库/), "postgres");
    await user.type(screen.getByLabelText(/^名称/), "db");
    await user.type(screen.getByLabelText(/^主机地址/), "127.0.0.1");
    await user.type(screen.getByLabelText(/^用户名/), "postgres");
    await user.click(screen.getByRole("button", { name: "新增" }));
    expect(createMock).toHaveBeenCalledWith("test-token", expect.objectContaining({
      type: "postgres", host: "127.0.0.1", containerName: undefined, password: undefined,
    }));
  });

  it.each([
    ["unknown", new TypeError("network"), /保存结果未知/],
    ["rejected", new ApiError(400, "名称重复"), /名称重复/],
  ])("returns nothing for a %s result and keeps the draft", async (_label, error, message) => {
    const user = userEvent.setup();
    createMock.mockRejectedValue(error);
    const onCreated = vi.fn();
    render(<CredentialEditorDialog {...props} onOpenChange={vi.fn()} onSaved={vi.fn()} onCreated={onCreated} />);
    await user.type(await screen.findByLabelText(/^容器名称/), "app-1");
    await user.type(screen.getByLabelText(/^名称/), "db");
    await user.type(screen.getByLabelText(/^用户名/), "postgres");
    await user.click(screen.getByRole("button", { name: "新增" }));
    expect(await screen.findByText(message)).toBeInTheDocument();
    expect(screen.getByLabelText(/^容器名称/)).toHaveValue("app-1");
    expect(onCreated).not.toHaveBeenCalled();
    expect(createMock).toHaveBeenCalledTimes(1);
  });

  it("drops a reply that arrives after admin access is lost", async () => {
    const user = userEvent.setup();
    let resolve!: (value: AppCredential) => void;
    createMock.mockReturnValue(new Promise<AppCredential>((done) => { resolve = done; }));
    const onCreated = vi.fn();
    const onSaved = vi.fn();
    const element = () => <CredentialEditorDialog {...props} onOpenChange={vi.fn()} onSaved={onSaved} onCreated={onCreated} />;
    const view = render(element());
    await user.type(await screen.findByLabelText(/^容器名称/), "app-1");
    await user.type(screen.getByLabelText(/^名称/), "db");
    await user.type(screen.getByLabelText(/^用户名/), "postgres");
    await user.click(screen.getByRole("button", { name: "新增" }));
    auth.role = "operator";
    view.rerender(element());
    await act(async () => resolve(mapAppCredential({ id: 9, type: "docker-postgres", name: "db", config: {} })));
    expect(onCreated).not.toHaveBeenCalled();
    expect(onSaved).not.toHaveBeenCalled();
  });
});
