import type {
  LogEvent,
  RestoreDrillEvidence,
  RestoreDrillStatus,
  TaskRunDiagnostic,
  TaskRunRecord,
  TaskStatus,
} from "@/types/domain";
import { mapOpaqueBackupAssetId } from "./backup-assets-boundary";
import { extractErrorCode, formatTime, request, type PaginatedEnvelope, unwrapPaginated } from "./core";
import { finiteNumber, nullableFiniteNumber } from "./number-utils";

type RestoreDrillEvidenceResponse = {
  id: number;
  policy_id: number;
  task_id: number;
  task_run_id: number;
  source_task_run_id?: number | null;
  snapshot_ref?: string;
  sandbox_node_id: number;
  sandbox_node_name?: string;
  sandbox_path?: string;
  status: string;
  failed_step?: string;
  confidence_eligible?: boolean;
  started_at?: string | null;
  finished_at?: string | null;
  duration_ms?: number;
  restore_status?: string;
  restore_started_at?: string | null;
  restore_finished_at?: string | null;
  restore_error?: string;
  verify_status?: string;
  verify_started_at?: string | null;
  verify_finished_at?: string | null;
  verify_error?: string;
  post_verify_status?: string;
  post_verify_finished_at?: string | null;
  post_verify_error?: string;
  cleanup_status?: string;
  cleanup_started_at?: string | null;
  cleanup_finished_at?: string | null;
  cleanup_error?: string;
  created_at: string;
  updated_at?: string;
};

type TaskRunResponse = {
  id: number;
  task_id: number;
  trigger_type: string;
  status: string;
  started_at?: string | null;
  finished_at?: string | null;
  duration_ms?: number | null;
  verify_status: string;
  throughput_mbps: number;
  progress?: number;
  last_error?: string;
  created_at: string;
  updated_at?: string;
  task?: {
    id?: number;
    name?: string;
    node_id?: number;
    rsync_source?: string;
    rsync_target?: string;
    executor_type?: string;
  };
  drill_evidence?: RestoreDrillEvidenceResponse | null;
  composed_recovery_point_id?: unknown;
  rsync_recovery_point_id?: unknown;
  diagnostic?: unknown;
  legacy_reason?: unknown;
};

type TaskRunLogResponse = {
  id: number;
  task_id: number;
  task_run_id?: number;
  level: string;
  message: string;
  created_at: string;
};

function mapRunStatus(raw: string): TaskStatus {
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

function mapTriggerType(raw: string): TaskRunRecord["triggerType"] {
  switch (raw) {
    case "manual":
    case "cron":
    case "retry":
    case "restore":
    case "chain":
    case "migration":
    case "drill":
    case "auto":
      return raw;
    default:
      return "unknown";
  }
}

/** The original instant; its formatted local text is ambiguous when clocks go back. */
function validInstant(value: string | null | undefined): string | undefined {
  return value && !Number.isNaN(Date.parse(value)) ? value : undefined;
}

/** A duration exists only once the run finished. A finished 0 ms run is a fact; a missing value is not zero. */
function mapRunDuration(row: TaskRunResponse): number | undefined {
  if (validInstant(row.finished_at) === undefined) return undefined;
  const duration = nullableFiniteNumber(row.duration_ms);
  return duration === null || duration < 0 ? undefined : duration;
}

function mapVerifyStatus(raw?: string): TaskRunRecord["verifyStatus"] {
  switch (raw) {
    case "passed":
    case "warning":
    case "failed":
      return raw;
    default:
      return "none";
  }
}

function mapDrillStatus(raw?: string): RestoreDrillStatus {
  switch (raw) {
    case "running":
    case "success":
    case "failed":
    case "skipped":
    case "canceled":
      return raw;
    default:
      return "pending";
  }
}

function mapDrillEvidence(row?: RestoreDrillEvidenceResponse | null): RestoreDrillEvidence | null {
  if (!row) return null;
  return {
    id: finiteNumber(row.id),
    policyId: finiteNumber(row.policy_id),
    taskId: finiteNumber(row.task_id),
    taskRunId: finiteNumber(row.task_run_id),
    sourceTaskRunId: nullableFiniteNumber(row.source_task_run_id),
    snapshotRef: row.snapshot_ref || undefined,
    sandboxNodeId: finiteNumber(row.sandbox_node_id),
    sandboxNodeName: row.sandbox_node_name ?? "",
    sandboxPath: row.sandbox_path ?? "",
    status: mapDrillStatus(row.status),
    failedStep: row.failed_step || undefined,
    confidenceEligible: row.confidence_eligible ?? false,
    startedAt: formatTime(row.started_at),
    finishedAt: formatTime(row.finished_at),
    durationMs: finiteNumber(row.duration_ms),
    restoreStatus: mapDrillStatus(row.restore_status),
    restoreStartedAt: formatTime(row.restore_started_at),
    restoreFinishedAt: formatTime(row.restore_finished_at),
    restoreError: row.restore_error || undefined,
    verifyStatus: mapDrillStatus(row.verify_status),
    verifyStartedAt: formatTime(row.verify_started_at),
    verifyFinishedAt: formatTime(row.verify_finished_at),
    verifyError: row.verify_error || undefined,
    postVerifyStatus: mapDrillStatus(row.post_verify_status),
    postVerifyFinishedAt: formatTime(row.post_verify_finished_at),
    postVerifyError: row.post_verify_error || undefined,
    cleanupStatus: mapDrillStatus(row.cleanup_status),
    cleanupStartedAt: formatTime(row.cleanup_started_at),
    cleanupFinishedAt: formatTime(row.cleanup_finished_at),
    cleanupError: row.cleanup_error || undefined,
    createdAt: formatTime(row.created_at),
    updatedAt: formatTime(row.updated_at),
  };
}

const DIAGNOSTIC_STAGES = ["preparation", "capture", "admission", "transfer", "verification", "completed"] as const;
const DIAGNOSTIC_REASONS = [
  "legacy_fallback_blocked",
  "preparation_failed",
  "capture_failed",
  "admission_failed",
  "transfer_failed",
  "publication_unconfirmed",
  "verification_failed",
  "canceled",
  "timeout",
  "success",
  "warning",
] as const;
const DIAGNOSTIC_PROTECTION_REASONS = [
  "active_publication_lease",
  "installation_managed_history",
  "repository_managed_history",
  "ambiguous_binding",
  "binding_mismatch",
  "managed_link",
] as const;
const DIAGNOSTIC_SCOPES = ["database_only", "database_and_files"] as const;
const DIAGNOSTIC_SOURCE_TYPES = ["local", "ssh"] as const;
const DIAGNOSTIC_TARGET_TYPES = ["local", "ssh", "rsync", "restic", "rclone"] as const;
const DIAGNOSTIC_APP_PROFILES = [
  "mysql",
  "postgres",
  "mongodb",
  "redis",
  "docker-mysql",
  "docker-postgres",
  "docker-mongodb",
  "docker-redis",
] as const;

const LEGACY_REASONS = ["legacy_fallback_blocked", "rsync_export_requires_directory"] as const;

function knownValue<T extends string>(allowed: readonly T[], raw: unknown): T | undefined {
  return allowed.find((value) => value === raw);
}

/** Unknown or missing facts stay absent, so the UI reports them as not recorded. */
function mapDiagnostic(raw: unknown): TaskRunDiagnostic | undefined {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return undefined;
  const source = raw as Record<string, unknown>;
  const reason = knownValue(DIAGNOSTIC_REASONS, source.reason);
  const diagnostic: TaskRunDiagnostic = {
    stage: knownValue(DIAGNOSTIC_STAGES, source.stage),
    reason,
    // A protection reason only qualifies a blocked legacy write; alone it proves nothing.
    protectionReason: reason === "legacy_fallback_blocked"
      ? knownValue(DIAGNOSTIC_PROTECTION_REASONS, source.protection_reason)
      : undefined,
    backupScope: knownValue(DIAGNOSTIC_SCOPES, source.backup_scope),
    sourceType: knownValue(DIAGNOSTIC_SOURCE_TYPES, source.source_type),
    targetType: knownValue(DIAGNOSTIC_TARGET_TYPES, source.target_type),
    appProfile: knownValue(DIAGNOSTIC_APP_PROFILES, source.app_profile),
    writeStarted: typeof source.write_started === "boolean" ? source.write_started : undefined,
    verified: typeof source.verified === "boolean" ? source.verified : undefined,
  };
  return Object.values(diagnostic).some((value) => value !== undefined) ? diagnostic : undefined;
}

function mapLogLevel(raw?: string): LogEvent["level"] {
  if (raw === "error") return "error";
  if (raw === "warn" || raw === "warning") return "warn";
  return "info";
}

function mapTaskRun(row: TaskRunResponse): TaskRunRecord {
  const composedRecoveryPointId = mapOpaqueBackupAssetId(row.composed_recovery_point_id);
  const rsyncRecoveryPointId = mapOpaqueBackupAssetId(row.rsync_recovery_point_id);
  const diagnostic = mapDiagnostic(row.diagnostic);
  // A recorded snapshot always wins over a cause recognised from the old error text.
  const legacyReason = diagnostic ? undefined : knownValue(LEGACY_REASONS, row.legacy_reason);
  const durationMs = mapRunDuration(row);
  return {
    id: finiteNumber(row.id),
    taskId: finiteNumber(row.task_id),
    triggerType: mapTriggerType(row.trigger_type),
    status: mapRunStatus(row.status),
    startedAt: formatTime(row.started_at),
    startedAtIso: validInstant(row.started_at),
    finishedAt: formatTime(row.finished_at),
    finishedAtIso: validInstant(row.finished_at),
    ...(durationMs === undefined ? {} : { durationMs }),
    verifyStatus: mapVerifyStatus(row.verify_status),
    throughputMbps: finiteNumber(row.throughput_mbps),
    progress: finiteNumber(row.progress),
    lastError: row.last_error ?? undefined,
    createdAt: formatTime(row.created_at),
    createdAtIso: validInstant(row.created_at),
    drillEvidence: mapDrillEvidence(row.drill_evidence),
    ...(composedRecoveryPointId === null ? {} : { composedRecoveryPointId }),
    ...(rsyncRecoveryPointId === null ? {} : { rsyncRecoveryPointId }),
    ...(diagnostic === undefined ? {} : { diagnostic }),
    ...(legacyReason === undefined ? {} : { legacyReason }),
  };
}

function mapTaskRunLog(row: TaskRunLogResponse): LogEvent {
  return {
    id: `run-${row.task_run_id ?? row.task_id}-${row.id}`,
    logId: row.id,
    timestamp: formatTime(row.created_at),
    timestampMs: new Date(row.created_at).getTime(),
    level: mapLogLevel(row.level),
    message: row.message,
    taskId: row.task_id,
    taskRunId: row.task_run_id,
    errorCode: extractErrorCode(row.message),
  };
}

export function createTaskRunsApi() {
  return {
    async getTaskRuns(
      token: string,
      taskId: number,
      options?: { page?: number; pageSize?: number; status?: string; signal?: AbortSignal }
    ): Promise<{ items: TaskRunRecord[]; total: number; page: number; pageSize: number }> {
      const query = new URLSearchParams();
      if (options?.page && Number.isFinite(options.page) && options.page > 0) {
        query.set("page", String(options.page));
      }
      if (options?.pageSize && Number.isFinite(options.pageSize) && options.pageSize > 0) {
        query.set("page_size", String(options.pageSize));
      }
      if (options?.status) {
        query.set("status", options.status);
      }
      const suffix = query.toString() ? `?${query.toString()}` : "";
      const payload = await request<PaginatedEnvelope<TaskRunResponse[]>>(
        `/tasks/${taskId}/runs${suffix}`,
        { token, signal: options?.signal }
      );
      const result = unwrapPaginated(payload);
      return {
        items: result.items.map(mapTaskRun),
        total: result.total,
        page: result.page,
        pageSize: result.pageSize,
      };
    },

    async getTaskRun(
      token: string,
      runId: number,
      options?: { signal?: AbortSignal }
    ): Promise<TaskRunRecord> {
      const payload = await request<TaskRunResponse>(`/task-runs/${runId}`, {
        token,
        signal: options?.signal,
      });
      return mapTaskRun(payload);
    },

    async getTaskRunLogs(
      token: string,
      runId: number,
      options?: {
        beforeId?: number;
        limit?: number;
        level?: "info" | "warn" | "error";
        signal?: AbortSignal;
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
      const rows = (await request<TaskRunLogResponse[]>(
        `/task-runs/${runId}/logs${suffix}`,
        { token, signal: options?.signal }
      )) ?? [];
      return rows.map(mapTaskRunLog);
    },
  };
}
