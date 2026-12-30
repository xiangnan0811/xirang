import { describe, expect, it, vi, beforeEach } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { SettingsResponse } from "@/lib/api/settings-api";
import { SystemTab } from "./settings-page.system";

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const settingsApiMock = vi.hoisted(() => ({
  getSettings: vi.fn(),
  getSecurityRiskSummary: vi.fn(),
  updateSettings: vi.fn(),
  resetSetting: vi.fn(),
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ token: "test-token" }),
}));

vi.mock("@/lib/api/settings-api", () => ({
  createSettingsApi: () => settingsApiMock,
}));

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, options?: Record<string, unknown>) => {
      if (typeof options?.count === "number") {
        return `${key}:${options.count}`;
      }
      if (key === "settings.system.securityRisk.summary") {
        return `summary:${String(options?.total)}:${String(options?.categories)}`;
      }
      if (key === "settings.system.securityRisk.generatedAt") {
        return `generated:${String(options?.time)}`;
      }
      if (typeof options?.defaultValue === "string") {
        return options.defaultValue;
      }
      return key;
    },
  }),
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

describe("SystemTab security risk summary", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    settingsApiMock.getSettings.mockResolvedValue({ definitions: [], values: {} });
    settingsApiMock.getSecurityRiskSummary.mockResolvedValue({
      generatedAt: "2026-05-18T00:00:00Z",
      summary: { totalRisks: 19, categories: 9 },
      items: [
        {
          code: "root_ssh_users",
          severity: "warning",
          title: "Root SSH users",
          description: "root nodes",
          count: 2,
          examples: ["node-a", "node-b"],
        },
        {
          code: "broad_scope_ssh_keys",
          severity: "warning",
          title: "Broad scope SSH keys",
          description: "broad keys",
          count: 1,
          examples: ["ops-key"],
        },
        {
          code: "privileged_users_without_totp",
          severity: "warning",
          title: "Privileged users without 2FA",
          description: "privileged accounts",
          count: 2,
          examples: ["admin（admin）", "operator（operator）"],
        },
        {
          code: "admin_recovery_posture",
          severity: "warning",
          title: "Admin recovery posture",
          description: "admin recovery posture",
          count: 1,
          examples: ["At least one 2FA admin lacks recovery-code evidence"],
        },
        {
          code: "audit_log_integrity_posture",
          severity: "critical",
          title: "Audit log integrity posture",
          description: "audit integrity posture",
          count: 2,
          examples: ["Audit log hash-chain gap detected"],
        },
        {
          code: "ssh_host_key_trust_posture",
          severity: "warning",
          title: "SSH host-key trust posture",
          description: "host-key posture",
          count: 1,
          examples: ["Strict host-key checking disabled"],
        },
        {
          code: "deployment_secret_posture",
          severity: "warning",
          title: "Deployment secret posture",
          description: "deployment secrets",
          count: 3,
          examples: ["Development mode enabled"],
        },
        {
          code: "backup_restore_posture",
          severity: "critical",
          title: "Backup restore posture",
          description: "backup recoverability",
          count: 5,
          examples: ["No successful backup evidence"],
        },
        {
          code: "weak_security_defaults",
          severity: "warning",
          title: "Weak defaults",
          description: "defaults",
          count: 2,
          examples: ["Metrics scraping endpoint lacks token protection", "JWT session lifetime is long"],
        },
      ],
    });
  });

  it("renders advisory risk cards without remediation links", async () => {
    render(<SystemTab />);

    await waitFor(() => {
      expect(screen.getByRole("heading", { name: "settings.system.securityRisk.title" })).toBeInTheDocument();
    });
    const riskSummaryTitle = screen.getByRole("heading", { name: "settings.system.securityRisk.title" });
    expect(settingsApiMock.getSecurityRiskSummary).toHaveBeenCalledWith("test-token");
    expect(screen.getByRole("heading", { name: "Root SSH users" })).toBeInTheDocument();
    expect(screen.getByText("node-a")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Broad scope SSH keys" })).toBeInTheDocument();
    expect(screen.getByText("ops-key")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Privileged users without 2FA" })).toBeInTheDocument();
    expect(screen.getByText("admin（admin）")).toBeInTheDocument();
    expect(screen.getByText("operator（operator）")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Admin recovery posture" })).toBeInTheDocument();
    expect(screen.getByText("At least one 2FA admin lacks recovery-code evidence")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Audit log integrity posture" })).toBeInTheDocument();
    expect(screen.getByText("Audit log hash-chain gap detected")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "SSH host-key trust posture" })).toBeInTheDocument();
    expect(screen.getByText("Strict host-key checking disabled")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Deployment secret posture" })).toBeInTheDocument();
    expect(screen.getByText("Development mode enabled")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Backup restore posture" })).toBeInTheDocument();
    expect(screen.getByText("No successful backup evidence")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Weak defaults" })).toBeInTheDocument();
    expect(screen.getByText("Metrics scraping endpoint lacks token protection")).toBeInTheDocument();
    expect(screen.getByText("JWT session lifetime is long")).toBeInTheDocument();
    const riskSummarySection = riskSummaryTitle.closest("section");
    expect(riskSummarySection).not.toBeNull();
    const riskSummary = within(riskSummarySection as HTMLElement);
    expect(riskSummary.getByText(/^summary:19:9 · generated:/)).toBeInTheDocument();
    const headings = riskSummary.getAllByRole("heading", { level: 4 }).map((heading) => heading.textContent);
    expect(headings).toEqual([
      "Backup restore posture",
      "Audit log integrity posture",
      "Deployment secret posture",
      "Root SSH users",
      "Privileged users without 2FA",
      "Weak defaults",
      "Broad scope SSH keys",
      "Admin recovery posture",
      "SSH host-key trust posture",
    ]);
    expect(riskSummary.queryByRole("link")).not.toBeInTheDocument();
    expect(riskSummary.queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "common.save" })).not.toBeInTheDocument();
  });

  it("shows Save when editable settings exist and uses semantic warning text contrast classes", async () => {
    settingsApiMock.getSettings.mockResolvedValue({
      definitions: [
        {
          key: "security.session_ttl",
          category: "security",
          description: "Session TTL",
          type: "string",
          requiresRestart: true,
        },
      ],
      values: {
        "security.session_ttl": { value: "24h", source: "env" },
      },
    });

    const { container } = render(<SystemTab />);

    expect(await screen.findByRole("button", { name: "common.save" })).toBeInTheDocument();
    expect(screen.getByText("settings.system.restart")).toBeInTheDocument();
    expect(screen.getByText("env")).toBeInTheDocument();
    expect(container.querySelector(".text-warning-foreground")).toBeNull();
  });

  it("shows settings load error with read-only retry while keeping security risk summary when settings fetch fails", async () => {
    settingsApiMock.getSettings
      .mockRejectedValueOnce(new Error("503 Service Unavailable"))
      .mockRejectedValueOnce(new Error("Still unavailable"))
      .mockResolvedValueOnce({
        definitions: [
          {
            key: "security.session_ttl",
            category: "security",
            description: "Session TTL",
            type: "string",
            requiresRestart: false,
          },
        ],
        values: {
          "security.session_ttl": { value: "24h", source: "default" },
        },
      });

    render(<SystemTab />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("settings.system.loadFailed");
    expect(alert).toHaveTextContent("503 Service Unavailable");

    expect(screen.getByRole("heading", { name: "settings.system.securityRisk.title" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Root SSH users" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "common.save" })).not.toBeInTheDocument();

    fireEvent.click(within(alert).getByRole("button", { name: "common.retry" }));
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent("Still unavailable");
    });
    expect(screen.queryByRole("button", { name: "common.save" })).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Root SSH users" })).toBeInTheDocument();

    const retryButton = within(screen.getByRole("alert")).getByRole("button", { name: "common.retry" });
    expect(retryButton).toBeEnabled();
    fireEvent.click(retryButton);

    expect(await screen.findByRole("button", { name: "common.save" })).toBeInTheDocument();
    expect(screen.getByLabelText("Session TTL")).toHaveValue("24h");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Root SSH users" })).toBeInTheDocument();

    expect(settingsApiMock.getSettings).toHaveBeenCalledTimes(3);
    expect(settingsApiMock.getSecurityRiskSummary).toHaveBeenCalledTimes(1);
    expect(settingsApiMock.updateSettings).not.toHaveBeenCalled();
    expect(settingsApiMock.resetSetting).not.toHaveBeenCalled();
  });

  it("locks fields, Save, and Reset across save, 503 refresh failure, and delayed retry without resending writes", async () => {
    const baseDefinitions: SettingsResponse["definitions"] = [
      {
        key: "security.session_ttl",
        envVar: "XIRANG_SESSION_TTL",
        codeDefault: "24h",
        category: "security",
        description: "Session TTL",
        type: "string",
        requiresRestart: false,
      },
      {
        key: "security.strict_mode",
        envVar: "XIRANG_STRICT_MODE",
        codeDefault: "false",
        category: "security",
        description: "Strict Mode",
        type: "bool",
        requiresRestart: false,
      },
    ];
    const saveDeferred = createDeferred<void>();
    const retryDeferred = createDeferred<SettingsResponse>();

    settingsApiMock.getSettings
      .mockResolvedValueOnce({
        definitions: baseDefinitions,
        values: {
          "security.session_ttl": { value: "24h", source: "db", updatedAt: null },
          "security.strict_mode": { value: "false", source: "default", updatedAt: null },
        },
      })
      .mockRejectedValueOnce(new Error("503 Service Unavailable"))
      .mockReturnValueOnce(retryDeferred.promise);
    settingsApiMock.updateSettings.mockReturnValueOnce(saveDeferred.promise);

    render(<SystemTab />);

    const ttlInput = await screen.findByLabelText("Session TTL");
    const strictSelect = screen.getByLabelText("Strict Mode");
    const resetButton = screen.getByRole("button", { name: "settings.system.reset" });
    const saveButton = screen.getByRole("button", { name: "common.save" });

    expect(ttlInput).toBeEnabled();
    expect(strictSelect).toBeEnabled();
    expect(resetButton).toBeEnabled();
    expect(saveButton).toBeEnabled();

    fireEvent.change(ttlInput, { target: { value: "48h" } });
    fireEvent.change(strictSelect, { target: { value: "true" } });
    fireEvent.click(saveButton);

    // Locked while save write + refresh is in progress
    expect(ttlInput).toBeDisabled();
    expect(strictSelect).toBeDisabled();
    expect(resetButton).toBeDisabled();
    expect(screen.getByRole("button", { name: "common.loading" })).toBeDisabled();

    await act(async () => {
      saveDeferred.resolve();
    });

    // Save succeeded, refresh failed with 503: retained settings stay locked until retry succeeds
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("settings.system.loadFailed");
    expect(alert).toHaveTextContent("503 Service Unavailable");
    expect(screen.getByText("settings.system.saved")).toBeInTheDocument();
    expect(ttlInput).toBeDisabled();
    expect(strictSelect).toBeDisabled();
    expect(resetButton).toBeDisabled();
    expect(screen.getByRole("button", { name: "common.save" })).toBeDisabled();

    const retryButton = within(alert).getByRole("button", { name: "common.retry" });
    expect(retryButton).toBeEnabled();

    // Start delayed read-only retry: retry button disables and deduplicates; controls stay locked
    fireEvent.click(retryButton);
    expect(retryButton).toBeDisabled();
    fireEvent.click(retryButton);
    expect(settingsApiMock.getSettings).toHaveBeenCalledTimes(3);
    expect(ttlInput).toBeDisabled();
    expect(strictSelect).toBeDisabled();
    expect(resetButton).toBeDisabled();
    expect(screen.getByRole("button", { name: "common.save" })).toBeDisabled();

    fireEvent.change(ttlInput, { target: { value: "99h" } });
    expect(ttlInput).toHaveValue("48h");

    // Delayed retry succeeds: controls re-enable with fresh server values and no extra write
    await act(async () => {
      retryDeferred.resolve({
        definitions: baseDefinitions,
        values: {
          "security.session_ttl": { value: "48h0m0s", source: "db", updatedAt: null },
          "security.strict_mode": { value: "true", source: "db", updatedAt: null },
        },
      });
    });

    await waitFor(() => {
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
    expect(ttlInput).toBeEnabled();
    expect(ttlInput).toHaveValue("48h0m0s");
    expect(strictSelect).toBeEnabled();
    expect(strictSelect).toHaveValue("true");
    expect(screen.getAllByRole("button", { name: "settings.system.reset" }).every((btn) => !btn.hasAttribute("disabled"))).toBe(true);
    expect(screen.getByRole("button", { name: "common.save" })).toBeEnabled();

    expect(settingsApiMock.updateSettings).toHaveBeenCalledTimes(1);
    expect(settingsApiMock.updateSettings).toHaveBeenCalledWith("test-token", {
      "security.session_ttl": "48h",
      "security.strict_mode": "true",
    });
    expect(settingsApiMock.resetSetting).not.toHaveBeenCalled();
  });

  it("locks fields, Save, and Reset during reset and post-reset 503 refresh until read retry succeeds", async () => {
    const definitions: SettingsResponse["definitions"] = [
      {
        key: "security.session_ttl",
        envVar: "XIRANG_SESSION_TTL",
        codeDefault: "24h",
        category: "security",
        description: "Session TTL",
        type: "string",
        requiresRestart: false,
      },
    ];
    const resetDeferred = createDeferred<void>();
    const retryDeferred = createDeferred<SettingsResponse>();

    settingsApiMock.getSettings
      .mockResolvedValueOnce({
        definitions,
        values: {
          "security.session_ttl": { value: "48h", source: "db", updatedAt: null },
        },
      })
      .mockRejectedValueOnce(new Error("503 Service Unavailable"))
      .mockReturnValueOnce(retryDeferred.promise);
    settingsApiMock.resetSetting.mockReturnValueOnce(resetDeferred.promise);

    render(<SystemTab />);

    const ttlInput = await screen.findByLabelText("Session TTL");
    const resetButton = screen.getByRole("button", { name: "settings.system.reset" });
    const saveButton = screen.getByRole("button", { name: "common.save" });

    fireEvent.click(resetButton);
    expect(ttlInput).toBeDisabled();
    expect(resetButton).toBeDisabled();
    expect(saveButton).toBeDisabled();

    await act(async () => {
      resetDeferred.resolve();
    });

    const alert = await screen.findByRole("alert");
    expect(ttlInput).toBeDisabled();
    expect(resetButton).toBeDisabled();
    expect(saveButton).toBeDisabled();

    const retryButton = within(alert).getByRole("button", { name: "common.retry" });
    expect(retryButton).toBeEnabled();
    fireEvent.click(retryButton);
    expect(retryButton).toBeDisabled();

    await act(async () => {
      retryDeferred.resolve({
        definitions,
        values: {
          "security.session_ttl": { value: "24h", source: "default", updatedAt: null },
        },
      });
    });

    await waitFor(() => {
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
    expect(ttlInput).toBeEnabled();
    expect(ttlInput).toHaveValue("24h");
    expect(screen.queryByRole("button", { name: "settings.system.reset" })).not.toBeInTheDocument();
    expect(saveButton).toBeEnabled();
    expect(settingsApiMock.resetSetting).toHaveBeenCalledTimes(1);
    expect(settingsApiMock.updateSettings).not.toHaveBeenCalled();
  });
});
