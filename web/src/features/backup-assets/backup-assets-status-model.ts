import {
  BACKUP_GA_CAPABILITIES,
  type BackupGaCapability,
  type BackupGaIssue,
  type BackupGaIssueCode,
  type BackupGaReadiness,
  type BackupGaState,
} from "@/lib/api/backup-ga-api";

export const BACKUP_ASSETS_STATUS_ID = "backup-assets-ga";
export const BACKUP_ASSETS_SETTINGS_ID = "backup-assets-settings";
export const BACKUP_ASSETS_STATUS_HREF = `/app/backups/overview#${BACKUP_ASSETS_STATUS_ID}`;
export const BACKUP_ASSETS_SETTINGS_HREF = `/app/backups/overview#${BACKUP_ASSETS_SETTINGS_ID}`;

export type BackupAssetsIssueTone = "critical" | "warning" | "neutral";

/** Most urgent first: what can stop a backup precedes what only limits file access. */
const ISSUE_ORDER: readonly BackupGaIssueCode[] = [
  "backup_blocked",
  "repository_mismatch",
  "keys_unavailable",
  "configuration_invalid",
  "inventory_failed",
  "activation_failed",
  "legacy_backup_at_risk",
  "retention_paused",
  "unknown",
  "unlinked",
  "shared_repository",
  "unsupported",
];

export const BACKUP_ASSETS_ISSUE_TONE: Record<BackupGaIssueCode, BackupAssetsIssueTone> = {
  backup_blocked: "critical",
  repository_mismatch: "critical",
  keys_unavailable: "warning",
  configuration_invalid: "warning",
  inventory_failed: "warning",
  activation_failed: "warning",
  legacy_backup_at_risk: "warning",
  retention_paused: "warning",
  unknown: "warning",
  unlinked: "neutral",
  shared_repository: "neutral",
  unsupported: "neutral",
};

export const BACKUP_ASSETS_STATE_TONE: Record<BackupGaState, "success" | "info" | "warning" | "neutral" | "destructive"> = {
  running: "success",
  checking: "info",
  partial: "warning",
  blocked: "destructive",
  disabled: "neutral",
};

/** Capabilities an issue is known to withhold from its own tasks. Codes that prove nothing more list nothing. */
const ISSUE_WITHHOLDS: Record<BackupGaIssueCode, readonly BackupGaCapability[]> = {
  unlinked: ["browse", "search", "content"],
  unsupported: [],
  retention_paused: ["retention"],
  backup_blocked: [],
  legacy_backup_at_risk: [],
  repository_mismatch: [],
  shared_repository: [],
  inventory_failed: [],
  configuration_invalid: [],
  keys_unavailable: [],
  activation_failed: [],
  unknown: [],
};

export interface BackupAssetsCapabilityGroups {
  available: BackupGaCapability[];
  /** Missing although nothing turned it off: a real limitation. */
  unavailable: BackupGaCapability[];
  /** Off by configuration. */
  turnedOff: BackupGaCapability[];
}

export function groupBackupAssetsCapabilities(status: BackupGaReadiness): BackupAssetsCapabilityGroups {
  const optionalDisabled: readonly BackupGaCapability[] = status.optionalDisabled;
  const groups: BackupAssetsCapabilityGroups = { available: [], unavailable: [], turnedOff: [] };
  for (const capability of BACKUP_GA_CAPABILITIES) {
    const group = status.capabilities[capability]
      ? "available"
      : optionalDisabled.includes(capability) ? "turnedOff" : "unavailable";
    groups[group].push(capability);
  }
  return groups;
}

export function sortBackupAssetsIssues(issues: readonly BackupGaIssue[]): BackupGaIssue[] {
  return [...issues].sort((a, b) => ISSUE_ORDER.indexOf(a.code) - ISSUE_ORDER.indexOf(b.code));
}

export type BackupAssetsTaskIssues = ReadonlyMap<number, readonly BackupGaIssueCode[]>;

/** Issues by the task they name, built from the one shared status read. */
export function indexBackupAssetsTaskIssues(status: BackupGaReadiness | null): BackupAssetsTaskIssues {
  const byTask = new Map<number, BackupGaIssueCode[]>();
  for (const issue of sortBackupAssetsIssues(status?.issues ?? [])) {
    for (const taskId of issue.taskIds) {
      const codes = byTask.get(taskId);
      if (!codes) byTask.set(taskId, [issue.code]);
      else if (!codes.includes(issue.code)) codes.push(issue.code);
    }
  }
  return byTask;
}

/**
 * What is known not to work for one task: its own issues plus whatever the service itself fails to provide.
 * It never claims that the rest works; the server still decides each request.
 */
export function unavailableTaskCapabilities(
  codes: readonly BackupGaIssueCode[],
  status: BackupGaReadiness | null,
): BackupGaCapability[] {
  const unavailable = status === null ? [] : groupBackupAssetsCapabilities(status).unavailable;
  return BACKUP_GA_CAPABILITIES.filter((capability) =>
    unavailable.includes(capability) || codes.some((code) => ISSUE_WITHHOLDS[code].includes(capability)));
}

/** Tasks page limited to the given tasks; without any, the whole list. */
export function backupAssetsTasksHref(taskIds: readonly number[]): string {
  return taskIds.length === 0 ? "/app/tasks" : `/app/tasks?taskIds=${taskIds.join(",")}`;
}
