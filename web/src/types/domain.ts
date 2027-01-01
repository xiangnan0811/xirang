export type NodeStatus = "online" | "offline" | "warning";
export type NodeAuthType = "key" | "password";

export type TaskStatus =
  | "running"
  | "pending"
  | "failed"
  | "success"
  | "retrying"
  | "canceled"
  | "warning"
  | "skipped";

export type TaskExecutorType = "rsync" | "command" | "restic" | "rclone" | "composed";
export type ResticRepositoryVersion = 1 | 2;

export interface ResticExecutorSettings {
  excludePatterns: string[];
  repositoryVersion: ResticRepositoryVersion | null;
}

export interface RcloneExecutorSettings {
  bandwidthLimit: string;
  transfers: number;
}

export type TaskExecutorSettings = ResticExecutorSettings | RcloneExecutorSettings;

export interface TaskExecutorSecretsConfigured {
  repositoryPassword: boolean;
}

export interface UpdateTaskExecutorSettings {
  excludePatterns?: string[];
  repositoryVersion?: ResticRepositoryVersion | null;
  bandwidthLimit?: string;
  transfers?: number;
}

export interface UpdateTaskExecutorSecrets {
  repositoryPassword?: string;
}

export type BackupSourceKind = "files" | "sqlite" | "postgres";

/** File tree captured into `output`; `excludes` are rsync patterns relative to `path`. */
export interface FilesBackupSource {
  id: string;
  kind: "files";
  path: string;
  output: string;
  excludes: string[];
}

/** Consistent SQLite copy of the database file at `path`, written to `output`. */
export interface SqliteBackupSource {
  id: string;
  kind: "sqlite";
  path: string;
  output: string;
}

/** Logical dump of `database` through a postgres/docker-postgres app credential. */
export interface PostgresBackupSource {
  id: string;
  kind: "postgres";
  credentialId: number;
  database: string;
  output: string;
}

export type BackupSourceV1 = FilesBackupSource | SqliteBackupSource | PostgresBackupSource;

export type BackupSourceV2 =
  | (FilesBackupSource & { nodeId: number; pauseWriters?: boolean; pauseTargets?: string[] })
  | (SqliteBackupSource & { nodeId: number })
  | (PostgresBackupSource & { nodeId: number });

export type BackupSource = BackupSourceV1 | BackupSourceV2;

export type BackupSourcesConfig =
  | { version: 1; sources: BackupSourceV1[] }
  | { version: 2; sources: BackupSourceV2[] };

export type ComposeImageBytesScope = "project_images" | "unknown";

export type ComposeImageStatus = "copy_planned" | "download_required" | "unknown";

export type ComposeConfigStatus = "seal_planned" | "unavailable" | "unknown";

export type ComposeMissingItem =
  | "config"
  | "secret"
  | "mount"
  | "image"
  | "architecture"
  | "dependency"
  | "encryption"
  | "project"
  | "unknown";

/** One exclusive app service candidate returned by preflight. Never render or expose `token`. */
export interface ComposePauseCandidate {
  service: string;
  token: string;
}

/** Read-only Compose discovery facts returned by preflight; absent optional fields mean unconfirmed. */
export interface ComposeDiscoverySummary {
  projects: number;
  services: number;
  namedVolumes: number;
  images: number;
  ready: boolean;
  imageBytes?: number;
  imageBytesScope?: ComposeImageBytesScope;
  imageStatus?: ComposeImageStatus;
  configFiles?: number;
  secretFiles?: number;
  encryptionAvailable?: boolean;
  configStatus?: ComposeConfigStatus;
  missing?: ComposeMissingItem[];
  pauseCandidates?: ComposePauseCandidate[];
}

export type ComposedPreflightCode =
  | "invalid_config"
  | "source_unavailable"
  | "credential_unavailable"
  | "unsupported"
  | "tool_unavailable"
  | "application_incomplete"
  | "unknown";

export type ComposedPreflightSourceResult =
  | { id: string; status: "ready"; compose?: ComposeDiscoverySummary }
  | { id: string; status: "blocked"; code: ComposedPreflightCode; compose?: ComposeDiscoverySummary };

export interface ComposedPreflightResult {
  ready: boolean;
  sources: ComposedPreflightSourceResult[];
}

export type AlertSeverity = "critical" | "warning" | "info";
export type AlertStatus = "open" | "acked" | "resolved";
export type IntegrationType = "email" | "slack" | "telegram" | "webhook" | "feishu" | "dingtalk" | "wecom";
export type SSHKeyType = "auto" | "rsa" | "ed25519" | "ecdsa";

const SSH_KEY_TYPES: ReadonlySet<string> = new Set<SSHKeyType>(["rsa", "ed25519", "ecdsa"]);

export function parseSSHKeyType(value: string): SSHKeyType {
  return SSH_KEY_TYPES.has(value) ? (value as SSHKeyType) : "auto";
}

export interface OverviewStats {
  activePolicies: number | null;
}

export interface OverviewSummary {
  activePolicies: number;
}

export type OverviewTrafficWindow = "1h" | "24h" | "7d";

export interface OverviewTrafficPoint {
  timestamp: string;
  timestampMs: number;
  label: string;
  throughputMbps: number;
  sampleCount: number;
  activeTaskCount: number;
  startedCount: number;
  failedCount: number;
  partial?: boolean;
  /** Bucket may be missing rows because a server query hit its row cap; OR of the per-source flags when present. */
  incomplete?: boolean;
  /** Present only as true: the sample query cut off inside this bucket, so throughput and active-task counts may be missing rows. */
  samplesIncomplete?: true;
  /** Present only as true: the started-run query cut off inside this bucket, so the started count may be low. */
  startedIncomplete?: true;
  /** Present only as true: the failed-run query cut off inside this bucket, so the failed count may be low. */
  failedIncomplete?: true;
}

export interface OverviewTrafficSeries {
  window: OverviewTrafficWindow;
  bucketMinutes: number;
  hasRealSamples: boolean;
  /** True when server hit sample/task-run row cap; series may under-count. */
  truncated?: boolean;
  generatedAt: string;
  points: OverviewTrafficPoint[];
}

export type HealthIncidentSeverity = AlertSeverity;
export type HealthIncidentResourceType = "node" | "task" | "policy" | "platform";
export type HealthIncidentSourceType =
  | "alert"
  | "task_failure"
  | "notification_failure"
  | "anomaly"
  | "backup_stale"
  | "backup_degraded";

export type HealthIncidentCauseCode =
  | "alert_triggered"
  | "task_execution_failed"
  | "notification_delivery_issue"
  | "snapshot_churn_anomaly"
  | "snapshot_ransomware_pattern"
  | "anomaly_detected"
  | "verified_backup_missing"
  | "verified_backup_stale"
  | "policy_backup_failures"
  | "health_attention_required";

export interface HealthIncidentCauseParams {
  status?: "failed" | "retrying";
  elapsedHours?: number;
  observedValue?: number;
  baselineValue?: number;
}

export interface HealthIncidentTimelineSummary {
  total: number;
  critical: number;
  warning: number;
  info: number;
}

export interface HealthIncidentResource {
  type: HealthIncidentResourceType;
  id?: number;
  name: string;
  nodeId?: number;
  nodeName?: string;
  policyId?: number;
  policyName?: string;
}

export interface HealthIncidentAction {
  code: string;
  label: string;
  href: string;
}

export interface HealthIncidentSignal {
  type: HealthIncidentSourceType;
  severity: HealthIncidentSeverity;
  occurredAt: string;
  message: string;
  alertId?: number;
  deliveryId?: number;
  taskId?: number;
  taskRunId?: number;
  nodeId?: number;
  policyId?: number;
}

export interface HealthIncidentGroup {
  retryingDeliveries?: number;
  failedDeliveries?: number;
  id: string;
  severity: HealthIncidentSeverity;
  resource: HealthIncidentResource;
  lastSeenAt: string;
  eventCount: number;
  likelyCause: string;
  causeCode?: HealthIncidentCauseCode;
  causeParams?: HealthIncidentCauseParams;
  sourceTypes: HealthIncidentSourceType[];
  nextActions: HealthIncidentAction[];
  signals: HealthIncidentSignal[];
}

export interface HealthImpactNode {
  id: number;
  name: string;
  taskIds: number[];
  testedAt?: string;
}

export type HealthImpact = { nodes: HealthImpactNode[] } & (
  | { code: "connection_failed" }
  | { code: "key_disabled" | "key_expired"; keyId: number; keyName: string }
);

export interface HealthIncidentTimelineData {
  impacts?: HealthImpact[];
  impactsTruncated?: true;
  generatedAt: string;
  windowHours: number;
  summary: HealthIncidentTimelineSummary;
  groups: HealthIncidentGroup[];
  /** Present only when a source cap excluded eligible inputs; summary and groups describe retained data only. */
  truncated?: true;
}

export interface NodeRecord {
  id: number;
  name: string;
  host: string;
  address: string;
  ip: string;
  port: number;
  username: string;
  authType: NodeAuthType;
  keyId?: string | null;
  basePath?: string;
  status: NodeStatus;
  tags: string[];
  /** Server `tags` string exactly as returned; the editor resends it when tags are not edited. */
  rawTags?: string;
  /** Latest manual connection test. Empty when this node has not been tested. */
  lastSeenAt: string;
  /** Latest backup, formatted for display and CSV export. */
  lastBackupAt: string;
  /**
   * Exact instant of the latest backup, parsed from the server timestamp before formatting: whole signed
   * epoch seconds plus nanoseconds (offset and sub-millisecond precision intact). Sort key only; omitted
   * when there is no valid backup time.
   */
  lastBackupInstant?: { epochSeconds: number; nanoseconds: number };
  connectionLatencyMs?: number;
  maintenanceStart?: string;
  maintenanceEnd?: string;
  expiryDate?: string;
  archived?: boolean;
  backupDir?: string;
  useSudo?: boolean;
  /**
   * Opaque identity of the latest applied connection test, present only while that result still
   * matches the node's current configuration and credential. Only the node detail read carries it;
   * list reads never do.
   */
  probeToken?: string;
  /**
   * Opaque revision of the node's persisted configuration. Editors send the revision they opened as
   * `expectedRevision`, so a save from an older form cannot overwrite later changes. Legacy servers omit it.
   */
  revision?: string;
  /**
   * Outcome of the latest completed connection test. `current` is false once the connection settings or
   * credential changed after that test, so the outcome is history rather than evidence about the
   * current configuration. Omitted when no applied outcome is recorded.
   */
  connectionTest?: NodeConnectionTest;
}

export interface NodeConnectionTest {
  status: "online" | "offline";
  current: boolean;
}

/** A committed node write: the node's id and the configuration revision it produced (legacy servers and demo omit it). */
export interface NodeSaveResult {
  id: number;
  revision?: string;
}

export type NodeDoctorCheckStatus = "pass" | "warn" | "fail" | "skip";

export interface NodeDoctorCheckResult {
  check: string;
  status: NodeDoctorCheckStatus;
  evidence: string;
  suggestion: string;
}

export interface NodeDoctorResult {
  nodeId: number;
  nodeName: string;
  generatedAt: string;
  checks: NodeDoctorCheckResult[];
}

export type NodeHostKeyIssueCode = "ssh_host_key_unknown" | "ssh_host_key_mismatch";

export interface NodeHostKeyInfo {
  algorithm: string;
  fingerprintSha256: string;
}

/**
 * Why a connection test result no longer describes its node:
 * - `superseded`: a newer local test, a node mutation or an identity change owns the node; show nothing.
 * - `retest`: the server no longer accepts this result as current; offer a retest and never trust its host key.
 */
export type NodeConnectionProbeStale = "superseded" | "retest";

export interface NodeConnectionProbeOutcome {
  ok: boolean;
  message: string;
  /** Set when the result is stale; a stale outcome carries no host key or probe token. */
  stale?: NodeConnectionProbeStale;
  errorCode?: NodeHostKeyIssueCode;
  hostKey?: NodeHostKeyInfo;
  /** Opaque identity of the applied result; host key trust sends it back. Legacy servers omit it. */
  probeToken?: string;
}

export type RestoreDrillStatus = "pending" | "running" | "success" | "failed" | "skipped" | "canceled";

export interface PolicyLatestDrillSummary {
  taskRunId: number;
  status: RestoreDrillStatus;
  failedStep?: string;
  confidenceEligible: boolean;
  startedAt?: string;
  finishedAt?: string;
  durationMs: number;
}

export interface PolicyRecord {
  id: number;
  name: string;
  sourcePath: string;
  targetPath: string;
  cron: string;
  naturalLanguage: string;
  enabled: boolean;
  criticalThreshold: number;
  nodeIds: number[];
  verifyEnabled: boolean;
  verifySampleRate: number;
  isTemplate?: boolean;
  preHook?: string;
  postHook?: string;
  hookTimeoutSeconds?: number;
  maxRetries?: number;
  retryBaseSeconds?: number;
  bandwidthSchedule?: string;
  escalationPolicyId?: number | null;
  appProfile?: string;
  appCredentialId?: number | null;
  /** Empty: a files-only policy, or a database policy saved before scopes existed. */
  backupScope?: DatabaseBackupScope | "";
  /** The source is the single file an old built-in export wrote; only task repair may change it. */
  legacyExportSource?: boolean;

  // Retention & SLA
  retentionDays?: number;
  retentionMode?: string;
  keepDaily?: number;
  keepWeekly?: number;
  keepMonthly?: number;
  keepYearly?: number;
  rpoMinutes?: number;
  rtoMinutes?: number;

  // Recovery drill config is persisted for future enablement; execution is unavailable.
  drillEnabled: boolean;
  drillCron: string;
  drillTargetNodeId?: number | null;
  drillRestorePath: string;
  drillPreVerify: string;
  drillVerify: string;
  drillPostVerify: string;
  drillAutoCleanup: boolean;
  latestDrill?: PolicyLatestDrillSummary | null;
}

export interface NewPolicyInput {
  name: string;
  sourcePath: string;
  targetPath?: string;
  cron: string;
  criticalThreshold: number;
  enabled: boolean;
  nodeIds: number[];
  verifyEnabled: boolean;
  verifySampleRate: number;
  preHook?: string;
  postHook?: string;
  hookTimeoutSeconds?: number;
  maxRetries?: number;
  retryBaseSeconds?: number;
  bandwidthSchedule?: string;
  escalationPolicyId?: number | null;
  appProfile?: string;
  appCredentialId?: number | null;
  /** `undefined` keeps the stored scope; an empty string clears it. */
  backupScope?: DatabaseBackupScope | "";

  // Retention & SLA
  retentionDays?: number;
  retentionMode?: string;
  keepDaily?: number;
  keepWeekly?: number;
  keepMonthly?: number;
  keepYearly?: number;
  rpoMinutes?: number;
  rtoMinutes?: number;

  drillEnabled?: boolean;
  drillCron?: string;
  drillTargetNodeId?: number | null;
  drillRestorePath?: string;
  drillPreVerify?: string;
  drillVerify?: string;
  drillPostVerify?: string;
  drillAutoCleanup?: boolean;
}

export type RsyncPublicationMode =
  | "legacy_mutable"
  | "versioned_hardlink"
  | "versioned_full_copy";

export type RsyncVersionedPublicationMode = Exclude<RsyncPublicationMode, "legacy_mutable">;

export type RsyncPublicationState =
  | "legacy"
  | "preflight_required"
  | "ready"
  | "preparing"
  | "verifying"
  | "committed"
  | "failed"
  | "blocked"
  | "rollback_prepared";

export type RsyncPublicationReasonCode =
  | "legacy"
  | "preflight_required"
  | "ready"
  | "preflight_expired"
  | "task_revision_changed"
  | "preflight_mismatch"
  | "root_drift"
  | "unsupported"
  | "admission_blocked"
  | "rollback_prepared";

export type RsyncVersioningMigrationChoice = "imported_baseline" | "first_new_point";

export type RsyncVersioningEstimateBucket = "unknown" | "constrained" | "available";

export interface RsyncPublicationSummary {
  mode: RsyncPublicationMode;
  state: RsyncPublicationState;
  reasonCode: RsyncPublicationReasonCode;
  capabilityRevision: number;
  /** Exact decimal CAS token. It is intentionally not a JavaScript number. */
  taskRevision: string;
  seedFullCopyRequired: boolean;
  localVersioningSupported?: boolean;
  remoteVersioningSupported?: boolean;
  previewRecoveryPointId?: string;
  previewBrowseState?: "browsable" | "indexing";
}

export interface RsyncVersioningPreflightResult {
  preflightId: string;
  mode: RsyncVersionedPublicationMode;
  state: RsyncPublicationState;
  reasonCode: RsyncPublicationReasonCode;
  capabilityRevision: number;
  expiresAt: string;
  capacityEstimate: RsyncVersioningEstimateBucket;
  inodeEstimate: RsyncVersioningEstimateBucket;
}

export interface RsyncVersioningActivationResult {
  summary: RsyncPublicationSummary;
  migrationChoice: RsyncVersioningMigrationChoice;
}

export interface RsyncVersioningRollbackPreparationResult {
  summary: RsyncPublicationSummary;
}

export type RclonePublicationMode =
  | "legacy_mutable"
  | "versioned_prefix"
  | "native_object_versions";

export type RcloneVersionedPublicationMode = Exclude<RclonePublicationMode, "legacy_mutable">;

export type RclonePublicationState =
  | "legacy"
  | "preflight_required"
  | "credential_setup_required"
  | "capability_settling"
  | "ready"
  | "preparing"
  | "verifying"
  | "committed"
  | "degraded"
  | "at_risk"
  | "failed"
  | "blocked"
  | "rollback_prepared";

export type RclonePublicationReasonCode =
  | "legacy"
  | "preflight_required"
  | "ready"
  | "credential_setup_required"
  | "capability_settling"
  | "preflight_expired"
  | "task_revision_changed"
  | "binding_revision_changed"
  | "preflight_mismatch"
  | "feature_disabled"
  | "unsupported_profile"
  | "repository_offline"
  | "provider_unavailable"
  | "provider_timeout"
  | "provider_resource_limit"
  | "session_too_short"
  | "versioning_disabled"
  | "lifecycle_conflict"
  | "encryption_unsupported"
  | "kms_key_unavailable"
  | "kms_permission_denied"
  | "kms_key_ring_limit"
  | "identity_mismatch"
  | "credential_invalid"
  | "verification_cost_limit"
  | "source_drift"
  | "external_writer_detected"
  | "unexpected_version"
  | "manifest_mismatch"
  | "marker_mismatch"
  | "admission_blocked"
  | "outcome_unknown"
  | "rollback_prepared";

export type RcloneConsistencyClass = "not_evaluated" | "observationally_stable" | "provider_strong";
export type RcloneHashFidelity = "not_evaluated" | "provider_strong_checksum" | "download_verified_bytes";
export type RcloneCostClass = "not_evaluated" | "none" | "low" | "moderate" | "high";
export type RcloneEncryptionProfile = "none" | "sse_s3" | "sse_kms_cmk";
export type RcloneKmsKeyStatus = "not_applicable" | "ready" | "degraded" | "at_risk" | "blocked";
export type RcloneRollbackCapability = "clean_available" | "preparation_only" | "prepared";
export type RcloneVersioningMigrationChoice = "imported_baseline" | "first_new_point";

export interface RclonePublicationSummary {
  mode: RclonePublicationMode;
  state: RclonePublicationState;
  reasonCode: RclonePublicationReasonCode;
  taskRevision: string;
  bindingRevision: string;
  capabilityRevision: string;
  consistencyClass: RcloneConsistencyClass;
  hashFidelity: RcloneHashFidelity;
  estimatedReadBytes: string;
  apiCostClass: RcloneCostClass;
  storageCostClass: RcloneCostClass;
  egressCostClass: RcloneCostClass;
  credentialExpiresAt?: string;
  encryptionProfile: RcloneEncryptionProfile;
  kmsKeyStatus: RcloneKmsKeyStatus;
  kmsReadKeyCount: number;
  rollbackLocatorPresent: boolean;
  rollbackCapability: RcloneRollbackCapability;
}

export interface RcloneBindingSetupResult {
  setupId: string;
  expiresAt: string;
  externalId?: string;
  /** Durable binding revision the setup was issued against; null when the response is unusable. */
  baseBindingRevision: string | null;
}

export type RcloneNativeBootstrapInput =
  | { mode: "workload_chain" }
  | { mode: "static_sts_bootstrap"; accessKeyId: string; secretAccessKey: string };

export interface RclonePortableBindingInput {
  expectedTaskRevision: string;
  expectedBindingRevision: string;
  setupId: string;
  targetRemote: string;
  managedRootLocator: string;
  boundConfig: string;
}

export interface RcloneNativeBindingInput {
  expectedTaskRevision: string;
  expectedBindingRevision: string;
  setupId: string;
  region: string;
  bucket: string;
  managedPrefix: string;
  roleArn: string;
  bootstrap: RcloneNativeBootstrapInput;
  encryptionProfile: Exclude<RcloneEncryptionProfile, "none">;
  kmsKeyArn?: string;
}

export type RclonePreflightPurpose = "activation" | "renewal";

export interface RcloneVersioningPreflightResult {
  purpose: RclonePreflightPurpose | null;
  preflightId: string;
  expiresAt: string;
  summary: RclonePublicationSummary;
}

export interface RcloneVersioningActivationResult {
  summary: RclonePublicationSummary;
  migrationChoice: RcloneVersioningMigrationChoice;
}

export interface RcloneVersioningRollbackResult {
  summary: RclonePublicationSummary;
}

export interface TaskRecord {
  id: number;
  name?: string;
  policyName: string;
  policyEnabled?: boolean;
  policyId?: number | null;
  policyRevision?: string;
  nodeName: string;
  nodeId: number;
  dependsOnTaskId?: number | null;
  createdAt?: string;
  createdAtIso?: string;
  status: TaskStatus;
  progress: number;
  activeProgress?: number;
  hasActiveRun?: boolean;
  hasQueuedExecution?: boolean;
  activeRunStatus?: "pending" | "running" | "retrying";
  activeStartedAt?: string;
  activeStartedAtIso?: string;
  archived?: boolean;
  isRemoteNode?: boolean;
  startedAt: string;
  lastRunAt?: string;
  lastRunAtIso?: string;
  lastFinishedAt?: string;
  lastFinishedAtIso?: string;
  lastFinishedRunId?: number;
  lastFinishedStatus?: TaskStatus;
  databaseRepair?: {
    state: "reserved" | "connecting" | "ready";
    readyAt?: string;
    lastFinishedRelation: "before_repair" | "after_repair" | "unknown";
  };
  lastDurationMs?: number;
  lastActivityMs?: number;
  nextRunAt?: string;
  nextRunAtIso?: string;
  errorCode?: string;
  lastError?: string;
  retryCount?: number;
  command?: string;
  rsyncSource?: string;
  rsyncTarget?: string;
  executorType?: TaskExecutorType;
  revision?: string;
  executorSettings?: TaskExecutorSettings;
  executorSecretsConfigured?: TaskExecutorSecretsConfigured;
  /**
   * Composed tasks only. `null` means the saved configuration could not be read as a
   * supported closed config; the UI must not rebuild or overwrite it from partial data.
   */
  backupSources?: BackupSourcesConfig | null;
  cronSpec?: string;
  updatedAt?: string;
  speedMbps: number;
  source?: string;
  verifyStatus?: "none" | "passed" | "warning" | "failed";
  rsyncPublication?: RsyncPublicationSummary;
  rclonePublication?: RclonePublicationSummary;
  enabled: boolean;
  skipNext?: boolean;
}

export interface NewTaskInput {
  name: string;
  nodeId: number;
  policyId?: number | null;
  dependsOnTaskId?: number | null;
  command?: string;
  rsyncSource?: string;
  rsyncTarget?: string;
  executorType?: TaskExecutorType;
  executorConfig?: string;
  backupSources?: BackupSourcesConfig;
  cronSpec?: string;
}

export interface UpdateTaskInput {
  expectedRevision: string;
  name?: string;
  nodeId?: number;
  policyId?: number | null;
  dependsOnTaskId?: number | null;
  command?: string;
  rsyncSource?: string;
  rsyncTarget?: string;
  executorType?: TaskExecutorType;
  cronSpec?: string;
  executorSettings?: UpdateTaskExecutorSettings;
  executorSecrets?: UpdateTaskExecutorSecrets;
  /** Full replacement of the composed source list; omitted keeps the saved list. */
  backupSources?: BackupSourcesConfig;
}

export type TaskRunTriggerType = "manual" | "auto" | "unknown" | "cron" | "retry" | "restore" | "chain" | "migration" | "drill";

export interface RestoreDrillEvidence {
  id: number;
  policyId: number;
  taskId: number;
  taskRunId: number;
  sourceTaskRunId?: number | null;
  snapshotRef?: string;
  sandboxNodeId: number;
  sandboxNodeName: string;
  sandboxPath: string;
  status: RestoreDrillStatus;
  failedStep?: string;
  confidenceEligible: boolean;
  startedAt?: string;
  finishedAt?: string;
  durationMs: number;
  restoreStatus: RestoreDrillStatus;
  restoreStartedAt?: string;
  restoreFinishedAt?: string;
  restoreError?: string;
  verifyStatus: RestoreDrillStatus;
  verifyStartedAt?: string;
  verifyFinishedAt?: string;
  verifyError?: string;
  postVerifyStatus: RestoreDrillStatus;
  postVerifyFinishedAt?: string;
  postVerifyError?: string;
  cleanupStatus: RestoreDrillStatus;
  cleanupStartedAt?: string;
  cleanupFinishedAt?: string;
  cleanupError?: string;
  createdAt: string;
  updatedAt?: string;
}

/** Facts recorded while the run executed. Absent fields were not recorded; never infer them. */
export interface TaskRunDiagnostic {
  stage?: "preparation" | "capture" | "admission" | "transfer" | "verification" | "completed";
  reason?:
    | "legacy_fallback_blocked"
    | "preparation_failed"
    | "capture_failed"
    | "admission_failed"
    | "transfer_failed"
    | "publication_unconfirmed"
    | "verification_failed"
    | "canceled"
    | "timeout"
    | "success"
    | "warning";
  protectionReason?:
    | "active_publication_lease"
    | "installation_managed_history"
    | "repository_managed_history"
    | "ambiguous_binding"
    | "binding_mismatch"
    | "managed_link";
  backupScope?: DatabaseBackupScope;
  sourceType?: "local" | "ssh";
  targetType?: "local" | "ssh" | "rsync" | "restic" | "rclone";
  appProfile?: string;
  writeStarted?: boolean;
  verified?: boolean;
}

/**
 * Cause the server recognised in the stored error of a run that predates diagnostics.
 * It says nothing about the protection reason, write progress or verification of that run.
 */
export type TaskRunLegacyReason = "legacy_fallback_blocked" | "rsync_export_requires_directory";

export type DatabaseBackupScope = "database_only" | "database_and_files";
export type DatabaseRepairState = "not_applicable" | "available" | "blocked" | "preparing" | "ready";
export type DatabaseRepairReason =
  | ""
  | "legacy_export_source"
  | "manual_review"
  | "unlinked_target"
  | "busy"
  | "binding_required"
  | "invalid_target"
  | "evidence_missing"
  | "evidence_conflict"
  | "copy_unavailable"
  | "target_conflict"
  | "config_changed";
export type DatabaseRepairOldCopyStatus = "present" | "missing" | "unavailable" | "changed" | "unchecked";
export type DatabaseRepairOldCopyIntegrity = "unchecked" | "passed" | "failed";

/** Backup file written before the repair. It is preserved and never linked to a browsable version. */
export interface DatabaseRepairOldCopy {
  status: DatabaseRepairOldCopyStatus;
  size: number;
  runId?: number;
  location?: string;
  checkedAt?: string;
  integrity: DatabaseRepairOldCopyIntegrity;
  /** The configuration differs from the one that wrote this file. Which setting changed is unknown. */
  configurationChanged: boolean;
}

export interface DatabaseRepairPreview {
  resumableTaskIds?: number[];
  appProfile?: string;
  currentHosts?: Record<number, string>;
  taskId: number;
  /** Opaque compare-and-set token for the previewed configuration. */
  revision: string;
  /** `ready` means the new target is prepared, not that a backup has succeeded. */
  state: DatabaseRepairState;
  reason: DatabaseRepairReason;
  backupScope?: DatabaseBackupScope;
  oldCopy?: DatabaseRepairOldCopy;
  affectedTaskIds: number[];
  newLocation?: string;
  /** True when any affected task's configuration differs from the one that wrote its old file. */
  configurationChanged: boolean;
  canRepair: boolean;
  canResume: boolean;
}

export interface TaskRunRecord {
  id: number;
  taskId: number;
  triggerType: TaskRunTriggerType;
  status: TaskStatus;
  chainRunId?: string;
  upstreamTaskRunId?: number | null;
  skipReason?: string;
  startedAt?: string;
  finishedAt?: string;
  durationMs?: number;
  startedAtIso?: string;
  finishedAtIso?: string;
  createdAtIso?: string;
  verifyStatus: "none" | "passed" | "warning" | "failed";
  throughputMbps: number;
  progress: number;
  lastError?: string;
  createdAt: string;
  drillEvidence?: RestoreDrillEvidence | null;
  composedRecoveryPointId?: string;
  rsyncRecoveryPointId?: string;
  diagnostic?: TaskRunDiagnostic;
  legacyReason?: TaskRunLegacyReason;
}

export interface LogEvent {
  id: string;
  logId?: number;
  timestamp: string;
  timestampMs?: number;
  level: "info" | "warn" | "error";
  message: string;
  nodeName?: string;
  taskId?: number;
  taskRunId?: number;
  errorCode?: string;
  progress?: number;
  status?: TaskStatus;
}

export interface AlertRecord {
  id: string;
  nodeName: string;
  nodeId: number;
  taskId?: number | null;
  taskRunId?: number | null;
  sloId?: number | null;
  policyName: string;
  severity: AlertSeverity;
  status: AlertStatus;
  errorCode: string;
  message: string;
  triggeredAt: string;
  retryable: boolean;
}

export type AlertDeliveryStatus =
  | "pending"
  | "sending"
  | "retrying"
  | "sent"
  | "failed"
  | "unknown";

export interface AlertDeliveryRecord {
  decision?: string;
  id: string;
  alertId: string;
  integrationId: string;
  status: AlertDeliveryStatus;
  createdAt: string;
  attemptCount?: number;
  nextRetryAt?: string | null;
  lastError?: string | null;
}

export interface IntegrationProbeResult {
  ok: boolean;
  message: string;
  latencyMs: number;
}

export interface AlertDeliveryRetryResult {
  ok: boolean;
  message: string;
  delivery: AlertDeliveryRecord;
}

export interface AlertBulkRetryResult {
  ok: boolean;
  message: string;
  totalFailed: number;
  successCount: number;
  failedCount: number;
  newDeliveries: AlertDeliveryRecord[];
}

export interface AlertBulkResolveResult {
  resolvedCount: number;
  skippedCount: number;
}

export interface AlertDeliveryIntegrationStat {
  integrationId: string;
  name: string;
  type: string;
  sent: number;
  failed: number;
  successRate: number;
}

export interface AlertDeliveryStats {
  windowHours: number;
  totalSent: number;
  totalFailed: number;
  successRate: number;
  byIntegration: AlertDeliveryIntegrationStat[];
}

export interface IntegrationChannel {
  id: string;
  type: IntegrationType;
  name: string;
  endpoint: string;
  hasSecret: boolean;
  enabled: boolean;
  failThreshold: number;
  cooldownMinutes: number;
  proxyUrl: string;
}

export interface NewIntegrationInput {
  type: IntegrationType;
  name: string;
  endpoint: string;
  failThreshold: number;
  cooldownMinutes: number;
  enabled: boolean;
  secret?: string;
  skipEndpointHint?: boolean;
  botToken?: string;
  chatId?: string;
  accessToken?: string;
  hookId?: string;
  webhookKey?: string;
  proxyUrl?: string;
}

export interface SSHKeyScopeFields {
  disabled: boolean;
  expiresAt?: string;
  allowedPurposes: string;
  allowedNodeIds: string;
  allowedNodeTags: string;
}

export interface SSHKeyRecord extends SSHKeyScopeFields {
  /** Server instant, separate from the editor's minute-precision local time. */
  expiresAtMs?: number;
  id: string;
  name: string;
  username: string;
  keyType: SSHKeyType;
  privateKey?: string;
  publicKey?: string;
  publicKeyFingerprint?: string;
  fingerprint: string;
  broadScope: boolean;
  createdAt: string;
  lastUsedAt?: string;
}

export interface SSHKeyPreview {
  keyType: Exclude<SSHKeyType, "auto">;
  publicKey: string;
  publicKeyFingerprint: string;
}

export interface NewSSHKeyInput extends SSHKeyScopeFields {
  name: string;
  username: string;
  keyType: SSHKeyType;
  privateKey: string;
}

export interface NewNodeInput {
  name: string;
  host: string;
  port: number;
  username: string;
  authType: NodeAuthType;
  keyId?: string | null;
  password?: string;
  tags: string;
  basePath?: string;
  inlineKeyName?: string;
  inlineKeyType?: SSHKeyType;
  inlinePrivateKey?: string;
  maintenanceStart?: string;
  maintenanceEnd?: string;
  expiryDate?: string;
  backupDir?: string;
  useSudo?: boolean;
  /** Revision the editor opened; a mismatch is refused as `node_revision_conflict`. Update only. */
  expectedRevision?: string;
}

/** Ordinary password login: a main session or a pending second-factor step. */
export interface StandardLoginResponse {
  token?: string;
  user?: {
    id: number;
    username: string;
    role: "admin" | "operator" | "viewer";
    totpEnabled?: boolean;
  };
  requires2FA?: boolean;
  loginToken?: string;
  recoveryEnrollment?: undefined;
}

/**
 * Restricted enrollment issued after an offline second-factor reset. The token only
 * authorizes the recovery verify endpoint; it is never an ordinary session token.
 */
export interface RecoveryEnrollmentChallenge {
  recoveryToken: string;
  secret: string;
  qrUrl: string;
  issuer: string;
  enrollmentId: string;
  /** Server RFC3339 expiry as received. */
  expiresAt: string;
  /** Parsed finite epoch milliseconds of expiresAt. */
  expiresAtMs: number;
}

export interface RecoveryEnrollmentLoginResponse {
  token?: undefined;
  user?: undefined;
  requires2FA?: undefined;
  loginToken?: undefined;
  recoveryEnrollment: RecoveryEnrollmentChallenge;
}

export type LoginResponse = StandardLoginResponse | RecoveryEnrollmentLoginResponse;

export interface UserRecord {
  id: number;
  username: string;
  role: "admin" | "operator" | "viewer";
  totpEnabled?: boolean;
}

export interface AuditLogRecord {
  id: number;
  userId: number;
  username: string;
  role: string;
  method: string;
  path: string;
  statusCode: number;
  clientIP: string;
  userAgent: string;
  createdAt: string;
}

export type CredentialAuditOutcome = "success" | "failure" | "blocked" | "unknown";

export type CredentialAuditAction =
  | "ssh_key.test_connection"
  | "ssh_key.export"
  | "node.credential.test_connection"
  | "auth.step_up"
  | "terminal.open"
  | "terminal.failure"
  | "terminal.close"
  | "task.manual_trigger"
  | "task.restore_trigger"
  | "task.batch_trigger"
  | "snapshot.restore"
  | "batch_command.create"
  | "batch_command.retry"
  | "task.credential.use"
  | "drill.trigger"
  | "drill.phase"
  | "file_browser.list"
  | "file_browser.preview"
  | "docker_volumes.discover"
  | "config.export"
  | "config.import"
  | "system.backup_download"
  | "node.doctor.run"
  | "node_migration.preflight"
  | "probe.ssh"
  | "probe.metrics"
  | "node_logs.collect"
  | "other";

export type CredentialAuditMetadataValue = string | number | boolean | string[];

export type CredentialAccessGrantAction = "terminal.open" | "config.import" | "config.export" | "system.backup_download" | "snapshot.restore" | "task.restore_trigger" | "task.manual_trigger" | "task.batch_trigger" | "batch_command.create" | "batch_command.retry" | "unknown";
export type CredentialAccessGrantPurpose = "terminal" | "config_import" | "config_export" | "system_backup_download" | "snapshot" | "task_restore" | "task_command" | "batch_command" | "unknown";
export type CredentialAccessGrantStatus = "requested" | "approved" | "active" | "denied" | "expired" | "revoked" | "unknown";

export interface CredentialAccessGrant {
  id: number;
  requesterUserId: number;
  requesterUsername: string;
  requesterRole: string;
  action: CredentialAccessGrantAction;
  purpose: CredentialAccessGrantPurpose;
  nodeId?: number;
  taskId?: number;
  policyId?: number;
  reason: string;
  status: CredentialAccessGrantStatus;
  requestedTtlSeconds: number;
  requestedAt: string;
  approvedAt?: string;
  approverUserId?: number;
  approverUsername?: string;
  expiresAt: string;
  expiresAtMs?: number;
  revokedAt?: string;
  revokedByUserId?: number;
  createdAt: string;
  updatedAt: string;
}

export interface CredentialAuditEventRecord {
  id: number;
  userId: number;
  username: string;
  role: string;
  action: CredentialAuditAction;
  rawAction: string;
  purpose: string;
  credentialKind: string;
  credentialSource: string;
  sshKeyId?: number;
  nodeId?: number;
  taskId?: number;
  taskRunId?: number;
  policyId?: number;
  outcome: CredentialAuditOutcome;
  errorMessage: string;
  metadata: Record<string, CredentialAuditMetadataValue>;
  clientIP: string;
  userAgent: string;
  createdAt: string;
}

export interface StaleNode {
  nodeId: number;
  nodeName: string;
  lastBackupAt: string | null;
  hoursSince: number;
}

/** Enabled policy whose latest backup runs failed at least three times in a row. */
export interface DegradedPolicy {
  policyId: number;
  policyName: string;
  consecutiveFailures: number;
  lastFailedAt: string | null;
}

export interface HealthTrendPoint {
  date: string;
  /** Backup runs of any outcome. */
  total: number;
  /** Runs with a verified backup completion; a successful run without one is not counted. */
  success: number;
  failed: number;
  /** Percentage 0..100; null when the day has no runs. */
  rate: number | null;
}

export interface BackupHealthRecentRun {
  id: number;
  taskId: number;
  taskName: string;
  nodeId: number;
  nodeName: string;
  status: TaskStatus;
  /** `auto` is an automation rule; null when the server reports an unknown trigger. */
  triggerType: TaskRunTriggerType | "auto" | null;
  startedAt: string | null;
  /** Null until the run finishes, as is `durationMs`. */
  finishedAt: string | null;
  durationMs: number | null;
}

export interface BackupHealthData {
  generatedAt?: string;
  staleThresholdHours?: number;
  latestVerifiedBackupAt?: string | null;
  staleNodes: StaleNode[];
  degradedPolicies: DegradedPolicy[];
  healthTrend: HealthTrendPoint[];
  /** Latest backup runs, newest first, at most eight. */
  recentRuns: BackupHealthRecentRun[];
  summary: {
    totalNodes: number;
    neverBackedUp: number;
    stale48h: number;
    policiesHealthy: number;
    policiesDegraded: number;
    successRate7d: number | null;
  };
}

export type BackupConfidenceStatus = "healthy" | "warning" | "at_risk" | "insufficient";
export type BackupConfidenceSeverity = "info" | "warning" | "critical";

export interface BackupConfidenceReason {
  code: string;
  severity: BackupConfidenceSeverity;
  message: string;
}

export interface BackupConfidenceEvidence {
  type: string;
  status: string;
  message: string;
  observedAt?: string;
  taskId?: number;
  taskRunId?: number;
  alertId?: number;
}

export interface BackupConfidenceNextStep {
  code: string;
  label: string;
}

export interface BackupConfidenceTarget {
  nodeId: number;
  nodeName: string;
  lastBackupAt?: string;
}

export interface BackupConfidenceItem {
  id: string;
  scope: "policy" | "node";
  policyId?: number;
  policyName?: string;
  nodeId?: number;
  nodeName?: string;
  status: BackupConfidenceStatus;
  score: number;
  reasons: BackupConfidenceReason[];
  evidence: BackupConfidenceEvidence[];
  nextSteps: BackupConfidenceNextStep[];
  targets: BackupConfidenceTarget[];
}

export interface BackupConfidenceData {
  generatedAt: string;
  summary: {
    healthy: number;
    warning: number;
    atRisk: number;
    insufficient: number;
    total: number;
  };
  items: BackupConfidenceItem[];
}

export interface MountPointInfo {
  path: string;
  usedGB: number;
  totalGB: number;
  pct: number;
}

export interface NodeStorageInfo {
  nodeId: number;
  nodeName: string;
  path: string;
  usedGB: number;
  incomplete?: boolean;
}

export interface StorageUsageData {
  mountPoints: MountPointInfo[];
  perNode: NodeStorageInfo[];
  incomplete?: boolean;
  mountPointsIncomplete?: boolean;
}

/** Domain shape for app credentials (API maps wire snake_case → camelCase). */
export interface AppCredential {
  id: number;
  name: string;
  type: string;
  description: string;
  config: Record<string, string>;
  hasPassword: boolean;
  referenceCount: number;
  /** Composed tasks whose PostgreSQL sources use this credential; absent when the server did not report it. */
  composedReferenceCount?: number;
  createdAt: string;
  updatedAt: string;
}

/** Create/update form input for app credentials (camelCase; API maps to wire). */
export interface AppCredentialInput {
  type: string;
  name: string;
  description?: string;
  host?: string;
  port?: string;
  user?: string;
  password?: string;
  containerName?: string;
}

export interface ConfigField {
  key: string;
  label: string;
  type: string;
  required: boolean;
  placeholder?: string;
}

export interface ProfileSchema {
  id: string;
  name: string;
  description: string;
  credentialType: string;
  isDocker: boolean;
  configSchema: ConfigField[];
}

export type SLOMetricType = "success_rate";
export type SLOStatus = "healthy" | "warning" | "breached" | "insufficient_data";

export type SLODefinition = {
  id: number;
  name: string;
  metricType: SLOMetricType;
  matchTags: string | string[] | null;
  threshold: number;
  windowDays: number;
  enabled: boolean;
  createdBy: number;
  createdAt: string;
  updatedAt: string;
  escalationPolicyId?: number | null;
};

export type SLOComplianceResult = {
  sloId: number;
  name: string;
  metricType: SLOMetricType;
  windowStart: string;
  windowEnd: string;
  threshold: number;
  observed: number;
  sampleCount: number;
  errorBudgetRemainingPct: number;
  /** Null when the past hour is not known to have had runs; 0 means it had runs and none failed. */
  burnRate1h: number | null;
  status: SLOStatus;
};

export type SLOSummary = {
  total: number;
  healthy: number;
  warning: number;
  breached: number;
  insufficient: number;
};

/** Domain silence after API mapping. Wire match_tags (string|array|null) is
 *  normalized to string[] in mapSilence. */
export interface Silence {
  id: number;
  name: string;
  matchNodeId: number | null;
  matchCategory: string;
  matchTags: string[];
  startsAt: string;
  endsAt: string;
  createdBy: number;
  note: string;
  createdAt: string;
  updatedAt: string;
}

/** Create silence form input (camelCase; API maps to wire snake_case). */
export interface SilenceInput {
  name: string;
  matchNodeId: number | null;
  matchCategory: string;
  matchTags: string[];
  startsAt: string;
  endsAt: string;
  note?: string;
}

export type EscalationLevel = {
  delaySeconds: number;
  integrationIds: number[];
  severityOverride: "" | "info" | "warning" | "critical";
  tags: string[];
};

export type EscalationPolicy = {
  id: number;
  name: string;
  description: string;
  minSeverity: "info" | "warning" | "critical";
  enabled: boolean;
  levels: EscalationLevel[];
  createdAt: string;
  updatedAt: string;
};

export type EscalationEvent = {
  id: number;
  alertId: number;
  escalationPolicyId: number | null;
  levelIndex: number;
  integrationIds: number[];
  severityBefore: "info" | "warning" | "critical";
  severityAfter: "info" | "warning" | "critical";
  tagsAdded: string[];
  firedAt: string;
};

export type AnomalyDetector = "snapshot_diff";

export type AnomalyEvent = {
  id: number;
  nodeId: number;
  detector: AnomalyDetector;
  metric: string;
  severity: "warning" | "critical";
  observedValue: number;
  baselineValue: number;
  sigma?: number | null;
  alertId?: number | null;
  raisedAlert: boolean;
  details?: string;
  firedAt: string;
};

export type AnomalyListResult = {
  data: AnomalyEvent[];
  total: number;
  hasMore: boolean;
};
export interface AutomationRule {
  id: number;
  name: string;
  description: string;
  eventType: string;
  eventFilter: Record<string, string>;
  /** Stored text that eventFilter cannot represent. Send it back unchanged unless the user replaces it. */
  eventFilterRaw?: string;
  actionType: string;
  actionConfig: Record<string, string>;
  /** Stored text that actionConfig cannot represent. Send it back unchanged unless the user replaces it. */
  actionConfigRaw?: string;
  enabled: boolean;
  createdAt: string;
  updatedAt: string;
}

export interface AutomationRuleInput {
  name: string;
  description?: string;
  eventType: string;
  eventFilter?: Record<string, string>;
  eventFilterRaw?: string;
  actionType: string;
  actionConfig?: Record<string, string>;
  actionConfigRaw?: string;
  enabled?: boolean;
}

// Backup asset Catalog boundary. Raw snake_case DTOs remain private to
// web/src/lib/api; consumers receive only these closed, camelCase projections.
export type CatalogCapabilityCode =
  | "feature_disabled"
  | "task_artifact_contract_missing"
  | "repository_offline"
  | "repository_disconnected"
  | "provider_unavailable"
  | "repository_identity_unavailable"
  | "provider_protocol_incompatible"
  | "provider_operation_timeout"
  | "provider_resource_limit"
  | "point_not_committed"
  | "mutable_source_changed"
  | "catalog_unavailable"
  | "sequential_read_unavailable"
  | "range_unavailable"
  | "download_unavailable"
  | "restore_unavailable"
  | "diff_unavailable"
  | "rsync_single_file_target_unsupported"
  | "unknown_internal_state";

export interface CatalogCapabilityReason {
  code: CatalogCapabilityCode;
  params: Record<string, string>;
}

export type CatalogProjection<T> =
  | { status: "available"; value: T }
  | { status: "blocked"; reason: CatalogCapabilityReason };

export type BackupProviderKind = "restic" | "rsync" | "rclone" | "command" | "verified_import";
export type BackupVersionMode =
  | "native_snapshot"
  | "hardlink_tree"
  | "full_copy_tree"
  | "versioned_prefix"
  | "native_object_versions"
  | "mutable_head";
export type BackupPublicationMode =
  | "legacy_mutable"
  | "versioned_hardlink"
  | "versioned_full_copy"
  | "versioned_prefix"
  | "native_object_versions"
  | "native_snapshot";
export type BackupRepositoryStatus =
  | "connecting"
  | "online"
  | "degraded"
  | "offline"
  | "disconnected"
  | "purging"
  | "purge_blocked";
export type BackupImmutabilityLevel = "mutable" | "xirang_managed" | "backend_versioned" | "storage_worm";
export type RecoveryPointSemantics = "native_snapshot" | "xirang_manifest" | "imported_baseline" | "mutable_head";
export type RecoveryPointState =
  | "observed"
  | "retired"
  | "preparing"
  | "verifying"
  | "committed"
  | "degraded"
  | "expiring"
  | "expired"
  | "failed"
  | "purge_blocked";
export type RecoveryPointPhysicalAvailability = "online" | "offline" | "missing" | "unknown";
export type RecoveryPointHoldState = "none" | "active" | "released";

export interface CatalogCapabilitySet {
  list: boolean;
  searchPath: boolean;
  openSequential: boolean;
  openRange: boolean;
  download: boolean;
  restore: boolean;
  diff: boolean;
  nativeHistory: boolean;
  reason: CatalogCapabilityReason | null;
}

export type CatalogGenerationState = "building" | "complete" | "partial" | "failed" | "superseded";
export type CatalogGenerationErrorCode =
  | ""
  | "catalog_build_abandoned"
  | "catalog_build_failed"
  | "catalog_build_incomplete"
  | "catalog_build_limit"
  | "catalog_build_timeout"
  | "catalog_identity_key_unavailable"
  | "catalog_invalid_record"
  | "catalog_projection_mismatch"
  | "catalog_proof_mismatch"
  | "catalog_provider_resource_limit"
  | "catalog_provider_timeout"
  | "catalog_provider_unavailable"
  | "catalog_source_changed";
export type CatalogCoverageStatus = "building" | "complete" | "partial" | "failed" | "unavailable";
export type CatalogStalenessStatus = "fresh" | "stale" | "unknown";

export interface CatalogGeneration {
  id: string;
  sequence: number;
  state: CatalogGenerationState;
  startedAt: string;
  finishedAt: string | null;
  errorCode: CatalogGenerationErrorCode;
  correlationId: string;
}

export interface CatalogCoverage {
  status: CatalogCoverageStatus;
  indexedEntries: number;
  expectedEntries: number | null;
  manifestDigest: string;
  observedAt: string;
}

export interface CatalogStaleness {
  status: CatalogStalenessStatus;
  observedAt: string | null;
  reason: CatalogCapabilityReason | null;
}

export interface CatalogContentAvailability {
  available: boolean;
  reason: CatalogCapabilityReason | null;
}

export interface CatalogPermissions {
  list: boolean;
  preview: boolean;
  download: boolean;
}

export interface CatalogStatus {
  generation: CatalogGeneration | null;
  latestBuild: CatalogGeneration | null;
  coverage: CatalogCoverage;
  staleness: CatalogStaleness;
  contentAvailability: CatalogContentAvailability;
  permissions: CatalogPermissions;
}

export type BackupFileSourceLineageKind = "task" | "imported";
export type BackupFileSourceBrowseState = "browsable" | "indexing" | "unavailable";
/** Pre-upgrade wire data without `comparison_state` is treated as "ineligible". */
export type BackupFileSourceComparisonState = "eligible" | "indexing" | "unavailable" | "ineligible";

export interface BackupFileSourceNode {
  nodeId: number;
  displayName: string;
  backupSetCount: number;
  retainedVersionCount: number;
  latestRetainedAt: string | null;
  catalogCoverage: CatalogCoverageStatus;
  browseState: BackupFileSourceBrowseState;
  unavailableReason: CatalogCapabilityReason | null;
}

export interface BackupFileSourceSet {
  backupSetId: string;
  nodeId: number;
  displayLabel: string;
  lineageKind: BackupFileSourceLineageKind;
  versionCount: number;
  latestRetainedAt: string | null;
  catalogCoverage: CatalogCoverageStatus;
  browseState: BackupFileSourceBrowseState;
  unavailableReason: CatalogCapabilityReason | null;
}

export interface BackupFileSourceVersion {
  recoveryPointId: string;
  repositoryId: string;
  producingTaskId?: number;
  capturedAt: string | null;
  committedAt: string | null;
  createdAt: string;
  lifecycleState: "observed" | "verifying" | "committed" | "degraded";
  catalogCoverage: CatalogCoverageStatus;
  browseState: BackupFileSourceBrowseState;
  unavailableReason: CatalogCapabilityReason | null;
  comparisonState: BackupFileSourceComparisonState;
  contentAvailability: CatalogContentAvailability;
  entryCount: number;
  logicalBytes: number;
  permissions: CatalogPermissions;
}

export interface BackupFileSourceRecoveryPoint {
  nodeId: number;
  backupSetId: string;
  recoveryPointId: string;
  repositoryId: string;
  producingTaskId?: number;
  browseState: BackupFileSourceBrowseState;
  unavailableReason: CatalogCapabilityReason | null;
}

export interface BackupFileSourcePage<T> {
  items: T[];
  nextCursor: string | null;
}

export interface BackupFileSourceComparisonBreadcrumb {
  ref: AssetRef;
  name: string;
}

/**
 * Scoped comparison side. Raw provider metadata (mode, owner, MIME type) is not part of the
 * scoped response; only its changed-field labels are.
 */
export interface BackupFileSourceComparisonSide {
  ref: AssetRef;
  /** Canonical Catalog name; may be whitespace-only. */
  name: string;
  entryType: CatalogEntryType;
  size: number;
  modifiedAt: string | null;
  fingerprintStrength: CatalogFingerprintStrength;
  /** Authorized ancestors ordered root-first; excludes the entry itself and is empty at the root. */
  breadcrumb: BackupFileSourceComparisonBreadcrumb[];
  /**
   * Canonical names of the ancestors above a truncated breadcrumb, root first. Empty when the
   * breadcrumb reaches the root; names only, never references or provider paths.
   */
  omittedAncestorNames: string[];
}

export interface BackupFileSourceComparisonItem {
  kind: RecoveryPointDiffKind;
  base: BackupFileSourceComparisonSide | null;
  compare: BackupFileSourceComparisonSide | null;
  changedFields: RecoveryPointDiffChangedField[];
  contentEquality: RecoveryPointDiffContentEquality;
}

export interface BackupFileSourceComparisonPage {
  baseRecoveryPointId: string;
  compareRecoveryPointId: string;
  baseContentAvailability: CatalogContentAvailability;
  compareContentAvailability: CatalogContentAvailability;
  items: BackupFileSourceComparisonItem[];
  nextCursor: string | null;
}

export interface BackupRepositoryCatalogSummary {
  recoveryPointCount: number;
  completeCatalogCount: number;
  coverage: CatalogCoverageStatus;
  contentAvailability: CatalogContentAvailability;
  permissions: CatalogPermissions;
}

export type BackupRepositoryLineageSource = "task_link" | "recovery_point";

export interface BackupRepositoryLineage {
  source: BackupRepositoryLineageSource;
  taskRepositoryLinkId?: string;
  taskId?: number;
  taskName: string;
  nodeId: number;
  nodeName: string;
  publicationMode?: BackupPublicationMode;
  recoveryPointId?: string;
  recoveryPointState?: RecoveryPointState;
  pointSemantics?: RecoveryPointSemantics;
  active: boolean;
}

export interface BackupRepository {
  id: string;
  providerKind: BackupProviderKind;
  displayName: string;
  description: string;
  versionMode: BackupVersionMode;
  status: BackupRepositoryStatus;
  capabilityRevision: number;
  capabilities: CatalogCapabilitySet;
  immutabilityLevel: BackupImmutabilityLevel;
  lastSeenAt: string | null;
  lastReconciledAt: string | null;
  createdAt: string;
  updatedAt: string;
  accessActive: boolean;
  lineages: BackupRepositoryLineage[];
  catalog: BackupRepositoryCatalogSummary;
}

export interface BackupRepositoryPage {
  items: Array<CatalogProjection<BackupRepository>>;
  nextCursor: string | null;
}

export type RetentionPolicyScopeKind = "repository" | "task_link";
export type RetentionPolicyStatus = "active" | "deleted";
export type RetentionCalendarUnit = "day" | "week" | "month" | "year";
export type RecoveryPointHoldType = "operational" | "legal";
export type RecoveryPointHoldRecordState = "active" | "released";
export type ImportCandidateKind =
  | "native_snapshot"
  | "xirang_manifest"
  | "imported_baseline"
  | "mutable_head";
export type ImportReviewState = "pending" | "accepted" | "rejected";
export type ImportReviewDecision = "accepted" | "rejected";
export type BackupRebuildReason =
  | "invalid_manifest"
  | "catalog_start_failed"
  | "derived_queue_failed";
export type PurgePlanStatus = "ready" | "bound" | "executing" | "consumed" | "invalidated";

export interface RetentionPolicyRules {
  version: number;
  age?: { keepDays: number };
  count?: { keepLatest: number };
  calendar?: Array<{ unit: RetentionCalendarUnit; keep: number }>;
}

export interface BackupRetentionPolicy {
  id: string;
  scopeKind: RetentionPolicyScopeKind;
  scopeId: string;
  revision: number;
  rules: RetentionPolicyRules;
  ruleDigest: string;
  status: RetentionPolicyStatus;
  createdBy: number;
  updatedBy: number;
  createdAt: string;
  updatedAt: string;
}

export interface BackupRetentionPolicyPage {
  items: Array<CatalogProjection<BackupRetentionPolicy>>;
  nextCursor: string | null;
}

export interface BackupRetentionImpactPoint {
  recoveryPointId: string;
  pointRevision: number;
  capabilityRevision: number;
}

export interface BackupRetentionImpact {
  policyId: string;
  policyRevision: number;
  impactRevision: number;
  evaluatedAt: string;
  selectedCount: number;
  holdCount: number;
  leaseCount: number;
  wormCount: number;
  points: BackupRetentionImpactPoint[];
  nextCursor?: string | null;
}

export interface BackupRetentionPurgeImpact {
  repositoryId: string;
  impactRevision: number;
  selectedCount: number;
  holdCount: number;
  leaseCount: number;
  wormCount: number;
  points: BackupRetentionImpactPoint[];
}

export interface BackupRetentionHoldRecord {
  id: string;
  recoveryPointId: string;
  holdType: RecoveryPointHoldType;
  state: RecoveryPointHoldRecordState;
  createdBy: number;
  expiresAt: string | null;
  releasedBy: number | null;
  releasedAt: string | null;
  createdAt: string;
  updatedAt: string;
}

export interface BackupRetentionPurgePlanItem {
  recoveryPointId: string;
  pointRevision: number;
  capabilityRevision: number;
}

export interface BackupRetentionPurgePlan {
  id: string;
  repositoryId: string;
  revision: number;
  impactRevision: number;
  expiresAt: string;
  holdCount: number;
  leaseCount: number;
  wormCount: number;
  status: PurgePlanStatus;
  itemCount: number;
  items: BackupRetentionPurgePlanItem[];
}

export interface BackupRetentionPurgeResult {
  planId: string;
  claimed: number;
  blocked: number;
}

export interface BackupImportCandidate {
  id: string;
  repositoryId: string;
  kind: ImportCandidateKind;
  state: ImportReviewState;
  acceptedRecoveryPointId?: string;
  quarantined: boolean;
  createdAt: string;
  reviewedAt: string | null;
}

export interface BackupImportDiscoveryResult {
  candidates: Array<CatalogProjection<BackupImportCandidate>>;
  nextCursor: string | null;
  discovered: number;
  existing: number;
}

export interface BackupImportCandidatePage {
  items: Array<CatalogProjection<BackupImportCandidate>>;
  nextCursor: string | null;
}

export interface BackupRebuildResult {
  accepted: number;
  catalogStarted: number;
  derivedQueued: number;
  partial: number;
  failed: number;
  reasons: Partial<Record<BackupRebuildReason, number>>;
  nextCursor: string | null;
}

export interface BackupRepositoryMutationSnapshot {
  id: string;
  providerKind: BackupProviderKind;
  displayName: string;
  description: string;
  versionMode: BackupVersionMode;
  status: BackupRepositoryStatus;
  capabilityRevision: number;
  capabilities: CatalogCapabilitySet;
  immutabilityLevel: BackupImmutabilityLevel;
  lastSeenAt: string | null;
  lastReconciledAt: string | null;
  createdAt: string;
  updatedAt: string;
}

export interface BackupRepositoryMutationResult {
  repository: BackupRepositoryMutationSnapshot;
  mutablePoint: BackupRecoveryPointSnapshot | null;
}

export interface RecoveryPointLineage {
  producingTaskId?: number;
  producingTaskRunId?: number;
  sourceRecoveryPointId?: string;
}

export interface BackupRecoveryPointSnapshot {
  id: string;
  repositoryId: string;
  lineage: RecoveryPointLineage;
  semantics: RecoveryPointSemantics;
  state: RecoveryPointState;
  physicalAvailability: RecoveryPointPhysicalAvailability;
  holdState: RecoveryPointHoldState;
  immutabilityLevel: BackupImmutabilityLevel;
  manifestDigest: string;
  entryCount: number;
  logicalBytes: number;
  capturedAt: string | null;
  committedAt: string | null;
  observedAt: string | null;
  capabilityRevision: number;
  capabilities: CatalogCapabilitySet;
  createdAt: string;
  updatedAt: string;
}

export interface BackupRecoveryPoint extends BackupRecoveryPointSnapshot {
  producingTaskName: string;
  producingNodeId: number;
  producingNodeName: string;
  catalog: CatalogProjection<CatalogStatus>;
  /** Identifies a committed point produced by a composed task. */
  composedSource?: true;
  sourceProofStored?: boolean;
  recoveryEnabled?: boolean;
  recoveryMaxItems?: number;
  recoveryMaxBytes?: number;
}

export type ComposedRecoveryPointSourceKind = "files" | "sqlite" | "postgres";

/** One verified source of a composed recovery point, resolved to its exact Catalog output. */
export interface ComposedRecoveryPointSource {
  id: string;
  kind: ComposedRecoveryPointSourceKind;
  /** Clean relative output path inside the recovery point. */
  output: string;
  /** Optional UTC RFC3339 capture start time emitted for v2 composed recovery points. */
  startedAt?: string;
  capturedAt: string;
  verified: true;
  outputRef: AssetRef;
  outputType: "file" | "directory";
  /** Directory holding the output; `null` when the output sits at the point root. */
  parentRef: AssetRef | null;
}

export interface ComposedRecoveryPointSources {
  recoveryPointId: string;
  catalogGenerationId: string;
  sources: ComposedRecoveryPointSource[];
}

export interface RecoveryPointPage {
  items: Array<CatalogProjection<BackupRecoveryPoint>>;
  nextCursor: string | null;
}

export type EvidenceLayerStatus = "recorded" | "unavailable" | "not_recorded" | "invalid";
export type ManifestCompleteness = "complete" | "partial" | "unavailable";
export type ProviderCompletionClass = "known_exit_zero" | "known_nonzero" | "outcome_unknown";
export type CatalogPublicationFailureCode =
  | "publication_precondition_missing"
  | "publication_in_progress"
  | "publication_session_abandoned"
  | "evidence_missing_summary"
  | "evidence_malformed_stream"
  | "evidence_duplicate_summary"
  | "evidence_non_final_summary"
  | "evidence_invalid_native_id"
  | "provider_nonzero_exit"
  | "provider_timeout"
  | "provider_canceled"
  | "provider_resource_limit"
  | "provider_outcome_unknown"
  | "provider_completion_unproven"
  | "provider_snapshot_rewritten"
  | "repository_identity_drift"
  | "run_tag_missing"
  | "ambiguous_run_tags"
  | "native_point_conflict"
  | "manifest_partial"
  | "manifest_unavailable"
  | "lease_fence_lost"
  | "publication_deadline_exceeded"
  | "snapshot_missing_at_deadline"
  | "legacy_fallback_blocked"
  | "legacy_operation_blocked"
  | "source_drift"
  | "external_writer_detected"
  | "unexpected_version"
  | "marker_mismatch"
  | "manifest_mismatch";

export interface RecoveryPointLineageEvidence {
  status: EvidenceLayerStatus;
  taskId?: number;
  taskRunId?: number;
  taskName: string;
  nodeId: number;
  nodeName: string;
  trigger: TaskRunTriggerType | null;
  runStatus: TaskStatus | null;
  startedAt: string | null;
  finishedAt: string | null;
}

export interface RecoveryPointManifestEvidence {
  status: EvidenceLayerStatus;
  id: string;
  revision: number;
  digestAlgorithm: string;
  digest: string;
  entryCount: number;
  logicalBytes: number;
  generator: string;
  generatorVersion: string;
  completeness: ManifestCompleteness | null;
  createdAt: string | null;
  updatedAt: string | null;
}

export interface RecoveryPointPublicationEvidence {
  status: EvidenceLayerStatus;
  provider: BackupProviderKind | null;
  completion: ProviderCompletionClass | null;
  failureCode: CatalogPublicationFailureCode | null;
  captureStartedAt: string | null;
  captureFinishedAt: string | null;
  filesProcessed: number;
  logicalBytes: number;
  commitRecorded: boolean;
}

export interface RecoveryPointRestoreDrillSummary {
  taskRunId: number;
  status: RestoreDrillStatus;
  failedStep: string;
  confidenceEligible: boolean;
  startedAt: string | null;
  finishedAt: string | null;
  durationMs: number;
}

export interface RecoveryPointRestoreDrillEvidence {
  status: EvidenceLayerStatus;
  items: RecoveryPointRestoreDrillSummary[];
}

export interface RecoveryPointEvidence {
  recoveryPointId: string;
  lineage: RecoveryPointLineageEvidence;
  manifest: RecoveryPointManifestEvidence;
  publicationVerification: RecoveryPointPublicationEvidence;
  restoreDrills: RecoveryPointRestoreDrillEvidence;
}

export type CatalogEntryType = "file" | "directory" | "symlink" | "hardlink" | "special" | "unknown";
export type CatalogFingerprintStrength = "strong" | "weak" | "none";

export interface AssetRef {
  recoveryPointId: string;
  entryId: string;
}

export interface BackupAssetBreadcrumb {
  ref: AssetRef;
  name: string;
}

export interface BackupAssetDirectoryEntry {
  ref: AssetRef;
  name: string;
}

export interface BackupAssetDirectoryContext {
  current: BackupAssetDirectoryEntry | null;
  parent: AssetRef | null;
  breadcrumb: BackupAssetBreadcrumb[];
}

export interface BackupAsset {
  ref: AssetRef;
  parentRef: AssetRef | null;
  name: string;
  entryType: CatalogEntryType;
  size: number;
  modifiedAt: string | null;
  mode: string;
  owner: string;
  mimeType: string;
  fingerprintStrength: CatalogFingerprintStrength;
  breadcrumb: BackupAssetBreadcrumb[];
}

export interface BackupAssetPage {
  items: Array<CatalogProjection<BackupAsset>>;
  nextCursor: string | null;
  directory: BackupAssetDirectoryContext;
}

export interface BackupAssetVersion {
  ref: AssetRef;
  capturedAt: string | null;
  size: number;
  entryType: CatalogEntryType;
}

export interface BackupAssetVersionPage {
  items: BackupAssetVersion[];
}

export type BackupContentAction = "preview" | "download";
export type BackupContentRenderer =
  | "escaped_text"
  | "plain_text"
  | "safe_raster"
  | "same_origin_pdf"
  | "native_audio"
  | "native_video"
  | "metadata_hex"
  | "attachment";
export type BackupContentProfile =
  | "text_v1"
  | "text_v2"
  | "raster_v1"
  | "pdf_v1"
  | "audio_v1"
  | "video_v1"
  | "hex_v1"
  | "original_v1";
export type BackupContentRangePolicy = "none" | "single";
export type BackupContentClassification = "non_secret" | "secret" | "unknown";

export interface BackupContentTicket {
  schemaVersion: 1;
  contentUrl: string;
  action: BackupContentAction;
  renderer: BackupContentRenderer;
  profile: BackupContentProfile;
  contentType: string;
  contentLength: number;
  truncated: boolean;
  etag: string;
  lastModified: string | null;
  range: BackupContentRangePolicy;
  classification: BackupContentClassification;
  expiresAt: string;
  idleExpiresAt: string;
  capabilityReason: CatalogCapabilityReason | null;
  fallbackActions: BackupContentAction[];
}

export type BackupExportArchiveFormat = "zip" | "tar";
export type BackupExportArchiveProfile = "zip_deflate_v1" | "tar_none_v1" | "tar_gzip_v1";
export type BackupExportExecutionState =
  | "queued"
  | "running"
  | "retry_wait"
  | "sealing"
  | "ready"
  | "cancel_requested"
  | "failed"
  | "source_expired"
  | "canceled"
  | "expiring"
  | "expired";
export type BackupExportCleanupState = "none" | "revoking" | "purging" | "purged" | "purge_failed";
export type BackupExportItemState = "pending" | "read" | "packed" | "skipped" | "failed";
export type BackupExportResultKind = "complete" | "partial";
export type BackupExportAttemptState = "active" | "sealing" | "sealed" | "failed" | "canceled" | "superseded";
export type BackupExportErrorCategory =
  | "source_changed"
  | "source_expired"
  | "link_metadata_unavailable"
  | "special_file_skipped"
  | "artifact_missing"
  | "artifact_tampered"
  | "key_unavailable"
  | "quota_exceeded"
  | "deadline"
  | "canceled"
  | "internal_failure"
  | "worker_unavailable"
  | "provider_unavailable";

export interface BackupExportItemStatus {
  id: string;
  ref?: AssetRef;
  ordinal: number;
  state: BackupExportItemState;
  logicalBytes: number;
  providerBytes: number;
  errorCategory: BackupExportErrorCategory | null;
}

export interface BackupExportAttemptProgress {
  attemptNumber: number;
  state: BackupExportAttemptState;
  itemCount: number;
  logicalBytes: number;
  providerBytes: number;
  leaseExpiresAt: string;
}

export interface BackupExportJob {
  schemaVersion: 1;
  id: string;
  selectionDigest: string;
  archiveFormat: BackupExportArchiveFormat;
  archiveProfile: BackupExportArchiveProfile;
  executionState: BackupExportExecutionState;
  resultKind: BackupExportResultKind | null;
  cleanupState: BackupExportCleanupState;
  itemCount: number;
  packedCount: number;
  skippedCount: number;
  failedCount: number;
  logicalBytes: number;
  providerBytes: number;
  artifactBytes: number;
  errorCategory: BackupExportErrorCategory | null;
  createdAt: string;
  absoluteDeadline: string;
  readyAt: string | null;
  expiresAt: string | null;
  attempt: BackupExportAttemptProgress | null;
  items: BackupExportItemStatus[];
  nextCursor: string | null;
  pollAfterSeconds: number;
  canCancel: boolean;
  canDownload: boolean;
}

export interface BackupExportCreateResult {
  job: BackupExportJob;
  replay: boolean;
}

export interface BackupExportDownloadTicket {
  schemaVersion: 1;
  contentUrl: string;
  contentType: string;
  contentLength: number;
  etag: string;
  range: BackupContentRangePolicy;
  expiresAt: string;
  idleExpiresAt: string;
}

export type BackupArchiveMemberState = "queued" | "running" | "ready" | "failed" | "canceled" | "expired";
export type BackupArchiveFailureProduct = "encrypted" | "unsupported" | "limit" | "unsafe" | "unavailable";
export type BackupArchiveFallbackAction = "download_original";
export type BackupArchiveFallbackReason = "original_download_unavailable";
export type BackupArchiveEntryWarning = "none";

export interface BackupArchiveIndexEntry {
  id: string;
  parentId: string | null;
  displayName: string;
  type: "file";
  size: number;
  mediaType: string;
  warning: BackupArchiveEntryWarning;
}

export interface BackupArchiveIndex {
  schemaVersion: 1;
  indexRevision: string;
  expiresAt: string;
  entries: BackupArchiveIndexEntry[];
}

export interface BackupArchiveMemberCreateResult {
  schemaVersion: 1;
  requestId: string;
  state: "queued";
}

export interface BackupArchiveFallback {
  action: BackupArchiveFallbackAction | null;
  reason: BackupArchiveFallbackReason | null;
}

export interface BackupArchiveMemberStatus {
  schemaVersion: 1;
  requestId: string;
  state: BackupArchiveMemberState;
  failureProduct: BackupArchiveFailureProduct | null;
  fallback: BackupArchiveFallback;
  retryable: boolean;
  terminal: boolean;
}

export type BackupProcessingRepresentation =
  | "thumbnail"
  | "text"
  | "document_pages"
  | "media_preview"
  | "archive_index";
export type BackupProcessingProductState =
  | "native"
  | "derived"
  | "partial"
  | "unsupported"
  | "not_deployed"
  | "queued"
  | "failed";
export type BackupProcessingFallbackAction = "native_preview" | "download";
export type BackupProcessingFreshness = "current" | "stale";
export type BackupProcessingCoverage = "complete" | "partial";
export type BackupProcessingScanStatus = "not_scanned" | "no_finding" | "finding" | "stale";
export type BackupProcessingSensitivityStatus = "non_secret" | "secret" | "unknown" | "stale";

export interface BackupProcessingProduct {
  schemaVersion: 1;
  jobId: string | null;
  state: BackupProcessingProductState;
  representation: BackupProcessingRepresentation;
  capability: string | null;
  profile: string | null;
  coverage: BackupProcessingCoverage | null;
  freshness: BackupProcessingFreshness | null;
  scanStatus: BackupProcessingScanStatus | null;
  sensitivityStatus: BackupProcessingSensitivityStatus | null;
  reason: string | null;
  retryable: boolean;
  fallbackActions: BackupProcessingFallbackAction[];
  pollAfterSeconds: number;
  terminal: boolean;
}

export interface BackupAssetProcessingState {
  schemaVersion: 1;
  representations: BackupProcessingProduct[];
}

export interface BackupProcessingCoverageBucket {
  capability: string;
  profile: string;
  eligible: number;
  completed: number;
  partial: number;
  queued: number;
  failed: number;
  unsupported: number;
  notDeployed: number;
  stale: number;
}

export interface BackupProcessingCoverageSummary extends Omit<BackupProcessingCoverageBucket, "capability" | "profile"> {
  schemaVersion: 1;
  generatedAt: string;
  backlogAgeBucket: string;
  estimatedSeconds: number | null;
  byCapability: BackupProcessingCoverageBucket[];
}

export interface BackupProcessingUpdaterCapabilityChange {
  capability: string;
  capabilitySchema: string;
  profiles: string[];
}

export type BackupProcessingUpdaterCandidateState =
  | "registered"
  | "verified"
  | "active"
  | "superseded"
  | "failed";

export interface BackupProcessingUpdaterCandidate {
  candidateId: string;
  sourceKind: "builtin" | "admin_registered";
  sourceId: string;
  version: string;
  manifestDigest: string;
  signingKeyFingerprint: string;
  bundleFingerprint: string;
  state: BackupProcessingUpdaterCandidateState;
  reason: string | null;
  verifiedAt: string | null;
  activatedAt: string | null;
  capabilityChanges: BackupProcessingUpdaterCapabilityChange[];
}

export type BackupProcessingBundledDefinitionsState =
  | "current"
  | "updating"
  | "expiring"
  | "expired"
  | "unavailable";

export interface BackupProcessingBundledDefinitions {
  state: BackupProcessingBundledDefinitionsState;
  dailyVersion: number | null;
  builtAt: string | null;
  checkedAt: string | null;
  nextCheck: string | null;
  lastUpdateFailed: boolean;
}

export interface BackupProcessingUpdaterStatus {
  schemaVersion: 1;
  enabled: boolean;
  onlineEnabled: boolean;
  active: BackupProcessingUpdaterCandidate | null;
  bundledDefinitions: BackupProcessingBundledDefinitions | null;
}

export interface BackupProcessingBackfillPolicy {
  schemaVersion: 1;
  revision: string;
  paused: boolean;
  batchSize: number;
  jobsPerHour: number;
  bytesPerHour: number;
  providerConcurrency: number;
  capabilityConcurrency: number;
}

export interface BackupProcessingAdminControl {
  schemaVersion: 1;
  configured: boolean;
  localEnabled: boolean;
  remoteEnabled: boolean;
  activeWorkers: number;
  backfillPolicy: BackupProcessingBackfillPolicy;
}

export type AssetSearchField = "any" | "name" | "path" | "extension" | "tag" | "content" | "ocr";
export type AssetSearchHitField = Exclude<AssetSearchField, "any"> | "type" | "modified_time";
export type AssetSearchSort = "relevance" | "name_asc" | "modified_desc";
export type AssetSearchScopeMode = "current" | "all_retained" | "exact_points";
export type AssetSearchCoverageStatus = "complete" | "partial" | "building" | "failed" | "unavailable";
export type AssetSearchStalenessStatus = "fresh" | "stale" | "unknown";
export type AssetSearchTotalRelation = "exact" | "lower_bound" | "unavailable";

export type AssetSearchQueryNode =
  | { op: "and" | "or"; children: AssetSearchQueryNode[] }
  | { op: "not"; children: [AssetSearchQueryNode] }
  | { op: "term"; field: AssetSearchField; text: string }
  | { op: "type"; values: CatalogEntryType[] }
  | { op: "modified_time"; from: string | null; to: string | null };

export interface AssetSearchScope {
  mode: AssetSearchScopeMode;
  repositoryIds: string[];
  taskIds: number[];
  recoveryPointIds: string[];
}

export interface AssetSearchRequest {
  schemaVersion: 1;
  root: AssetSearchQueryNode;
  scope: AssetSearchScope;
  sort: AssetSearchSort;
  limit: number;
  cursor: string | null;
}

export interface AssetSearchIndexStatus {
  recoveryPointId: string;
  catalogGenerationId: string | null;
  searchGenerationId: string | null;
  projectionRevision: number;
  coverage: AssetSearchCoverageStatus;
  staleness: AssetSearchStalenessStatus;
}

export interface AssetSearchSnippet {
  field: "content" | "ocr";
  text: string;
}

export interface AssetSearchHit {
  ref: AssetRef;
  asset: BackupAsset;
  hitFields: AssetSearchHitField[];
  score: number;
  snippet: AssetSearchSnippet | null;
  retainedVersionCount?: number;
}

export interface AssetSearchSuggestion {
  field: AssetSearchHitField;
  value: string;
}

export interface AssetSearchResponse {
  queryGeneration: string;
  indexes: AssetSearchIndexStatus[];
  items: AssetSearchHit[];
  nextCursor: string | null;
  total: number | null;
  totalRelation: AssetSearchTotalRelation;
  authoritativeEmpty: boolean;
  coverage: { status: AssetSearchCoverageStatus };
  suggestions: AssetSearchSuggestion[];
  capabilities: { metadata: boolean; content: boolean };
  permissions: { list: boolean; secretReveal: boolean };
}

export type SavedSearchState = "active" | "broken" | "blocked";
export type SavedSearchReason =
  | "point_retired"
  | "point_expiring"
  | "point_expired"
  | "point_failed"
  | "point_purge_blocked"
  | "point_missing"
  | "scope_unauthorized"
  | "ast_schema_unsupported";

export interface SavedAssetSearch {
  id: string;
  query: AssetSearchRequest;
  version: number;
  state: SavedSearchState;
  stateReason: SavedSearchReason | null;
  brokenAt: string | null;
  createdAt: string;
  updatedAt: string;
}

export type AssetOverlayState = "active" | "tombstone";
export type AssetOverlayTombstoneReason =
  | "source_retired"
  | "source_expiring"
  | "source_expired"
  | "source_failed"
  | "source_purge_blocked"
  | "source_missing";

export interface BackupAssetFavorite {
  id: string;
  ref: AssetRef;
  label: string;
  state: AssetOverlayState;
  tombstoneReason: AssetOverlayTombstoneReason | null;
  version: number;
  createdAt: string;
  updatedAt: string;
}

export interface BackupAssetTag {
  id: string;
  name: string;
  version: number;
  createdAt: string;
  updatedAt: string;
}

export interface BackupAssetTagAssignment {
  id: string;
  tagId: string;
  ref: AssetRef;
  state: AssetOverlayState;
  tombstoneReason: AssetOverlayTombstoneReason | null;
  version: number;
}

export interface BackupAssetRecentAccess {
  id: string;
  ref: AssetRef;
  accessCount: number;
  lastAccessedAt: string;
  expiresAt: string;
  version: number;
}

export interface BackupAssetOverlayPage<T> {
  items: T[];
  nextCursor: string | null;
}

export type RecoveryPointDiffKind = "added" | "removed" | "modified" | "type_changed";
export type RecoveryPointDiffContentEquality = "equal" | "different" | "unknown";
export type RecoveryPointDiffProviderStatus = "supported" | "unavailable" | "not_applicable";
export type RecoveryPointDiffChangedField =
  | "name"
  | "entry_type"
  | "size"
  | "modified_at"
  | "mode"
  | "owner"
  | "mime_type"
  | "fingerprint_strength"
  | "content";

export interface RecoveryPointDiffSide {
  ref: AssetRef;
  name: string;
  entryType: CatalogEntryType;
  size: number;
  modifiedAt: string | null;
  mode: string;
  owner: string;
  mimeType: string;
  fingerprintStrength: CatalogFingerprintStrength;
}

export interface RecoveryPointDiffItem {
  kind: RecoveryPointDiffKind;
  base: RecoveryPointDiffSide | null;
  compare: RecoveryPointDiffSide | null;
  changedFields: RecoveryPointDiffChangedField[];
  contentEquality: RecoveryPointDiffContentEquality;
}

export interface RecoveryPointDiffProviderEvidence {
  status: RecoveryPointDiffProviderStatus;
  reason: CatalogCapabilityReason | null;
}

export interface RecoveryPointDiff {
  items: RecoveryPointDiffItem[];
  nextCursor: string | null;
  providerEvidence: RecoveryPointDiffProviderEvidence;
}

export type ConfigImportEntity = "nodes" | "ssh_keys" | "policies" | "tasks" | "system_settings";
export type ConfigImportWarningCode =
  | "invalid_input"
  | "invalid_scope"
  | "backup_scope_change_blocked"
  | "unresolved_node_scope"
  | "invalid_private_key"
  | "missing_private_key"
  | "missing_password"
  | "missing_inline_private_key"
  | "unresolved_ssh_key"
  | "duplicate_name"
  | "invalid_reference"
  | "reference_conflict"
  | "composed_credential_unavailable"
  | "composed_node_mapping_unavailable"
  | "composed_rebind_required"
  | "composed_existing_binding";

export interface ConfigImportWarning {
  entity: ConfigImportEntity;
  index: number;
  name?: string;
  code: ConfigImportWarningCode;
}

export interface ConfigImportResult {
  nodes: number;
  sshKeys: number;
  policies: number;
  tasks: number;
  systemSettings: number;
  imported: number;
  skipped: number;
  created: number;
  updated: number;
  rejected: number;
  disabledImported: number;
  warnings: ConfigImportWarning[];
  warningsTruncated: number;
}

export type ConfigImportConflict = "skip" | "overwrite";

export type ConfigImportPendingCheckCode = "retained_secret" | "allocated_identity" | "pending_reference";

export interface ConfigImportPendingCheck {
  entity: ConfigImportEntity;
  index: number;
  code: ConfigImportPendingCheckCode;
}

export interface ConfigImportPreviewEntityCounts {
  entity: ConfigImportEntity;
  input: number;
  created: number;
  updated: number;
  skipped: number;
  rejected: number;
  pendingValidation: number;
  disabledImported: number;
}

export interface ConfigImportPreviewSystemSettings {
  willWrite: boolean;
  created: number;
  updated: number;
  appliesInSkip: boolean;
}

export type ConfigImportPreviewSecretEntity = "nodes" | "ssh_keys";
export type ConfigImportPreviewSecretField = "password" | "private_key";
export type ConfigImportPreviewSecretAction = "supplied" | "preserved" | "missing" | "skipped" | "rejected";

export interface ConfigImportPreviewSecret {
  entity: ConfigImportPreviewSecretEntity;
  index: number;
  field: ConfigImportPreviewSecretField;
  present: boolean;
  action: ConfigImportPreviewSecretAction;
}

export type ConfigImportPreviewAssetEntity =
  | "backup_repositories"
  | "task_repository_links"
  | "backup_retention_policies"
  | "recovery_point_holds";

export type ConfigImportPreviewAssetStatus = "unknown" | "not_present" | "unsupported";

export interface ConfigImportPreviewAsset {
  entity: ConfigImportPreviewAssetEntity;
  input: number;
  status: ConfigImportPreviewAssetStatus;
}

export interface ConfigImportPreview {
  conflict: ConfigImportConflict;
  basis: "current_snapshot";
  entities: [
    ConfigImportPreviewEntityCounts & { entity: "nodes" },
    ConfigImportPreviewEntityCounts & { entity: "ssh_keys" },
    ConfigImportPreviewEntityCounts & { entity: "policies" },
    ConfigImportPreviewEntityCounts & { entity: "tasks" },
    ConfigImportPreviewEntityCounts & { entity: "system_settings" },
  ];
  warnings: ConfigImportWarning[];
  pendingChecks: ConfigImportPendingCheck[];
  pendingChecksTruncated: number;
  warningsTruncated: number;
  systemSettings: ConfigImportPreviewSystemSettings;
  secrets: ConfigImportPreviewSecret[];
  secretsTruncated: number;
  assetGraph: [
    ConfigImportPreviewAsset & { entity: "backup_repositories" },
    ConfigImportPreviewAsset & { entity: "task_repository_links" },
    ConfigImportPreviewAsset & { entity: "backup_retention_policies" },
    ConfigImportPreviewAsset & { entity: "recovery_point_holds" },
  ];
  requiresApplyValidation: true;
}
