import type {
  LogEvent,
  RcloneBindingSetupResult,
  RclonePublicationReasonCode,
  RclonePreflightPurpose,
  RcloneVersioningActivationResult,
  RcloneVersioningMigrationChoice,
  RcloneVersioningPreflightResult,
  RcloneVersioningRollbackResult,
  RsyncVersionedPublicationMode,
  RsyncVersioningActivationResult,
  RsyncVersioningEstimateBucket,
  RsyncVersioningMigrationChoice,
  RsyncVersioningPreflightResult,
  RsyncVersioningRollbackPreparationResult,
} from "@/types/domain";
import {
  blockedRclonePublicationSummary,
  mapRclonePublicationSummary,
  mapRsyncPublicationMode,
  mapRsyncPublicationReasonCode,
  mapRsyncPublicationState,
  mapRsyncPublicationSummary,
  safeOptionalTimestamp,
  safePositiveInteger,
  type RawRclonePublicationSummary,
  type RawRsyncPublicationSummary,
} from "./tasks-api";
import type { TaskFailureSummary, TaskStatisticPoint, TaskStatisticResult, TaskStatisticSeries } from "./tasks-api";
import { nullableFiniteNumber } from "./number-utils";
import { ApiError, extractErrorCode, formatTime } from "./core";
export class TaskStatisticPayloadError extends Error {
  constructor() {
    super("invalid task statistics payload");
    this.name = "TaskStatisticPayloadError";
  }
}
export type TaskLogResponse = {
  id: number;
  task_id: number;
  task_run_id?: number;
  level: string;
  message: string;
  created_at: string;
};
function mapLogLevel(raw?: string): LogEvent["level"] {
  if (raw === "error") {
    return "error";
  }
  if (raw === "warn" || raw === "warning") {
    return "warn";
  }
  return "info";
}
export function mapTaskLog(row: TaskLogResponse): LogEvent {
  return {
    id: `history-${row.task_id}-${row.id}`,
    logId: row.id,
    timestamp: formatTime(row.created_at),
    timestampMs: new Date(row.created_at).getTime(),
    level: mapLogLevel(row.level),
    message: row.message,
    taskId: row.task_id,
    taskRunId: row.task_run_id,
    errorCode: extractErrorCode(row.message)
  };
}

export type RsyncVersioningPreflightReasonErrorCode =
  | "local_source_required"
  | "local_target_required"
  | "repository_connection_required"
  | "hardlink_unavailable"
  | "filesystem_preflight_failed";

export type RsyncVersioningErrorCode =
  | RsyncVersioningPreflightReasonErrorCode
  | "feature_disabled"
  | "repository_offline"
  | "repository_disconnected"
  | "provider_unavailable"
  | "provider_operation_timeout"
  | "provider_resource_limit"
  | "forbidden"
  | "not_found"
  | "conflict"
  | "unsupported"
  | "request_failed";

// Preflight reasons are only trusted with the exact status and empty params the backend allowlist emits.
const RSYNC_PREFLIGHT_REASON_STATUS: Record<RsyncVersioningPreflightReasonErrorCode, number> = {
  local_source_required: 501,
  local_target_required: 501,
  repository_connection_required: 404,
  hardlink_unavailable: 409,
  filesystem_preflight_failed: 409,
};

export type RcloneVersioningErrorCode =
  | RclonePublicationReasonCode
  | "forbidden"
  | "not_found"
  | "conflict"
  | "request_failed";
function readRsyncVersioningErrorCode(error: unknown): RsyncVersioningErrorCode | undefined {
  if (!(error instanceof ApiError) || !error.detail || typeof error.detail !== "object") {
    return undefined;
  }
  const data = (error.detail as { data?: unknown }).data;
  if (!data || typeof data !== "object") {
    return undefined;
  }
  const reason = (data as { reason?: unknown }).reason;
  if (!reason || typeof reason !== "object") {
    return undefined;
  }
  const code = (reason as { code?: unknown }).code;
  switch (code) {
    case "feature_disabled":
    case "repository_offline":
    case "repository_disconnected":
    case "provider_unavailable":
    case "provider_operation_timeout":
    case "provider_resource_limit":
      return code;
    case "local_source_required":
    case "local_target_required":
    case "repository_connection_required":
    case "hardlink_unavailable":
    case "filesystem_preflight_failed": {
      const params = "params" in reason ? reason.params : undefined;
      const emptyParams = params !== null && typeof params === "object" && !Array.isArray(params)
        && Object.keys(params).length === 0;
      return emptyParams && error.status === RSYNC_PREFLIGHT_REASON_STATUS[code] ? code : undefined;
    }
    default:
      return undefined;
  }
}

export function getRsyncVersioningErrorCode(error: unknown): RsyncVersioningErrorCode {
  const capabilityCode = readRsyncVersioningErrorCode(error);
  if (capabilityCode) {
    return capabilityCode;
  }
  if (error instanceof ApiError) {
    switch (error.status) {
      case 403:
        return "forbidden";
      case 404:
        return "not_found";
      case 409:
        return "conflict";
      case 501:
        return "unsupported";
      default:
        return "request_failed";
    }
  }
  return "request_failed";
}

export function getRcloneVersioningErrorCode(error: unknown): RcloneVersioningErrorCode {
  if (error instanceof ApiError && error.detail && typeof error.detail === "object") {
    const data = (error.detail as { data?: unknown }).data;
    if (data && typeof data === "object") {
      const reason = (data as { reason?: unknown }).reason;
      const code = reason && typeof reason === "object" ? (reason as { code?: unknown }).code : undefined;
      switch (code) {
        case "feature_disabled":
          return "feature_disabled";
        case "repository_offline":
        case "repository_disconnected":
          return "repository_offline";
        case "provider_unavailable":
          return "provider_unavailable";
        case "provider_operation_timeout":
          return "provider_timeout";
        case "provider_resource_limit":
          return "provider_resource_limit";
      }
    }
  }
  if (error instanceof ApiError) {
    switch (error.status) {
      case 403:
        return "forbidden";
      case 404:
        return "not_found";
      case 409:
        return "conflict";
      case 501:
        return "unsupported_profile";
      default:
        return "request_failed";
    }
  }
  return "request_failed";
}
export type RawRsyncVersioningPreflightResult = {
  preflight_id?: unknown;
  mode?: unknown;
  state?: unknown;
  reason_code?: unknown;
  capability_revision?: unknown;
  expires_at?: unknown;
  capacity_estimate?: unknown;
  inode_estimate?: unknown;
};

export type RawRsyncVersioningActivationResult = {
  summary?: RawRsyncPublicationSummary;
  migration_choice?: unknown;
};

export type RawRsyncVersioningRollbackPreparationResult = {
  summary?: RawRsyncPublicationSummary;
};
export type RawRcloneBindingSetupResult = {
  setup_id?: unknown;
  expires_at?: unknown;
  external_id?: unknown;
  base_binding_revision?: unknown;
};

export type RawRcloneVersioningPreflightResult = {
  purpose?: unknown;
  preflight_id?: unknown;
  expires_at?: unknown;
  summary?: RawRclonePublicationSummary;
};

export type RawRcloneVersioningActivationResult = {
  summary?: RawRclonePublicationSummary;
  migration_choice?: unknown;
};

export type RawRcloneVersioningRollbackResult = {
  summary?: RawRclonePublicationSummary;
};
function mapRsyncVersioningEstimate(raw: unknown): RsyncVersioningEstimateBucket {
  switch (raw) {
    case "constrained":
    case "available":
      return raw;
    default:
      return "unknown";
  }
}
function mapRsyncVersionedPublicationMode(raw: unknown): RsyncVersionedPublicationMode | undefined {
  const mode = mapRsyncPublicationMode(raw);
  return mode === "versioned_hardlink" || mode === "versioned_full_copy" ? mode : undefined;
}

function mapRsyncVersioningMigrationChoice(raw: unknown): RsyncVersioningMigrationChoice | undefined {
  return raw === "imported_baseline" || raw === "first_new_point" ? raw : undefined;
}

export function mapRsyncVersioningPreflightResult(raw: RawRsyncVersioningPreflightResult): RsyncVersioningPreflightResult {
  const mode = mapRsyncVersionedPublicationMode(raw.mode);
  const state = mapRsyncPublicationState(raw.state);
  const reasonCode = mapRsyncPublicationReasonCode(raw.reason_code);
  const preflightId = typeof raw.preflight_id === "string" && /^[a-f0-9]{32}$/.test(raw.preflight_id) ? raw.preflight_id : "";
  if (!mode || !state || !reasonCode || !preflightId) {
    return {
      preflightId: "",
      mode: "versioned_full_copy",
      state: "blocked",
      reasonCode: "unsupported",
      capabilityRevision: 1,
      expiresAt: "",
      capacityEstimate: "unknown",
      inodeEstimate: "unknown",
    };
  }
  return {
    preflightId,
    mode,
    state,
    reasonCode,
    capabilityRevision: safePositiveInteger(raw.capability_revision, 1),
    expiresAt: typeof raw.expires_at === "string" ? raw.expires_at : "",
    capacityEstimate: mapRsyncVersioningEstimate(raw.capacity_estimate),
    inodeEstimate: mapRsyncVersioningEstimate(raw.inode_estimate),
  };
}

export function mapRsyncVersioningActivationResult(raw: RawRsyncVersioningActivationResult): RsyncVersioningActivationResult {
  return {
    summary: mapRsyncPublicationSummary(raw.summary),
    migrationChoice: mapRsyncVersioningMigrationChoice(raw.migration_choice) ?? "first_new_point",
  };
}

export function mapRsyncVersioningRollbackPreparationResult(raw: RawRsyncVersioningRollbackPreparationResult): RsyncVersioningRollbackPreparationResult {
  return { summary: mapRsyncPublicationSummary(raw.summary) };
}
const UINT64_MAX_DECIMAL = "18446744073709551615";

/** Accepts only a canonical uint64 decimal string; never coerces numbers or substitutes zero. */
function parseRcloneSetupBaseRevision(raw: unknown): string | null {
  if (typeof raw !== "string" || !/^(0|[1-9]\d{0,19})$/.test(raw)) {
    return null;
  }
  if (raw.length === UINT64_MAX_DECIMAL.length && raw > UINT64_MAX_DECIMAL) {
    return null;
  }
  return raw;
}

export function mapRcloneBindingSetupResult(raw: RawRcloneBindingSetupResult): RcloneBindingSetupResult {
  const baseBindingRevision = parseRcloneSetupBaseRevision(raw.base_binding_revision);
  if (baseBindingRevision === null) {
    return { setupId: "", expiresAt: "", externalId: undefined, baseBindingRevision: null };
  }
  const setupId = typeof raw.setup_id === "string" && /^[a-f0-9]{32}$/.test(raw.setup_id) ? raw.setup_id : "";
  const externalId = typeof raw.external_id === "string" && /^xirang-[a-f0-9]{32}$/.test(raw.external_id)
    ? raw.external_id
    : undefined;
  return {
    setupId,
    expiresAt: safeOptionalTimestamp(raw.expires_at) ?? "",
    externalId,
    baseBindingRevision,
  };
}

function mapRclonePreflightPurpose(raw: unknown): RclonePreflightPurpose | null {
  if (raw === "activation" || raw === "renewal") {
    return raw;
  }
  return null;
}

/** @internal 仅导出用于测试 */
export function mapRclonePreflightResult(raw?: unknown): RcloneVersioningPreflightResult {
  const source = typeof raw === "object" && raw !== null
    ? (raw as RawRcloneVersioningPreflightResult)
    : {};
  const purpose = mapRclonePreflightPurpose(source.purpose);
  if (!purpose) {
    return {
      purpose: null,
      preflightId: "",
      expiresAt: safeOptionalTimestamp(source.expires_at) ?? "",
      summary: blockedRclonePublicationSummary(
        typeof source.summary === "object" && source.summary !== null
          ? (source.summary as RawRclonePublicationSummary)
          : undefined,
      ),
    };
  }

  const preflightId = typeof source.preflight_id === "string" && /^[a-f0-9]{32}$/.test(source.preflight_id)
    ? source.preflight_id
    : "";

  return {
    purpose,
    preflightId,
    expiresAt: safeOptionalTimestamp(source.expires_at) ?? "",
    summary: mapRclonePublicationSummary(source.summary),
  };
}

function mapRcloneMigrationChoice(raw: unknown): RcloneVersioningMigrationChoice {
  return raw === "imported_baseline" ? raw : "first_new_point";
}

export function mapRcloneActivationResult(raw: RawRcloneVersioningActivationResult): RcloneVersioningActivationResult {
  return { summary: mapRclonePublicationSummary(raw.summary), migrationChoice: mapRcloneMigrationChoice(raw.migration_choice) };
}

export function mapRcloneRollbackResult(raw: RawRcloneVersioningRollbackResult): RcloneVersioningRollbackResult {
  return { summary: mapRclonePublicationSummary(raw.summary) };
}
export function mapTaskStatisticResult(raw: unknown): TaskStatisticResult {
  if (!raw || typeof raw !== "object") {
    throw new TaskStatisticPayloadError();
  }
  const record = raw as Record<string, unknown>;
  if (!Array.isArray(record.series)) {
    throw new TaskStatisticPayloadError();
  }
  const series: TaskStatisticSeries[] = [];
  for (const item of record.series) {
    if (!item || typeof item !== "object" || !Array.isArray((item as { points?: unknown }).points)) {
      throw new TaskStatisticPayloadError();
    }
    const row = item as { name?: unknown; points: unknown[] };
    const name = typeof row.name === "string" ? row.name : "";
    const points: TaskStatisticPoint[] = [];
    for (const point of row.points) {
      if (!point || typeof point !== "object") {
        throw new TaskStatisticPayloadError();
      }
      const candidate = point as { ts?: unknown; value?: unknown };
      const ts = typeof candidate.ts === "string" ? candidate.ts : "";
      const value = nullableFiniteNumber(candidate.value);
      if (!ts || Number.isNaN(Date.parse(ts)) || value === null) {
        throw new TaskStatisticPayloadError();
      }
      points.push({ ts, value });
    }
    series.push({ name, points });
  }
  const step = record.step_seconds;
  if (typeof step !== "number" || !Number.isInteger(step) || step < 0) {
    throw new TaskStatisticPayloadError();
  }
  return {
    series,
    stepSeconds: step,
    truncated: record.truncated === true,
  };
}
class TaskFailureSummaryPayloadError extends Error {
  constructor() {
    super("invalid task failure summary payload");
    this.name = "TaskFailureSummaryPayloadError";
  }
}

export function mapTaskFailureSummary(raw: unknown): TaskFailureSummary {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new TaskFailureSummaryPayloadError();
  }
  const failedTasks = (raw as { failed_tasks?: unknown }).failed_tasks;
  const windowHours = (raw as { window_hours?: unknown }).window_hours;
  if (
    typeof failedTasks !== "number" ||
    !Number.isSafeInteger(failedTasks) ||
    failedTasks < 0 ||
    windowHours !== 24
  ) {
    throw new TaskFailureSummaryPayloadError();
  }
  return { failedTasks, windowHours: 24 };
}
