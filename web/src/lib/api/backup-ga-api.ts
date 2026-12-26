import { request } from "./core";
import { finiteInteger } from "./lifecycle-integers";

export type BackupGaInstallationClass = "fresh" | "existing";
export type BackupGaReadinessStatus = "unknown" | "blocked" | "ready" | "acknowledged";
export type BackupGaConflictKind =
  | "shared_restic_identity"
  | "task_repository_mismatch"
  | "capability_gap"
  | "command_unsupported";

export type BackupGaState = "disabled" | "checking" | "running" | "partial" | "blocked";
export type BackupGaSource = "db" | "env" | "default";
export type BackupGaAction = "enable" | "disable" | "retry";
export type BackupGaIssueAction = "none" | "tasks" | "repositories" | "retry" | "settings";
/** `unknown` stands for a code this client does not know, so a reported problem is never dropped. */
export type BackupGaIssueCode =
  | "inventory_failed"
  | "configuration_invalid"
  | "keys_unavailable"
  | "activation_failed"
  | "backup_blocked"
  | "legacy_backup_at_risk"
  | "repository_mismatch"
  | "unlinked"
  | "unsupported"
  | "retention_paused"
  | "shared_repository"
  | "unknown";

export const BACKUP_GA_CAPABILITIES = [
  "browse", "search", "content", "publication", "recovery", "export", "retention",
] as const;
export type BackupGaCapability = (typeof BACKUP_GA_CAPABILITIES)[number];
export type BackupGaCapabilities = Record<BackupGaCapability, boolean>;
export type BackupGaOptionalCapability = Extract<BackupGaCapability, "recovery" | "export">;

export interface BackupGaIssue {
  code: BackupGaIssueCode;
  taskIds: number[];
  action: BackupGaIssueAction;
}

export interface BackupGaCounts {
  candidates: number;
  conflicts: number;
  unsupported: number;
  capabilityGaps: number;
}

export interface BackupGaConflict {
  kind: BackupGaConflictKind;
  taskIds: number[];
  repositoryId: string;
  stableReasonCode: string;
}

export interface BackupGaReadiness {
  schemaVersion: 2;
  requested: boolean;
  source: BackupGaSource;
  state: BackupGaState;
  capabilities: BackupGaCapabilities;
  /** Capabilities that are off because they are configured off, not because something failed. */
  optionalDisabled: BackupGaOptionalCapability[];
  issues: BackupGaIssue[];
  lastCheckedAt: string | null;
  retrying: boolean;
  /** Everything the server lets this administrator do now; anything absent is not offered. */
  actions: BackupGaAction[];
  class: BackupGaInstallationClass;
  status: BackupGaReadinessStatus;
  inventoryComplete: boolean;
  inventoryDigest: string;
  exportRootValid: boolean;
  keyDomainsReady: boolean;
  workerOptional: boolean;
  counts: BackupGaCounts;
  conflicts: BackupGaConflict[];
}

type RawObject = Record<string, unknown>;

const STATES: readonly BackupGaState[] = ["disabled", "checking", "running", "partial", "blocked"];
const SOURCES: readonly BackupGaSource[] = ["db", "env", "default"];
const ACTIONS: readonly BackupGaAction[] = ["enable", "disable", "retry"];
const OPTIONAL_CAPABILITIES: readonly BackupGaOptionalCapability[] = ["recovery", "export"];
const ISSUE_ACTIONS: readonly BackupGaIssueAction[] = ["none", "tasks", "repositories", "retry", "settings"];
const ISSUE_CODES: readonly BackupGaIssueCode[] = [
  "inventory_failed", "configuration_invalid", "keys_unavailable", "activation_failed", "backup_blocked",
  "legacy_backup_at_risk", "repository_mismatch", "unlinked", "unsupported", "retention_paused", "shared_repository",
];
const CLASSES: readonly BackupGaInstallationClass[] = ["fresh", "existing"];
const STATUSES: readonly BackupGaReadinessStatus[] = ["unknown", "blocked", "ready", "acknowledged"];
const CONFLICT_KINDS: readonly BackupGaConflictKind[] = [
  "shared_restic_identity", "task_repository_mismatch", "capability_gap", "command_unsupported",
];

function isRawObject(value: unknown): value is RawObject {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function member<T extends string>(values: readonly T[], value: unknown): T | null {
  return values.find((candidate) => candidate === value) ?? null;
}

function opaqueRepositoryId(value: unknown): string {
  return typeof value === "string" && /^[0-9a-f]{32}$/.test(value) ? value : "";
}

function inventoryDigest(value: unknown): string {
  return typeof value === "string" && /^[0-9a-f]{64}$/.test(value) ? value : "";
}

function mapTaskIds(value: unknown): number[] {
  if (!Array.isArray(value)) return [];
  const ids = value.flatMap((item) => {
    const parsed = finiteInteger(item, 1);
    return parsed === null ? [] : [parsed];
  });
  return [...new Set(ids)].sort((a, b) => a - b);
}

function mapCounts(value: unknown): BackupGaCounts {
  const raw = isRawObject(value) ? value : {};
  return {
    candidates: Math.max(0, finiteInteger(raw.candidates, 0) ?? 0),
    conflicts: Math.max(0, finiteInteger(raw.conflicts, 0) ?? 0),
    unsupported: Math.max(0, finiteInteger(raw.unsupported, 0) ?? 0),
    capabilityGaps: Math.max(0, finiteInteger(raw.capability_gaps, 0) ?? 0),
  };
}

function mapConflict(value: unknown): BackupGaConflict | null {
  if (!isRawObject(value)) return null;
  const kind = member(CONFLICT_KINDS, value.kind);
  if (kind === null) return null;
  return {
    kind,
    taskIds: mapTaskIds(value.task_ids),
    repositoryId: opaqueRepositoryId(value.repository_id),
    stableReasonCode: typeof value.stable_reason_code === "string" ? value.stable_reason_code : "",
  };
}

function mapIssue(value: unknown): BackupGaIssue | null {
  if (!isRawObject(value)) return null;
  return {
    code: member(ISSUE_CODES, value.code) ?? "unknown",
    taskIds: mapTaskIds(value.task_ids),
    action: member(ISSUE_ACTIONS, value.action) ?? "none",
  };
}

function mapList<T>(value: unknown, map: (item: unknown) => T | null): T[] {
  if (!Array.isArray(value)) return [];
  return value.flatMap((item) => {
    const mapped = map(item);
    return mapped === null ? [] : [mapped];
  });
}

/** A capability the server did not report as true is not available. */
function mapCapabilities(value: unknown): BackupGaCapabilities {
  const raw = isRawObject(value) ? value : {};
  return {
    browse: raw.browse === true,
    search: raw.search === true,
    content: raw.content === true,
    publication: raw.publication === true,
    recovery: raw.recovery === true,
    export: raw.export === true,
    retention: raw.retention === true,
  };
}

export function mapBackupGaReadiness(raw: unknown): BackupGaReadiness {
  if (!isRawObject(raw) || raw.schema_version !== 2 || typeof raw.requested !== "boolean") {
    throw new Error("backup GA readiness payload is invalid");
  }
  const state = member(STATES, raw.state);
  const source = member(SOURCES, raw.source);
  const installation = member(CLASSES, raw.class);
  const status = member(STATUSES, raw.status);
  if (state === null || source === null || installation === null || status === null) {
    throw new Error("backup GA readiness payload is invalid");
  }
  const checkedAt = typeof raw.last_checked_at === "string" && !Number.isNaN(Date.parse(raw.last_checked_at))
    ? raw.last_checked_at
    : null;
  return {
    schemaVersion: 2,
    requested: raw.requested,
    source,
    state,
    capabilities: mapCapabilities(raw.capabilities),
    optionalDisabled: mapList(raw.optional_disabled, (item) => member(OPTIONAL_CAPABILITIES, item)),
    issues: mapList(raw.issues, mapIssue),
    lastCheckedAt: checkedAt,
    retrying: raw.retrying === true,
    actions: mapList(raw.actions, (item) => member(ACTIONS, item)),
    class: installation,
    status,
    inventoryComplete: raw.inventory_complete === true,
    inventoryDigest: inventoryDigest(raw.inventory_digest),
    exportRootValid: raw.export_root_valid === true,
    keyDomainsReady: raw.key_domains_ready === true,
    workerOptional: raw.worker_optional === true,
    counts: mapCounts(raw.counts),
    conflicts: mapList(raw.conflicts, mapConflict),
  };
}

export function createBackupGaApi() {
  return {
    async getReadiness(token: string, signal?: AbortSignal): Promise<BackupGaReadiness> {
      return mapBackupGaReadiness(await request("/settings/backup-assets/ga/readiness", { token, signal }));
    },
    /** Asks the server to check again; it never confirms or links anything. */
    async runInventory(token: string, signal?: AbortSignal): Promise<BackupGaReadiness> {
      return mapBackupGaReadiness(
        await request("/settings/backup-assets/ga/inventory", { method: "POST", token, signal }),
      );
    },
    async setEnabled(token: string, enabled: boolean, signal?: AbortSignal): Promise<void> {
      await request("/settings", {
        method: "PUT",
        token,
        body: { "backup_assets.enabled": enabled ? "true" : "false" },
        signal,
      });
    },
  };
}

export type BackupGaApi = ReturnType<typeof createBackupGaApi>;
