import "@testing-library/jest-dom/vitest";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { PolicyEditorDialog } from "@/components/policy-editor-dialog";
import { ApiError, bumpAuthSessionGeneration } from "@/lib/api/core";
import type { NodeRecord, PolicyRecord } from "@/types/domain";

const authFixture = vi.hoisted(() => ({ token: "FAKE_POLICY_EDITOR_TOKEN_FOR_TEST_ONLY" }));

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}

const apiFixture = vi.hoisted(() => {
  const deprecatedMethod = ["get", "Hook", "Templates"].join("");
  const mocks = {
    deprecatedHookTemplates: vi.fn(),
    listEscalationPolicies: vi.fn(),
    getProfiles: vi.fn(),
    getCredentials: vi.fn(),
    triggerDrill: vi.fn(),
  };
  return {
    apiClient: {
      [deprecatedMethod]: mocks.deprecatedHookTemplates,
      getProfiles: mocks.getProfiles,
      getCredentials: mocks.getCredentials,
      triggerDrill: mocks.triggerDrill,
    },
    escalationApi: {
      listEscalationPolicies: mocks.listEscalationPolicies,
    },
    mocks,
  };
});

const apiMocks = apiFixture.mocks;

vi.mock("react-i18next", () => ({
  initReactI18next: { type: "3rdParty", init: vi.fn() },
  useTranslation: () => ({
    t: (key: string, options?: Record<string, unknown>) => {
      const labels: Record<string, string> = {
        "common.cancel": "Cancel",
        "common.saving": "Saving",
        "policyEditor.advancedSettings": "Advanced Settings",
        "policyEditor.appProfileNone": "No profile",
        "policyEditor.backupVerify": "Backup Verification",
        "policyEditor.cronExpression": "Cron Expression",
        "policyEditor.descCreate": "Create policy",
        "policyEditor.failureThreshold": "Failure Threshold",
        "policyEditor.hookTimeout": "Hook Timeout",
        "policyEditor.maxRetries": "Max Retries",
        "policyEditor.policyName": "Policy Name",
        "policyEditor.policyNamePlaceholder": "Policy Name",
        "policyEditor.policyStatus": "Policy Status",
        "policyEditor.postHook": "Post Hook",
        "policyEditor.postHookPlaceholder": "Post hook",
        "policyEditor.preHook": "Pre Hook",
        "policyEditor.preHookPlaceholder": "Pre hook",
        "policyEditor.retryBaseSeconds": "Retry Base Seconds",
        "policyEditor.retryPreview": "Retry preview:",
        "policyEditor.sampleRate": "Sample Rate",
        "policyEditor.selectCredential": "Select Credential",
        "policyEditor.selectProfile": "Select Profile",
        "policyEditor.sourcePath": "Source Path",
        "policyEditor.sourcePathPlaceholder": "/data",
        "policyEditor.submitCreate": "Create",
        "policyEditor.titleCreate": "Create Policy",
        "policyEditor.titleEdit": "Edit Policy {{name}}",
        "policyEditor.descEdit": "Edit policy {{name}}",
        "policyEditor.submitEdit": "Update",
        "policyEditor.relatedNodes": "Associated Nodes",
        "policyEditor.relatedNodesSelected": "{{count}} selected",
        "policyEditor.selectNode": "Select node {{name}}",
        "policyEditor.targetGuidance.create": "CREATE_TARGET_GUIDANCE",
        "policyEditor.targetGuidance.edit": "EDIT_TARGET_GUIDANCE",
        "policyEditor.targetGuidance.template": "TEMPLATE_TARGET_GUIDANCE",
        "policyEditor.drill.unavailableDesc": "Production restore drills are disabled.",
      };
      const label = labels[key] ?? key;
      return label.replace(/\{\{(\w+)\}\}/g, (_, name: string) => String(options?.[name] ?? ""));
    },
  }),
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ token: authFixture.token }),
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: apiFixture.apiClient,
}));

vi.mock("@/lib/api/escalation", () => ({
  createEscalationApi: () => apiFixture.escalationApi,
}));

// A real modal around a stand-in form, so stacking, focus return and submit bubbling behave as in the app.
vi.mock("@/components/credential-editor-dialog", async () => {
  const { Dialog, DialogContent, DialogTitle } = await vi.importActual<typeof import("@/components/ui/dialog")>("@/components/ui/dialog");
  return {
    CredentialEditorDialog: (props: {
      open: boolean;
      initialType?: string;
      allowedTypes?: string[];
      onOpenChange: (open: boolean) => void;
      onSaved: () => void;
      onCreated?: (credential: unknown) => void;
    }) => (
      <Dialog open={props.open} onOpenChange={props.onOpenChange}>
        <DialogContent aria-describedby={undefined} data-type={`${props.initialType}|${props.allowedTypes?.join(",")}`}>
          <DialogTitle>credential editor</DialogTitle>
          <form
            onSubmit={(event) => {
              event.preventDefault();
              props.onCreated?.({ id: 31, name: "fresh", type: props.initialType });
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
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

const nodes = [
  { id: 1, name: "alpha", host: "10.0.0.1", basePath: "/srv/alpha-base", backupDir: "alpha-dir" },
  { id: 2, name: "beta", host: "10.0.0.2", basePath: "/srv/beta-base", backupDir: "beta-dir" },
] as unknown as NodeRecord[];

const existingPolicy: PolicyRecord = {
  id: 7,
  name: "Nightly",
  sourcePath: "/data/app",
  targetPath: "/srv/stored-policy-target",
  cron: "0 2 * * *",
  naturalLanguage: "",
  enabled: true,
  criticalThreshold: 3,
  nodeIds: [1],
  verifyEnabled: false,
  verifySampleRate: 0,
  drillEnabled: false,
  drillCron: "",
  drillRestorePath: "",
  drillPreVerify: "",
  drillVerify: "",
  drillPostVerify: "",
  drillAutoCleanup: true,
};

const guessedPathPattern = /\/backup\/|alpha-dir|beta-dir|alpha-base|beta-base/;

describe("PolicyEditorDialog", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    authFixture.token = "FAKE_POLICY_EDITOR_TOKEN_FOR_TEST_ONLY";
    apiMocks.deprecatedHookTemplates.mockResolvedValue([
      {
        id: "mysql",
        name: "MySQL",
        preHook: "mysqldump",
        postHook: "rm dump",
        description: "legacy template",
      },
    ]);
    apiMocks.listEscalationPolicies.mockResolvedValue([]);
    apiMocks.getProfiles.mockResolvedValue([]);
    apiMocks.getCredentials.mockResolvedValue([]);
  });

  it("distinguishes failed and forbidden inventories and retries without losing the draft", async () => {
    const user = userEvent.setup();
    apiMocks.getProfiles.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce([
      { id: "mysql", name: "MySQL", credentialType: "mysql" },
    ]);
    apiMocks.getCredentials.mockRejectedValueOnce(new ApiError(403, "forbidden")).mockResolvedValueOnce([
      { id: 4, name: "main", type: "mysql" },
    ]);
    apiMocks.listEscalationPolicies.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce([]);
    render(<PolicyEditorDialog open onOpenChange={vi.fn()} onSave={vi.fn()} returnTask={12} />);

    await user.type(screen.getByLabelText("Policy Name"), "Draft retained");
    // A files policy needs none of the database lists.
    expect(screen.queryByText("policyRecovery.profilesFailed")).not.toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: "policyEditor.scope.databaseOnly" }));
    await user.click(screen.getByRole("button", { name: "Advanced Settings" }));
    expect(await screen.findByText("policyRecovery.profilesFailed")).toBeInTheDocument();
    expect(screen.getByText("policyRecovery.escalationsFailed")).toBeInTheDocument();
    for (const retryButton of screen.getAllByRole("button", { name: "policyRecovery.retry" })) await user.click(retryButton);
    await screen.findByRole("option", { name: "MySQL" });
    await user.selectOptions(screen.getByLabelText("Select Profile"), "mysql");
    expect(await screen.findByText("policyRecovery.credentialsForbidden")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "policyRecovery.retry" }));
    await screen.findByRole("option", { name: "main" });
    await user.selectOptions(screen.getByLabelText("Select Credential"), "4");
    expect(screen.getByLabelText("Policy Name")).toHaveValue("Draft retained");
    expect(screen.getByText("policyRecovery.credentialExpiry")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "policyRecovery.manageCredential" }))
      .toHaveAttribute("href", "/app/credentials?credentialId=4&returnTask=12");
    expect(screen.getByText("policyRecovery.escalationsEmpty")).toBeInTheDocument();
  });

  it("keeps an existing escalation selection when its inventory fails", async () => {
    apiMocks.listEscalationPolicies.mockRejectedValueOnce(new Error("offline"));
    const onSave = vi.fn().mockResolvedValue(undefined);
    const user = userEvent.setup();
    render(<PolicyEditorDialog open onOpenChange={vi.fn()} editingPolicy={{ ...existingPolicy, escalationPolicyId: 19 }} onSave={onSave} />);

    await user.click(screen.getByRole("button", { name: "Advanced Settings" }));
    expect(await screen.findByText("policyRecovery.escalationsFailed")).toBeInTheDocument();
    expect(screen.getByLabelText("escalation.tabTitle")).toHaveValue("19");
    await user.click(screen.getByRole("button", { name: "Update" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ escalationPolicyId: 19 }));
  });

  it("opens without requesting or rendering deprecated hook templates", async () => {
    const user = userEvent.setup();

    render(
      <PolicyEditorDialog
        open
        onOpenChange={vi.fn()}
        onSave={vi.fn().mockResolvedValue(undefined)}
      />
    );

    expect(apiMocks.deprecatedHookTemplates).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "Advanced Settings" }));

    expect(screen.queryByText("Insert Template")).not.toBeInTheDocument();
  });

  it("does not present manual or scheduled drill execution as working", async () => {
    const user = userEvent.setup();
    render(
      <PolicyEditorDialog
        open
        onOpenChange={vi.fn()}
        onSave={vi.fn().mockResolvedValue(undefined)}
      />
    );

    await user.click(screen.getByRole("button", { name: "Advanced Settings" }));

    expect(screen.getByText("Production restore drills are disabled.")).toBeInTheDocument();
    expect(screen.queryByRole("switch", { name: /drill/i })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /drill/i })).not.toBeInTheDocument();
    expect(apiMocks.triggerDrill).not.toHaveBeenCalled();
  });

  it.each(["close and reopen", "token change", "identity ABA"] as const)(
    "keeps current selectable options after %s when old responses arrive last",
    async (transition) => {
      const user = userEvent.setup();
      const oldProfiles = deferred<unknown[]>();
      const oldCredentials = deferred<unknown[]>();
      const oldEscalations = deferred<unknown[]>();
      apiMocks.getProfiles.mockReturnValueOnce(oldProfiles.promise).mockResolvedValue([
        { id: "mysql", name: "Current profile", credentialType: "customdb" },
      ]);
      apiMocks.getCredentials.mockReturnValueOnce(oldCredentials.promise).mockResolvedValue([
        { id: 2, name: "Current credential", type: "customdb" },
      ]);
      apiMocks.listEscalationPolicies.mockReturnValueOnce(oldEscalations.promise).mockResolvedValue([
        { id: 2, name: "Current escalation", enabled: true },
        { id: 3, name: "Disabled escalation", enabled: false },
      ]);
      const props = { onOpenChange: vi.fn(), onSave: vi.fn().mockResolvedValue(undefined) };
      const view = render(<PolicyEditorDialog {...props} open />);
      if (transition === "close and reopen") {
        view.rerender(<PolicyEditorDialog {...props} open={false} />);
      } else {
        authFixture.token = "FAKE_REPLACEMENT_TOKEN_FOR_TEST_ONLY";
        bumpAuthSessionGeneration();
      }
      view.rerender(<PolicyEditorDialog {...props} open />);
      if (transition === "identity ABA") {
        authFixture.token = "FAKE_POLICY_EDITOR_TOKEN_FOR_TEST_ONLY";
        bumpAuthSessionGeneration();
        view.rerender(<PolicyEditorDialog {...props} open />);
      }
      await user.click(screen.getByRole("radio", { name: "policyEditor.scope.databaseOnly" }));
      await user.click(screen.getByRole("button", { name: "Advanced Settings" }));
      await screen.findByRole("option", { name: "Current profile" });
      await user.selectOptions(screen.getByLabelText("Select Profile"), "mysql");
      await user.selectOptions(screen.getByLabelText("Select Credential"), "2");
      await user.selectOptions(document.querySelector<HTMLSelectElement>("#policy-edit-escalation")!, "2");
      await act(async () => {
        oldProfiles.resolve([{ id: "old", name: "Old profile", credentialType: "customdb" }]);
        oldCredentials.resolve([{ id: 1, name: "Old credential", type: "customdb" }]);
        oldEscalations.resolve([{ id: 1, name: "Old escalation", enabled: true }]);
      });
      expect(screen.getByLabelText("Select Profile")).toHaveValue("mysql");
      expect(screen.getByLabelText("Select Credential")).toHaveValue("2");
      expect(document.querySelector("#policy-edit-escalation")).toHaveValue("2");
      expect(screen.getByRole("option", { name: "Current profile" })).toBeInTheDocument();
      expect(screen.getByRole("option", { name: "Current credential" })).toBeInTheDocument();
      expect(screen.getByRole("option", { name: "Current escalation" })).toBeInTheDocument();
      expect(screen.queryByRole("option", { name: /Old|Disabled escalation/ })).not.toBeInTheDocument();
    },
  );

  it("tells new policies that saving assigns targets without guessing per-node paths", async () => {
    const user = userEvent.setup();
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(<PolicyEditorDialog open onOpenChange={vi.fn()} onSave={onSave} nodes={nodes} />);

    expect(screen.queryByText("CREATE_TARGET_GUIDANCE")).not.toBeInTheDocument();

    await user.type(screen.getByLabelText("Policy Name"), "Fresh");
    await user.type(screen.getByLabelText("Source Path"), "/data/fresh");
    await user.click(screen.getByRole("checkbox", { name: "Select node alpha" }));

    expect(screen.getByText("CREATE_TARGET_GUIDANCE")).toBeInTheDocument();
    expect(screen.queryByText(/EDIT_TARGET_GUIDANCE|TEMPLATE_TARGET_GUIDANCE/)).not.toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(guessedPathPattern);

    await user.click(screen.getByRole("button", { name: "Create" }));

    expect(onSave).toHaveBeenCalledTimes(1);
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      name: "Fresh",
      sourcePath: "/data/fresh",
      targetPath: "/backup",
      nodeIds: [1],
    }));
    expect(onSave.mock.calls[0][0]).not.toHaveProperty("id");
  });

  it("guides existing policies to task editing as plain text and keeps the stored target in the payload", async () => {
    const user = userEvent.setup();
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(
      <PolicyEditorDialog open onOpenChange={vi.fn()} onSave={onSave} editingPolicy={existingPolicy} nodes={nodes} />,
    );

    expect(screen.getByText("EDIT_TARGET_GUIDANCE")).toBeInTheDocument();
    expect(screen.queryByText(/CREATE_TARGET_GUIDANCE|TEMPLATE_TARGET_GUIDANCE/)).not.toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(guessedPathPattern);

    const alpha = screen.getByRole("checkbox", { name: "Select node alpha" });
    await user.click(alpha);
    expect(alpha).not.toBeChecked();
    expect(screen.getByText("EDIT_TARGET_GUIDANCE")).toBeInTheDocument();
    await user.click(alpha);
    await user.click(screen.getByRole("checkbox", { name: "Select node beta" }));
    expect(document.body).not.toHaveTextContent(guessedPathPattern);

    await user.click(screen.getByRole("button", { name: "Update" }));

    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      id: 7,
      name: "Nightly",
      sourcePath: "/data/app",
      targetPath: "/srv/stored-policy-target",
      nodeIds: [1, 2],
    }));
  });

  it("does not claim that saving a template creates tasks or targets", async () => {
    const user = userEvent.setup();
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(
      <PolicyEditorDialog
        open
        onOpenChange={vi.fn()}
        onSave={onSave}
        editingPolicy={{ ...existingPolicy, isTemplate: true, nodeIds: [] }}
      />,
    );

    expect(screen.getByText("TEMPLATE_TARGET_GUIDANCE")).toBeInTheDocument();
    expect(screen.queryByText(/CREATE_TARGET_GUIDANCE|EDIT_TARGET_GUIDANCE/)).not.toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(guessedPathPattern);

    await user.click(screen.getByRole("button", { name: "Update" }));

    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      id: 7,
      targetPath: "/srv/stored-policy-target",
      nodeIds: [],
    }));
  });
  it("blocks an invalid visual schedule but accepts a raw server expression", async () => {
    const user = userEvent.setup();
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(<PolicyEditorDialog open onOpenChange={vi.fn()} onSave={onSave} />);
    await user.type(screen.getByLabelText("Policy Name"), "Scheduled");
    await user.type(screen.getByLabelText("Source Path"), "/data/app");
    await user.selectOptions(screen.getByLabelText("cron.executionFrequency"), "minutes");
    const interval = screen.getByLabelText("cron.minuteInterval");
    await user.clear(interval);
    await user.type(interval, "60");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).not.toHaveBeenCalled();
    expect(screen.getByLabelText("cron.executionFrequency")).toHaveFocus();
    await user.selectOptions(screen.getByLabelText("cron.executionFrequency"), "custom");
    await user.clear(screen.getByLabelText("cron.expression"));
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(screen.getByText("policyEditor.cronRequired")).toBeInTheDocument();
    expect(onSave).not.toHaveBeenCalled();
    await user.type(screen.getByLabelText("cron.expression"), "@daily");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ cron: "@daily" }));
  });

  it("keeps the default UTC cron expression and explains schedule time zone behavior", async () => {
    const user = userEvent.setup();
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(<PolicyEditorDialog open onOpenChange={vi.fn()} onSave={onSave} />);
    expect(screen.getByText("policyEditor.scheduleZoneHint")).toBeInTheDocument();
    await user.type(screen.getByLabelText("Policy Name"), "Default UTC");
    await user.type(screen.getByLabelText("Source Path"), "/data/app");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ cron: "0 */2 * * *" }));
  });

  it("points at a missing source path instead of ignoring the save", async () => {
    const user = userEvent.setup();
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(<PolicyEditorDialog open onOpenChange={vi.fn()} onSave={onSave} />);

    await user.click(screen.getByRole("button", { name: "Create" }));

    expect(onSave).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Source Path")).toHaveFocus();
    expect(screen.getByLabelText("Source Path")).toHaveAccessibleDescription("policyEditor.sourceRequired");
  });
});

describe("PolicyEditorDialog database scope", () => {
  const databasePolicy: PolicyRecord = {
    ...existingPolicy,
    appProfile: "mysql",
    appCredentialId: 4,
    backupScope: "",
  };
  const keep = "policyEditor.scope.keep";
  const databaseOnly = "policyEditor.scope.databaseOnly";
  const databaseAndFiles = "policyEditor.scope.databaseAndFiles";
  const directory = "policyEditor.scope.directory";
  const files = "policyEditor.scope.files";

  beforeEach(() => {
    vi.clearAllMocks();
    apiMocks.listEscalationPolicies.mockResolvedValue([]);
    apiMocks.getProfiles.mockResolvedValue([
      { id: "mysql", name: "MySQL", credentialType: "mysql" },
      { id: "postgres", name: "PostgreSQL", credentialType: "postgres" },
    ]);
    apiMocks.getCredentials.mockResolvedValue([{ id: 4, name: "main", type: "mysql" }]);
  });

  function renderEditor(editingPolicy?: PolicyRecord) {
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(
      <MemoryRouter>
        <PolicyEditorDialog open onOpenChange={vi.fn()} onSave={onSave} editingPolicy={editingPolicy} />
      </MemoryRouter>,
    );
    return onSave;
  }

  it("requires a database type and credential, not a path, for a whole service", async () => {
    const user = userEvent.setup();
    const onSave = renderEditor();
    expect(screen.getByRole("radio", { name: files })).toBeChecked();
    expect(screen.queryByRole("radio", { name: keep })).not.toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: databaseOnly }));
    await screen.findByRole("option", { name: "MySQL" });
    expect(document.querySelector("#policy-edit-source")).toBeNull();
    await user.type(screen.getByLabelText("Policy Name"), "Databases");

    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Select Profile")).toHaveFocus();
    await user.selectOptions(screen.getByLabelText("Select Profile"), "mysql");

    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Select Credential")).toHaveFocus();

    await user.selectOptions(screen.getByLabelText("Select Credential"), "4");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      appProfile: "mysql",
      appCredentialId: 4,
      backupScope: "database_only",
    }));
  });

  it("requires a directory for database and directory backups", async () => {
    const user = userEvent.setup();
    const onSave = renderEditor();
    await user.type(screen.getByLabelText("Policy Name"), "Both");
    await user.click(screen.getByRole("radio", { name: databaseAndFiles }));
    await screen.findByRole("option", { name: "MySQL" });
    await user.selectOptions(screen.getByLabelText("Select Profile"), "mysql");
    await user.selectOptions(screen.getByLabelText("Select Credential"), "4");

    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).not.toHaveBeenCalled();
    expect(screen.getByLabelText(directory)).toHaveFocus();

    await user.type(screen.getByLabelText(directory), "/srv/app");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      backupScope: "database_and_files",
      sourcePath: "/srv/app",
    }));
  });

  it("leaves an unspecified existing scope unspecified unless the user picks one", async () => {
    const user = userEvent.setup();
    const onSave = renderEditor(databasePolicy);

    expect(screen.getByRole("radio", { name: keep })).toBeChecked();
    await user.click(screen.getByRole("button", { name: "Update" }));

    const saved = onSave.mock.calls[0][0];
    expect(saved.backupScope).toBeUndefined();
    expect(saved.sourcePath).toBe("/data/app");
    expect(saved.appCredentialId).toBe(4);
  });

  it.each([
    ["an unspecified scope", ""],
    ["database and directory", "database_and_files"],
  ] as const)("does not let a policy in use switch from %s to database only", async (_label, backupScope) => {
    const user = userEvent.setup();
    const onSave = renderEditor({ ...databasePolicy, backupScope });

    expect(screen.getByRole("radio", { name: databaseOnly })).toBeDisabled();
    expect(screen.getByRole("group", { name: "policyEditor.scope.legend" }))
      .toHaveAccessibleDescription("policyEditor.scope.fixedFiles");
    await user.click(screen.getByRole("radio", { name: databaseOnly }));
    await user.click(screen.getByRole("button", { name: "Update" }));

    expect(onSave.mock.calls[0][0].backupScope).toBe(backupScope || undefined);
    expect(onSave.mock.calls[0][0].sourcePath).toBe("/data/app");
  });

  it("does not let a database-only policy in use add files or drop its database", async () => {
    renderEditor({ ...databasePolicy, backupScope: "database_only", sourcePath: "" });
    await screen.findByRole("option", { name: "MySQL" });

    expect(screen.getByRole("radio", { name: databaseOnly })).toBeChecked();
    expect(screen.getByRole("radio", { name: databaseAndFiles })).toBeDisabled();
    expect(screen.getByRole("radio", { name: files })).toBeDisabled();
    expect(screen.getByText("policyEditor.scope.fixedDatabaseOnly")).toBeInTheDocument();
  });

  it("warns that switching an unassigned policy to database only stops backing up its files", async () => {
    const user = userEvent.setup();
    renderEditor({ ...databasePolicy, nodeIds: [] });

    expect(screen.queryByText("policyEditor.scope.filesDropped")).not.toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: databaseOnly }));
    expect(screen.getByText("policyEditor.scope.filesDropped")).toBeInTheDocument();
  });

  it("keeps backing up the directory when a database is added to a files policy", async () => {
    const user = userEvent.setup();
    renderEditor(existingPolicy);
    expect(screen.getByRole("radio", { name: databaseOnly })).toBeDisabled();
    await user.click(screen.getByRole("radio", { name: databaseAndFiles }));

    expect(screen.getByLabelText(directory)).toHaveValue("/data/app");
  });

  it("clears the scope and asks for a path when the database is turned off", async () => {
    const user = userEvent.setup();
    const onSave = renderEditor({ ...databasePolicy, nodeIds: [], backupScope: "database_only", sourcePath: "" });
    await user.click(screen.getByRole("radio", { name: files }));

    await user.click(screen.getByRole("button", { name: "Update" }));
    expect(onSave).not.toHaveBeenCalled();

    await user.type(screen.getByLabelText("Source Path"), "/data/new");
    await user.click(screen.getByRole("button", { name: "Update" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      appProfile: "",
      appCredentialId: null,
      backupScope: "",
      sourcePath: "/data/new",
    }));
  });

  it("blocks an explicit scope until the overriding pre-hook is removed", async () => {
    const user = userEvent.setup();
    const onSave = renderEditor({ ...databasePolicy, preHook: "/usr/local/bin/dump" });

    expect(screen.getByText("policyEditor.preHookOverride.existing")).toBeInTheDocument();
    await user.click(screen.getByRole("radio", { name: databaseAndFiles }));
    await user.click(screen.getByRole("button", { name: "Update" }));
    expect(onSave).not.toHaveBeenCalled();

    const remove = screen.getByRole("button", { name: "policyEditor.preHookOverride.remove" });
    expect(remove).toHaveFocus();
    await user.click(remove);
    await user.click(screen.getByRole("button", { name: "Update" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      backupScope: "database_and_files",
      preHook: "",
    }));
  });

  it("sends an old single-file policy to its tasks and does not let the form change its source", async () => {
    const user = userEvent.setup();
    const source = "/tmp/xirang-mysql-backup.sql";
    const onSave = renderEditor({ ...databasePolicy, sourcePath: source, legacyExportSource: true });

    expect(screen.getByRole("link", { name: "policyEditor.legacySource.action" }))
      .toHaveAttribute("href", "/app/tasks?policyId=7");
    expect(screen.getByLabelText("Select Profile")).toBeDisabled();
    expect(screen.queryByRole("radio", { name: databaseOnly })).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Source Path"), "/changed");

    await user.click(screen.getByRole("button", { name: "Update" }));
    const saved = onSave.mock.calls[0][0];
    expect(saved.sourcePath).toBe(source);
    expect(saved.backupScope).toBeUndefined();
  });

  it("keeps the stored database settings visible when option lists fail to load", async () => {
    apiMocks.getProfiles.mockRejectedValue(new Error("offline"));
    apiMocks.getCredentials.mockRejectedValue(new Error("offline"));
    const user = userEvent.setup();
    const onSave = renderEditor({ ...databasePolicy, backupScope: "database_only", sourcePath: "" });

    expect(screen.getByLabelText("Select Profile")).toHaveValue("mysql");
    expect(screen.getByLabelText("Select Credential")).toHaveValue("4");
    await user.click(screen.getByRole("button", { name: "Update" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      appProfile: "mysql",
      appCredentialId: 4,
      backupScope: "database_only",
    }));
  });

  it("remembers each database type's credential and drops hidden choices from a files policy", async () => {
    const user = userEvent.setup();
    apiMocks.getCredentials.mockResolvedValue([
      { id: 4, name: "main", type: "mysql" },
      { id: 5, name: "pg", type: "postgres" },
    ]);
    const onSave = renderEditor();
    await user.type(screen.getByLabelText("Policy Name"), "Switching");
    await user.type(screen.getByLabelText("Source Path"), "/srv/app");
    await user.click(screen.getByRole("radio", { name: databaseOnly }));
    await screen.findByRole("option", { name: "MySQL" });
    await user.selectOptions(screen.getByLabelText("Select Profile"), "mysql");
    await user.selectOptions(screen.getByLabelText("Select Credential"), "4");
    await user.selectOptions(screen.getByLabelText("Select Profile"), "postgres");
    expect(screen.getByLabelText("Select Credential")).toHaveValue("");
    await user.selectOptions(screen.getByLabelText("Select Credential"), "5");
    await user.selectOptions(screen.getByLabelText("Select Profile"), "mysql");
    expect(screen.getByLabelText("Select Credential")).toHaveValue("4");

    await user.click(screen.getByRole("radio", { name: files }));
    expect(screen.getByLabelText("Source Path")).toHaveValue("/srv/app");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({
      appProfile: "", appCredentialId: null, backupScope: "", sourcePath: "/srv/app",
    }));
  });

  it("creates a matching credential beside the form and selects exactly the returned one", async () => {
    const user = userEvent.setup();
    const onSave = renderEditor();
    await user.type(screen.getByLabelText("Policy Name"), "Kept draft");
    await user.click(screen.getByRole("radio", { name: databaseOnly }));
    await screen.findByRole("option", { name: "PostgreSQL" });
    await user.selectOptions(screen.getByLabelText("Select Profile"), "postgres");

    const create = screen.getByRole("button", { name: "policyEditor.createCredential" });
    await user.click(create);
    expect(screen.getByRole("dialog", { name: "credential editor" })).toHaveAttribute("data-type", "postgres|postgres");
    await user.click(screen.getByRole("button", { name: "cancel credential" }));
    expect(screen.getByLabelText("Select Credential")).toHaveValue("");

    await user.click(create);
    await user.click(screen.getByRole("button", { name: "save credential" }));
    // Submitting the credential form must never submit the policy form.
    expect(onSave).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Select Credential")).toHaveValue("31");
    expect(screen.getByLabelText("Policy Name")).toHaveValue("Kept draft");

    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ appProfile: "postgres", appCredentialId: 31 }));
  });

  it("asks before closing an edited policy and closes an untouched one at once", async () => {
    const user = userEvent.setup();
    const onOpenChange = vi.fn();
    render(<PolicyEditorDialog open onOpenChange={onOpenChange} onSave={vi.fn()} editingPolicy={existingPolicy} />);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onOpenChange).toHaveBeenCalledTimes(1);

    await user.type(screen.getByLabelText("Policy Name"), " changed");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await user.click(await screen.findByRole("button", { name: "discardGuard.keep" }));
    expect(onOpenChange).toHaveBeenCalledTimes(1);
    expect(screen.getByLabelText("Policy Name")).toHaveValue("Nightly changed");

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await user.click(await screen.findByRole("button", { name: "discardGuard.discard" }));
    expect(onOpenChange).toHaveBeenCalledTimes(2);
    expect(onOpenChange).toHaveBeenLastCalledWith(false);
  });
});
