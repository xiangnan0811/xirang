import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import {
  beginAuthTransitionBarrier,
  bumpAuthSessionGeneration,
  clearAuthTransitionBarrier,
  isAuthTransitionActive,
  releaseAuthTransitionBarrier,
  rememberAuthIdentity,
} from "@/lib/api/core";
import { formatDateOnly } from "@/lib/date-utils";
import { SettingsPageEscalation } from "./settings-page.escalation";
import type { EscalationPolicy } from "@/types/domain";

type Role = "admin" | "operator" | "viewer";
type Identity = { token: string | null; role: Role | null };
type EditorProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCloseAutoFocus?: (event: { preventDefault(): void }) => void;
  policy?: EscalationPolicy;
  onSaved: (policy: EscalationPolicy) => void;
};

const { authStore, editor, toastMock, api, translationOverrides } = vi.hoisted(() => {
  let snapshot: Identity = { token: "token-a", role: "admin" };
  const listeners = new Set<() => void>();
  return {
    // Mirrors AuthProvider: Context consumers re-render when the identity changes.
    authStore: {
      get: () => snapshot,
      set(next: Identity) {
        snapshot = next;
        for (const listener of listeners) listener();
      },
      subscribe(listener: () => void) {
        listeners.add(listener);
        return () => {
          listeners.delete(listener);
        };
      },
    },
    editor: { current: null as EditorProps | null },
    toastMock: { error: vi.fn(), success: vi.fn() },
    api: { list: vi.fn(), update: vi.fn(), remove: vi.fn() },
    translationOverrides: {} as Record<string, string>,
  };
});

vi.mock("react-i18next", () => ({
  initReactI18next: { type: "3rdParty", init: vi.fn() },
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) => {
      if (key in translationOverrides) return translationOverrides[key];
      const map: Record<string, string> = {
        "escalation.tabTitle": "升级策略",
        "escalation.newButton": "新建策略",
        "escalation.empty.title": "还没有升级策略",
        "escalation.empty.hint": "创建策略以启用告警多级升级",
        "escalation.fields.name": "名称",
        "escalation.fields.minSeverity": "最低生效严重度",
        "escalation.fields.levels": "升级级别",
        "escalation.fields.enabled": "启用",
        "escalation.deleteConfirm": `确定要删除策略「${String(opts?.name ?? "")}」吗？`,
        "common.loading": "加载中...",
        "common.updatedAt": "更新时间",
        "common.actions": "操作",
        "common.enable": "启用",
        "common.edit": "编辑",
        "common.delete": "删除",
      };
      return map[key] ?? key;
    },
  }),
}));

// vi.mock factories are hoisted above static imports, so the module they need loads inside the factory.
vi.mock("@/context/auth-context.hooks", async () => {
  const { useSyncExternalStore } = await import("react");
  return { useAuth: () => useSyncExternalStore(authStore.subscribe, authStore.get) };
});

vi.mock("@/lib/api/escalation", () => ({
  createEscalationApi: () => ({
    listEscalationPolicies: api.list,
    updateEscalationPolicy: api.update,
    deleteEscalationPolicy: api.remove,
  }),
}));

// The real editor has its own identity guard; this stub exposes the onSaved the panel handed to it.
vi.mock("@/components/escalation-policy-editor", () => ({
  EscalationPolicyEditor: (props: EditorProps) => {
    editor.current = props;
    return props.open ? <div role="dialog">editor</div> : null;
  },
}));

vi.mock("@/components/ui/toast-sonner", () => ({ toast: toastMock }));

const confirmMock = vi.fn();
vi.mock("@/hooks/use-confirm", () => ({
  useConfirm: () => ({ confirm: confirmMock, dialog: null }),
}));

// ---- fixtures ----

const makePolicy = (overrides?: Partial<EscalationPolicy>): EscalationPolicy => ({
  id: 1,
  name: "策略A",
  description: "",
  minSeverity: "warning",
  enabled: true,
  levels: [{ delaySeconds: 0, integrationIds: [1], severityOverride: "", tags: [] }],
  createdAt: "2026-01-01T00:00:00Z",
  updatedAt: "2026-01-02T00:00:00Z",
  ...overrides,
});

type Deferred<T> = { promise: Promise<T>; resolve: (value: T) => void; reject: (error: unknown) => void };
// The ES2022 lib configured for web/ has no Promise.withResolvers.
function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

// AuthProvider order: advance the generation, then install Context and core identity together.
function signIn(token: string | null, role: Role | null) {
  act(() => {
    bumpAuthSessionGeneration();
    rememberAuthIdentity(token, role);
    authStore.set({ token, role });
  });
}

function downgrade(role: Role) {
  act(() => {
    rememberAuthIdentity("token-a", role);
    authStore.set({ token: "token-a", role });
  });
}

async function settle() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 20));
  });
}

const policyA = makePolicy({ id: 1, name: "策略A" });
const policyB = makePolicy({ id: 2, name: "身份B策略" });

/** Identity changes after which every pending completion must be discarded. */
const identityChanges: Array<[string, () => void]> = [
  ["logout", () => signIn(null, null)],
  ["downgrade to viewer", () => downgrade("viewer")],
  ["A→B→A", () => {
    signIn("token-b", "admin");
    signIn("token-a", "admin");
  }],
  ["same-token re-login", () => signIn("token-a", "admin")],
];

const escalationTable = () => within(screen.getByRole("table"));
const escalationCards = () => within(screen.getByRole("list", { name: "升级策略" }));

beforeEach(() => {
  if (isAuthTransitionActive()) clearAuthTransitionBarrier();
  vi.clearAllMocks();
  for (const key of Object.keys(translationOverrides)) delete translationOverrides[key];
  editor.current = null;
  rememberAuthIdentity("token-a", "admin");
  authStore.set({ token: "token-a", role: "admin" });
  confirmMock.mockResolvedValue(true);
  api.list.mockReset();
  api.update.mockReset();
  api.remove.mockReset();
  api.list.mockImplementation(async (token: string) => (token === "token-b" ? [policyB] : [policyA]));
});

afterEach(() => {
  if (isAuthTransitionActive()) clearAuthTransitionBarrier();
});

describe("SettingsPageEscalation", () => {
  it("renders list of policies (mock returns 2)", async () => {
    const p2 = makePolicy({ id: 2, name: "策略B", minSeverity: "critical" });
    api.list.mockResolvedValue([policyA, p2]);

    render(<SettingsPageEscalation />);

    expect(await screen.findAllByText("策略A")).toHaveLength(2);
    expect(escalationTable().getByText("策略A")).toBeInTheDocument();
    expect(escalationTable().getByText("策略B")).toBeInTheDocument();
    expect(escalationCards().getByText("策略A")).toBeInTheDocument();
    expect(escalationCards().getByText("策略B")).toBeInTheDocument();
    const expectedDate = formatDateOnly(policyA.updatedAt);
    expect(expectedDate).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    expect(escalationTable().getAllByText(expectedDate)).toHaveLength(2);
    expect(escalationCards().getAllByText(expectedDate)).toHaveLength(2);
    expect(escalationTable().getByText("警告")).toBeInTheDocument();
    expect(escalationTable().getByText("严重")).toBeInTheDocument();
    expect(escalationCards().getByText("警告")).toBeInTheDocument();
    expect(escalationCards().getByText("严重")).toBeInTheDocument();
    expect(escalationTable().queryByText("warning")).not.toBeInTheDocument();
    expect(escalationCards().queryByText("critical")).not.toBeInTheDocument();
    expect(api.list).toHaveBeenCalledWith("token-a", { signal: expect.any(AbortSignal) });
  });

  it("localizes info severity and preserves unknown severity verbatim in table and mobile cards", async () => {
    const infoPolicy = makePolicy({ id: 20, name: "策略信息", minSeverity: "info" });
    const unknownPolicy = makePolicy({
      id: 21,
      name: "策略未知",
      minSeverity: "custom_sev" as EscalationPolicy["minSeverity"],
    });
    api.list.mockResolvedValue([infoPolicy, unknownPolicy]);

    render(<SettingsPageEscalation />);

    expect(await screen.findAllByText("策略信息")).toHaveLength(2);
    expect(escalationTable().getByText("信息")).toBeInTheDocument();
    expect(escalationCards().getByText("信息")).toBeInTheDocument();
    expect(escalationTable().getByText("custom_sev")).toBeInTheDocument();
    expect(escalationCards().getByText("custom_sev")).toBeInTheDocument();
  });

  it("empty state shown when list empty", async () => {
    api.list.mockResolvedValue([]);

    render(<SettingsPageEscalation />);

    expect(await screen.findByText("还没有升级策略")).toBeInTheDocument();
    expect(screen.getByText("创建策略以启用告警多级升级")).toBeInTheDocument();
  });

  it("enable toggle calls updateEscalationPolicy with new enabled and applies the result", async () => {
    const policy = makePolicy({ id: 3, name: "策略C", enabled: true });
    api.list.mockResolvedValue([policy]);
    api.update.mockResolvedValue({ ...policy, enabled: false, name: "策略C已更新" });

    render(<SettingsPageEscalation />);
    await screen.findAllByLabelText("启用 策略C");
    fireEvent.click(escalationTable().getByLabelText("启用 策略C"));

    await waitFor(() => expect(api.update).toHaveBeenCalledOnce());
    expect(api.update).toHaveBeenCalledWith("token-a", 3, expect.objectContaining({ enabled: false }));
    expect(await escalationTable().findByText("策略C已更新")).toBeInTheDocument();
    expect(escalationCards().getByText("策略C已更新")).toBeInTheDocument();
    expect(toastMock.error).not.toHaveBeenCalled();
  });

  it("delete flow: click delete → confirm → deleteEscalationPolicy called → row removed", async () => {
    const policy = makePolicy({ id: 4, name: "策略D" });
    api.list.mockResolvedValue([policy]);
    api.remove.mockResolvedValue({ deleted: true });

    render(<SettingsPageEscalation />);
    await screen.findAllByLabelText("删除 策略D");
    fireEvent.click(escalationTable().getByLabelText("删除 策略D"));

    await waitFor(() => expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({ tone: "destructive" })));
    await waitFor(() => expect(api.remove).toHaveBeenCalledWith("token-a", 4));
    await waitFor(() => expect(screen.queryByText("策略D")).toBeNull());
  });

  it("applies a save from the current editor", async () => {
    render(<SettingsPageEscalation />);
    expect(await screen.findAllByText("策略A")).toHaveLength(2);
    fireEvent.click(escalationTable().getByLabelText("编辑 策略A"));
    expect(screen.getAllByRole("dialog")).toHaveLength(1);

    act(() => editor.current?.onSaved({ ...policyA, name: "策略A已保存" }));
    expect(escalationTable().getByText("策略A已保存")).toBeInTheDocument();
    expect(escalationCards().getByText("策略A已保存")).toBeInTheDocument();
    expect(screen.queryByText("策略A")).not.toBeInTheDocument();

    fireEvent.click(screen.getAllByRole("button", { name: /新建策略/ })[0]);
    act(() => editor.current?.onSaved(makePolicy({ id: 9, name: "新策略" })));
    expect(escalationTable().getByText("新策略")).toBeInTheDocument();
    expect(escalationCards().getByText("新策略")).toBeInTheDocument();
  });

  it.each(["operator", "viewer"] as const)("does not mount or read policies for %s", async (role) => {
    downgrade(role);
    render(<SettingsPageEscalation />);
    await settle();
    expect(screen.queryByText("升级策略")).not.toBeInTheDocument();
    expect(api.list).not.toHaveBeenCalled();
  });

  it("does not mount while Context and the core identity disagree", async () => {
    rememberAuthIdentity("token-b", "admin");
    render(<SettingsPageEscalation />);
    await settle();
    expect(screen.queryByText("升级策略")).not.toBeInTheDocument();
    expect(api.list).not.toHaveBeenCalled();
  });

  describe("identity boundary", () => {
    it.each(identityChanges)("aborts and ignores a pending list read after %s", async (_label, change) => {
      const pending = createDeferred<EscalationPolicy[]>();
      api.list.mockReturnValueOnce(pending.promise);
      render(<SettingsPageEscalation />);
      await waitFor(() => expect(api.list).toHaveBeenCalledTimes(1));
      const options: unknown = api.list.mock.calls[0]?.[1];
      const signal = options && typeof options === "object" && "signal" in options ? options.signal : null;
      if (!(signal instanceof AbortSignal)) throw new Error("list read was not abortable");

      change();
      expect(signal.aborted).toBe(true);
      await act(async () => pending.resolve([makePolicy({ id: 5, name: "旧身份策略" })]));
      await settle();
      expect(screen.queryByText("旧身份策略")).not.toBeInTheDocument();
      expect(toastMock.error).not.toHaveBeenCalled();
    });

    it("ignores a pending list failure after the identity changes", async () => {
      const pending = createDeferred<EscalationPolicy[]>();
      api.list.mockReturnValueOnce(pending.promise);
      render(<SettingsPageEscalation />);
      await waitFor(() => expect(api.list).toHaveBeenCalledTimes(1));

      signIn("token-b", "admin");
      expect(await screen.findAllByText("身份B策略")).toHaveLength(2);
      await act(async () => pending.reject(new Error("old list failed")));
      await settle();
      expect(toastMock.error).not.toHaveBeenCalled();
      expect(escalationTable().getByText("身份B策略")).toBeInTheDocument();
    });

    it.each(identityChanges)("drops a pending toggle success and failure after %s", async (_label, change) => {
      const success = createDeferred<EscalationPolicy>();
      api.update.mockReturnValueOnce(success.promise);
      render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("启用 策略A");
      fireEvent.click(escalationTable().getByLabelText("启用 策略A"));
      await waitFor(() => expect(api.update).toHaveBeenCalledTimes(1));

      change();
      await settle();
      const currentRows = screen.queryAllByRole("row").map((row) => row.textContent);
      await act(async () => success.resolve({ ...policyA, enabled: false, name: "旧回执策略" }));
      await settle();
      expect(screen.queryByText("旧回执策略")).not.toBeInTheDocument();
      expect(screen.queryAllByRole("row").map((row) => row.textContent)).toEqual(currentRows);
      expect(toastMock.error).not.toHaveBeenCalled();
      expect(api.update).toHaveBeenCalledTimes(1);
    });

    it("does not revert or toast the new list when an old toggle fails", async () => {
      const failure = createDeferred<EscalationPolicy>();
      api.update.mockReturnValueOnce(failure.promise);
      render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("启用 策略A");
      fireEvent.click(escalationTable().getByLabelText("启用 策略A"));
      await waitFor(() => expect(api.update).toHaveBeenCalledTimes(1));

      signIn("token-b", "admin");
      await screen.findAllByLabelText("启用 身份B策略");
      expect(escalationTable().getByLabelText("启用 身份B策略")).toHaveAttribute("aria-checked", "true");
      expect(escalationCards().getByLabelText("启用 身份B策略")).toHaveAttribute("aria-checked", "true");
      await act(async () => failure.reject(new Error("old toggle failed")));
      await settle();
      expect(toastMock.error).not.toHaveBeenCalled();
      expect(escalationTable().getByLabelText("启用 身份B策略")).toHaveAttribute("aria-checked", "true");
      expect(escalationTable().getByLabelText("启用 身份B策略")).not.toBeDisabled();
      expect(escalationCards().getByLabelText("启用 身份B策略")).toHaveAttribute("aria-checked", "true");
      expect(escalationCards().getByLabelText("启用 身份B策略")).not.toBeDisabled();
    });

    it.each(identityChanges)("does not delete when the confirm resolves after %s", async (_label, change) => {
      const confirmed = createDeferred<boolean>();
      confirmMock.mockReturnValueOnce(confirmed.promise);
      render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("删除 策略A");
      fireEvent.click(escalationTable().getByLabelText("删除 策略A"));
      await waitFor(() => expect(confirmMock).toHaveBeenCalledTimes(1));

      change();
      await act(async () => confirmed.resolve(true));
      await settle();
      expect(api.remove).not.toHaveBeenCalled();
      expect(toastMock.error).not.toHaveBeenCalled();
    });

    it("does not remove a row from the new list when an old delete completes", async () => {
      // Both identities can see a policy with the same id; the old receipt must not touch the new one.
      api.list.mockImplementation(async (token: string) => (token === "token-b" ? [{ ...policyB, id: 1 }] : [policyA]));
      const pending = createDeferred<{ deleted: boolean }>();
      api.remove.mockReturnValueOnce(pending.promise);
      render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("删除 策略A");
      fireEvent.click(escalationTable().getByLabelText("删除 策略A"));
      await waitFor(() => expect(api.remove).toHaveBeenCalledWith("token-a", 1));

      signIn("token-b", "admin");
      expect(await screen.findAllByText("身份B策略")).toHaveLength(2);
      await act(async () => pending.resolve({ deleted: true }));
      await settle();
      expect(escalationTable().getByText("身份B策略")).toBeInTheDocument();
      expect(escalationTable().getByLabelText("删除 身份B策略")).not.toBeDisabled();
      expect(escalationCards().getByLabelText("删除 身份B策略")).not.toBeDisabled();
      expect(toastMock.error).not.toHaveBeenCalled();
    });

    it("does not toast an old delete failure", async () => {
      const pending = createDeferred<{ deleted: boolean }>();
      api.remove.mockReturnValueOnce(pending.promise);
      render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("删除 策略A");
      fireEvent.click(escalationTable().getByLabelText("删除 策略A"));
      await waitFor(() => expect(api.remove).toHaveBeenCalledTimes(1));

      signIn("token-a", "admin");
      expect(await screen.findAllByText("策略A")).toHaveLength(2);
      await act(async () => pending.reject(new Error("old delete failed")));
      await settle();
      expect(toastMock.error).not.toHaveBeenCalled();
      expect(escalationTable().getByText("策略A")).toBeInTheDocument();
      expect(escalationTable().getByLabelText("删除 策略A")).not.toBeDisabled();
      expect(escalationCards().getByLabelText("删除 策略A")).not.toBeDisabled();
    });

    it.each(identityChanges)("ignores an old editor save after %s", async (_label, change) => {
      render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("编辑 策略A");
      fireEvent.click(escalationTable().getByLabelText("编辑 策略A"));
      const staleSaved = editor.current?.onSaved;
      expect(staleSaved).toBeTypeOf("function");

      change();
      await settle();
      act(() => staleSaved?.({ ...policyA, name: "旧编辑器结果" }));
      act(() => staleSaved?.(makePolicy({ id: 77, name: "旧编辑器新增" })));
      expect(screen.queryByText("旧编辑器结果")).not.toBeInTheDocument();
      expect(screen.queryByText("旧编辑器新增")).not.toBeInTheDocument();
      expect(toastMock.success).not.toHaveBeenCalled();
    });

    it("ignores a save from an editor that was closed and reopened for another policy", async () => {
      const second = makePolicy({ id: 2, name: "策略二" });
      api.list.mockResolvedValue([policyA, second]);
      render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("编辑 策略A");
      fireEvent.click(escalationTable().getByLabelText("编辑 策略A"));
      const staleSaved = editor.current?.onSaved;

      act(() => editor.current?.onOpenChange(false));
      fireEvent.click(escalationTable().getByLabelText("编辑 策略二"));
      act(() => staleSaved?.({ ...policyA, name: "关闭后旧结果" }));
      expect(screen.queryByText("关闭后旧结果")).not.toBeInTheDocument();

      act(() => editor.current?.onSaved({ ...second, name: "策略二已保存" }));
      expect(escalationTable().getByText("策略二已保存")).toBeInTheDocument();
      expect(escalationCards().getByText("策略二已保存")).toBeInTheDocument();
    });

    it("unmounts during an auth transition and remounts with a fresh read after release", async () => {
      const pending = createDeferred<EscalationPolicy>();
      api.update.mockReturnValueOnce(pending.promise);
      render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("编辑 策略A");
      fireEvent.click(escalationTable().getByLabelText("编辑 策略A"));
      const staleSaved = editor.current?.onSaved;
      fireEvent.click(escalationTable().getByLabelText("启用 策略A"));
      await waitFor(() => expect(api.update).toHaveBeenCalledTimes(1));

      let barrier = 0;
      act(() => {
        barrier = beginAuthTransitionBarrier();
      });
      expect(screen.queryByText("策略A")).not.toBeInTheDocument();
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      await act(async () => pending.resolve({ ...policyA, name: "屏障中回执" }));

      act(() => {
        releaseAuthTransitionBarrier(barrier);
      });
      expect(await screen.findAllByText("策略A")).toHaveLength(2);
      expect(api.list).toHaveBeenCalledTimes(2);
      act(() => staleSaved?.({ ...policyA, name: "屏障前编辑器" }));
      await settle();
      expect(screen.queryByText("屏障中回执")).not.toBeInTheDocument();
      expect(screen.queryByText("屏障前编辑器")).not.toBeInTheDocument();
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(toastMock.error).not.toHaveBeenCalled();
    });

    it("emits nothing when pending work settles after unmount", async () => {
      const toggle = createDeferred<EscalationPolicy>();
      const remove = createDeferred<{ deleted: boolean }>();
      api.update.mockReturnValueOnce(toggle.promise);
      api.remove.mockReturnValueOnce(remove.promise);
      const view = render(<SettingsPageEscalation />);
      await screen.findAllByLabelText("启用 策略A");
      fireEvent.click(escalationTable().getByLabelText("启用 策略A"));
      fireEvent.click(escalationTable().getByLabelText("删除 策略A"));
      await waitFor(() => expect(api.remove).toHaveBeenCalledTimes(1));

      view.unmount();
      await act(async () => {
        toggle.reject(new Error("late toggle"));
        remove.reject(new Error("late delete"));
      });
      await settle();
      expect(toastMock.error).not.toHaveBeenCalled();
      expect(toastMock.success).not.toHaveBeenCalled();
    });
  });

  describe("responsive mobile cards, localized headers, and keyboard-scrollable desktop table", () => {
    const atMobileBreakpoint = (element: Element) => element.closest(".hidden") === null;
    const atDesktopBreakpoint = (element: Element) => element.closest(".md\\:hidden") === null;
    let isVisible: (element: Element) => boolean = atDesktopBreakpoint;

    beforeEach(() => {
      isVisible = atDesktopBreakpoint;
      Object.defineProperty(HTMLElement.prototype, "checkVisibility", {
        configurable: true,
        value(this: HTMLElement) {
          return isVisible(this);
        },
      });
    });

    afterEach(() => {
      delete (HTMLElement.prototype as Partial<HTMLElement>).checkVisibility;
    });

    it("uses i18n for updatedAt/actions headers, aligns desktop columns, exposes keyboard scroll, and avoids duplicate IDs or dialogs", async () => {
      Object.assign(translationOverrides, {
        "escalation.tabTitle": "Escalation",
        "escalation.fields.name": "Name",
        "escalation.fields.minSeverity": "Min severity",
        "escalation.fields.levels": "Levels",
        "escalation.fields.enabled": "Enabled",
        "common.updatedAt": "Updated",
        "common.actions": "Actions",
        "common.enable": "Enable",
        "common.edit": "Edit",
        "common.delete": "Delete",
      });

      const { container } = render(<SettingsPageEscalation />);
      expect(await screen.findAllByText("策略A")).toHaveLength(2);

      // Localized headers and labels must not retain hardcoded Chinese strings.
      expect(screen.queryByText("更新时间")).not.toBeInTheDocument();
      expect(screen.queryByText("操作")).not.toBeInTheDocument();

      const list = screen.getByRole("list", { name: "Escalation" });
      const region = screen.getByRole("region", { name: "Escalation" });
      expect(list).toHaveClass("md:hidden");
      expect(region).toHaveClass("hidden", "md:block", "overflow-x-auto");
      expect(region).toHaveAttribute("tabindex", "0");
      region.focus();
      expect(region).toHaveFocus();

      // Visible DOM variants switch cleanly across the md breakpoint.
      expect(region.checkVisibility()).toBe(true);
      expect(list.checkVisibility()).toBe(false);
      isVisible = atMobileBreakpoint;
      expect(list.checkVisibility()).toBe(true);
      expect(region.checkVisibility()).toBe(false);
      isVisible = atDesktopBreakpoint;

      // Desktop column headers use i18n and align with body cells.
      const table = within(region).getByRole("table");
      const headers = Array.from(table.querySelectorAll<HTMLTableCellElement>("thead th"));
      const cells = Array.from(table.querySelectorAll<HTMLTableCellElement>("tbody tr:first-child td"));
      expect(headers.map((th) => th.textContent)).toEqual([
        "Name",
        "Min severity",
        "Levels",
        "Enabled",
        "Updated",
        "Actions",
      ]);
      const expectedAlign = ["text-left", "text-left", "text-right", "text-center", "text-left", "text-right"];
      headers.forEach((th, index) => {
        expect(th).toHaveAttribute("scope", "col");
        expect(th).toHaveClass(expectedAlign[index]);
        expect(cells[index]).toHaveClass(expectedAlign[index]);
      });
      expect(cells[2]).toHaveClass("tabular-nums");
      expect(cells[4]).toHaveClass("tabular-nums");

      // Zero duplicate IDs across both mounted variants.
      const ids = Array.from(container.querySelectorAll("[id]")).map((el) => el.id);
      expect(new Set(ids).size).toBe(ids.length);

      // Mobile card actions operate with localized labels and a single editor dialog.
      const cards = within(list);
      expect(cards.getByText("Updated")).toBeInTheDocument();
      fireEvent.click(cards.getByLabelText("Edit 策略A"));
      expect(screen.getAllByRole("dialog")).toHaveLength(1);

      // Closing after switching breakpoint restores focus to the visible desktop peer edit button.
      isVisible = atDesktopBreakpoint;
      const desktopEdit = within(table).getByLabelText("Edit 策略A");
      const preventDefault = vi.fn();
      act(() => editor.current?.onCloseAutoFocus?.({ preventDefault }));
      expect(preventDefault).toHaveBeenCalledTimes(1);
      expect(desktopEdit).toHaveFocus();
    });
  });
});
