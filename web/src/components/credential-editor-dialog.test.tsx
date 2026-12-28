import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import { CredentialEditorDialog } from "./credential-editor-dialog";
import { mapAppCredential, type AppCredential } from "@/lib/api/credentials";

const { updateMock, createMock, listMock, profileMock } = vi.hoisted(() => ({ updateMock: vi.fn(), createMock: vi.fn(), listMock: vi.fn(), profileMock: vi.fn() }));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: { error: vi.fn(), success: vi.fn() },
}));
vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => ({ token: "test-token", role: "admin", authTransitioning: false }) }));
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
    await user.type(screen.getByLabelText(/名称/), "First");
    await screen.findByRole("option", { name: "Database" });
    await user.selectOptions(screen.getByLabelText(/类型/), "db");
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
