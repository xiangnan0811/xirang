import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router-dom";
import { nodeAccessLink } from "@/lib/access-links";
import { useSharedContext } from "@/context/shared-context.hooks";
import { useNodesContext } from "@/context/nodes-context.hooks";
import { useTaskReceipts, useTasksContext } from "@/context/tasks-context.hooks";
import { usePoliciesContext } from "@/context/policies-context.hooks";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DataSurface, DataSurfaceContent, DataSurfaceToolbar } from "@/components/ui/data-surface";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { Pagination } from "@/components/ui/pagination";
import { StatCardsSection } from "@/components/ui/stat-cards-section";
import { InventoryRetryAlert } from "@/components/ui/inventory-retry-alert";
import { toast } from "@/components/ui/toast-sonner";
import { BatchCommandDialog } from "@/components/batch-command-dialog";
import { BatchResultDialog } from "@/components/batch-result-dialog";
import {
  dialogOpenerFromTarget,
  focusablePeerOf,
  restoreConnectedDialogOpener,
  restoreDialogOpenerOrFallback,
} from "@/components/ui/dialog-opener";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { BACKUP_ASSETS_STATUS_HREF, indexBackupAssetsTaskIssues } from "@/features/backup-assets/backup-assets-status-model";
import { RECOVERY_BATCH_STATE_KEY } from "@/features/backup-assets/recovery-batch-model";
import { useBackupAssetsStatus } from "@/features/backup-assets/use-backup-assets-status";
import { RECOVERY_BATCH_MAX_ITEMS } from "@/lib/api/recovery-batch-api";
import { useClientPagination } from "@/hooks/use-client-pagination";
import { useConfirm } from "@/hooks/use-confirm";
import { databaseRepairTargets, useDatabaseRepairPreviews } from "@/hooks/use-database-repair-previews";
import { usePageFilters } from "@/hooks/use-page-filters";
import { usePersistentState } from "@/hooks/use-persistent-state";
import { useStepUpAction } from "@/hooks/use-step-up-action";
import { useVisibilityPolling } from "@/hooks/use-visibility-polling";
import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { useAuth } from "@/context/auth-context.hooks";
import { sensitiveStepUpBlock } from "@/lib/sensitive-step-up";
import { StepUpPrerequisiteError } from "@/lib/step-up-prerequisite";
import type { AuthRole } from "@/context/auth-context.shared";
import { canAccessBackupData } from "@/lib/backup-navigation";
import { apiClient } from "@/lib/api/client";
import { createTaskBatchTriggerApi } from "@/lib/api/task-batch-trigger-api";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { getErrorMessage } from "@/lib/utils";
import { taskErrorAction } from "@/lib/task-error-summary";
import { ApiError, getAuthSessionGeneration, isAuthTransitionActive, subscribeAuthSessionGeneration } from "@/lib/api/core";
import { consumeNodeBackupIntent, type NodeBackupIntent } from "@/lib/node-backup-intent";
import type { NewTaskInput, TaskRecord, TaskRunRecord, UpdateTaskInput } from "@/types/domain";
import { TasksGrid } from "@/pages/tasks-page.grid";
import { TaskReceipts } from "@/pages/tasks-page.receipts";
import { TasksTable } from "@/pages/tasks-page.table";
import {
  canManageTaskRcloneVersioning,
  canManageTaskRsyncVersioning,
  canSetupComposedSources,
  taskRunBlock,
} from "@/pages/tasks-page.actions-menu.utils";
import {
  backupRisk,
  needsDatabasePreview,
  computeTaskStats,
  getVisibleChainTasks,
  isSavedScheduleSyncUnavailableError,
  isTaskActivelyRunning,
  matchesTaskStatusFilter,
  normalizeSortBy,
  normalizeStatusFilter,
  hasCurrentTaskError,
  orderTasksWithDependencyChains,
  NODE_BACKUP_INTENT_STATE_KEY,
  OPEN_CREATE_TASK_STATE_KEY,
  sortTasks,
  taskActivity,
  taskBackupLinkState,
  taskPreviewConnectEligibility,
  type BackupRisk,
  type PendingByTaskId,
  type TaskFilesOpenMode,
  type TaskPendingAction,
  type TaskSortBy,
  type TaskStatusFilter,
} from "@/pages/tasks-page.utils";
import { TasksPageDialogs } from "@/pages/tasks-page.dialogs";
import { describeRunScope, followersByTask } from "@/pages/tasks-page.run-scope";
import { TasksFilters } from "@/pages/tasks-page.filters";
import { TasksHero } from "@/pages/tasks-page.hero";
import "./tasks-page.css";

const keywordStorageKey = "xirang.tasks.keyword";
const statusStorageKey = "xirang.tasks.status";
const nodeStorageKey = "xirang.tasks.node";
const viewStorageKey = "xirang.tasks.view";
const sortStorageKey = "xirang.tasks.sort";
const taskBatchTriggerApi = createTaskBatchTriggerApi();

type TasksViewMode = "cards" | "list";

function definiteRefusal(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  const status = error.httpStatus ?? error.status;
  return status >= 400 && status < 500 && status !== 408;
}

function isTaskWriteRole(role: AuthRole | null): boolean {
  return role === "admin" || role === "operator";
}

function isTaskTriggerRole(role: AuthRole | null): boolean {
  return role === "admin" || role === "operator";
}

function readOpenCreateTaskIntent(state: unknown): boolean {
  return (
    typeof state === "object"
    && state !== null
    && Object.hasOwn(state, OPEN_CREATE_TASK_STATE_KEY)
    && (state as Record<string, unknown>)[OPEN_CREATE_TASK_STATE_KEY] === true
  );
}

/** The one-time id of a node's prefill, or undefined for a plain "new task" link. */
function readNodeBackupTicket(state: unknown): unknown {
  return typeof state === "object" && state !== null && Object.hasOwn(state, NODE_BACKUP_INTENT_STATE_KEY)
    ? (state as Record<string, unknown>)[NODE_BACKUP_INTENT_STATE_KEY]
    : undefined;
}

function withoutOpenCreateTaskIntent(state: unknown): Record<string, unknown> | null {
  if (typeof state !== "object" || state === null) return null;
  const rest = Object.fromEntries(
    Object.entries(state).filter(([key]) => key !== OPEN_CREATE_TASK_STATE_KEY && key !== NODE_BACKUP_INTENT_STATE_KEY),
  );
  return Object.keys(rest).length > 0 ? rest : null;
}

function createReceiptKey(input: NewTaskInput, policyDisabled: boolean) {
  if (input.executorType === "composed") return "tasks.createSuccessComposedPaused" as const;
  if (input.dependsOnTaskId != null) {
    return policyDisabled
      ? ("tasks.createSuccessDependencyPolicyDisabled" as const)
      : ("tasks.createSuccessDependency" as const);
  }
  if (input.cronSpec?.trim()) {
    return policyDisabled
      ? ("tasks.createSuccessScheduledPolicyDisabled" as const)
      : ("tasks.createSuccessScheduled" as const);
  }
  return policyDisabled
    ? ("tasks.createSuccessManualPolicyDisabled" as const)
    : ("tasks.createSuccessManual" as const);
}

/** Null when the parameter is absent or names no task, so a damaged link shows the ordinary list. */
function parseTaskScope(value: string): ReadonlySet<number> | null {
  const ids = value.split(",").filter((part) => /^[1-9]\d*$/.test(part)).map(Number).filter(Number.isSafeInteger);
  return ids.length > 0 ? new Set(ids) : null;
}

export function TasksPage() {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const policyParam = searchParams.get("policyId") ?? "";
  const policyScope = /^[1-9]\d*$/.test(policyParam) && Number.isSafeInteger(Number(policyParam))
    ? Number(policyParam)
    : null;
  // Links from a reported problem name the exact tasks it concerns.
  const taskIdsParam = searchParams.get("taskIds") ?? "";
  const taskScope = useMemo(() => parseTaskScope(taskIdsParam), [taskIdsParam]);
  const {
    globalSearch,
    setGlobalSearch,
    refreshVersion = 0,
    overviewPollVersion = 0,
  } = useSharedContext();
  const { nodes, refreshNodes, nodesError, nodesLoading } = useNodesContext();
  const {
    tasks,
    tasksLoading,
    tasksError,
    tasksLoaded,
    tasksInventoryComplete = true,
    createTask,
    updateTask,
    deleteTask,
    triggerTask,
    cancelTask,
    retryTask,
    pauseTask,
    resumeTask,
    skipNextTask,
    refreshTasks,
    reloadTaskById,
  } = useTasksContext();
  const { policies, refreshPolicies, policiesError, policiesLoading } = usePoliciesContext();
  const loading = (tasksLoading || !tasksLoaded) && tasks.length === 0 && !tasksError;
  const requestFailed = Boolean(tasksError) && tasks.length === 0;
  const statsUnavailable = loading || requestFailed;
  const inventoryEmpty = tasksLoaded && !tasksLoading && !tasksError && tasks.length === 0;

  useEffect(() => {
    void refreshTasks();
  }, [refreshTasks, refreshVersion, overviewPollVersion]);

  useEffect(() => {
    void refreshNodes();
    void refreshPolicies();
  }, [refreshNodes, refreshPolicies, refreshVersion]);

  const hasActiveExecution = useMemo(
    () => tasks.some((task) => isTaskActivelyRunning(task)),
    [tasks],
  );

  // Only poll actively executing tasks (running / retrying / active run) while tab is visible.
  useVisibilityPolling(
    () => {
      void refreshTasks();
    },
    5_000,
    { enabled: hasActiveExecution, immediate: false },
  );

  const { confirm, dialog, cancelPending } = useConfirm();

  const {
    keyword: savedKeyword,
    setKeyword: setKeywordRaw,
    status: statusFilterRaw,
    setStatus: setStatusFilterRaw,
    node: savedNode,
    setNode: setNodeFilterRaw,
    deferredKeyword,
    reset: resetPageFilters,
  } = usePageFilters({
    keyword: { key: keywordStorageKey, default: "" },
    status: { key: statusStorageKey, default: "all" },
    node: { key: nodeStorageKey, default: "all" },
  }, globalSearch, setGlobalSearch);
  const [viewModeRaw, setViewModeRaw] =
    usePersistentState<string>(viewStorageKey, "cards");
  const [sortByRaw, setSortByRaw] =
    usePersistentState<string>(sortStorageKey, "attention_recent");

  const linked = policyScope !== null || taskScope !== null;
  const keyword = linked ? "" : savedKeyword;
  const nodeFilter = linked ? "all" : savedNode;
  const statusFilter = linked ? "all" : normalizeStatusFilter(statusFilterRaw);
  const sortBy = normalizeSortBy(sortByRaw);
  const viewMode: TasksViewMode = viewModeRaw === "list" ? "list" : "cards";

  const [createDialogOpen, setCreateDialogOpen] = useState(false);
  const [intentOpenedCreate, setIntentOpenedCreate] = useState(false);
  const [consumedIntentKey, setConsumedIntentKey] = useState<string | null>(null);
  const [pendingCreateIntent, setPendingCreateIntent] = useState<{
    token: string;
    role: "admin" | "operator";
    authGeneration: number;
    /** `redeeming` until the effect below has exchanged the ticket; the dialog reads its prefill only on opening. */
    backup: NodeBackupIntent | "redeeming" | null;
  } | null>(null);
  const [createPrefill, setCreatePrefill] = useState<{ backup: NodeBackupIntent; authGeneration: number } | null>(null);
  const redeemedIntentKeyRef = useRef<string | null>(null);
  const inventoryRef = useRef<HTMLDivElement | null>(null);
  const heroCreateButtonRef = useRef<HTMLButtonElement | null>(null);
  const taskActionsOpenerRef = useRef<HTMLElement | null>(null);
  const createTaskOpenerRef = useRef<HTMLElement | null>(null);
  const editTaskOpenerRef = useRef<HTMLElement | null>(null);
  const editorHandoffRef = useRef(false);
  const historyTaskOpenerRef = useRef<HTMLElement | null>(null);
  const pauseOpenerRef = useRef<HTMLElement | null>(null);
  const deleteOpenerRef = useRef<HTMLElement | null>(null);
  // Shared by the Rsync versioning and preview-connect dialogs: they never overlap, and a versioning
  // handoff to preview must still return focus to the control that opened versioning.
  const versioningPreviewOpenerRef = useRef<HTMLElement | null>(null);
  const rcloneVersioningOpenerRef = useRef<HTMLElement | null>(null);
  const composedSetupOpenerRef = useRef<HTMLElement | null>(null);
  const databaseRepairOpenerRef = useRef<HTMLElement | null>(null);
  const inFlightTaskIdsRef = useRef<Set<number>>(new Set());
  const cancelConfirmingTaskIdsRef = useRef<Set<number>>(new Set());
  const tokenRef = useRef<string | null>(null);
  const roleRef = useRef<AuthRole | null>(null);
  const mountedRef = useRef(false);
  const identityGenerationRef = useRef(0);

  const rememberTaskActionsOpener = (event: { target: EventTarget | null }) => {
    if (!(event.target instanceof Element)) return;
    const trigger = event.target.closest<HTMLElement>("[data-task-actions-trigger]");
    if (trigger) {
      taskActionsOpenerRef.current = trigger;
    }
  };

  const resolveMenuOpener = (opener?: EventTarget | null): HTMLElement | null =>
    dialogOpenerFromTarget(opener) ?? taskActionsOpenerRef.current;

  const restoreTaskDialogFocus = (
    event: Parameters<DialogCloseAutoFocus>[0],
    opener: HTMLElement | null,
  ) => {
    restoreDialogOpenerOrFallback(event, opener, (staleOpener) => {
      const inventory = inventoryRef.current;
      return focusablePeerOf(staleOpener, "data-task-actions-trigger", inventory) ?? inventory;
    });
  };

  const restoreCreateTaskOpener: DialogCloseAutoFocus = (event) => {
    restoreConnectedDialogOpener(event, createTaskOpenerRef.current);
  };
  const restoreEditTaskOpener: DialogCloseAutoFocus = (event) => {
    // The version setup opened from the editor owns the focus now and returns it to the same control.
    if (editorHandoffRef.current) {
      editorHandoffRef.current = false;
      event.preventDefault();
      return;
    }
    restoreTaskDialogFocus(event, editTaskOpenerRef.current ?? taskActionsOpenerRef.current);
  };
  const restoreHistoryTaskOpener: DialogCloseAutoFocus = (event) => {
    restoreTaskDialogFocus(event, historyTaskOpenerRef.current);
  };
  const restoreVersioningPreviewOpener: DialogCloseAutoFocus = (event) => {
    restoreTaskDialogFocus(event, versioningPreviewOpenerRef.current ?? taskActionsOpenerRef.current);
  };
  const restoreComposedSetupOpener: DialogCloseAutoFocus = (event) => {
    restoreTaskDialogFocus(event, composedSetupOpenerRef.current ?? taskActionsOpenerRef.current);
  };
  const restoreRcloneVersioningOpener: DialogCloseAutoFocus = (event) => {
    restoreTaskDialogFocus(event, rcloneVersioningOpenerRef.current ?? taskActionsOpenerRef.current);
  };
  const restoreDatabaseRepairOpener: DialogCloseAutoFocus = (event) => {
    restoreTaskDialogFocus(event, databaseRepairOpenerRef.current ?? taskActionsOpenerRef.current);
  };
  const restorePauseOpener: DialogCloseAutoFocus = (event) => {
    restoreTaskDialogFocus(event, pauseOpenerRef.current ?? taskActionsOpenerRef.current);
  };
  const restoreDeleteOpener: DialogCloseAutoFocus = (event) => {
    restoreTaskDialogFocus(event, deleteOpenerRef.current ?? taskActionsOpenerRef.current);
  };

  const openTaskCreateFromInventory = (open: boolean, opener?: EventTarget | null) => {
    if (open && !isTaskWriteRole(roleRef.current)) return;
    if (open) createTaskOpenerRef.current = dialogOpenerFromTarget(opener);
    setIntentOpenedCreate(false);
    setCreatePrefill(null);
    setCreateDialogOpen(open);
  };

  const { token: authToken, role, totpEnabled, authTransitioning } = useAuth();
  const authGeneration = useSyncExternalStore(subscribeAuthSessionGeneration, getAuthSessionGeneration);
  // One request for the whole page. The list never waits for it, and other roles cannot read it.
  const assetsStatus = useBackupAssetsStatus(role === "admin" && !authTransitioning ? authToken : null);
  const currentAssets = assetsStatus.failed ? null : assetsStatus.value;
  const assetIssues = useMemo(() => indexBackupAssetsTaskIssues(currentAssets), [currentAssets]);
  const [selectedRisk, setRiskFilter] = useState<BackupRisk>(null);
  const riskFilter = linked ? null : selectedRisk;
  const [receipts, setReceipts] = useTaskReceipts();
  if (assetsStatus.failed && riskFilter) setRiskFilter(null);
  const riskCounts = useMemo(() => {
    const counts = { mismatch: 0, possible: 0 };
    for (const task of tasks) {
      const risk = backupRisk(assetIssues.get(task.id));
      if (risk) counts[risk]++;
    }
    return counts;
  }, [tasks, assetIssues]);
  const canWriteTasks = Boolean(authToken) && !authTransitioning && isTaskWriteRole(role);
  const canTriggerTasks = isTaskTriggerRole(role);
  const hasCreateIntent = readOpenCreateTaskIntent(location.state);
  const nodeBackupTicket = hasCreateIntent ? readNodeBackupTicket(location.state) : undefined;
  const createDataReady = !tasksLoading
    && (tasksLoaded || Boolean(tasksError))
    && !nodesLoading
    && !policiesLoading;

  if (hasCreateIntent && consumedIntentKey !== location.key) {
    setConsumedIntentKey(location.key);
    const canAcceptIntent = Boolean(authToken)
      && !authTransitioning
      && !isAuthTransitionActive()
      && (role === "admin" || role === "operator");
    if (canAcceptIntent && authToken && (role === "admin" || role === "operator")) {
      setPendingCreateIntent({
        token: authToken, role, authGeneration,
        backup: nodeBackupTicket === undefined ? null : "redeeming",
      });
    } else {
      setPendingCreateIntent(null);
    }
  }

  if (pendingCreateIntent) {
    const stillValid = Boolean(authToken)
      && !authTransitioning
      && !isAuthTransitionActive()
      && pendingCreateIntent.token === authToken
      && pendingCreateIntent.role === role
      && pendingCreateIntent.authGeneration === authGeneration;
    if (!stillValid) {
      setPendingCreateIntent(null);
    } else if (createDataReady && pendingCreateIntent.backup !== "redeeming") {
      setPendingCreateIntent(null);
      setCreatePrefill(pendingCreateIntent.backup && { backup: pendingCreateIntent.backup, authGeneration });
      setIntentOpenedCreate(true);
      setCreateDialogOpen(true);
    }
  }

  // Redeeming works once, so the ref marks the navigation before StrictMode can replay this effect. It must run
  // before the effect below drops the ticket from the router state.
  useEffect(() => {
    if (nodeBackupTicket === undefined || redeemedIntentKeyRef.current === location.key) return;
    redeemedIntentKeyRef.current = location.key;
    const backup = consumeNodeBackupIntent(nodeBackupTicket);
    setPendingCreateIntent((pending) => (pending?.backup === "redeeming" ? { ...pending, backup } : pending));
    if (!backup && canWriteTasks && !isAuthTransitionActive()) toast.warning(t("tasks.backupIntentExpired"));
  }, [canWriteTasks, location.key, nodeBackupTicket, t]);

  useEffect(() => {
    if (!hasCreateIntent) return;
    navigate(
      { pathname: location.pathname, search: location.search, hash: location.hash },
      { replace: true, state: withoutOpenCreateTaskIntent(location.state) },
    );
  }, [hasCreateIntent, location.hash, location.pathname, location.search, location.state, navigate]);

  useLayoutEffect(() => {
    if (!intentOpenedCreate || !createDialogOpen) return;
    createTaskOpenerRef.current = heroCreateButtonRef.current;
  }, [createDialogOpen, intentOpenedCreate]);
  const canManageRsyncVersioning = role === "admin";
  const canManageRcloneVersioning = role === "admin";
  const canManageComposedSetup = role === "admin";
  const canConnectTaskPreview = role === "admin";
  const canBrowseBackupData = canAccessBackupData(role);
  const canRecover = role === "admin" && !authTransitioning;
  const withStepUp = useStepUpAction(
    STEP_UP_ACTIONS.taskBatchTrigger,
    { persist: false, reuseCached: false },
  );

  const [editDialogOpen, setEditDialogOpen] = useState(false);
  const [editingTask, setEditingTask] = useState<TaskRecord | null>(null);
  const [pendingByTaskId, setPendingByTaskId] = useState<PendingByTaskId>({});
  const [historyTask, setHistoryTask] = useState<TaskRecord | null>(null);
  const [selectedRun, setSelectedRun] = useState<TaskRunRecord | null>(null);
  const [rsyncVersioningTask, setRsyncVersioningTask] = useState<TaskRecord | null>(null);
  const [rcloneVersioningTask, setRcloneVersioningTask] = useState<TaskRecord | null>(null);
  const [composedSetup, setComposedSetup] = useState<{ taskId: number; justCreated: boolean } | null>(null);
  const [previewConnectTask, setPreviewConnectTask] = useState<TaskRecord | null>(null);
  const [previewConnectMode, setPreviewConnectMode] = useState<TaskFilesOpenMode>("reconnect");
  const [databaseRepairTask, setDatabaseRepairTask] = useState<TaskRecord | null>(null);
  const [batchDialogOpen, setBatchDialogOpen] = useState(false);
  const [batchDefaultNodeIds, setBatchDefaultNodeIds] = useState<number[] | undefined>();
  const [batchResult, setBatchResult] = useState<{ batchId: string; retain: boolean } | null>(null);
  const [selectedTaskIds, setSelectedTaskIds] = useState<number[]>([]);
  const [pauseConfirmTask, setPauseConfirmTask] = useState<TaskRecord | null>(null);
  const [deleteConfirmTask, setDeleteConfirmTask] = useState<TaskRecord | null>(null);
  // Chains are expanded by default; collapsed parent task IDs are stored in this set.
  const [collapsedChains, setCollapsedChains] = useState<Set<number>>(new Set());
  const [trackedIdentity, setTrackedIdentity] = useState<{ token: string | null; role: AuthRole | null }>({
    token: authToken,
    role,
  });

  // Commit auth after render so continuations see the settled identity.
  // Cleanup retires that generation before the next setup, including StrictMode's extra cycle.
  // cancelPending runs only after that retirement, so a resolved confirm cannot resume.
  useLayoutEffect(() => {
    const generation = identityGenerationRef.current + 1;
    identityGenerationRef.current = generation;
    tokenRef.current = authToken;
    roleRef.current = role;
    mountedRef.current = true;
    const inFlightTaskIds = inFlightTaskIdsRef.current;
    const cancelConfirmingTaskIds = cancelConfirmingTaskIdsRef.current;
    return () => {
      identityGenerationRef.current = generation + 1;
      mountedRef.current = false;
      taskActionsOpenerRef.current = null;
      rcloneVersioningOpenerRef.current = null;
      composedSetupOpenerRef.current = null;
      inFlightTaskIds.clear();
      cancelConfirmingTaskIds.clear();
      cancelPending();
    };
  }, [authToken, role, cancelPending]);

  if (trackedIdentity.token !== authToken || trackedIdentity.role !== role) {
    const tokenChanged = trackedIdentity.token !== authToken;
    setTrackedIdentity({ token: authToken, role });
    setRiskFilter(null);
    setHistoryTask(null);
    setSelectedRun(null);
    if (!canWriteTasks || tokenChanged) {
      if (pendingCreateIntent) setPendingCreateIntent(null);
      if (createPrefill) setCreatePrefill(null);
      if (intentOpenedCreate) setIntentOpenedCreate(false);
      if (createDialogOpen) setCreateDialogOpen(false);
      if (editDialogOpen) setEditDialogOpen(false);
      if (editingTask) setEditingTask(null);
      if (batchDialogOpen) setBatchDialogOpen(false);
      if (batchDefaultNodeIds !== undefined) setBatchDefaultNodeIds(undefined);
      if (pauseConfirmTask) setPauseConfirmTask(null);
      if (deleteConfirmTask) setDeleteConfirmTask(null);
      if (selectedTaskIds.length > 0) setSelectedTaskIds([]);
    }
    if (Object.keys(pendingByTaskId).length > 0) setPendingByTaskId({});
    if (role !== "admin" || tokenChanged) {
      if (rsyncVersioningTask) setRsyncVersioningTask(null);
      if (rcloneVersioningTask) setRcloneVersioningTask(null);
      if (composedSetup) setComposedSetup(null);
      if (previewConnectTask) setPreviewConnectTask(null);
    }
    if (tokenChanged && batchResult) setBatchResult(null);
    if (databaseRepairTask) setDatabaseRepairTask(null);
  }

  const writeStillCurrent = (generation: number, sessionGeneration: number) =>
    mountedRef.current
    && identityGenerationRef.current === generation
    && getAuthSessionGeneration() === sessionGeneration
    && !isAuthTransitionActive()
    && isTaskWriteRole(roleRef.current);

  const triggerStillCurrent = (generation: number, sessionGeneration: number) =>
    mountedRef.current
    && identityGenerationRef.current === generation
    && getAuthSessionGeneration() === sessionGeneration
    && !isAuthTransitionActive()
    && isTaskTriggerRole(roleRef.current);

  const setTaskPending = (taskId: number, action: TaskPendingAction) => {
    setPendingByTaskId((prev) => ({ ...prev, [taskId]: action }));
  };

  const clearTaskPending = (taskId: number) => {
    setPendingByTaskId((prev) => {
      if (!(taskId in prev)) return prev;
      const next = { ...prev };
      delete next[taskId];
      return next;
    });
  };

  const filteredTasks = useMemo(() => {
    const effectiveKeyword = deferredKeyword.trim().toLowerCase();

    const filtered = tasks.filter((task) => {
      // A policy link must reach every task of that policy, so saved filters cannot hide one.
      if (policyScope !== null) return task.policyId === policyScope;
      if (taskScope !== null) return taskScope.has(task.id);
      if (riskFilter && currentAssets && backupRisk(assetIssues.get(task.id)) !== riskFilter) return false;
      if (!matchesTaskStatusFilter(task, statusFilter)) {
        return false;
      }
      if (nodeFilter !== "all" && String(task.nodeId) !== nodeFilter) {
        return false;
      }
      if (!effectiveKeyword) {
        return true;
      }

      const text =
        `${task.id} ${task.name ?? ""} ${task.policyName} ${task.nodeName} ${task.status} ${task.errorCode ?? ""} ${task.lastError ?? ""}`
          .toLowerCase()
          .trim();
      return text.includes(effectiveKeyword);
    });

    const sorted = sortTasks(filtered, sortBy);
    return orderTasksWithDependencyChains(sorted);
  }, [deferredKeyword, nodeFilter, policyScope, sortBy, statusFilter, taskScope, tasks, riskFilter, assetIssues, currentAssets]);

  const visibleTasksBeforePagination = useMemo(
    () => getVisibleChainTasks(filteredTasks, collapsedChains),
    [collapsedChains, filteredTasks],
  );

  const { pagedItems: pagedTasks, page, pageSize, total: filteredTotal, setPage, setPageSize } = useClientPagination(visibleTasksBeforePagination);

  const filterKey = `${keyword}\0${statusFilter}\0${nodeFilter}\0${sortBy}\0${policyScope ?? ""}\0${taskIdsParam}`;
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey);
  if (prevFilterKey !== filterKey) {
    setPrevFilterKey(filterKey);
    if (page !== 1) {
      setPage(1);
    }
  }

  const visiblePagedTasks = pagedTasks;

  // A past write refusal says nothing about database export.
  const databasePolicyIds = new Set(policies.filter((policy) => policy.appProfile).map((policy) => policy.id));
  const selectedTaskSet = useMemo(() => new Set(selectedTaskIds), [selectedTaskIds]);
  const visiblePagedIdSet = useMemo(
    () => new Set(visiblePagedTasks.map((t) => t.id)),
    [visiblePagedTasks],
  );
  // A batch can include selected tasks of other pages, so those are asked about too.
  const { previews: databaseRepairs, refreshPreviews } = useDatabaseRepairPreviews(
    authToken,
    databaseRepairTargets(tasks.filter((task) =>
      (visiblePagedIdSet.has(task.id) || selectedTaskSet.has(task.id))
      && needsDatabasePreview(task, databasePolicyIds))),
  );
  const allVisibleSelected = visiblePagedTasks.length > 0
    && visiblePagedTasks.every((t) => selectedTaskSet.has(t.id));
  const hiddenSelectedCount = useMemo(
    () => selectedTaskIds.filter((id) => !visiblePagedIdSet.has(id)).length,
    [selectedTaskIds, visiblePagedIdSet],
  );

  const toggleTaskSelection = useCallback((id: number, checked: boolean) => {
    if (!isTaskWriteRole(roleRef.current)) return;
    setSelectedTaskIds((prev) =>
      checked
        ? (prev.includes(id) ? prev : [...prev, id])
        : prev.filter((x) => x !== id)
    );
  }, []);

  const toggleSelectAllVisible = useCallback((checked: boolean) => {
    if (!isTaskWriteRole(roleRef.current)) return;
    setSelectedTaskIds((prev) => {
      if (checked) {
        const ids = new Set(prev);
        for (const t of visiblePagedTasks) ids.add(t.id);
        return Array.from(ids);
      }
      const visibleIds = new Set(visiblePagedTasks.map((t) => t.id));
      return prev.filter((id) => !visibleIds.has(id));
    });
  }, [visiblePagedTasks]);

  const keepVisibleSelection = useCallback(() => {
    setSelectedTaskIds((prev) => prev.filter((id) => visiblePagedIdSet.has(id)));
  }, [visiblePagedIdSet]);

  if (!canWriteTasks) {
    if (selectedTaskIds.length > 0) {
      setSelectedTaskIds([]);
    }
  } else if (tasksInventoryComplete) {
    const taskIdSet = new Set(tasks.map((task) => task.id));
    const validSelectedTaskIds = selectedTaskIds.filter((id) => taskIdSet.has(id));
    if (validSelectedTaskIds.length !== selectedTaskIds.length) {
      setSelectedTaskIds(validSelectedTaskIds);
    }
  }

  const handleToggleChain = useCallback((parentTaskId: number) => {
    setCollapsedChains((prev) => {
      const next = new Set(prev);
      if (next.has(parentTaskId)) {
        next.delete(parentTaskId);
      } else {
        next.add(parentTaskId);
      }
      return next;
    });
  }, []);

  const taskStats = useMemo(() => computeTaskStats(tasks), [tasks]);
  const followers = useMemo(() => followersByTask(tasks), [tasks]);

  // Choosing any filter leaves the scope of a policy or task link, so the visible controls always describe the list.
  const clearLinkScope = () => {
    setRiskFilter(null);
    if (!searchParams.has("policyId") && !searchParams.has("taskIds")) return;
    if (linked) resetPageFilters();
    const next = new URLSearchParams(searchParams);
    next.delete("policyId");
    next.delete("taskIds");
    setSearchParams(next, { replace: true });
  };
  const setKeyword = (value: string) => {
    clearLinkScope();
    setKeywordRaw(value);
    setPage(1);
  };
  const setStatusFilter = (value: string) => {
    clearLinkScope();
    setStatusFilterRaw(value);
    setPage(1);
  };
  const setNodeFilter = (value: string) => {
    clearLinkScope();
    setNodeFilterRaw(value);
    setPage(1);
  };
  const setSortBy = (nextSort: TaskSortBy) => {
    setSortByRaw(nextSort);
    setPage(1);
  };
  const resetFilters = () => {
    clearLinkScope();
    if (!linked) resetPageFilters();
    setSortByRaw("attention_recent");
    setPage(1);
  };
  const hasActiveFilters =
    keyword.trim() !== ""
    || statusFilter !== "all"
    || nodeFilter !== "all"
    || sortBy !== "attention_recent"
    || policyScope !== null
    || taskScope !== null || riskFilter !== null;

  const toggleStatFilter = (target: TaskStatusFilter) => {
    setStatusFilter(statusFilter === target ? "all" : target);
  };

  const handleCreateTask = async (input: NewTaskInput) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    if (!writeStillCurrent(generation, sessionGeneration)) return;
    // Dialog validates name/node before calling this handler; early-return silently if bypassed
    if (!input.name.trim() || !input.nodeId) return;

    try {
      const taskId = await createTask(input);
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      if (!Number.isSafeInteger(taskId) || taskId <= 0) throw new Error(t("tasks.storageReview.createUnknown"));
      setIntentOpenedCreate(false);
      setCreatePrefill(null);
      setCreateDialogOpen(false);
      // Locate the newly created task by exact ID so saved filters or pages cannot hide it.
      setRiskFilter(null);
      const nextSearch = new URLSearchParams(searchParams);
      nextSearch.delete("policyId");
      nextSearch.set("taskIds", String(taskId));
      setSearchParams(nextSearch, { replace: true, state: withoutOpenCreateTaskIntent(location.state) });
      setPage(1);
      const policyDisabled = !policiesError
        && input.policyId != null
        && policies.some((policy) => policy.id === input.policyId && policy.enabled === false);
      toast.success(
        t(createReceiptKey(input, policyDisabled), { id: taskId, upstreamId: input.dependsOnTaskId }),
        { id: `task-lifecycle:${taskId}` },
      );
      // Composed tasks are saved paused; continue straight into source setup.
      if (input.executorType === "composed" && taskId > 0 && roleRef.current === "admin") {
        composedSetupOpenerRef.current = createTaskOpenerRef.current;
        setComposedSetup({ taskId, justCreated: true });
      }
    } catch (error) {
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.error(getErrorMessage(error));
      throw error;
    }
  };

  const handleEdit = (task: TaskRecord, opener?: EventTarget | null) => {
    if (!isTaskWriteRole(roleRef.current)) return;
    editTaskOpenerRef.current = resolveMenuOpener(opener);
    editorHandoffRef.current = false;
    setEditingTask(task);
    setEditDialogOpen(true);
  };

  const handleViewHistory = (task: TaskRecord, opener?: EventTarget | null) => {
    historyTaskOpenerRef.current = dialogOpenerFromTarget(opener);
    setSelectedRun(null);
    setHistoryTask(task);
  };

  const handleConnectTaskPreview = (task: TaskRecord, opener: EventTarget | null, mode: TaskFilesOpenMode) => {
    if (roleRef.current !== "admin") return;
    const eligibility = taskPreviewConnectEligibility(task, canConnectTaskPreview);
    if (!eligibility.visible || eligibility.disabled) return;
    const issues = assetIssues.get(task.id);
    if (mode === "link" && taskBackupLinkState(task, issues, canConnectTaskPreview) !== "available") return;
    versioningPreviewOpenerRef.current = resolveMenuOpener(opener);
    // A target that no longer matches its repository is looked at before anything is linked.
    setPreviewConnectMode(mode === "view" && issues?.includes("repository_mismatch") ? "reconnect" : mode);
    setPreviewConnectTask(task);
  };

  const handleManageRsyncVersioning = (task: TaskRecord, opener?: EventTarget | null) => {
    if (!canManageTaskRsyncVersioning(task, roleRef.current === "admin")) {
      return;
    }
    versioningPreviewOpenerRef.current = resolveMenuOpener(opener);
    setRsyncVersioningTask(task);
  };

  const handleManageRcloneVersioning = (task: TaskRecord, opener?: EventTarget | null) => {
    if (!canManageTaskRcloneVersioning(task, roleRef.current === "admin")) {
      return;
    }
    rcloneVersioningOpenerRef.current = resolveMenuOpener(opener);
    setRcloneVersioningTask(task);
  };

  const handleManageVersionsFromEditor = (task: TaskRecord) => {
    const isAdmin = roleRef.current === "admin";
    const manage = canManageTaskRsyncVersioning(task, isAdmin)
      ? handleManageRsyncVersioning
      : canManageTaskRcloneVersioning(task, isAdmin) ? handleManageRcloneVersioning : null;
    if (!manage) return;
    editorHandoffRef.current = true;
    setEditDialogOpen(false);
    setEditingTask(null);
    manage(task, editTaskOpenerRef.current);
  };

  const handleCreatePolicy = () => {
    if (roleRef.current !== "admin") return;
    setIntentOpenedCreate(false);
    setCreatePrefill(null);
    setCreateDialogOpen(false);
    navigate("/app/policies", { state: { openCreatePolicy: true, createPolicyScope: "database_only" } });
  };

  const handleSetupComposedSources = (task: TaskRecord, opener?: EventTarget | null) => {
    if (!canSetupComposedSources(task, roleRef.current === "admin")) return;
    composedSetupOpenerRef.current = resolveMenuOpener(opener);
    setComposedSetup({ taskId: task.id, justCreated: false });
  };

  const handleOpenDatabaseRepair = (task: TaskRecord, opener?: EventTarget | null) => {
    databaseRepairOpenerRef.current = resolveMenuOpener(opener);
    setDatabaseRepairTask(task);
  };

  const handleReloadTask = async (taskId: number): Promise<TaskRecord | null> => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    if (!writeStillCurrent(generation, sessionGeneration)) return null;
    if (!tokenRef.current) {
      return tasks.find((task) => task.id === taskId) ?? null;
    }
    if (!reloadTaskById) {
      return null;
    }
    try {
      const reloaded = await reloadTaskById(taskId);
      if (!writeStillCurrent(generation, sessionGeneration)) return null;
      if (reloaded?.archived === true) {
        setSelectedTaskIds((prev) => prev.filter((id) => id !== taskId));
      }
      return reloaded;
    } catch {
      return null;
    }
  };

  const handleUpdateTask = async (input: UpdateTaskInput) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    if (!writeStillCurrent(generation, sessionGeneration) || !editingTask) return;
    const taskId = editingTask.id;
    try {
      await updateTask(taskId, input);
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      setEditDialogOpen(false);
      setEditingTask(null);
      toast.success(t("tasks.updateSuccess", { id: taskId }));
    } catch (error) {
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      if ((error instanceof ApiError && error.status === 409) || isSavedScheduleSyncUnavailableError(error)) {
        throw error;
      }
      toast.error(getErrorMessage(error));
    }
  };

  const protectedTaskBlocked = () => {
    if (!tokenRef.current) return false;
    return sensitiveStepUpBlock({
      token: tokenRef.current,
      totpEnabled,
    }) !== "ready";
  };

  const afterRepair = async (taskId: number, operation: "resume" | "trigger") => {
    const generation = identityGenerationRef.current;
    const session = getAuthSessionGeneration();
    const current = () => writeStillCurrent(generation, session) && triggerStillCurrent(generation, session);
    if (!current() || inFlightTaskIdsRef.current.has(taskId)) throw new Error(t("tasks.actionChanged"));
    inFlightTaskIdsRef.current.add(taskId);
    setTaskPending(taskId, operation);
    try {
      const id = operation === "resume" ? await resumeTask(taskId) : await triggerTask(taskId, current);
      if (!current()) throw new Error(t("tasks.actionChanged"));
      return typeof id === "number" ? id : undefined;
    } finally {
      if (identityGenerationRef.current === generation) inFlightTaskIdsRef.current.delete(taskId);
      if (current()) clearTaskPending(taskId);
    }
  };

  const showTriggerError = (taskId: number, error: unknown) => {
    const task = tasks.find((row) => row.id === taskId);
    toast.error(getErrorMessage(error), task ? {
      action: { label: t("tasks.runRecords"), onClick: () => handleViewHistory(task) },
    } : undefined);
  };

  const showSubmission = (id: number, runId: number | void, retry = false) => {
    if (authToken) setReceipts((previous) => [...previous, { taskId: id, runId: runId || undefined }]);
    if (!authToken) toast.success(t(retry ? "tasks.retrySuccess" : "tasks.triggerSuccess", { id }));
    else if (typeof runId === "number") toast.success(t("tasks.admittedRun", { id, runId }), {
      action: { label: t("tasks.viewAdmittedRun"), onClick: () => navigate(`/app/logs?task=${id}&run=${runId}`) },
    });
    else toast.warning(t("tasks.unconfirmedRun"));
  };

  const backupLinkedTask = async (task: TaskRecord) => {
    const generation = identityGenerationRef.current;
    const session = getAuthSessionGeneration();
    const current = () => triggerStillCurrent(generation, session) && roleRef.current === "admin";
    const { id, revision } = task;
    if (!current() || !authToken || !revision || task.policyId != null || !task.enabled || taskRunBlock(task)
      || !taskPreviewConnectEligibility(task, true).visible || !task.rsyncPublication?.previewRecoveryPointId
      || inFlightTaskIdsRef.current.has(id)) throw new Error(t("tasks.actionChanged"));
    inFlightTaskIdsRef.current.add(id);
    setTaskPending(id, "trigger");
    try {
      // The server checks this exact revision and link under the admission lock. Never escalate or replay.
      const { runId } = await apiClient.triggerLinkedBackup(authToken, id, revision);
      if (current()) showSubmission(id, runId);
      return runId;
    } catch (error) {
      if (current() && !definiteRefusal(error)) {
        showSubmission(id, undefined);
        return undefined;
      }
      throw error;
    } finally {
      if (identityGenerationRef.current === generation) inFlightTaskIdsRef.current.delete(id);
      if (current()) {
        clearTaskPending(id);
        void refreshTasks({ force: true });
        assetsStatus.refresh();
      }
    }
  };

  const confirmRisk = async (id: number) => {
    const task = tasks.find((item) => item.id === id);
    if (!task || !await confirm({
      title: t("tasks.storageReview.title"),
      description: describeRunScope(t, task, followers.get(id))
        + t("tasks.storageReview.batchRisk", { names: `${task.name || task.policyName} (#${id})` }),
      confirmText: t("tasks.triggerBackup"),
    })) return false;
    const current = batchScope.current.tasks.find((item) => item.id === id);
    return current && current.nodeId === task.nodeId && current.revision === task.revision
      && current.policyId === task.policyId && current.policyRevision === task.policyRevision
      && !taskRunBlock(current, batchScope.current.databaseRepairs.get(id))
      && backupRisk(batchScope.current.assetIssues.get(id)) === "possible";
  };

  const expectedTaskRevisions = (taskId: number) => {
    const task = tasks.find((item) => item.id === taskId);
    if (!task || (task.revision === undefined && task.policyRevision === undefined)) return undefined;
    return { revision: task.revision, policyRevision: task.policyRevision };
  };

  const handleTrigger = async (taskId: number) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    const isCurrent = () => triggerStillCurrent(generation, sessionGeneration);
    const expected = expectedTaskRevisions(taskId);
    if (backupRisk(assetIssues.get(taskId)) === "possible" && !await confirmRisk(taskId)) return;
    if (!isCurrent() || inFlightTaskIdsRef.current.has(taskId)) return;
    inFlightTaskIdsRef.current.add(taskId);
    setTaskPending(taskId, "trigger");
    try {
      const runId = await triggerTask(taskId, isCurrent, expected);
      if (!isCurrent()) return;
      showSubmission(taskId, runId);
    } catch (error) {
      if (!isCurrent()) return;
      if (error instanceof StepUpPrerequisiteError) {
        toast.error(t("tasks.triggerProtectedTotpRequired", { id: taskId }), {
          action: {
            label: t("settings.tabs.account"),
            onClick: () => navigate("/app/settings?tab=account", { state: { securityReturnTo: `/app/tasks?taskIds=${taskId}` } }),
          },
        });
        return;
      }
      showTriggerError(taskId, error);
    } finally {
      if (identityGenerationRef.current === generation) {
        inFlightTaskIdsRef.current.delete(taskId);
      }
      if (isCurrent()) {
        clearTaskPending(taskId);
      }
    }
  };

  const handleCancel = async (taskId: number) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    if (
      !writeStillCurrent(generation, sessionGeneration)
      || inFlightTaskIdsRef.current.has(taskId)
      || cancelConfirmingTaskIdsRef.current.has(taskId)
    ) return;
    const task = batchScope.current.tasks.find((item) => item.id === taskId);
    if (!task || !isTaskActivelyRunning(task)) {
      toast.error(t("tasks.actionChanged"));
      return;
    }
    const taskName = task.name || task.policyName || t("tasks.taskFallbackName", { id: taskId });
    const initialQueued = taskActivity(task) === "queued";
    const initialHasActiveRun = task.hasActiveRun === true;
    const initialHasQueuedExecution = task.hasQueuedExecution === true;
    const initialStartedAtIso = task.activeStartedAtIso;
    const baseDescription = initialQueued
      ? t("tasks.cancelQueuedConfirm.description", { name: taskName, id: taskId })
      : t("tasks.stopConfirm.description", { name: taskName, id: taskId });
    const description = task.cronSpec
      ? `${baseDescription}${t("tasks.stopConfirm.scheduleUnchanged")}`
      : baseDescription;
    cancelConfirmingTaskIdsRef.current.add(taskId);
    let ok = false;
    try {
      ok = await confirm({
        title: initialQueued ? t("tasks.cancelQueuedConfirm.title") : t("tasks.stopConfirm.title"),
        description,
        cancelText: initialQueued ? t("tasks.cancelQueuedConfirm.keepQueued") : t("tasks.stopConfirm.keepRunning"),
        confirmText: initialQueued ? t("tasks.cancelQueuedConfirm.confirm") : t("tasks.stopConfirm.confirm"),
        tone: "destructive",
      });
    } finally {
      if (identityGenerationRef.current === generation) {
        cancelConfirmingTaskIdsRef.current.delete(taskId);
      }
    }
    if (!ok || !writeStillCurrent(generation, sessionGeneration)) return;
    const latestTask = batchScope.current.tasks.find((item) => item.id === taskId);
    const sameExecution = initialQueued
      ? latestTask !== undefined
        && taskActivity(latestTask) === "queued"
        && (latestTask.hasActiveRun === true) === initialHasActiveRun
        && (latestTask.hasQueuedExecution === true) === initialHasQueuedExecution
        && latestTask.activeStartedAtIso === initialStartedAtIso
      : !initialStartedAtIso
        || !latestTask?.activeStartedAtIso
        || latestTask.activeStartedAtIso === initialStartedAtIso;
    if (
      inFlightTaskIdsRef.current.has(taskId)
      || !latestTask
      || !isTaskActivelyRunning(latestTask)
      || !sameExecution
    ) {
      toast.error(t("tasks.actionChanged"));
      return;
    }
    inFlightTaskIdsRef.current.add(taskId);
    setTaskPending(taskId, "cancel");
    try {
      await cancelTask(taskId);
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.success(t("tasks.cancelSuccess", { id: taskId }));
      void refreshTasks();
    } catch (error) {
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.error(getErrorMessage(error));
    } finally {
      if (identityGenerationRef.current === generation) {
        inFlightTaskIdsRef.current.delete(taskId);
      }
      if (writeStillCurrent(generation, sessionGeneration)) {
        clearTaskPending(taskId);
      }
    }
  };

  const handleRetry = async (taskId: number) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    const isCurrent = () => triggerStillCurrent(generation, sessionGeneration);
    const expected = expectedTaskRevisions(taskId);
    if (backupRisk(assetIssues.get(taskId)) === "possible" && !await confirmRisk(taskId)) return;
    if (!isCurrent() || protectedTaskBlocked() || inFlightTaskIdsRef.current.has(taskId)) return;
    inFlightTaskIdsRef.current.add(taskId);
    setTaskPending(taskId, "retry");
    try {
      const runId = await retryTask(taskId, isCurrent, expected);
      if (!isCurrent()) return;
      showSubmission(taskId, runId, true);
    } catch (error) {
      if (!isCurrent()) return;
      showTriggerError(taskId, error);
    } finally {
      if (identityGenerationRef.current === generation) {
        inFlightTaskIdsRef.current.delete(taskId);
      }
      if (isCurrent()) {
        clearTaskPending(taskId);
      }
    }
  };

  const handlePause = async (taskId: number, cancelRunning?: boolean) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    if (!writeStillCurrent(generation, sessionGeneration) || inFlightTaskIdsRef.current.has(taskId)) return;
    inFlightTaskIdsRef.current.add(taskId);
    setTaskPending(taskId, "pause");
    try {
      await pauseTask(taskId, cancelRunning);
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.success(t("tasks.pauseSuccess", { id: taskId }), { id: `task-lifecycle:${taskId}` });
    } catch (error) {
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.error(getErrorMessage(error));
    } finally {
      if (identityGenerationRef.current === generation) {
        inFlightTaskIdsRef.current.delete(taskId);
      }
      if (writeStillCurrent(generation, sessionGeneration)) {
        clearTaskPending(taskId);
      }
    }
  };

  const handleResume = async (taskId: number) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    if (!writeStillCurrent(generation, sessionGeneration) || inFlightTaskIdsRef.current.has(taskId)) return;
    inFlightTaskIdsRef.current.add(taskId);
    setTaskPending(taskId, "resume");
    try {
      await resumeTask(taskId);
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.success(t("tasks.resumeSuccess", { id: taskId }), { id: `task-lifecycle:${taskId}` });
    } catch (error) {
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.error(getErrorMessage(error));
    } finally {
      if (identityGenerationRef.current === generation) {
        inFlightTaskIdsRef.current.delete(taskId);
      }
      if (writeStillCurrent(generation, sessionGeneration)) {
        clearTaskPending(taskId);
      }
    }
  };

  const handleSkipNext = async (taskId: number) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    if (!writeStillCurrent(generation, sessionGeneration) || inFlightTaskIdsRef.current.has(taskId)) return;
    inFlightTaskIdsRef.current.add(taskId);
    setTaskPending(taskId, "skip-next");
    try {
      await skipNextTask(taskId);
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.success(t("tasks.skipNextSuccess", { id: taskId }));
    } catch (error) {
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.error(getErrorMessage(error));
    } finally {
      if (identityGenerationRef.current === generation) {
        inFlightTaskIdsRef.current.delete(taskId);
      }
      if (writeStillCurrent(generation, sessionGeneration)) {
        clearTaskPending(taskId);
      }
    }
  };

  const handlePauseWithConfirm = async (taskId: number, opener?: EventTarget | null) => {
    if (!isTaskWriteRole(roleRef.current) || isAuthTransitionActive() || inFlightTaskIdsRef.current.has(taskId)) return;
    const task = tasks.find((t) => t.id === taskId);
    if (!task) return;
    if (task.cronSpec) {
      pauseOpenerRef.current = resolveMenuOpener(opener);
      setPauseConfirmTask(task);
      return;
    }
    await handlePause(taskId);
  };

  const handleRequestDelete = (task: TaskRecord, opener?: EventTarget | null) => {
    if (!isTaskWriteRole(roleRef.current) || isAuthTransitionActive()) return;
    deleteOpenerRef.current = resolveMenuOpener(opener);
    setDeleteConfirmTask(task);
  };

  const handleConfirmDelete = async (taskId: number) => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    if (!writeStillCurrent(generation, sessionGeneration) || inFlightTaskIdsRef.current.has(taskId)) return;
    inFlightTaskIdsRef.current.add(taskId);
    setDeleteConfirmTask(null);
    setTaskPending(taskId, "delete");
    try {
      const deleted = await deleteTask(taskId);
      if (deleted !== true || !writeStillCurrent(generation, sessionGeneration)) return;
      setSelectedTaskIds((prev) => prev.filter((id) => id !== taskId));
      toast.dismiss(`task-lifecycle:${taskId}`);
      toast.success(t("tasks.deleteSuccess", { id: taskId }));
    } catch (error) {
      if (!writeStillCurrent(generation, sessionGeneration)) return;
      toast.error(getErrorMessage(error));
    } finally {
      if (identityGenerationRef.current === generation) {
        inFlightTaskIdsRef.current.delete(taskId);
      }
      if (writeStillCurrent(generation, sessionGeneration)) {
        clearTaskPending(taskId);
      }
    }
  };
  const currentNodeIds = new Set(nodes.map((node) => node.id));
  const resolvedSelectedTaskIds = new Set<number>();
  const selectedNodeIds = new Set<number>();
  for (const task of tasks) {
    if (selectedTaskSet.has(task.id) && currentNodeIds.has(task.nodeId)) {
      resolvedSelectedTaskIds.add(task.id);
      selectedNodeIds.add(task.nodeId);
    }
  }
  const hasUnresolvedSelectedTasks = selectedTaskIds.some((id) => !resolvedSelectedTaskIds.has(id));
  const handleBatchCommand = () => {
    if (!isTaskWriteRole(roleRef.current) || hasUnresolvedSelectedTasks) return;
    setBatchDefaultNodeIds(selectedTaskIds.length ? [...selectedNodeIds] : undefined);
    setBatchDialogOpen(true);
  };

  const handleBatchRecover = () => {
    if (roleRef.current !== "admin" || isAuthTransitionActive() || selectedTaskIds.length === 0 || selectedTaskIds.length > RECOVERY_BATCH_MAX_ITEMS) {
      return;
    }
    navigate("/app/backups/recovery", {
      state: { [RECOVERY_BATCH_STATE_KEY]: [...selectedTaskIds] },
    });
  };


  // The confirmation and step-up dialogs outlive the render that opened them.
  const batchScope = useRef({ tasks, selectedTaskSet, databaseRepairs, policies, currentNodeIds, assetIssues });
  useLayoutEffect(() => {
    batchScope.current = { tasks, selectedTaskSet, databaseRepairs, policies, currentNodeIds, assetIssues };
  });

  function batchExclusion(id: number) {
    const scope = batchScope.current;
    const task = scope.tasks.find((candidate) => candidate.id === id);
    if (!scope.selectedTaskSet.has(id) || !task || task.archived || !scope.currentNodeIds.has(task.nodeId)) return "unavailable";
    const block = taskRunBlock(task, scope.databaseRepairs.get(id));
    if (block === "paused" || block === "repair") return block;
    if (backupRisk(scope.assetIssues.get(id)) === "mismatch") return "mismatch";
    if (block === "policy_disabled" || (task.source === "policy" && scope.policies.some((policy) => policy.id === task.policyId && policy.enabled === false))) return "disabledPolicy";
    return block ? "unavailable" : undefined;
  }

  const handleBatchTrigger = async () => {
    const generation = identityGenerationRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    const batchStillCurrent = () =>
      writeStillCurrent(generation, sessionGeneration) && triggerStillCurrent(generation, sessionGeneration);
    if (!batchStillCurrent()) return;
    if (selectedTaskIds.length === 0) {
      toast.error(t("tasks.selectAtLeastOne"));
      return;
    }
    const exclusions = new Map<number, string>();
    for (const id of selectedTaskIds) {
      const reason = inFlightTaskIdsRef.current.has(id) ? "busy" : batchExclusion(id);
      if (reason) exclusions.set(id, reason);
    }
    const candidateIds = selectedTaskIds.filter((id) => !exclusions.has(id));
    const skipped = [...exclusions].map(([taskId, reason]) => ({
      taskId,
      skipped: t(reason === "repair" ? "databaseRepair.batchSkipped" : `tasks.batchSkip.${reason}`, { names: `#${taskId}` }),
    }));
    if (candidateIds.length === 0) {
      setReceipts((previous) => [...previous, ...skipped]);
      const reasons = new Set(exclusions.values());
      toast.error(t(reasons.size === 1 && reasons.has("repair") ? "databaseRepair.batchAllBlocked"
        : reasons.size === 1 && reasons.has("busy") ? "tasks.batchTriggerAllInFlight" : "tasks.noEligibleTasks"));
      return;
    }
    if (protectedTaskBlocked()) return;
    const capturedToken = tokenRef.current;
    if (!capturedToken) return;

    const taskById = new Map(tasks.map((task) => [task.id, task]));
    const confirmedById = new Map(candidateIds.map((id) => {
      const task = taskById.get(id);
      return [id, task && {
        nodeId: task.nodeId, policyId: task.policyId, revision: task.revision,
        policyRevision: task.policyRevision, databaseRepairState: task.databaseRepair?.state,
      }] as const;
    }));
    const summarizeNames = (ids: readonly number[]) => ids.slice(0, 5).map((id) => {
      const task = taskById.get(id);
      return task ? `${task.name || task.policyName} (#${id})` : `#${id}`;
    }).join(t("tasks.nameSeparator")) + (ids.length > 5 ? t("tasks.batchTriggerMoreNames", { count: ids.length - 5 }) : "");
    const namesSummary = summarizeNames(candidateIds);
    const scopeNote = t("tasks.batchTriggerScope", {
      total: candidateIds.length,
      nodes: new Set(candidateIds.map((id) => taskById.get(id)?.nodeId)).size,
    });
    const atRisk = candidateIds.filter((id) => backupRisk(assetIssues.get(id)) === "possible");
    const riskNote = atRisk.length ? t("tasks.storageReview.batchRisk", { names: summarizeNames(atRisk) }) : "";
    const blockedNote = [...new Set(exclusions.values())].map((reason) => {
      const ids = selectedTaskIds.filter((id) => exclusions.get(id) === reason);
      const names = summarizeNames(ids);
      return reason === "repair" ? t("databaseRepair.batchSkipped", { names }) : t(`tasks.batchSkip.${reason}`, { names });
    }).join("\n");
    const unchanged = () => candidateIds.every((id) => {
      const previous = confirmedById.get(id);
      const current = batchScope.current.tasks.find((task) => task.id === id);
      return current && previous && previous.revision && (!previous.policyId || previous.policyRevision)
        && previous.nodeId === current.nodeId && previous.revision === current.revision
        && previous.policyId === current.policyId && previous.policyRevision === current.policyRevision && !batchExclusion(id)
        && backupRisk(assetIssues.get(id)) === backupRisk(batchScope.current.assetIssues.get(id));
    });
    // A grant can take long enough for a different operator to edit the tasks.
    // Do not silently shrink or expand a selection after confirmation.
    const validateConfirmedTasks = async () => {
      if (!unchanged()) throw new Error(t("tasks.actionChanged"));
      const inventory = await apiClient.getTasks(capturedToken);
      if (!batchStillCurrent()) return false;
      const byId = new Map(inventory.map((task) => [task.id, task]));
      if (!unchanged() || candidateIds.some((id) => {
        const previous = confirmedById.get(id);
        const current = byId.get(id);
        return !previous || !current || previous.revision !== current.revision || previous.nodeId !== current.nodeId
          || previous.policyId !== current.policyId || previous.policyRevision !== current.policyRevision
          || previous.databaseRepairState !== current.databaseRepair?.state
          || taskRunBlock(current) !== null;
      })) {
        void refreshTasks();
        throw new Error(t("tasks.actionChanged"));
      }
      return true;
    };
    const hiddenNote = hiddenSelectedCount > 0
      ? t("tasks.batchTriggerHiddenWarning", { count: hiddenSelectedCount })
      : "";

    const ok = await confirm({
      title: t("tasks.batchTriggerTitle"),
      description: `${t("tasks.batchTriggerConfirmWithNames", { names: namesSummary })}${scopeNote}${blockedNote}${riskNote}${hiddenNote}`,
      confirmText: t("tasks.triggerCount", { count: candidateIds.length }),
    });
    if (!ok || !batchStillCurrent()) return;

    if (!unchanged() || candidateIds.some((id) => inFlightTaskIdsRef.current.has(id))) {
      toast.error(t("tasks.actionChanged"));
      return;
    }
    const taskIds = candidateIds;

    for (const id of taskIds) {
      inFlightTaskIdsRef.current.add(id);
    }
    setPendingByTaskId((prev) => {
      const next = { ...prev };
      for (const id of taskIds) {
        next[id] = "trigger";
      }
      return next;
    });

    try {
      const result = await withStepUp(async (proof) => {
        if (!batchStillCurrent()) return null;
        try {
          if (!await validateConfirmedTasks()) return null;
          await apiClient.requestTaskBatchTriggerCredentialGrant(capturedToken, {
            taskIds,
            reason: t("tasks.batchTriggerGrantReason", { count: taskIds.length }),
            requestedTtlSeconds: 600,
          }, proof);
          if (!batchStillCurrent()) return null;
          if (!await validateConfirmedTasks()) return null;
          try {
            return await taskBatchTriggerApi.batchTriggerTasks(capturedToken, taskIds, proof, taskIds.map((taskId) => {
              const confirmed = confirmedById.get(taskId)!;
              return { taskId, expectedRevision: confirmed.revision!, ...(confirmed.policyRevision ? { expectedPolicyRevision: confirmed.policyRevision } : {}) };
            }));
          } catch (error) {
            // Keep ambiguous envelopes out of the step-up retry path, even if they name STEP_UP_REQUIRED.
            if (definiteRefusal(error)) throw error;
            if (batchStillCurrent()) {
              setReceipts((previous) => [...previous, ...taskIds.map((taskId) => ({ taskId })), ...skipped]);
              void refreshTasks({ force: true });
              toast.warning(t("tasks.storageReview.batchUnknown"));
            }
            return null;
          }
        } catch (error) {
          if (!batchStillCurrent()) return null;
          throw error;
        }
      });
      if (!batchStillCurrent() || result == null) return;

      const byId = new Map(result.results.map((row) => [row.taskId, row]));
      setReceipts((previous) => [...previous, ...taskIds.map((taskId) => byId.get(taskId) ?? { taskId }), ...skipped]);
      const succeededTaskIds = Array.isArray(result.succeededTaskIds)
        ? result.succeededTaskIds
        : [];
      const succeededIds = new Set(succeededTaskIds);
      const total = Math.max(taskIds.length, result.total ?? taskIds.length);
      const triggeredCount = succeededIds.size;
      const failedCount = result.failed ?? 0;
      const unconfirmedCount = result.unconfirmed ?? Math.max(0, taskIds.length - triggeredCount - failedCount);
      setSelectedTaskIds((prev) => prev.filter((id) => !succeededIds.has(id)));
      if (failedCount === 0 && unconfirmedCount === 0 && triggeredCount === taskIds.length) {
        toast.success(t("tasks.batchTriggerSuccess", { success: triggeredCount, total }));
      } else {
        const notify = triggeredCount === 0 && unconfirmedCount === 0 ? toast.error : (toast.warning ?? toast.error);
        notify(t("tasks.batchTriggerReceipt", { success: triggeredCount, total, failed: failedCount, unconfirmed: unconfirmedCount }));
      }
      void refreshTasks();
    } catch (err) {
      if (!batchStillCurrent()) return;
      toast.error(t("tasks.batchTriggerFailed", { error: getErrorMessage(err) }));
    } finally {
      if (identityGenerationRef.current === generation) {
        for (const id of taskIds) {
          inFlightTaskIdsRef.current.delete(id);
        }
      }
      if (batchStillCurrent()) {
        setPendingByTaskId((prev) => {
          let changed = false;
          const next = { ...prev };
          for (const id of taskIds) {
            if (id in next) {
              delete next[id];
              changed = true;
            }
          }
          return changed ? next : prev;
        });
      }
    }
  };

  const deletingTaskId = Object.entries(pendingByTaskId).find(([, action]) => action === "delete")?.[0];

  function accessLinks(task: TaskRecord) {
    if (!authToken || authTransitioning || tasksError || !hasCurrentTaskError(task) || task.archived) return null;
    const errorAction = taskErrorAction(task.lastError);
    const showHistory = errorAction === "history";
    const nodeVisible = errorAction === "node" && !nodesError && currentNodeIds.has(task.nodeId);
    const policy = !policiesError && task.policyId ? policies.find((item) => item.id === task.policyId) : undefined;
    const credentials = new Set<number>();
    if (role === "admin") {
      if (policy?.appCredentialId) credentials.add(policy.appCredentialId);
      for (const source of task.backupSources?.sources ?? []) {
        if (source.kind === "postgres") credentials.add(source.credentialId);
      }
    }
    if (!showHistory && !nodeVisible && !policy && !credentials.size) return null;
    return (
      <div className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-primary">
        {showHistory && (
          <button
            type="button"
            className="underline rounded-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
            onClick={(event) => handleViewHistory(task, event.currentTarget)}
          >
            {t("tasks.viewFailureHistory")}
          </button>
        )}
        {nodeVisible && <Link className="underline" to={nodeAccessLink(task.nodeId, task.id)}>{t("accessRecovery.troubleshoot")}</Link>}
        {policy && task.policyEnabled !== false && <Link className="underline" to={`/app/policies?policyId=${policy.id}&returnTask=${task.id}`}>{t("tasks.viewPolicy")}</Link>}
        {Array.from(credentials, (id) => (
          <Link key={id} className="underline" to={`/app/credentials?credentialId=${id}&returnTask=${task.id}`}>{t("accessRecovery.credential", { id })}</Link>
        ))}
      </div>
    );
  }

  const viewProps = {
    loading,
    requestFailed,
    inventoryEmpty,
    tasks: pagedTasks,
    accessLinks,
    visibleTasks: visiblePagedTasks,
    chainTasks: filteredTasks,
    pendingByTaskId,
    followers,
    resetFilters,
    setCreateDialogOpen: openTaskCreateFromInventory,
    handleRetry,
    handleCancel,
    handleDelete: handleRequestDelete,
    handleTrigger,
    handlePause: handlePauseWithConfirm,
    handleResume,
    onEdit: handleEdit,
    onViewHistory: handleViewHistory,
    canConnectTaskPreview,
    canBrowseBackupData,
    canRecover,
    onConnectTaskPreview: handleConnectTaskPreview,
    canManageRsyncVersioning,
    onManageRsyncVersioning: handleManageRsyncVersioning,
    canManageRcloneVersioning,
    onManageRcloneVersioning: handleManageRcloneVersioning,
    canManageComposedSetup,
    onSetupComposedSources: handleSetupComposedSources,
    databaseRepairs,
    assetIssues,
    canManageDatabaseRepair: role === "admin",
    onOpenDatabaseRepair: handleOpenDatabaseRepair,
    canWriteTasks,
    canTriggerTasks,
    selectedTaskSet,
    allVisibleSelected,
    toggleTaskSelection,
    toggleSelectAllVisible,
    collapsedChains,
    onToggleChain: handleToggleChain,
  };

  return (
    <div className="tasks-page animate-fade-in space-y-5">
      <TasksHero
        selectedCount={selectedTaskIds.length}
        canWriteTasks={canWriteTasks}
        createButtonRef={heroCreateButtonRef}
        onCreate={(event) => openTaskCreateFromInventory(true, event.currentTarget)}
      />

      {canTriggerTasks && totpEnabled === false ? (
        <StepUpPrerequisiteNotice message={t("tasks.triggerPrerequisiteNotice")} />
      ) : null}

      {authToken && !authTransitioning && receipts.length > 0 ? (
        <TaskReceipts token={authToken} rows={receipts} tasks={tasks} onDismiss={() => {
          setReceipts([]);
          inventoryRef.current?.focus();
        }}
          onHistory={(task, run, opener) => {
            handleViewHistory(task, opener);
            if (run) setSelectedRun(run);
          }} onRefresh={() => { void refreshTasks({ force: true }); assetsStatus.refresh(); }} />
      ) : null}

      <StatCardsSection
        compact
        className="tasks-stat-grid animate-slide-up [animation-delay:150ms] xl:grid-cols-5"
        cardClassName="tasks-stat-card min-w-0 border-border p-2.5 sm:p-3"
        items={[
          {
            id: "pending",
            title: t("tasks.statPending"),
            value: statsUnavailable ? "—" : taskStats.pending,
            tone: "info",
            pressed: statusFilter === "pending",
            icon: statusFilter === "pending" ? (
              <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 bg-accent px-1.5 py-0 text-foreground">
                {t("tasks.statFilterActive")}
              </Badge>
            ) : undefined,
            onClick: statsUnavailable ? undefined : () => toggleStatFilter("pending"),
          },
          {
            id: "running",
            title: t("tasks.statRunning"),
            value: statsUnavailable ? "—" : taskStats.running,
            tone: "primary",
            pressed: statusFilter === "active",
            icon: statusFilter === "active" ? (
              <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 bg-accent px-1.5 py-0 text-foreground">
                {t("tasks.statFilterActive")}
              </Badge>
            ) : undefined,
            onClick: statsUnavailable ? undefined : () => toggleStatFilter("active"),
          },
          {
            id: "success",
            title: t("tasks.statSuccess"),
            value: statsUnavailable ? "—" : taskStats.success,
            tone: "success",
            pressed: statusFilter === "success",
            icon: statusFilter === "success" ? (
              <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 bg-accent px-1.5 py-0 text-foreground">
                {t("tasks.statFilterActive")}
              </Badge>
            ) : undefined,
            onClick: statsUnavailable ? undefined : () => toggleStatFilter("success"),
          },
          {
            id: "attention",
            title: t("tasks.statAttention"),
            value: statsUnavailable ? "—" : taskStats.attention,
            tone: "destructive",
            pressed: statusFilter === "attention",
            icon: statusFilter === "attention" ? (
              <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 bg-accent px-1.5 py-0 text-foreground">
                {t("tasks.statFilterActive")}
              </Badge>
            ) : undefined,
            onClick: statsUnavailable ? undefined : () => toggleStatFilter("attention"),
          },
          {
            id: "paused",
            title: t("tasks.statPaused"),
            value: statsUnavailable ? "—" : taskStats.paused,
            tone: "warning",
            pressed: statusFilter === "paused",
            icon: statusFilter === "paused" ? (
              <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 bg-accent px-1.5 py-0 text-foreground">
                {t("tasks.statFilterActive")}
              </Badge>
            ) : undefined,
            onClick: statsUnavailable ? undefined : () => toggleStatFilter("paused"),
          },
        ]}
      />

      <div
        ref={inventoryRef}
        tabIndex={-1}
        onPointerDownCapture={rememberTaskActionsOpener}
        onKeyDownCapture={rememberTaskActionsOpener}
      >
        <DataSurface>
          <DataSurfaceToolbar className="space-y-3">
            {authToken && role === "admin" && !authTransitioning && (assetsStatus.failed || riskFilter || riskCounts.possible + riskCounts.mismatch > 0) ? (
              <div className="flex flex-wrap items-center gap-2 text-sm" role="group" aria-label={t("tasks.storageReview.title")}>
                {assetsStatus.failed ? <span role="status">{t("tasks.storageReview.unavailable")}</span> :
                  (["possible", "mismatch"] as const).map((risk) => (
                    <Button
                      type="button"
                      key={risk}
                      size="sm"
                      variant="outline"
                      className={riskFilter === risk ? "bg-accent text-foreground" : undefined}
                      aria-pressed={riskFilter === risk}
                      onClick={() => {
                        clearLinkScope();
                        setRiskFilter(riskFilter === risk ? null : risk);
                        setPage(1);
                      }}
                    >
                      {t(`tasks.storageReview.${risk}`, { count: riskCounts[risk] })}
                    </Button>
                  ))}
                <Button type="button" size="sm" variant="outline" disabled={assetsStatus.loading} onClick={() => {
                  assetsStatus.refresh();
                  void refreshTasks({ force: true });
                  refreshPreviews(tasks.map((task) => task.id));
                }}>{t("tasks.storageReview.recheck")}</Button>
                {currentAssets?.actions.includes("retry") && (
                  <Link className="text-primary underline" to={BACKUP_ASSETS_STATUS_HREF}>{t("backupAssets.service.open")}</Link>
                )}
              </div>
            ) : null}
            <TasksFilters
              statsUnavailable={statsUnavailable}
              viewMode={viewMode}
              onViewModeChange={(mode) => setViewModeRaw(mode)}
              keyword={keyword}
              setKeyword={setKeyword}
              statusFilter={statusFilter}
              setStatusFilterRaw={setStatusFilter}
              nodeFilter={nodeFilter}
              setNodeFilter={setNodeFilter}
              sortBy={sortBy}
              setSortBy={setSortBy}
              nodes={nodes}
              filteredCount={filteredTasks.length}
              totalCount={tasks.length}
              hasActiveFilters={hasActiveFilters}
              resetFilters={resetFilters}
              canWriteTasks={canWriteTasks}
              canTriggerTasks={canTriggerTasks}
              selectedCount={selectedTaskIds.length}
              hiddenSelectedCount={hiddenSelectedCount}
              hasVisibleTasks={visiblePagedTasks.length > 0}
              allVisibleSelected={allVisibleSelected}
              onToggleSelectAllVisible={toggleSelectAllVisible}
              onKeepVisibleSelection={keepVisibleSelection}
              onClearSelection={() => setSelectedTaskIds([])}
              onBatchTrigger={() => void handleBatchTrigger()}
              canRecover={canRecover}
              onBatchRecover={handleBatchRecover}
              selectedNodeCount={selectedNodeIds.size}
              hasUnresolvedSelectedTasks={hasUnresolvedSelectedTasks}
              onBatchCommand={handleBatchCommand}
            />
          </DataSurfaceToolbar>

          <DataSurfaceContent className="space-y-4">
            {policyScope !== null ? (
              <InlineAlert tone="info">
                <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
                  <span>
                    {t("databaseRepair.policyScope", {
                      name: policies.find((policy) => policy.id === policyScope)?.name ?? `#${policyScope}`,
                    })}
                  </span>
                  <Button type="button" size="sm" variant="outline" onClick={clearLinkScope}>
                    {t("databaseRepair.showAllTasks")}
                  </Button>
                </div>
              </InlineAlert>
            ) : null}
            {policyScope === null && taskScope !== null ? (
              <InlineAlert tone="info">
                <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
                  <span>{t("tasks.linkedScope", { count: filteredTasks.length })}</span>
                  <Button type="button" size="sm" variant="outline" onClick={clearLinkScope}>
                    {t("databaseRepair.showAllTasks")}
                  </Button>
                </div>
              </InlineAlert>
            ) : null}
            {tasksError ? (
              <InventoryRetryAlert error={tasksError} onRetry={() => { void refreshTasks(); }} />
            ) : null}
            {loading ? (
              <LoadingState
                title={t("tasks.loadingTitle")}
                description={t("tasks.loadingDesc")}
                rows={3}
              />
            ) : null}

            <div className={viewMode === "list" ? "md:hidden" : undefined}>
              <TasksGrid {...viewProps} />
            </div>
            {viewMode === "list" ? <TasksTable {...viewProps} /> : null}

            <Pagination
              page={page}
              pageSize={pageSize}
              total={filteredTotal}
              onPageChange={setPage}
              onPageSizeChange={setPageSize}
            />
          </DataSurfaceContent>
        </DataSurface>
      </div>

      <TasksPageDialogs
        createDialogOpen={createDialogOpen}
        setCreateDialogOpen={(nextOpen) => {
          if (!nextOpen) {
            setIntentOpenedCreate(false);
            setCreatePrefill(null);
          }
          setCreateDialogOpen(nextOpen);
        }}
        createOnCloseAutoFocus={restoreCreateTaskOpener}
        initialBackup={createPrefill?.authGeneration === authGeneration ? createPrefill.backup : undefined}
        onCreatePolicy={role === "admin" ? handleCreatePolicy : undefined}
        onManageVersionsFromEditor={handleManageVersionsFromEditor}
        editDialogOpen={editDialogOpen}
        editOnCloseAutoFocus={restoreEditTaskOpener}
        setEditDialogOpen={setEditDialogOpen}
        editingTask={editingTask}
        setEditingTask={setEditingTask}
        onReloadTask={handleReloadTask}
        historyTask={historyTask}
        setHistoryTask={setHistoryTask}
        historyOnCloseAutoFocus={restoreHistoryTaskOpener}
        selectedRun={selectedRun}
        setSelectedRun={setSelectedRun}
        rsyncVersioningTask={rsyncVersioningTask}
        setRsyncVersioningTask={setRsyncVersioningTask}
        rsyncVersioningOnCloseAutoFocus={restoreVersioningPreviewOpener}
        canManageRsyncVersioning={canManageRsyncVersioning}
        onRsyncVersioningUpdated={refreshTasks}
        previewConnectTask={previewConnectTask}
        setPreviewConnectTask={(task) => {
          setPreviewConnectMode("reconnect");
          setPreviewConnectTask(task);
        }}
        previewConnectMode={previewConnectMode}
        onOpenHistoryTaskFiles={(task, mode) => handleConnectTaskPreview(task, historyTaskOpenerRef.current, mode)}
        canBrowseBackupData={canBrowseBackupData}
        assetIssues={assetIssues}
        assetsStatus={currentAssets}
        onBackupLinkedTask={role === "admin" && !authTransitioning ? backupLinkedTask : undefined}
        optionsUnavailable={Boolean(nodesLoading || policiesLoading || nodesError || policiesError)}
        onRefreshOptions={async () => { await Promise.all([refreshNodes(), refreshPolicies(), refreshTasks({ force: true })]); }}
        previewConnectOnCloseAutoFocus={restoreVersioningPreviewOpener}
        onPreviewConnected={() => {
          assetsStatus.refresh();
          // A list read that began before the link would still describe the task as unlinked.
          return refreshTasks({ force: true });
        }}
        databaseRepairTask={databaseRepairTask}
        setDatabaseRepairTask={(task) => {
          if (task) handleOpenDatabaseRepair(task, historyTaskOpenerRef.current);
          else setDatabaseRepairTask(null);
        }}
        databaseRepairOnCloseAutoFocus={restoreDatabaseRepairOpener}
        onDatabaseRepairUpdated={(relatedTaskIds) => {
          refreshPreviews(relatedTaskIds);
          void refreshTasks({ force: true });
        }}
        canConnectTaskPreview={canConnectTaskPreview}
        rcloneVersioningTask={rcloneVersioningTask}
        setRcloneVersioningTask={setRcloneVersioningTask}
        rcloneVersioningOnCloseAutoFocus={restoreRcloneVersioningOpener}
        canManageRcloneVersioning={canManageRcloneVersioning}
        onRcloneVersioningUpdated={refreshTasks}
        composedSetup={composedSetup}
        setComposedSetup={setComposedSetup}
        composedSetupOnCloseAutoFocus={restoreComposedSetupOpener}
        canManageComposedSetup={canManageComposedSetup}
        onComposedActivated={refreshTasks}
        onResumeTask={handleResume}
        onEnableRepairedTask={async (id) => { await afterRepair(id, "resume"); }}
        onBackupRepairedTask={(id) => afterRepair(id, "trigger")}
        nodes={nodes}
        policies={policies}
        tasks={tasks}
        authToken={authToken}
        canWriteTasks={canWriteTasks}
        handleCreateTask={handleCreateTask}
        handleUpdateTask={handleUpdateTask}
        pauseConfirmTask={pauseConfirmTask}
        setPauseConfirmTask={setPauseConfirmTask}
        pauseOnCloseAutoFocus={restorePauseOpener}
        onConfirmPause={handlePause}
        onSkipNext={handleSkipNext}
        deleteConfirmTask={deleteConfirmTask}
        setDeleteConfirmTask={setDeleteConfirmTask}
        deleteOnCloseAutoFocus={restoreDeleteOpener}
        onConfirmDelete={handleConfirmDelete}
        deletingTaskId={deletingTaskId ? Number(deletingTaskId) : null}
      />

      {authToken && canWriteTasks && batchDialogOpen ? (
        <BatchCommandDialog open={batchDialogOpen} onOpenChange={(open) => {
          setBatchDialogOpen(open);
          if (!open) setBatchDefaultNodeIds(undefined);
        }} nodes={nodes} token={authToken} defaultNodeIds={batchDefaultNodeIds} onSuccess={setBatchResult} />
      ) : null}
      {authToken && batchResult ? (
        <BatchResultDialog open onOpenChange={(open) => { if (!open) setBatchResult(null); }}
          batchId={batchResult.batchId} retain={batchResult.retain} token={authToken} />
      ) : null}

      {dialog}
    </div>
  );
}
