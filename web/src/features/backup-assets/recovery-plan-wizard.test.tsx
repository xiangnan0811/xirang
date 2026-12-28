import { act, fireEvent, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";

import { server } from "@/test/mocks/server";

import type { BackupRecoveryApi, RecoveryJob, RecoveryPlan, RecoveryPreflight } from "@/lib/api/backup-recovery-api";
import { ApiError } from "@/lib/api/core";
import type { BackupRecoveryState } from "./use-backup-recovery";

import { renderBackupSurface as render } from "./__tests__/test-utils";
import { RecoveryPlanWizard } from "./recovery-plan-wizard";
import { useBackupRecovery } from "./use-backup-recovery";

const plan: RecoveryPlan = {
  id: "1".repeat(32), state: "draft", revision: "2", repositoryId: "3".repeat(32),
  recoveryPointId: "4".repeat(32), targetMode: "in_place", targetNodeId: 9,
  targetRootId: "safe-root", conflictPolicy: "exact_mirror", securityDecision: "block",
  estimatedItems: 2, estimatedBytes: 20, createdAt: "2026-08-16T12:00:00Z", updatedAt: "2026-08-16T12:00:00Z",
};

const preflight: RecoveryPreflight = {
  planId: plan.id, persisted: true, planRevision: "2", eligible: false, preferred: false,
  reasons: ["security_blocked"], preflightId: "5".repeat(32), targetMode: "in_place",
  conflictPolicy: "exact_mirror",
  impact: { createCount: 1, overwriteCount: 1, skipCount: 0, deleteCount: 2, estimatedItems: 4, estimatedBytes: 20 },
  security: { decision: "block", findingCount: 1, overridableCategories: [] },
  observedAt: "2026-08-16T12:00:00Z", expiresAt: "2026-08-16T12:05:00Z",
};

function recoveryState(overrides: Partial<BackupRecoveryState> = {}): BackupRecoveryState {
  return {
    phase: "target",
    selection: [{ recoveryPointId: plan.recoveryPointId, entryId: "6".repeat(64) }],
    source: { repositoryId: plan.repositoryId, catalogGenerationId: "7".repeat(32) },
    target: null,
    plan: null,
    preflight: null,
    writeGrant: null,
    job: null,
    itemPage: null,
    resultPage: null,
    ticket: null,
    error: null,
    announcement: null,
    ...overrides,
  };
}

function controller(state: BackupRecoveryState) {
  return {
    state,
    open: vi.fn(),
    setTarget: vi.fn(),
    createPlan: vi.fn().mockResolvedValue(undefined),
    runPreflight: vi.fn().mockResolvedValue(undefined),
    retirePlanForRecheck: vi.fn().mockResolvedValue(undefined),
    beginReplacement: vi.fn(),
    overrideSecurity: vi.fn().mockResolvedValue(undefined),
    authorizeWrite: vi.fn().mockResolvedValue(undefined),
    execute: vi.fn().mockResolvedValue(undefined),
    checkSubmission: vi.fn(),
    authorizeExactMirrorDelete: vi.fn().mockResolvedValue(undefined),
    loadJobItems: vi.fn().mockResolvedValue(undefined),
    loadJobResults: vi.fn().mockResolvedValue(undefined),
    retainResults: vi.fn().mockResolvedValue(undefined),
    downloadResult: vi.fn().mockResolvedValue(undefined),
    cleanupResults: vi.fn().mockResolvedValue(undefined),
    cancelRecovery: vi.fn().mockResolvedValue(undefined),
    dismiss: vi.fn(),
  };
}

function recoveryApi(overrides: Partial<BackupRecoveryApi> = {}): BackupRecoveryApi {
  return {
    createPlan: vi.fn(),
    getPlan: vi.fn(),
    getControlledJob: vi.fn().mockResolvedValue({ status: "available", value: { planId: plan.id, jobId: null } }),
    preflight: vi.fn(),
    overrideSecurity: vi.fn(),
    authorizeWrite: vi.fn(),
    execute: vi.fn(),
    getJob: vi.fn(),
    authorizeExactMirrorDelete: vi.fn(),
    getJobItems: vi.fn(),
    getJobResults: vi.fn(),
    cancelPlan: vi.fn(),
    cancelJob: vi.fn(),
    retainResults: vi.fn(),
    issueResultDownloadTicket: vi.fn(),
    cleanupResults: vi.fn(),
    ...overrides,
  };
}

function pausedJob(): RecoveryJob {
  return {
    id: "8".repeat(32), planId: plan.id, outcome: "running", revision: "4",
    targetMode: "in_place", targetNodeId: 9, targetRootId: "safe-root",
    estimatedItems: 4, estimatedBytes: 20,
    progress: { totalItems: 4, completedItems: 2, succeededItems: 2, skippedItems: 0, failedItems: 0, bytesWritten: 10 },
    failureCategory: null,
    deleteCheckpoint: {
      id: "9".repeat(32), attemptId: "a".repeat(32), expectedPlanRevision: "4",
      status: "awaiting_authorization", expiresAt: "2026-08-16T12:05:00Z",
    },
    resultSet: null, plaintextDeadline: null, guidedReadiness: null,
    createdAt: "2026-08-16T12:00:00Z", updatedAt: "2026-08-16T12:01:00Z",
  };
}

const NODES_URL = "/api/v1/nodes";
const ROOTS_URL = "/api/v1/settings/backup-assets/recovery/target-roots";

interface TargetOptionsFixture {
  nodes?: unknown[];
  roots?: Record<number, unknown>;
  rootsResolver?: (nodeId: number, request: Request) => Promise<Response> | Response;
}

function rootList(nodeId: number, items: Array<[string, string]>) {
  return {
    schema_version: 1,
    items: items.map(([rootId, label]) => ({ node_id: nodeId, root_id: rootId, safe_label: label })),
  };
}

/** Serves the existing node list and target-root registry; records each read the chooser makes. */
function serveTargetOptions({
  nodes = [
    { id: 9, name: "nas-east", host: "10.0.0.9" },
    { id: 12, name: "app-west", host: "10.0.0.12" },
    { id: 15, name: "retired", host: "10.0.0.15", archived: true },
  ],
  roots = { 9: rootList(9, [["safe-root", "Restore staging"]]), 12: rootList(12, [["west-root", "West restore area"]]) },
  rootsResolver,
}: TargetOptionsFixture = {}) {
  const calls: string[] = [];
  server.use(
    http.get(NODES_URL, () => {
      calls.push("nodes");
      return HttpResponse.json({ code: 0, message: "ok", data: nodes });
    }),
    http.get(ROOTS_URL, ({ request }) => {
      const nodeId = Number(new URL(request.url).searchParams.get("node_id"));
      calls.push(`roots:${nodeId}`);
      if (rootsResolver) return rootsResolver(nodeId, request);
      return HttpResponse.json({ code: 0, message: "ok", data: roots[nodeId] ?? rootList(nodeId, []) });
    }),
  );
  return calls;
}

const NODE_LABEL = /Target node|目标节点/;
const ROOT_LABEL = /Restore destination|恢复位置/;

async function chooseTarget(user: UserEvent, nodeName: string, rootLabel: string) {
  await screen.findByRole("option", { name: nodeName });
  await user.selectOptions(screen.getByLabelText(NODE_LABEL), nodeName);
  await screen.findByRole("option", { name: rootLabel });
  await user.selectOptions(screen.getByLabelText(ROOT_LABEL), rootLabel);
}

describe("RecoveryPlanWizard", () => {
  it("renders the Admin transport action for an exact Recovery result ticket denial", () => {
    const recovery = controller(recoveryState({ phase: "error", error: "secure_transport_required" }));
    const rendered = render(<RecoveryPlanWizard open recovery={recovery} authRole="admin" onOpenChange={vi.fn()} />);

    expect(screen.getByRole("link", { name: /content transport|内容传输/i })).toHaveAttribute(
      "href", "/app/backups/overview#backup-assets-content-transport",
    );
    expect(rendered.container.textContent).not.toContain("private/recovery/result");
  });

  it("moves focus to the recovery error instead of a missing phase heading", async () => {
    const recovery = controller(recoveryState({ phase: "error", error: "unavailable" }));
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    await waitFor(() => expect(screen.getByTestId("recovery-error")).toHaveFocus());
    expect(screen.getByRole("alert")).toHaveTextContent(/temporarily unavailable|暂时不可用/);
  });
  it("chooses a node by name and a registered destination by label, then advances only through controller actions", async () => {
    const user = userEvent.setup();
    const calls = serveTargetOptions();
    const recovery = controller(recoveryState());
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    expect(screen.getByRole("dialog")).toHaveAttribute("aria-describedby");
    expect(screen.queryByRole("spinbutton")).not.toBeInTheDocument();
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
    const create = screen.getByRole("button", { name: /Create recovery plan|创建恢复计划/ });
    expect(create).toBeDisabled();

    const nodeSelect = screen.getByLabelText(NODE_LABEL);
    await screen.findByRole("option", { name: "nas-east" });
    expect(within(nodeSelect).queryByRole("option", { name: "retired" })).not.toBeInTheDocument();
    expect(screen.getByLabelText(ROOT_LABEL)).toBeDisabled();
    expect(calls).toEqual(["nodes"]);

    await chooseTarget(user, "nas-east", "Restore staging");
    expect(calls).toEqual(["nodes", "roots:9"]);
    expect(screen.getByLabelText(ROOT_LABEL)).toHaveAccessibleDescription(/checked in preflight|预检时检查/);
    expect(document.body).not.toHaveTextContent(/online|writable|在线|可写/i);
    await user.selectOptions(screen.getByLabelText(/Target mode|目标模式/), "isolated");
    await user.selectOptions(screen.getByLabelText(/Conflict policy|冲突策略/), "fail_on_conflict");
    await user.click(create);

    expect(recovery.setTarget).toHaveBeenCalledWith({
      targetMode: "isolated", targetNodeId: 9, targetRootId: "safe-root", conflictPolicy: "fail_on_conflict",
    });
    expect(recovery.createPlan).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId("recovery-announcement")).toHaveAttribute("aria-live", "polite");
  });

  it("freezes the chosen target fields while creating a plan", async () => {
    const user = userEvent.setup();
    serveTargetOptions();
    const recovery = controller(recoveryState());
    const rendered = render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    await chooseTarget(user, "nas-east", "Restore staging");

    recovery.state = recoveryState({ phase: "creating" });
    rendered.rerender(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    for (const label of [/Target mode|目标模式/, NODE_LABEL, ROOT_LABEL, /Conflict policy|冲突策略/]) {
      expect(screen.getByLabelText(label)).toBeDisabled();
    }
    expect(screen.getByLabelText(ROOT_LABEL)).toHaveValue("safe-root");
  });

  it("requires an extra confirmation before creating an in-place recovery plan", async () => {
    const user = userEvent.setup();
    serveTargetOptions();
    const recovery = controller(recoveryState());
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    await user.selectOptions(screen.getByLabelText(/Target mode|目标模式/), "in_place");
    await chooseTarget(user, "nas-east", "Restore staging");
    await user.click(screen.getByRole("button", { name: /Create recovery plan|创建恢复计划/ }));

    expect(recovery.createPlan).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: /Confirm in-place plan|确认创建原位计划/ }));
    expect(recovery.setTarget).toHaveBeenCalledWith({
      targetMode: "in_place", targetNodeId: 9, targetRootId: "safe-root", conflictPolicy: "fail_on_conflict",
    });
    expect(recovery.createPlan).toHaveBeenCalledTimes(1);
  });

  it("discards a slower destination list once a different node is chosen", async () => {
    const user = userEvent.setup();
    let releaseFirst!: () => void;
    const firstGate = new Promise<void>((resolve) => { releaseFirst = resolve; });
    let firstSignal: AbortSignal | null = null;
    serveTargetOptions({
      rootsResolver: async (nodeId, request) => {
        if (nodeId === 9) {
          firstSignal = request.signal;
          await firstGate;
          return HttpResponse.json({ code: 0, message: "ok", data: rootList(9, [["safe-root", "Restore staging"]]) });
        }
        return HttpResponse.json({ code: 0, message: "ok", data: rootList(12, [["west-root", "West restore area"]]) });
      },
    });
    const recovery = controller(recoveryState());
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    await screen.findByRole("option", { name: "nas-east" });
    await user.selectOptions(screen.getByLabelText(NODE_LABEL), "nas-east");
    expect(await screen.findByRole("option", { name: /Loading registered destinations|正在加载已登记的恢复位置/ })).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText(NODE_LABEL), "app-west");
    await screen.findByRole("option", { name: "West restore area" });
    expect(firstSignal!.aborted).toBe(true);

    await act(async () => { releaseFirst(); await firstGate; });
    const rootSelect = screen.getByLabelText(ROOT_LABEL);
    expect(within(rootSelect).queryByRole("option", { name: "Restore staging" })).not.toBeInTheDocument();
    await user.selectOptions(rootSelect, "West restore area");
    await user.click(screen.getByRole("button", { name: /Create recovery plan|创建恢复计划/ }));
    expect(recovery.setTarget).toHaveBeenCalledWith(expect.objectContaining({ targetNodeId: 12, targetRootId: "west-root" }));
  });

  it("requires freshly loaded destinations when returning to an earlier node", async () => {
    const user = userEvent.setup();
    let previousReads = 0;
    let releaseReload!: () => void;
    const reload = new Promise<void>((resolve) => { releaseReload = resolve; });
    serveTargetOptions({
      rootsResolver: async (nodeId) => {
        if (nodeId !== 9) {
          await reload;
          return HttpResponse.json({ code: 0, data: rootList(12, []) });
        }
        if (++previousReads === 1) {
          return HttpResponse.json({ code: 0, data: rootList(9, [["safe-root", "Previous destination"]]) });
        }
        await reload;
        return HttpResponse.json({ code: 0, data: rootList(9, [["safe-root", "Current destination"]]) });
      },
    });
    const recovery = controller(recoveryState());
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    try {
      await chooseTarget(user, "nas-east", "Previous destination");
      const node = screen.getByLabelText(NODE_LABEL);
      await user.selectOptions(node, "app-west");
      await user.selectOptions(node, "nas-east");
      const root = screen.getByLabelText(ROOT_LABEL);
      expect(root).toBeDisabled();
      expect(within(root).queryByRole("option", { name: "Previous destination" })).not.toBeInTheDocument();
      expect(recovery.createPlan).not.toHaveBeenCalled();
    } finally {
      releaseReload();
    }
    expect(await screen.findByRole("option", { name: "Current destination" })).toBeInTheDocument();
  });

  it("explains a node without registered destinations and recovers a failed list through retry", async () => {
    const user = userEvent.setup();
    let attempts = 0;
    serveTargetOptions({
      rootsResolver: (nodeId) => {
        if (nodeId === 9) return HttpResponse.json({ code: 0, message: "ok", data: rootList(9, []) });
        attempts += 1;
        return attempts === 1
          ? HttpResponse.json({ code: 503, message: "unavailable" }, { status: 503 })
          : HttpResponse.json({ code: 0, message: "ok", data: rootList(12, [["west-root", "West restore area"]]) });
      },
    });
    const recovery = controller(recoveryState());
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    await screen.findByRole("option", { name: "nas-east" });
    await user.selectOptions(screen.getByLabelText(NODE_LABEL), "nas-east");
    // States what the node lacks without a detour to a path restore this repository cannot use or to an administrator.
    const empty = await screen.findByText(/no configured restore destinations|没有已配置的恢复位置/);
    expect(empty).not.toHaveTextContent(/Restore this version|恢复此版本|administrator|管理员/);
    expect(screen.getByLabelText(ROOT_LABEL)).toBeDisabled();
    expect(screen.getByRole("button", { name: /Create recovery plan|创建恢复计划/ })).toBeDisabled();

    await user.selectOptions(screen.getByLabelText(NODE_LABEL), "app-west");
    expect(await screen.findByRole("alert")).toHaveTextContent(/Could not load restore destinations|无法加载此节点的恢复位置/);
    await user.click(screen.getByRole("button", { name: /^(Retry|重试)$/ }));
    await screen.findByRole("option", { name: "West restore area" });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(recovery.createPlan).not.toHaveBeenCalled();
  });

  it("rejects a destination list that is not scoped to the chosen node", async () => {
    const user = userEvent.setup();
    serveTargetOptions({ roots: { 9: rootList(12, [["west-root", "West restore area"]]) } });
    render(<RecoveryPlanWizard open recovery={controller(recoveryState())} onOpenChange={vi.fn()} />);

    await screen.findByRole("option", { name: "nas-east" });
    await user.selectOptions(screen.getByLabelText(NODE_LABEL), "nas-east");
    expect(await screen.findByRole("alert")).toHaveTextContent(/Could not load restore destinations|无法加载此节点的恢复位置/);
    expect(screen.queryByRole("option", { name: "West restore area" })).not.toBeInTheDocument();
  });

  it("reports a node list failure with retry and an inactive node separately", async () => {
    const user = userEvent.setup();
    let nodeAttempts = 0;
    server.use(
      http.get(NODES_URL, () => {
        nodeAttempts += 1;
        return nodeAttempts === 1
          ? HttpResponse.json({ code: 500, message: "boom" }, { status: 500 })
          : HttpResponse.json({ code: 0, message: "ok", data: [{ id: 9, name: "nas-east", host: "10.0.0.9" }] });
      }),
      http.get(ROOTS_URL, () => HttpResponse.json({ code: 404, message: "missing" }, { status: 404 })),
    );
    render(<RecoveryPlanWizard open recovery={controller(recoveryState())} onOpenChange={vi.fn()} />);

    expect(await screen.findByRole("alert")).toHaveTextContent(/Could not load nodes|无法加载节点/);
    expect(screen.getByLabelText(NODE_LABEL)).toBeDisabled();
    await user.click(screen.getByRole("button", { name: /^(Retry|重试)$/ }));
    await screen.findByRole("option", { name: "nas-east" });
    await user.selectOptions(screen.getByLabelText(NODE_LABEL), "nas-east");
    expect(await screen.findByRole("alert")).toHaveTextContent(/not available for recovery|不可用于恢复/);
  });

  it.each([
    ["an auth transition", { authTransitioning: true }],
    ["a non-admin role", { role: "operator" as const }],
    ["no session token", { token: null }],
  ])("does not read target options during %s", async (_label, auth) => {
    const calls = serveTargetOptions();
    render(<RecoveryPlanWizard open recovery={controller(recoveryState())} onOpenChange={vi.fn()} />, auth);

    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
    expect(calls).toEqual([]);
    expect(screen.getByLabelText(NODE_LABEL)).toBeDisabled();
    expect(screen.getByRole("button", { name: /Create recovery plan|创建恢复计划/ })).toBeDisabled();
  });

  it("aborts pending target reads when the wizard closes", async () => {
    let nodesSignal: AbortSignal | null = null;
    server.use(http.get(NODES_URL, async ({ request }) => {
      nodesSignal = request.signal;
      await new Promise(() => undefined);
      return HttpResponse.json({ code: 0, message: "ok", data: [] });
    }));
    const recovery = controller(recoveryState());
    const rendered = render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    await waitFor(() => expect(nodesSignal).not.toBeNull());

    rendered.rerender(<RecoveryPlanWizard open={false} recovery={recovery} onOpenChange={vi.fn()} />);
    await waitFor(() => expect(nodesSignal!.aborted).toBe(true));
  });

  it("describes a hydrated plan or job by its persisted total and never probes target options", async () => {
    const calls = serveTargetOptions();
    const recovery = controller(recoveryState({ phase: "closed", selection: [] }));
    const rendered = render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    const dialog = screen.getByRole("dialog");
    expect(dialog).toHaveAccessibleDescription(/saved recovery plan|已保存的恢复计划/);
    expect(dialog).not.toHaveAccessibleDescription(/\b0\b/);

    recovery.state = recoveryState({ phase: "target", selection: [], plan });
    rendered.rerender(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    expect(screen.getByRole("dialog")).toHaveAccessibleDescription(/2 items|共 2 项/);

    recovery.state = recoveryState({ phase: "delete_authorization", selection: [], plan, preflight, job: pausedJob() });
    rendered.rerender(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    expect(screen.getByRole("dialog")).toHaveAccessibleDescription(/4 items|共 4 项/);

    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
    expect(calls).toEqual([]);
  });

  it("RecoveryReviewF2 never exposes override for a non-overridable finding and requires its own confirmation otherwise", async () => {
    const blocked = controller(recoveryState({ phase: "security", plan, preflight }));
    const rendered = render(<RecoveryPlanWizard open recovery={blocked} onOpenChange={vi.fn()} />);

    expect(screen.queryByRole("button", { name: /Override security finding|覆盖安全发现/ })).not.toBeInTheDocument();
    expect(screen.getByText(/cannot be overridden|不能覆盖/)).toBeInTheDocument();

    const overridable = controller(recoveryState({
      phase: "security",
      plan,
      preflight: { ...preflight, security: { ...preflight.security, overridableCategories: ["malware"] } },
    }));
    rendered.rerender(<RecoveryPlanWizard open recovery={overridable} onOpenChange={vi.fn()} />);
    const overrideButton = screen.getByRole("button", { name: /Override security finding|覆盖安全发现/ });
    expect(overrideButton).toBeDisabled();
    fireEvent.change(screen.getByLabelText(/Security override reason|安全覆盖原因/), { target: { value: "Reviewed by incident commander" } });
    fireEvent.click(screen.getByLabelText(/confirm this security override|确认此次安全覆盖/i));
    expect(overrideButton).toBeEnabled();
    fireEvent.click(overrideButton);
    expect(overridable.overrideSecurity).toHaveBeenCalledWith("malware", "Reviewed by incident commander", true);
    expect(screen.getByLabelText(/Security override reason|安全覆盖原因/)).toHaveValue("Reviewed by incident commander");
  });

  it("RecoveryReviewF7 closes an old-backend 404 as unavailable without a restore fallback", async () => {
    const getPlan = vi.fn().mockRejectedValue(new ApiError(404, "recovery route missing"));
    const api = recoveryApi({ getPlan });
    const onRouteChange = vi.fn();
    const { result } = renderHook(() => useBackupRecovery({
      token: "token",
      role: "admin",
      sessionKey: "session-1",
      planId: plan.id,
      api,
      onRouteChange,
    }));

    await waitFor(() => expect(result.current.state).toMatchObject({ phase: "unavailable", error: "not_found" }));
    expect(getPlan).toHaveBeenCalledWith("token", plan.id, expect.any(AbortSignal));
    expect(onRouteChange).toHaveBeenCalledWith({ planId: null, jobId: null }, { replace: true });
    expect(vi.mocked(api.getJob)).not.toHaveBeenCalled();
    expect(vi.mocked(api.createPlan)).not.toHaveBeenCalled();

    const recovery = controller(result.current.state);
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    expect(screen.getByRole("alert")).toHaveTextContent(/Recovery unavailable|恢复不可用/);
    expect(screen.getByRole("alert")).toHaveTextContent(/no fallback was attempted|未尝试回退/);
    expect(screen.queryByRole("button", { name: /Create recovery plan|创建恢复计划/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Cancel recovery|取消恢复/ })).not.toBeInTheDocument();

    act(() => result.current.dismiss());
  });

  it("explains a failed external preflight and rechecks the existing plan without offering writes", () => {
    const recovery = controller(recoveryState({ phase: "preflight_blocked", plan,
      preflight: { ...preflight, persisted: false, planRevision: null, preflightId: null, targetMode: null,
        conflictPolicy: null, reasons: ["insufficient_inodes"], security: { decision: "allow_clean", findingCount: 0, overridableCategories: [] } } }));
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    expect(screen.getByText(/inodes|inode/i)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Authorize write|授权写入/ })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Check this target again|重新检查此目标/ }));
    expect(recovery.runPreflight).toHaveBeenCalledTimes(1);
  });

  it("returns a hydrated retired plan to its original recovery point for reselection", () => {
    const recovery = controller(recoveryState({ phase: "replan_ready", selection: [], source: null, target: null, plan: { ...plan, state: "canceled" } }));
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    const link = screen.getByRole("link", { name: /Return to the original recovery point|返回原恢复点/ });
    expect(link).toHaveAttribute("href", expect.stringContaining(plan.recoveryPointId));
    expect(screen.queryByRole("button", { name: /Create recovery plan|创建恢复计划/ })).not.toBeInTheDocument();
  });

  it("offers a guarded replan when preflight finds a stale plan", () => {
    const recovery = controller(recoveryState({ phase: "plan_stale", plan }));
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: /Check and retire the original plan|检查并停用原计划/ }));
    expect(recovery.retirePlanForRecheck).toHaveBeenCalledTimes(1);
    expect(recovery.createPlan).not.toHaveBeenCalled();
  });

  it("offers only a read of the original job when submission is uncertain", () => {
    const recovery = controller(recoveryState({ phase: "submission_unknown", plan }));
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    expect(screen.queryByRole("button", { name: /Execute recovery|执行恢复/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Cancel recovery|取消恢复/ })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Check status|检查状态/ }));
    expect(recovery.checkSubmission).toHaveBeenCalledTimes(1);
  });

  it("requires confirmation before retiring an authorized plan with an unknown submission", async () => {
    const user = userEvent.setup();
    const recovery = controller(recoveryState({ phase: "submission_unknown", plan: { ...plan, state: "authorized" } }));
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    await user.click(screen.getByRole("button", { name: /Check and retire the original plan|检查并停用原计划/ }));
    expect(recovery.retirePlanForRecheck).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: /Check and cancel the plan|检查并取消计划/ }));
    expect(recovery.retirePlanForRecheck).toHaveBeenCalledTimes(1);
    expect(recovery.execute).not.toHaveBeenCalled();
  });

  it("keeps an executing plan available when the wizard closes", () => {
    const recovery = controller(recoveryState({ phase: "executing", plan }));
    const onOpenChange = vi.fn();
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={onOpenChange} />);
    fireEvent.click(screen.getAllByRole("button", { name: /Close recovery|关闭恢复/ })[0]!);
    expect(onOpenChange).toHaveBeenCalledWith(false);
    expect(recovery.dismiss).not.toHaveBeenCalled();
  });

  it("uses a second independent confirmation at the exact-mirror delete checkpoint and transfers focus", async () => {
    const recovery = controller(recoveryState({ phase: "delete_authorization", plan, preflight, job: pausedJob() }));
    render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    const heading = screen.getByRole("heading", { name: /Authorize exact-mirror deletion|授权精确镜像删除/ });
    await waitFor(() => expect(heading).toHaveFocus());
    const button = screen.getByRole("button", { name: /Authorize deletion|授权删除/ });
    expect(button).toBeDisabled();
    fireEvent.change(screen.getByLabelText(/Deletion reason|删除原因/), { target: { value: "Mirror target must match source" } });
    fireEvent.click(screen.getByLabelText(/confirm target deletion|精确镜像检查点/i));
    fireEvent.click(button);

    expect(recovery.authorizeExactMirrorDelete).toHaveBeenCalledWith("Mirror target must match source", true);
    expect(screen.getByLabelText(/Deletion reason|删除原因/)).toHaveValue("Mirror target must match source");
    expect(screen.getByLabelText(/confirm target deletion|精确镜像检查点/i)).toBeChecked();
    expect(screen.queryByLabelText(/confirm this security override|确认此次安全覆盖/i)).not.toBeInTheDocument();
  });

  it("clears the write reason when the plan context is replaced", () => {
    const first = controller(recoveryState({
      phase: "impact",
      plan: { ...plan, securityDecision: "allow_clean" },
      preflight: { ...preflight, eligible: true, reasons: [], security: { ...preflight.security, decision: "allow_clean" } },
    }));
    const rendered = render(<RecoveryPlanWizard open recovery={first} onOpenChange={vi.fn()} />);
    const reason = screen.getByLabelText(/Write authorization reason|写入授权原因/);
    fireEvent.change(reason, { target: { value: "sensitive write reason" } });
    expect(reason).toHaveValue("sensitive write reason");

    const second = controller(recoveryState({
      phase: "impact",
      plan: { ...plan, id: "b".repeat(32), securityDecision: "allow_clean" },
      preflight: {
        ...preflight,
        planId: "b".repeat(32),
        preflightId: "c".repeat(32),
        eligible: true,
        reasons: [],
        security: { ...preflight.security, decision: "allow_clean" },
      },
    }));
    rendered.rerender(<RecoveryPlanWizard open recovery={second} onOpenChange={vi.fn()} />);

    expect(screen.getByLabelText(/Write authorization reason|写入授权原因/)).toHaveValue("");
    expect(document.body).not.toHaveTextContent("sensitive write reason");
  });

  it("drives preflight, write authority, progress, verification and isolated result actions without exposing authority material", async () => {
    const recovery = controller(recoveryState({ phase: "target", plan }));
    const rendered = render(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: /Run preflight|运行预检/ }));
    expect(recovery.runPreflight).toHaveBeenCalledTimes(1);

    recovery.state = recoveryState({
      phase: "impact",
      plan: { ...plan, securityDecision: "allow_clean" },
      preflight: { ...preflight, eligible: true, reasons: [], security: { ...preflight.security, decision: "allow_clean" } },
    });
    rendered.rerender(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    fireEvent.change(screen.getByLabelText(/Write authorization reason|写入授权原因/), { target: { value: "approved maintenance window" } });
    fireEvent.click(screen.getByRole("button", { name: /Authorize write|授权写入/ }));
    expect(recovery.authorizeWrite).toHaveBeenCalledWith("approved maintenance window");
    expect(screen.getByLabelText(/Write authorization reason|写入授权原因/)).toHaveValue("approved maintenance window");

    recovery.state = recoveryState({
      phase: "impact",
      plan: { ...plan, securityDecision: "allow_clean" },
      preflight: { ...preflight, eligible: true, reasons: [], security: { ...preflight.security, decision: "allow_clean" } },
      writeGrant: { id: "d".repeat(32), category: "write", expiresAt: "2026-08-16T12:05:00Z", status: "issued" },
    });
    rendered.rerender(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    expect(document.body).not.toHaveTextContent("approved maintenance window");
    fireEvent.click(screen.getByRole("button", { name: /Execute recovery|执行恢复/ }));
    expect(recovery.execute).toHaveBeenCalledTimes(1);

    const runningJob: RecoveryJob = {
      ...pausedJob(),
      targetMode: "isolated",
      outcome: "running",
      deleteCheckpoint: null,
    };
    recovery.state = recoveryState({ phase: "progress", plan, preflight, job: runningJob, writeGrant: null });
    rendered.rerender(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: /Recovery progress|恢复进度/ })).toHaveFocus());
    fireEvent.click(screen.getByRole("button", { name: /Load item operations|加载逐项操作/ }));
    expect(recovery.loadJobItems).toHaveBeenCalledWith(1, 25);
    fireEvent.click(screen.getByRole("button", { name: /Cancel recovery|取消恢复/ }));
    expect(recovery.cancelRecovery).toHaveBeenCalledTimes(1);

    recovery.state = recoveryState({ phase: "verification", plan, preflight, job: { ...runningJob, outcome: "verifying" } });
    rendered.rerender(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: /Recovery verification|恢复验证/ })).toHaveFocus());

    const readyJob: RecoveryJob = {
      ...runningJob,
      outcome: "succeeded",
      revision: "9",
      progress: { ...runningJob.progress, completedItems: 4, succeededItems: 4 },
      resultSet: {
        id: "e".repeat(32), lifecycle: "ready", plaintextDeadline: "2026-08-16T13:00:00Z",
        hardDeadline: "2026-08-16T14:00:00Z", createdAt: "2026-08-16T12:00:00Z", updatedAt: "2026-08-16T12:10:00Z",
      },
      plaintextDeadline: "2026-08-16T13:00:00Z",
    };
    recovery.state = recoveryState({
      phase: "result",
      plan,
      preflight,
      job: readyJob,
      resultPage: {
        jobId: readyJob.id,
        resultSet: readyJob.resultSet!,
        page: 1,
        pageSize: 25,
        total: 1,
        items: [{ id: "f".repeat(32), kind: "verification_report", size: 20, modifiedAt: null, createdAt: "2026-08-16T12:10:00Z" }],
      },
    });
    rendered.rerender(<RecoveryPlanWizard open recovery={recovery} onOpenChange={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: /Download result|下载结果/ }));
    fireEvent.click(screen.getByRole("button", { name: /Retain results|延长结果保留/ }));
    fireEvent.click(screen.getByRole("button", { name: /Clean up results|清理结果/ }));
    expect(recovery.downloadResult).toHaveBeenCalledWith("f".repeat(32));
    expect(recovery.retainResults).toHaveBeenCalledWith(expect.stringMatching(/^2026-08-16T13:00:00\.000Z$/));
    expect(recovery.cleanupResults).toHaveBeenCalledTimes(1);
    expect(document.body).not.toHaveTextContent(/grant[_ ]?secret|step-up proof/i);
  });
});
