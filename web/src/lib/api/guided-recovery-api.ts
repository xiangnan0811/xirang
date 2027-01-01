import { request, type RequestOptions, type SessionExpiryReturn } from "./core";
import {
  mapDatabaseTargetPair,
  mapGuidedReadiness,
  mapRecoveryPlanProduct,
  mapSplitAbsoluteDestination,
  sameDatabaseTarget,
  type GuidedReadiness,
  type RecoveryDatabaseTarget,
  type RecoveryPlan,
  type RecoveryProduct,
} from "./backup-recovery-api";
import { guidedAbsoluteLeaf, isGuidedAbsoluteDestination, isGuidedDestination } from "./guided-destination";

/**
 * Guided restore wire (schema_version 1): exact recovery point, then either an approved target root with a
 * root-relative destination or, on a node without registered roots, one absolute destination whose last
 * component is the fresh folder. Conditional Compose start. Mutations are never cached, retried or replayed
 * here; a malformed 2xx product is `unavailable`, which for Start means the outcome is unknown until
 * `getGuidedJob` resolves it.
 */

export type GuidedLaunchMethod = "docker_compose" | "postgres_cluster";

export type GuidedLaunchOptions =
  | { status: "supported"; method: GuidedLaunchMethod }
  | { status: "unsupported"; method: "docker_compose" | null }
  | { status: "unrecognized" };

export interface GuidedIntent {
  intentDigest: string;
}

export interface GuidedStartReceipt {
  planId: string;
  jobId: string;
  replay: boolean;
}

export interface GuidedJobLookup {
  planId: string;
  jobId: string | null;
}

export type GuidedDeliveryPhase =
  | "awaiting_files"
  | "publishing"
  | "published"
  | "starting"
  | "checking"
  | "succeeded"
  | "failed"
  | "unknown";

/** The worker's last observed stage of the current attempt; never a confirmed outcome. */
export type GuidedProgressStage = "preparing" | "uploading" | "verifying" | "publishing" | "starting" | "checking";

/** Reported only with real evidence from the target connection; absence proves nothing. */
export type GuidedNetworkIssue = "slow_connection" | "disconnected" | "timeout";

/** How a started app is managed on the target; omitted on the wire keeps the server's Engine default. */
export type GuidedManagement = "engine" | "compose";

/**
 * Explicit PostgreSQL import scope. `database` requires `startAfterRestore: true` and `management: "compose"`;
 * `cluster` also supports the legacy isolated import exception (`startAfterRestore: false` with `management` omitted).
 */
export type GuidedDatabaseScope = "database" | "cluster";

/** Durable database import status reported by the server; absent on older servers. */
export type GuidedDatabaseStatus = "not_requested" | "pending" | "imported" | "failed" | "unknown";

/** Business data verification is never inferred from readiness or startup. */
export type GuidedBusinessStatus = "unverified";

/** The worker's fixed operation names; anything else is not shown. */
export type GuidedOperation =
  | "inspect" | "prepare" | "publish" | "describe" | "resolve_image" | "create_network" | "create_container"
  | "connect" | "start" | "check" | "compose_up";

/** One stage the worker entered, at the server instant it recorded (epoch milliseconds). */
export interface GuidedStageEvent {
  stage: GuidedProgressStage;
  at: number;
}

/**
 * Observational progress of the current attempt (`delivery.progress`, optional and additive). Times are epoch
 * milliseconds from the server's UTC instants. Optional counters are null when the server has not observed them.
 */
export interface GuidedDeliveryProgress {
  /** The worker attempt this observation belongs to; a takeover starts a new one. Null when not reported. */
  attemptId: string | null;
  stage: GuidedProgressStage;
  startedAt: number;
  deadlineAt: number;
  updatedAt: number;
  /** One-based position in the job's full execution order (directories and completed items included). */
  itemIndex: number | null;
  /** Size of the current item. */
  itemBytes: number | null;
  /** Upload bytes observed for the current item only; kept as last observed through later stages. */
  transferredBytes: number | null;
  /** Confirmed transfer bytes before the current item started (split restores only). */
  transferConfirmedBytes?: number;
  /** Observed upload rate for the current item. */
  bytesPerSecond: number | null;
  /** SSH connection setup time; not a network round-trip time. */
  sshConnectMs: number | null;
  networkIssue: GuidedNetworkIssue | null;
  /** Last worker heartbeat; liveness only, not data progress. Null when not reported. */
  heartbeatAt: number | null;
  /** Bytes whose verification actually completed. */
  verifiedBytes: number | null;
  /** The worker's current operation, when reported. */
  operation: GuidedOperation | null;
  /** Readiness checks performed so far. */
  checks: number | null;
  /** Stages entered in this attempt, oldest first; empty when not reported. */
  events: GuidedStageEvent[];
}

export interface GuidedPortBinding {
  hostPort: number;
  containerPort: number;
  hostIp: string | null;
}

export interface GuidedMount {
  /** As written in the original Compose file, relative to the delivered folder; not a host path. */
  source: string;
  /** Absolute path inside the container. */
  target: string;
}

/** A container the start created and recorded; display only, never a reason to act on the target. */
export interface GuidedService {
  name: string;
  containerId: string;
  image: string | null;
  ports: GuidedPortBinding[];
  restart: string | null;
  mounts: GuidedMount[];
}

/** Management detail of a started app; absent for older servers, files-only restores or malformed data. */
export interface GuidedManagementInfo {
  management: GuidedManagement | null;
  projectName: string | null;
  services: GuidedService[];
}

export type GuidedCheckStatus = "ready" | "not_ready" | "unknown";

export interface GuidedCheckResult {
  checkedAt: number;
  status: GuidedCheckStatus;
}

export interface GuidedDelivery {
  jobId: string;
  phase: GuidedDeliveryPhase;
  filesPublished: boolean;
  /** Present as a complete five-field group only for split app/PostgreSQL restores. */
  databaseTarget?: RecoveryDatabaseTarget;
  databaseFilesPublished?: boolean;
  databasePhase?: GuidedDeliveryPhase;
  databaseConnectionVerified?: boolean;
  /** Null when an older server omits `database_status`. */
  databaseStatus: GuidedDatabaseStatus | null;
  databaseReason?: "pg_role_blocked";
  /** Deduplicated 64-char lowercase hex IDs of confirmed imported PostgreSQL containers, when reported. */
  databaseContainerIds?: string[];
  /** Business data verification status; older responses without the field remain `unverified`. */
  businessStatus: GuidedBusinessStatus;
  /**
   * True when the target reported permissions, ownership or timestamps could not be fully restored;
   * false when confirmed complete (or omitted on legacy single-node responses); null when omitted on split responses.
   */
  fidelityLimited: boolean | null;
  startRequested: boolean;
  /**
   * Folder relative to the approved root (registered destination), or the final folder name of an absolute
   * destination. Never an absolute host path.
   */
  destination: string;
  /** The normalized absolute folder of a restore planned by path; null for registered destinations. */
  absoluteDestination: string | null;
  /** Present only for `failed` and `unknown`. */
  failureCode: string | null;
  /** Null for older servers or jobs, or when the observation is malformed; the confirmed fields stay authoritative. */
  progress: GuidedDeliveryProgress | null;
  /** When the server settled the job; null while running or when an older server did not record it. */
  finishedAt: number | null;
  /** The stage the job stopped in, as recorded at settlement; null when not recorded. */
  stoppedStage: GuidedProgressStage | null;
  /** Exact start receipt: true started, false confirmed not started, null no evidence either way. */
  appStarted: boolean | null;
  management: GuidedManagementInfo | null;
  /** Latest persisted readiness recheck; null when none was recorded or it is malformed. */
  lastCheck: GuidedCheckResult | null;
  /**
   * The server's current readiness of a started app whose original readiness was confirmed or stopped only while
   * checking; null when the server judged none (or predates it). The original outcome fields stay unchanged.
   */
  guidedReadiness: GuidedReadiness | null;
  /** The server accepts a readiness recheck for this restore now; false when absent (older servers). */
  recheckAvailable: boolean;
}

interface GuidedCall {
  signal?: AbortSignal;
}

export interface GuidedSourceInput extends GuidedCall {
  repositoryId: string;
  recoveryPointId: string;
  catalogGenerationId: string;
  /** Omitted restores the whole recovery point; an empty list is rejected. */
  entryIds?: readonly string[];
}

/** The application uses either a registered root or an absolute path. Split plans require two absolute paths. */
export type GuidedPlanTarget =
  | { targetRootId: string; absoluteDestination?: never }
  | { absoluteDestination: string; targetRootId?: never };

export type CreateGuidedPlanInput = GuidedSourceInput & GuidedPlanTarget & {
  targetNodeId: number;
  idempotencyKey: string;
  /** Optional separate PostgreSQL node and absolute folder; whole-point plans by path only. */
  databaseTarget?: RecoveryDatabaseTarget;
};

/** Intent and Start must be sent with this identical input; Start adds only the step-up proof. */
export interface GuidedIntentInput extends GuidedCall {
  planId: string;
  expectedPlanRevision: string;
  preflightId: string;
  destination: string;
  startAfterRestore: boolean;
  /** Omitted keeps the server default (Engine); `compose` is valid only with a start. */
  management?: GuidedManagement;
  /**
   * Omitted skips database import. With `startAfterRestore: true` and `management: "compose"`, accepts `database`
   * or `cluster`; with `startAfterRestore: false` and `management` omitted, only `cluster` (isolated import, no start).
   */
  databaseScope?: GuidedDatabaseScope;
  idempotencyKey: string;
}

export interface GuidedStartInput extends GuidedIntentInput {
  proof: string;
  /** Login return if this Start's 401 expires the session; never part of the request. */
  sessionExpiryReturn?: SessionExpiryReturn;
}

/**
 * Plan creation accepted the request but the exact selection is still being scanned for malware (HTTP 202).
 * Repeat the identical request with the same idempotency key after `pollAfterSeconds`; nothing is planned yet.
 */
export interface GuidedScanPending {
  status: "scan_pending";
  /** Server hint in whole seconds, 1–30. */
  pollAfterSeconds: number;
}

export type GuidedPlanCreation = RecoveryProduct<RecoveryPlan> | GuidedScanPending;

type RawObject = Record<string, unknown>;
type GuidedRequester = (path: string, options?: RequestOptions) => Promise<unknown>;

const coreGuidedRequester: GuidedRequester = (path, options) => request<unknown>(path, options);

const UINT64_MAX = 18_446_744_073_709_551_615n;
const MAX_ENTRY_IDS = 10_000;
const MAX_ROOT_ID_BYTES = 32;
const MAX_PROOF_LENGTH = 8192;
const utf8 = new TextEncoder();

const deliveryPhases = [
  "awaiting_files", "publishing", "published", "starting", "checking", "succeeded", "failed", "unknown",
] as const;
const launchOptionKeys = new Set(["schema_version", "status", "method"]);
const intentKeys = new Set(["schema_version", "intent_digest"]);
const startKeys = new Set(["schema_version", "plan_id", "job_id", "replay"]);
const jobLookupKeys = new Set(["schema_version", "plan_id", "job_id"]);
const scanPendingKeys = new Set(["schema_version", "status", "poll_after_seconds"]);
const MAX_SCAN_POLL_SECONDS = 30;
const splitDeliveryKeys = [
  "database_target_node_id",
  "database_absolute_destination",
  "database_files_published",
  "database_phase",
  "database_connection_verified",
] as const;
const deliveryKeys = new Set([
  "schema_version", "job_id", "phase", "files_published", ...splitDeliveryKeys, "database_status", "database_reason",
  "database_container_ids", "business_status", "fidelity_limited", "start_requested", "destination",
  "absolute_destination", "failure_code", "progress", "finished_at", "stopped_stage", "app_started", "management",
  "project_name", "services", "last_check", "guided_readiness", "recheck_available",
]);
const recheckKeys = new Set(["schema_version", "checked_at", "status"]);
const checkStatuses = ["ready", "not_ready", "unknown"] as const;
const managementKinds = ["engine", "compose"] as const;
const databaseScopes = ["database", "cluster"] as const;
const databaseStatuses = ["not_requested", "pending", "imported", "failed", "unknown"] as const;
const progressStages = ["preparing", "uploading", "verifying", "publishing", "starting", "checking"] as const;
const operations = [
  "inspect", "prepare", "publish", "describe", "resolve_image", "create_network", "create_container", "connect",
  "start", "check", "compose_up",
] as const satisfies readonly GuidedOperation[];
const MAX_STAGE_EVENTS = 64;
const MAX_SERVICES = 64;
const MAX_DATABASE_CONTAINER_IDS = 128;
const MAX_SERVICE_PARTS = 64;
const MAX_LABEL_BYTES = 512;
const networkIssues = ["slow_connection", "disconnected", "timeout"] as const;
const deliveryRequiredKeys = [
  "schema_version", "job_id", "phase", "files_published", "start_requested", "destination",
] as const;

function unavailable<T>(): RecoveryProduct<T> {
  return { status: "unavailable", reason: "invalid_product" };
}

function available<T>(value: T): RecoveryProduct<T> {
  return { status: "available", value };
}

function isRawObject(value: unknown): value is RawObject {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function hasKeys(value: RawObject, allowed: ReadonlySet<string>, required: Iterable<string> = allowed): boolean {
  if (!Object.keys(value).every((key) => allowed.has(key))) return false;
  for (const key of required) if (!Object.hasOwn(value, key)) return false;
  return true;
}

function isV1(value: unknown, allowed: ReadonlySet<string>, required?: Iterable<string>): value is RawObject {
  return isRawObject(value) && hasKeys(value, allowed, required) && value.schema_version === 1;
}

function isOpaqueId(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{32}$/.test(value);
}

function isDigest(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{64}$/.test(value);
}

function isPlanRevision(value: string): boolean {
  return /^[1-9][0-9]{0,19}$/.test(value) && BigInt(value) <= UINT64_MAX;
}

function isIdempotencyKey(value: string): boolean {
  return /^[A-Za-z0-9._~-]{16,256}$/.test(value);
}

/** The step-up proof is a compact JWS; anything else cannot verify and must not be sent. */
function isProof(value: string): boolean {
  return value.length <= MAX_PROOF_LENGTH && /^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/.test(value);
}

function isWellFormedText(value: string): boolean {
  try {
    encodeURIComponent(value);
    return true;
  } catch {
    return false;
  }
}

function isRootId(value: string): boolean {
  return value.length > 0 && value.trim() === value && isWellFormedText(value) &&
    utf8.encode(value).byteLength <= MAX_ROOT_ID_BYTES;
}


function isFailureCode(value: unknown): value is string {
  return typeof value === "string" && /^[a-z][a-z0-9_]{0,63}$/.test(value);
}

function utcEpoch(value: unknown): number | null {
  if (typeof value !== "string" || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/.test(value)) return null;
  const epoch = Date.parse(value);
  return Number.isFinite(epoch) ? epoch : null;
}

/** Absent or null is null; otherwise a nonnegative safe integer, else (undefined) the observation is discarded. */
function optionalCount(value: RawObject, key: string): number | null | undefined {
  const count = value[key];
  if (count === undefined || count === null) return null;
  return typeof count === "number" && Number.isSafeInteger(count) && count >= 0 ? count : undefined;
}

/**
 * Maps the additive progress observation. It is display-only, so a malformed one is dropped (null) instead of
 * hiding the confirmed delivery, and keys added by newer servers are ignored.
 */
export function mapGuidedDeliveryProgress(value: unknown): GuidedDeliveryProgress | null {
  if (!isRawObject(value)) return null;
  const stage = progressStages.find((candidate) => candidate === value.stage);
  const startedAt = utcEpoch(value.started_at);
  const deadlineAt = utcEpoch(value.deadline_at);
  const updatedAt = utcEpoch(value.updated_at);
  const itemIndex = optionalCount(value, "item_index");
  const itemBytes = optionalCount(value, "item_bytes");
  const transferredBytes = optionalCount(value, "transferred_bytes");
  const transferConfirmedBytes = optionalCount(value, "transfer_confirmed_bytes");
  const bytesPerSecond = optionalCount(value, "bytes_per_second");
  const sshConnectMs = optionalCount(value, "ssh_connect_ms");
  const issue = value.network_issue;
  const networkIssue = issue === undefined || issue === null
    ? null
    : networkIssues.find((candidate) => candidate === issue);
  if (stage === undefined || startedAt === null || deadlineAt === null || updatedAt === null ||
    deadlineAt <= startedAt || updatedAt < startedAt || itemIndex === undefined || itemIndex === 0 ||
    itemBytes === undefined || transferredBytes === undefined || transferConfirmedBytes === undefined ||
    bytesPerSecond === undefined || sshConnectMs === undefined || networkIssue === undefined ||
    (itemBytes !== null && transferredBytes !== null && transferredBytes > itemBytes)) {
    return null;
  }
  // The additions are each optional: a malformed one is dropped alone and never invents a value.
  const heartbeatAt = value.heartbeat_at === undefined || value.heartbeat_at === null ? null : utcEpoch(value.heartbeat_at);
  const verifiedBytes = optionalCount(value, "verified_bytes") ?? null;
  const checks = optionalCount(value, "checks") ?? null;
  const operation = operations.find((candidate) => candidate === value.operation) ?? null;
  const attemptId = isOpaqueId(value.attempt_id) ? value.attempt_id : null;
  return {
    attemptId, stage, startedAt, deadlineAt, updatedAt, itemIndex, itemBytes, transferredBytes,
    ...(transferConfirmedBytes !== null ? { transferConfirmedBytes } : {}),
    bytesPerSecond, sshConnectMs,
    networkIssue, heartbeatAt, verifiedBytes, operation, checks, events: mapStageEvents(value.events),
  };
}

/** Stage entries in the order observed; anything malformed drops the whole list rather than showing a partial log. */
function mapStageEvents(value: unknown): GuidedStageEvent[] {
  if (!Array.isArray(value) || value.length > MAX_STAGE_EVENTS) return [];
  const events: GuidedStageEvent[] = [];
  for (const entry of value) {
    if (!isRawObject(entry)) return [];
    const stage = progressStages.find((candidate) => candidate === entry.stage);
    const at = utcEpoch(entry.at);
    if (stage === undefined || at === null) return [];
    events.push({ stage, at });
  }
  return events;
}

/** Printable single-line text from the server, bounded; never a control character or lone surrogate. */
function isLabel(value: unknown, maxBytes = MAX_LABEL_BYTES): value is string {
  return typeof value === "string" && value.length > 0 && isWellFormedText(value) && !/\p{Cc}/u.test(value) &&
    utf8.encode(value).byteLength <= maxBytes;
}

function isPort(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 1 && value <= 65_535;
}

function mapList<T>(value: unknown, map: (entry: unknown) => T | null): T[] | null {
  if (value === undefined || value === null) return [];
  if (!Array.isArray(value) || value.length > MAX_SERVICE_PARTS) return null;
  const items: T[] = [];
  for (const entry of value) {
    const item = map(entry);
    if (item === null) return null;
    items.push(item);
  }
  return items;
}

function mapPort(value: unknown): GuidedPortBinding | null {
  if (!isRawObject(value) || !isPort(value.host_port) || !isPort(value.container_port)) return null;
  const hostIp = value.host_ip;
  if (hostIp !== undefined && hostIp !== null && !(typeof hostIp === "string" && /^[0-9A-Fa-f:.]{1,45}$/.test(hostIp))) {
    return null;
  }
  return { hostPort: value.host_port, containerPort: value.container_port, hostIp: typeof hostIp === "string" ? hostIp : null };
}

const MAX_MOUNT_BYTES = 4096;

function mapMount(value: unknown): GuidedMount | null {
  return isRawObject(value) && isLabel(value.source, MAX_MOUNT_BYTES) && isLabel(value.target, MAX_MOUNT_BYTES)
    ? { source: value.source, target: value.target }
    : null;
}

function mapService(value: unknown): GuidedService | null {
  if (!isRawObject(value) || !(typeof value.name === "string" && /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/.test(value.name)) ||
    !(typeof value.container_id === "string" && /^[0-9a-f]{12,64}$/.test(value.container_id))) {
    return null;
  }
  const { image, restart } = value;
  if ((image !== undefined && image !== null && !isLabel(image)) ||
    (restart !== undefined && restart !== null && !(typeof restart === "string" && /^[a-z-]{1,32}(?::\d{1,4})?$/.test(restart)))) {
    return null;
  }
  const ports = mapList(value.ports, mapPort);
  const mounts = mapList(value.mounts, mapMount);
  if (ports === null || mounts === null) return null;
  return {
    name: value.name, containerId: value.container_id, image: typeof image === "string" ? image : null, ports,
    restart: typeof restart === "string" ? restart : null, mounts,
  };
}

/** Display-only management detail; malformed parts make it absent instead of partially shown. */
function mapManagement(value: RawObject): GuidedManagementInfo | null {
  const kind = value.management;
  const project = value.project_name;
  const services = value.services;
  if (kind === undefined && project === undefined && services === undefined) return null;
  const management = kind === undefined || kind === null ? null : managementKinds.find((candidate) => candidate === kind);
  if (management === undefined ||
    (project !== undefined && project !== null && !(typeof project === "string" && /^[a-z0-9][a-z0-9_-]{0,127}$/.test(project)))) {
    return null;
  }
  if (services !== undefined && services !== null && (!Array.isArray(services) || services.length > MAX_SERVICES)) return null;
  const mapped: GuidedService[] = [];
  for (const entry of Array.isArray(services) ? services : []) {
    const service = mapService(entry);
    if (service === null) return null;
    mapped.push(service);
  }
  return { management, projectName: typeof project === "string" ? project : null, services: mapped };
}

function mapCheckResult(value: unknown): GuidedCheckResult | null {
  if (!isRawObject(value)) return null;
  const checkedAt = utcEpoch(value.checked_at);
  const status = checkStatuses.find((candidate) => candidate === value.status);
  return checkedAt === null || status === undefined ? null : { checkedAt, status };
}

export function mapGuidedRecheck(value: unknown): RecoveryProduct<GuidedCheckResult> {
  if (!isV1(value, recheckKeys)) return unavailable();
  const result = mapCheckResult(value);
  return result === null ? unavailable() : available(result);
}

function assertGuidedCall(condition: boolean): void {
  if (!condition) throw new Error("invalid guided recovery request");
}

function sourceBody(input: GuidedSourceInput): RawObject {
  const entryIds = input.entryIds;
  assertGuidedCall(isOpaqueId(input.repositoryId) && isOpaqueId(input.recoveryPointId) &&
    isOpaqueId(input.catalogGenerationId) && (entryIds === undefined || (
      entryIds.length > 0 && entryIds.length <= MAX_ENTRY_IDS && entryIds.every((id) => /^[0-9a-f]{64}$/.test(id)) &&
      new Set(entryIds).size === entryIds.length)));
  const body: RawObject = {
    schema_version: 1,
    repository_id: input.repositoryId,
    recovery_point_id: input.recoveryPointId,
    catalog_generation_id: input.catalogGenerationId,
  };
  if (entryIds !== undefined) body.entry_ids = [...entryIds];
  return body;
}

function intentBody(input: GuidedIntentInput): RawObject {
  const { management, databaseScope } = input;
  const validDatabaseScope = databaseScope === undefined ||
    (databaseScopes.includes(databaseScope) && input.startAfterRestore && management === "compose") ||
    (databaseScope === "cluster" && !input.startAfterRestore && management === undefined);
  assertGuidedCall(isOpaqueId(input.planId) && isPlanRevision(input.expectedPlanRevision) &&
    isOpaqueId(input.preflightId) && isGuidedDestination(input.destination) &&
    typeof input.startAfterRestore === "boolean" && isIdempotencyKey(input.idempotencyKey) &&
    (management === undefined || management === "engine" || (management === "compose" && input.startAfterRestore)) &&
    validDatabaseScope);
  return {
    schema_version: 1,
    expected_plan_revision: input.expectedPlanRevision,
    preflight_id: input.preflightId,
    destination: input.destination,
    start_after_restore: input.startAfterRestore,
    ...(management !== undefined ? { management } : {}),
    ...(databaseScope !== undefined ? { database_scope: databaseScope } : {}),
  };
}

export function mapGuidedLaunchOptions(value: unknown): RecoveryProduct<GuidedLaunchOptions> {
  if (!isV1(value, launchOptionKeys, ["schema_version", "status"])) return unavailable();
  const hasMethod = Object.hasOwn(value, "method");
  switch (value.status) {
    case "supported":
      if (value.method === "docker_compose" || value.method === "postgres_cluster") {
        return available({ status: "supported", method: value.method });
      }
      return unavailable();
    case "unsupported":
      if (!hasMethod) return available({ status: "unsupported", method: null });
      return value.method === "docker_compose"
        ? available({ status: "unsupported", method: "docker_compose" })
        : unavailable();
    case "unrecognized":
      return hasMethod ? unavailable() : available({ status: "unrecognized" });
    default:
      return unavailable();
  }
}

function mapGuidedPlan(value: unknown, input: CreateGuidedPlanInput): RecoveryProduct<RecoveryPlan> {
  const product = mapRecoveryPlanProduct(value);
  if (product.status !== "available") return product;
  const plan = product.value;
  // A plan by path carries a server-issued opaque root; only a registered root can be compared.
  return plan.repositoryId === input.repositoryId && plan.recoveryPointId === input.recoveryPointId &&
    plan.targetNodeId === input.targetNodeId &&
    (input.targetRootId === undefined || plan.targetRootId === input.targetRootId) &&
    (input.databaseTarget === undefined || (input.entryIds === undefined && input.targetRootId === undefined)) &&
    sameDatabaseTarget(plan.databaseTarget, input.databaseTarget) &&
    (input.databaseTarget === undefined
      ? plan.absoluteDestination === undefined
      : plan.absoluteDestination === input.absoluteDestination) &&
    plan.targetMode === "isolated" && plan.conflictPolicy === "fail_on_conflict"
    ? product
    : unavailable();
}

/**
 * The closed v1 scan-pending product, else the guided plan. A plan never carries `status`, so anything
 * claiming `scan_pending` that is not exactly the closed product is malformed, never a plan.
 */
export function mapGuidedPlanCreation(value: unknown, input: CreateGuidedPlanInput): GuidedPlanCreation {
  if (!isRawObject(value) || value.status !== "scan_pending") return mapGuidedPlan(value, input);
  const seconds = value.poll_after_seconds;
  return isV1(value, scanPendingKeys) && typeof seconds === "number" && Number.isInteger(seconds) &&
    seconds >= 1 && seconds <= MAX_SCAN_POLL_SECONDS
    ? { status: "scan_pending", pollAfterSeconds: seconds }
    : unavailable();
}

export function mapGuidedIntent(value: unknown): RecoveryProduct<GuidedIntent> {
  if (!isV1(value, intentKeys) || !isDigest(value.intent_digest)) return unavailable();
  return available({ intentDigest: value.intent_digest });
}

export function mapGuidedStartReceipt(value: unknown, planId: string): RecoveryProduct<GuidedStartReceipt> {
  if (!isV1(value, startKeys) || value.plan_id !== planId || !isOpaqueId(value.job_id) ||
    typeof value.replay !== "boolean") {
    return unavailable();
  }
  return available({ planId, jobId: value.job_id, replay: value.replay });
}

const preflightStatusRequiredKeys = [
  "schema_version", "plan_id", "plan_revision", "status", "remaining_ms",
] as const;
const preflightReadyRequiredKeys = [...preflightStatusRequiredKeys, "preflight_id"] as const;
const preflightSplitKeys = ["database_target_node_id", "database_absolute_destination", "absolute_destination"] as const;
const preflightStatusKeys = new Set([...preflightStatusRequiredKeys, ...preflightSplitKeys]);
const readyKeys = new Set([...preflightReadyRequiredKeys, ...preflightSplitKeys]);

/** Charge transit time against the remaining window. Never give a recovered snapshot a new TTL. */
export async function readGuidedPreflight(token: string, plan: RecoveryPlan, signal: AbortSignal) {
  assertGuidedCall(isOpaqueId(plan.id) && isPlanRevision(plan.revision));
  const started = Date.now();
  const data = await request<unknown>(`/recovery-plans/${plan.id}/guided-preflight`, { method: "GET", token, signal });
  if (!isRawObject(data) ||
      !isV1(
        data,
        data.status === "ready" ? readyKeys : preflightStatusKeys,
        data.status === "ready" ? preflightReadyRequiredKeys : preflightStatusRequiredKeys,
      ) ||
      data.plan_id !== plan.id || data.plan_revision !== plan.revision ||
      plan.targetMode !== "isolated" || plan.conflictPolicy !== "fail_on_conflict" ||
      (plan.state !== "draft" && plan.state !== "preflight_ready") ||
      typeof data.remaining_ms !== "number" || !Number.isSafeInteger(data.remaining_ms) || data.remaining_ms < 0) return null;
  const databaseTarget = mapDatabaseTargetPair(data, plan.targetNodeId);
  const absoluteDestination = databaseTarget === undefined
    ? undefined
    : mapSplitAbsoluteDestination(data, databaseTarget);
  if (databaseTarget === undefined || absoluteDestination === undefined ||
      !sameDatabaseTarget(databaseTarget ?? undefined, plan.databaseTarget) ||
      (absoluteDestination ?? undefined) !== plan.absoluteDestination) {
    return null;
  }
  if (data.status === "expired") return data.remaining_ms === 0 ? { status: "expired" as const } : null;
  if (data.remaining_ms === 0) return null;
  const validUntil = started + data.remaining_ms;
  if (validUntil <= Date.now()) return { status: "expired" as const };
  if (plan.state === "draft") return data.status === "draft" ? { status: "draft" as const, validUntil } : null;
  if (data.status === "blocked") return { status: "blocked" as const };
  if (data.status !== "ready" || plan.securityDecision === "block" || !isOpaqueId(data.preflight_id)) return null;
  return { status: "ready" as const, validUntil, preflightId: data.preflight_id };
}

export function mapGuidedJobLookup(value: unknown, planId: string): RecoveryProduct<GuidedJobLookup> {
  if (!isV1(value, jobLookupKeys) || value.plan_id !== planId ||
    (value.job_id !== null && !isOpaqueId(value.job_id))) {
    return unavailable();
  }
  return available({ planId, jobId: value.job_id });
}

export function mapGuidedDelivery(value: unknown, jobId: string): RecoveryProduct<GuidedDelivery> {
  if (!isV1(value, deliveryKeys, deliveryRequiredKeys) || value.job_id !== jobId) return unavailable();
  const phase = deliveryPhases.find((candidate) => candidate === value.phase);
  const { files_published: filesPublished, start_requested: startRequested, destination } = value;
  const hasFailureCode = Object.hasOwn(value, "failure_code");
  const hasAbsolute = Object.hasOwn(value, "absolute_destination");
  if (phase === undefined || typeof filesPublished !== "boolean" || typeof startRequested !== "boolean" ||
    !isGuidedDestination(destination) || (hasFailureCode && !isFailureCode(value.failure_code)) ||
    (hasAbsolute && (!isGuidedAbsoluteDestination(value.absolute_destination) ||
      guidedAbsoluteLeaf(value.absolute_destination) !== destination))) {
    return unavailable();
  }
  const terminalFailure = phase === "failed" || phase === "unknown";
  // Settlement evidence decides which step shows done or stopped, so a malformed value rejects the product.
  const hasFinished = Object.hasOwn(value, "finished_at") && value.finished_at !== null;
  const finishedAt = hasFinished ? utcEpoch(value.finished_at) : null;
  const rawStopped = value.stopped_stage;
  const stoppedStage = rawStopped === undefined || rawStopped === null
    ? null
    : progressStages.find((candidate) => candidate === rawStopped);
  const rawStarted = value.app_started;
  if ((hasFinished && finishedAt === null) || stoppedStage === undefined ||
    (rawStarted !== undefined && rawStarted !== null && typeof rawStarted !== "boolean")) {
    return unavailable();
  }
  const appStarted = typeof rawStarted === "boolean" ? rawStarted : null;
  const hasDatabaseStatus = Object.hasOwn(value, "database_status");
  const databaseStatus = hasDatabaseStatus
    ? databaseStatuses.find((candidate) => candidate === value.database_status)
    : null;
  const hasBusinessStatus = Object.hasOwn(value, "business_status");
  if (hasDatabaseStatus && databaseStatus === undefined) return unavailable();
  if (Object.hasOwn(value, "database_reason") && value.database_reason !== "pg_role_blocked") return unavailable();
  let databaseContainerIds: string[] = [];
  if (Object.hasOwn(value, "database_container_ids")) {
    const rawIds = value.database_container_ids;
    if (!Array.isArray(rawIds) || rawIds.length > MAX_DATABASE_CONTAINER_IDS || !rawIds.every((id) => isDigest(id)) ||
      new Set(rawIds).size !== rawIds.length) {
      return unavailable();
    }
    databaseContainerIds = [...rawIds];
  }
  if (hasBusinessStatus && value.business_status !== "unverified") return unavailable();
  const presentSplitKeys = splitDeliveryKeys.filter((key) => Object.hasOwn(value, key)).length;
  if (presentSplitKeys !== 0 && presentSplitKeys !== splitDeliveryKeys.length) return unavailable();
  const isSplit = presentSplitKeys === splitDeliveryKeys.length;
  const hasFidelityLimited = Object.hasOwn(value, "fidelity_limited");
  if (hasFidelityLimited && typeof value.fidelity_limited !== "boolean") return unavailable();
  const fidelityLimited = hasFidelityLimited ? value.fidelity_limited === true : (isSplit ? null : false);
  let databaseTarget: RecoveryDatabaseTarget | null = null;
  let databaseFilesPublished = false;
  let databasePhase: GuidedDeliveryPhase | null = null;
  let databaseConnectionVerified = false;
  if (isSplit) {
    const mappedTarget = mapDatabaseTargetPair(value);
    const mappedPhase = deliveryPhases.find((candidate) => candidate === value.database_phase);
    if (
      mappedTarget === null ||
      mappedTarget === undefined ||
      typeof value.database_files_published !== "boolean" ||
      mappedPhase === undefined ||
      typeof value.database_connection_verified !== "boolean"
    ) {
      return unavailable();
    }
    databaseTarget = mappedTarget;
    databaseFilesPublished = value.database_files_published;
    databasePhase = mappedPhase;
    databaseConnectionVerified = value.database_connection_verified;
  }
  const guidedReadiness = mapGuidedReadiness(value.guided_readiness);
  const rawRecheck = value.recheck_available;
  if (guidedReadiness === undefined || (rawRecheck !== undefined && typeof rawRecheck !== "boolean")) return unavailable();
  const baseCoherent =
    (terminalFailure || !hasFailureCode) &&
    (phase !== "awaiting_files" && phase !== "publishing" || !filesPublished) &&
    (phase !== "published" && phase !== "starting" && phase !== "checking" && phase !== "succeeded" ||
      filesPublished) &&
    (phase !== "starting" && phase !== "checking" || startRequested) &&
    // Readiness applies only to a finished restore whose files were delivered for a requested start.
    (guidedReadiness === null || (startRequested && filesPublished && (phase === "succeeded" || phase === "failed")));
  const sideCoherent = isSplit
    ? (databasePhase !== "awaiting_files" && databasePhase !== "publishing" || !databaseFilesPublished) &&
      (databasePhase !== "published" && databasePhase !== "starting" && databasePhase !== "checking" &&
        databasePhase !== "succeeded" || databaseFilesPublished) &&
      (databaseStatus !== "imported" || databaseFilesPublished) &&
      (databaseContainerIds.length === 0 || (databaseFilesPublished && databaseStatus === "imported")) &&
      (databasePhase !== "succeeded" || (databaseFilesPublished && databaseStatus === "imported")) &&
      (!databaseConnectionVerified || (databaseFilesPublished && databaseStatus === "imported")) &&
      (phase !== "succeeded" || (databaseFilesPublished && databaseStatus === "imported" &&
        databaseConnectionVerified && databasePhase === "succeeded")) &&
      // A split app start requires verified connectivity to the imported database target.
      (appStarted !== true || (startRequested && filesPublished && databaseFilesPublished &&
        databaseStatus === "imported" && databaseConnectionVerified)) &&
      (fidelityLimited !== true || filesPublished || databaseFilesPublished)
    : (databaseStatus !== "imported" || filesPublished) &&
      (databaseContainerIds.length === 0 || (filesPublished && databaseStatus === "imported")) &&
      (fidelityLimited !== true || filesPublished) &&
      // A start receipt exists only for a requested start of delivered files.
      (appStarted !== true || (startRequested && filesPublished));
  if (!baseCoherent || !sideCoherent) return unavailable();
  return available({
    jobId,
    phase,
    filesPublished,
    ...(databaseTarget !== null && databasePhase !== null ? {
      databaseTarget,
      databaseFilesPublished,
      databasePhase,
      databaseConnectionVerified,
    } : {}),
    databaseStatus: databaseStatus ?? null,
    ...(value.database_reason === "pg_role_blocked" ? { databaseReason: value.database_reason } : {}),
    ...(databaseContainerIds.length > 0 ? { databaseContainerIds } : {}),
    businessStatus: "unverified",
    fidelityLimited,
    startRequested,
    destination,
    absoluteDestination: typeof value.absolute_destination === "string" ? value.absolute_destination : null,
    failureCode: typeof value.failure_code === "string" ? value.failure_code : null,
    progress: Object.hasOwn(value, "progress") ? mapGuidedDeliveryProgress(value.progress) : null,
    finishedAt,
    stoppedStage,
    appStarted,
    management: mapManagement(value),
    lastCheck: mapCheckResult(value.last_check),
    guidedReadiness,
    recheckAvailable: rawRecheck === true,
  });
}

export interface GuidedRecoveryApi {
  getLaunchOptions(token: string, input: GuidedSourceInput): Promise<RecoveryProduct<GuidedLaunchOptions>>;
  /**
   * Returns the created (or idempotently replayed) isolated, fail-on-conflict plan for the requested source and
   * target, or `scan_pending` while the selection's malware scan runs. Never infer pending from an error status.
   */
  createPlan(token: string, input: CreateGuidedPlanInput): Promise<GuidedPlanCreation>;
  requestIntent(token: string, input: GuidedIntentInput): Promise<RecoveryProduct<GuidedIntent>>;
  /** `unavailable` means the Start outcome is unknown; resolve it with `getGuidedJob`, never by resending. */
  start(token: string, input: GuidedStartInput): Promise<RecoveryProduct<GuidedStartReceipt>>;
  getGuidedJob(token: string, planId: string, signal?: AbortSignal): Promise<RecoveryProduct<GuidedJobLookup>>;
  getDelivery(token: string, jobId: string, signal?: AbortSignal): Promise<RecoveryProduct<GuidedDelivery>>;
  /**
   * Asks the server to check a finished, started app's readiness once more. Read-only on the target and never
   * changes the job's outcome; `unavailable` means the answer could not be confirmed. Never retried here.
   */
  recheck(token: string, jobId: string, signal?: AbortSignal): Promise<RecoveryProduct<GuidedCheckResult>>;
}

/** Guided restore client. Load it only from the recovery route; it is not part of the startup `apiClient`. */
export function createGuidedRecoveryApi(requester: GuidedRequester = coreGuidedRequester): GuidedRecoveryApi {
  return {
    async getLaunchOptions(token, input) {
      const body = sourceBody(input);
      return mapGuidedLaunchOptions(await requester("/recovery-plans/guided/launch-options", {
        method: "POST", token, signal: input.signal, body,
      }));
    },
    async createPlan(token, input) {
      const body = sourceBody(input);
      const byRoot = input.targetRootId !== undefined;
      const dbTarget = input.databaseTarget;
      assertGuidedCall(Number.isSafeInteger(input.targetNodeId) && input.targetNodeId > 0 &&
        byRoot === (input.absoluteDestination === undefined) &&
        (byRoot ? isRootId(input.targetRootId) : isGuidedAbsoluteDestination(input.absoluteDestination)) &&
        isIdempotencyKey(input.idempotencyKey) &&
        (dbTarget === undefined || (
          input.entryIds === undefined &&
          !byRoot &&
          typeof dbTarget === "object" &&
          dbTarget !== null &&
          Number.isSafeInteger(dbTarget.targetNodeId) &&
          dbTarget.targetNodeId > 0 &&
          dbTarget.targetNodeId !== input.targetNodeId &&
          isGuidedAbsoluteDestination(dbTarget.absoluteDestination)
        )));
      return mapGuidedPlanCreation(await requester("/recovery-plans/guided", {
        method: "POST", token, idempotencyKey: input.idempotencyKey, signal: input.signal,
        body: {
          ...body,
          target_node_id: input.targetNodeId,
          ...(byRoot ? { target_root_id: input.targetRootId } : { absolute_destination: input.absoluteDestination }),
          ...(dbTarget !== undefined ? {
            database_target: {
              target_node_id: dbTarget.targetNodeId,
              absolute_destination: dbTarget.absoluteDestination,
            },
          } : {}),
        },
      }), input);
    },
    async requestIntent(token, input) {
      const body = intentBody(input);
      return mapGuidedIntent(await requester(`/recovery-plans/${input.planId}/guided-intent`, {
        method: "POST", token, idempotencyKey: input.idempotencyKey, signal: input.signal, body,
      }));
    },
    async start(token, input) {
      const body = intentBody(input);
      assertGuidedCall(isProof(input.proof));
      return mapGuidedStartReceipt(await requester(`/recovery-plans/${input.planId}/guided-start`, {
        method: "POST", token, idempotencyKey: input.idempotencyKey, stepUpProof: input.proof,
        signal: input.signal, body,
        ...(input.sessionExpiryReturn ? { sessionExpiryReturn: input.sessionExpiryReturn } : {}),
      }), input.planId);
    },
    async getGuidedJob(token, planId, signal) {
      assertGuidedCall(isOpaqueId(planId));
      return mapGuidedJobLookup(await requester(`/recovery-plans/${planId}/guided-job`, { token, signal }), planId);
    },
    async getDelivery(token, jobId, signal) {
      assertGuidedCall(isOpaqueId(jobId));
      return mapGuidedDelivery(await requester(`/recovery-jobs/${jobId}/delivery`, { token, signal }), jobId);
    },
    async recheck(token, jobId, signal) {
      assertGuidedCall(isOpaqueId(jobId));
      return mapGuidedRecheck(await requester(`/recovery-jobs/${jobId}/recheck`, {
        method: "POST", token, signal, body: {},
      }));
    },
  };
}
