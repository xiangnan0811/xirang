import type { DatabaseRepairLookup } from "@/hooks/use-database-repair-previews";
import type { RclonePublicationState, TaskExecutorType, TaskRecord, TaskStatus } from "@/types/domain";
export { isSavedScheduleSyncUnavailableError } from "@/lib/api/tasks-api";

export type TaskStatusFilter = "all" | "attention" | "active" | "paused" | TaskStatus;
export type TaskSortBy = "attention_recent" | "id_desc" | "next_run_asc" | "name_asc";
export type TaskPendingAction = "retry" | "cancel" | "delete" | "trigger" | "pause" | "resume" | "skip-next";
export type PendingByTaskId = Record<number, TaskPendingAction>;

export type TaskStatsSummary = {
  pending: number;
  running: number;
  success: number;
  attention: number;
  paused: number;
};

export function isTaskActivelyRunning(task: Pick<TaskRecord, "hasActiveRun" | "status">): boolean {
  return task.hasActiveRun === true || task.status === "running" || task.status === "retrying";
}

export function isTaskPendingStat(task: Pick<TaskRecord, "enabled" | "hasActiveRun" | "status">): boolean {
  return task.enabled !== false && !isTaskActivelyRunning(task) && task.status === "pending";
}

export function isTaskSuccessStat(task: Pick<TaskRecord, "enabled" | "hasActiveRun" | "status">): boolean {
  return task.enabled !== false && !isTaskActivelyRunning(task) && task.status === "success";
}

export function isTaskAttentionStat(task: Pick<TaskRecord, "status">): boolean {
  return task.status === "failed" || task.status === "warning";
}

export function isTaskPausedStat(task: Pick<TaskRecord, "enabled">): boolean {
  return task.enabled === false;
}

export function rclonePublicationStateTone(
  state: RclonePublicationState,
): "success" | "warning" | "destructive" | "info" | "neutral" {
  switch (state) {
    case "ready":
    case "committed":
      return "success";
    case "preparing":
    case "verifying":
    case "capability_settling":
      return "info";
    case "preflight_required":
    case "credential_setup_required":
    case "degraded":
    case "rollback_prepared":
      return "warning";
    case "at_risk":
    case "failed":
    case "blocked":
      return "destructive";
    default:
      return "neutral";
  }
}

export function canTrigger(task: TaskRecord): boolean {
  return task.enabled !== false && !isTaskActivelyRunning(task);
}

export function canCancel(task: Pick<TaskRecord, "hasActiveRun" | "status"> | TaskStatus): boolean {
  if (typeof task === "string") {
    return task === "running" || task === "retrying";
  }
  return isTaskActivelyRunning(task);
}

/**
 * Verification result worth its own badge, or null. A pass never sits beside an attempt that did not
 * complete: it belongs to an earlier backup and would read as a result of the failure.
 */
export function distinctVerifyStatus(
  task: Pick<TaskRecord, "status" | "verifyStatus">,
): "passed" | "warning" | "failed" | null {
  const { status, verifyStatus } = task;
  if (!verifyStatus || verifyStatus === "none") return null;
  if (status === "warning" && verifyStatus === "warning") return null;
  if (verifyStatus === "passed" && (status === "failed" || status === "retrying" || status === "canceled")) return null;
  return verifyStatus;
}

export function taskPreviewConnectEligibility(
  task: TaskRecord,
  isAdmin: boolean,
): { visible: boolean; disabled: boolean } {
  const visible = isAdmin && task.archived !== true &&
    task.executorType === "rsync" &&
    task.rsyncPublication?.mode === "legacy_mutable" &&
    task.rsyncPublication.state === "legacy" &&
    task.rsyncPublication.reasonCode === "legacy";
  return {
    visible,
    disabled: visible && isTaskActivelyRunning(task),
  };
}

export function normalizeStatusFilter(value: string): TaskStatusFilter {
  switch (value) {
    case "all":
    case "attention":
    case "active":
    case "paused":
    case "pending":
    case "running":
    case "retrying":
    case "failed":
    case "success":
    case "canceled":
    case "skipped":
    case "warning":
      return value;
    default:
      return "all";
  }
}

export function normalizeSortBy(value: string): TaskSortBy {
  switch (value) {
    case "attention_recent":
    case "id_desc":
    case "next_run_asc":
    case "name_asc":
      return value;
    default:
      return "attention_recent";
  }
}

export function computeTaskStats(tasks: readonly TaskRecord[]): TaskStatsSummary {
  let pending = 0;
  let running = 0;
  let success = 0;
  let attention = 0;
  let paused = 0;

  for (const task of tasks) {
    if (isTaskPausedStat(task)) {
      paused += 1;
    }
    if (isTaskActivelyRunning(task)) {
      running += 1;
    } else if (isTaskPendingStat(task)) {
      pending += 1;
    } else if (isTaskSuccessStat(task)) {
      success += 1;
    }
    if (isTaskAttentionStat(task)) {
      attention += 1;
    }
  }

  return { pending, running, success, attention, paused };
}

export function matchesTaskStatusFilter(task: TaskRecord, statusFilter: TaskStatusFilter): boolean {
  if (statusFilter === "all") return true;
  if (statusFilter === "paused") return isTaskPausedStat(task);
  if (statusFilter === "active") return isTaskActivelyRunning(task);
  if (statusFilter === "attention") return isTaskAttentionStat(task);
  if (statusFilter === "pending") return isTaskPendingStat(task);
  if (statusFilter === "success") return isTaskSuccessStat(task);
  return task.status === statusFilter;
}

function parseTimestampMs(iso?: string, formatted?: string): number {
  for (const candidate of [iso, formatted]) {
    if (!candidate || candidate === "-" || candidate === "—") continue;
    const direct = Date.parse(candidate);
    if (Number.isFinite(direct)) {
      return direct;
    }
    if (/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/.test(candidate)) {
      const normalized = Date.parse(candidate.replace(" ", "T"));
      if (Number.isFinite(normalized)) {
        return normalized;
      }
    }
  }
  return 0;
}

function taskRecentActivityMs(task: TaskRecord): number {
  if (typeof task.lastActivityMs === "number" && Number.isFinite(task.lastActivityMs) && task.lastActivityMs > 0) {
    return task.lastActivityMs;
  }
  return Math.max(
    parseTimestampMs(task.lastFinishedAtIso, task.lastFinishedAt),
    parseTimestampMs(task.lastRunAtIso, task.lastRunAt),
    parseTimestampMs(task.createdAtIso, task.createdAt),
  );
}

function attentionRank(task: TaskRecord): number {
  if (task.status === "failed" || task.status === "warning") return 3;
  if (isTaskActivelyRunning(task)) return 2;
  return 1;
}

export function sortTasks(tasks: readonly TaskRecord[], sortBy: TaskSortBy): TaskRecord[] {
  const copy = [...tasks];
  switch (sortBy) {
    case "id_desc":
      return copy.sort((a, b) => b.id - a.id);
    case "next_run_asc":
      return copy.sort((a, b) => {
        const aTime = a.enabled !== false ? parseTimestampMs(a.nextRunAtIso, a.nextRunAt) : 0;
        const bTime = b.enabled !== false ? parseTimestampMs(b.nextRunAtIso, b.nextRunAt) : 0;
        if (aTime > 0 && bTime > 0) {
          return aTime - bTime || b.id - a.id;
        }
        if (aTime > 0) return -1;
        if (bTime > 0) return 1;
        return b.id - a.id;
      });
    case "name_asc":
      return copy.sort((a, b) => {
        const nameA = (a.name || a.policyName).trim();
        const nameB = (b.name || b.policyName).trim();
        const cmp = nameA.localeCompare(nameB, undefined, { numeric: true, sensitivity: "base" });
        return cmp !== 0 ? cmp : b.id - a.id;
      });
    case "attention_recent":
    default:
      return copy.sort((a, b) => {
        const rankGap = attentionRank(b) - attentionRank(a);
        if (rankGap !== 0) return rankGap;
        const activityGap = taskRecentActivityMs(b) - taskRecentActivityMs(a);
        if (activityGap !== 0) return activityGap;
        return b.id - a.id;
      });
  }
}

/**
 * Places dependent child tasks immediately after their visible parent tasks
 * before pagination slices pages, preserving relative sort order among siblings
 * and safely breaking cycles.
 */
export function orderTasksWithDependencyChains(tasks: readonly TaskRecord[]): TaskRecord[] {
  if (tasks.length <= 1) return [...tasks];

  const byId = new Map<number, TaskRecord>();
  for (const task of tasks) {
    byId.set(task.id, task);
  }

  const childrenByParent = new Map<number, TaskRecord[]>();
  const roots: TaskRecord[] = [];
  for (const task of tasks) {
    const parentId = task.dependsOnTaskId;
    if (parentId && parentId !== task.id && byId.has(parentId)) {
      const list = childrenByParent.get(parentId) ?? [];
      list.push(task);
      childrenByParent.set(parentId, list);
    } else {
      roots.push(task);
    }
  }

  const ordered: TaskRecord[] = [];
  const visited = new Set<number>();

  const visit = (start: TaskRecord) => {
    const stack = [start];
    while (stack.length) {
      const task = stack.pop()!;
      if (visited.has(task.id)) continue;
      visited.add(task.id);
      ordered.push(task);
      const children = childrenByParent.get(task.id) ?? [];
      for (let i = children.length - 1; i >= 0; i--) stack.push(children[i]);
    }
  };

  for (const root of roots) {
    visit(root);
  }
  for (const task of tasks) {
    visit(task);
  }
  return ordered;
}

/**
 * Returns tasks actually rendered in the current page after applying collapsed chain state.
 * A child is hidden only when at least one ancestor present in `tasks` is collapsed.
 */
export function getVisibleChainTasks(
  tasks: readonly TaskRecord[],
  collapsedChains: ReadonlySet<number>,
): TaskRecord[] {
  if (collapsedChains.size === 0) return [...tasks];
  const byId = new Map(tasks.map((task) => [task.id, task]));
  const hidden = new Map<number, boolean>();
  for (const task of tasks) {
    if (hidden.has(task.id)) continue;
    const path: TaskRecord[] = [];
    const positions = new Map<number, number>();
    let current: TaskRecord | undefined = task;
    while (current && !hidden.has(current.id) && !positions.has(current.id)) {
      positions.set(current.id, path.length);
      path.push(current);
      current = current.dependsOnTaskId ? byId.get(current.dependsOnTaskId) : undefined;
    }
    const cycleStart = current ? positions.get(current.id) : undefined;
    if (cycleStart !== undefined) {
      const cycle = path.slice(cycleStart);
      const collapsedCount = cycle.reduce((count, item) => count + Number(collapsedChains.has(item.id)), 0);
      for (const item of cycle) hidden.set(item.id, collapsedCount > Number(collapsedChains.has(item.id)));
      path.length = cycleStart;
    }
    for (let i = path.length - 1; i >= 0; i--) {
      const item = path[i];
      const parent = item.dependsOnTaskId ? byId.get(item.dependsOnTaskId) : undefined;
      hidden.set(item.id, Boolean(parent && (collapsedChains.has(parent.id) || hidden.get(parent.id))));
    }
  }
  return tasks.filter((task) => !hidden.get(task.id));
}

/**
 * Groups tasks with the same dependsOnTaskId into simple parent/child chains.
 * Returns a map of parentId -> child task ids for UI chain folding.
 */
export function buildChainParentMap(tasks: readonly TaskRecord[]): Map<number, number[]> {
  const map = new Map<number, number[]>();
  for (const task of tasks) {
    if (task.dependsOnTaskId) {
      const children = map.get(task.dependsOnTaskId) ?? [];
      children.push(task.id);
      map.set(task.dependsOnTaskId, children);
    }
  }
  return map;
}

export function taskExecutorLabelKey(executorType?: TaskExecutorType): string {
  switch (executorType) {
    case "restic":
      return "tasks.executor.restic";
    case "rclone":
      return "tasks.executor.rclone";
    case "command":
      return "tasks.executor.command";
    case "rsync":
      return "tasks.executor.rsync";
    case "composed":
      return "tasks.executor.composed";
    default:
      return "tasks.executor.unknown";
  }
}

export type TasksViewProps = {
  loading: boolean;
  requestFailed?: boolean;
  tasks: TaskRecord[];
  visibleTasks: TaskRecord[];
  chainTasks?: TaskRecord[];
  pendingByTaskId: PendingByTaskId;
  resetFilters: () => void;
  setCreateDialogOpen: (open: boolean, opener?: EventTarget | null) => void;
  handleRetry: (taskId: number) => Promise<void>;
  handleCancel: (taskId: number) => Promise<void>;
  handleDelete: (task: TaskRecord, opener?: EventTarget | null) => void;
  handleTrigger: (taskId: number) => Promise<void>;
  handlePause: (taskId: number, opener?: EventTarget | null) => Promise<void>;
  handleResume: (taskId: number) => Promise<void>;
  onEdit: (task: TaskRecord, opener?: EventTarget | null) => void;
  onViewHistory: (task: TaskRecord, opener?: EventTarget | null) => void;
  canConnectTaskPreview: boolean;
  onConnectTaskPreview: (task: TaskRecord, opener?: EventTarget | null) => void;
  canBrowseBackupData: boolean;
  canManageRsyncVersioning: boolean;
  onManageRsyncVersioning: (task: TaskRecord, opener?: EventTarget | null) => void;
  canManageRcloneVersioning: boolean;
  onManageRcloneVersioning: (task: TaskRecord, opener?: EventTarget | null) => void;
  canManageComposedSetup?: boolean;
  onSetupComposedSources?: (task: TaskRecord, opener?: EventTarget | null) => void;
  databaseRepairs?: ReadonlyMap<number, DatabaseRepairLookup>;
  canManageDatabaseRepair?: boolean;
  onOpenDatabaseRepair?: (task: TaskRecord, opener?: EventTarget | null) => void;
  canWriteTasks: boolean;
  canTriggerTasks: boolean;
  selectedTaskSet: Set<number>;
  allVisibleSelected: boolean;
  toggleTaskSelection: (id: number, checked: boolean) => void;
  toggleSelectAllVisible: (checked: boolean) => void;
  collapsedChains: ReadonlySet<number>;
  onToggleChain: (parentTaskId: number) => void;
};
