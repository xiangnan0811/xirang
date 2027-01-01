import { request, type RequestOptions } from "./core";
import {
  mapGuidedReadiness,
  type GuidedReadiness,
  type RecoveryJobOutcome,
  type RecoveryProduct,
} from "./backup-recovery-api";
import { guidedAbsoluteLeaf, isGuidedAbsoluteDestination, isGuidedDestination } from "./guided-destination";
import type { GuidedDeliveryPhase } from "./guided-recovery-api";

/**
 * The signed-in admin's own guided restores (`GET /recovery-jobs`, schema 1), across every target node.
 * Rows are a read-only snapshot for finding a restore again; the job detail stays the authority for outcomes.
 */

export type GuidedHistoryStatus = "active" | "history" | "all";

export interface GuidedHistoryFilter {
  status: GuidedHistoryStatus;
  targetNodeId?: number;
  recoveryPointId?: string;
  taskId?: number;
  /** UTC instants; the server compares them with the job creation time, both bounds inclusive. */
  from?: Date;
  to?: Date;
  q?: string;
}

export interface GuidedHistoryQuery extends GuidedHistoryFilter {
  cursor?: string;
  limit?: number;
  signal?: AbortSignal;
}

export interface GuidedHistoryItem {
  jobId: string;
  planId: string;
  recoveryPointId: string;
  targetNodeId: number;
  databaseTargetNodeId: number | null;
  state: RecoveryJobOutcome;
  phase: GuidedDeliveryPhase;
  /** Epoch milliseconds of the server's UTC instants. */
  createdAt: number;
  updatedAt: number;
  estimatedBytes: number;
  totalItems: number;
  completedItems: number;
  bytesWritten: number;
  filesPublished: boolean;
  startRequested: boolean;
  destination: string;
  absoluteDestination: string | null;
  taskId: number | null;
  taskName: string | null;
  nodeName: string | null;
  databaseNodeName: string | null;
  failureCode: string | null;
  /** Latest later readiness check; state, phase and failure code stay the execution record. */
  guidedReadiness: GuidedReadiness | null;
}

export interface GuidedHistoryPage {
  activeCount: number;
  items: GuidedHistoryItem[];
  nextCursor: string | null;
}

export interface GuidedHistoryNode {
  id: number;
  name: string;
  archived?: boolean;
}

export const GUIDED_HISTORY_MAX_LIMIT = 100;
/** The server bounds the search text in UTF-8 bytes. */
export const GUIDED_HISTORY_MAX_QUERY_BYTES = 128;
const MAX_CURSOR_LENGTH = 2048;
const MAX_LABEL_LENGTH = 512;

type RawObject = Record<string, unknown>;
type HistoryRequester = (path: string, options?: RequestOptions) => Promise<unknown>;

const coreRequester: HistoryRequester = (path, options) => request<unknown>(path, options);
const utf8 = new TextEncoder();

const jobStates = [
  "queued", "running", "verifying", "succeeded", "degraded", "needs_attention", "failed", "cancel_requested",
  "canceled",
] as const;
const deliveryPhases = [
  "awaiting_files", "publishing", "published", "starting", "checking", "succeeded", "failed", "unknown",
] as const;

function isRawObject(value: unknown): value is RawObject {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function isOpaqueId(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{32}$/.test(value);
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function isPositiveId(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function utcEpoch(value: unknown): number | null {
  if (typeof value !== "string" || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/.test(value)) return null;
  const epoch = Date.parse(value);
  return Number.isFinite(epoch) ? epoch : null;
}

/** Display text from the server: bounded and free of control characters, else not shown. */
function isLabel(value: unknown): value is string {
  // eslint-disable-next-line no-control-regex
  return typeof value === "string" && value.length > 0 && value.length <= MAX_LABEL_LENGTH && !/[\u0000-\u001f\u007f]/.test(value);
}

function optional<T>(value: RawObject, key: string, valid: (candidate: unknown) => candidate is T): T | null | undefined {
  const candidate = value[key];
  if (candidate === undefined || candidate === null) return null;
  return valid(candidate) ? candidate : undefined;
}

function isFailureCode(value: unknown): value is string {
  return typeof value === "string" && /^[a-z][a-z0-9_]{0,63}$/.test(value);
}

function isCursor(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && value.length <= MAX_CURSOR_LENGTH &&
    /^[A-Za-z0-9_.~-]+$/.test(value);
}

/** Maps one row, or null when it is malformed. Keys added by newer servers are ignored. */
export function mapGuidedHistoryItem(value: unknown): GuidedHistoryItem | null {
  if (!isRawObject(value)) return null;
  const state = jobStates.find((candidate) => candidate === value.state);
  const phase = deliveryPhases.find((candidate) => candidate === value.phase);
  const createdAt = utcEpoch(value.created_at);
  const updatedAt = utcEpoch(value.updated_at);
  const taskId = optional(value, "task_id", isPositiveId);
  const taskName = optional(value, "task_name", isLabel);
  const nodeName = optional(value, "node_name", isLabel);
  const databaseTargetNodeId = optional(value, "database_target_node_id", isPositiveId);
  const databaseNodeName = optional(value, "database_node_name", isLabel);
  const failureCode = optional(value, "failure_code", isFailureCode);
  const absoluteDestination = optional(value, "absolute_destination", isGuidedAbsoluteDestination);
  const guidedReadiness = mapGuidedReadiness(value.guided_readiness);
  const {
    estimated_bytes: estimatedBytes, total_items: totalItems, completed_items: completedItems,
    bytes_written: bytesWritten, files_published: filesPublished, start_requested: startRequested, destination,
  } = value;
  if (!isOpaqueId(value.job_id) || !isOpaqueId(value.plan_id) || !isOpaqueId(value.recovery_point_id) ||
    !isPositiveId(value.target_node_id) || state === undefined || phase === undefined || createdAt === null ||
    updatedAt === null || updatedAt < createdAt || !isCount(estimatedBytes) || !isCount(totalItems) ||
    !isCount(completedItems) || completedItems > totalItems || !isCount(bytesWritten) ||
    typeof filesPublished !== "boolean" || typeof startRequested !== "boolean" || !isGuidedDestination(destination) ||
    taskId === undefined || taskName === undefined || nodeName === undefined ||
    databaseTargetNodeId === undefined || databaseNodeName === undefined ||
    (databaseTargetNodeId !== null && databaseTargetNodeId === value.target_node_id) ||
    (databaseTargetNodeId === null && databaseNodeName !== null) ||
    failureCode === undefined ||
    absoluteDestination === undefined || guidedReadiness === undefined ||
    (guidedReadiness !== null && (!filesPublished || guidedReadiness.checkedAt < createdAt)) ||
    (absoluteDestination !== null && guidedAbsoluteLeaf(absoluteDestination) !== destination)) {
    return null;
  }
  return {
    jobId: value.job_id,
    planId: value.plan_id,
    recoveryPointId: value.recovery_point_id,
    targetNodeId: value.target_node_id,
    databaseTargetNodeId,
    state,
    phase,
    createdAt,
    updatedAt,
    estimatedBytes,
    totalItems,
    completedItems,
    bytesWritten,
    filesPublished,
    startRequested,
    destination,
    absoluteDestination,
    taskId,
    taskName,
    nodeName,
    databaseNodeName,
    failureCode,
    guidedReadiness,
  };
}

/** The whole page or nothing: a single malformed row means the answer cannot be trusted as a list. */
export function mapGuidedHistoryPage(value: unknown): RecoveryProduct<GuidedHistoryPage> {
  const invalid: RecoveryProduct<GuidedHistoryPage> = { status: "unavailable", reason: "invalid_product" };
  if (!isRawObject(value) || value.schema_version !== 1 || !isCount(value.active_count) ||
    !Array.isArray(value.items)) {
    return invalid;
  }
  const nextCursor = optional(value, "next_cursor", isCursor);
  if (nextCursor === undefined) return invalid;
  const items: GuidedHistoryItem[] = [];
  const seen = new Set<string>();
  for (const raw of value.items) {
    const item = mapGuidedHistoryItem(raw);
    if (item === null || seen.has(item.jobId)) return invalid;
    seen.add(item.jobId);
    items.push(item);
  }
  return { status: "available", value: { activeCount: value.active_count, items, nextCursor } };
}

export function guidedHistoryQueryBytes(q: string): number {
  return utf8.encode(q).length;
}

function rfc3339(value: Date): string {
  return value.toISOString().replace(/\.\d{3}Z$/, "Z");
}

/** Query string for a validated history request; every bound is checked before anything is sent. */
export function guidedHistorySearch(query: GuidedHistoryQuery): string {
  const q = query.q?.trim() ?? "";
  const limit = query.limit ?? 25;
  const valid =
    (query.status === "active" || query.status === "history" || query.status === "all") &&
    Number.isSafeInteger(limit) && limit >= 1 && limit <= GUIDED_HISTORY_MAX_LIMIT &&
    (query.targetNodeId === undefined || isPositiveId(query.targetNodeId)) &&
    (query.taskId === undefined || isPositiveId(query.taskId)) &&
    (query.recoveryPointId === undefined || isOpaqueId(query.recoveryPointId)) &&
    (query.from === undefined || Number.isFinite(query.from.getTime())) &&
    (query.to === undefined || Number.isFinite(query.to.getTime())) &&
    (query.from === undefined || query.to === undefined || query.from.getTime() <= query.to.getTime()) &&
    guidedHistoryQueryBytes(q) <= GUIDED_HISTORY_MAX_QUERY_BYTES &&
    (query.cursor === undefined || isCursor(query.cursor));
  if (!valid) throw new Error("invalid guided recovery history request");
  const params = new URLSearchParams({ status: query.status, limit: String(limit) });
  if (query.targetNodeId !== undefined) params.set("target_node_id", String(query.targetNodeId));
  if (query.recoveryPointId !== undefined) params.set("recovery_point_id", query.recoveryPointId);
  if (query.taskId !== undefined) params.set("task_id", String(query.taskId));
  if (query.from !== undefined) params.set("from", rfc3339(query.from));
  if (query.to !== undefined) params.set("to", rfc3339(query.to));
  if (q !== "") params.set("q", q);
  if (query.cursor !== undefined) params.set("cursor", query.cursor);
  return params.toString();
}

export interface GuidedRecoveryHistoryApi {
  listJobs(token: string, query: GuidedHistoryQuery): Promise<RecoveryProduct<GuidedHistoryPage>>;
  /** Target choices for the node filter; any registered node can have been a restore target. */
  listNodes(token: string, signal?: AbortSignal): Promise<GuidedHistoryNode[]>;
}

export function createGuidedRecoveryHistoryApi(
  requester: HistoryRequester = coreRequester,
): GuidedRecoveryHistoryApi {
  return {
    async listJobs(token, query) {
      const search = guidedHistorySearch(query);
      return mapGuidedHistoryPage(await requester(`/recovery-jobs?${search}`, { token, signal: query.signal }));
    },
    async listNodes(token, signal) {
      const raw = await requester("/nodes?include_archived=true", { token, signal });
      if (!Array.isArray(raw)) throw new Error("invalid nodes response");
      const nodes: GuidedHistoryNode[] = [];
      const seen = new Set<number>();
      for (const candidate of raw) {
        if (!isRawObject(candidate) || !isPositiveId(candidate.id) || !isLabel(candidate.name)) continue;
        if (candidate.archived !== undefined && typeof candidate.archived !== "boolean") continue;
        if (seen.has(candidate.id)) continue;
        seen.add(candidate.id);
        nodes.push(candidate.archived === true
          ? { id: candidate.id, name: candidate.name, archived: true }
          : { id: candidate.id, name: candidate.name });
      }
      return nodes.sort((left, right) => left.name.localeCompare(right.name) || left.id - right.id);
    },
  };
}
