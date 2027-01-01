import type { RecoveryDatabaseTarget } from "@/lib/api/backup-recovery-api";
import type { GuidedDatabaseScope, GuidedDeliveryPhase } from "@/lib/api/guided-recovery-api";
import {
  RECOVERY_BATCH_MAX_ITEMS,
  type RecoveryBatchErrorKind,
  type RecoveryBatchResultItem,
  type RecoveryFollowupAction,
  type RecoveryFollowupResult,
} from "@/lib/api/recovery-batch-api";
import type { BackupRecoveryPoint, BackupRepository } from "@/types/domain";
import { formatBackupTime } from "./backup-time";
import type { GuidedBlockReason } from "./guided-recovery-model";
import { defaultGuidedDestination } from "./guided-recovery-model";
import type { PlanRequest } from "./recovery-plan-requests";
import { evaluateRecoveryPointAdmission } from "./recovery-point-admission";
import type {
  GuidedFinish,
  GuidedPreviewLoad,
  GuidedStartError,
} from "./use-guided-recovery-start";

/** React Router location.state key carrying selected task IDs into the recovery wizard. */
export const RECOVERY_BATCH_STATE_KEY = "recoveryBatchTaskIds" as const;

export function readRecoveryBatchTaskIds(state: unknown): number[] {
  if (typeof state !== "object" || state === null || !Object.hasOwn(state, RECOVERY_BATCH_STATE_KEY)) {
    return [];
  }
  const raw = (state as Record<string, unknown>)[RECOVERY_BATCH_STATE_KEY];
  if (!Array.isArray(raw)) return [];
  const seen = new Set<number>();
  const result: number[] = [];
  for (const value of raw) {
    if (typeof value === "number" && Number.isSafeInteger(value) && value > 0 && !seen.has(value)) {
      seen.add(value);
      result.push(value);
      if (result.length >= RECOVERY_BATCH_MAX_ITEMS) break;
    }
  }
  return result;
}

export type RecoveryBatchStep = "select" | "check" | "confirm" | "result";

export type RecoveryBatchLaunchKind =
  | "idle"
  | "docker_compose"
  | "postgres_cluster"
  | "unsupported"
  | "error";

export type RecoveryBatchRowCheckStatus =
  | "idle"
  | "planning"
  | "scanning"
  | "checking"
  | "previewing"
  | "ready"
  | "blocked"
  | "planning_unknown"
  | "error";

export type RecoveryBatchRowExecStatus =
  | "pending"
  | "waiting_node"
  | "waiting_job"
  | "blocked_dependency"
  | "verifying"
  | "starting"
  | "accepted"
  | "unknown"
  | "rejected"
  | "skipped";

export type RecoveryBatchFollowupStatus =
  | "idle"
  | "submitting"
  | "confirmed"
  | "unconfirmed"
  | "conflict"
  | "error"
  | "checking";

export interface RecoveryBatchPointOption {
  repositoryId: string;
  recoveryPointId: string;
  catalogGenerationId: string;
  label: string;
  capturedAt: string | null;
  producingNodeId: number;
  producingNodeName: string;
  /** Non-undefined when an ordinary point must restore only to its source node. */
  sourceOnlyNodeId?: number;
  composedSource?: true;
}

export function toBatchPointOption(
  point: BackupRecoveryPoint,
  repository: BackupRepository,
): RecoveryBatchPointOption | null {
  const admission = evaluateRecoveryPointAdmission(repository, point);
  if (
    !admission.restoreCapable ||
    admission.recoveryGenerationId === null ||
    point.recoveryEnabled === false ||
    admission.overLimit
  ) {
    return null;
  }
  const capturedAt = point.capturedAt ?? point.committedAt ?? null;
  const shortId = `${point.id.slice(0, 8)}…${point.id.slice(-4)}`;
  const label = capturedAt ? `${formatBackupTime(capturedAt)} (${shortId})` : shortId;
  return {
    repositoryId: point.repositoryId,
    recoveryPointId: point.id,
    catalogGenerationId: admission.recoveryGenerationId,
    label,
    capturedAt,
    producingNodeId: point.producingNodeId,
    producingNodeName: point.producingNodeName,
    ...(admission.sourceOnly
      ? { sourceOnlyNodeId: point.producingNodeId }
      : {}),
    ...(point.composedSource ? { composedSource: true as const } : {}),
  };
}

export function defaultBatchRowDestination(taskId: number, now: Date = new Date()): string {
  return `${defaultGuidedDestination(now)}-t${taskId}`;
}

export interface RecoveryBatchRow {
  taskId: number;
  taskName: string;
  sourceNodeId: number;
  sourceNodeName: string;
  taskRevision: string;
  dependsOnTaskId?: number;
  selectedPoint: RecoveryBatchPointOption | null;
  targetNodeId: number | null;
  targetRootId: string;
  destination: string;
  /** Kept in memory only; never persisted to URL or storage. */
  absoluteDestination: string;
  byPath: boolean;
  startAfterRestore: boolean;
  finish: GuidedFinish;
  /** Explicit Compose import or a standalone legacy archive. Omitted by default. */
  databaseScope: GuidedDatabaseScope | null;
  /** Optional PostgreSQL target Y; kept in memory only, never persisted to URL or storage. */
  databaseTarget?: RecoveryDatabaseTarget;

  checkStatus: RecoveryBatchRowCheckStatus;
  planId: string | null;
  planRevision: string | null;
  preflightId: string | null;
  planBinding: string | null;
  validUntil: number | null;
  estimatedItems: number | null;
  estimatedBytes: number | null;
  preview: GuidedPreviewLoad;
  blockReasons: GuidedBlockReason[];
  checkError: GuidedStartError | null;
  batchResult: RecoveryBatchResultItem | null;
  receipt: PlanRequest | null;
  /** Cached idempotency key for the active plan binding so scan_pending polls reuse it. */
  planIdempotencyKey: string | null;
  /** Whether the launch options endpoint confirmed Compose or legacy PG cluster support for this source. */
  launchSupported: "idle" | "loading" | "supported" | "unsupported" | "error";
  /** Classification of the source's launch options without expanding `GuidedFinish`. */
  launchKind: RecoveryBatchLaunchKind;
  /** Explicit legacy non-composed PostgreSQL cluster import choice; defaults to false (files only). */
  legacyClusterImport: boolean;

  execStatus: RecoveryBatchRowExecStatus;
  jobId: string | null;
  execError: GuidedStartError | null;
  noJobYet: boolean;
  checkingOutcome: boolean;
  deliveryPhase: GuidedDeliveryPhase | null;
  deliveryPublished: boolean;
  deliveryFinishedAt: number | null;
  deliveryLoaded: boolean;
  deliveryDatabasePhase: GuidedDeliveryPhase | null;
  deliveryDatabasePublished: boolean;
  deliveryDatabaseConnectionVerified: boolean;
  deliveryDatabaseMismatch: boolean;
  deliveryFidelityLimited: boolean | null;

  followupChoice: RecoveryFollowupAction;
  followupStatus: RecoveryBatchFollowupStatus;
  followupResult: RecoveryFollowupResult | null;
  followupError: RecoveryBatchErrorKind | null;
}

export function createBatchRow(
  task: {
    id: number;
    name: string;
    nodeId: number;
    nodeName: string;
    revision?: string;
    dependsOnTaskId?: number;
  },
  initialPoint: RecoveryBatchPointOption | null,
  now: Date = new Date(),
): RecoveryBatchRow {
  return {
    taskId: task.id,
    taskName: task.name,
    sourceNodeId: task.nodeId,
    sourceNodeName: task.nodeName,
    taskRevision: task.revision ?? "",
    dependsOnTaskId: task.dependsOnTaskId,
    selectedPoint: initialPoint,
    targetNodeId: initialPoint?.sourceOnlyNodeId ?? null,
    targetRootId: "",
    destination: defaultBatchRowDestination(task.id, now),
    absoluteDestination: "",
    byPath: false,
    startAfterRestore: false,
    finish: "files",
    databaseScope: null,

    checkStatus: "idle",
    planId: null,
    planRevision: null,
    preflightId: null,
    planBinding: null,
    validUntil: null,
    estimatedItems: null,
    estimatedBytes: null,
    preview: { status: "skipped" },
    blockReasons: [],
    checkError: null,
    batchResult: null,
    receipt: null,
    planIdempotencyKey: null,
    launchSupported: "idle",
    launchKind: "idle",
    legacyClusterImport: false,

    execStatus: "pending",
    jobId: null,
    execError: null,
    noJobYet: false,
    checkingOutcome: false,
    deliveryPhase: null,
    deliveryPublished: false,
    deliveryFinishedAt: null,
    deliveryLoaded: false,
    deliveryDatabasePhase: null,
    deliveryDatabasePublished: false,
    deliveryDatabaseConnectionVerified: false,
    deliveryDatabaseMismatch: false,
    deliveryFidelityLimited: null,

    followupChoice: "restore_only",
    followupStatus: "idle",
    followupResult: null,
    followupError: null,
  };
}

/**
 * Returns deduplicated positive node IDs occupied by a row across both X (`targetNodeId`) and
 * optional Y (`databaseTarget.targetNodeId`).
 */
export function batchRowNodeIds(
  row: Pick<RecoveryBatchRow, "targetNodeId" | "databaseTarget">,
): number[] {
  const ids: number[] = [];
  if (row.targetNodeId !== null && row.targetNodeId > 0) ids.push(row.targetNodeId);
  const dbNodeId = row.databaseTarget?.targetNodeId;
  if (dbNodeId !== undefined && dbNodeId > 0 && !ids.includes(dbNodeId)) ids.push(dbNodeId);
  return ids;
}

/** Whether a batch row can toggle dual-target PostgreSQL placement (whole composed point, non-legacy). */
export function canEditBatchRowSplit(
  row: Pick<RecoveryBatchRow, "selectedPoint" | "targetNodeId" | "launchKind" | "databaseTarget">,
): boolean {
  if (row.databaseTarget !== undefined) return true;
  return (
    row.selectedPoint?.composedSource === true &&
    row.targetNodeId !== null &&
    row.launchKind !== "postgres_cluster" &&
    row.launchKind !== "unsupported"
  );
}

/** Allowed follow-up backup choices for a row; dual-target restores prohibit `create`. */
export function followupActionsForRow(
  row: Pick<RecoveryBatchRow, "databaseTarget">,
): readonly RecoveryFollowupAction[] {
  return row.databaseTarget !== undefined
    ? (["restore_only", "migrate"] as const)
    : (["restore_only", "create", "migrate"] as const);
}

/**
 * Computes the deterministic plan binding key for a row. If this changes, any previously created plan
 * no longer matches the user's target choice.
 */
export function batchRowPlanBinding(row: Pick<
  RecoveryBatchRow,
  "selectedPoint" | "targetNodeId" | "byPath" | "targetRootId" | "absoluteDestination" | "databaseTarget"
>): string | null {
  const point = row.selectedPoint;
  if (point === null || row.targetNodeId === null) return null;
  const target = row.byPath ? row.absoluteDestination : row.targetRootId;
  if (target === "") return null;
  const binding: unknown[] = [
    point.repositoryId,
    point.recoveryPointId,
    point.catalogGenerationId,
    row.targetNodeId,
    row.byPath ? "path" : "root",
    target,
  ];
  if (row.databaseTarget !== undefined) {
    binding.push("split", row.databaseTarget.targetNodeId, row.databaseTarget.absoluteDestination);
  }
  return JSON.stringify(binding);
}

export type BatchOrderResult =
  | { status: "ok"; ordered: RecoveryBatchRow[] }
  | { status: "cycle"; taskIds: number[] };

/**
 * Orders rows for sequential execution: selected upstream dependencies run before dependents while
 * preserving the original relative order everywhere else. Dependency cycles are strictly blocked
 * and NEVER fall back to original dispatch order.
 */
export function orderBatchRowsForExecution(rows: readonly RecoveryBatchRow[]): BatchOrderResult {
  const byId = new Map<number, RecoveryBatchRow>();
  for (const row of rows) byId.set(row.taskId, row);

  const visited = new Set<number>();
  const stack: number[] = [];
  const stackIndex = new Map<number, number>();
  const ordered: RecoveryBatchRow[] = [];
  let cycleIds: number[] | null = null;

  const visit = (row: RecoveryBatchRow) => {
    if (visited.has(row.taskId) || cycleIds !== null) return;
    const existing = stackIndex.get(row.taskId);
    if (existing !== undefined) {
      cycleIds = stack.slice(existing);
      return;
    }
    stackIndex.set(row.taskId, stack.length);
    stack.push(row.taskId);
    if (row.dependsOnTaskId !== undefined) {
      const upstream = byId.get(row.dependsOnTaskId);
      if (upstream) visit(upstream);
    }
    stack.pop();
    stackIndex.delete(row.taskId);
    if (cycleIds !== null) return;
    visited.add(row.taskId);
    ordered.push(row);
  };

  for (const row of rows) {
    visit(row);
    if (cycleIds !== null) return { status: "cycle", taskIds: cycleIds };
  }
  return { status: "ok", ordered };
}

export function isRowCheckExpired(row: Pick<RecoveryBatchRow, "validUntil">, nowMs: number): boolean {
  return row.validUntil !== null && nowMs >= row.validUntil;
}

export function rowDestinationLeaf(row: Pick<RecoveryBatchRow, "byPath" | "destination" | "absoluteDestination">): string {
  if (!row.byPath) return row.destination;
  const idx = row.absoluteDestination.lastIndexOf("/");
  return idx >= 0 ? row.absoluteDestination.slice(idx + 1) : row.absoluteDestination;
}

/**
 * Mirrors backend RecoveryFollowupSource: requires phase === "succeeded", filesPublished === true,
 * finishedAt !== null, and a non-empty task revision from batch preflight to detect drift.
 * For dual-target rows, also requires matching Y target and confirmed database delivery, import,
 * and connection verification.
 */
export function isRowFollowupEligible(
  row: Pick<
    RecoveryBatchRow,
    "execStatus" | "jobId" | "deliveryPhase" | "deliveryPublished" | "deliveryFinishedAt" | "taskRevision"
  > & Partial<Pick<
    RecoveryBatchRow,
    | "deliveryFidelityLimited"
    | "databaseTarget"
    | "deliveryDatabasePhase"
    | "deliveryDatabasePublished"
    | "deliveryDatabaseConnectionVerified"
    | "deliveryDatabaseMismatch"
  >>,
): boolean {
  if (
    row.execStatus !== "accepted" ||
    row.jobId === null ||
    row.deliveryPhase !== "succeeded" ||
    !row.deliveryPublished ||
    (row.databaseTarget !== undefined && row.deliveryFidelityLimited !== false) ||
    row.deliveryFinishedAt === null ||
    row.taskRevision.trim() === "" ||
    row.deliveryDatabaseMismatch === true
  ) {
    return false;
  }
  if (row.databaseTarget !== undefined) {
    return (
      row.deliveryDatabasePhase === "succeeded" &&
      row.deliveryDatabasePublished === true &&
      row.deliveryDatabaseConnectionVerified === true
    );
  }
  return true;
}

/** Whether a row's observed delivery is confirmed terminal success across both X and optional Y. */
export function isRowDeliverySucceeded(
  row: Pick<RecoveryBatchRow, "execStatus" | "deliveryPhase"> & Partial<Pick<
    RecoveryBatchRow,
    | "databaseTarget"
    | "deliveryDatabasePhase"
    | "deliveryDatabasePublished"
    | "deliveryDatabaseConnectionVerified"
    | "deliveryDatabaseMismatch"
  >>,
): boolean {
  if (row.execStatus !== "accepted" || row.deliveryPhase !== "succeeded" || row.deliveryDatabaseMismatch === true) {
    return false;
  }
  if (row.databaseTarget !== undefined) {
    return (
      row.deliveryDatabasePhase === "succeeded" &&
      row.deliveryDatabasePublished === true &&
      row.deliveryDatabaseConnectionVerified === true
    );
  }
  return true;
}

/** Whether a row's outcome or Y binding is unknown/unconfirmed and must fence overlapping X/Y nodes. */
export function isRowOutcomeUnknown(
  row: Pick<RecoveryBatchRow, "execStatus" | "deliveryPhase"> & Partial<Pick<
    RecoveryBatchRow,
    | "databaseTarget"
    | "deliveryDatabasePhase"
    | "deliveryDatabasePublished"
    | "deliveryDatabaseConnectionVerified"
    | "deliveryDatabaseMismatch"
  >>,
): boolean {
  if (
    row.execStatus === "unknown" ||
    row.deliveryPhase === "unknown" ||
    row.deliveryDatabasePhase === "unknown" ||
    row.deliveryDatabaseMismatch === true
  ) {
    return true;
  }
  return row.deliveryPhase === "succeeded" && row.databaseTarget !== undefined && !isRowDeliverySucceeded(row);
}

/** A transport acceptance is not the final outcome of either delivery. */
export function batchResultStatus(row: RecoveryBatchRow) {
  if (isRowOutcomeUnknown(row)) return "unknown";
  if (row.execStatus !== "accepted") return row.execStatus;
  if (row.deliveryPhase === "failed" || row.deliveryDatabasePhase === "failed") return "failed";
  if (isRowDeliverySucceeded(row)) return "completed";
  return "accepted";
}

/** Collects all node IDs (both X and optional Y) currently fenced by unknown prior rows. */
export function collectBlockedNodeIds(
  rows: readonly (Pick<
    RecoveryBatchRow,
    "targetNodeId" | "execStatus" | "deliveryPhase"
  > & Partial<Pick<
    RecoveryBatchRow,
    | "databaseTarget"
    | "deliveryDatabasePhase"
    | "deliveryDatabasePublished"
    | "deliveryDatabaseConnectionVerified"
    | "deliveryDatabaseMismatch"
  >>)[],
): Set<number> {
  const blocked = new Set<number>();
  for (const row of rows) {
    if (!isRowOutcomeUnknown(row)) continue;
    for (const nodeId of batchRowNodeIds(row)) blocked.add(nodeId);
  }
  return blocked;
}

/** Checks whether any node occupied by `row` (X or Y) intersects `blockedNodes`. */
export function rowIntersectsNodes(
  row: Pick<RecoveryBatchRow, "targetNodeId" | "databaseTarget">,
  nodeIds: ReadonlySet<number>,
): boolean {
  return batchRowNodeIds(row).some((id) => nodeIds.has(id));
}
