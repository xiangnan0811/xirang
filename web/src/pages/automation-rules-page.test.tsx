import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import i18n from "@/i18n";
import { bumpAuthSessionGeneration, clearAuthTransitionBarrier, rememberAuthIdentity, request } from "@/lib/api/core";
import type { AutomationRule } from "@/types/domain";
import { AutomationRulesPage } from "./automation-rules-page";

const mocks = vi.hoisted(() => ({
  auth: { token: "rules-test-token", role: "admin", authTransitioning: false },
  list: vi.fn(), listLogs: vi.fn(), create: vi.fn(), update: vi.fn(), delete: vi.fn(),
  confirm: vi.fn(), success: vi.fn(), error: vi.fn(),
  policies: { policies: [{ id: 7, name: "Nightly" }], refreshPolicies: vi.fn() },
  tasks: { tasks: [{ id: 5, name: "Offsite copy" }], refreshTasks: vi.fn() },
}));
vi.mock("@/context/policies-context.hooks", () => ({ usePoliciesContext: () => mocks.policies }));
vi.mock("@/context/tasks-context.hooks", () => ({ useTasksContext: () => mocks.tasks }));
vi.mock("@/context/auth-context.hooks", () => ({ useAuth: () => mocks.auth }));
vi.mock("@/hooks/use-confirm", () => ({ useConfirm: () => ({ confirm: mocks.confirm, dialog: null }) }));
vi.mock("@/lib/api/automation-rules", () => ({ createAutomationRulesApi: () => mocks }));
vi.mock("@/components/ui/toast-sonner", () => ({ toast: { success: mocks.success, error: mocks.error } }));

const rule: AutomationRule = {
  id: 4, name: "Policy guard", description: "Keep this description", eventType: "backup_failed",
  actionType: "pause_policy", enabled: true, eventFilter: {}, actionConfig: {},
  createdAt: "2026-04-01T12:00:00Z", updatedAt: "2026-04-01T12:00:00Z",
};
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((ok, fail) => { resolve = ok; reject = fail; });
  return { promise, resolve, reject };
}
function surface() { return <MemoryRouter><AutomationRulesPage /></MemoryRouter>; }
const rulesTable = (options?: { hidden?: boolean }) => within(screen.getByRole("table", options));
const rulesCards = () => within(screen.getByRole("list", { name: "Automation Rules" }));

beforeEach(async () => {
  await i18n.changeLanguage("en");
  clearAuthTransitionBarrier();
  bumpAuthSessionGeneration();
  mocks.auth = { token: "rules-test-token", role: "admin", authTransitioning: false };
  rememberAuthIdentity(mocks.auth.token, "admin");
  for (const mock of [mocks.list, mocks.listLogs, mocks.create, mocks.update, mocks.delete, mocks.confirm, mocks.success, mocks.error]) mock.mockReset();
  mocks.list.mockResolvedValue([rule]);
  mocks.listLogs.mockResolvedValue({ items: [], page: 1, pageSize: 30, total: 0 });
  mocks.confirm.mockResolvedValue(true);
});
afterEach(() => { vi.restoreAllMocks(); clearAuthTransitionBarrier(); rememberAuthIdentity(null, null); });

describe("automation rule states", () => {
  it("shows rules failure independently of history, and retries only the failed read", async () => {
    const user = userEvent.setup();
    mocks.list.mockRejectedValueOnce(new Error("sensitive details"));
    render(surface());
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load rules");
    expect(await screen.findByText("No execution records match these filters.")).toBeInTheDocument();
    expect(screen.queryByText("No automation rules")).not.toBeInTheDocument();
    expect(screen.queryByText(/sensitive details/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findAllByText("Policy guard")).toHaveLength(2);
    const rulesRegion = screen.getByRole("region", { name: "Automation Rules" });
    expect(rulesRegion).toHaveAttribute("tabindex", "0");
    expect(within(rulesRegion).getByRole("table")).toBeInTheDocument();
    expect(rulesTable().getByText("Policy guard")).toBeInTheDocument();
    expect(rulesCards().getByText("Policy guard")).toBeInTheDocument();
    expect(mocks.listLogs).toHaveBeenCalledTimes(1);
  });

  it("keeps rules available when history fails and retries history locally", async () => {
    const user = userEvent.setup();
    mocks.listLogs.mockRejectedValueOnce(new Error("sensitive history"));
    render(surface());
    expect(await screen.findAllByText("Policy guard")).toHaveLength(2);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load execution history");
    expect(screen.queryByText(/sensitive history/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("No execution records match these filters.")).toBeInTheDocument();
    expect(mocks.list).toHaveBeenCalledTimes(1);
  });

  it("ignores a pending rules result after the session changes", async () => {
    const pending = deferred<AutomationRule[]>();
    mocks.list.mockReturnValueOnce(pending.promise);
    render(surface());
    rememberAuthIdentity("different-token", "admin");
    act(() => { bumpAuthSessionGeneration(); });
    await act(async () => { pending.resolve([rule]); });
    expect(screen.queryByText("Policy guard")).not.toBeInTheDocument();
    expect(screen.queryByText("No automation rules")).not.toBeInTheDocument();
  });

  it("preserves a draft after an unconfirmed save and requires a fresh read before another write", async () => {
    const user = userEvent.setup();
    mocks.create.mockRejectedValueOnce(new Error("secret diagnostics"));
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(screen.getByRole("button", { name: "New Rule" }));
    const dialog = screen.getByRole("dialog");
    await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Draft rule");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Event Type" }), "backup_failed");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Action Type" }), "pause_policy");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1));
    expect(mocks.confirm).toHaveBeenCalledWith(expect.objectContaining({ description: expect.stringContaining("Draft rule") }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("could not be confirmed");
    expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue("Draft rule");
    expect(within(dialog).getByRole("button", { name: "Create" })).toBeDisabled();
    expect(mocks.error).toHaveBeenCalledWith(expect.stringContaining("could not be confirmed"));
    expect(mocks.error).not.toHaveBeenCalledWith(expect.stringContaining("secret diagnostics"));
    await user.click(within(dialog).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Create" })).toBeEnabled());
    expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue("Draft rule");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await user.click(screen.getByRole("button", { name: "Resume rule draft" }));
    expect(within(screen.getByRole("dialog")).getByRole("textbox", { name: "Name" })).toHaveValue("Draft rule");
    expect(mocks.create).toHaveBeenCalledTimes(1);
  });

  it.each([
    { status: 400, mode: "create", message: "The rule could not be saved. Check the fields and try again." },
    { status: 409, mode: "edit", message: "A rule with this name already exists." },
  ])("allows correction after an HTTP $status rejection during $mode", async ({ status, mode, message }) => {
    const user = userEvent.setup();
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(new Response(JSON.stringify({ code: status, message: "private server details" }), {
      status, headers: { "Content-Type": "application/json" },
    }));
    const write = mode === "create" ? mocks.create : mocks.update;
    write.mockImplementationOnce(() => request("/automation-rules", { method: "POST", body: {} }));
    write.mockResolvedValueOnce(rule);
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(
      mode === "create"
        ? screen.getByRole("button", { name: "New Rule" })
        : rulesTable().getByRole("button", { name: "Edit" }),
    );
    const dialog = screen.getByRole("dialog");
    const name = within(dialog).getByRole("textbox", { name: "Name" });
    if (mode === "create") {
      await user.type(name, "Draft rule");
      await user.selectOptions(within(dialog).getByRole("combobox", { name: "Event Type" }), "backup_failed");
      await user.selectOptions(within(dialog).getByRole("combobox", { name: "Action Type" }), "pause_policy");
    }
    const submit = within(dialog).getByRole("button", { name: mode === "create" ? "Create" : "Save" });
    await user.click(submit);
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(message);
    expect(name).toHaveValue(mode === "create" ? "Draft rule" : rule.name);
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(rulesTable({ hidden: true }).getByText("Policy guard")).toBeInTheDocument();
    expect(mocks.list).toHaveBeenCalledTimes(1);
    expect(submit).toBeEnabled();
    expect(screen.queryByText(/private server details/)).not.toBeInTheDocument();
    if (status === 409) expect(name).toHaveAttribute("aria-invalid", "true");
    await user.clear(name);
    await user.type(name, "Corrected rule");
    await user.click(submit);
    await waitFor(() => expect(write).toHaveBeenCalledTimes(2));
    expect(write.mock.calls[1].at(-1)).toEqual(expect.objectContaining({ name: "Corrected rule" }));
  });

  it("treats an error envelope in an HTTP success response as unconfirmed", async () => {
    const user = userEvent.setup();
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(new Response(JSON.stringify({ code: 409, message: "conflict" }), {
      status: 200, headers: { "Content-Type": "application/json" },
    }));
    mocks.update.mockImplementationOnce(() => request("/automation-rules/4", { method: "PUT", body: {} }));
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(rulesTable().getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("could not be confirmed");
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeDisabled();
  });

  it.each(["create", "edit"] as const)("requires discard confirmation before replacing an unconfirmed %s draft", async (mode) => {
    const user = userEvent.setup();
    (mode === "create" ? mocks.create : mocks.update).mockRejectedValueOnce(new Error("connection lost"));
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(
      mode === "create"
        ? screen.getByRole("button", { name: "New Rule" })
        : rulesTable().getByRole("button", { name: "Edit" }),
    );
    let dialog = screen.getByRole("dialog");
    const name = within(dialog).getByRole("textbox", { name: "Name" });
    await user.clear(name);
    await user.type(name, "Retained draft");
    if (mode === "create") {
      await user.selectOptions(within(dialog).getByRole("combobox", { name: "Event Type" }), "backup_failed");
      await user.selectOptions(within(dialog).getByRole("combobox", { name: "Action Type" }), "pause_policy");
    }
    await user.click(within(dialog).getByRole("button", { name: mode === "create" ? "Create" : "Save" }));
    await within(dialog).findByRole("alert");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findAllByText("Policy guard");

    mocks.confirm.mockResolvedValueOnce(false);
    await user.click(
      mode === "create"
        ? rulesTable().getByRole("button", { name: "Edit" })
        : screen.getByRole("button", { name: "New Rule" }),
    );
    expect(mocks.confirm).toHaveBeenLastCalledWith(expect.objectContaining({ title: "Discard rule draft?" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Resume rule draft" }));
    dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue("Retained draft");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

    mocks.confirm.mockResolvedValueOnce(true);
    await user.click(
      mode === "create"
        ? rulesTable().getByRole("button", { name: "Edit" })
        : screen.getByRole("button", { name: "New Rule" }),
    );
    dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("textbox", { name: "Name" })).toHaveValue(mode === "create" ? rule.name : "");
    expect(screen.queryByRole("button", { name: "Resume rule draft" })).not.toBeInTheDocument();
  });

  it("does not discard a draft if identity changes during discard confirmation", async () => {
    const user = userEvent.setup();
    mocks.update.mockRejectedValueOnce(new Error("connection lost"));
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(rulesTable().getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await within(dialog).findByRole("alert");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await screen.findAllByText("Policy guard");
    const pending = deferred<boolean>();
    mocks.confirm.mockReturnValueOnce(pending.promise);
    await user.click(screen.getByRole("button", { name: "New Rule" }));
    rememberAuthIdentity("different-token", "admin");
    await act(async () => { pending.resolve(true); });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Resume rule draft" })).toBeInTheDocument();
  });

  it("confirms a toggle, preserves its description, and prevents duplicate writes", async () => {
    const user = userEvent.setup();
    const pending = deferred<AutomationRule>();
    mocks.update.mockReturnValueOnce(pending.promise);
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(rulesTable().getByRole("switch", { name: "Disable" }));
    expect(mocks.confirm).toHaveBeenCalledWith(expect.objectContaining({ description: expect.stringContaining("Policy guard") }));
    expect(mocks.confirm).not.toHaveBeenCalledWith(expect.objectContaining({ tone: "destructive" }));
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1));
    expect(mocks.update).toHaveBeenCalledWith(mocks.auth.token, rule.id, expect.objectContaining({ enabled: false, description: rule.description }));
    expect(rulesTable().getByRole("switch", { name: "Disable" })).toBeDisabled();
    await act(async () => { pending.resolve(rule); });
    await waitFor(() => expect(mocks.list).toHaveBeenCalledTimes(2));
  });

  it("does not perform a confirmed write after the identity changes", async () => {
    const user = userEvent.setup();
    const pending = deferred<boolean>();
    mocks.confirm.mockReturnValueOnce(pending.promise);
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(rulesTable().getByRole("button", { name: "Delete" }));
    expect(mocks.confirm).toHaveBeenCalledWith(expect.objectContaining({ confirmText: "Delete", tone: "destructive" }));
    rememberAuthIdentity("different-token", "admin");
    act(() => { bumpAuthSessionGeneration(); });
    await act(async () => { pending.resolve(true); });
    expect(mocks.delete).not.toHaveBeenCalled();
    expect(mocks.success).not.toHaveBeenCalled();
    expect(mocks.error).not.toHaveBeenCalled();
  });

  it("renders mobile rule cards with filter/config summaries and destructive delete confirmation", async () => {
    const user = userEvent.setup();
    mocks.list.mockResolvedValueOnce([{
      ...rule,
      eventFilter: { policy_id: "7" },
      actionConfig: { policy_id: "7" },
    }]);
    mocks.delete.mockResolvedValueOnce(undefined);
    render(surface());
    await screen.findAllByText("Policy guard");
    const cards = rulesCards();
    expect(cards.getByText("Policy guard")).toBeInTheDocument();
    expect(cards.getByText("Keep this description")).toBeInTheDocument();
    expect(cards.getAllByText(/7/).length).toBeGreaterThanOrEqual(2);
    await user.click(cards.getByRole("button", { name: "Delete" }));
    expect(mocks.confirm).toHaveBeenCalledWith(expect.objectContaining({ confirmText: "Delete", tone: "destructive" }));
    await waitFor(() => expect(mocks.delete).toHaveBeenCalledWith(mocks.auth.token, rule.id));
  });

  it("states scope, fixed target and cross-policy effect on the card and in the enable confirmation", async () => {
    const user = userEvent.setup();
    mocks.list.mockResolvedValue([{ ...rule, enabled: false, eventFilter: { node_id: "3" }, actionConfig: { policy_id: "7" } }]);
    mocks.update.mockResolvedValue(rule);
    render(surface());
    await screen.findAllByText("Policy guard");
    const cards = rulesCards();
    expect(cards.getByText("Acts on “Backup Failed” events that match all of: Node ID = 3")).toBeInTheDocument();
    expect(cards.getByText(/fixed policy #7 \(Nightly\)\. Matching events from other policies also act on this target\./)).toBeInTheDocument();
    expect(cards.getByText(/This rule is disabled/)).toBeInTheDocument();
    // A rule that does nothing must not look healthy.
    expect(cards.getByText("Skip Next Policy Run")).toHaveAttribute("data-tone", "neutral");
    await user.click(cards.getByRole("switch", { name: "Enable" }));
    expect(mocks.confirm).toHaveBeenCalledTimes(1);
    expect(mocks.confirm.mock.calls[0][0].description).toMatch(/Node ID = 3.*Skips the policy's next run.*fixed policy #7 \(Nightly\).*other policies/);
  });

  it("previews every-event scope and dynamic targets while editing, and says them again before saving", async () => {
    const user = userEvent.setup();
    mocks.create.mockResolvedValue(rule);
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(screen.getByRole("button", { name: "New Rule" }));
    const dialog = screen.getByRole("dialog");
    await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "Dynamic");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Event Type" }), "backup_failed");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Action Type" }), "disable_policy");
    expect(within(dialog).getByText(/\{\{\.policy_id\}\} \{\{\.node_id\}\}/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "+ Add parameter" }));
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Parameter 1 name" }), "policy_id");
    await user.click(within(dialog).getByRole("textbox", { name: "Parameter 1 value" }));
    await user.paste("{{.PolicyID}}");
    const effect = within(within(dialog).getByRole("region", { name: "Scope and effect" }));
    expect(effect.getByText("“Backup Failed” events have no PolicyID field, so the action fails.")).toBeInTheDocument();
    await user.clear(within(dialog).getByRole("textbox", { name: "Parameter 1 value" }));
    await user.paste("{{.policy_id}}");
    expect(effect.getByText("Acts on every “Backup Failed” event")).toBeInTheDocument();
    expect(effect.getByText(/taken from the event field policy_id/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1));
    expect(mocks.confirm).toHaveBeenCalledTimes(1);
    expect(mocks.confirm.mock.calls[0][0].description).toContain("Acts on every “Backup Failed” event");
    expect(mocks.create.mock.calls[0][1]).toMatchObject({ eventFilter: {}, actionConfig: { policy_id: "{{.policy_id}}" } });
  });

  it("never turns an unreadable filter into an every-event filter unless the user rebuilds it", async () => {
    const user = userEvent.setup();
    const broken = { ...rule, eventFilter: {}, eventFilterRaw: "{broken" };
    mocks.list.mockResolvedValue([broken]);
    mocks.update.mockResolvedValue(rule);
    render(surface());
    await screen.findAllByText("Policy guard");
    expect(rulesCards().queryByText(/Acts on every/)).not.toBeInTheDocument();
    expect(rulesCards().getByText(/scope cannot be confirmed, and the rule may still trigger/)).toBeInTheDocument();
    expect(rulesCards().queryByText(/does not trigger/)).not.toBeInTheDocument();
    await user.click(rulesTable().getByRole("switch", { name: "Disable" }));
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1));
    expect(mocks.update.mock.calls[0][2]).toMatchObject({ eventFilterRaw: "{broken" });

    await waitFor(() => expect(rulesTable().getByRole("button", { name: "Edit" })).toBeEnabled());
    await user.click(rulesTable().getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByText("{broken")).toBeInTheDocument();
    expect(within(dialog).queryByText(/does not trigger/)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(2));
    expect(mocks.update.mock.calls[1][2]).toMatchObject({ eventFilterRaw: "{broken" });

    await waitFor(() => expect(rulesTable().getByRole("button", { name: "Edit" })).toBeEnabled());
    await user.click(rulesTable().getByRole("button", { name: "Edit" }));
    const again = screen.getByRole("dialog");
    await user.click(within(again).getByRole("button", { name: "Clear and set conditions again" }));
    expect(within(again).getByText("Acts on every “Backup Failed” event")).toBeInTheDocument();
  });

  it("keeps unknown conditions visible and refuses incomplete or duplicate ones instead of dropping them", async () => {
    const user = userEvent.setup();
    mocks.list.mockResolvedValue([{ ...rule, eventFilter: { legacy_field: "x" } }]);
    mocks.update.mockResolvedValue(rule);
    render(surface());
    await screen.findAllByText("Policy guard");
    await user.click(rulesTable().getByRole("button", { name: "Edit" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("combobox", { name: "Condition 1 field" })).toHaveValue("legacy_field");
    expect(within(dialog).getByText("“Backup Failed” events have no legacy_field field, so the rule does not trigger.")).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "+ Add condition" }));
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent("missing its field or expected value");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Condition 2 field" }), "node_id");
    await user.type(within(dialog).getByRole("textbox", { name: "Condition 2 expected value" }), "1");
    await user.click(within(dialog).getByRole("button", { name: "+ Add condition" }));
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Condition 3 field" }), "node_id");
    await user.type(within(dialog).getByRole("textbox", { name: "Condition 3 expected value" }), "2");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent("only one condition");
    expect(mocks.confirm).not.toHaveBeenCalled();
    await user.click(within(dialog).getAllByRole("button", { name: "Remove" })[2]);
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1));
    expect(mocks.update.mock.calls[0][2]).toMatchObject({ eventFilter: { legacy_field: "x", node_id: "1" } });
  });
});
