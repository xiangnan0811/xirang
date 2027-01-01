import { ApiError, request, type RequestOptions } from "./core";
import type { RecoveryProduct } from "./backup-recovery-api";
import { isGuidedDestination } from "./guided-destination";
import type { GuidedDatabaseScope, GuidedManagement } from "./guided-recovery-api";

export const RECOVERY_BATCH_MAX_ITEMS = 50;

export const RECOVERY_BATCH_BLOCKING_CODES = [
  "unavailable",
  "path_conflict",
  "port_conflict",
  "container_conflict",
  "database_conflict",
  "database_scope_invalid",
  "database_target_unavailable",
  "capacity",
  "launch_unavailable",
] as const;

export const RECOVERY_BATCH_HINT_CODES = [
  "dependency_selected",
  "dependency_missing",
  "point_time_differs",
] as const;

export type RecoveryBatchBlockingCode = typeof RECOVERY_BATCH_BLOCKING_CODES[number];
export type RecoveryBatchHintCode = typeof RECOVERY_BATCH_HINT_CODES[number];
export type RecoveryBatchIssueCode = RecoveryBatchBlockingCode | RecoveryBatchHintCode;

const ALL_ISSUE_CODES = new Set<string>([
  ...RECOVERY_BATCH_BLOCKING_CODES,
  ...RECOVERY_BATCH_HINT_CODES,
]);
const BLOCKING_CODES = new Set<string>(RECOVERY_BATCH_BLOCKING_CODES);

export function isRecoveryBatchBlockingIssue(code: RecoveryBatchIssueCode): code is RecoveryBatchBlockingCode {
  return BLOCKING_CODES.has(code);
}

export interface RecoveryBatchPreflightItemInput {
  taskId: number;
  recoveryPointId: string;
  planId: string;
  preflightId: string;
  destination: string;
  startAfterRestore: boolean;
  management?: GuidedManagement;
  /** Optional PostgreSQL import scope: `database` requires `startAfterRestore=true`; `cluster` is also allowed with `startAfterRestore=false` for legacy non-composed PG packages. */
  databaseScope?: GuidedDatabaseScope;
}

export interface RecoveryBatchIssue {
  code: RecoveryBatchIssueCode;
  taskId?: number;
}

export interface RecoveryBatchResultItem {
  taskId: number;
  planId: string;
  targetNodeId: number;
  databaseTargetNodeId?: number;
  taskRevision: string;
  blocked: boolean;
  issues: RecoveryBatchIssue[];
}

export interface RecoveryBatchPreflightResult {
  items: RecoveryBatchResultItem[];
}

export const RECOVERY_FOLLOWUP_ACTIONS = ["create", "migrate", "restore_only"] as const;
export type RecoveryFollowupAction = typeof RECOVERY_FOLLOWUP_ACTIONS[number];

export type RecoveryFollowupResult =
  | { action: "restore_only"; replay: boolean }
  | { action: "create"; taskId: number; replay: boolean }
  | { action: "migrate"; taskId: number; replay: boolean; schedulePending?: true }
  | { action: "unconfirmed"; replay: false };

export type RecoveryBatchErrorKind =
  | "invalid"
  | "forbidden"
  | "not_found"
  | "conflict"
  | "scope_unverified"
  | "unavailable"
  | "unknown";

export function classifyRecoveryBatchError(error: unknown): RecoveryBatchErrorKind {
  if (error instanceof ApiError) {
    const status = error.httpStatus ?? error.status;
    if (status === 400) return "invalid";
    if (status === 401 || status === 403) return "forbidden";
    if (status === 404) return "not_found";
    if (status === 409) {
      const data = isRawObject(error.detail) ? error.detail.data : null;
      const reason = isRawObject(data) ? data.reason : null;
      return isRawObject(reason) && reason.code === "followup_scope_unverified" ? "scope_unverified" : "conflict";
    }
    if (status === 503) return "unavailable";
    if (status === 408 || status >= 500) return "unknown";
  }
  return "unknown";
}

type RawObject = Record<string, unknown>;
type BatchRequester = (path: string, options?: RequestOptions) => Promise<unknown>;

const coreBatchRequester: BatchRequester = (path, options) => request<unknown>(path, options);

const PREFLIGHT_KEYS = new Set(["schema_version", "items"]);
const RESULT_ITEM_REQUIRED_KEYS = [
  "task_id",
  "plan_id",
  "target_node_id",
  "task_revision",
  "blocked",
  "issues",
] as const;
const RESULT_ITEM_KEYS = new Set([
  ...RESULT_ITEM_REQUIRED_KEYS,
  "database_target_node_id",
]);
const ISSUE_KEYS = new Set(["code", "task_id"]);
const FOLLOWUP_KEYS = new Set(["schema_version", "action", "task_id", "replay", "schedule_pending"]);

function unavailable<T>(): RecoveryProduct<T> {
  return { status: "unavailable", reason: "invalid_product" };
}

function available<T>(value: T): RecoveryProduct<T> {
  return { status: "available", value };
}

function isRawObject(value: unknown): value is RawObject {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function hasAllowedKeys(
  value: RawObject,
  allowed: ReadonlySet<string>,
  required: Iterable<string> = allowed,
): boolean {
  if (!Object.keys(value).every((key) => allowed.has(key))) return false;
  for (const key of required) {
    if (!Object.hasOwn(value, key)) return false;
  }
  return true;
}

function isOpaqueId(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{32}$/.test(value);
}

function isPositiveSafeInt(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function isNonNegativeSafeInt(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function assertBatchCall(condition: boolean): void {
  if (!condition) throw new Error("invalid recovery batch request");
}

function mapBatchIssue(raw: unknown): RecoveryBatchIssue | null {
  if (!isRawObject(raw) || !hasAllowedKeys(raw, ISSUE_KEYS, ["code"])) return null;
  if (typeof raw.code !== "string" || !ALL_ISSUE_CODES.has(raw.code)) return null;
  const code = raw.code as RecoveryBatchIssueCode;
  if (Object.hasOwn(raw, "task_id")) {
    if (!isPositiveSafeInt(raw.task_id)) return null;
    return { code, taskId: raw.task_id };
  }
  return { code };
}

export function mapRecoveryBatchPreflight(
  value: unknown,
  requestedItems: readonly RecoveryBatchPreflightItemInput[],
): RecoveryProduct<RecoveryBatchPreflightResult> {
  if (
    !isRawObject(value) ||
    !hasAllowedKeys(value, PREFLIGHT_KEYS) ||
    value.schema_version !== 1 ||
    !Array.isArray(value.items) ||
    value.items.length !== requestedItems.length
  ) {
    return unavailable();
  }

  const expectedByTask = new Map<number, string>();
  for (const item of requestedItems) {
    expectedByTask.set(item.taskId, item.planId);
  }

  const seenTasks = new Set<number>();
  const items: RecoveryBatchResultItem[] = [];

  for (const raw of value.items) {
    if (
      !isRawObject(raw) ||
      !hasAllowedKeys(raw, RESULT_ITEM_KEYS, RESULT_ITEM_REQUIRED_KEYS) ||
      !isPositiveSafeInt(raw.task_id) ||
      !isOpaqueId(raw.plan_id) ||
      !isNonNegativeSafeInt(raw.target_node_id) ||
      typeof raw.task_revision !== "string" ||
      typeof raw.blocked !== "boolean" ||
      !Array.isArray(raw.issues)
    ) {
      return unavailable();
    }
    const hasDatabaseTargetNodeId = Object.hasOwn(raw, "database_target_node_id");
    if (
      hasDatabaseTargetNodeId &&
      (!isPositiveSafeInt(raw.database_target_node_id) ||
        (raw.target_node_id > 0 && raw.database_target_node_id === raw.target_node_id))
    ) {
      return unavailable();
    }

    const expectedPlan = expectedByTask.get(raw.task_id);
    if (expectedPlan === undefined || expectedPlan !== raw.plan_id || seenTasks.has(raw.task_id)) {
      return unavailable();
    }
    // Backend may return target_node_id=0 and task_revision="" when an item fails observation early while blocked.
    if (!raw.blocked && (raw.target_node_id === 0 || raw.task_revision.trim() === "")) {
      return unavailable();
    }
    seenTasks.add(raw.task_id);

    const issues: RecoveryBatchIssue[] = [];
    for (const rawIssue of raw.issues) {
      const issue = mapBatchIssue(rawIssue);
      if (issue === null) return unavailable();
      issues.push(issue);
    }

    items.push({
      taskId: raw.task_id,
      planId: raw.plan_id,
      targetNodeId: raw.target_node_id,
      ...(hasDatabaseTargetNodeId ? { databaseTargetNodeId: raw.database_target_node_id as number } : {}),
      taskRevision: raw.task_revision,
      blocked: raw.blocked,
      issues,
    });
  }

  return available({ items });
}

export function mapRecoveryFollowup(
  value: unknown,
  expectedAction?: RecoveryFollowupAction,
): RecoveryProduct<RecoveryFollowupResult> {
  if (
    !isRawObject(value) ||
    !hasAllowedKeys(value, FOLLOWUP_KEYS, ["schema_version", "action", "replay"]) ||
    value.schema_version !== 1 ||
    typeof value.action !== "string" ||
    typeof value.replay !== "boolean"
  ) {
    return unavailable();
  }

  const hasTaskId = Object.hasOwn(value, "task_id");
  const hasSchedulePending = Object.hasOwn(value, "schedule_pending");
  if (hasSchedulePending && typeof value.schedule_pending !== "boolean") {
    return unavailable();
  }
  const schedulePending = value.schedule_pending === true;

  if (value.action === "unconfirmed") {
    if (expectedAction !== undefined || hasTaskId || schedulePending || value.replay !== false) {
      return unavailable();
    }
    return available({ action: "unconfirmed", replay: false });
  }

  if (value.action === "restore_only") {
    if ((expectedAction !== undefined && expectedAction !== "restore_only") || hasTaskId || schedulePending) {
      return unavailable();
    }
    return available({ action: "restore_only", replay: value.replay });
  }

  if (value.action === "create") {
    if (
      (expectedAction !== undefined && expectedAction !== "create") ||
      !hasTaskId ||
      !isPositiveSafeInt(value.task_id) ||
      schedulePending
    ) {
      return unavailable();
    }
    return available({ action: "create", taskId: value.task_id, replay: value.replay });
  }

  if (value.action === "migrate") {
    if (
      (expectedAction !== undefined && expectedAction !== "migrate") ||
      !hasTaskId ||
      !isPositiveSafeInt(value.task_id)
    ) {
      return unavailable();
    }
    return available({
      action: "migrate",
      taskId: value.task_id,
      replay: value.replay,
      ...(schedulePending ? { schedulePending: true as const } : {}),
    });
  }

  return unavailable();
}

export interface RecoveryBatchApi {
  preflightBatch(
    token: string,
    items: readonly RecoveryBatchPreflightItemInput[],
    signal?: AbortSignal,
  ): Promise<RecoveryProduct<RecoveryBatchPreflightResult>>;
  submitFollowup(
    token: string,
    jobId: string,
    input: { action: RecoveryFollowupAction; expectedTaskRevision: string },
    signal?: AbortSignal,
  ): Promise<RecoveryProduct<RecoveryFollowupResult>>;
  getFollowup(
    token: string,
    jobId: string,
    signal?: AbortSignal,
  ): Promise<RecoveryProduct<RecoveryFollowupResult>>;
}

export function createRecoveryBatchApi(requester: BatchRequester = coreBatchRequester): RecoveryBatchApi {
  return {
    async preflightBatch(token, items, signal) {
      assertBatchCall(items.length >= 1 && items.length <= RECOVERY_BATCH_MAX_ITEMS);
      const taskIds = new Set<number>();
      const planIds = new Set<string>();
      for (const item of items) {
        assertBatchCall(
          isPositiveSafeInt(item.taskId) &&
          !taskIds.has(item.taskId) &&
          isOpaqueId(item.recoveryPointId) &&
          isOpaqueId(item.planId) &&
          !planIds.has(item.planId) &&
          isOpaqueId(item.preflightId) &&
          isGuidedDestination(item.destination) &&
          typeof item.startAfterRestore === "boolean" &&
          (item.management === undefined || (item.startAfterRestore && (item.management === "compose" || item.management === "engine"))) &&
          (item.databaseScope === undefined ||
            item.databaseScope === "cluster" ||
            (item.databaseScope === "database" && item.startAfterRestore)),
        );
        taskIds.add(item.taskId);
        planIds.add(item.planId);
      }
      const raw = await requester("/recovery-batches/preflight", {
        method: "POST",
        token,
        signal,
        body: {
          schema_version: 1,
          items: items.map((item) => ({
            task_id: item.taskId,
            recovery_point_id: item.recoveryPointId,
            plan_id: item.planId,
            preflight_id: item.preflightId,
            destination: item.destination,
            start_after_restore: item.startAfterRestore,
            ...(item.management !== undefined ? { management: item.management } : {}),
            ...(item.databaseScope !== undefined ? { database_scope: item.databaseScope } : {}),
          })),
        },
      });
      return mapRecoveryBatchPreflight(raw, items);
    },

    async submitFollowup(token, jobId, input, signal) {
      assertBatchCall(
        isOpaqueId(jobId) &&
        RECOVERY_FOLLOWUP_ACTIONS.includes(input.action) &&
        typeof input.expectedTaskRevision === "string" &&
        input.expectedTaskRevision.trim() !== "",
      );
      const raw = await requester(`/recovery-jobs/${jobId}/followup`, {
        method: "POST",
        token,
        signal,
        body: {
          schema_version: 1,
          action: input.action,
          ...(input.action === "create" ? { scope: "directory_only" } : {}),
          expected_task_revision: input.expectedTaskRevision,
        },
      });
      return mapRecoveryFollowup(raw, input.action);
    },

    async getFollowup(token, jobId, signal) {
      assertBatchCall(isOpaqueId(jobId));
      const raw = await requester(`/recovery-jobs/${jobId}/followup`, {
        method: "GET",
        token,
        signal,
      });
      return mapRecoveryFollowup(raw);
    },
  };
}
