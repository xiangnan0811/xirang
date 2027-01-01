import {
  draftsToConfig,
  newSourceDraft,
  sameComposedDrafts,
  sourcesToDrafts,
  type ComposedSourceDraft,
} from "@/components/task-create-dialog.composed.utils";
import type {
  NewTaskInput,
  PolicyRecord,
  ResticRepositoryVersion,
  TaskExecutorType,
  TaskRecord,
  UpdateTaskInput,
} from "@/types/domain";

export type BackupObject = "files" | "database" | "composed" | "command";
export type FilesMethod = "rsync" | "restic" | "rclone";
/** `service` is a whole database server, which only a policy can export. */
export type DatabaseKind = "postgres" | "sqlite" | "service";
export type ScheduleMode = "manual" | "scheduled" | "after";

/** Prefill handed over by another page; the node is selected only once it is visible in the list. */
export type InitialBackup = {
  nodeId: number;
  source?: "files" | "sqlite" | "postgres" | "composed";
  sourcePath?: string;
  origin?: "docker";
};

/**
 * Everything typed in the editor. Each object and schedule mode keeps its own fields, so switching away and back
 * restores them; only the fields of the current choice are submitted.
 */
export type TaskDraft = {
  name: string;
  nodeId: string;
  policyId: string;
  backupObject: BackupObject;
  filesMethod: FilesMethod;
  databaseKind: DatabaseKind;
  rsyncSource: string;
  rcloneTarget: string;
  command: string;
  resticPassword: string;
  resticPasswordConfigured: boolean;
  resticExcludePatterns: string;
  resticRepositoryVersion: "" | "1" | "2";
  rcloneBandwidthLimit: string;
  rcloneTransfers: string;
  postgresSource: ComposedSourceDraft;
  sqliteSource: ComposedSourceDraft;
  composedSourcesVersion: 1 | 2;
  composedSources: ComposedSourceDraft[];
  scheduleMode: ScheduleMode;
  cronSpec: string;
  dependsOnTaskId: string;
};

export const defaultTaskDraft: TaskDraft = {
  name: "",
  nodeId: "",
  policyId: "",
  backupObject: "files",
  filesMethod: "rsync",
  databaseKind: "postgres",
  rsyncSource: "",
  rcloneTarget: "",
  command: "",
  resticPassword: "",
  resticPasswordConfigured: false,
  resticExcludePatterns: "",
  resticRepositoryVersion: "",
  rcloneBandwidthLimit: "",
  rcloneTransfers: "",
  postgresSource: newSourceDraft("postgres", []),
  sqliteSource: newSourceDraft("sqlite", []),
  composedSourcesVersion: 1,
  composedSources: [],
  scheduleMode: "manual",
  cronSpec: "",
  dependsOnTaskId: "",
};

/** The empty form for a prefilled backup. The path always stays visible somewhere, whatever the source type. */
export function draftFromInitialBackup(
  source: InitialBackup["source"],
  sourcePath: string | undefined,
): TaskDraft {
  const path = sourcePath ?? "";
  switch (source) {
    case "sqlite":
      return {
        ...defaultTaskDraft,
        backupObject: "database",
        databaseKind: "sqlite",
        sqliteSource: { ...defaultTaskDraft.sqliteSource, path },
      };
    case "postgres":
      return { ...defaultTaskDraft, backupObject: "database", databaseKind: "postgres", rsyncSource: path };
    case "composed":
      return {
        ...defaultTaskDraft,
        backupObject: "composed",
        composedSources: path ? [{ ...newSourceDraft("files", []), path }] : [],
      };
    default:
      return { ...defaultTaskDraft, rsyncSource: path };
  }
}

export function draftExecutor(draft: Pick<TaskDraft, "backupObject" | "filesMethod">): TaskExecutorType {
  switch (draft.backupObject) {
    case "files":
      return draft.filesMethod;
    case "command":
      return "command";
    default:
      return "composed";
  }
}

/** The source rows the current object submits. */
export function draftSources(draft: TaskDraft): ComposedSourceDraft[] {
  if (draft.backupObject === "composed") return draft.composedSources;
  if (draft.backupObject !== "database" || draft.databaseKind === "service") return [];
  return [draft.databaseKind === "sqlite" ? draft.sqliteSource : draft.postgresSource];
}

/** Composed tasks cannot follow another task, so that choice does not apply to them. */
export function draftScheduleMode(draft: TaskDraft): ScheduleMode {
  return draft.scheduleMode === "after" && draftExecutor(draft) === "composed" ? "manual" : draft.scheduleMode;
}

export function draftSchedule(draft: TaskDraft): { cronSpec: string; dependsOnTaskId: number | null } {
  const mode = draftScheduleMode(draft);
  return {
    cronSpec: mode === "scheduled" ? draft.cronSpec.trim() : "",
    dependsOnTaskId: mode === "after" ? toNumberOrNull(draft.dependsOnTaskId) : null,
  };
}

/** Composed tasks cannot be linked to a policy. */
export function draftPolicyId(draft: TaskDraft): number | null {
  return draftExecutor(draft) === "composed" ? null : toNumberOrNull(draft.policyId);
}

export function toNumberOrNull(value: string): number | null {
  const parsed = Number(value);
  if (!Number.isFinite(parsed) || parsed <= 0) {
    return null;
  }
  return parsed;
}

function parseExcludePatterns(raw: string): string[] {
  return raw.split("\n").map((pattern) => pattern.trim()).filter(Boolean);
}

function sameStringList(left: string[], right: string[]): boolean {
  return left.length === right.length && left.every((item, index) => item === right[index]);
}

function sameSchedule(left: TaskDraft, right: TaskDraft): boolean {
  const a = draftSchedule(left);
  const b = draftSchedule(right);
  return draftScheduleMode(left) === draftScheduleMode(right)
    && a.cronSpec === b.cronSpec
    && a.dependsOnTaskId === b.dependsOnTaskId;
}

/** Fields that only mean something together; a merge takes one side's whole group. */
const OBJECT_FIELDS = ["backupObject", "filesMethod", "databaseKind"] as const;
const SCHEDULE_FIELDS = ["scheduleMode", "cronSpec", "dependsOnTaskId"] as const;
const COMPOSED_FIELDS = ["composedSourcesVersion", "composedSources"] as const;

export function mergeTaskDraftThreeWay(
  currentDraft: TaskDraft,
  previousBaseline: TaskDraft,
  latestDraft: TaskDraft,
): { mergedDraft: TaskDraft; scheduleConflict: boolean } {
  const grouped: ReadonlySet<string> = new Set([...OBJECT_FIELDS, ...SCHEDULE_FIELDS, ...COMPOSED_FIELDS]);
  const merged: TaskDraft = { ...latestDraft };
  const take = <K extends keyof TaskDraft>(key: K) => { merged[key] = currentDraft[key]; };

  for (const key of Object.keys(latestDraft) as Array<keyof TaskDraft>) {
    if (grouped.has(key)) continue;
    const edited = key === "postgresSource" || key === "sqliteSource"
      ? !sameComposedDrafts([currentDraft[key]], [previousBaseline[key]])
      : currentDraft[key] !== previousBaseline[key];
    if (edited) take(key);
  }
  const composedEdited = currentDraft.composedSourcesVersion !== previousBaseline.composedSourcesVersion
    || !sameComposedDrafts(
      currentDraft.composedSources,
      previousBaseline.composedSources,
      currentDraft.composedSourcesVersion,
    );
  if (composedEdited) COMPOSED_FIELDS.forEach(take);
  if (OBJECT_FIELDS.some((key) => currentDraft[key] !== previousBaseline[key])) OBJECT_FIELDS.forEach(take);

  const localEditedSchedule = !sameSchedule(currentDraft, previousBaseline);
  if (localEditedSchedule) SCHEDULE_FIELDS.forEach(take);

  return {
    mergedDraft: merged,
    scheduleConflict: localEditedSchedule
      && !sameSchedule(latestDraft, previousBaseline)
      && !sameSchedule(merged, latestDraft),
  };
}

function resticSettingsFromTask(task: TaskRecord): { excludePatterns: string; repositoryVersion: TaskDraft["resticRepositoryVersion"] } {
  const settings = task.executorType === "restic" ? task.executorSettings : undefined;
  if (!settings || !("excludePatterns" in settings)) {
    return { excludePatterns: "", repositoryVersion: "" };
  }
  const version = settings.repositoryVersion;
  return {
    excludePatterns: settings.excludePatterns.join("\n"),
    repositoryVersion: version === 1 ? "1" : version === 2 ? "2" : "",
  };
}

function rcloneSettingsFromTask(task: TaskRecord): { bandwidthLimit: string; transfers: string } {
  const settings = task.executorType === "rclone" ? task.executorSettings : undefined;
  if (!settings || !("bandwidthLimit" in settings)) {
    return { bandwidthLimit: "", transfers: "" };
  }
  return {
    bandwidthLimit: settings.bandwidthLimit,
    transfers: settings.transfers > 0 ? String(settings.transfers) : "",
  };
}

/** The object and method that produce this executor. A composed task is always edited as its full source list. */
export function executorChoice(executor: TaskExecutorType): Pick<TaskDraft, "backupObject" | "filesMethod"> {
  switch (executor) {
    case "command":
      return { backupObject: "command", filesMethod: "rsync" };
    case "composed":
      return { backupObject: "composed", filesMethod: "rsync" };
    default:
      return { backupObject: "files", filesMethod: executor };
  }
}

export function taskRecordToDraft(task: TaskRecord): TaskDraft {
  const restic = resticSettingsFromTask(task);
  const rclone = rcloneSettingsFromTask(task);
  const executor = task.executorType ?? "rsync";
  return {
    ...defaultTaskDraft,
    ...executorChoice(executor),
    name: task.name ?? task.policyName ?? "",
    nodeId: task.nodeId ? String(task.nodeId) : "",
    policyId: task.policyId ? String(task.policyId) : "",
    rsyncSource: task.rsyncSource ?? "",
    rcloneTarget: executor === "rclone" ? task.rsyncTarget ?? "" : "",
    command: task.command ?? "",
    resticPasswordConfigured: task.executorSecretsConfigured?.repositoryPassword === true,
    resticExcludePatterns: restic.excludePatterns,
    resticRepositoryVersion: restic.repositoryVersion,
    rcloneBandwidthLimit: rclone.bandwidthLimit,
    rcloneTransfers: rclone.transfers,
    composedSourcesVersion: executor === "composed" && task.backupSources?.version === 2 ? 2 : 1,
    composedSources: executor === "composed" ? sourcesToDrafts(task.backupSources) : [],
    scheduleMode: task.dependsOnTaskId ? "after" : task.cronSpec?.trim() ? "scheduled" : "manual",
    cronSpec: task.cronSpec ?? "",
    dependsOnTaskId: task.dependsOnTaskId ? String(task.dependsOnTaskId) : "",
  };
}

export type PolicyManagedSource = "database_only" | "directory";

/** The bound policy owns the source of a task it generated; a manual or relinked task owns its own. */
export function policyManagedSource(
  task: TaskRecord | null,
  draft: TaskDraft,
  policies: PolicyRecord[],
): PolicyManagedSource | null {
  if (
    task?.source !== "policy"
    || !task.policyId
    || draft.policyId !== String(task.policyId)
    || draftExecutor(draft) !== "rsync"
  ) {
    return null;
  }
  const policy = policies.find((item) => item.id === task.policyId);
  // Only a database-only policy generates an Rsync task without a source, even while policies are unavailable.
  if (policy ? policy.backupScope === "database_only" : !task.rsyncSource?.trim()) return "database_only";
  return policy?.backupScope === "database_and_files" || policy?.legacyExportSource ? "directory" : null;
}

/**
 * Whether the policy exports a database for the tasks it generates. A task linked by hand never gets that export.
 * An old policy without a scope counts too: whether its stored hook is the generated one cannot be told here.
 */
export function policyExportsDatabase(policy: PolicyRecord): boolean {
  return Boolean(policy.backupScope || policy.appProfile);
}

export function isManagedRclone(task: TaskRecord | null | undefined): boolean {
  return task?.executorType === "rclone"
    && task.rclonePublication?.mode !== undefined
    && task.rclonePublication.mode !== "legacy_mutable";
}

function parseTransfersField(value: string): number {
  const trimmed = value.trim();
  if (trimmed === "") {
    return 0;
  }
  const parsed = Number(trimmed);
  return Number.isInteger(parsed) && parsed >= 0 ? parsed : 0;
}

function parseRepositoryVersion(value: TaskDraft["resticRepositoryVersion"]): ResticRepositoryVersion | null {
  if (value === "1") return 1;
  if (value === "2") return 2;
  return null;
}

export function buildCreateInput(draft: TaskDraft, nodeId: number): NewTaskInput {
  const executorType = draftExecutor(draft);
  let executorConfig: string | undefined;
  if (executorType === "restic") {
    const config: Record<string, unknown> = {
      repository_password: draft.resticPassword,
      exclude_patterns: parseExcludePatterns(draft.resticExcludePatterns),
    };
    const version = parseRepositoryVersion(draft.resticRepositoryVersion);
    if (version !== null) {
      config.repository_version = version;
    }
    executorConfig = JSON.stringify(config);
  } else if (executorType === "rclone") {
    const transfers = toNumberOrNull(draft.rcloneTransfers);
    const config: Record<string, unknown> = {};
    const bandwidth = draft.rcloneBandwidthLimit.trim();
    if (bandwidth) {
      config.bandwidth_limit = bandwidth;
    }
    if (transfers !== null) {
      config.transfers = transfers;
    }
    executorConfig = JSON.stringify(config);
  }

  return {
    name: draft.name.trim(),
    nodeId,
    policyId: draftPolicyId(draft),
    executorType,
    command: executorType === "command" ? draft.command.trim() || undefined : undefined,
    rsyncSource: draft.backupObject === "files" ? draft.rsyncSource.trim() || undefined : undefined,
    rsyncTarget: executorType === "rclone" ? draft.rcloneTarget.trim() || undefined : undefined,
    executorConfig,
    backupSources: executorType === "composed"
      ? draftsToConfig(draftSources(draft), draft.backupObject === "database" ? 1 : draft.composedSourcesVersion)
      : undefined,
    ...draftSchedule(draft),
  };
}

/** Only fields that differ from the loaded task; an untouched schedule is never sent. */
export function buildUpdateInput(
  task: TaskRecord,
  draft: TaskDraft,
  nodeId: number,
  composedSourcesEditable: boolean,
): UpdateTaskInput {
  const baseline = taskRecordToDraft(task);
  const managedRclone = isManagedRclone(task);
  const executorType = draftExecutor(draft);
  const input: UpdateTaskInput = {
    expectedRevision: task.revision ?? "",
  };

  const name = draft.name.trim();
  if (name !== baseline.name.trim()) {
    input.name = name;
  }
  if (nodeId !== toNumberOrNull(baseline.nodeId)) {
    input.nodeId = nodeId;
  }
  const policyId = draftPolicyId(draft);
  if (executorType !== "composed" && policyId !== toNumberOrNull(baseline.policyId)) {
    input.policyId = policyId;
  }
  if (executorType !== draftExecutor(baseline)) {
    input.executorType = executorType;
  }
  if (executorType === "command" && draft.command.trim() !== baseline.command.trim()) {
    input.command = draft.command.trim();
  }
  if (draft.backupObject === "files" && draft.rsyncSource.trim() !== baseline.rsyncSource.trim()) {
    input.rsyncSource = draft.rsyncSource.trim();
  }
  if (executorType === "rclone" && !managedRclone && draft.rcloneTarget.trim() !== baseline.rcloneTarget.trim()) {
    input.rsyncTarget = draft.rcloneTarget.trim();
  }

  const schedule = draftSchedule(draft);
  const savedSchedule = draftSchedule(baseline);
  if (schedule.dependsOnTaskId !== savedSchedule.dependsOnTaskId) {
    input.dependsOnTaskId = schedule.dependsOnTaskId;
  }
  if (schedule.cronSpec !== savedSchedule.cronSpec
    || (schedule.dependsOnTaskId !== null && schedule.dependsOnTaskId !== savedSchedule.dependsOnTaskId)) {
    input.cronSpec = schedule.cronSpec;
  }

  if (executorType === "restic") {
    const excludePatterns = parseExcludePatterns(draft.resticExcludePatterns);
    const repositoryVersion = parseRepositoryVersion(draft.resticRepositoryVersion);
    const settings: NonNullable<UpdateTaskInput["executorSettings"]> = {};
    if (!sameStringList(excludePatterns, parseExcludePatterns(baseline.resticExcludePatterns))) {
      settings.excludePatterns = excludePatterns;
    }
    if (repositoryVersion !== parseRepositoryVersion(baseline.resticRepositoryVersion)) {
      settings.repositoryVersion = repositoryVersion;
    }
    if (Object.keys(settings).length > 0) {
      input.executorSettings = settings;
    }
    if (draft.resticPassword.trim() !== "") {
      input.executorSecrets = { repositoryPassword: draft.resticPassword };
    }
  } else if (executorType === "rclone" && !managedRclone) {
    const bandwidth = draft.rcloneBandwidthLimit.trim();
    const transfers = parseTransfersField(draft.rcloneTransfers);
    const settings: NonNullable<UpdateTaskInput["executorSettings"]> = {};
    if (bandwidth !== baseline.rcloneBandwidthLimit.trim()) {
      settings.bandwidthLimit = bandwidth;
    }
    if (transfers !== parseTransfersField(baseline.rcloneTransfers)) {
      settings.transfers = transfers;
    }
    if (Object.keys(settings).length > 0) {
      input.executorSettings = settings;
    }
  }

  if (
    executorType === "composed"
    && composedSourcesEditable
    && (draft.composedSourcesVersion !== baseline.composedSourcesVersion
      || !sameComposedDrafts(draft.composedSources, baseline.composedSources, draft.composedSourcesVersion))
  ) {
    input.backupSources = draftsToConfig(draft.composedSources, draft.composedSourcesVersion);
  }

  return input;
}

export type TaskDraftErrorField =
  | "nodeId" | "source" | "target" | "command" | "password" | "cronSpec" | "dependsOn" | "name";
export type TaskDraftErrors = Partial<Record<TaskDraftErrorField, string | null>>;
