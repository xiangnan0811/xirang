import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { clearAuthTransitionBarrier, rememberAuthIdentity } from "@/lib/api/core";
import type { AppCredential, ConfigImportConflict, ConfigImportPreview } from "@/types/domain";
import { ConfigExportImport } from "./config-export-import";

const {
  ensureStepUpProofMock,
  requestConfigImportCredentialGrantMock,
  importConfigMock,
  previewConfigMock,
  getCredentialsMock,
} = vi.hoisted(() => ({
  ensureStepUpProofMock: vi.fn(),
  requestConfigImportCredentialGrantMock: vi.fn(),
  importConfigMock: vi.fn(),
  previewConfigMock: vi.fn(),
  getCredentialsMock: vi.fn(),
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({
    token: "auth-marker",
    role: "admin",
    totpEnabled: true,
    authTransitioning: false,
    ensureStepUpProof: ensureStepUpProofMock,
  }),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: {
    exportConfig: vi.fn(),
    importConfig: importConfigMock,
    previewConfig: previewConfigMock,
    getCredentials: getCredentialsMock,
    requestConfigImportCredentialGrant: requestConfigImportCredentialGrantMock,
    requestConfigExportCredentialGrant: vi.fn(),
  },
}));

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn(), warning: vi.fn() } }));

function previewDto(conflict: ConfigImportConflict = "skip"): ConfigImportPreview {
  const counts = { input: 0, created: 0, updated: 0, skipped: 0, rejected: 0, pendingValidation: 0, disabledImported: 0 };
  return {
    conflict,
    basis: "current_snapshot",
    entities: [
      { entity: "nodes", ...counts },
      { entity: "ssh_keys", ...counts },
      { entity: "policies", ...counts },
      { entity: "tasks", ...counts },
      { entity: "system_settings", ...counts },
    ],
    warnings: [{ entity: "tasks", index: 0, name: "nightly-db", code: "composed_rebind_required" }],
    pendingChecks: [],
    pendingChecksTruncated: 0,
    warningsTruncated: 0,
    systemSettings: { willWrite: false, created: 0, updated: 0, appliesInSkip: false },
    secrets: [],
    secretsTruncated: 0,
    assetGraph: [
      { entity: "backup_repositories", input: 0, status: "not_present" },
      { entity: "task_repository_links", input: 0, status: "not_present" },
      { entity: "backup_retention_policies", input: 0, status: "not_present" },
      { entity: "recovery_point_holds", input: 0, status: "not_present" },
    ],
    requiresApplyValidation: true,
  };
}

function credential(id: number, name: string, type: string): AppCredential {
  return {
    id,
    name,
    type,
    description: "",
    config: { host: "db.internal", user: "backup", password: "do-not-render-secret" },
    hasPassword: true,
    referenceCount: 0,
    createdAt: "",
    updatedAt: "",
  };
}

const LOCAL_CREDENTIALS = [
  credential(7, "Same-ID PG", "postgres"),
  credential(9, "Orders MySQL", "mysql"),
  credential(12, "Docker PG", "docker-postgres"),
];

function composedExport(credentialId = 7) {
  return {
    version: "3.0",
    data: {
      tasks: [{
        name: "nightly-db",
        executor_type: "composed",
        backup_sources: {
          version: 1,
          sources: [{ id: "main", kind: "postgres", credential_id: credentialId, database: "orders", output: "db" }],
        },
      }],
    },
  };
}

function importFile(...documents: Record<string, unknown>[]): File {
  const file = new File([JSON.stringify(documents[0])], "xirang-config.json", { type: "application/json" });
  const text = vi.fn();
  for (const document of documents) text.mockResolvedValueOnce(JSON.stringify(document));
  text.mockResolvedValue(JSON.stringify(documents[documents.length - 1]));
  Object.defineProperty(file, "text", { configurable: true, value: text });
  return file;
}

function renderPanel() {
  render(
    <MemoryRouter>
      <ConfigExportImport />
    </MemoryRouter>,
  );
}

function chooseFile(file: File) {
  fireEvent.change(screen.getByLabelText("导入配置"), { target: { files: [file] } });
}

async function bindingSelect(foreignId = 7) {
  const select = await screen.findByLabelText(`导出端凭据 #${foreignId}`);
  await waitFor(() => expect(select).toBeEnabled());
  return select as HTMLSelectElement;
}

describe("ConfigExportImport composed credential bindings", () => {
  beforeEach(() => {
    clearAuthTransitionBarrier();
    vi.clearAllMocks();
    rememberAuthIdentity("auth-marker", "admin");
    ensureStepUpProofMock.mockResolvedValue("step-up-marker");
    requestConfigImportCredentialGrantMock.mockResolvedValue({ id: 3, status: "active" });
    importConfigMock.mockResolvedValue({ imported: 1, skipped: 0 });
    previewConfigMock.mockImplementation((_token: string, _data: unknown, conflict: ConfigImportConflict = "skip") =>
      Promise.resolve(previewDto(conflict)));
    getCredentialsMock.mockResolvedValue(LOCAL_CREDENTIALS);
  });

  it("asks for an explicit compatible local credential before preview, then sends the same choice to preview and apply", async () => {
    const user = userEvent.setup();
    renderPanel();
    const document = composedExport();
    chooseFile(importFile(document));

    const select = await bindingSelect();
    const dialog = screen.getByRole("dialog", { name: "导入预览" });
    expect(select.value).toBe("");
    expect(within(select).getAllByRole("option").map((option) => option.textContent)).toEqual([
      "选择本地凭据",
      "Same-ID PG（#7）",
      "Docker PG（#12）",
    ]);
    expect(within(dialog).getByText("任务 nightly-db · 来源 main · 数据库 orders")).toBeInTheDocument();
    expect(dialog).not.toHaveTextContent("do-not-render-secret");
    expect(dialog).not.toHaveTextContent("db.internal");
    expect(previewConfigMock).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "使用这些凭据预览" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "确认并继续验证" })).toBeDisabled();

    await user.selectOptions(select, "12");
    await user.click(screen.getByRole("button", { name: "使用这些凭据预览" }));

    await waitFor(() => expect(previewConfigMock).toHaveBeenCalledTimes(1));
    expect(previewConfigMock).toHaveBeenCalledWith(
      "auth-marker",
      { ...document, backup_source_credential_bindings: { 7: 12 } },
      "skip",
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(await within(dialog).findByText(/组合任务已以禁用状态导入/)).toBeInTheDocument();

    const continueButton = screen.getByRole("button", { name: "确认并继续验证" });
    await waitFor(() => expect(continueButton).toBeEnabled());
    await user.click(continueButton);
    await user.type(await screen.findByLabelText("授权原因"), "迁移");
    await user.click(screen.getByRole("button", { name: "申请授权并导入" }));

    await waitFor(() => expect(importConfigMock).toHaveBeenCalledTimes(1));
    expect(importConfigMock).toHaveBeenCalledWith(
      "auth-marker",
      { ...document, backup_source_credential_bindings: { 7: 12 } },
      "skip",
      "step-up-marker",
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
  });

  it("discards the preview when a choice changes and keeps choices across a conflict change", async () => {
    const user = userEvent.setup();
    renderPanel();
    chooseFile(importFile(composedExport()));

    await user.selectOptions(await bindingSelect(), "12");
    await user.click(screen.getByRole("button", { name: "使用这些凭据预览" }));
    const continueButton = screen.getByRole("button", { name: "确认并继续验证" });
    await waitFor(() => expect(continueButton).toBeEnabled());

    await user.selectOptions(await bindingSelect(), "7");
    expect(continueButton).toBeDisabled();
    expect(previewConfigMock).toHaveBeenCalledTimes(1);

    await user.selectOptions(screen.getByLabelText("名称已存在时"), "overwrite");
    expect(await bindingSelect()).toHaveValue("7");
    expect(previewConfigMock).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: "使用这些凭据预览" }));
    await waitFor(() => expect(previewConfigMock).toHaveBeenCalledTimes(2));
    expect(previewConfigMock).toHaveBeenLastCalledWith(
      "auth-marker",
      expect.objectContaining({ backup_source_credential_bindings: { 7: 7 } }),
      "overwrite",
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    await waitFor(() => expect(continueButton).toBeEnabled());
  });

  it("starts with no choices again when a new file is selected", async () => {
    const user = userEvent.setup();
    renderPanel();
    chooseFile(importFile(composedExport()));
    await user.selectOptions(await bindingSelect(), "12");

    chooseFile(importFile(composedExport()));
    await waitFor(() => expect(getCredentialsMock).toHaveBeenCalledTimes(2));
    expect(await bindingSelect()).toHaveValue("");
    expect(screen.getByRole("button", { name: "使用这些凭据预览" })).toBeDisabled();
  });

  it("explains when no compatible local credential exists and keeps preview unavailable", async () => {
    getCredentialsMock.mockResolvedValue([credential(9, "Orders MySQL", "mysql")]);
    renderPanel();
    chooseFile(importFile(composedExport()));

    expect(await screen.findByText(/本系统没有 PostgreSQL 凭据/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "打开应用凭据" })).toHaveAttribute("href", "/app/credentials");
    expect(screen.getByLabelText("导出端凭据 #7")).toBeDisabled();
    expect(screen.getByRole("button", { name: "使用这些凭据预览" })).toBeDisabled();
    expect(previewConfigMock).not.toHaveBeenCalled();
  });

  it("rejects a file that carries its own bindings", async () => {
    renderPanel();
    chooseFile(importFile({ ...composedExport(), backup_source_credential_bindings: { 7: 7 } }));

    expect(await screen.findByText(/该文件已包含凭据绑定/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重新预览" })).not.toBeInTheDocument();
    expect(previewConfigMock).not.toHaveBeenCalled();
    expect(getCredentialsMock).not.toHaveBeenCalled();
  });

  it("stops apply when the file's credential references changed after preview", async () => {
    const user = userEvent.setup();
    renderPanel();
    const original = composedExport(7);
    chooseFile(importFile(original, original, composedExport(8)));

    await user.selectOptions(await bindingSelect(), "12");
    await user.click(screen.getByRole("button", { name: "使用这些凭据预览" }));
    const continueButton = screen.getByRole("button", { name: "确认并继续验证" });
    await waitFor(() => expect(continueButton).toBeEnabled());
    await user.click(continueButton);
    await user.type(await screen.findByLabelText("授权原因"), "迁移");
    await user.click(screen.getByRole("button", { name: "申请授权并导入" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("选择凭据后导入文件已发生变化");
    expect(ensureStepUpProofMock).not.toHaveBeenCalled();
    expect(importConfigMock).not.toHaveBeenCalled();
  });

  it("leaves imports without composed credential references on the existing path", async () => {
    renderPanel();
    chooseFile(importFile({ version: "2.0", data: { ssh_keys: [] } }));

    await waitFor(() => expect(previewConfigMock).toHaveBeenCalledWith(
      "auth-marker",
      { version: "2.0", data: { ssh_keys: [] } },
      "skip",
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    ));
    expect(getCredentialsMock).not.toHaveBeenCalled();
    expect(screen.queryByLabelText(/导出端凭据/)).not.toBeInTheDocument();
  });
});
