import "@testing-library/jest-dom/vitest";
import { StrictMode, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { http, HttpResponse } from "msw";
import i18n from "@/i18n";
import { rawBackupGaReadiness } from "@/test/mocks/backup-ga-readiness";
import { server } from "@/test/mocks/server";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { ApiError } from "@/lib/api/core";
import { toast } from "@/components/ui/toast-sonner";
import { StepUpPrerequisiteError } from "@/lib/step-up-prerequisite";
import { isSavedScheduleSyncUnavailableError, taskBackupLinkState, taskPreviewConnectEligibility } from "./tasks-page.utils";
import { createNodeBackupIntent } from "@/lib/node-backup-intent";
import { TasksPage } from "./tasks-page";

const confirmMock = vi.fn().mockResolvedValue(true);
const cancelPendingMock = vi.fn();
const navigateMock = vi.fn();
const { getDatabaseRepairMock, apiClientMock, batchTriggerMock, authRef, withStepUpMock, useStepUpActionMock, clearStepUpProofMock, oneShotStepUpOptions } = vi.hoisted(() => {
  const clearStepUpProofMock = vi.fn();
  const withStepUpMock = vi.fn((action: (proof?: string) => Promise<unknown>) => action("step-up-marker"));
  const stepUpHookMock = vi.fn((stepUpAction?: unknown, options?: unknown) => {
    stepUpHookMock.lastAction = stepUpAction;
    stepUpHookMock.lastOptions = options;
    return withStepUpMock;
  }) as ReturnType<typeof vi.fn> & { lastAction?: unknown; lastOptions?: unknown };

  return {
    getDatabaseRepairMock: vi.fn(),
    apiClientMock: {
      requestTaskBatchTriggerCredentialGrant: vi.fn(),
      getTask: vi.fn(),
      getTasks: vi.fn(),
    },
    batchTriggerMock: vi.fn(),
    authRef: {
      current: {
        token: "test-token",
        username: "admin",
        role: "admin" as "admin" | "operator" | "viewer" | null,
        logout: vi.fn(),
      } as {
        token: string;
        username: string;
        role: "admin" | "operator" | "viewer" | null;
        logout: () => void;
        totpEnabled?: boolean;
        authTransitioning?: boolean;
      },
    },
    withStepUpMock,
    clearStepUpProofMock,
    useStepUpActionMock: stepUpHookMock,
    oneShotStepUpOptions: { persist: false, reuseCached: false },
  };
});

const sharedRef: { current: Record<string, unknown> } = { current: {} };
const nodesRef: { current: Record<string, unknown> } = { current: {} };
const tasksRef: { current: Record<string, unknown> } = { current: {} };
const policiesRef: { current: Record<string, unknown> } = { current: {} };

function createDeferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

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

function legacyRsyncTask(id: number, name: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    name,
    policyName: name,
    nodeId: 1,
    nodeName: "node-prod-1",
    status: "success" as const,
    progress: 100,
    startedAt: "—",
    speedMbps: 0,
    enabled: true,
    isRemoteNode: false,
    executorType: "rsync" as const,
    rsyncPublication: {
      mode: "legacy_mutable" as const,
      state: "legacy" as const,
      reasonCode: "legacy" as const,
      capabilityRevision: 1,
      taskRevision: "1",
      seedFullCopyRequired: false,
      localVersioningSupported: true,
    },
    ...overrides,
  };
}

async function openTaskMoreMenu(
  user: ReturnType<typeof userEvent.setup>,
  taskName: string,
  scope?: HTMLElement,
) {
  const trigger = scope
    ? within(scope).getByRole("button", { name: `任务 ${taskName} 更多操作` })
    : screen.getByRole("button", { name: `任务 ${taskName} 更多操作` });
  await user.click(trigger);
  return trigger;
}

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>(
    "react-router-dom"
  );
  return {
    ...actual,
    useNavigate: () => navigateMock,
  };
});

vi.mock("@/context/shared-context.hooks", () => ({
  useSharedContext: () => sharedRef.current,
}));
vi.mock("@/context/nodes-context.hooks", () => ({
  useNodesContext: () => nodesRef.current,
}));
vi.mock("@/context/tasks-context.hooks", () => ({
  useTasksContext: () => tasksRef.current,
  useTaskReceipts: () => useState([]),
}));
vi.mock("@/context/policies-context.hooks", () => ({
  usePoliciesContext: () => policiesRef.current,
}));

vi.mock("@/hooks/use-confirm", () => ({
  useConfirm: () => ({
    confirm: confirmMock,
    dialog: null,
    cancelPending: cancelPendingMock,
  }),
}));

function MockEditDialogBody({
  editingTask,
  onUpdate,
  onReloadTask,
  onOpenChange,
  onManageVersions,
}: {
  onManageVersions?: () => void;
  editingTask: { id: number; name?: string; revision?: string };
  onUpdate?: (input: Record<string, unknown>) => Promise<void>;
  onReloadTask?: (taskId: number) => Promise<{ revision?: string } | null>;
  onOpenChange?: (open: boolean) => void;
}) {
  const [saveState, setSaveState] = useState<"idle" | "409" | "503" | "other">("idle");
  const [draftName, setDraftName] = useState("新名称");
  const [reloadedRevision, setReloadedRevision] = useState<string | null>(null);

  const submitEdit = async () => {
    try {
      await onUpdate?.({ expectedRevision: editingTask.revision ?? "1", name: draftName });
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) {
        setSaveState("409");
        return;
      }
      if (isSavedScheduleSyncUnavailableError(error)) {
        setSaveState("503");
        const reloaded = await onReloadTask?.(editingTask.id);
        setReloadedRevision(reloaded?.revision ?? null);
        return;
      }
      setSaveState("other");
    }
  };

  return (
    <div data-testid="edit-dialog">
      <span data-testid="editing-task-id">{editingTask.id}</span>
      <span data-testid="edit-save-state">{saveState}</span>
      <span data-testid="edit-draft-name">{draftName}</span>
      {reloadedRevision ? <span data-testid="edit-reloaded-rev">{reloadedRevision}</span> : null}
      <input
        aria-label="mock-draft-name"
        value={draftName}
        onChange={(event) => setDraftName(event.target.value)}
      />
      <button
        data-testid="edit-save-btn"
        onClick={() => void submitEdit()}
      >
        保存
      </button>
      <button
        type="button"
        data-testid="edit-reload-btn"
        onClick={() => {
          void onReloadTask?.(editingTask.id).then((reloaded) => {
            setReloadedRevision(reloaded?.revision ?? null);
          });
        }}
      >
        重载
      </button>
      {onManageVersions ? <button type="button" onClick={onManageVersions}>mock manage versions</button> : null}
      <button type="button" data-testid="edit-close-btn" onClick={() => onOpenChange?.(false)}>
        关闭
      </button>
    </div>
  );
}

vi.mock("@/components/task-create-dialog", () => ({
  TaskCreateDialog: () => null,
  TaskEditorDialog: ({ open, onCreate, onUpdate, onReloadTask, editingTask, onOpenChange, onCloseAutoFocus, initialBackup, onCreatePolicy, onManageVersions }: {
    open: boolean;
    initialBackup?: Record<string, unknown>;
    onCreatePolicy?: () => void;
    onManageVersions?: () => void;
    onCreate?: (input: Record<string, unknown>) => Promise<void>;
    onUpdate?: (input: Record<string, unknown>) => Promise<void>;
    onReloadTask?: (taskId: number) => Promise<{ revision?: string } | null>;
    editingTask?: { id: number; name?: string; revision?: string } | null;
    onOpenChange?: (open: boolean) => void;
    onCloseAutoFocus?: (event: Event) => void;
  }) => {
    if (!open) return null;
    if (editingTask) {
      return (
        <MockEditDialogBody
          key={editingTask.id}
          editingTask={editingTask}
          onUpdate={onUpdate}
          onReloadTask={onReloadTask}
          onOpenChange={onOpenChange}
          onManageVersions={onManageVersions}
        />
      );
    }
    return (
      <div data-testid="create-dialog">
        <span data-testid="create-prefill">{JSON.stringify(initialBackup ?? null)}</span>
        {onCreatePolicy ? <button type="button" onClick={onCreatePolicy}>mock new policy</button> : null}
        <button
          data-testid="create-save-btn"
          onClick={() => void onCreate?.({ name: "新任务", nodeId: 1 })}
        >
          创建
        </button>
        <button
          type="button"
          data-testid="create-composed-btn"
          onClick={() => void onCreate?.({
            name: "组合任务",
            nodeId: 1,
            executorType: "composed",
            backupSources: { version: 1, sources: [{ id: "files-1", kind: "files", path: "/srv", output: "files", excludes: [] }] },
          })}
        >
          创建组合
        </button>
        <button
          type="button"
          data-testid="create-scheduled-btn"
          onClick={() => void onCreate?.({ name: "定时任务", nodeId: 1, cronSpec: "0 2 * * *" })}
        >
          创建定时
        </button>
        <button
          type="button"
          data-testid="create-dependency-btn"
          onClick={() => void onCreate?.({ name: "依赖任务", nodeId: 1, dependsOnTaskId: 101 })}
        >
          创建依赖
        </button>
        <button
          type="button"
          data-testid="create-manual-disabled-policy-btn"
          onClick={() => void onCreate?.({ name: "停用策略手动", nodeId: 1, policyId: 7 })}
        >
          创建停用策略手动
        </button>
        <button
          type="button"
          data-testid="create-scheduled-disabled-policy-btn"
          onClick={() => void onCreate?.({ name: "停用策略定时", nodeId: 1, policyId: 7, cronSpec: "0 2 * * *" })}
        >
          创建停用策略定时
        </button>
        <button
          type="button"
          data-testid="create-dependency-disabled-policy-btn"
          onClick={() => void onCreate?.({ name: "停用策略依赖", nodeId: 1, policyId: 7, dependsOnTaskId: 101 })}
        >
          创建停用策略依赖
        </button>
        <button
          type="button"
          data-testid="create-composed-disabled-policy-btn"
          onClick={() => void onCreate?.({
            name: "停用策略组合",
            nodeId: 1,
            policyId: 7,
            executorType: "composed",
            backupSources: { version: 1, sources: [{ id: "files-1", kind: "files", path: "/srv", output: "files", excludes: [] }] },
          })}
        >
          创建停用策略组合
        </button>
        <button
          type="button"
          data-testid="create-close-btn"
          onClick={() => {
            onOpenChange?.(false);
            onCloseAutoFocus?.(new Event("focus", { cancelable: true }));
          }}
        >
          关闭
        </button>
      </div>
    );
  },
}));

type MockDialogProps = {
  open: boolean;
  mode?: string;
  canLink?: boolean;
  onConnected?: () => void | Promise<void>;
  task: { id: number; enabled?: boolean; hasActiveRun?: boolean } | null;
  onOpenChange: (open: boolean) => void;
  onCloseAutoFocus?: (event: Event) => void;
  onConnectPreview?: () => boolean;
  connectPreviewDisabled?: boolean;
};

// Closing mirrors Radix: the dialog closes, then its close-autofocus hook may redirect focus.
function closeMockDialog({ onOpenChange, onCloseAutoFocus }: MockDialogProps) {
  onOpenChange(false);
  onCloseAutoFocus?.(new Event("focus", { cancelable: true }));
}

vi.mock("@/components/task-rsync-versioning-dialog", () => ({
  TaskRsyncVersioningDialog: (props: MockDialogProps) => (
    props.open ? (
      <div data-testid="rsync-versioning-dialog">
        {props.task?.id}
        <span data-testid="rsync-live-enabled">{String(props.task?.enabled)}</span>
        <span data-testid="rsync-preview-disabled">{String(Boolean(props.connectPreviewDisabled))}</span>
        <button type="button" onClick={() => closeMockDialog(props)}>mock close versioning</button>
        {props.onConnectPreview ? (
          <button type="button" onClick={() => props.onConnectPreview?.()}>mock handoff to preview</button>
        ) : null}
      </div>
    ) : null
  ),
}));

vi.mock("@/components/task-rclone-versioning-dialog", () => ({
  TaskRcloneVersioningDialog: (props: MockDialogProps) => (
    props.open ? (
      <div data-testid="rclone-versioning-dialog">
        {props.task?.id}
        <span data-testid="rclone-live-enabled">{String(props.task?.enabled)}</span>
        <button type="button" onClick={() => closeMockDialog(props)}>mock close rclone</button>
      </div>
    ) : null
  ),
}));

vi.mock("@/components/task-preview-connect-dialog", () => ({
  TaskPreviewConnectDialog: (props: MockDialogProps) => (
    props.open ? (
      <div data-testid="task-preview-connect-dialog">
        {props.task?.id}
        <span data-testid="preview-mode">{props.mode}</span>
        <span data-testid="preview-can-link">{String(props.canLink)}</span>
        <button type="button" onClick={() => void props.onConnected?.()}>mock linked</button>
        <span data-testid="preview-live-enabled">{String(props.task?.enabled)}</span>
        <button type="button" onClick={() => closeMockDialog(props)}>mock close preview</button>
      </div>
    ) : null
  ),
}));

vi.mock("@/components/task-run-history", () => ({
  TaskRunHistory: ({
    page = 1,
    onPageChange,
    returnFocusRunId,
    onSelectRun,
  }: {
    page?: number;
    onPageChange?: (page: number) => void;
    returnFocusRunId?: number | null;
    onSelectRun?: (run: { id: number; taskId: number; status: string }) => void;
  }) => (
    <div data-testid="task-run-history">
      历史记录
      <span data-testid="history-page">{page}</span>
      <span data-testid="history-return-focus">{returnFocusRunId ?? "none"}</span>
      <button type="button" onClick={() => onPageChange?.(page + 1)}>mock history next</button>
      <button
        type="button"
        onClick={() => onSelectRun?.({ id: 7112, taskId: 102, status: "success" })}
      >
        mock select run
      </button>
    </div>
  ),
}));

vi.mock("@/components/task-run-detail", () => ({
  TaskRunDetail: ({ run, onBack }: { run: { id: number }; onBack?: () => void }) => (
    <div data-testid="task-run-detail">
      <span>{run.id}</span>
      <button type="button" onClick={() => onBack?.()}>mock detail back</button>
    </div>
  ),
}));

vi.mock("@/components/ui/toast-sonner", () => ({
  toast: {
    success: vi.fn(),
    warning: vi.fn(),
    error: vi.fn(),
    dismiss: vi.fn(),
  },
}));

vi.mock("@/lib/api/client", () => ({
  apiClient: apiClientMock,
}));
vi.mock("@/lib/api/database-repair", () => ({
  createDatabaseRepairApi: () => ({ getDatabaseRepair: getDatabaseRepairMock }),
}));
vi.mock("@/lib/api/task-batch-trigger-api", () => ({
  createTaskBatchTriggerApi: () => ({ batchTriggerTasks: batchTriggerMock }),
}));

vi.mock("@/hooks/use-step-up-action", () => ({
  useStepUpAction: useStepUpActionMock,
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({ ...authRef.current, clearStepUpProof: clearStepUpProofMock }),
}));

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
    ...(overrides?.globalSearch !== undefined ? { globalSearch: overrides.globalSearch } : {}),
    ...(overrides?.setGlobalSearch !== undefined ? { setGlobalSearch: overrides.setGlobalSearch } : {}),
    ...(overrides?.loading !== undefined ? { loading: overrides.loading } : {}),
  };
  nodesRef.current = {
    nodes: [{ id: 1, name: "node-prod-1" }, { id: 2, name: "node-dr-2" }],
    refreshNodes: vi.fn().mockResolvedValue(undefined),
    nodesLoading: false,
    nodesError: null,
    nodesLoaded: true,
    createNode: vi.fn(),
    updateNode: vi.fn(),
    deleteNode: vi.fn(),
    deleteNodes: vi.fn(),
    testNodeConnection: vi.fn(),
    triggerNodeBackup: vi.fn(),
    ...(overrides?.nodes !== undefined ? { nodes: overrides.nodes } : {}),
    ...(overrides?.refreshNodes !== undefined ? { refreshNodes: overrides.refreshNodes } : {}),
  };
  tasksRef.current = {
    tasks: [
      {
        id: 101,
        name: "每日备份任务",
        revision: "101",
        policyRevision: "201",
        policyId: 1,
        policyName: "每日备份",
        nodeId: 1,
        nodeName: "node-prod-1",
        status: "failed" as const,
        progress: 20,
        startedAt: "2026-02-24 10:00:00",
        nextRunAt: "2026-02-24 22:00:00",
        errorCode: "E_CONN",
        lastError: "连接失败",
        cronSpec: "0 0 * * *",
        speedMbps: 32,
      },
      {
        id: 102,
        name: "手动同步",
        revision: "102",
        policyRevision: "202",
        policyId: 2,
        policyName: "每小时备份",
        nodeId: 2,
        nodeName: "node-dr-2",
        status: "success" as const,
        progress: 100,
        startedAt: "2026-02-24 09:30:00",
        nextRunAt: "2026-02-24 10:30:00",
        speedMbps: 64,
      },
    ],
    createTask: vi.fn().mockResolvedValue(201),
    updateTask: vi.fn().mockResolvedValue(undefined),
    deleteTask: vi.fn().mockResolvedValue(true),
    triggerTask: vi.fn().mockResolvedValue(undefined),
    cancelTask: vi.fn().mockResolvedValue(undefined),
    retryTask: vi.fn().mockResolvedValue(undefined),
    refreshTasks: vi.fn().mockResolvedValue(undefined),
    tasksLoading: false,
    tasksError: null,
    tasksLoaded: true,
    pauseTask: vi.fn().mockResolvedValue(undefined),
    resumeTask: vi.fn().mockResolvedValue(undefined),
    skipNextTask: vi.fn().mockResolvedValue(undefined),
    refreshTask: vi.fn().mockResolvedValue(undefined),
    fetchTaskLogs: vi.fn().mockResolvedValue([]),
    ...(overrides?.tasks !== undefined ? { tasks: overrides.tasks } : {}),
    ...(overrides?.createTask !== undefined ? { createTask: overrides.createTask } : {}),
    ...(overrides?.updateTask !== undefined ? { updateTask: overrides.updateTask } : {}),
    ...(overrides?.deleteTask !== undefined ? { deleteTask: overrides.deleteTask } : {}),
    ...(overrides?.triggerTask !== undefined ? { triggerTask: overrides.triggerTask } : {}),
    ...(overrides?.cancelTask !== undefined ? { cancelTask: overrides.cancelTask } : {}),
    ...(overrides?.retryTask !== undefined ? { retryTask: overrides.retryTask } : {}),
    ...(overrides?.pauseTask !== undefined ? { pauseTask: overrides.pauseTask } : {}),
    ...(overrides?.resumeTask !== undefined ? { resumeTask: overrides.resumeTask } : {}),
    ...(overrides?.skipNextTask !== undefined ? { skipNextTask: overrides.skipNextTask } : {}),
    ...(overrides?.refreshTasks !== undefined ? { refreshTasks: overrides.refreshTasks } : {}),
    ...(overrides?.reloadTaskById !== undefined ? { reloadTaskById: overrides.reloadTaskById } : {}),
    ...(overrides?.tasksLoading !== undefined ? { tasksLoading: overrides.tasksLoading } : {}),
    ...(overrides?.tasksError !== undefined ? { tasksError: overrides.tasksError } : {}),
    ...(overrides?.tasksLoaded !== undefined ? { tasksLoaded: overrides.tasksLoaded } : {}),
    ...(overrides?.tasksInventoryComplete !== undefined ? { tasksInventoryComplete: overrides.tasksInventoryComplete } : {}),
  };
  policiesRef.current = {
    policies: [],
    refreshPolicies: vi.fn().mockResolvedValue(undefined),
    policiesLoading: false,
    policiesError: null,
    policiesLoaded: true,
    createPolicy: vi.fn(),
    updatePolicy: vi.fn(),
    deletePolicy: vi.fn(),
    togglePolicy: vi.fn(),
    updatePolicySchedule: vi.fn(),
    ...(overrides?.policies !== undefined ? { policies: overrides.policies } : {}),
    ...(overrides?.policiesError !== undefined ? { policiesError: overrides.policiesError } : {}),
    ...(overrides?.refreshPolicies !== undefined ? { refreshPolicies: overrides.refreshPolicies } : {}),
  };
}

describe("TasksPage", () => {
  afterEach(() => {
    if (vi.isFakeTimers()) {
      cleanup();
      vi.useRealTimers();
    }
  });

  beforeEach(() => {
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: createMemoryStorage(),
    });
    window.localStorage.clear();
    confirmMock.mockClear();
    cancelPendingMock.mockClear();
    navigateMock.mockReset();
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockReset();
    batchTriggerMock.mockReset();
    apiClientMock.getTask.mockReset();
    apiClientMock.getTasks.mockReset().mockImplementation(async () => tasksRef.current.tasks);
    getDatabaseRepairMock.mockReset();
    getDatabaseRepairMock.mockRejectedValue(new Error("no repair preview"));
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockResolvedValue([{ id: 1, status: "active" }]);
    batchTriggerMock.mockResolvedValue({
      total: 2,
      successCount: 2,
      triggered: 2,
      failed: 0,
      succeededTaskIds: [102, 101],
      results: [{ taskId: 102, runId: 11 }, { taskId: 101, runId: 12 }],
    });
    withStepUpMock.mockClear();
    withStepUpMock.mockImplementation((action: (proof?: string) => Promise<unknown>) => action("step-up-marker"));
    useStepUpActionMock.mockClear();
    clearStepUpProofMock.mockReset();
    useStepUpActionMock.lastAction = undefined;
    useStepUpActionMock.lastOptions = undefined;
    authRef.current = {
      token: "test-token",
      username: "admin",
      role: "admin",
      totpEnabled: true,
      authTransitioning: false,
      logout: vi.fn(),
    };
    createContext();
  });

  it("shares strict preview-connect eligibility across task layouts", () => {
    const legacyRsync = {
      id: 701,
      name: "Legacy Rsync",
      policyName: "Legacy Rsync",
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "success" as const,
      progress: 100,
      startedAt: "-",
      speedMbps: 0,
      enabled: false,
      executorType: "rsync" as const,
      rsyncPublication: {
        mode: "legacy_mutable" as const,
        state: "legacy" as const,
        reasonCode: "legacy" as const,
        capabilityRevision: 1,
        taskRevision: "1",
        seedFullCopyRequired: false,
      },
    };

    expect(taskPreviewConnectEligibility(legacyRsync, true)).toEqual({ visible: true, disabled: false });
    expect(taskPreviewConnectEligibility({ ...legacyRsync, status: "running" }, true)).toEqual({ visible: true, disabled: true });
    expect(taskPreviewConnectEligibility({ ...legacyRsync, status: "retrying" }, true)).toEqual({ visible: true, disabled: true });
    expect(taskPreviewConnectEligibility({ ...legacyRsync, hasActiveRun: true }, true)).toEqual({ visible: true, disabled: true });
    expect(taskPreviewConnectEligibility(legacyRsync, false).visible).toBe(false);
    expect(taskPreviewConnectEligibility({
      ...legacyRsync,
      rsyncPublication: { ...legacyRsync.rsyncPublication, mode: "versioned_hardlink" },
    }, true).visible).toBe(false);
    expect(taskPreviewConnectEligibility({
      ...legacyRsync,
      rsyncPublication: {
        ...legacyRsync.rsyncPublication,
        state: "blocked",
        reasonCode: "unsupported",
      },
    }, true).visible).toBe(false);
    expect(taskPreviewConnectEligibility({
      ...legacyRsync,
      rsyncPublication: { ...legacyRsync.rsyncPublication, reasonCode: "unsupported" },
    }, true).visible).toBe(false);
    expect(taskPreviewConnectEligibility({ ...legacyRsync, executorType: "rclone" }, true).visible).toBe(false);
    expect(taskPreviewConnectEligibility({ ...legacyRsync, executorType: undefined }, true).visible).toBe(false);
  });

  it("shows the preview-connect menu action only for admin legacy Rsync and explains active-run disabling", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        legacyRsyncTask(711, "暂停的旧 Rsync", { enabled: false }),
        legacyRsyncTask(712, "运行中的旧 Rsync", { status: "running", hasActiveRun: true }),
        legacyRsyncTask(713, "受管 Rsync", {
          rsyncPublication: {
            ...legacyRsyncTask(713, "受管 Rsync").rsyncPublication,
            mode: "versioned_hardlink",
          },
        }),
        { ...legacyRsyncTask(714, "Rclone 任务"), executorType: "rclone", rsyncPublication: undefined },
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "暂停的旧 Rsync");
    const pausedItem = await screen.findByRole("menuitem", { name: "查看备份文件" });
    expect(pausedItem).not.toHaveAttribute("aria-disabled", "true");
    await user.click(pausedItem);
    expect(screen.getByTestId("task-preview-connect-dialog")).toHaveTextContent("711");
    await user.click(screen.getByRole("button", { name: "mock close preview" }));

    await openTaskMoreMenu(user, "运行中的旧 Rsync");
    const activeItem = await screen.findByRole("menuitem", { name: /查看备份文件/ });
    expect(activeItem).toHaveAttribute("aria-disabled", "true");
    expect(activeItem).toHaveTextContent(/当前任务运行结束.*查看备份文件/);
    await user.keyboard("{Escape}");

    await openTaskMoreMenu(user, "受管 Rsync");
    expect(screen.queryByRole("menuitem", { name: /查看备份文件/ })).not.toBeInTheDocument();
    await user.keyboard("{Escape}");

    await openTaskMoreMenu(user, "Rclone 任务");
    expect(screen.queryByRole("menuitem", { name: /查看备份文件/ })).not.toBeInTheDocument();
  });

  it("exposes the same preview-connect menu action in list view", async () => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    createContext({
      tasks: [
        legacyRsyncTask(721, "列表旧 Rsync", { enabled: false }),
        legacyRsyncTask(722, "列表重试 Rsync", { status: "retrying", hasActiveRun: true }),
      ],
    });
    const user = userEvent.setup();

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const table = screen.getByRole("table");
    expect(table).toBeInTheDocument();
    expect(table.parentElement).toHaveClass("overflow-x-auto");
    expect(table.parentElement).toHaveAttribute("role", "region");
    expect(table.parentElement).toHaveAttribute("tabindex", "0");

    await openTaskMoreMenu(user, "列表重试 Rsync", table);
    const retryingItem = await screen.findByRole("menuitem", { name: /查看备份文件/ });
    expect(retryingItem).toHaveAttribute("aria-disabled", "true");
    expect(retryingItem).toHaveTextContent(/当前任务运行结束.*查看备份文件/);
    await user.keyboard("{Escape}");

    await openTaskMoreMenu(user, "列表旧 Rsync", table);
    const listItem = await screen.findByRole("menuitem", { name: "查看备份文件" });
    await user.click(listItem);
    expect(screen.getByTestId("task-preview-connect-dialog")).toHaveTextContent("721");
  });

  it.each([
    ["card", "cards"],
    ["list", "list"],
  ])("returns focus to the %s More trigger that opened versioning or preview, including after a handoff", async (_label, view) => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify(view));
    createContext({ tasks: [legacyRsyncTask(741, "焦点旧 Rsync", { enabled: false })] });
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const scope = view === "list" ? screen.getByRole("table") : undefined;
    const moreTrigger = scope
      ? within(scope).getByRole("button", { name: "任务 焦点旧 Rsync 更多操作" })
      : screen.getByRole("button", { name: "任务 焦点旧 Rsync 更多操作" });

    await user.click(moreTrigger);
    await user.click(await screen.findByRole("menuitem", { name: "保留多个版本…" }));
    fireEvent.click(screen.getByRole("button", { name: "mock close versioning" }));
    expect(screen.queryByTestId("rsync-versioning-dialog")).not.toBeInTheDocument();
    expect(moreTrigger).toHaveFocus();

    await user.click(moreTrigger);
    await user.click(await screen.findByRole("menuitem", { name: "查看备份文件" }));
    fireEvent.click(screen.getByRole("button", { name: "mock close preview" }));
    expect(moreTrigger).toHaveFocus();

    await user.click(moreTrigger);
    await user.click(await screen.findByRole("menuitem", { name: "保留多个版本…" }));
    fireEvent.click(screen.getByRole("button", { name: "mock handoff to preview" }));
    expect(screen.queryByTestId("rsync-versioning-dialog")).not.toBeInTheDocument();
    expect(screen.getByTestId("task-preview-connect-dialog")).toHaveTextContent("741");
    fireEvent.click(screen.getByRole("button", { name: "mock close preview" }));
    expect(moreTrigger).toHaveFocus();
  });

  describe("backup file status", () => {
    const pointId = "0123456789abcdef0123456789abcdef";
    const issues = [
      { code: "unlinked", task_ids: [751], action: "tasks" },
      { code: "backup_blocked", task_ids: [751], action: "tasks" },
      { code: "repository_mismatch", task_ids: [752], action: "repositories" },
      { code: "retention_paused", task_ids: [753], action: "repositories" },
      { code: "unsupported", task_ids: [754], action: "none" },
    ];
    const serveStatus = () => {
      const read = vi.fn();
      server.use(http.get("/api/v1/settings/backup-assets/ga/readiness", () => {
        read();
        // Export is configured off, which is not a problem of any task.
        const healthy = rawBackupGaReadiness();
        return HttpResponse.json({ code: 200, message: "ok", data: {
          ...healthy, state: "partial", issues,
          capabilities: { ...healthy.capabilities, export: false }, optional_disabled: ["export"],
        } });
      }));
      return read;
    };
    const issueTasks = () => [
      legacyRsyncTask(751, "未接入任务", { rsyncTarget: "/backup/manual/751" }),
      legacyRsyncTask(752, "仓库不符任务"),
      legacyRsyncTask(753, "清理暂停任务", {
        rsyncPublication: {
          ...legacyRsyncTask(753, "").rsyncPublication, previewRecoveryPointId: pointId, previewBrowseState: "browsable",
        },
      }),
      { ...legacyRsyncTask(754, "命令任务"), executorType: "command", rsyncPublication: undefined },
      legacyRsyncTask(755, "正常任务"),
    ];
    const card = (name: string) => screen.getByRole("article", { name });

    it("shows each task's impact beside, not instead of, its backup result with one read for the page", async () => {
      const read = serveStatus();
      createContext({ tasks: issueTasks() });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      // The list does not wait for the status.
      expect(card("未接入任务")).toBeInTheDocument();

      expect(await within(card("未接入任务")).findByText("下一次备份可能被阻止，请核对备份存储")).toBeInTheDocument();
      expect(within(card("未接入任务")).getByText("成功")).toBeInTheDocument();
      expect(within(card("清理暂停任务")).getByText("旧备份的自动清理已暂停")).toBeInTheDocument();
      for (const name of ["命令任务", "正常任务"]) {
        expect(within(card(name)).queryByTestId("task-backup-files-impact")).not.toBeInTheDocument();
      }
      expect(read).toHaveBeenCalledTimes(1);
    });

    it("starts at once for View files, and waits when refreshing a link or when the repository differs", async () => {
      serveStatus();
      createContext({ tasks: issueTasks() });
      const user = userEvent.setup();
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      await within(card("仓库不符任务")).findByText("备份目标与已关联的仓库不一致");
      for (const [name, item, starts] of [
        ["未接入任务", "查看备份文件", "view"],
        ["仓库不符任务", "查看备份文件", "reconnect"],
        ["清理暂停任务", "刷新备份存储关联…", "reconnect"],
      ]) {
        await openTaskMoreMenu(user, name);
        await user.click(await screen.findByRole("menuitem", { name: item }));
        expect(screen.getByTestId("preview-mode")).toHaveTextContent(starts);
        await user.click(screen.getByRole("button", { name: "mock close preview" }));
      }
    });

    it("explains the impact in the execution history and opens the files from there", async () => {
      serveStatus();
      createContext({ tasks: issueTasks() });
      const user = userEvent.setup();
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      await within(card("未接入任务")).findByText("尚未接入文件浏览");

      await user.click(screen.getByRole("button", { name: "查看 清理暂停任务 (#753) 执行历史" }));
      const history = screen.getByRole("dialog");
      expect(within(history).getByText("暂不可用：自动清理过期备份")).toBeInTheDocument();
      expect(within(history).getByRole("link", { name: "查看此任务的备份" }))
        .toHaveAttribute("href", `/app/backups/data?taskId=753&recoveryPointId=${pointId}`);
      await user.keyboard("{Escape}");

      await user.click(screen.getByRole("button", { name: "查看 未接入任务 (#751) 执行历史" }));
      await user.click(screen.getByRole("button", { name: "查看此任务的备份" }));
      expect(screen.queryByTestId("task-run-history")).not.toBeInTheDocument();
      expect(screen.getByTestId("task-preview-connect-dialog")).toHaveTextContent("751");
      expect(screen.getByTestId("preview-mode")).toHaveTextContent("view");
    });

    it("offers linking only for an idle, blocked and unlinked legacy Rsync task without a policy", () => {
      const blocked = ["backup_blocked", "unlinked"] as const;
      const task = legacyRsyncTask(756, "旧任务", { rsyncTarget: "/backup/manual/756" });
      expect(taskBackupLinkState(task, blocked, true)).toBe("available");
      expect(taskBackupLinkState({ ...task, enabled: false }, blocked, true)).toBe("available");
      expect(taskBackupLinkState(task, blocked, false)).toBeNull();
      expect(taskBackupLinkState(task, ["backup_blocked"], true)).toBeNull();
      expect(taskBackupLinkState(task, ["unlinked"], true)).toBeNull();
      expect(taskBackupLinkState(task, [...blocked, "repository_mismatch"], true)).toBeNull();
      expect(taskBackupLinkState({ ...task, hasActiveRun: true }, blocked, true)).toBeNull();
      expect(taskBackupLinkState({ ...task, policyId: 3 }, blocked, true)).toBeNull();
      expect(taskBackupLinkState({ ...task, archived: true }, blocked, true)).toBeNull();
      // The source may be remote; the target must be a directory the service itself can open.
      expect(taskBackupLinkState({ ...task, isRemoteNode: true, rsyncSource: "root@web:/srv" }, blocked, true)).toBe("available");
      for (const rsyncTarget of ["backup@nas:/backup", "nas:backup", "nas::module/backup", "rsync://nas/backup", "backup/relative", "", undefined]) {
        expect(taskBackupLinkState({ ...task, rsyncTarget }, blocked, true)).toBeNull();
      }
      const linked = { ...task, rsyncPublication: { ...task.rsyncPublication, previewRecoveryPointId: pointId } };
      expect(taskBackupLinkState(linked, blocked, true)).toBe("settling");
      expect(taskBackupLinkState(linked, ["unlinked"], true)).toBe("settling");
    });

    it.each(["cards", "list"])("links a blocked task from the %s view and waits for the service to catch up", async (view) => {
      window.localStorage.setItem("xirang.tasks.view", JSON.stringify(view));
      const read = serveStatus();
      const refreshTasks = vi.fn().mockResolvedValue(undefined);
      createContext({ tasks: issueTasks(), refreshTasks });
      const user = userEvent.setup();
      const page = <MemoryRouter><TasksPage /></MemoryRouter>;
      const { rerender } = render(page);
      const scope = () => view === "list" ? within(screen.getByRole("table")) : within(card("未接入任务"));

      const action = await scope().findByRole("button", { name: /^关联现有备份目录…/ });
      expect(action).toHaveAccessibleName(/未接入任务 \(#751\)/);
      await user.click(action);
      expect(screen.getByTestId("task-preview-connect-dialog")).toHaveTextContent("751");
      expect(screen.getByTestId("preview-mode")).toHaveTextContent("link");
      expect(screen.getByTestId("preview-can-link")).toHaveTextContent("true");
      await user.click(screen.getByRole("button", { name: "mock close preview" }));
      expect(action).toHaveFocus();

      await user.click(action);
      await user.click(screen.getByRole("button", { name: "mock linked" }));
      expect(refreshTasks).toHaveBeenCalledWith({ force: true });
      await waitFor(() => expect(read).toHaveBeenCalledTimes(2));

      createContext({
        refreshTasks,
        tasks: issueTasks().map((task) => task.id === 751
          ? { ...task, rsyncPublication: { ...task.rsyncPublication, previewRecoveryPointId: pointId, previewBrowseState: "indexing" } }
          : task),
      });
      rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
      expect(scope().getByText("已关联备份目录，等待状态更新")).toBeInTheDocument();
      // The page does not clear a problem the service still reports.
      expect(scope().getByText("下一次备份可能被阻止，请核对备份存储")).toBeInTheDocument();
      expect(scope().queryByRole("button", { name: /^关联现有备份目录…/ })).not.toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "mock close preview" }));
      // jsdom applies no breakpoints, so either layout's menu button of this task may take the focus.
      expect(document.activeElement).toHaveAttribute("data-task-actions-trigger", "751");
      expect(document.activeElement).toHaveAccessibleName("任务 未接入任务 更多操作");
    });

    it("links a blocked task from its execution history", async () => {
      serveStatus();
      createContext({ tasks: issueTasks() });
      const user = userEvent.setup();
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      await within(card("未接入任务")).findByText("尚未接入文件浏览");
      await user.click(screen.getByRole("button", { name: "查看 未接入任务 (#751) 执行历史" }));
      await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: /^关联现有备份目录…/ }));
      expect(screen.queryByTestId("task-run-history")).not.toBeInTheDocument();
      expect(screen.getByTestId("preview-mode")).toHaveTextContent("link");
    });

    it("keeps the exact protected task out of database checks and filters current risks independently of success", async () => {
      serveStatus();
      const tasks = issueTasks();
      createContext({ tasks: [
        { ...tasks[0], name: "RSSHub", status: "failed", lastError: "backup asset operation forbidden: legacy_fallback_blocked" },
        { ...tasks[1], name: "TTRSS" },
        { ...tasks[2], name: "Asspp" },
      ] });
      const user = userEvent.setup();
      render(<MemoryRouter initialEntries={["/app/tasks?taskIds=751"]}><TasksPage /></MemoryRouter>);
      expect(await within(card("RSSHub")).findByRole("button", { name: /^关联现有备份目录/ })).toBeEnabled();
      expect(screen.getAllByRole("article")).toHaveLength(1);
      expect(getDatabaseRepairMock).not.toHaveBeenCalled();
      await user.click(screen.getByRole("button", { name: /已确认仓库不符/ }));
      expect(screen.getAllByRole("article")).toHaveLength(1);
      expect(within(card("TTRSS")).getByText("成功")).toBeInTheDocument();
      expect(within(card("TTRSS")).queryByRole("button", { name: "立即备份" })).not.toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: /备份可能受阻/ }));
      expect(card("RSSHub")).toBeVisible();
    });

    it("reads updated storage evidence without starting reconciliation", async () => {
      let corrected = false;
      const reconcile = vi.fn();
      const report = () => HttpResponse.json({ code: 200, message: "ok", data: rawBackupGaReadiness({ issues: corrected ? [] : issues }) });
      server.use(
        http.get("/api/v1/settings/backup-assets/ga/readiness", report),
        http.post("/api/v1/settings/backup-assets/ga/inventory", () => { reconcile(); return report(); }),
      );
      createContext({ tasks: issueTasks() });
      const user = userEvent.setup();
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      await within(card("仓库不符任务")).findByTestId("task-backup-files-impact");
      corrected = true;
      await user.click(screen.getByRole("button", { name: i18n.t("tasks.storageReview.recheck") }));
      await waitFor(() => expect(within(card("仓库不符任务")).queryByTestId("task-backup-files-impact")).not.toBeInTheDocument());
      expect(reconcile).not.toHaveBeenCalled();
    });

    it("limits the list to the tasks a problem names until the user leaves that scope", async () => {
      createContext({ tasks: issueTasks() });
      const user = userEvent.setup();
      render(<MemoryRouter initialEntries={["/app/tasks?taskIds=751,753,abc"]}><TasksPage /></MemoryRouter>);
      expect(screen.getAllByRole("article")).toHaveLength(2);
      expect(screen.getByText("只显示相关的 2 个任务。")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "显示全部任务" }));
      expect(screen.getAllByRole("article")).toHaveLength(5);
    });

    it("neither reads the status nor offers its actions to an operator", async () => {
      const read = serveStatus();
      authRef.current = { ...authRef.current, role: "operator" };
      createContext({ tasks: issueTasks() });
      const user = userEvent.setup();
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      await user.click(screen.getByRole("button", { name: "查看 未接入任务 (#751) 执行历史" }));
      expect(screen.queryByRole("button", { name: "查看此任务的备份" })).not.toBeInTheDocument();
      expect(screen.queryByTestId("task-backup-files-impact")).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /关联现有备份目录/ })).not.toBeInTheDocument();
      expect(read).not.toHaveBeenCalled();
    });
  });

  it("hides preview-connect actions from non-admin roles", async () => {
    authRef.current = {
      token: "test-token",
      username: "operator",
      role: "operator",
      logout: vi.fn(),
    };
    createContext({ tasks: [legacyRsyncTask(731, "受限旧 Rsync")] });
    const user = userEvent.setup();

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "受限旧 Rsync");
    expect(screen.queryByRole("menuitem", { name: /查看备份文件/ })).not.toBeInTheDocument();
  });

  it("支持筛选到空态并可重置恢复", async () => {
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByText("当前筛选 2 / 2 条任务")).toBeInTheDocument();

    await user.selectOptions(
      screen.getByRole("combobox", { name: "任务状态筛选" }),
      "failed"
    );
    expect(screen.getByText("当前筛选 1 / 2 条任务")).toBeInTheDocument();

    await user.selectOptions(
      screen.getByRole("combobox", { name: "任务节点筛选" }),
      "2"
    );
    expect(screen.getByText("当前筛选 0 / 2 条任务")).toBeInTheDocument();
    expect(screen.getByText("没有符合条件的任务")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "重置" }));
    expect(screen.getByText("当前筛选 2 / 2 条任务")).toBeInTheDocument();
  });

  it("日志入口使用链接语义跳转到对应任务日志页", () => {
    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByRole("link", { name: "查看日志：每日备份任务 (#101)" }))
      .toHaveAttribute("href", "/app/logs?task=101");
  });

  it("重置筛选时会同时清空全局搜索并恢复任务列表", async () => {
    const user = userEvent.setup();
    const setGlobalSearchMock = vi.fn((value: string) => {
      createContext({
        globalSearch: value,
        setGlobalSearch: setGlobalSearchMock,
      });
    });

    createContext({
      globalSearch: "does-not-match",
      setGlobalSearch: setGlobalSearchMock,
    });

    const view = render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByText("当前筛选 0 / 2 条任务")).toBeInTheDocument();
    expect(screen.getByText("没有符合条件的任务")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "重置" }));

    expect(setGlobalSearchMock).toHaveBeenCalledWith("");

    view.rerender(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByText("当前筛选 2 / 2 条任务")).toBeInTheDocument();
    expect(screen.getByText("每日备份任务")).toBeInTheDocument();
  });

  it("任务标题优先显示 task.name，搜索也命中 task.name", async () => {
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    // 标题显示 task.name 而非 policyName
    expect(screen.getByText("每日备份任务")).toBeInTheDocument();
    expect(screen.getByText("手动同步")).toBeInTheDocument();

    // 搜索 task.name 能命中
    const searchInput = screen.getByRole("textbox", { name: "任务关键词筛选" });
    await user.type(searchInput, "手动同步");
    expect(screen.getByText("当前筛选 1 / 2 条任务")).toBeInTheDocument();
  });

  it("无 cronSpec 的任务显示手动标识", () => {
    createContext({
      tasks: [
        {
          id: 201,
          name: "手动任务",
          policyName: "手动任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "pending" as const,
          progress: 0,
          startedAt: "-",
          nextRunAt: "2099-12-31 23:59:00",
          speedMbps: 0,
        },
        {
          id: 202,
          name: "定时任务",
          policyName: "定时任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          cronSpec: "0 */2 * * *",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    const badges = screen.getAllByText("手动");
    expect(badges.length).toBeGreaterThanOrEqual(1);
    const scheduledBadges = screen.getAllByText("定时");
    expect(scheduledBadges.length).toBeGreaterThanOrEqual(1);
    expect(within(screen.getByRole("article", { name: "手动任务" })).queryByText(/2099-12-31/)).not.toBeInTheDocument();
  });

  it.each(["cards", "list"] as const)("%s 视图常显 cron 原文、保守自然语言和时间基准，并随语言切换", async (view) => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify(view));
    const scheduled = (id: number, name: string, cronSpec: string) => ({
      id,
      name,
      policyName: name,
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "success" as const,
      progress: 100,
      startedAt: "2026-02-24 10:00:00",
      nextRunAt: `2026-03-0${id - 300} 02:00:00`,
      cronSpec,
      speedMbps: 0,
    });
    createContext({
      tasks: [
        scheduled(301, "每日任务", "0 2 * * *"),
        scheduled(302, "月日加星期任务", "0 2 1 * 1"),
        scheduled(303, "指定时区任务", "CRON_TZ=Asia/Shanghai 0 2 * * *"),
        {
          id: 304,
          name: "手动任务",
          policyName: "手动任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "pending" as const,
          progress: 0,
          startedAt: "-",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    try {
      await i18n.changeLanguage("zh");
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      const scope = view === "list" ? within(screen.getByRole("table")) : screen;

      expect(scope.getByText("0 2 * * *")).toBeInTheDocument();
      expect(scope.getByText("每天 02:00 执行（UTC）")).toBeInTheDocument();
      // DOM 与 DOW 同时受限：不得解释成“每周一 02:00”，只展示原表达式。
      expect(scope.getByText("0 2 1 * 1")).toBeInTheDocument();
      expect(scope.getAllByText(/0 2 1 \* 1/)).toHaveLength(1);
      expect(scope.queryByText(i18n.t("cron.weeklyDaysAtTime", { days: i18n.t("cron.weekdayNames.1"), time: "02:00" }))).not.toBeInTheDocument();
      expect(scope.getByText("UTC")).toBeInTheDocument();
      expect(scope.getByText("每天 02:00 执行（Asia/Shanghai）")).toBeInTheDocument();
      // 服务端 nextRunAt 原样展示，不被前端估算覆盖。
      expect(scope.getByText(/2026-03-01 02:00:00/)).toBeInTheDocument();

      await act(async () => {
        await i18n.changeLanguage("en");
      });
      expect(scope.getByText("Daily at 02:00 (UTC)")).toBeInTheDocument();
      expect(scope.getByText("Daily at 02:00 (Asia/Shanghai)")).toBeInTheDocument();
    } finally {
      await act(async () => {
        await i18n.changeLanguage("zh");
      });
    }
  });

  it.each(["cards", "list"] as const)("%s 视图展示当前节点最近完成时间与耗时，缺失元数据不借用创建/开始时间", async (view) => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify(view));
    const timed = (id: number, name: string, overrides: Record<string, unknown>) => ({
      id,
      name,
      policyName: name,
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "success" as const,
      progress: 100,
      startedAt: "-",
      speedMbps: 0,
      ...overrides,
    });
    createContext({
      tasks: [
        // 运行中：保留上一次已完成运行的时间与耗时，开始时间仍是本次运行。
        timed(401, "运行中任务", {
          status: "running",
          progress: 40,
          hasActiveRun: true,
          startedAt: "2026-03-02 08:00:00",
          lastRunAt: "2026-03-02 08:00:00",
          lastFinishedAt: "2026-03-01 08:00:05",
          lastDurationMs: 125000,
        }),
        timed(402, "零耗时任务", { lastFinishedAt: "2026-03-01 09:00:00", lastDurationMs: 0 }),
        // 无完成运行：createdAt/startedAt 不能冒充完成时间，孤立耗时也没有对应运行身份。
        timed(403, "无完成记录", {
          status: "pending",
          progress: 0,
          createdAt: "2026-02-01 00:00:00",
          startedAt: "2026-02-01 00:00:00",
          lastDurationMs: 3000,
        }),
        timed(404, "缺少耗时", { lastFinishedAt: "2026-03-01 10:00:00" }),
      ] as unknown as Record<string, unknown>[],
    });

    try {
      await i18n.changeLanguage("zh");
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      const scope = view === "list" ? within(screen.getByRole("table")) : screen;

      expect(scope.getByText("开始：2026-03-02 08:00:00")).toBeInTheDocument();
      expect(scope.getByText("最近完成：2026-03-01 08:00:05")).toBeInTheDocument();
      expect(scope.getByText("最近耗时：2m 5s")).toBeInTheDocument();
      expect(scope.getByText("最近完成：2026-03-01 09:00:00")).toBeInTheDocument();
      expect(scope.getByText("最近耗时：0ms")).toBeInTheDocument();
      expect(scope.getByText("最近完成：2026-03-01 10:00:00")).toBeInTheDocument();
      expect(scope.getAllByText("最近完成：—")).toHaveLength(1);
      expect(scope.getAllByText("最近耗时：—")).toHaveLength(2);
      expect(scope.queryByText(/最近完成：2026-02-01/)).not.toBeInTheDocument();
      expect(scope.queryByText("最近耗时：3s")).not.toBeInTheDocument();

      await act(async () => {
        await i18n.changeLanguage("en");
      });
      expect(scope.getByText("Last completed: 2026-03-01 08:00:05")).toBeInTheDocument();
      expect(scope.getByText("Last duration: 2m 5s")).toBeInTheDocument();
      expect(scope.getByText("Last duration: 0ms")).toBeInTheDocument();
      expect(scope.getAllByText("Last completed: —")).toHaveLength(1);
      expect(scope.getAllByText("Last duration: —")).toHaveLength(2);
    } finally {
      await act(async () => {
        await i18n.changeLanguage("zh");
      });
    }
  });

  it("点击编辑按钮打开编辑弹窗，保存成功后调用 updateTask", async () => {
    const updateTaskMock = vi.fn().mockResolvedValue(undefined);
    createContext({ updateTask: updateTaskMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));

    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();
    expect(screen.getByTestId("editing-task-id")).toHaveTextContent("102");

    await user.click(screen.getByTestId("edit-save-btn"));
    expect(updateTaskMock).toHaveBeenCalledWith(102, expect.objectContaining({ name: "新名称" }));
  });

  it("点击新建任务按钮打开创建弹窗，保存成功后调用 createTask", async () => {
    const createTaskMock = vi.fn().mockResolvedValue(201);
    createContext({ createTask: createTaskMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    // 点击新建任务按钮（工具栏中带 + 图标的按钮）
    await user.click(screen.getByRole("button", { name: "新建任务" }));

    // 创建弹窗出现
    expect(screen.getByTestId("create-dialog")).toBeInTheDocument();

    // 点击保存（弹窗内）
    await user.click(screen.getByTestId("create-save-btn"));

    expect(createTaskMock).toHaveBeenCalledWith(
      expect.objectContaining({ name: "新任务", nodeId: 1 })
    );
  });

  it("点击触发按钮调用 triggerTask", async () => {
    const triggerTaskMock = vi.fn().mockResolvedValue(undefined);
    createContext({ triggerTask: triggerTaskMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    const card = screen.getByRole("article", { name: "手动同步" });
    await user.click(within(card).getByRole("button", { name: /^(立即备份|立即执行)$/ }));

    expect(triggerTaskMock).toHaveBeenCalledWith(102, expect.any(Function), { revision: "102", policyRevision: "202" });
    expect((triggerTaskMock.mock.calls[0]?.[1] as () => boolean)()).toBe(true);
  });

  it("triggers an ordinary backup without two-factor authentication and scopes the enrollment notice", async () => {
    authRef.current.totpEnabled = false;
    authRef.current.role = "operator";
    const triggerTaskMock = vi.fn().mockResolvedValue(26);
    const retryTaskMock = vi.fn().mockResolvedValue(undefined);
    createContext({ triggerTask: triggerTaskMock, retryTask: retryTaskMock });
    vi.mocked(toast.success).mockClear();
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>,
    );

    await user.click(within(screen.getByRole("article", { name: "手动同步" })).getByRole("button", { name: /^(立即备份|立即执行)$/ }));

    expect(triggerTaskMock).toHaveBeenCalledWith(102, expect.any(Function), { revision: "102", policyRevision: "202" });
    expect((triggerTaskMock.mock.calls[0]?.[1] as () => boolean)()).toBe(true);
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith(i18n.t("tasks.admittedRun", { id: 102, runId: 26 }), expect.objectContaining({ action: expect.anything() })));
    expect(screen.getByText(i18n.t("tasks.triggerPrerequisiteNotice"))).toBeInTheDocument();
    expect(screen.queryByText(i18n.t("stepUp.prerequisiteNotice"))).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: /stepUp.enableTOTP|启用两步验证|Enable two-factor/ })).toHaveAttribute(
      "href",
      "/app/settings?tab=account",
    );

    const retry = screen.getByRole("button", { name: "重试" });
    await user.click(retry);
    expect(retryTaskMock).not.toHaveBeenCalled();
  });

  it.each(["admin", "operator", "viewer"] as const)("keeps remediation scoped to the failed task for %s", (role) => {
    createContext({
      policies: [{ id: 1, appCredentialId: 5 }],
      tasks: [taskFixture({
        id: 101,
        name: "每日备份任务",
        policyId: 1,
        nodeId: 1,
        status: "failed",
        lastError: "SSH 连接失败: dial tcp 10.0.0.1:22",
      })],
    });
    authRef.current = { ...authRef.current, role };
    render(<MemoryRouter initialEntries={["/app/tasks?taskIds=101"]}><TasksPage /></MemoryRouter>);
    const task = within(screen.getByRole("article", { name: "每日备份任务" }));
    expect(task.getByRole("link", { name: "排查此节点的连接" })).toHaveAttribute("href", "/app/nodes?nodeId=1&returnTask=101");
    expect(task.queryByRole("button", { name: i18n.t("tasks.viewFailureHistory") })).not.toBeInTheDocument();
    expect(task.getByRole("link", { name: i18n.t("tasks.viewPolicy") })).toHaveAttribute("href", "/app/policies?policyId=1&returnTask=101");
    const credential = task.queryByRole("link", { name: "应用凭据 #5" });
    if (role === "admin") expect(credential).toHaveAttribute("href", "/app/credentials?credentialId=5&returnTask=101");
    else expect(credential).toBeNull();
  });

  it.each(["zh", "en"] as const)("offers run history without raw error or node link for an unrecognized failure in %s", async (language) => {
    const user = userEvent.setup();
    const rawError = "open /secret/sqlite.db: no such file";
    try {
      await i18n.changeLanguage(language);
      createContext({
        policies: [{ id: 1, appCredentialId: 5 }],
        tasks: [taskFixture({
          id: 101,
          name: "SQLite 组合任务",
          policyId: 1,
          nodeId: 1,
          status: "failed",
          lastError: rawError,
        })],
      });
      nodesRef.current = { ...nodesRef.current, nodes: [], nodesError: "nodes down" };
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      const task = within(screen.getByRole("article", { name: "SQLite 组合任务" }));
      expect(task.getByText(i18n.t("taskErrors.unknown"))).toBeInTheDocument();
      expect(task.queryByText(rawError)).not.toBeInTheDocument();
      expect(task.queryByText(/\/secret\/sqlite\.db/)).not.toBeInTheDocument();
      expect(task.queryByRole("link", { name: i18n.t("accessRecovery.troubleshoot") })).not.toBeInTheDocument();
      expect(task.getByRole("link", { name: i18n.t("tasks.viewPolicy") })).toHaveAttribute("href", "/app/policies?policyId=1&returnTask=101");
      expect(task.getByRole("link", { name: i18n.t("accessRecovery.credential", { id: 5 }) })).toHaveAttribute("href", "/app/credentials?credentialId=5&returnTask=101");

      const historyBtn = task.getByRole("button", { name: i18n.t("tasks.viewFailureHistory") });
      await user.click(historyBtn);
      const dialog = await screen.findByRole("dialog");
      expect(within(dialog).getByTestId("task-run-history")).toBeInTheDocument();
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      await waitFor(() => expect(historyBtn).toHaveFocus());
    } finally {
      await i18n.changeLanguage("zh");
    }
  });

  it("shows node link only for classified SSH auth errors and neither link for disk space errors", () => {
    createContext({
      tasks: [
        taskFixture({ id: 101, name: "认证失败任务", nodeId: 1, status: "failed", lastError: "SSH 认证失败: key rejected" }),
        taskFixture({ id: 102, name: "空间不足任务", nodeId: 2, status: "failed", lastError: "目标目录可用空间不足: 10MB" }),
      ],
    });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const authCard = within(screen.getByRole("article", { name: "认证失败任务" }));
    expect(authCard.getByRole("link", { name: "排查此节点的连接" })).toHaveAttribute("href", "/app/nodes?nodeId=1&returnTask=101");
    expect(authCard.queryByRole("button", { name: i18n.t("tasks.viewFailureHistory") })).not.toBeInTheDocument();

    const diskCard = within(screen.getByRole("article", { name: "空间不足任务" }));
    expect(diskCard.queryByRole("link", { name: "排查此节点的连接" })).not.toBeInTheDocument();
    expect(diskCard.queryByRole("button", { name: i18n.t("tasks.viewFailureHistory") })).not.toBeInTheDocument();
  });
  it("offers account security when a protected trigger needs two-factor enrollment", async () => {
    authRef.current.totpEnabled = false;
    const triggerTaskMock = vi.fn().mockRejectedValue(new StepUpPrerequisiteError());
    createContext({ triggerTask: triggerTaskMock });
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>,
    );

    await user.click(within(screen.getByRole("article", { name: "手动同步" })).getByRole("button", { name: /^(立即备份|立即执行)$/ }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledTimes(1));
    const [message, options] = vi.mocked(toast.error).mock.calls[0] as unknown as [string, { action: { label: string; onClick: () => void } }];
    expect(message).toBe(i18n.t("tasks.triggerProtectedTotpRequired", { id: 102 }));
    expect(options.action.label).toBe(i18n.t("settings.tabs.account"));
    options.action.onClick();
    expect(navigateMock).toHaveBeenCalledWith("/app/settings?tab=account", { state: { securityReturnTo: "/app/tasks?taskIds=102" } });
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("does not confirm a batch trigger when two-factor authentication is disabled", async () => {
    authRef.current.totpEnabled = false;
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>,
    );

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));

    expect(confirmMock).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(batchTriggerMock).not.toHaveBeenCalled();
  });

  it("批量触发会先申请任务级授权，再触发任务", async () => {
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({ refreshTasks: refreshTasksMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));

    expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({
      title: "批量触发任务",
      description: expect.stringContaining("手动同步 (#102)"),
    }));
    expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({
      description: expect.stringMatching(/共 2 个任务，涉及 \d 个节点；每个任务按当前配置完整运行一次/),
    }));
    expect(withStepUpMock).toHaveBeenCalledTimes(1);
    expect(useStepUpActionMock).toHaveBeenCalledWith(
      STEP_UP_ACTIONS.taskBatchTrigger,
      oneShotStepUpOptions,
    );
    expect(withStepUpMock).toHaveBeenCalledWith(expect.any(Function));
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).toHaveBeenCalledWith("test-token", {
      taskIds: [102, 101],
      reason: "批量触发 2 个任务",
      requestedTtlSeconds: 600,
    }, "step-up-marker");
    expect(batchTriggerMock).toHaveBeenCalledWith("test-token", [102, 101], "step-up-marker", [
      { taskId: 102, expectedRevision: "102", expectedPolicyRevision: "202" },
      { taskId: 101, expectedRevision: "101", expectedPolicyRevision: "201" },
    ]);
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant.mock.invocationCallOrder[0]).toBeLessThan(batchTriggerMock.mock.invocationCallOrder[0]);
  });

  it.each(["paused", "edited", "policy edited"])("rejects the entire batch if a task was %s remotely during the grant", async (change) => {
    const user = userEvent.setup();
    const tasks = [taskFixture({ id: 301, name: "甲", revision: "101" }), taskFixture({ id: 302, name: "乙", revision: "102" })];
    createContext({ tasks });
    apiClientMock.getTasks.mockResolvedValueOnce(tasks).mockResolvedValueOnce([
      tasks[0], { ...tasks[1], ...(change === "edited" ? { revision: "103" } : change === "policy edited" ? { policyRevision: "201" } : { enabled: false }) },
    ]);
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    for (const name of ["甲", "乙"]) await user.click(screen.getByRole("checkbox", { name: `选择任务 ${name}` }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));
    await waitFor(() => expect(apiClientMock.getTasks).toHaveBeenCalledTimes(2));
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).toHaveBeenCalledTimes(1);
    expect(batchTriggerMock).not.toHaveBeenCalled();
    expect(toast.error).toHaveBeenCalledWith(expect.stringContaining(i18n.t("tasks.actionChanged")));
  });

  it("rejects a policy edit found before requesting the batch grant", async () => {
    const user = userEvent.setup();
    const tasks = [taskFixture({ id: 301, name: "甲", revision: "101", policyRevision: "200" })];
    createContext({ tasks });
    apiClientMock.getTasks.mockResolvedValueOnce([{ ...tasks[0], policyRevision: "201" }]);
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("checkbox", { name: "选择任务 甲" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(expect.stringContaining(i18n.t("tasks.actionChanged"))));
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(batchTriggerMock).not.toHaveBeenCalled();
  });

  it.each(["revision", "policyRevision"])("does not grant a batch without the confirmed %s", async (missing) => {
    const user = userEvent.setup();
    createContext({ tasks: [taskFixture({ id: 301, name: "甲", [missing]: undefined })] });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("checkbox", { name: "选择任务 甲" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(batchTriggerMock).not.toHaveBeenCalled();
    expect(toast.error).toHaveBeenCalledWith(i18n.t("tasks.actionChanged"));
  });

  it("freezes batch membership through step-up and refuses a task paused before admission", async () => {
    const user = userEvent.setup();
    const tasks = [{ id: 102, name: "手动同步", revision: "102", policyName: "手动同步", nodeId: 2, nodeName: "node-dr-2", status: "success", enabled: true, progress: 100, speedMbps: 0, startedAt: "—" }];
    createContext({ tasks });
    const proof = createDeferred<void>();
    withStepUpMock.mockImplementationOnce(async (fn: (proof: string) => Promise<unknown>) => {
      await proof.promise;
      return fn("proof");
    });
    const page = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    await waitFor(() => expect(withStepUpMock).toHaveBeenCalled());
    tasksRef.current.tasks = [{ ...tasks[0], enabled: false }];
    page.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => proof.resolve());
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(batchTriggerMock).not.toHaveBeenCalled();
  });

  it("hasActiveRun 为 true 时启动 5 秒轮询（覆盖 restore 场景）", async () => {
    vi.useFakeTimers();
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({
      tasks: [
        {
          id: 301,
          name: "恢复中的任务",
          policyName: "恢复中的任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const, // restore 不改变 Task.status
          progress: 25,
          hasActiveRun: true, // 有活跃的 restore run
          startedAt: "2026-02-24 10:00:00",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
      refreshTasks: refreshTasksMock,
      tasksLoading: false,
      tasksError: null,
      tasksLoaded: true,
    });

    const view = render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    // 初始加载会调用 refreshTasks，清除计数
    refreshTasksMock.mockClear();

    // 推进 5 秒，应触发轮询
    await act(async () => { await vi.advanceTimersByTimeAsync(5_100); });
    expect(refreshTasksMock).toHaveBeenCalled();

    view.unmount();
    refreshTasksMock.mockClear();
    await act(async () => { await vi.advanceTimersByTimeAsync(5_100); });
    expect(refreshTasksMock).not.toHaveBeenCalled();
  });

  it("所有任务完成且无活跃 run 时不启动 5 秒轮询", async () => {
    vi.useFakeTimers();
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({
      tasks: [
        {
          id: 302,
          name: "已完成任务",
          policyName: "已完成任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          // hasActiveRun 缺省为 undefined（无活跃 run）
          startedAt: "2026-02-24 10:00:00",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
      refreshTasks: refreshTasksMock,
      tasksLoading: false,
      tasksError: null,
      tasksLoaded: true,
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    refreshTasksMock.mockClear();

    // 推进 10 秒，不应触发轮询
    await act(async () => { await vi.advanceTimersByTimeAsync(10_100); });
    expect(refreshTasksMock).not.toHaveBeenCalled();
  });

  it("Restic 执行历史用资产工作区深链替代快照浏览/搜索弹层", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        {
          id: 401,
          name: "Restic 备份任务",
          policyName: "Restic 备份",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "restic",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await user.click(screen.getByRole("button", { name: "查看 Restic 备份任务 (#401) 执行历史" }));

    expect(screen.getByRole("link", { name: /查看此任务的备份|view this task’s backups/i }))
      .toHaveAttribute("href", "/app/backups/data?taskId=401");
    expect(screen.getByRole("link", { name: "搜索文件" }))
      .toHaveAttribute("href", "/app/backups/data?view=search&taskId=401");
    expect(screen.getByRole("link", { name: "选择恢复点" }))
      .toHaveAttribute("href", "/app/backups/recovery?taskId=401");
    expect(screen.queryByRole("button", { name: "浏览快照" })).not.toBeInTheDocument();
    // Snapshot comparison is retired: the history dialog offers no compare toggle.
    expect(within(screen.getByRole("dialog")).queryByRole("button", { name: /对比|比较|compare/i }))
      .not.toBeInTheDocument();
    expect(screen.getByTestId("task-run-history")).toBeInTheDocument();
  });

  it("Rsync 恢复入口进入 /app/backups/recovery，不再挂载旧恢复对话框", async () => {
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({
      tasks: [
        {
          id: 501,
          name: "rsync 备份任务",
          policyName: "rsync 备份",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "rsync",
          rsyncSource: "/data",
          rsyncTarget: "/backup/data",
          rsyncPublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            capabilityRevision: 1,
            taskRevision: "9007199254740993",
            seedFullCopyRequired: false,
          },
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
      refreshTasks: refreshTasksMock,
      tasksLoading: false,
      tasksError: null,
      tasksLoaded: true,
    });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    refreshTasksMock.mockClear();

    await user.click(screen.getByRole("button", { name: "查看 rsync 备份任务 (#501) 执行历史" }));

    const restoreLink = screen.getByRole("link", { name: "选择恢复点" });
    expect(restoreLink).toHaveAttribute("href", "/app/backups/recovery?taskId=501");
    expect(restoreLink.getAttribute("href")).not.toMatch(/snapshot|path|query/);
    expect(screen.queryByRole("button", { name: "选择恢复点" })).not.toBeInTheDocument();
    expect(refreshTasksMock).not.toHaveBeenCalled();
  });

  it.each([
    { name: "本地来源", isRemoteNode: false, localVersioningSupported: true, remoteVersioningSupported: undefined },
    { name: "已支持的 SSH 来源", isRemoteNode: true, localVersioningSupported: false, remoteVersioningSupported: true },
  ])("管理员可从 $name 的 Rsync 任务菜单打开版本化迁移", async ({ name, isRemoteNode, ...capabilities }) => {
    const user = userEvent.setup();
    const task = legacyRsyncTask(601, name);
    createContext({ tasks: [{
      ...task,
      isRemoteNode,
      rsyncTarget: "/backups/data",
      rsyncPublication: { ...task.rsyncPublication, ...capabilities },
    }] });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, name);
    await user.click(await screen.findByRole("menuitem", { name: "保留多个版本…" }));
    expect(screen.getByTestId("rsync-versioning-dialog")).toHaveTextContent("601");
  });

  it("Rsync 版本化入口不混用本地与 SSH 来源能力，也不开放远端目标", async () => {
    const user = userEvent.setup();
    const remote = legacyRsyncTask(604, "仅有本地能力的 SSH 来源", { isRemoteNode: true });
    const local = legacyRsyncTask(605, "仅有 SSH 能力的本地来源");
    const remoteTarget = legacyRsyncTask(606, "远端目标", { isRemoteNode: true, rsyncTarget: "host:/backups" });
    createContext({ tasks: [
      remote,
      { ...local, rsyncPublication: { ...local.rsyncPublication, localVersioningSupported: false, remoteVersioningSupported: true } },
      { ...remoteTarget, rsyncPublication: { ...remoteTarget.rsyncPublication, localVersioningSupported: false, remoteVersioningSupported: false } },
    ] });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    for (const task of [remote, local, remoteTarget]) {
      await openTaskMoreMenu(user, task.name);
      expect(await screen.findByRole("menuitem", { name: "查看备份文件" })).toBeInTheDocument();
      const entry = screen.getByRole("menuitem", { name: "保留多个版本…" });
      expect(entry).toHaveAttribute("aria-disabled", "true");
      expect(entry).toHaveAccessibleDescription(i18n.t("tasks.versioningUnavailable.unsupported"));
      await user.click(entry);
      expect(screen.queryByTestId("rsync-versioning-dialog")).not.toBeInTheDocument();
      await user.keyboard("{Escape}");
    }
  });

  it("管理员可在卡片视图查看 Rclone publication 状态并打开版本化管理", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        {
          id: 611,
          name: "Rclone 归档任务",
          policyName: "Rclone 归档任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-07-16 20:00:00",
          executorType: "rclone",
          rclonePublication: {
            mode: "versioned_prefix",
            state: "ready",
            reasonCode: "ready",
            taskRevision: "9007199254740993",
            bindingRevision: "1",
            capabilityRevision: "2",
            consistencyClass: "observationally_stable",
            hashFidelity: "download_verified_bytes",
            estimatedReadBytes: "4096",
            apiCostClass: "moderate",
            storageCostClass: "low",
            egressCostClass: "high",
            encryptionProfile: "none",
            kmsKeyStatus: "not_applicable",
            kmsReadKeyCount: 0,
            rollbackLocatorPresent: true,
            rollbackCapability: "clean_available",
          },
          speedMbps: 0,
        },
      ],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    expect(screen.getByText("已就绪")).toBeInTheDocument();
    await openTaskMoreMenu(user, "Rclone 归档任务");
    await user.click(await screen.findByRole("menuitem", { name: "保留多个版本…" }));
    expect(screen.getByTestId("rclone-versioning-dialog")).toHaveTextContent("611");
  });

  it("Rclone 版本化管理入口也出现在列表视图", async () => {
    const user = userEvent.setup();
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    createContext({
      tasks: [
        {
          id: 612,
          name: "Rclone 列表任务",
          policyName: "Rclone 列表任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-07-16 20:00:00",
          executorType: "rclone",
          rclonePublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            taskRevision: "9007199254740993",
            bindingRevision: "0",
            capabilityRevision: "0",
            consistencyClass: "not_evaluated",
            hashFidelity: "not_evaluated",
            estimatedReadBytes: "0",
            apiCostClass: "not_evaluated",
            storageCostClass: "not_evaluated",
            egressCostClass: "not_evaluated",
            encryptionProfile: "none",
            kmsKeyStatus: "not_applicable",
            kmsReadKeyCount: 0,
            rollbackLocatorPresent: false,
            rollbackCapability: "preparation_only",
          },
          speedMbps: 0,
        },
      ],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    const table = screen.getByRole("table");
    await openTaskMoreMenu(user, "Rclone 列表任务", table);
    await user.click(await screen.findByRole("menuitem", { name: "保留多个版本…" }));
    expect(screen.getByTestId("rclone-versioning-dialog")).toHaveTextContent("612");
  });

  it("非管理员看到 Rsync 多版本需要管理员，不能打开", async () => {
    authRef.current = {
      token: "test-token",
      username: "operator",
      role: "operator",
      logout: vi.fn(),
    };
    createContext({
      tasks: [
        {
          id: 602,
          name: "受限 Rsync 任务",
          policyName: "受限 Rsync 任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "rsync",
          isRemoteNode: false,
          rsyncPublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            capabilityRevision: 1,
            taskRevision: "9007199254740993",
            seedFullCopyRequired: false,
            localVersioningSupported: true,
          },
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await openTaskMoreMenu(user, "受限 Rsync 任务");
    const entry = await screen.findByRole("menuitem", { name: "保留多个版本…" });
    expect(entry).toHaveAttribute("aria-disabled", "true");
    expect(entry).toHaveAccessibleDescription(i18n.t("tasks.versioningUnavailable.admin"));
    await user.click(entry);
    expect(screen.queryByTestId("rsync-versioning-dialog")).not.toBeInTheDocument();
  });

  it("非管理员看到 Rclone 多版本需要管理员，不能打开", async () => {
    authRef.current = {
      token: "test-token",
      username: "operator",
      role: "operator",
      logout: vi.fn(),
    };
    createContext({
      tasks: [
        {
          id: 613,
          name: "受限 Rclone 任务",
          policyName: "受限 Rclone 任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-07-16 20:00:00",
          executorType: "rclone",
          rclonePublication: {
            mode: "legacy_mutable",
            state: "legacy",
            reasonCode: "legacy",
            taskRevision: "1",
            bindingRevision: "0",
            capabilityRevision: "0",
            consistencyClass: "not_evaluated",
            hashFidelity: "not_evaluated",
            estimatedReadBytes: "0",
            apiCostClass: "not_evaluated",
            storageCostClass: "not_evaluated",
            egressCostClass: "not_evaluated",
            encryptionProfile: "none",
            kmsKeyStatus: "not_applicable",
            kmsReadKeyCount: 0,
            rollbackLocatorPresent: false,
            rollbackCapability: "preparation_only",
          },
          speedMbps: 0,
        },
      ],
    });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await openTaskMoreMenu(user, "受限 Rclone 任务");
    const entry = await screen.findByRole("menuitem", { name: "保留多个版本…" });
    expect(entry).toHaveAttribute("aria-disabled", "true");
    expect(entry).toHaveAccessibleDescription(i18n.t("tasks.versioningUnavailable.admin"));
    await user.click(entry);
    expect(screen.queryByTestId("rclone-versioning-dialog")).not.toBeInTheDocument();
  });

  it("缺少安全 publication 摘要时隐藏旧 Rsync 恢复入口", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        {
          id: 603,
          name: "未分类 Rsync 任务",
          policyName: "未分类 Rsync 任务",
          nodeId: 1,
          nodeName: "node-prod-1",
          status: "success" as const,
          progress: 100,
          startedAt: "2026-02-24 10:00:00",
          executorType: "rsync",
          speedMbps: 0,
        },
      ] as unknown as Record<string, unknown>[],
    });

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await user.click(screen.getByRole("button", { name: "查看 未分类 Rsync 任务 (#603) 执行历史" }));
    expect(screen.queryByRole("button", { name: "选择恢复点" })).not.toBeInTheDocument();
  });

  it.each(["policyId=1", "taskIds=101"])("%s 不显示已忽略的筛选，显示全部时清除旧条件", async (query) => {
    window.localStorage.setItem("xirang.tasks.status", "success");
    window.localStorage.setItem("xirang.tasks.node", "2");
    window.localStorage.setItem("xirang.tasks.keyword", "手动同步");
    createContext();
    const user = userEvent.setup();
    render(
      <MemoryRouter initialEntries={["/app/tasks?" + query]}>
        <TasksPage />
      </MemoryRouter>
    );

    // 任务 101 属于策略 1 且已失败，保存的“成功”筛选原本会把它隐藏。
    expect(screen.getByLabelText(i18n.t("tasks.statusFilterAriaLabel"))).toHaveValue("all");
    expect(screen.getByLabelText(i18n.t("tasks.nodeFilterAriaLabel"))).toHaveValue("all");
    expect(screen.getByLabelText(i18n.t("tasks.searchAriaLabel"))).toHaveValue("");
    expect(screen.getByRole("article", { name: "每日备份任务" })).toBeInTheDocument();
    expect(screen.queryByRole("article", { name: "手动同步" })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "显示全部任务" }));
    expect(await screen.findByRole("article", { name: "手动同步" })).toBeInTheDocument();
    expect(await screen.findByRole("article", { name: "每日备份任务" })).toBeInTheDocument();
  });

  it("忽略无效的策略链接参数", () => {
    createContext();
    render(
      <MemoryRouter initialEntries={["/app/tasks?policyId=1abc"]}>
        <TasksPage />
      </MemoryRouter>
    );
    expect(screen.getByRole("article", { name: "每日备份任务" })).toBeInTheDocument();
    expect(screen.getByRole("article", { name: "手动同步" })).toBeInTheDocument();
  });

  it("updateTask 失败时不关闭弹窗且显示错误 toast", async () => {
    const { toast } = await import("@/components/ui/toast-sonner");
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const updateTaskMock = vi.fn().mockRejectedValue(new Error("更新任务失败"));
    createContext({ updateTask: updateTaskMock });
    const user = userEvent.setup();

    render(
      <MemoryRouter>
        <TasksPage />
      </MemoryRouter>
    );

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));

    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();

    await user.click(screen.getByTestId("edit-save-btn"));

    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();
    expect(toast.error).toHaveBeenCalled();
    expect(toast.success).not.toHaveBeenCalledWith(expect.stringContaining("已更新"));
  });

  function taskFixture(overrides: Record<string, unknown>) {
    return {
      id: 1,
      name: "任务",
      revision: "100",
      policyRevision: "200",
      policyId: 1,
      policyName: "策略",
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "success" as const,
      progress: 100,
      startedAt: "2026-02-24 10:00:00",
      nextRunAt: "2026-02-24 22:00:00",
      speedMbps: 1,
      enabled: true,
      ...overrides,
    };
  }

  function expectWriteActionsAbsent() {
    expect(screen.queryByRole("button", { name: "新建任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /更多操作/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "停止" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "启用任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重试" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^(立即备份|立即执行)$/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: "全选当前可见" })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: /选择任务/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /批量操作/ })).not.toBeInTheDocument();
  }

  it("keeps operator card mutations and single-task trigger", async () => {
    authRef.current.role = "operator";
    const updateTask = vi.fn().mockResolvedValue(undefined);
    const pauseTask = vi.fn().mockResolvedValue(undefined);
    const retryTask = vi.fn().mockResolvedValue(undefined);
    const triggerTask = vi.fn().mockResolvedValue(undefined);
    createContext({ updateTask, pauseTask, retryTask, triggerTask });
    const user = userEvent.setup();

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    await user.click(screen.getByTestId("edit-save-btn"));
    expect(updateTask).toHaveBeenCalledWith(102, expect.objectContaining({ name: "新名称" }));

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "暂停任务" }));
    expect(pauseTask).toHaveBeenCalledWith(102, undefined);

    await user.click(screen.getByRole("button", { name: "重试" }));
    expect(retryTask).toHaveBeenCalledWith(101, expect.any(Function), { revision: "101", policyRevision: "201" });
    expect((retryTask.mock.calls[0]?.[1] as () => boolean)()).toBe(true);

    await user.click(within(screen.getByRole("article", { name: "手动同步" })).getByRole("button", { name: /^(立即备份|立即执行)$/ }));
    expect(triggerTask).toHaveBeenCalledWith(102, expect.any(Function), { revision: "102", policyRevision: "202" });
    expect((triggerTask.mock.calls[0]?.[1] as () => boolean)()).toBe(true);
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
  });

  it("keeps operator list delete and batch trigger grant", async () => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    authRef.current.role = "operator";
    const deleteTask = vi.fn().mockResolvedValue(true);
    createContext({ deleteTask });
    const user = userEvent.setup();

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const table = screen.getByRole("table");
    expect(table).toBeInTheDocument();
    expect(within(table).getByRole("checkbox", { name: "全选当前可见" })).toBeInTheDocument();
    await user.click(within(table).getByRole("checkbox", { name: "选择任务 手动同步" }));
    await openTaskMoreMenu(user, "手动同步", table);
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    const deleteDialog = await screen.findByRole("alertdialog");
    expect(deleteDialog).toHaveTextContent("手动同步");
    expect(deleteDialog).toHaveTextContent("#102");
    await user.click(within(deleteDialog).getByRole("button", { name: "删除任务" }));
    expect(deleteTask).toHaveBeenCalledWith(102);
    expect(within(table).getByRole("checkbox", { name: "选择任务 手动同步" })).not.toBeChecked();

    await user.click(within(table).getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(within(table).getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));
    expect(withStepUpMock).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).toHaveBeenCalledWith("test-token", {
      taskIds: [102, 101],
      reason: "批量触发 2 个任务",
      requestedTtlSeconds: 600,
    }, "step-up-marker"));
    await waitFor(() => expect(batchTriggerMock).toHaveBeenCalledWith("test-token", [102, 101], "step-up-marker", [
      { taskId: 102, expectedRevision: "102", expectedPolicyRevision: "202" },
      { taskId: 101, expectedRevision: "101", expectedPolicyRevision: "201" },
    ]));
  });

  it("keeps selection after an unconfirmed delete and permits a successful retry", async () => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    const firstDelete = createDeferred<boolean>();
    const deleteTask = vi.fn().mockReturnValueOnce(firstDelete.promise).mockResolvedValueOnce(true);
    createContext({ deleteTask });
    vi.mocked(toast.success).mockClear();
    const user = userEvent.setup();

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const table = screen.getByRole("table");
    const selection = within(table).getByRole("checkbox", { name: "选择任务 手动同步" });
    await user.click(selection);
    const menu = await openTaskMoreMenu(user, "手动同步", table);
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "删除任务" }));
    expect(deleteTask).toHaveBeenCalledWith(102);
    expect(menu).toBeDisabled();

    await act(async () => { firstDelete.resolve(false); });
    await waitFor(() => expect(menu).toBeEnabled());
    expect(selection).toBeChecked();
    expect(toast.success).not.toHaveBeenCalled();

    await openTaskMoreMenu(user, "手动同步", table);
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "删除任务" }));
    await waitFor(() => expect(selection).not.toBeChecked());
    expect(deleteTask).toHaveBeenCalledTimes(2);
    expect(toast.success).toHaveBeenCalledWith(i18n.t("tasks.deleteSuccess", { id: 102 }));
  });

  it("hides viewer write and trigger actions on cards and list without mutations or grants", async () => {
    authRef.current.role = "viewer";
    const createTask = vi.fn();
    const updateTask = vi.fn();
    const deleteTask = vi.fn();
    const triggerTask = vi.fn();
    const cancelTask = vi.fn();
    const retryTask = vi.fn();
    const pauseTask = vi.fn();
    const resumeTask = vi.fn();
    const skipNextTask = vi.fn();
    createContext({
      tasks: [
        taskFixture({ id: 102, name: "手动同步", policyName: "每小时备份", nodeId: 2, nodeName: "node-dr-2", status: "success" }),
        taskFixture({ id: 101, name: "每日备份任务", policyName: "每日备份", status: "failed", progress: 20, cronSpec: "0 0 * * *", lastError: "连接失败" }),
        taskFixture({ id: 103, name: "运行中的任务", status: "running", progress: 40, hasActiveRun: true }),
        taskFixture({ id: 104, name: "已暂停任务", enabled: false, status: "success" }),
      ],
      createTask,
      updateTask,
      deleteTask,
      triggerTask,
      cancelTask,
      retryTask,
      pauseTask,
      resumeTask,
      skipNextTask,
    });
    const user = userEvent.setup();
    const cards = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    expectWriteActionsAbsent();
    expect(screen.getByRole("link", { name: "查看 手动同步 (#102) 日志" })).toHaveAttribute("href", "/app/logs?task=102");
    await user.click(screen.getByRole("button", { name: "查看 手动同步 (#102) 执行历史" }));
    expect(screen.getByTestId("task-run-history")).toBeInTheDocument();
    expect(createTask).not.toHaveBeenCalled();
    expect(updateTask).not.toHaveBeenCalled();
    expect(deleteTask).not.toHaveBeenCalled();
    expect(triggerTask).not.toHaveBeenCalled();
    expect(cancelTask).not.toHaveBeenCalled();
    expect(retryTask).not.toHaveBeenCalled();
    expect(pauseTask).not.toHaveBeenCalled();
    expect(resumeTask).not.toHaveBeenCalled();
    expect(skipNextTask).not.toHaveBeenCalled();
    expect(withStepUpMock).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(batchTriggerMock).not.toHaveBeenCalled();

    cards.unmount();
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    const table = screen.getByRole("table");
    expect(table).toBeInTheDocument();
    expectWriteActionsAbsent();
    expect(within(table).getByRole("link", { name: "查看 手动同步 (#102) 日志" })).toBeInTheDocument();
    expect(within(table).getByRole("button", { name: "查看 手动同步 (#102) 执行历史" })).toBeInTheDocument();
    expect(withStepUpMock).not.toHaveBeenCalled();
    expect(batchTriggerMock).not.toHaveBeenCalled();
  });

  it("does not offer create when a viewer has no tasks", () => {
    authRef.current.role = "viewer";
    createContext({ tasks: [] });
    const cards = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByRole("button", { name: "新建任务" })).not.toBeInTheDocument();
    cards.unmount();

    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByRole("table")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "新建任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: "全选当前可见" })).not.toBeInTheDocument();
  });

  it("treats a null role as read-only", () => {
    authRef.current.role = null;
    const deleteTask = vi.fn();
    const triggerTask = vi.fn();
    createContext({ deleteTask, triggerTask });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expectWriteActionsAbsent();
    expect(screen.getByRole("button", { name: "查看 手动同步 (#102) 执行历史" })).toBeInTheDocument();
    expect(deleteTask).not.toHaveBeenCalled();
    expect(triggerTask).not.toHaveBeenCalled();
    expect(withStepUpMock).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
  });

  it("still closes the task editor for an admin", async () => {
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();
    await user.click(screen.getByTestId("edit-close-btn"));
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
  });

  it("drops an open editor on downgrade and does not restore it when write access returns", async () => {
    const pendingUpdate = createDeferred<void>();
    const updateTask = vi.fn().mockReturnValue(pendingUpdate.promise);
    createContext({ updateTask });
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();

    await act(async () => {
      pendingUpdate.resolve();
    });
    expect(toast.success).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();
    expect(updateTask).toHaveBeenCalledTimes(1);

    authRef.current.role = "admin";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    expect(screen.getByTestId("edit-dialog")).toBeInTheDocument();
  });

  it("removes a pause choice dialog on downgrade and does not reopen it", async () => {
    const pauseTask = vi.fn().mockResolvedValue(undefined);
    const skipNextTask = vi.fn().mockResolvedValue(undefined);
    createContext({ pauseTask, skipNextTask });
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "每日备份任务");
    await user.click(await screen.findByRole("menuitem", { name: "暂停任务…" }));
    expect(screen.getByRole("radiogroup", { name: "暂停定时任务" })).toBeInTheDocument();

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByRole("radiogroup", { name: "暂停定时任务" })).not.toBeInTheDocument();
    expect(pauseTask).not.toHaveBeenCalled();
    expect(skipNextTask).not.toHaveBeenCalled();

    authRef.current.role = "admin";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByRole("radiogroup", { name: "暂停定时任务" })).not.toBeInTheDocument();
  });

  it("does not delete after role leaves and returns while delete dialog was open", async () => {
    const deleteTask = vi.fn().mockResolvedValue(true);
    createContext({ deleteTask });
    vi.mocked(toast.success).mockClear();
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    expect(await screen.findByRole("alertdialog")).toBeInTheDocument();

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    authRef.current.role = "admin";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(deleteTask).not.toHaveBeenCalled();

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "删除任务" }));
    await waitFor(() => expect(deleteTask).toHaveBeenCalledTimes(1));
    expect(deleteTask).toHaveBeenCalledWith(102);
  });

  it("does not delete when the page unmounts during delete confirmation", async () => {
    const deleteTask = vi.fn().mockResolvedValue(true);
    createContext({ deleteTask });
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "删除任务" }));
    expect(await screen.findByRole("alertdialog")).toBeInTheDocument();
    view.unmount();

    expect(deleteTask).not.toHaveBeenCalled();
  });

  it("does not grant or trigger a batch after the role drops during confirmation", async () => {
    confirmMock.mockReset();
    confirmMock.mockResolvedValue(true);
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));
    await waitFor(() => expect(confirmMock).toHaveBeenCalledTimes(1));

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => {
      pendingConfirm.resolve(true);
    });

    expect(withStepUpMock).not.toHaveBeenCalled();
    expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).not.toHaveBeenCalled();
    expect(batchTriggerMock).not.toHaveBeenCalled();
  });

  it("does not continue a batch trigger after the grant if the identity changed", async () => {
    const pendingGrant = createDeferred<unknown>();
    apiClientMock.requestTaskBatchTriggerCredentialGrant.mockReturnValueOnce(pendingGrant.promise);
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));
    await waitFor(() => expect(apiClientMock.requestTaskBatchTriggerCredentialGrant).toHaveBeenCalledTimes(1));

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    authRef.current.role = "admin";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => {
      pendingGrant.resolve([{ id: 1, status: "active" }]);
    });

    expect(batchTriggerMock).not.toHaveBeenCalled();
    expect(toast.success).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();
  });

  it("keeps an operator trigger after StrictMode replay and drops drafts when the token changes", async () => {
    authRef.current.role = "operator";
    const pendingUpdate = createDeferred<void>();
    const updateTask = vi.fn().mockReturnValue(pendingUpdate.promise);
    const triggerTask = vi.fn().mockResolvedValue(undefined);
    createContext({ updateTask, triggerTask });
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();
    const user = userEvent.setup();
    const view = render(
      <StrictMode>
        <MemoryRouter><TasksPage /></MemoryRouter>
      </StrictMode>,
    );

    await user.click(within(screen.getByRole("article", { name: "手动同步" })).getByRole("button", { name: /^(立即备份|立即执行)$/ }));
    expect(triggerTask).toHaveBeenCalledTimes(1);
    expect(triggerTask).toHaveBeenCalledWith(102, expect.any(Function), { revision: "102", policyRevision: "202" });
    const triggerIsCurrent = triggerTask.mock.calls[0]?.[1] as () => boolean;
    expect(triggerIsCurrent()).toBe(true);

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(updateTask).toHaveBeenCalledTimes(1));
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.error).mockClear();

    authRef.current = { ...authRef.current, token: "replacement-token" };
    view.rerender(
      <StrictMode>
        <MemoryRouter><TasksPage /></MemoryRouter>
      </StrictMode>,
    );
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "选择任务 手动同步" })).not.toBeChecked();

    authRef.current = { ...authRef.current, token: "test-token" };
    view.rerender(
      <StrictMode>
        <MemoryRouter><TasksPage /></MemoryRouter>
      </StrictMode>,
    );
    await act(async () => {
      pendingUpdate.resolve();
    });

    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "选择任务 手动同步" })).not.toBeChecked();
    expect(toast.success).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();
    expect(updateTask).toHaveBeenCalledTimes(1);
    expect(triggerTask).toHaveBeenCalledTimes(1);
    expect(triggerIsCurrent()).toBe(false);
    expect(cancelPendingMock).toHaveBeenCalled();
  });

  it("shows em-dash in stat cards and hides filter summary during initial loading and initial error", () => {
    createContext({ tasks: [], tasksLoading: true, tasksLoaded: false, tasksError: null });
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getAllByText("—").length).toBeGreaterThanOrEqual(5);
    expect(screen.queryByText(/总计/)).not.toBeInTheDocument();
    expect(screen.queryByText("已选 0")).not.toBeInTheDocument();
    expect(screen.queryByText(/当前筛选/)).not.toBeInTheDocument();

    createContext({ tasks: [], tasksLoading: false, tasksLoaded: true, tasksError: "网络错误" });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getAllByText("—").length).toBeGreaterThanOrEqual(5);
    expect(screen.queryByText(/当前筛选/)).not.toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("网络错误");

    createContext({
      tasks: [taskFixture({ id: 1, name: "已有任务" })],
      tasksLoading: true,
      tasksLoaded: true,
      tasksError: null,
    });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByText("当前筛选 1 / 1 条任务")).toBeInTheDocument();

    createContext({
      tasks: [taskFixture({ id: 1, name: "已有任务" })],
      tasksLoading: false,
      tasksLoaded: true,
      tasksError: "刷新失败",
    });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByText("当前筛选 1 / 1 条任务")).toBeInTheDocument();
  });

  it("distinguishes empty task inventory from filtered empty results", () => {
    createContext({ tasks: [], tasksLoading: false, tasksLoaded: true, tasksError: null });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByText("还没有任务")).toBeInTheDocument();
    expect(screen.getByText("当前筛选 0 / 0 条任务")).toBeInTheDocument();
    expect(screen.queryByText("没有符合条件的任务")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "重置筛选" })).not.toBeInTheDocument();
  });

  it("supports clickable stat cards as quick-filter toggles and clears on second click", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        taskFixture({ id: 1, name: "等待任务", status: "pending", enabled: true }),
        taskFixture({ id: 2, name: "恢复中任务", status: "success", hasActiveRun: true, enabled: true }),
        taskFixture({ id: 3, name: "正常任务", status: "success", enabled: true }),
        taskFixture({ id: 4, name: "警告任务", status: "warning", enabled: true }),
        taskFixture({ id: 5, name: "暂停任务", status: "failed", enabled: false }),
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const attentionBtn = screen.getByRole("button", { name: /异常 \/ 失败.*2/ });
    expect(attentionBtn).toHaveAttribute("aria-pressed", "false");
    await user.click(attentionBtn);
    expect(attentionBtn).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByLabelText("任务状态筛选")).toHaveValue("attention");
    expect(screen.getByText("当前筛选 2 / 5 条任务")).toBeInTheDocument();
    expect(screen.getByText("警告任务")).toBeInTheDocument();
    expect(screen.getByText("暂停任务")).toBeInTheDocument();
    expect(screen.queryByText("正常任务")).not.toBeInTheDocument();

    // Click again clears filter to "all"
    await user.click(screen.getByRole("button", { name: /异常 \/ 失败.*已筛选/ }));
    expect(screen.getByLabelText("任务状态筛选")).toHaveValue("all");
    expect(attentionBtn).toHaveAttribute("aria-pressed", "false");
    await user.selectOptions(screen.getByLabelText("任务状态筛选"), "pending");
    expect(screen.getByRole("button", { name: /待执行.*已筛选/ })).toHaveAttribute("aria-pressed", "true");
    expect(attentionBtn).toHaveAttribute("aria-pressed", "false");
    await user.selectOptions(screen.getByLabelText("任务状态筛选"), "all");
    expect(screen.getByText("当前筛选 5 / 5 条任务")).toBeInTheDocument();
  });

  it("orders dependency chains contiguously before pagination, resets page on filter/sort change, and isolates selection to visible rows", async () => {
    const user = userEvent.setup();
    const tasks = Array.from({ length: 21 }, (_, idx) => {
      const id = idx + 1;
      if (id === 2) {
        return taskFixture({
          id,
          name: "子任务-依赖21",
          dependsOnTaskId: 21,
          status: "pending",
        });
      }
      return taskFixture({
        id,
        name: `任务-${id}`,
        status: id === 21 ? "failed" : "success",
      });
    });
    createContext({ tasks });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    // Task 21 (failed) is first under attention_recent, and Task 2 (child of 21) is placed right after it on page 1!
    expect(screen.getByText("子任务-依赖21")).toBeInTheDocument();
    expect(screen.getByText("等待前置")).toBeDisabled();

    // Collapse chain on Task 21 -> hides Task 2 from visiblePagedTasks
    await user.click(screen.getByRole("button", { name: "收起依赖链" }));
    expect(screen.queryByText("子任务-依赖21")).not.toBeInTheDocument();

    // Select all visible -> does NOT select collapsed child Task 2; pre-pagination collapse promotes Task 20 onto page 1
    await user.click(screen.getByRole("checkbox", { name: "全选当前可见" }));
    expect(screen.getByText("已选 20")).toBeInTheDocument();

    // Filter to child only -> parent is filtered out, fallback "依赖 #21" badge remains visible
    await user.selectOptions(screen.getByLabelText("任务状态筛选"), "pending");
    expect(screen.getByText("子任务-依赖21")).toBeInTheDocument();
    expect(screen.getByText("依赖 #21")).toBeInTheDocument();
    expect(screen.getByText(/另有 20 个已选任务当前被筛选、分页或折叠隐藏/)).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "仅保留当前可见" }));
    expect(screen.queryByText("已选 0")).not.toBeInTheDocument();
  });

  it("handles partial and zero-success batch trigger results accurately", async () => {
    const user = userEvent.setup();
    const { toast } = await import("@/components/ui/toast-sonner");
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.warning).mockClear();
    vi.mocked(toast.error).mockClear();

    batchTriggerMock.mockResolvedValueOnce({
      total: 2,
      successCount: 1,
      triggered: 1,
      failed: 1,
      succeededTaskIds: [102],
      results: [
        { taskId: 102, runId: 500 },
        { taskId: 101, error: "node offline" },
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await user.click(screen.getByRole("checkbox", { name: "选择任务 手动同步" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));

    await waitFor(() => expect(toast.warning).toHaveBeenCalledTimes(1));
    expect(toast.success).not.toHaveBeenCalled();
    // Only failed task #101 remains selected
    expect(screen.getByRole("checkbox", { name: "选择任务 手动同步" })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: "选择任务 每日备份任务" })).toBeChecked();

    // Now test 0 succeeded
    batchTriggerMock.mockResolvedValueOnce({
      total: 1,
      successCount: 0,
      triggered: 0,
      failed: 1,
      succeededTaskIds: [],
      results: [{ taskId: 101, error: "locked" }],
    });
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(expect.stringContaining("0/1")));
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("uses per-task in-flight locks and shows Stop button for active restore runs", async () => {
    const user = userEvent.setup();
    const pendingTrigger = createDeferred<void>();
    const triggerTask = vi.fn().mockReturnValue(pendingTrigger.promise);
    const cancelTask = vi.fn().mockResolvedValue(undefined);
    const refreshTasks = vi.fn().mockResolvedValue(undefined);
    createContext({
      triggerTask,
      cancelTask,
      refreshTasks,
      tasks: [
        taskFixture({ id: 201, name: "空闲任务A", status: "success" }),
        taskFixture({ id: 202, name: "空闲任务B", status: "success" }),
        taskFixture({ id: 203, name: "恢复任务C", status: "success", hasActiveRun: true, activeProgress: 42, cronSpec: "0 2 * * *", nextRunAt: "2026-04-01 02:00:00" }),
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    refreshTasks.mockClear();
    vi.mocked(toast.success).mockClear();

    // Task 203 shows Stop button even though status === "success" (active restore run)
    const stopBtn = screen.getByRole("button", { name: "停止" });
    await user.click(stopBtn);
    expect(confirmMock).toHaveBeenCalledWith({
      title: "停止当前执行？",
      description: "将停止「恢复任务C」（#203）正在进行和已排队的执行，本次已写入的内容可能不完整。定时计划不变。",
      cancelText: "继续运行",
      confirmText: "停止执行",
      tone: "destructive",
    });
    await waitFor(() => expect(cancelTask).toHaveBeenCalledWith(203));
    expect(cancelTask).toHaveBeenCalledTimes(1);
    expect(toast.success).toHaveBeenCalledWith("已请求取消任务 #203。");
    expect(refreshTasks).toHaveBeenCalledTimes(1);
    expect(within(screen.getByRole("article", { name: "恢复任务C" })).getByText("2026-04-01 02:00:00")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "停止" })).toBeInTheDocument();

    // Only Task 203 renders a progress bar
    expect(screen.getAllByRole("progressbar")).toHaveLength(1);
    expect(screen.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "42");

    // Triggering Task 201 only locks Task 201, leaving Task 202 enabled
    const triggerButtons = screen.getAllByRole("button", { name: /^(立即备份|立即执行)$/ });
    await user.click(triggerButtons[1]); // Task 201
    expect(triggerButtons[1]).toBeDisabled();
    expect(triggerButtons[0]).toBeEnabled();

    await act(async () => {
      pendingTrigger.resolve();
    });
  });

  it("renders browsable preview link and rescan item in More menu, and updates pause dialog dynamically", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        legacyRsyncTask(801, "可浏览Rsync", {
          cronSpec: "0 2 * * *",
          nextRunAt: "2026-04-01 02:00:00",
          hasActiveRun: true,
          status: "running",
          activeProgress: 50,
        }),
        legacyRsyncTask(802, "已就绪浏览Rsync", {
          rsyncPublication: {
            ...legacyRsyncTask(802, "已就绪浏览Rsync").rsyncPublication,
            previewRecoveryPointId: "0123456789abcdef0123456789abcdef",
            previewBrowseState: "browsable" as const,
          },
        }),
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "已就绪浏览Rsync");
    const viewFilesLink = await screen.findByRole("menuitem", { name: "查看备份文件" });
    expect(viewFilesLink).toHaveAttribute(
      "href",
      "/app/backups/data?taskId=802&recoveryPointId=0123456789abcdef0123456789abcdef",
    );
    expect(screen.getByRole("menuitem", { name: "刷新备份存储关联…" })).toBeInTheDocument();
    await user.keyboard("{Escape}");

    await openTaskMoreMenu(user, "可浏览Rsync");
    await user.click(await screen.findByRole("menuitem", { name: "暂停任务…" }));
    const pauseDialog = screen.getByRole("dialog");
    expect(within(pauseDialog).getByText(/2026-04-01 02:00:00/)).toBeInTheDocument();
    expect(within(pauseDialog).getByRole("button", { name: "跳过下次运行" })).toBeInTheDocument();
    await user.click(within(pauseDialog).getByRole("radio", { name: /^暂停并取消当前执行/ }));
    const destructiveConfirm = within(pauseDialog).getByRole("button", { name: "暂停并停止当前运行" });
    expect(destructiveConfirm).toBeInTheDocument();
    expect(destructiveConfirm.className).toContain("destructive");
  });

  it("does not poll static pending tasks and pauses active polling when document is hidden", async () => {
    vi.useFakeTimers();
    const refreshTasksMock = vi.fn().mockResolvedValue(undefined);
    createContext({
      tasks: [
        taskFixture({ id: 901, name: "静态待执行", status: "pending", hasActiveRun: false }),
      ],
      refreshTasks: refreshTasksMock,
    });

    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    refreshTasksMock.mockClear();
    await act(async () => { await vi.advanceTimersByTimeAsync(10_100); });
    expect(refreshTasksMock).not.toHaveBeenCalled();

    // Switch to active task while tab is hidden
    Object.defineProperty(document, "hidden", { configurable: true, value: true });
    createContext({
      tasks: [
        taskFixture({ id: 902, name: "活跃运行", status: "running", hasActiveRun: true }),
      ],
      refreshTasks: refreshTasksMock,
    });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    refreshTasksMock.mockClear();
    await act(async () => { await vi.advanceTimersByTimeAsync(5_100); });
    expect(refreshTasksMock).not.toHaveBeenCalled();

    // Restore tab visibility -> immediate refresh + interval resumes
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(refreshTasksMock).toHaveBeenCalledTimes(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(refreshTasksMock).toHaveBeenCalledTimes(2);
  });

  it("rethrows 409 and saved-503 update errors without duplicate error toasts and wires reloadTaskById", async () => {
    const user = userEvent.setup();
    vi.mocked(toast.error).mockClear();
    const reloadTaskById = vi.fn().mockResolvedValue(
      taskFixture({ id: 102, name: "手动同步", revision: "2" }),
    );
    const updateTask = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(409, "conflict"))
      .mockRejectedValueOnce(new ApiError(503, "Task saved, schedule sync unavailable", {
        data: { saved: true, schedule_sync_unavailable: true },
      }))
      .mockRejectedValueOnce(new ApiError(500, "unexpected failure"));

    createContext({ updateTask, reloadTaskById });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    await openTaskMoreMenu(user, "手动同步");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));

    const draftInput = screen.getByLabelText("mock-draft-name");
    await user.clear(draftInput);
    await user.type(draftInput, "保留草稿名称");

    // 409 conflict: rethrown cleanly, draft preserved, NO toast.error
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(screen.getByTestId("edit-save-state")).toHaveTextContent("409"));
    expect(screen.getByTestId("edit-draft-name")).toHaveTextContent("保留草稿名称");
    expect(toast.error).not.toHaveBeenCalled();

    // 503 saved + schedule sync unavailable: rethrown cleanly, triggers onReloadTask -> reloadTaskById, NO toast.error
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(screen.getByTestId("edit-save-state")).toHaveTextContent("503"));
    expect(reloadTaskById).toHaveBeenCalledWith(102);
    await waitFor(() => expect(screen.getByTestId("edit-reloaded-rev")).toHaveTextContent("2"));
    expect(toast.error).not.toHaveBeenCalled();

    // Non-409/non-saved-503 error: page calls toast.error once
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("unexpected failure"));
  });

  it("enforces synchronous single-flight locks and clears only submittedIds on batch trigger", async () => {
    const user = userEvent.setup();
    vi.mocked(toast.error).mockClear();
    vi.mocked(toast.success).mockClear();

    const pendingSingle = createDeferred<void>();
    const pendingBatch = createDeferred<{
      total: number;
      successCount: number;
      triggered: number;
      failed: number;
      succeededTaskIds: number[];
      results: Array<{ taskId: number; runId?: number }>;
    }>();

    const triggerTask = vi.fn().mockReturnValue(pendingSingle.promise);
    batchTriggerMock.mockReturnValueOnce(pendingBatch.promise);

    createContext({
      triggerTask,
      tasks: [
        taskFixture({ id: 301, name: "任务甲", status: "success" }),
        taskFixture({ id: 302, name: "任务乙", status: "success" }),
        taskFixture({ id: 303, name: "任务丙", status: "success" }),
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    // Synchronous double-click on single-task Trigger invokes triggerTask only once
    const triggerButtons = screen.getAllByRole("button", { name: /^(立即备份|立即执行)$/ });
    fireEvent.click(triggerButtons[0]); // Task 303
    fireEvent.click(triggerButtons[0]); // Task 303 same tick
    expect(triggerTask).toHaveBeenCalledTimes(1);
    expect(triggerTask).toHaveBeenCalledWith(303, expect.any(Function), { revision: "100", policyRevision: "200" });

    // Selecting ONLY in-flight Task 303 and clicking Batch Trigger rejects overlapping trigger
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务丙" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    expect(toast.error).toHaveBeenCalledWith("所选任务当前正在执行其他操作，请稍后再试");
    expect(batchTriggerMock).not.toHaveBeenCalled();

    await act(async () => {
      pendingSingle.resolve();
    });

    // Clear 303, select 302 & 303, launch batch trigger, then check 301 while in flight
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务丙" })); // uncheck 303? Wait: 303 was checked above -> unchecks
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务乙" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务丙" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));

    await waitFor(() => expect(batchTriggerMock).toHaveBeenCalledTimes(1));
    expect(batchTriggerMock).toHaveBeenCalledWith("test-token", [302, 303], "step-up-marker", [
      { taskId: 302, expectedRevision: "100", expectedPolicyRevision: "200" },
      { taskId: 303, expectedRevision: "100", expectedPolicyRevision: "200" },
    ]);

    // Check 301 while [302, 303] batch is in flight
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务甲" }));
    expect(screen.getByRole("checkbox", { name: "选择任务 任务甲" })).toBeChecked();

    await act(async () => {
      pendingBatch.resolve({
        total: 2,
        successCount: 2,
        triggered: 2,
        failed: 0,
        succeededTaskIds: [302, 303],
        results: [
          { taskId: 302, runId: 10 },
          { taskId: 303, runId: 11 },
        ],
      });
    });

    // Only submittedIds (302, 303) are cleared; newly checked 301 remains checked!
    expect(screen.getByRole("checkbox", { name: "选择任务 任务乙" })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: "选择任务 任务丙" })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: "选择任务 任务甲" })).toBeChecked();
    expect(screen.getByText("已选 1")).toBeInTheDocument();
  });

  it("leaves tasks whose database backup must be fixed out of a batch trigger and says so", async () => {
    const user = userEvent.setup();
    vi.mocked(toast.error).mockClear();
    getDatabaseRepairMock.mockImplementation((_token: string, taskId: number) => Promise.resolve({
      taskId, revision: "r", state: "blocked", reason: "evidence_missing", affectedTaskIds: [],
      configurationChanged: false, canRepair: false, canResume: false,
    }));
    createContext({
      tasks: [
        taskFixture({ id: 401, name: "普通任务" }),
        taskFixture({ id: 402, name: "旧数据库", status: "failed", executorType: "rsync" }),
      ],
      policies: [{ id: 1, appProfile: "postgres" }],
    });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(await screen.findByRole("button", {
      name: i18n.t("databaseRepair.action.ariaLabel", { action: i18n.t("databaseRepair.action.reason"), name: "旧数据库" }),
    })).toBeEnabled();

    await user.click(screen.getByRole("checkbox", { name: "选择任务 旧数据库" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    expect(toast.error).toHaveBeenCalledWith(i18n.t("databaseRepair.batchAllBlocked"));
    expect(confirmMock).not.toHaveBeenCalled();

    await user.click(screen.getByRole("checkbox", { name: "选择任务 普通任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 2 个任务" }));
    expect(confirmMock).toHaveBeenCalledWith(expect.objectContaining({
      description: expect.stringContaining(i18n.t("databaseRepair.batchSkipped", { names: "旧数据库 (#402)" })),
      confirmText: "触发 1 个任务",
    }));
    await waitFor(() => expect(batchTriggerMock).toHaveBeenCalledWith("test-token", [401], "step-up-marker", [
      { taskId: 401, expectedRevision: "100", expectedPolicyRevision: "200" },
    ]));
    expect(screen.getByRole("checkbox", { name: "选择任务 旧数据库" })).toBeChecked();
  });

  it("keeps stat card counts 100% consistent with clickable status filter results", async () => {
    const user = userEvent.setup();
    createContext({
      tasks: [
        taskFixture({ id: 1, name: "等待任务", status: "pending", enabled: true }),
        taskFixture({ id: 2, name: "暂停等待任务", status: "pending", enabled: false }),
        taskFixture({ id: 3, name: "恢复运行成功态", status: "success", hasActiveRun: true, enabled: true }),
        taskFixture({ id: 4, name: "正常成功任务", status: "success", enabled: true }),
        taskFixture({ id: 5, name: "暂停成功任务", status: "success", enabled: false }),
        taskFixture({ id: 6, name: "校验警告任务", status: "warning", enabled: true }),
        taskFixture({ id: 7, name: "暂停失败任务", status: "failed", enabled: false }),
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    // Verify exact parity between each stat card count and filtered list count
    const checks: Array<{ pattern: RegExp; expectedCount: number }> = [
      { pattern: /待执行.*1/, expectedCount: 1 },
      { pattern: /运行中或排队.*1/, expectedCount: 1 },
      { pattern: /成功.*1/, expectedCount: 1 },
      { pattern: /异常 \/ 失败.*2/, expectedCount: 2 },
      { pattern: /已暂停.*3/, expectedCount: 3 },
    ];

    for (const check of checks) {
      await user.click(screen.getByRole("button", { name: check.pattern }));
      expect(screen.getByText(`当前筛选 ${check.expectedCount} / 7 条任务`)).toBeInTheDocument();
      // Click active card again to clear
      await user.click(screen.getByRole("button", { name: check.pattern }));
      expect(screen.getByText("当前筛选 7 / 7 条任务")).toBeInTheDocument();
    }
  });

  it("collapses 3-level dependency chains before pagination and keeps expand chevron visible", async () => {
    const user = userEvent.setup();
    // 22 tasks: Grandparent #22 (failed) -> Parent #21 (success) -> Child #20 (pending), plus 19 others
    const tasks = [
      taskFixture({ id: 22, name: "祖父任务", status: "failed" }),
      taskFixture({ id: 21, name: "父任务", dependsOnTaskId: 22, status: "success" }),
      taskFixture({ id: 20, name: "孙任务", dependsOnTaskId: 21, status: "pending" }),
      ...Array.from({ length: 19 }, (_, idx) =>
        taskFixture({ id: 19 - idx, name: `普通任务-${19 - idx}`, status: "success" }),
      ),
    ];
    createContext({ tasks });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    // Page 1 initially shows 20 tasks (Grandparent + Parent + Child + 17 ordinary tasks)
    expect(screen.getByText("祖父任务")).toBeInTheDocument();
    expect(screen.getByText("父任务")).toBeInTheDocument();
    expect(screen.getByText("孙任务")).toBeInTheDocument();
    expect(screen.queryByText("普通任务-1")).not.toBeInTheDocument();
    expect(screen.getByText("第 1 页 · 共 22 条")).toBeInTheDocument();

    // Collapse Grandparent (#22) -> hides BOTH Parent (#21) and Child (#20) BEFORE pagination!
    const collapseButtons = screen.getAllByRole("button", { name: "收起依赖链" });
    await user.click(collapseButtons[0]);

    expect(screen.queryByText("父任务")).not.toBeInTheDocument();
    expect(screen.queryByText("孙任务")).not.toBeInTheDocument();
    // All 19 ordinary tasks now fit on page 1 (20 visible total -> 1/1 page, no orphaned grandchild on page 2!)
    expect(screen.getByText("普通任务-1")).toBeInTheDocument();
    expect(screen.getByText("第 1 页 · 共 20 条")).toBeInTheDocument();

    // Grandparent keeps its expand chevron even though its children are removed from pagedTasks
    const expandBtn = screen.getByRole("button", { name: "展开依赖链" });
    expect(expandBtn).toHaveAttribute("aria-expanded", "false");
    await user.click(expandBtn);
    expect(screen.getByText("父任务")).toBeInTheDocument();
    expect(screen.getByText("孙任务")).toBeInTheDocument();
    expect(screen.getByText("第 1 页 · 共 22 条")).toBeInTheDocument();
  });

  it("passes live task state into versioning/preview dialogs and scopes history pagination to dialog open lifecycle", async () => {
    const user = userEvent.setup();
    const rsyncTask = legacyRsyncTask(850, "实时Rsync", { enabled: true });
    const rcloneTask = taskFixture({
      id: 851,
      name: "实时Rclone",
      executorType: "rclone",
      enabled: true,
      rclonePublication: {
        mode: "legacy_mutable",
        state: "legacy",
        reasonCode: "legacy",
        capabilityRevision: 1,
        taskRevision: "1",
      },
    });
    createContext({ tasks: [rsyncTask, rcloneTask] });

    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);

    // 1. Live task updates inside open Rsync versioning dialog
    await openTaskMoreMenu(user, "实时Rsync");
    await user.click(await screen.findByRole("menuitem", { name: "保留多个版本…" }));
    expect(screen.getByTestId("rsync-live-enabled")).toHaveTextContent("true");
    expect(screen.getByTestId("rsync-preview-disabled")).toHaveTextContent("false");

    createContext({
      tasks: [
        legacyRsyncTask(850, "实时Rsync", { enabled: false, hasActiveRun: true }),
        rcloneTask,
      ],
    });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByTestId("rsync-live-enabled")).toHaveTextContent("false");
    expect(screen.getByTestId("rsync-preview-disabled")).toHaveTextContent("true");
    await user.click(screen.getByRole("button", { name: "mock close versioning" }));

    // 2. Live task updates inside open Preview connect dialog
    createContext({
      tasks: [legacyRsyncTask(850, "实时Rsync", { enabled: true, hasActiveRun: false }), rcloneTask],
    });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await openTaskMoreMenu(user, "实时Rsync");
    await user.click(await screen.findByRole("menuitem", { name: "查看备份文件" }));
    expect(screen.getByTestId("preview-live-enabled")).toHaveTextContent("true");
    createContext({
      tasks: [legacyRsyncTask(850, "实时Rsync", { enabled: false, hasActiveRun: false }), rcloneTask],
    });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByTestId("preview-live-enabled")).toHaveTextContent("false");
    await user.click(screen.getByRole("button", { name: "mock close preview" }));

    // 3. Live task updates inside open Rclone versioning dialog and focus return via onCloseAutoFocus
    const rcloneTrigger = await openTaskMoreMenu(user, "实时Rclone");
    await user.click(await screen.findByRole("menuitem", { name: "保留多个版本…" }));
    expect(screen.getByTestId("rclone-live-enabled")).toHaveTextContent("true");
    createContext({
      tasks: [
        legacyRsyncTask(850, "实时Rsync", { enabled: true }),
        { ...rcloneTask, enabled: false },
      ],
    });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByTestId("rclone-live-enabled")).toHaveTextContent("false");
    await user.click(screen.getByRole("button", { name: "mock close rclone" }));
    expect(rcloneTrigger).toHaveFocus();

    // 4. Dialog-scoped history pagination: page 2 survives Detail->Back, resets to page 1 on close & reopen
    await user.click(screen.getByRole("button", { name: "查看 实时Rsync (#850) 执行历史" }));
    expect(screen.getByTestId("history-page")).toHaveTextContent("1");
    await user.click(screen.getByRole("button", { name: "mock history next" }));
    expect(screen.getByTestId("history-page")).toHaveTextContent("2");
    await user.click(screen.getByRole("button", { name: "mock select run" }));
    expect(screen.getByTestId("task-run-detail")).toHaveTextContent("7112");
    await user.click(screen.getByRole("button", { name: "mock detail back" }));
    expect(screen.getByTestId("history-page")).toHaveTextContent("2");
    expect(screen.getByTestId("history-return-focus")).toHaveTextContent("7112");

    // Close History dialog & reopen -> resets cleanly to page 1 with returnFocusRunId cleared
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "查看 实时Rsync (#850) 执行历史" }));
    expect(screen.getByTestId("history-page")).toHaveTextContent("1");
    expect(screen.getByTestId("history-return-focus")).toHaveTextContent("none");
  });

  it("keeps omitted and missing-runId tasks selected on batch trigger and does not call apiClient.getTask when reloadTaskById is omitted", async () => {
    const user = userEvent.setup();
    vi.mocked(toast.success).mockClear();
    vi.mocked(toast.warning).mockClear();
    vi.mocked(toast.error).mockClear();

    const updateTask = vi.fn().mockRejectedValueOnce(new ApiError(503, "Task saved, schedule sync unavailable", {
      data: { saved: true, schedule_sync_unavailable: true },
    }));
    createContext({
      updateTask,
      tasks: [
        taskFixture({ id: 301, name: "任务甲", status: "success" }),
        taskFixture({ id: 302, name: "任务乙", status: "success" }),
        taskFixture({ id: 303, name: "任务丙", status: "success" }),
      ],
    });

    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    // 1. Minimal test mock without reloadTaskById does not fall back to unguarded apiClient.getTask
    await openTaskMoreMenu(user, "任务甲");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(screen.getByTestId("edit-save-state")).toHaveTextContent("503"));
    expect(apiClientMock.getTask).not.toHaveBeenCalled();
    await user.click(screen.getByTestId("edit-close-btn"));

    // 2. Batch trigger [301, 302, 303]: 302 succeeded with runId, 301 has no runId, 303 omitted from results
    batchTriggerMock.mockResolvedValueOnce({
      total: 3,
      successCount: 1,
      triggered: 1,
      failed: 0,
      succeededTaskIds: [302],
      results: [
        { taskId: 302, runId: 77 },
        { taskId: 301 },
      ],
    });

    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务甲" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务乙" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务丙" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (3)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 3 个任务" }));

    await waitFor(() => expect(toast.warning).toHaveBeenCalledTimes(1));
    expect(toast.warning).toHaveBeenCalledWith(expect.stringContaining("2 个结果未确认"));
    expect(tasksRef.current.refreshTasks).toHaveBeenCalled();
    expect(toast.success).not.toHaveBeenCalled();
    expect(screen.getByRole("checkbox", { name: "选择任务 任务乙" })).not.toBeChecked();
    expect(screen.getByRole("checkbox", { name: "选择任务 任务甲" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "选择任务 任务丙" })).toBeChecked();
    expect(screen.getByText("已选 2")).toBeInTheDocument();
  });
  it("hands an eligible task from its editor to version setup and returns focus to the same control", async () => {
    const user = userEvent.setup();
    const unsupported = legacyRsyncTask(802, "不符合条件");
    createContext({ tasks: [
      legacyRsyncTask(801, "可设多版本"),
      { ...unsupported, rsyncPublication: { ...unsupported.rsyncPublication, localVersioningSupported: false } },
    ] });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);

    const more = await openTaskMoreMenu(user, "可设多版本");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    await user.click(await screen.findByRole("button", { name: "mock manage versions" }));
    expect(screen.queryByTestId("edit-dialog")).not.toBeInTheDocument();
    expect(screen.getByTestId("rsync-versioning-dialog")).toHaveTextContent("801");
    await user.click(screen.getByRole("button", { name: "mock close versioning" }));
    expect(more).toHaveFocus();

    await openTaskMoreMenu(user, "不符合条件");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    await screen.findByTestId("edit-dialog");
    expect(screen.queryByRole("button", { name: "mock manage versions" })).not.toBeInTheDocument();
  });

  it("names what a rerun covers and the tasks it also starts", async () => {
    createContext({ tasks: [
      legacyRsyncTask(811, "上游", { status: "failed" }),
      taskFixture({ id: 812, name: "会触发", dependsOnTaskId: 811 }),
      taskFixture({ id: 813, name: "已暂停", dependsOnTaskId: 811, enabled: false }),
    ] });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    const retry = within(screen.getByRole("article", { name: "上游" })).getByRole("button", { name: "重试" });
    expect(retry).toHaveAccessibleDescription(
      "将在 node-prod-1 上按当前配置完整运行一次。 会更新现有副本。 成功或带警告完成后，还可能按顺序触发下游任务链：会触发 (#812)。",
    );
  });

  it("allows ordinary backup after failure without TOTP and keeps failed downstream waiting", async () => {
    authRef.current.totpEnabled = false;
    const triggerTask = vi.fn().mockResolvedValue(undefined);
    const retryTask = vi.fn().mockResolvedValue(undefined);
    createContext({ triggerTask, retryTask, tasks: [
      taskFixture({ id: 301, name: "失败备份", status: "failed" }),
      taskFixture({ id: 302, name: "下游任务", status: "failed", dependsOnTaskId: 301 }),
    ] });
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await openTaskMoreMenu(user, "失败备份");
    await user.click(await screen.findByRole("menuitem", { name: i18n.t("tasks.runCurrentConfiguration") }));
    expect(triggerTask).toHaveBeenCalledWith(301, expect.any(Function), { revision: "100", policyRevision: "200" });
    expect(screen.getByRole("button", { name: "重试" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "等待前置" })).toBeDisabled();
    expect(retryTask).not.toHaveBeenCalled();
  });

  it("retains single and batch receipts across later submissions until dismissed", async () => {
    const triggerTask = vi.fn().mockResolvedValueOnce(41).mockResolvedValueOnce(43);
    createContext({ triggerTask, tasks: [
      taskFixture({ id: 301, name: "单次任务", status: "success" }),
      taskFixture({ id: 302, name: "批量任务", status: "success" }),
    ] });
    batchTriggerMock.mockResolvedValueOnce({
      total: 1, failed: 0, unconfirmed: 0, succeededTaskIds: [302], results: [{ taskId: 302, runId: 42 }],
    }).mockRejectedValueOnce(new TypeError("offline"));
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    const runSingle = async () => {
      await user.click(within(screen.getByRole("article", { name: "单次任务" })).getByRole("button", { name: /^(立即备份|立即执行)$/ }));
    };
    await runSingle();
    expect(await screen.findByText(i18n.t("tasks.runReceipts.runNumber", { id: 41 }))).toBeVisible();
    await user.click(screen.getByRole("checkbox", { name: "选择任务 批量任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    expect(await screen.findByText(i18n.t("tasks.runReceipts.runNumber", { id: 42 }))).toBeVisible();
    await user.click(screen.getByRole("checkbox", { name: "选择任务 批量任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    expect(await screen.findByText(i18n.t("tasks.runReceipts.unknownGuidance"))).toBeVisible();
    await runSingle();
    expect(await screen.findByText(i18n.t("tasks.runReceipts.runNumber", { id: 43 }))).toBeVisible();
    expect(screen.getByText(i18n.t("tasks.runReceipts.runNumber", { id: 41 }))).toBeVisible();
    expect(screen.getByText(i18n.t("tasks.runReceipts.runNumber", { id: 42 }))).toBeVisible();
    await user.click(screen.getByRole("button", { name: i18n.t("tasks.runReceipts.dismiss") }));
    expect(screen.queryByRole("region", { name: i18n.t("tasks.runReceipts.title") })).not.toBeInTheDocument();
    expect(triggerTask).toHaveBeenCalledTimes(2);
    expect(batchTriggerMock).toHaveBeenCalledTimes(2);
  });

  it("reads history and retains selection after a disconnected batch without replay", async () => {
    const refreshTasks = vi.fn().mockResolvedValue(undefined);
    createContext({ refreshTasks, tasks: [taskFixture({ id: 301, name: "断网任务" })] });
    batchTriggerMock.mockRejectedValueOnce(new TypeError("offline"));
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("checkbox", { name: "选择任务 断网任务" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 1 个任务" }));
    expect(await screen.findByText(i18n.t("tasks.runReceipts.unknownGuidance"))).toBeVisible();
    expect(refreshTasks).toHaveBeenCalledWith({ force: true });
    await user.click(screen.getByRole("button", { name: i18n.t("tasks.runReceipts.recheck") }));
    expect(batchTriggerMock).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("checkbox", { name: "选择任务 断网任务" })).toBeChecked();
  });

  it("keeps every task selected and refreshes when no batch receipt is confirmed", async () => {
    const refreshTasks = vi.fn().mockResolvedValue(undefined);
    createContext({ refreshTasks, tasks: [taskFixture({ id: 301, name: "未知结果", status: "success" })] });
    batchTriggerMock.mockResolvedValueOnce({
      total: 1, failed: 0, unconfirmed: 1, succeededTaskIds: [], results: [],
    });
    vi.mocked(toast.warning).mockClear();
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("checkbox", { name: "选择任务 未知结果" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (1)" }));
    await user.click(screen.getByRole("menuitem", { name: "触发 1 个任务" }));
    await waitFor(() => expect(toast.warning).toHaveBeenCalledWith(expect.stringContaining("1 个结果未确认")));
    expect(screen.getByRole("checkbox", { name: "选择任务 未知结果" })).toBeChecked();
    expect(refreshTasks).toHaveBeenCalled();
  });

  it("retains failed and unconfirmed selections through a partial inventory and prunes only after a complete inventory", async () => {
    const tasks = [
      taskFixture({ id: 301, name: "失败选择", status: "success" }),
      taskFixture({ id: 302, name: "未确认选择", status: "success" }),
      taskFixture({ id: 303, name: "成功选择", status: "success" }),
    ];
    createContext({ tasks, tasksInventoryComplete: true });
    batchTriggerMock.mockResolvedValueOnce({
      total: 3, failed: 1, unconfirmed: 1, succeededTaskIds: [303],
      results: [{ taskId: 301, error: "locked" }, { taskId: 303, runId: 1 }],
    });
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    for (const name of ["失败选择", "未确认选择", "成功选择"]) {
      await user.click(screen.getByRole("checkbox", { name: `选择任务 ${name}` }));
    }
    await user.click(screen.getByRole("button", { name: "批量操作 (3)" }));
    await user.click(await screen.findByRole("menuitem", { name: "触发 3 个任务" }));
    await waitFor(() => expect(screen.getByText("已选 2")).toBeInTheDocument());
    expect(screen.getByRole("checkbox", { name: "选择任务 成功选择" })).not.toBeChecked();

    tasksRef.current.tasks = [tasks[2]];
    tasksRef.current.tasksInventoryComplete = false;
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByText("已选 2")).toBeInTheDocument();

    tasksRef.current.tasks = [tasks[0], tasks[2]];
    tasksRef.current.tasksInventoryComplete = true;
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.getByText("已选 1")).toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "选择任务 失败选择" })).toBeChecked();
  });

  it.each([true, false])("removes a selected task on confirmed archived detail only (archived: %s)", async (archived) => {
    const task = taskFixture({ id: 301, name: "重载任务", status: "success" });
    const reloadTaskById = vi.fn().mockResolvedValue(archived ? { ...task, archived: true } : null);
    const updateTask = vi.fn().mockRejectedValue(new ApiError(503, "Task saved, schedule sync unavailable", {
      data: { saved: true, schedule_sync_unavailable: true },
    }));
    createContext({ tasks: [task], tasksInventoryComplete: false, reloadTaskById, updateTask });
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    const checkbox = screen.getByRole("checkbox", { name: "选择任务 重载任务" });
    await user.click(checkbox);
    await openTaskMoreMenu(user, "重载任务");
    await user.click(await screen.findByRole("menuitem", { name: "编辑任务" }));
    await user.click(screen.getByTestId("edit-save-btn"));
    await waitFor(() => expect(reloadTaskById).toHaveBeenCalledWith(301));
    await waitFor(() => expect(checkbox).toHaveProperty("checked", !archived));
  });

  it("does not refresh or announce a stop after the acting identity changes", async () => {
    const pendingCancel = createDeferred<void>();
    const cancelTask = vi.fn().mockReturnValue(pendingCancel.promise);
    const refreshTasks = vi.fn().mockResolvedValue(undefined);
    createContext({
      refreshTasks,
      cancelTask,
      tasks: [taskFixture({ id: 203, name: "运行任务", status: "running", hasActiveRun: true })],
    });
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    refreshTasks.mockClear();
    vi.mocked(toast.success).mockClear();
    await user.click(screen.getByRole("button", { name: "停止" }));
    await waitFor(() => expect(cancelTask).toHaveBeenCalledWith(203));
    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => pendingCancel.resolve());
    expect(refreshTasks).not.toHaveBeenCalled();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("guards stop confirmation against cancel, duplicates, and late state or identity changes", async () => {
    const cancelTask = vi.fn().mockResolvedValue(undefined);
    const pauseTask = vi.fn().mockResolvedValue(undefined);
    const updateTask = vi.fn().mockResolvedValue(undefined);
    const runningTask = taskFixture({
      id: 203,
      name: "运行中手动任务",
      status: "running",
      hasActiveRun: true,
      activeStartedAtIso: "2026-04-01T01:00:00Z",
    });
    createContext({ cancelTask, pauseTask, updateTask, tasks: [runningTask] });
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    vi.mocked(toast.error).mockClear();

    // Unscheduled task omits schedule-unchanged sentence; declining sends no request.
    confirmMock.mockResolvedValueOnce(false);
    await user.click(screen.getByRole("button", { name: "停止" }));
    expect(confirmMock).toHaveBeenCalledWith({
      title: "停止当前执行？",
      description: "将停止「运行中手动任务」（#203）正在进行和已排队的执行，本次已写入的内容可能不完整。",
      cancelText: "继续运行",
      confirmText: "停止执行",
      tone: "destructive",
    });
    expect(cancelTask).not.toHaveBeenCalled();

    // Duplicate clicks while confirmation is open only trigger one dialog.
    const pendingConfirm = createDeferred<boolean>();
    confirmMock.mockClear();
    confirmMock.mockImplementationOnce(() => pendingConfirm.promise);
    const stopBtn = screen.getByRole("button", { name: "停止" });
    await user.click(stopBtn);
    await user.click(stopBtn);
    expect(confirmMock).toHaveBeenCalledTimes(1);

    // Task finishing before confirmation aborts cancel with actionChanged toast.
    tasksRef.current.tasks = [{ ...runningTask, status: "success", hasActiveRun: false }];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => pendingConfirm.resolve(true));
    expect(cancelTask).not.toHaveBeenCalled();
    expect(toast.error).toHaveBeenCalledWith(i18n.t("tasks.actionChanged"));

    // Replacing activeStartedAtIso with a different run aborts cancel.
    tasksRef.current.tasks = [runningTask];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    vi.mocked(toast.error).mockClear();
    const replacedConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => replacedConfirm.promise);
    await user.click(screen.getByRole("button", { name: "停止" }));
    tasksRef.current.tasks = [{ ...runningTask, activeStartedAtIso: "2026-04-01T02:00:00Z" }];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => replacedConfirm.resolve(true));
    expect(cancelTask).not.toHaveBeenCalled();
    expect(toast.error).toHaveBeenCalledWith(i18n.t("tasks.actionChanged"));

    // Identity change while confirmation is open aborts cancel without error toast.
    tasksRef.current.tasks = [runningTask];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    vi.mocked(toast.error).mockClear();
    const identityConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => identityConfirm.promise);
    await user.click(screen.getByRole("button", { name: "停止" }));
    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => identityConfirm.resolve(true));
    expect(cancelTask).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();

    // Missing initial activeStartedAtIso still proceeds when a timestamp arrives later, and list view cancels once.
    authRef.current.role = "admin";
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    const untimestamped = taskFixture({ id: 204, name: "列表运行任务", status: "running", hasActiveRun: true });
    createContext({ cancelTask, pauseTask, updateTask, tasks: [untimestamped] });
    view.unmount();
    const listView = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    const listConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => listConfirm.promise);
    const table = screen.getByRole("table");
    await user.click(within(table).getByRole("button", { name: "停止" }));
    tasksRef.current.tasks = [{ ...untimestamped, activeStartedAtIso: "2026-04-01T03:00:00Z" }];
    listView.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => listConfirm.resolve(true));
    await waitFor(() => expect(cancelTask).toHaveBeenCalledWith(204));
    expect(cancelTask).toHaveBeenCalledTimes(1);
    expect(pauseTask).not.toHaveBeenCalled();
    expect(updateTask).not.toHaveBeenCalled();
  });

  it("renders queued-only state, distinguishes missing/false and mixed active across grid and list, and enforces viewer role", () => {
    const queuedOnly = taskFixture({
      id: 205,
      name: "排队定时任务",
      status: "failed",
      lastError: "旧错误",
      verifyStatus: "failed",
      hasActiveRun: false,
      hasQueuedExecution: true,
      cronSpec: "0 2 * * *",
      nextRunAt: "2026-04-02 02:00:00",
      lastFinishedAt: "2026-04-01 02:00:00",
      lastFinishedRunId: 24,
      lastFinishedStatus: "failed",
    });
    const oldPending = taskFixture({ id: 206, name: "旧待执行任务", status: "pending", hasActiveRun: false });
    const falsePending = taskFixture({ id: 207, name: "非排队任务", status: "pending", hasActiveRun: false, hasQueuedExecution: false });
    const mixedActive = taskFixture({
      id: 208,
      name: "混合运行任务",
      status: "failed",
      hasActiveRun: true,
      activeRunStatus: "running",
      hasQueuedExecution: true,
      activeProgress: 35,
    });
    createContext({ tasks: [queuedOnly, oldPending, falsePending, mixedActive] });

    const assertView = (containerFor: (name: string) => HTMLElement, isList: boolean) => {
      const queuedEl = containerFor("排队定时任务");
      expect(within(queuedEl).getByText("等待执行")).toBeInTheDocument();
      expect(within(queuedEl).queryByRole("progressbar")).not.toBeInTheDocument();
      expect(within(queuedEl).queryByText("旧错误")).not.toBeInTheDocument();
      expect(within(queuedEl).getByText("2026-04-02 02:00:00")).toBeInTheDocument();
      expect(within(queuedEl).getByRole("button", { name: "停止" })).toBeInTheDocument();
      expect(within(queuedEl).queryByRole("button", { name: /^(立即备份|立即执行|重试)$/ })).not.toBeInTheDocument();
      if (isList) expect(queuedEl).not.toHaveAttribute("data-failed");

      for (const idleName of ["旧待执行任务", "非排队任务"]) {
        const idleEl = containerFor(idleName);
        expect(within(idleEl).getByText("待执行")).toBeInTheDocument();
        expect(within(idleEl).queryByText("等待执行")).not.toBeInTheDocument();
        expect(within(idleEl).getByRole("button", { name: /^(立即备份|立即执行)$/ })).toBeInTheDocument();
        expect(within(idleEl).queryByRole("button", { name: "停止" })).not.toBeInTheDocument();
      }

      const mixedEl = containerFor("混合运行任务");
      expect(within(mixedEl).getByText("执行中")).toBeInTheDocument();
      expect(within(mixedEl).queryByText("等待执行")).not.toBeInTheDocument();
      expect(within(mixedEl).getByRole("progressbar")).toHaveAttribute("aria-valuenow", "35");
      expect(within(mixedEl).getByRole("button", { name: "停止" })).toBeInTheDocument();
    };

    const gridView = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    assertView((name) => screen.getByRole("article", { name }), false);
    gridView.unmount();

    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    const listView = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    assertView((name) => within(screen.getByRole("table")).getByText(name).closest("tr")!, true);
    listView.unmount();

    authRef.current.role = "viewer";
    const viewerList = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(within(screen.getByRole("table")).queryByRole("button", { name: "停止" })).not.toBeInTheDocument();
    viewerList.unmount();

    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("cards"));
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(screen.queryByRole("button", { name: "停止" })).not.toBeInTheDocument();
  });

  it("guards queued-only cancel against transition to running, active pending, cleared, and identity change, and keeps mixed active on stopConfirm", async () => {
    const cancelTask = vi.fn().mockResolvedValue(undefined);
    const pauseTask = vi.fn().mockResolvedValue(undefined);
    const updateTask = vi.fn().mockResolvedValue(undefined);
    const refreshTasks = vi.fn().mockResolvedValue(undefined);
    const queuedTask = taskFixture({
      id: 205,
      name: "排队任务",
      status: "success",
      hasActiveRun: false,
      hasQueuedExecution: true,
    });
    createContext({ cancelTask, pauseTask, updateTask, refreshTasks, tasks: [queuedTask] });
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    vi.mocked(toast.error).mockClear();

    // Unscheduled queued-only omits schedule-unchanged sentence; declining sends nothing.
    confirmMock.mockResolvedValueOnce(false);
    await user.click(screen.getByRole("button", { name: "停止" }));
    expect(confirmMock).toHaveBeenCalledWith({
      title: "取消排队中的执行？",
      description: "「排队任务」（#205）尚未开始，将取消已排队的执行。",
      cancelText: "保留排队",
      confirmText: "取消执行",
      tone: "destructive",
    });
    expect(cancelTask).not.toHaveBeenCalled();

    // queue -> running aborts with actionChanged.
    const toRunningConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => toRunningConfirm.promise);
    await user.click(screen.getByRole("button", { name: "停止" }));
    tasksRef.current.tasks = [{ ...queuedTask, hasQueuedExecution: false, hasActiveRun: true, activeRunStatus: "running" }];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => toRunningConfirm.resolve(true));
    expect(cancelTask).not.toHaveBeenCalled();
    expect(toast.error).toHaveBeenCalledWith(i18n.t("tasks.actionChanged"));

    // queued-only -> active pending TaskRun aborts with actionChanged.
    tasksRef.current.tasks = [queuedTask];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    vi.mocked(toast.error).mockClear();
    const toPendingRunConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => toPendingRunConfirm.promise);
    await user.click(screen.getByRole("button", { name: "停止" }));
    tasksRef.current.tasks = [{ ...queuedTask, hasQueuedExecution: false, hasActiveRun: true, activeRunStatus: "pending" }];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => toPendingRunConfirm.resolve(true));
    expect(cancelTask).not.toHaveBeenCalled();
    expect(toast.error).toHaveBeenCalledWith(i18n.t("tasks.actionChanged"));

    // queued-only -> cleared aborts with actionChanged.
    tasksRef.current.tasks = [queuedTask];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    vi.mocked(toast.error).mockClear();
    const clearedConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => clearedConfirm.promise);
    await user.click(screen.getByRole("button", { name: "停止" }));
    tasksRef.current.tasks = [{ ...queuedTask, hasQueuedExecution: false, hasActiveRun: false }];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => clearedConfirm.resolve(true));
    expect(cancelTask).not.toHaveBeenCalled();
    expect(toast.error).toHaveBeenCalledWith(i18n.t("tasks.actionChanged"));

    // Identity change during confirm aborts silently.
    tasksRef.current.tasks = [queuedTask];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    vi.mocked(toast.error).mockClear();
    const identityConfirm = createDeferred<boolean>();
    confirmMock.mockImplementationOnce(() => identityConfirm.promise);
    await user.click(screen.getByRole("button", { name: "停止" }));
    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await act(async () => identityConfirm.resolve(true));
    expect(cancelTask).not.toHaveBeenCalled();
    expect(toast.error).not.toHaveBeenCalled();

    // Mixed active keeps stopConfirm copy.
    authRef.current.role = "admin";
    const mixedTask = taskFixture({
      id: 208,
      name: "混合运行任务",
      status: "failed",
      hasActiveRun: true,
      activeRunStatus: "running",
      hasQueuedExecution: true,
      cronSpec: "0 2 * * *",
    });
    createContext({ cancelTask, pauseTask, updateTask, refreshTasks, tasks: [mixedTask] });
    view.unmount();
    const mixedView = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    confirmMock.mockResolvedValueOnce(false);
    await user.click(screen.getByRole("button", { name: "停止" }));
    expect(confirmMock).toHaveBeenLastCalledWith({
      title: "停止当前执行？",
      description: "将停止「混合运行任务」（#208）正在进行和已排队的执行，本次已写入的内容可能不完整。定时计划不变。",
      cancelText: "继续运行",
      confirmText: "停止执行",
      tone: "destructive",
    });

    // Confirmed queued-only in list view cancels once and refreshes once without pause/update.
    mixedView.unmount();
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    const queuedCronList = taskFixture({
      id: 209,
      name: "列表排队任务",
      status: "failed",
      hasActiveRun: false,
      hasQueuedExecution: true,
      cronSpec: "0 2 * * *",
      nextRunAt: "2026-04-02 02:00:00",
    });
    createContext({ cancelTask, pauseTask, updateTask, refreshTasks, tasks: [queuedCronList] });
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    refreshTasks.mockClear();
    confirmMock.mockResolvedValueOnce(true);
    const table = screen.getByRole("table");
    await user.click(within(table).getByRole("button", { name: "停止" }));
    await waitFor(() => expect(cancelTask).toHaveBeenCalledWith(209));
    expect(cancelTask).toHaveBeenCalledTimes(1);
    expect(refreshTasks).toHaveBeenCalledTimes(1);
    expect(pauseTask).not.toHaveBeenCalled();
    expect(updateTask).not.toHaveBeenCalled();
    expect(within(table).getByText("2026-04-02 02:00:00")).toBeInTheDocument();
  });

  it("merges node into task identity and keeps sticky opaque actions column in list view", () => {
    window.localStorage.setItem("xirang.tasks.view", JSON.stringify("list"));
    createContext({
      tasks: [
        taskFixture({ id: 301, name: "失败列表任务", nodeName: "node-prod-1", status: "failed" }),
        taskFixture({ id: 302, name: "暂停列表任务", nodeName: "node-dr-2", status: "pending", enabled: false }),
      ],
    });
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    const region = screen.getByRole("region", { name: "任务列表" });
    expect(region).toHaveClass("tasks-table-region");

    const table = screen.getByRole("table");
    const headers = within(table).getAllByRole("columnheader");
    expect(headers).toHaveLength(6);
    expect(within(table).queryByRole("columnheader", { name: "节点" })).not.toBeInTheDocument();
    expect(headers[5]).toHaveClass("sticky", "right-0", "border-l");

    const failedRow = within(table).getByText("失败列表任务").closest("tr");
    expect(failedRow).toHaveAttribute("data-failed", "true");
    expect(failedRow).toHaveClass("tasks-table-row");
    expect(within(failedRow!).getByText("node-prod-1")).toBeInTheDocument();
    expect(failedRow!.lastElementChild).toHaveClass("tasks-table-sticky-cell", "sticky", "right-0", "border-l");

    const pausedRow = within(table).getByText("暂停列表任务").closest("tr");
    expect(pausedRow).toHaveAttribute("data-muted", "true");

    // Viewer omits checkbox column (5 columns total).
    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(within(screen.getByRole("table")).getAllByRole("columnheader")).toHaveLength(5);

    // Empty state spans all visible columns.
    authRef.current.role = "admin";
    createContext({ tasks: [], tasksLoading: false, tasksLoaded: true, tasksError: null });
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(within(screen.getByRole("table")).getByText("还没有任务").closest("td")).toHaveAttribute("colspan", "6");

    authRef.current.role = "viewer";
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    expect(within(screen.getByRole("table")).getByText("还没有任务").closest("td")).toHaveAttribute("colspan", "5");
  });

  it("opens batch command with distinct nodes from selected tasks", async () => {
    createContext({ tasks: [
      taskFixture({ id: 301, name: "任务甲", nodeId: 1 }),
      taskFixture({ id: 302, name: "任务乙", nodeId: 1 }),
      taskFixture({ id: 303, name: "任务丙", nodeId: 2 }),
    ] });
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务甲" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务乙" }));
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(screen.getByRole("menuitem", { name: "批量执行命令 (1)" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("checkbox", { name: /node-prod-1/ })).toBeChecked();
    expect(within(dialog).getByRole("checkbox", { name: /node-dr-2/ })).not.toBeChecked();
  });

  it("disables batch command until every retained selection and its node is available", async () => {
    const tasks = [
      taskFixture({ id: 301, name: "任务甲", nodeId: 1 }),
      taskFixture({ id: 302, name: "任务乙", nodeId: 2 }),
    ];
    createContext({ tasks, tasksInventoryComplete: true });
    const user = userEvent.setup();
    const view = render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务甲" }));
    await user.click(screen.getByRole("checkbox", { name: "选择任务 任务乙" }));

    tasksRef.current.tasks = [tasks[0]];
    tasksRef.current.tasksInventoryComplete = false;
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    const unavailableCommand = screen.getByRole("menuitem", { name: /批量执行命令 \(1\)/ });
    expect(unavailableCommand).toHaveAttribute("aria-disabled", "true");
    expect(unavailableCommand).toHaveTextContent("请等待所有已选任务及其节点加载完成后再批量执行命令。");
    expect(screen.getByRole("menuitem", { name: "触发 2 个任务" })).not.toHaveAttribute("aria-disabled", "true");
    fireEvent.click(unavailableCommand);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await user.keyboard("{Escape}");

    tasksRef.current.tasks = tasks;
    nodesRef.current.nodes = [{ id: 1, name: "node-prod-1" }];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    expect(screen.getByRole("menuitem", { name: /批量执行命令 \(1\)/ })).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Escape}");

    nodesRef.current.nodes = [{ id: 1, name: "node-prod-1" }, { id: 2, name: "node-dr-2" }];
    view.rerender(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("button", { name: "批量操作 (2)" }));
    await user.click(screen.getByRole("menuitem", { name: "批量执行命令 (2)" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("checkbox", { name: /node-prod-1/ })).toBeChecked();
    expect(within(dialog).getByRole("checkbox", { name: /node-dr-2/ })).toBeChecked();
  });

  it("opens batch command with no task selection", async () => {
    createContext();
    const user = userEvent.setup();
    render(<MemoryRouter><TasksPage /></MemoryRouter>);
    await user.click(screen.getByRole("button", { name: "批量操作" }));
    await user.click(screen.getByRole("menuitem", { name: "批量执行命令 (0)" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("checkbox", { name: /node-prod-1/ })).not.toBeChecked();
    expect(within(dialog).getByRole("checkbox", { name: /node-dr-2/ })).not.toBeChecked();
  });

  describe("composed tasks", () => {
    // The backend projects an unbound composed task with the legacy default summary.
    const unboundSummary = {
      mode: "legacy_mutable" as const,
      state: "legacy" as const,
      reasonCode: "legacy" as const,
      capabilityRevision: 1,
      taskRevision: "3",
      seedFullCopyRequired: false,
    };
    const activatedSummary = (overrides: Record<string, unknown> = {}) => ({
      mode: "versioned_full_copy" as const,
      state: "ready" as const,
      reasonCode: "ready" as const,
      capabilityRevision: 1,
      taskRevision: "4",
      seedFullCopyRequired: false,
      ...overrides,
    });
    const composedTask = (overrides: Record<string, unknown> = {}) => ({
      id: 301,
      name: "组合任务",
      policyName: "组合任务",
      nodeId: 1,
      nodeName: "node-prod-1",
      status: "pending" as const,
      progress: 0,
      startedAt: "—",
      speedMbps: 0,
      enabled: false,
      revision: "3",
      executorType: "composed" as const,
      backupSources: { version: 1, sources: [{ id: "files-1", kind: "files", path: "/srv", output: "files", excludes: [] }] },
      rsyncPublication: unboundSummary,
      ...overrides,
    });

    it("continues a composed create into source setup for the new paused task", async () => {
      const user = userEvent.setup();
      createContext({ tasks: [composedTask()], createTask: vi.fn().mockResolvedValue(301) });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);

      await user.click(screen.getByRole("button", { name: "新建任务" }));
      await user.click(screen.getByTestId("create-composed-btn"));

      const dialog = await screen.findByRole("dialog", { name: "设置来源：组合任务" });
      expect(within(dialog).getByText("任务 #301 已创建，当前为暂停状态。")).toBeInTheDocument();
      expect(within(dialog).getByRole("button", { name: "激活" })).toBeDisabled();
    });

    it("guides an unbound task to setup instead of resume or trigger, for admins only", async () => {
      const user = userEvent.setup();
      createContext({ tasks: [composedTask()] });
      const { unmount } = render(<MemoryRouter><TasksPage /></MemoryRouter>);

      expect(screen.getByText("待设置")).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "启用任务" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /^(立即备份|立即执行)$/ })).not.toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "为任务 组合任务 设置来源" }));
      expect(await screen.findByRole("dialog", { name: "设置来源：组合任务" })).toBeInTheDocument();
      unmount();

      authRef.current = { ...authRef.current, role: "operator" };
      createContext({ tasks: [composedTask()] });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      expect(screen.getByText("待设置")).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "为任务 组合任务 设置来源" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "启用任务" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /^(立即备份|立即执行)$/ })).not.toBeInTheDocument();
    });

    it.each([
      ["a missing summary", { rsyncPublication: undefined }],
      ["preflight_required", { rsyncPublication: { ...unboundSummary, state: "preflight_required", reasonCode: "preflight_required" } }],
      ["an enabled imported task", { enabled: true }],
    ])("keeps setup reachable for %s", (_label, overrides) => {
      createContext({ tasks: [composedTask(overrides)] });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      expect(screen.getByText("待设置")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "为任务 组合任务 设置来源" })).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /^(立即备份|立即执行)$/ })).not.toBeInTheDocument();
    });

    it("keeps Resume for an activated paused task and drops setup", () => {
      createContext({ tasks: [composedTask({ revision: "4", rsyncPublication: activatedSummary() })] });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      expect(screen.queryByText("待设置")).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "为任务 组合任务 设置来源" })).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "启用任务" })).toBeInTheDocument();
    });

    it("browses the latest committed point with the composed task context", async () => {
      const user = userEvent.setup();
      const pointId = "0123456789abcdef0123456789abcdef";
      createContext({
        tasks: [composedTask({
          enabled: true,
          revision: "4",
          rsyncPublication: activatedSummary({
            state: "committed",
            previewRecoveryPointId: pointId,
            previewBrowseState: "browsable",
          }),
        })],
      });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);

      await openTaskMoreMenu(user, "组合任务");
      const browse = await screen.findByRole("menuitem", { name: "查看备份文件" });
      expect(browse).toHaveAttribute("href", `/app/backups/data?taskId=301&recoveryPointId=${pointId}`);
      expect(screen.queryByRole("menuitem", { name: "刷新备份存储关联…" })).not.toBeInTheDocument();
    });

    it("offers composed browse only to roles that can open backup data", async () => {
      const user = userEvent.setup();
      const pointId = "0123456789abcdef0123456789abcdef";
      const browsableTask = () => composedTask({
        enabled: true,
        revision: "4",
        rsyncPublication: activatedSummary({
          state: "committed",
          previewRecoveryPointId: pointId,
          previewBrowseState: "browsable",
        }),
      });

      authRef.current = { ...authRef.current, role: "operator" };
      createContext({ tasks: [browsableTask()] });
      const { unmount } = render(<MemoryRouter><TasksPage /></MemoryRouter>);
      await openTaskMoreMenu(user, "组合任务");
      expect(await screen.findByRole("menuitem", { name: "查看备份文件" }))
        .toHaveAttribute("href", `/app/backups/data?taskId=301&recoveryPointId=${pointId}`);
      unmount();

      authRef.current = { ...authRef.current, role: "viewer" };
      createContext({ tasks: [browsableTask()] });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      expect(screen.getByRole("button", { name: "查看 组合任务 (#301) 执行历史" })).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "任务 组合任务 更多操作" })).not.toBeInTheDocument();
      expect(screen.queryByRole("menuitem", { name: "查看备份文件" })).not.toBeInTheDocument();
    });

    it("offers no browse before a committed point is browsable", async () => {
      const user = userEvent.setup();
      createContext({
        tasks: [composedTask({
          enabled: true,
          revision: "4",
          rsyncPublication: activatedSummary({ previewRecoveryPointId: "0123456789abcdef0123456789abcdef", previewBrowseState: "indexing" }),
        })],
      });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);

      await openTaskMoreMenu(user, "组合任务");
      expect(screen.queryByRole("menuitem", { name: "查看备份文件" })).not.toBeInTheDocument();
    });

    it("routes composed history to Files and isolated recovery with the source inventory note", async () => {
      const user = userEvent.setup();
      createContext({ tasks: [composedTask({ enabled: true })] });
      render(<MemoryRouter><TasksPage /></MemoryRouter>);

      await user.click(screen.getByRole("button", { name: "查看 组合任务 (#301) 执行历史" }));

      expect(screen.getByRole("link", { name: /查看此任务的备份|view this task’s backups/i }))
        .toHaveAttribute("href", "/app/backups/data?taskId=301");
      expect(screen.getByRole("link", { name: "选择恢复点" }))
        .toHaveAttribute("href", "/app/backups/recovery?taskId=301");
      expect(screen.getByText(/\.xirang-sources\.json/)).toBeInTheDocument();
      expect(screen.getByTestId("task-run-history")).toBeInTheDocument();
    });
  });

  describe("create navigation intent and receipt locating", () => {
    it("waits for data readiness, strips only the intent key, and returns focus to Hero create on close", async () => {
      const user = userEvent.setup();
      createContext({ tasksLoading: true, tasksLoaded: false });

      const { rerender } = render(
        <MemoryRouter initialEntries={[{ pathname: "/app/tasks", state: { openCreateTask: true, keep: "yes" } }]}>
          <TasksPage />
        </MemoryRouter>,
      );

      expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();
      expect(navigateMock).toHaveBeenCalledWith(
        { pathname: "/app/tasks", search: "", hash: "" },
        { replace: true, state: { keep: "yes" } },
      );

      createContext({ tasksLoading: false, tasksLoaded: true });
      rerender(
        <MemoryRouter initialEntries={[{ pathname: "/app/tasks", state: { openCreateTask: true, keep: "yes" } }]}>
          <TasksPage />
        </MemoryRouter>,
      );

      expect(await screen.findByTestId("create-dialog")).toBeInTheDocument();
      await user.click(screen.getByTestId("create-close-btn"));
      expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "新建任务" })).toHaveFocus();
    });

    it("clears create intent without opening or writing for viewer and transitioning sessions", () => {
      const createTask = vi.fn();
      authRef.current = { ...authRef.current, role: "viewer" };
      createContext({ createTask });

      const viewer = render(
        <MemoryRouter initialEntries={[{ pathname: "/app/tasks", state: { openCreateTask: true } }]}>
          <TasksPage />
        </MemoryRouter>,
      );
      expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();
      expect(navigateMock).toHaveBeenCalledWith(
        { pathname: "/app/tasks", search: "", hash: "" },
        { replace: true, state: null },
      );
      expect(createTask).not.toHaveBeenCalled();
      viewer.unmount();

      navigateMock.mockReset();
      authRef.current = { ...authRef.current, role: "admin", authTransitioning: true };
      render(
        <MemoryRouter initialEntries={[{ pathname: "/app/tasks", state: { openCreateTask: true } }]}>
          <TasksPage />
        </MemoryRouter>,
      );
      expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();
      expect(createTask).not.toHaveBeenCalled();
    });

    it("drops a pending create intent if identity changes before data finishes loading", () => {
      createContext({ tasksLoading: true, tasksLoaded: false });

      const { rerender } = render(
        <MemoryRouter initialEntries={[{ pathname: "/app/tasks", state: { openCreateTask: true } }]}>
          <TasksPage />
        </MemoryRouter>,
      );
      expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();

      authRef.current = { ...authRef.current, token: "other-token", role: "operator" };
      createContext({ tasksLoading: false, tasksLoaded: true });
      rerender(
        <MemoryRouter initialEntries={[{ pathname: "/app/tasks", state: { openCreateTask: true } }]}>
          <TasksPage />
        </MemoryRouter>,
      );
      expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();
    });

    describe("node prefill", () => {
      const at = (state: unknown) => [{ pathname: "/app/tasks", state }];
      const page = (state: unknown, strict = false) => {
        const tree = <MemoryRouter initialEntries={at(state)}><TasksPage /></MemoryRouter>;
        return strict ? <StrictMode>{tree}</StrictMode> : tree;
      };
      const prefill = () => JSON.parse(screen.getByTestId("create-prefill").textContent ?? "null") as unknown;

      it.each([false, true])("opens with the node's prefill once it is redeemed (StrictMode: %s)", async (strict) => {
        const warning = vi.mocked(toast.warning).mockClear();
        createContext({ tasksLoading: true, tasksLoaded: false });
        const state = { ...createNodeBackupIntent(2, "/srv/data", "files"), keep: "yes" };
        const { rerender } = render(page(state, strict));

        expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();
        expect(navigateMock).toHaveBeenCalledWith(expect.anything(), { replace: true, state: { keep: "yes" } });

        createContext({ tasksLoading: false, tasksLoaded: true });
        rerender(page(state, strict));
        await screen.findByTestId("create-dialog");
        expect(prefill()).toEqual({ nodeId: 2, sourcePath: "/srv/data", source: "files" });
        expect(warning).not.toHaveBeenCalled();
      });

      it("does not carry the prefill into the next new task", async () => {
        const user = userEvent.setup();
        createContext();
        render(page(createNodeBackupIntent(2)));
        await screen.findByTestId("create-dialog");
        expect(prefill()).toEqual({ nodeId: 2 });

        await user.click(screen.getByTestId("create-close-btn"));
        await user.click(screen.getByRole("button", { name: "新建任务" }));
        await screen.findByTestId("create-dialog");
        expect(prefill()).toBeNull();
      });

      it("opens an ordinary form and says so when the ticket is stale", async () => {
        const warning = vi.mocked(toast.warning).mockClear();
        const stale = createNodeBackupIntent(2);
        createNodeBackupIntent(3);
        createContext();
        render(page(stale));
        await screen.findByTestId("create-dialog");
        expect(prefill()).toBeNull();
        expect(warning).toHaveBeenCalledWith(i18n.t("tasks.backupIntentExpired"));
      });

      it("drops the prefill when the identity changes before the data is ready", () => {
        const state = createNodeBackupIntent(2, "/srv/private");
        createContext({ tasksLoading: true, tasksLoaded: false });
        const { rerender } = render(page(state));
        authRef.current = { ...authRef.current, token: "other-token" };
        createContext();
        rerender(page(state));
        expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();
      });
    });

    it("leaves for a new policy only as an administrator", async () => {
      const user = userEvent.setup();
      createContext();
      const { unmount } = render(<MemoryRouter><TasksPage /></MemoryRouter>);
      await user.click(screen.getByRole("button", { name: "新建任务" }));
      await user.click(await screen.findByRole("button", { name: "mock new policy" }));
      expect(screen.queryByTestId("create-dialog")).not.toBeInTheDocument();
      expect(navigateMock).toHaveBeenCalledWith("/app/policies", { state: { openCreatePolicy: true, createPolicyScope: "database_only" } });
      unmount();

      authRef.current = { ...authRef.current, role: "operator" };
      render(<MemoryRouter><TasksPage /></MemoryRouter>);
      await user.click(screen.getByRole("button", { name: "新建任务" }));
      await screen.findByTestId("create-dialog");
      expect(screen.queryByRole("button", { name: "mock new policy" })).not.toBeInTheDocument();
    });

    function SearchProbe() {
      const location = useLocation();
      return <div data-testid="search-probe">{location.search}</div>;
    }

    it.each([
      ["manual", "create-save-btn", "任务 #201 已创建，未发起执行；未配置定时计划或前置任务。"],
      ["scheduled", "create-scheduled-btn", "任务 #201 已创建，未发起执行；已保存定时计划。"],
      ["dependency", "create-dependency-btn", "任务 #201 已创建，未发起执行；已保存前置任务 #101 配置。"],
      ["composed", "create-composed-btn", "任务 #201 已创建并保持暂停，未发起执行；请继续配置并激活备份来源。"],
    ] as const)("locates the new %s task by exact ID with an accurate no-run-started receipt", async (mode, btnId, expectedToast) => {
      const user = userEvent.setup();
      const triggerTask = vi.fn();
      window.localStorage.setItem("xirang.tasks.keyword", JSON.stringify("no-match-filter"));
      createContext({
        tasks: [
          taskFixture({ id: 101, name: "前置任务", status: "failed" }),
          taskFixture({
            id: 201,
            name: "新建结果任务",
            status: "pending",
            ...(mode === "composed"
              ? {
                executorType: "composed" as const,
                enabled: false,
                backupSources: { version: 1 as const, sources: [{ id: "files-1", kind: "files" as const, path: "/srv", output: "files", excludes: [] }] },
              }
              : {}),
          }),
        ],
        createTask: vi.fn().mockResolvedValue(201),
        triggerTask,
      });
      vi.mocked(toast.success).mockClear();

      const { container } = render(
        <MemoryRouter initialEntries={["/app/tasks?policyId=999"]}>
          <TasksPage />
          <SearchProbe />
        </MemoryRouter>,
      );

      await user.click(within(screen.getByRole("banner")).getByRole("button", { name: "新建任务" }));
      await user.click(screen.getByTestId(btnId));

      expect(toast.success).toHaveBeenCalledWith(expectedToast, { id: "task-lifecycle:201" });
      expect(triggerTask).not.toHaveBeenCalled();
      await waitFor(() => {
        expect(screen.getByTestId("search-probe")).toHaveTextContent("?taskIds=201");
      });
      if (mode === "composed") {
        const dialog = await screen.findByRole("dialog", { name: "设置来源：新建结果任务" });
        expect(within(dialog).getByText("任务 #201 已创建，当前为暂停状态。")).toBeInTheDocument();
        expect(container).toHaveAttribute("aria-hidden", "true");
        expect(screen.queryByRole("button", { name: "显示全部任务" })).not.toBeInTheDocument();
        await user.click(within(dialog).getByRole("button", { name: "关闭" }));
        await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
        expect(container).not.toHaveAttribute("aria-hidden");
      }
      expect(screen.getByText("新建结果任务")).toBeInTheDocument();
      expect(screen.queryByText("前置任务")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "显示全部任务" })).toBeInTheDocument();
    });

    it.each([
      ["manual", "create-manual-disabled-policy-btn", "任务 #201 已创建，未发起执行；关联策略已停用，启用前无法运行。"],
      ["scheduled", "create-scheduled-disabled-policy-btn", "任务 #201 已创建，未发起执行；已保存定时计划；关联策略已停用，启用前无法运行。"],
      ["dependency", "create-dependency-disabled-policy-btn", "任务 #201 已创建，未发起执行；已保存前置任务 #101 配置；关联策略已停用，启用前无法运行。"],
      ["composed", "create-composed-disabled-policy-btn", "任务 #201 已创建并保持暂停，未发起执行；请继续配置并激活备份来源。"],
    ] as const)("reports disabled linked policy accurately for %s without promising trigger", async (mode, btnId, expectedToast) => {
      const user = userEvent.setup();
      const triggerTask = vi.fn();
      createContext({
        tasks: [taskFixture({
          id: 201,
          name: "停用策略任务",
          status: "pending",
          ...(mode === "composed"
            ? {
              executorType: "composed" as const,
              enabled: false,
              backupSources: { version: 1 as const, sources: [{ id: "files-1", kind: "files" as const, path: "/srv", output: "files", excludes: [] }] },
            }
            : {}),
        })],
        policies: [{ id: 7, name: "已停用策略", enabled: false }],
        createTask: vi.fn().mockResolvedValue(201),
        triggerTask,
      });
      vi.mocked(toast.success).mockClear();

      const { container } = render(
        <MemoryRouter initialEntries={["/app/tasks"]}>
          <TasksPage />
          <SearchProbe />
        </MemoryRouter>,
      );

      await user.click(within(screen.getByRole("banner")).getByRole("button", { name: "新建任务" }));
      await user.click(screen.getByTestId(btnId));

      expect(toast.success).toHaveBeenCalledWith(expectedToast, { id: "task-lifecycle:201" });
      expect(triggerTask).not.toHaveBeenCalled();
      await waitFor(() => {
        expect(screen.getByTestId("search-probe")).toHaveTextContent("?taskIds=201");
      });
      if (mode === "composed") {
        const dialog = await screen.findByRole("dialog", { name: "设置来源：停用策略任务" });
        expect(within(dialog).getByText("任务 #201 已创建，当前为暂停状态。")).toBeInTheDocument();
        expect(container).toHaveAttribute("aria-hidden", "true");
        expect(screen.queryByRole("button", { name: "显示全部任务" })).not.toBeInTheDocument();
        await user.click(within(dialog).getByRole("button", { name: "关闭" }));
        await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
        expect(container).not.toHaveAttribute("aria-hidden");
      }
      expect(screen.getByText("停用策略任务")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "显示全部任务" })).toBeInTheDocument();
    });

    it("does not claim a linked policy is disabled when policies failed to load", async () => {
      const user = userEvent.setup();
      createContext({
        tasks: [taskFixture({ id: 201, name: "新任务", status: "pending" })],
        policies: [{ id: 7, name: "陈旧策略", enabled: false }],
        policiesError: "failed to load policies",
        createTask: vi.fn().mockResolvedValue(201),
      });
      vi.mocked(toast.success).mockClear();

      render(
        <MemoryRouter initialEntries={["/app/tasks"]}>
          <TasksPage />
        </MemoryRouter>,
      );

      await user.click(within(screen.getByRole("banner")).getByRole("button", { name: "新建任务" }));
      await user.click(screen.getByTestId("create-scheduled-disabled-policy-btn"));

      expect(toast.success).toHaveBeenCalledWith("任务 #201 已创建，未发起执行；已保存定时计划。", { id: "task-lifecycle:201" });
    });
  });
});
