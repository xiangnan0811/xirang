import type {
  BackupContentTicket,
  DatabaseRepairOldCopy,
  DatabaseRepairOldCopyStatus,
  DatabaseRepairPreview,
  DatabaseRepairReason,
  DatabaseRepairState,
} from "@/types/domain";
import { mapBackupContentTicket, type BackupContentDownloadTicketInput } from "./backup-content-api";
import { mapOpaqueBackupAssetId } from "./backup-assets-boundary";
import { request } from "./core";
import { finiteNumber, positiveNumberOrUndefined } from "./number-utils";

type OldCopyResponse = {
  status?: unknown;
  size?: unknown;
  run_id?: unknown;
  location?: unknown;
  checked_at?: unknown;
  integrity?: unknown;
  configuration_changed?: unknown;
};

type DatabaseRepairResponse = {
  task_id?: unknown;
  revision?: unknown;
  state?: unknown;
  reason?: unknown;
  backup_scope?: unknown;
  source_type?: unknown;
  target_type?: unknown;
  old_copy?: OldCopyResponse | null;
  affected_task_ids?: unknown;
  current_hosts?: unknown;
  new_location?: unknown;
  configuration_changed?: unknown;
  can_repair?: unknown;
  can_resume?: unknown;
  resumable_task_ids?: unknown;
  app_profile?: unknown;
};

/** An unrecognized state must never look repairable or already repaired. */
function mapState(raw: unknown): DatabaseRepairState {
  switch (raw) {
    case "not_applicable":
    case "available":
    case "preparing":
    case "ready":
      return raw;
    default:
      return "blocked";
  }
}

function mapReason(raw: unknown): DatabaseRepairReason {
  switch (raw) {
    case "":
    case undefined:
      return "";
    case "legacy_export_source":
    case "unlinked_target":
    case "busy":
    case "binding_required":
    case "invalid_target":
    case "evidence_missing":
    case "evidence_conflict":
    case "copy_unavailable":
    case "target_conflict":
    case "config_changed":
      return raw;
    default:
      return "manual_review";
  }
}

function mapOldCopyStatus(raw: unknown): DatabaseRepairOldCopyStatus {
  switch (raw) {
    case "present":
    case "missing":
    case "unavailable":
    case "changed":
      return raw;
    default:
      return "unchecked";
  }
}

function optionalText(raw: unknown): string | undefined {
  return typeof raw === "string" && raw !== "" ? raw : undefined;
}

function mapTaskIds(raw: unknown): number[] {
  return Array.isArray(raw) ? raw.filter((id): id is number => Number.isSafeInteger(id) && id > 0) : [];
}

function mapOldCopy(raw: OldCopyResponse): DatabaseRepairOldCopy {
  const checkedAt = optionalText(raw.checked_at);
  return {
    status: mapOldCopyStatus(raw.status),
    size: Math.max(0, finiteNumber(raw.size)),
    runId: positiveNumberOrUndefined(raw.run_id),
    location: optionalText(raw.location),
    checkedAt: checkedAt !== undefined && Number.isFinite(Date.parse(checkedAt)) ? checkedAt : undefined,
    integrity: raw.integrity === "passed" || raw.integrity === "failed" ? raw.integrity : "unchecked",
    configurationChanged: raw.configuration_changed === true,
  };
}

function mapDatabaseRepair(raw: DatabaseRepairResponse, taskId: number): DatabaseRepairPreview {
  if (raw.task_id !== taskId) throw new Error("database repair task mismatch");
  const state = mapState(raw.state);
  const revision = optionalText(raw.revision) ?? "";
  const scope = raw.backup_scope;
  return {
    taskId,
    revision,
    state,
    reason: mapReason(raw.reason),
    backupScope: scope === "database_only" || scope === "database_and_files" ? scope : undefined,
    oldCopy: raw.old_copy ? mapOldCopy(raw.old_copy) : undefined,
    affectedTaskIds: mapTaskIds(raw.affected_task_ids),
    // An older server omits the list, which is not the same as an empty one.
    resumableTaskIds: Array.isArray(raw.resumable_task_ids) ? mapTaskIds(raw.resumable_task_ids) : undefined,
    appProfile: optionalText(raw.app_profile),
    currentHosts: raw.current_hosts && typeof raw.current_hosts === "object"
      ? Object.fromEntries(Object.entries(raw.current_hosts).filter(([id, host]) => /^\d+$/.test(id) && typeof host === "string"))
      : undefined,
    newLocation: optionalText(raw.new_location),
    configurationChanged: raw.configuration_changed === true,
    canRepair: raw.can_repair === true && revision !== "" && (
      (state === "available" && (raw.reason === "legacy_export_source" || raw.reason === "unlinked_target")) ||
      (state === "preparing" && raw.reason === "binding_required")
    ),
    canResume: raw.can_resume === true,
  };
}

/** One download grant: the ticket, the budget the server issued it with, and the name to save under. */
export type DatabaseOldCopyTicket = {
  ticket: BackupContentTicket;
  limits: { maxRequestBytes: number; maxCumulativeBytes: number; maxRequests: number };
  filename: "database-backup.sql" | "database-backup.rdb";
};

export type DatabaseOldCopyTicketResult =
  /** The security scan has not finished; no ticket exists yet and the caller may ask again. */
  | { state: "pending" }
  | ({ state: "ready" } & DatabaseOldCopyTicket);

type DatabaseOldCopyTicketResponse = {
  state?: unknown;
  ticket?: unknown;
  max_request_bytes?: unknown;
  max_cumulative_bytes?: unknown;
  max_requests?: unknown;
  filename?: unknown;
};

function positiveInteger(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isSafeInteger(raw) || raw <= 0) {
    throw new Error("invalid database backup ticket response");
  }
  return raw;
}

export function createDatabaseRepairApi() {
  return {
    async getDatabaseRepair(
      token: string,
      taskId: number,
      options?: { signal?: AbortSignal },
    ): Promise<DatabaseRepairPreview> {
      const raw = await request<DatabaseRepairResponse>(`/tasks/${taskId}/database-repair`, {
        token,
        signal: options?.signal,
      });
      return mapDatabaseRepair(raw, taskId);
    },

    /** Prepares a new target for the same task. It never starts a backup. */
    async repairDatabaseBackup(
      token: string,
      taskId: number,
      input: { revision: string; resumeSchedule: boolean },
    ): Promise<DatabaseRepairPreview> {
      const raw = await request<DatabaseRepairResponse>(`/tasks/${taskId}/database-repair`, {
        method: "POST",
        token,
        body: { revision: input.revision, resume_schedule: input.resumeSchedule },
      });
      return mapDatabaseRepair(raw, taskId);
    },

    /** Re-reads the preserved old file against its recorded checksum. */
    async verifyDatabaseOldCopy(token: string, taskId: number): Promise<DatabaseRepairPreview> {
      const raw = await request<DatabaseRepairResponse>(`/tasks/${taskId}/database-repair/verify`, {
        method: "POST",
        token,
      });
      return mapDatabaseRepair(raw, taskId);
    },

    /** Registers the verified old file for delivery and returns its opaque ID. */
    async registerDatabaseOldCopy(
      token: string,
      taskId: number,
      options?: { signal?: AbortSignal },
    ): Promise<string> {
      const raw = await request<{ artifact_id?: unknown }>(`/tasks/${taskId}/database-repair/artifact`, {
        method: "POST",
        token,
        body: {},
        signal: options?.signal,
      });
      const artifactId = mapOpaqueBackupAssetId(raw.artifact_id);
      if (artifactId === null) throw new Error("invalid database backup artifact response");
      return artifactId;
    },

    async issueDatabaseOldCopyTicket(
      token: string,
      artifactId: string,
      stepUpProof: string,
      options?: { signal?: AbortSignal },
    ): Promise<DatabaseOldCopyTicketResult> {
      const raw = await request<DatabaseOldCopyTicketResponse>(
        `/database-backup-artifacts/${artifactId}/delivery-ticket`,
        { method: "POST", token, stepUpProof, body: { schema_version: 1 }, signal: options?.signal },
      );
      if (raw.state === "pending") return { state: "pending" };
      const expected: BackupContentDownloadTicketInput = {
        schemaVersion: 1,
        action: "download",
        renderer: "attachment",
        profile: "original_v1",
        stepUpProof,
      };
      const ticket = raw.state === "ready" ? mapBackupContentTicket(raw.ticket, expected) : null;
      const { filename } = raw;
      if (ticket?.status !== "available" || (filename !== "database-backup.sql" && filename !== "database-backup.rdb")) {
        throw new Error("invalid database backup ticket response");
      }
      return {
        state: "ready",
        ticket: ticket.value,
        limits: {
          maxRequestBytes: positiveInteger(raw.max_request_bytes),
          maxCumulativeBytes: positiveInteger(raw.max_cumulative_bytes),
          maxRequests: positiveInteger(raw.max_requests),
        },
        filename,
      };
    },
  };
}
