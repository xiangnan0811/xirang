import type {
  ResticExecutorSettings,
  LogEvent,
  NewTaskInput,
  UpdateTaskInput,
  RcloneExecutorSettings,
  TaskExecutorSecretsConfigured,
  TaskExecutorSettings,
  RcloneCostClass,
  RcloneEncryptionProfile,
  RcloneHashFidelity,
  RcloneKmsKeyStatus,
  RclonePublicationMode,
  RclonePublicationReasonCode,
  RclonePublicationState,
  RclonePublicationSummary,
  RcloneRollbackCapability,
  RcloneConsistencyClass,
  RsyncPublicationMode,
  RsyncPublicationReasonCode,
  RsyncPublicationState,
  RsyncPublicationSummary,
  TaskRecord,
  TaskStatus,
} from "@/types/domain";
import i18n from "@/i18n";
import { ApiError, extractErrorCode, formatTime, request, type PaginatedEnvelope, unwrapPaginated } from "./core";
import { nullableFiniteNumber } from "./number-utils";
import type * as TaskResponseMappers from "./task-response-mappers";
import type { TaskLogResponse } from "./task-response-mappers";
import { mapBackupSourcesConfig, wireBackupSourcesConfig } from "./backup-sources";

export type TaskResponse = {
  id: number;
  name: string;
  status: string;
  command?: string;
  rsync_source?: string;
  rsync_target?: string;
  executor_type?: string;
  revision?: string;
  executor_settings?: unknown;
  executor_secrets_configured?: unknown;
  backup_sources?: unknown;
  cron_spec?: string;
  policy_revision?: string;
  policy_id?: number | null;
  depends_on_task_id?: number | null;
  retry_count?: number;
  last_error?: string;
  node_id?: number;
  node?: {
    id?: number;
    name?: string;
    host?: string;
  };
  policy?: {
    id?: number;
    name?: string;
    enabled?: boolean;
  };
  last_run_at?: string | null;
  last_finished_at?: string | null;
  last_finished_run_id?: number;
  last_finished_status?: string;
  active_run_status?: string;
  active_started_at?: string | null;
  database_repair?: { state?: string; ready_at?: string; last_finished_relation?: string } | null;
  last_duration_ms?: number | null;
  next_run_at?: string | null;
  created_at?: string;
  updated_at?: string;
  source?: string;
  verify_status?: string;
  enabled?: boolean;
  skip_next?: boolean;
  has_active_run?: boolean;
  has_queued_execution?: boolean;
  archived_at?: string | null;
  progress?: number;
  rsync_publication?: RawRsyncPublicationSummary;
  rclone_publication?: RawRclonePublicationSummary;
};

export type RawRsyncPublicationSummary = {
  mode?: unknown;
  state?: unknown;
  reason_code?: unknown;
  capability_revision?: unknown;
  task_revision?: unknown;
  seed_full_copy_required?: unknown;
  local_versioning_supported?: unknown;
  remote_versioning_supported?: unknown;
  preview_recovery_point_id?: unknown;
  preview_browse_state?: unknown;
};


export type RawRclonePublicationSummary = {
  mode?: unknown;
  state?: unknown;
  reason_code?: unknown;
  task_revision?: unknown;
  binding_revision?: unknown;
  capability_revision?: unknown;
  consistency_class?: unknown;
  hash_fidelity?: unknown;
  estimated_read_bytes?: unknown;
  api_cost_class?: unknown;
  storage_cost_class?: unknown;
  egress_cost_class?: unknown;
  credential_expires_at?: unknown;
  encryption_profile?: unknown;
  kms_key_status?: unknown;
  kms_read_key_count?: unknown;
  rollback_locator_present?: unknown;
  rollback_capability?: unknown;
};




function mapTaskStatus(raw: string): TaskStatus {
  switch (raw) {
    case "running":
    case "pending":
    case "failed":
    case "success":
    case "retrying":
    case "canceled":
    case "warning":
    case "skipped":
      return raw;
    default:
      return "pending";
  }
}

function mapVerifyStatus(raw?: string): TaskRecord["verifyStatus"] {
  switch (raw) {
    case "passed":
    case "warning":
    case "failed":
      return raw;
    default:
      return "none";
  }
}

function mapTaskExecutor(raw?: string): TaskRecord["executorType"] {
  switch (raw) {
    case undefined:
    case "":        return "rsync";
    case "rsync":   return "rsync";
    case "command": return "command";
    case "restic":  return "restic";
    case "rclone":  return "rclone";
    case "composed": return "composed";
    default:        return undefined;
  }
}

export function mapRsyncPublicationMode(raw: unknown): RsyncPublicationMode | undefined {
  switch (raw) {
    case "legacy_mutable":
    case "versioned_hardlink":
    case "versioned_full_copy":
      return raw;
    default:
      return undefined;
  }
}

export function mapRsyncPublicationState(raw: unknown): RsyncPublicationState | undefined {
  switch (raw) {
    case "legacy":
    case "preflight_required":
    case "ready":
    case "preparing":
    case "verifying":
    case "committed":
    case "failed":
    case "blocked":
    case "rollback_prepared":
      return raw;
    default:
      return undefined;
  }
}

export function mapRsyncPublicationReasonCode(raw: unknown): RsyncPublicationReasonCode | undefined {
  switch (raw) {
    case "legacy":
    case "preflight_required":
    case "ready":
    case "preflight_expired":
    case "task_revision_changed":
    case "preflight_mismatch":
    case "root_drift":
    case "unsupported":
    case "admission_blocked":
    case "rollback_prepared":
      return raw;
    default:
      return undefined;
  }
}


export function safePositiveInteger(raw: unknown, fallback: number): number {
  const value = typeof raw === "number" ? raw : Number(raw);
  return Number.isSafeInteger(value) && value > 0 ? value : fallback;
}

function safeTaskRevision(raw: unknown): string {
  return typeof raw === "string" && /^[1-9]\d*$/.test(raw) ? raw : "";
}

function mapResticExecutorSettings(raw: unknown): ResticExecutorSettings {
  if (!raw || typeof raw !== "object") {
    return { excludePatterns: [], repositoryVersion: null };
  }
  const patterns = "exclude_patterns" in raw && Array.isArray(raw.exclude_patterns)
    ? raw.exclude_patterns.filter((item): item is string => typeof item === "string")
    : [];
  const version = "repository_version" in raw ? raw.repository_version : null;
  return {
    excludePatterns: patterns,
    repositoryVersion: version === 1 || version === 2 ? version : null,
  };
}

function mapRcloneExecutorSettings(raw: unknown): RcloneExecutorSettings {
  if (!raw || typeof raw !== "object") {
    return { bandwidthLimit: "", transfers: 0 };
  }
  const transfers = "transfers" in raw && typeof raw.transfers === "number" && Number.isInteger(raw.transfers)
    ? raw.transfers
    : 0;
  return {
    bandwidthLimit: "bandwidth_limit" in raw && typeof raw.bandwidth_limit === "string" ? raw.bandwidth_limit : "",
    transfers,
  };
}

function mapTaskExecutorSettings(executorType: TaskRecord["executorType"], raw: unknown): TaskExecutorSettings | undefined {
  if (executorType === "restic") {
    return mapResticExecutorSettings(raw);
  }
  if (executorType === "rclone") {
    return mapRcloneExecutorSettings(raw);
  }
  return undefined;
}

function mapExecutorSecretsConfigured(raw: unknown): TaskExecutorSecretsConfigured | undefined {
  if (!raw || typeof raw !== "object" || !("repository_password" in raw)) {
    return undefined;
  }
  return {
    repositoryPassword: raw.repository_password === true,
  };
}
function wireExecutorSettings(settings: NonNullable<UpdateTaskInput["executorSettings"]>): Record<string, unknown> {
  const body: Record<string, unknown> = {};
  if (settings.excludePatterns !== undefined) {
    body.exclude_patterns = settings.excludePatterns;
  }
  if (settings.repositoryVersion !== undefined) {
    body.repository_version = settings.repositoryVersion;
  }
  if (settings.bandwidthLimit !== undefined) {
    body.bandwidth_limit = settings.bandwidthLimit;
  }
  if (settings.transfers !== undefined) {
    body.transfers = settings.transfers;
  }
  return body;
}

function wireTaskUpdateBody(input: UpdateTaskInput): Record<string, unknown> {
  const body: Record<string, unknown> = {
    expected_revision: input.expectedRevision,
  };
  if (input.name !== undefined) body.name = input.name;
  if (input.nodeId !== undefined) body.node_id = input.nodeId;
  if (input.policyId !== undefined) body.policy_id = input.policyId;
  if (input.dependsOnTaskId !== undefined) body.depends_on_task_id = input.dependsOnTaskId;
  if (input.command !== undefined) body.command = input.command;
  if (input.rsyncSource !== undefined) body.rsync_source = input.rsyncSource;
  if (input.rsyncTarget !== undefined) body.rsync_target = input.rsyncTarget;
  if (input.executorType !== undefined) body.executor_type = input.executorType;
  if (input.cronSpec !== undefined) body.cron_spec = input.cronSpec;
  if (input.executorSettings !== undefined) {
    body.executor_settings = wireExecutorSettings(input.executorSettings);
  }
  if (input.executorSecrets !== undefined) {
    const secrets: Record<string, unknown> = {};
    if (input.executorSecrets.repositoryPassword !== undefined) {
      secrets.repository_password = input.executorSecrets.repositoryPassword;
    }
    body.executor_secrets = secrets;
  }
  if (input.backupSources !== undefined) {
    body.backup_sources = wireBackupSourcesConfig(input.backupSources);
  }
  return body;
}


function blockedRsyncPublicationSummary(): RsyncPublicationSummary {
  return {
    mode: "legacy_mutable",
    state: "blocked",
    reasonCode: "unsupported",
    capabilityRevision: 1,
    taskRevision: "",
    seedFullCopyRequired: false,
  };
}

function legacyRsyncPublicationSummary(): RsyncPublicationSummary {
  return {
    mode: "legacy_mutable",
    state: "legacy",
    reasonCode: "legacy",
    capabilityRevision: 1,
    taskRevision: "",
    seedFullCopyRequired: false,
  };
}

const OPAQUE_POINT_ID_PATTERN = /^[0-9a-f]{32}$/;

function mapRsyncPreviewBrowseState(raw: unknown): RsyncPublicationSummary["previewBrowseState"] {
  return raw === "browsable" || raw === "indexing" ? raw : undefined;
}

export function mapRsyncPublicationSummary(raw: unknown, fallbackToLegacy = false): RsyncPublicationSummary {
  if (!raw || typeof raw !== "object") {
    return fallbackToLegacy ? legacyRsyncPublicationSummary() : blockedRsyncPublicationSummary();
  }
  const source = raw as RawRsyncPublicationSummary;
  const mode = mapRsyncPublicationMode(source.mode);
  const state = mapRsyncPublicationState(source.state);
  const reasonCode = mapRsyncPublicationReasonCode(source.reason_code);
  if (!mode || !state || !reasonCode) {
    return blockedRsyncPublicationSummary();
  }
  const rawPreviewBrowseState = mapRsyncPreviewBrowseState(source.preview_browse_state);
  const rawPreviewPointId = typeof source.preview_recovery_point_id === "string"
    ? source.preview_recovery_point_id.trim()
    : undefined;
  const hasValidPreviewPointId = rawPreviewPointId !== undefined && OPAQUE_POINT_ID_PATTERN.test(rawPreviewPointId);
  const previewRecoveryPointId = hasValidPreviewPointId && rawPreviewBrowseState !== undefined
    ? rawPreviewPointId
    : undefined;
  const previewBrowseState = previewRecoveryPointId !== undefined ? rawPreviewBrowseState : undefined;
  const {
    local_versioning_supported: localVersioningSupported,
    remote_versioning_supported: remoteVersioningSupported,
  } = source;
  return {
    mode,
    state,
    reasonCode,
    capabilityRevision: safePositiveInteger(source.capability_revision, 1),
    taskRevision: safeTaskRevision(source.task_revision),
    seedFullCopyRequired: source.seed_full_copy_required === true,
    ...(typeof localVersioningSupported === "boolean" ? { localVersioningSupported } : {}),
    ...(typeof remoteVersioningSupported === "boolean" ? { remoteVersioningSupported } : {}),
    ...(previewRecoveryPointId !== undefined ? { previewRecoveryPointId } : {}),
    ...(previewBrowseState !== undefined ? { previewBrowseState } : {}),
  };
}


function mapRclonePublicationMode(raw: unknown): RclonePublicationMode | undefined {
  switch (raw) {
    case "legacy_mutable":
    case "versioned_prefix":
    case "native_object_versions":
      return raw;
    default:
      return undefined;
  }
}

function mapRclonePublicationState(raw: unknown): RclonePublicationState | undefined {
  switch (raw) {
    case "legacy":
    case "preflight_required":
    case "credential_setup_required":
    case "capability_settling":
    case "ready":
    case "preparing":
    case "verifying":
    case "committed":
    case "degraded":
    case "at_risk":
    case "failed":
    case "blocked":
    case "rollback_prepared":
      return raw;
    default:
      return undefined;
  }
}

function mapRcloneReasonCode(raw: unknown): RclonePublicationReasonCode | undefined {
  switch (raw) {
    case "legacy":
    case "preflight_required":
    case "ready":
    case "credential_setup_required":
    case "capability_settling":
    case "preflight_expired":
    case "task_revision_changed":
    case "binding_revision_changed":
    case "preflight_mismatch":
    case "feature_disabled":
    case "unsupported_profile":
    case "repository_offline":
    case "provider_unavailable":
    case "provider_timeout":
    case "provider_resource_limit":
    case "session_too_short":
    case "versioning_disabled":
    case "lifecycle_conflict":
    case "encryption_unsupported":
    case "kms_key_unavailable":
    case "kms_permission_denied":
    case "kms_key_ring_limit":
    case "identity_mismatch":
    case "credential_invalid":
    case "verification_cost_limit":
    case "source_drift":
    case "external_writer_detected":
    case "unexpected_version":
    case "manifest_mismatch":
    case "marker_mismatch":
    case "admission_blocked":
    case "outcome_unknown":
    case "rollback_prepared":
      return raw;
    default:
      return undefined;
  }
}

function mapRcloneConsistency(raw: unknown): RcloneConsistencyClass | undefined {
  return raw === "not_evaluated" || raw === "observationally_stable" || raw === "provider_strong"
    ? raw
    : undefined;
}

function mapRcloneHashFidelity(raw: unknown): RcloneHashFidelity | undefined {
  return raw === "not_evaluated" || raw === "provider_strong_checksum" || raw === "download_verified_bytes"
    ? raw
    : undefined;
}

function mapRcloneCost(raw: unknown): RcloneCostClass | undefined {
  return raw === "not_evaluated" || raw === "none" || raw === "low" || raw === "moderate" || raw === "high"
    ? raw
    : undefined;
}

function mapRcloneEncryption(raw: unknown): RcloneEncryptionProfile | undefined {
  return raw === "none" || raw === "sse_s3" || raw === "sse_kms_cmk" ? raw : undefined;
}

function mapRcloneKmsStatus(raw: unknown): RcloneKmsKeyStatus | undefined {
  return raw === "not_applicable" || raw === "ready" || raw === "degraded" || raw === "at_risk" || raw === "blocked"
    ? raw
    : undefined;
}

function mapRcloneRollback(raw: unknown): RcloneRollbackCapability | undefined {
  return raw === "clean_available" || raw === "preparation_only" || raw === "prepared" ? raw : undefined;
}

function safeUnsignedDecimal(raw: unknown): string {
  return typeof raw === "string" && /^(0|[1-9]\d*)$/.test(raw) ? raw : "0";
}

export function safeOptionalTimestamp(raw: unknown): string | undefined {
  if (typeof raw !== "string" || raw === "" || !Number.isFinite(Date.parse(raw))) {
    return undefined;
  }
  return raw;
}

export function blockedRclonePublicationSummary(raw?: RawRclonePublicationSummary): RclonePublicationSummary {
  return {
    mode: "native_object_versions",
    state: "blocked",
    reasonCode: "unsupported_profile",
    taskRevision: safeUnsignedDecimal(raw?.task_revision),
    bindingRevision: safeUnsignedDecimal(raw?.binding_revision),
    capabilityRevision: safeUnsignedDecimal(raw?.capability_revision),
    consistencyClass: "not_evaluated",
    hashFidelity: "not_evaluated",
    estimatedReadBytes: safeUnsignedDecimal(raw?.estimated_read_bytes),
    apiCostClass: "high",
    storageCostClass: "high",
    egressCostClass: "high",
    encryptionProfile: "sse_kms_cmk",
    kmsKeyStatus: "blocked",
    kmsReadKeyCount: 0,
    rollbackLocatorPresent: false,
    rollbackCapability: "preparation_only",
  };
}

function legacyRclonePublicationSummary(): RclonePublicationSummary {
  return {
    mode: "legacy_mutable",
    state: "legacy",
    reasonCode: "legacy",
    taskRevision: "0",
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
  };
}

export function mapRclonePublicationSummary(raw: unknown, fallbackToLegacy = false): RclonePublicationSummary {
  if (!raw || typeof raw !== "object") {
    return fallbackToLegacy ? legacyRclonePublicationSummary() : blockedRclonePublicationSummary();
  }
  const source = raw as RawRclonePublicationSummary;
  const mode = mapRclonePublicationMode(source.mode);
  const state = mapRclonePublicationState(source.state);
  const reasonCode = mapRcloneReasonCode(source.reason_code);
  const consistencyClass = mapRcloneConsistency(source.consistency_class);
  const hashFidelity = mapRcloneHashFidelity(source.hash_fidelity);
  const apiCostClass = mapRcloneCost(source.api_cost_class);
  const storageCostClass = mapRcloneCost(source.storage_cost_class);
  const egressCostClass = mapRcloneCost(source.egress_cost_class);
  const encryptionProfile = mapRcloneEncryption(source.encryption_profile);
  const kmsKeyStatus = mapRcloneKmsStatus(source.kms_key_status);
  const rollbackCapability = mapRcloneRollback(source.rollback_capability) ?? "preparation_only";
  const kmsCount = typeof source.kms_read_key_count === "number" && Number.isSafeInteger(source.kms_read_key_count) && source.kms_read_key_count >= 0
    ? source.kms_read_key_count
    : undefined;
  if (!mode || !state || !reasonCode || !consistencyClass || !hashFidelity || !apiCostClass ||
      !storageCostClass || !egressCostClass || !encryptionProfile || !kmsKeyStatus ||
      kmsCount === undefined ||
      (mode === "native_object_versions") === (encryptionProfile === "none") ||
      (encryptionProfile === "sse_kms_cmk"
        ? kmsKeyStatus === "not_applicable"
        : kmsKeyStatus !== "not_applicable" || kmsCount !== 0)) {
    return blockedRclonePublicationSummary(source);
  }
  return {
    mode,
    state,
    reasonCode,
    taskRevision: safeUnsignedDecimal(source.task_revision),
    bindingRevision: safeUnsignedDecimal(source.binding_revision),
    capabilityRevision: safeUnsignedDecimal(source.capability_revision),
    consistencyClass,
    hashFidelity,
    estimatedReadBytes: safeUnsignedDecimal(source.estimated_read_bytes),
    apiCostClass,
    storageCostClass,
    egressCostClass,
    credentialExpiresAt: safeOptionalTimestamp(source.credential_expires_at),
    encryptionProfile,
    kmsKeyStatus,
    kmsReadKeyCount: kmsCount,
    rollbackLocatorPresent: source.rollback_locator_present === true,
    rollbackCapability,
  };
}



/** @internal 仅导出用于测试 */
export function deriveTaskProgress(
  status: TaskStatus,
  _retryCount: number,
  _index: number,
  apiProgress?: number,
): number {
  // 后端返回了进度字段时直接使用（包含 0，表示有活跃 run 但尚无进度样本）
  if (apiProgress != null) return apiProgress;
  if (status === "success" || status === "warning") return 100;
  if (status === "canceled" || status === "pending" || status === "skipped") return 0;
  // running/retrying 无进度数据时显示 0（不再使用虚假值）
  return 0;
}

function optionalFormattedTime(value?: string | null): string | undefined {
  const valid = optionalIsoTime(value);
  return valid ? formatTime(valid) : undefined;
}

const ISO_DATETIME_PATTERN = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(?:Z|([+-])(\d{2}):(\d{2}))$/;

function optionalIsoTime(value?: string | null): string | undefined {
  if (typeof value !== "string") {
    return undefined;
  }
  const trimmed = value.trim();
  const match = ISO_DATETIME_PATTERN.exec(trimmed);
  if (!match) {
    return undefined;
  }
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = Number(match[6]);
  if (month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59) {
    return undefined;
  }
  if (match[7] !== undefined) {
    const offsetHour = Number(match[8]);
    const offsetMinute = Number(match[9]);
    if (offsetHour > 23 || offsetMinute > 59) {
      return undefined;
    }
  }
  const calendarCheck = new Date(Date.UTC(year, month - 1, day));
  if (
    calendarCheck.getUTCFullYear() !== year
    || calendarCheck.getUTCMonth() !== month - 1
    || calendarCheck.getUTCDate() !== day
    || !Number.isFinite(Date.parse(trimmed))
  ) {
    return undefined;
  }
  return trimmed;
}

function deriveActiveProgress(rawProgress: unknown): number | undefined {
  const num = nullableFiniteNumber(rawProgress);
  if (num === null || num < 0 || num > 100) {
    return undefined;
  }
  return num;
}

function optionalDurationMs(value: unknown): number | undefined {
  const num = nullableFiniteNumber(value);
  if (num === null || num < 0) {
    return undefined;
  }
  return Math.round(num);
}

function deriveLastActivityMs(lastFinishedAt?: string | null, lastRunAt?: string | null): number | undefined {
  const validFinishedIso = optionalIsoTime(lastFinishedAt);
  const validRunIso = optionalIsoTime(lastRunAt);
  const finishedMs = validFinishedIso ? Date.parse(validFinishedIso) : Number.NaN;
  const runMs = validRunIso ? Date.parse(validRunIso) : Number.NaN;
  const validFinished = Number.isFinite(finishedMs) ? finishedMs : 0;
  const validRun = Number.isFinite(runMs) ? runMs : 0;
  const best = Math.max(validFinished, validRun);
  return best > 0 ? best : undefined;
}

/**
 * Task writes can return an authoritative top-level `node_id` beside an
 * unloaded zero-value relation (`node: {id: 0, name: ""}`). The top-level ID
 * wins; nested name and host are used only when the relation is the same node.
 */
function mapTaskNode(row: TaskResponse): Pick<TaskRecord, "nodeId" | "nodeName" | "isRemoteNode"> {
  const isPositiveId = (value: unknown): value is number =>
    typeof value === "number" && Number.isSafeInteger(value) && value > 0;
  const rawNestedId = row.node?.id;
  const nestedId = isPositiveId(rawNestedId) ? rawNestedId : undefined;
  const nodeId = isPositiveId(row.node_id) ? row.node_id : nestedId ?? 0;
  const matched = nestedId !== undefined && nestedId === nodeId ? row.node : undefined;
  const nestedName = typeof matched?.name === "string" ? matched.name.trim() : "";
  return {
    nodeId,
    nodeName: nestedName !== "" ? nestedName : i18n.t("common.nodeDefault", { id: nodeId }),
    isRemoteNode: typeof matched?.host === "string" && matched.host.trim() !== "",
  };
}

function mapRepair(row: TaskResponse["database_repair"]): TaskRecord["databaseRepair"] {
  if (!row || (row.state !== "ready" && row.state !== "reserved" && row.state !== "connecting")) return undefined;
  const relation = row.last_finished_relation;
  return {
    state: row.state,
    readyAt: row.state === "ready" ? optionalIsoTime(row.ready_at) : undefined,
    lastFinishedRelation: relation === "before_repair" || relation === "after_repair" ? relation : "unknown",
  };
}

function mapTask(row: TaskResponse, index: number, readProjection = false): TaskRecord {
  const status = mapTaskStatus(row.status);
  const retryCount = row.retry_count ?? 0;
  const errorCode = status === "failed" ? extractErrorCode(row.last_error) : undefined;
  const executorType = mapTaskExecutor(row.executor_type);
  const activeProgress = row.has_active_run === false ? undefined : deriveActiveProgress(row.progress);
  const node = mapTaskNode(row);
  return {
    id: row.id,
    name: row.name,
    policyName: row.policy?.name ?? row.name,
    policyEnabled: typeof row.policy?.enabled === "boolean" ? row.policy.enabled : undefined,
    policyId: row.policy?.id ?? row.policy_id ?? null,
    policyRevision: safeTaskRevision(row.policy_revision) || undefined,
    nodeName: node.nodeName,
    nodeId: node.nodeId,
    dependsOnTaskId: row.depends_on_task_id ?? null,
    createdAt: formatTime(row.created_at),
    createdAtIso: optionalIsoTime(row.created_at),
    status,
    progress: deriveTaskProgress(status, retryCount, index, activeProgress),
    activeProgress,
    activeRunStatus: row.has_active_run === true && (row.active_run_status === "pending" || row.active_run_status === "running" || row.active_run_status === "retrying") ? row.active_run_status : undefined,
    activeStartedAt: row.has_active_run === true ? optionalFormattedTime(row.active_started_at) : undefined,
    activeStartedAtIso: row.has_active_run === true ? optionalIsoTime(row.active_started_at) : undefined,
    hasActiveRun: typeof row.has_active_run === "boolean"
      ? row.has_active_run
      : readProjection && activeProgress !== undefined ? true : undefined,
    hasQueuedExecution: typeof row.has_queued_execution === "boolean" ? row.has_queued_execution : undefined,
    archived: row.archived_at === null ? false : typeof row.archived_at === "string" ? row.archived_at.trim() !== "" : undefined,
    isRemoteNode: node.isRemoteNode,
    startedAt: optionalFormattedTime(row.last_run_at) ?? "—",
    lastRunAt: optionalFormattedTime(row.last_run_at),
    lastRunAtIso: optionalIsoTime(row.last_run_at),
    lastFinishedAt: optionalFormattedTime(row.last_finished_at),
    lastFinishedAtIso: optionalIsoTime(row.last_finished_at),
    lastFinishedRunId: Number.isSafeInteger(row.last_finished_run_id) && (row.last_finished_run_id ?? 0) > 0 ? row.last_finished_run_id : undefined,
    lastFinishedStatus: row.last_finished_status && ["success", "failed", "warning", "canceled", "skipped"].includes(row.last_finished_status)
      ? mapTaskStatus(row.last_finished_status) : undefined,
    databaseRepair: mapRepair(row.database_repair),
    lastDurationMs: optionalDurationMs(row.last_duration_ms),
    lastActivityMs: deriveLastActivityMs(row.last_finished_at, row.last_run_at),
    nextRunAt: optionalFormattedTime(row.next_run_at),
    nextRunAtIso: optionalIsoTime(row.next_run_at),
    errorCode,
    lastError: row.last_error ?? undefined,
    retryCount,
    command: row.command ?? undefined,
    rsyncSource: row.rsync_source ?? undefined,
    rsyncTarget: row.rsync_target ?? undefined,
    executorType,
    revision: safeTaskRevision(row.revision),
    executorSettings: mapTaskExecutorSettings(executorType, row.executor_settings),
    executorSecretsConfigured: mapExecutorSecretsConfigured(row.executor_secrets_configured),
    backupSources: executorType === "composed" ? mapBackupSourcesConfig(row.backup_sources) : undefined,
    cronSpec: row.cron_spec ?? undefined,
    updatedAt: formatTime(row.updated_at),
    speedMbps: 0,
    source: row.source ?? "manual",
    verifyStatus: mapVerifyStatus(row.verify_status),
    rsyncPublication: executorType === "rsync"
      ? mapRsyncPublicationSummary(row.rsync_publication, true)
      : executorType === "composed" && row.rsync_publication !== undefined
        ? mapRsyncPublicationSummary(row.rsync_publication)
        : undefined,
    rclonePublication: executorType === "rclone"
      ? mapRclonePublicationSummary(row.rclone_publication, true)
      : undefined,
    enabled: row.enabled !== false,
    skipNext: row.skip_next === true,
  };
}

/** Maps a single task returned by task-scoped write endpoints (for example composed activation). */
export function mapTaskResponse(row: TaskResponse): TaskRecord {
  return mapTask(row, 0);
}



const TASK_INVENTORY_PAGE_SIZE = 100;

export type TaskStatisticMetric = "task.success_rate" | "task.throughput" | "task.duration";
export type TaskStatisticAggregation = "avg" | "sum" | "p50" | "p95" | "p99";

export type TaskStatisticQuery = {
  metric: TaskStatisticMetric;
  aggregation: TaskStatisticAggregation;
  start: string;
  end: string;
  taskIds?: number[];
};

export type TaskStatisticPoint = { ts: string; value: number };
export type TaskStatisticSeries = { name: string; points: TaskStatisticPoint[] };
export type TaskStatisticResult = {
  series: TaskStatisticSeries[];
  stepSeconds: number;
  truncated: boolean;
};



export type TaskFailureSummary = {
  failedTasks: number;
  windowHours: 24;
};


const NEGATIVE_SAVED_PHRASE = /\b(?:not|never|cannot)\b(?:\s+(?:be|been|get))?\s+saved\b|\b\w*n['’]t(?:\s+(?:be|been|get))?\s+saved\b|\bfailed\s+to\s+save\b|\bunsaved\b|未保存|未能保存|没有保存/i;
const POSITIVE_SAVED_PHRASE = /已保存|\bsaved\b/i;

function hasSavedScheduleSyncMessage(message: unknown): boolean {
  if (typeof message !== "string") {
    return false;
  }
  if (NEGATIVE_SAVED_PHRASE.test(message)) {
    return false;
  }
  return POSITIVE_SAVED_PHRASE.test(message);
}

export function isSavedScheduleSyncUnavailableError(error: unknown): boolean {
  if (!(error instanceof ApiError) || (error.status !== 503 && error.httpStatus !== 503)) {
    return false;
  }
  if (error.detail && typeof error.detail === "object") {
    const detail = error.detail as { message?: unknown; data?: unknown };
    if (detail.data && typeof detail.data === "object") {
      const data = detail.data as { saved?: unknown; schedule_sync_unavailable?: unknown };
      if (data.saved === true || data.schedule_sync_unavailable === true) {
        return true;
      }
      if (data.saved === false) {
        return false;
      }
    }
    if (hasSavedScheduleSyncMessage(detail.message)) {
      return true;
    }
  }
  return hasSavedScheduleSyncMessage(error.message);
}

// Run admissions (trigger, backup trigger, restore) share one POST and its run_id answer.
async function requestTaskRun(path: string, token: string, stepUpProof?: string, body?: unknown): Promise<{ runId?: number }> {
  const payload = await request<{ run_id?: number }>(path, { method: "POST", token, stepUpProof, body });
  return { runId: Number.isSafeInteger(payload?.run_id) && (payload?.run_id ?? 0) > 0 ? payload.run_id : undefined };
}


const multiPageTaskSnapshots = new WeakSet<TaskRecord[]>();

export function isMultiPageTaskSnapshot(rows: TaskRecord[]): boolean {
  return multiPageTaskSnapshots.has(rows);
}

let taskResponseMappersPromise: Promise<typeof TaskResponseMappers> | undefined;

function loadTaskResponseMappers(): Promise<typeof TaskResponseMappers> {
  taskResponseMappersPromise ??= import("./task-response-mappers");
  return taskResponseMappersPromise;
}

export function createTasksApi() {
  return {
    async getTasks(token: string, options?: { signal?: AbortSignal; sort?: string }): Promise<TaskRecord[]> {
      const collected: TaskRecord[] = [];
      const seenIds = new Set<number>();
      let page = 1;
      let pagesFetched = 0;
      let knownTotal: number | null = null;

      while (true) {
        const params = new URLSearchParams({
          page: String(page),
          page_size: String(TASK_INVENTORY_PAGE_SIZE),
        });
        if (options?.sort) {
          params.set("sort", options.sort);
        }
        pagesFetched += 1;
        const payload = await request<PaginatedEnvelope<TaskResponse[]>>(`/tasks?${params.toString()}`, {
          token,
          signal: options?.signal,
        });
        const unwrapped = unwrapPaginated(payload);
        if (Number.isFinite(unwrapped.total) && unwrapped.total > 0) {
          knownTotal = unwrapped.total;
        }
        const rows = unwrapped.items;
        if (rows.length === 0) {
          break;
        }

        let added = 0;
        for (const row of rows) {
          const mapped = mapTask(row, collected.length, true);
          if (seenIds.has(mapped.id)) {
            continue;
          }
          seenIds.add(mapped.id);
          collected.push(mapped);
          added += 1;
        }
        if (added === 0) {
          break;
        }
        if (knownTotal !== null && collected.length >= knownTotal) {
          break;
        }
        if (rows.length < TASK_INVENTORY_PAGE_SIZE) {
          break;
        }
        page += 1;
      }

      if (pagesFetched > 1) {
        multiPageTaskSnapshots.add(collected);
      }
      return collected;
    },

    async getTask(token: string, taskId: number): Promise<TaskRecord> {
      const row = await request<TaskResponse>(`/tasks/${taskId}`, { token });
      return mapTask(row, 0, true);
    },

    async createTask(token: string, input: NewTaskInput): Promise<TaskRecord> {
      const row = await request<TaskResponse>("/tasks", {
        method: "POST",
        token,
        body: {
          name: input.name,
          node_id: input.nodeId,
          policy_id: input.policyId ?? null,
          depends_on_task_id: input.dependsOnTaskId ?? null,
          command: input.command,
          rsync_source: input.rsyncSource,
          rsync_target: input.rsyncTarget,
          executor_type: input.executorType,
          executor_config: input.executorConfig,
          ...(input.backupSources !== undefined ? { backup_sources: wireBackupSourcesConfig(input.backupSources) } : {}),
          cron_spec: input.cronSpec
        }
      });
      return mapTask(row, 0);
    },

    async updateTask(token: string, taskId: number, input: UpdateTaskInput): Promise<TaskRecord> {
      const row = await request<TaskResponse>(`/tasks/${taskId}`, {
        method: "PUT",
        token,
        body: wireTaskUpdateBody(input),
      });
      return mapTask(row, 0);
    },


    async deleteTask(token: string, taskId: number): Promise<void> {
      await request(`/tasks/${taskId}`, {
        method: "DELETE",
        token
      });
    },

    async getTaskLogs(
      token: string,
      taskId: number,
      options?: {
        beforeId?: number;
        limit?: number;
        level?: "info" | "warn" | "error";
      }
    ): Promise<LogEvent[]> {
      const query = new URLSearchParams();
      if (options?.beforeId && Number.isFinite(options.beforeId) && options.beforeId > 0) {
        query.set("before_id", String(options.beforeId));
      }
      if (options?.limit && Number.isFinite(options.limit) && options.limit > 0) {
        query.set("limit", String(options.limit));
      }
      if (options?.level) {
        query.set("level", options.level);
      }
      const suffix = query.toString() ? `?${query.toString()}` : "";
      const rows = (await request<TaskLogResponse[]>(`/tasks/${taskId}/logs${suffix}`, { token })) ?? [];
      return rows.map((await loadTaskResponseMappers()).mapTaskLog);
    },

    triggerTask(token: string, taskId: number, stepUpProof?: string, expectedRevision?: string, policyRevision?: string): Promise<{ runId?: number }> {
      const query = new URLSearchParams();
      if (expectedRevision !== undefined) query.set("expected_revision", expectedRevision);
      if (policyRevision !== undefined) query.set("expected_policy_revision", policyRevision);
      const condition = query.size ? `?${query}` : "";
      return requestTaskRun(`/tasks/${taskId}/trigger${condition}`, token, stepUpProof);
    },

    // Ordinary backup admission with the session alone. A saved task that needs protected
    // triggering answers HTTP 403 STEP_UP_REQUIRED; resume through triggerTask with a proof.
    triggerTaskBackup(token: string, taskId: number): Promise<{ runId?: number }> {
      return requestTaskRun(`/tasks/${taskId}/trigger?mode=backup`, token);
    },

    triggerLinkedBackup(token: string, taskId: number, revision: string): Promise<{ runId?: number }> {
      return requestTaskRun(`/tasks/${taskId}/trigger?mode=backup&expected_linked_revision=${encodeURIComponent(revision)}`, token);
    },

    async cancelTask(token: string, taskId: number): Promise<void> {
      await request(`/tasks/${taskId}/cancel`, {
        method: "POST",
        token
      });
    },

    restoreTask(token: string, taskId: number, targetPath?: string, stepUpProof?: string): Promise<{ runId?: number }> {
      return requestTaskRun(`/tasks/${taskId}/restore`, token, stepUpProof, targetPath ? { target_path: targetPath } : {});
    },

    async pauseTask(token: string, taskId: number, cancelRunning?: boolean): Promise<void> {
      await request(`/tasks/${taskId}/pause`, {
        method: "POST",
        token,
        body: cancelRunning ? { cancel_running: true } : {}
      });
    },

    async resumeTask(token: string, taskId: number): Promise<void> {
      await request(`/tasks/${taskId}/resume`, {
        method: "POST",
        token
      });
    },

    async skipNextTask(token: string, taskId: number): Promise<void> {
      await request(`/tasks/${taskId}/skip-next`, {
        method: "POST",
        token
      });
    },


  };
}
