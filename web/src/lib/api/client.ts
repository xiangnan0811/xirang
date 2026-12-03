import { createAlertsApi } from "./alerts-api";
import { createAuthApi } from "./auth-api";
import type { CredentialAccessGrantsApi } from "./credential-access-grants-api";
import { createIntegrationsApi } from "./integrations-api";
import { createNodesApi } from "./nodes-api";
import { createOverviewApi } from "./overview-api";
import { createPoliciesApi } from "./policies-api";
import { createSSHKeysApi } from "./ssh-keys-api";
import { createTasksApi } from "./tasks-api";
import { createTOTPApi } from "./totp-api";
import { createUsersApi } from "./users-api";
import { createSystemApi } from "./system-api";
import { createDockerApi } from "./docker-api";
import { createStorageGuideApi } from "./storage-guide-api";
import { createAlertDeliveriesApi } from "./alert-deliveries";
import { createAppCredentialsApi } from "./app-credentials";
import type { AnomalyDetector, AnomalyEvent, AnomalyListResult, LogEvent, TaskRunRecord } from "@/types/domain";
import type { AnomalyListQuery } from "./anomaly";
import { AuthTransitionRejectedError, getAuthSessionGeneration, isAuthTransitionActive } from "./core";

type TaskRunsApi = {
  getTaskRuns(token: string, taskId: number, options?: { page?: number; pageSize?: number; status?: string; signal?: AbortSignal }): Promise<{ items: TaskRunRecord[]; total: number; page: number; pageSize: number }>;
  getTaskRun(token: string, runId: number, options?: { signal?: AbortSignal }): Promise<TaskRunRecord>;
  getTaskRunLogs(token: string, runId: number, options?: { beforeId?: number; limit?: number; level?: "info" | "warn" | "error"; signal?: AbortSignal }): Promise<LogEvent[]>;
};

type AnomalyApi = {
  listAnomalyEvents(token: string, query?: AnomalyListQuery, options?: { signal?: AbortSignal }): Promise<AnomalyListResult>;
  listNodeAnomalyEvents(token: string, nodeId: number, options?: { limit?: number; detector?: AnomalyDetector }, requestOptions?: { signal?: AbortSignal }): Promise<AnomalyEvent[]>;
};

type AuditApi = ReturnType<typeof import("./audit-api").createAuditApi>;
type CredentialAuditApi = ReturnType<typeof import("./credential-audit-api").createCredentialAuditApi>;
type SLOApi = ReturnType<typeof import("./slo").createSLOApi>;
type BatchApi = ReturnType<typeof import("./batch-api").createBatchApi>;
type ConfigApi = ReturnType<typeof import("./config-api").createConfigApi>;
type SilencesApi = ReturnType<typeof import("./silences").createSilencesApi>;

export { ApiError } from "./core";

type BackupAssetsApi = ReturnType<typeof import("./backup-assets-api").createBackupAssetsApi>;
type BackupAssetSearchApi = ReturnType<
  typeof import("./backup-asset-search-api").createBackupAssetSearchApi
>;
type BackupAssetOverlaysApi = ReturnType<
  typeof import("./backup-asset-overlays-api").createBackupAssetOverlaysApi
>;
type BackupContentApi = ReturnType<typeof import("./backup-content-api").createBackupContentApi>;
type BackupRetentionApi = ReturnType<
  typeof import("./backup-retention-api").createBackupRetentionApi
>;
type BackupRepositoriesApi = ReturnType<
  typeof import("./backup-repositories-api").createBackupRepositoriesApi
>;
type BackupFileSourcesApi = ReturnType<
  typeof import("./backup-file-sources-api").createBackupFileSourcesApi
>;
type RecoveryPointsApi = ReturnType<
  typeof import("./recovery-points-api").createRecoveryPointsApi
>;

let backupAssetsApiPromise: Promise<BackupAssetsApi> | undefined;
let backupAssetSearchApiPromise: Promise<BackupAssetSearchApi> | undefined;
let backupAssetOverlaysApiPromise: Promise<BackupAssetOverlaysApi> | undefined;
let backupContentApiPromise: Promise<BackupContentApi> | undefined;
let backupRetentionApiPromise: Promise<BackupRetentionApi> | undefined;
let backupRepositoriesApiPromise: Promise<BackupRepositoriesApi> | undefined;
let backupFileSourcesApiPromise: Promise<BackupFileSourcesApi> | undefined;
let recoveryPointsApiPromise: Promise<RecoveryPointsApi> | undefined;
let auditApiPromise: Promise<AuditApi> | undefined;
let credentialAuditApiPromise: Promise<CredentialAuditApi> | undefined;
let sloApiPromise: Promise<SLOApi> | undefined;
let taskRunsApiPromise: Promise<TaskRunsApi> | undefined;
let anomalyApiPromise: Promise<AnomalyApi> | undefined;
let credentialAccessGrantsApiPromise: Promise<CredentialAccessGrantsApi> | undefined;
let batchApiPromise: Promise<BatchApi> | undefined;
let configApiPromise: Promise<ConfigApi> | undefined;
let silencesApiPromise: Promise<SilencesApi> | undefined;

async function withCurrentRequest<T, R>(load: () => Promise<T>, signal: AbortSignal | undefined, perform: (api: T) => Promise<R>): Promise<R> {
  const generation = getAuthSessionGeneration();
  const assertCurrent = () => {
    if (isAuthTransitionActive()) throw new AuthTransitionRejectedError();
    signal?.throwIfAborted();
    if (generation !== getAuthSessionGeneration()) throw new DOMException("Aborted", "AbortError");
  };
  assertCurrent();
  const api = await load();
  assertCurrent();
  return perform(api);
}

function loadCredentialAccessGrantsApi(): Promise<CredentialAccessGrantsApi> {
  // A static import would load the grant codecs on every route, before any grant request.
  credentialAccessGrantsApiPromise ??= import("./credential-access-grants-api").then(({ createCredentialAccessGrantsApi }) => createCredentialAccessGrantsApi());
  return credentialAccessGrantsApiPromise;
}

const lazyCredentialAccessGrantsApi: CredentialAccessGrantsApi = {
  listCredentialAccessGrants(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, args[2]?.signal, (api) => api.listCredentialAccessGrants(...args)); },
  requestTerminalCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestTerminalCredentialGrant(...args)); },
  requestConfigImportCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestConfigImportCredentialGrant(...args)); },
  requestConfigExportCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestConfigExportCredentialGrant(...args)); },
  requestSystemBackupDownloadCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, args[3].signal, (api) => api.requestSystemBackupDownloadCredentialGrant(...args)); },
  requestSnapshotRestoreCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestSnapshotRestoreCredentialGrant(...args)); },
  requestTaskRestoreCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestTaskRestoreCredentialGrant(...args)); },
  requestTaskManualTriggerCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestTaskManualTriggerCredentialGrant(...args)); },
  requestTaskBatchTriggerCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestTaskBatchTriggerCredentialGrant(...args)); },
  requestBatchCommandCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestBatchCommandCredentialGrant(...args)); },
  requestBatchCommandRetryCredentialGrant(...args) { return withCurrentRequest(loadCredentialAccessGrantsApi, undefined, (api) => api.requestBatchCommandRetryCredentialGrant(...args)); },
};

function loadAnomalyApi(): Promise<AnomalyApi> {
  // These page-only reads must not pull their codecs into the startup bundle.
  anomalyApiPromise ??= import("./anomaly").then((module) => module.createAnomalyApi());
  return anomalyApiPromise;
}

const lazyAnomalyApi: AnomalyApi = {
  async listAnomalyEvents(...args) {
    return withCurrentRequest(loadAnomalyApi, args[2]?.signal, (api) => api.listAnomalyEvents(...args));
  },
  async listNodeAnomalyEvents(...args) {
    return withCurrentRequest(loadAnomalyApi, args[3]?.signal, (api) => api.listNodeAnomalyEvents(...args));
  },
};

function loadTaskRunsApi(): Promise<TaskRunsApi> {
  taskRunsApiPromise ??= import("./task-runs-api").then((module) => module.createTaskRunsApi());
  return taskRunsApiPromise;
}

const lazyTaskRunsApi: TaskRunsApi = {
  async getTaskRuns(...args) { return withCurrentRequest(loadTaskRunsApi, args[2]?.signal, (api) => api.getTaskRuns(...args)); },
  async getTaskRun(...args) { return withCurrentRequest(loadTaskRunsApi, args[2]?.signal, (api) => api.getTaskRun(...args)); },
  async getTaskRunLogs(...args) { return withCurrentRequest(loadTaskRunsApi, args[2]?.signal, (api) => api.getTaskRunLogs(...args)); },
};

// Batch commands, config export/import and silences are used only by lazy pages
// and dialogs; keep them out of the startup bundle. The first call waits for the
// chunk, so a write that can be that first call takes its caller's AbortSignal or
// `isCurrent` check, which the API module re-checks immediately before dispatch.
function loadBatchApi(): Promise<BatchApi> {
  batchApiPromise ??= import("./batch-api").then((module) => module.createBatchApi());
  return batchApiPromise;
}

const lazyBatchApi: BatchApi = {
  createBatchCommand(...args) { return withCurrentRequest(loadBatchApi, undefined, (api) => api.createBatchCommand(...args)); },
  getBatchStatus(...args) { return withCurrentRequest(loadBatchApi, undefined, (api) => api.getBatchStatus(...args)); },
  deleteBatch(...args) { return withCurrentRequest(loadBatchApi, undefined, (api) => api.deleteBatch(...args)); },
  retryBatchCommand(...args) { return withCurrentRequest(loadBatchApi, undefined, (api) => api.retryBatchCommand(...args)); },
};

function loadConfigApi(): Promise<ConfigApi> {
  configApiPromise ??= import("./config-api").then((module) => module.createConfigApi());
  return configApiPromise;
}

const lazyConfigApi: ConfigApi = {
  exportConfig(...args) { return withCurrentRequest(loadConfigApi, args[3]?.signal, (api) => api.exportConfig(...args)); },
  importConfig(...args) { return withCurrentRequest(loadConfigApi, args[4]?.signal, (api) => api.importConfig(...args)); },
  previewConfig(...args) { return withCurrentRequest(loadConfigApi, args[3]?.signal, (api) => api.previewConfig(...args)); },
};

function loadSilencesApi(): Promise<SilencesApi> {
  silencesApiPromise ??= import("./silences").then((module) => module.createSilencesApi());
  return silencesApiPromise;
}

const lazySilencesApi: SilencesApi = {
  listSilences(...args) { return withCurrentRequest(loadSilencesApi, args[2]?.signal, (api) => api.listSilences(...args)); },
  createSilence(...args) { return withCurrentRequest(loadSilencesApi, undefined, (api) => api.createSilence(...args)); },
  deleteSilence(...args) { return withCurrentRequest(loadSilencesApi, undefined, (api) => api.deleteSilence(...args)); },
};

function loadBackupAssetsApi(): Promise<BackupAssetsApi> {
  backupAssetsApiPromise ??= import("./backup-assets-api").then((module) =>
    module.createBackupAssetsApi()
  );
  return backupAssetsApiPromise;
}

function loadBackupAssetSearchApi(): Promise<BackupAssetSearchApi> {
  backupAssetSearchApiPromise ??= import("./backup-asset-search-api").then((module) =>
    module.createBackupAssetSearchApi()
  );
  return backupAssetSearchApiPromise;
}

function loadBackupAssetOverlaysApi(): Promise<BackupAssetOverlaysApi> {
  backupAssetOverlaysApiPromise ??= import("./backup-asset-overlays-api").then((module) =>
    module.createBackupAssetOverlaysApi()
  );
  return backupAssetOverlaysApiPromise;
}

function loadBackupContentApi(): Promise<BackupContentApi> {
  backupContentApiPromise ??= import("./backup-content-api").then((module) =>
    module.createBackupContentApi()
  );
  return backupContentApiPromise;
}

function loadBackupRetentionApi(): Promise<BackupRetentionApi> {
  backupRetentionApiPromise ??= import("./backup-retention-api").then((module) =>
    module.createBackupRetentionApi()
  );
  return backupRetentionApiPromise;
}

function loadBackupRepositoriesApi(): Promise<BackupRepositoriesApi> {
  backupRepositoriesApiPromise ??= import("./backup-repositories-api").then((module) =>
    module.createBackupRepositoriesApi()
  );
  return backupRepositoriesApiPromise;
}

function loadBackupFileSourcesApi(): Promise<BackupFileSourcesApi> {
  backupFileSourcesApiPromise ??= import("./backup-file-sources-api").then((module) => module.createBackupFileSourcesApi());
  return backupFileSourcesApiPromise;
}

function loadRecoveryPointsApi(): Promise<RecoveryPointsApi> {
  recoveryPointsApiPromise ??= import("./recovery-points-api").then((module) =>
    module.createRecoveryPointsApi()
  );
  return recoveryPointsApiPromise;
}

function loadAuditApi(): Promise<AuditApi> {
  auditApiPromise ??= import("./audit-api").then((module) => module.createAuditApi());
  return auditApiPromise;
}

function loadCredentialAuditApi(): Promise<CredentialAuditApi> {
  credentialAuditApiPromise ??= import("./credential-audit-api").then((module) =>
    module.createCredentialAuditApi()
  );
  return credentialAuditApiPromise;
}

function loadSLOApi(): Promise<SLOApi> {
  sloApiPromise ??= import("./slo").then((module) => module.createSLOApi());
  return sloApiPromise;
}

const lazyAuditApi: AuditApi = {
  async getAuditLogs(...args) {
    return (await loadAuditApi()).getAuditLogs(...args);
  },
  async exportAuditLogsCSV(...args) {
    return (await loadAuditApi()).exportAuditLogsCSV(...args);
  },
};

const lazyCredentialAuditApi: CredentialAuditApi = {
  async getCredentialAuditEvents(...args) {
    return (await loadCredentialAuditApi()).getCredentialAuditEvents(...args);
  },
  async exportCredentialAuditEventsCSV(...args) {
    return (await loadCredentialAuditApi()).exportCredentialAuditEventsCSV(...args);
  },
};

const lazySLOApi: SLOApi = {
  async listSLOs(...args) {
    return (await loadSLOApi()).listSLOs(...args);
  },
  async createSLO(...args) {
    return (await loadSLOApi()).createSLO(...args);
  },
  async updateSLO(...args) {
    return (await loadSLOApi()).updateSLO(...args);
  },
  async deleteSLO(...args) {
    return (await loadSLOApi()).deleteSLO(...args);
  },
  async getSLOCompliance(...args) {
    return (await loadSLOApi()).getSLOCompliance(...args);
  },
  async getSLOSummary(...args) {
    return (await loadSLOApi()).getSLOSummary(...args);
  },
};

const lazyBackupAssetsApi: BackupAssetsApi = {
  async listBackupAssets(...args) {
    return (await loadBackupAssetsApi()).listBackupAssets(...args);
  },
  async listAssetVersions(...args) {
    return (await loadBackupAssetsApi()).listAssetVersions(...args);
  },
  async getBackupAsset(...args) {
    return (await loadBackupAssetsApi()).getBackupAsset(...args);
  },
  async diffRecoveryPoints(...args) {
    return (await loadBackupAssetsApi()).diffRecoveryPoints(...args);
  },
  async listComposedSources(...args) {
    return (await loadBackupAssetsApi()).listComposedSources(...args);
  },
};

const lazyBackupAssetSearchApi: BackupAssetSearchApi = {
  async search(...args) {
    return (await loadBackupAssetSearchApi()).search(...args);
  },
};

const lazyBackupAssetOverlaysApi: BackupAssetOverlaysApi = {
  async listSavedSearches(...args) {
    return (await loadBackupAssetOverlaysApi()).listSavedSearches(...args);
  },
  async createSavedSearch(...args) {
    return (await loadBackupAssetOverlaysApi()).createSavedSearch(...args);
  },
  async getSavedSearch(...args) {
    return (await loadBackupAssetOverlaysApi()).getSavedSearch(...args);
  },
  async updateSavedSearch(...args) {
    return (await loadBackupAssetOverlaysApi()).updateSavedSearch(...args);
  },
  async deleteSavedSearch(...args) {
    return (await loadBackupAssetOverlaysApi()).deleteSavedSearch(...args);
  },
  async listFavorites(...args) {
    return (await loadBackupAssetOverlaysApi()).listFavorites(...args);
  },
  async addFavorite(...args) {
    return (await loadBackupAssetOverlaysApi()).addFavorite(...args);
  },
  async removeFavorite(...args) {
    return (await loadBackupAssetOverlaysApi()).removeFavorite(...args);
  },
  async listTags(...args) {
    return (await loadBackupAssetOverlaysApi()).listTags(...args);
  },
  async createTag(...args) {
    return (await loadBackupAssetOverlaysApi()).createTag(...args);
  },
  async updateTag(...args) {
    return (await loadBackupAssetOverlaysApi()).updateTag(...args);
  },
  async deleteTag(...args) {
    return (await loadBackupAssetOverlaysApi()).deleteTag(...args);
  },
  async assignTag(...args) {
    return (await loadBackupAssetOverlaysApi()).assignTag(...args);
  },
  async unassignTag(...args) {
    return (await loadBackupAssetOverlaysApi()).unassignTag(...args);
  },
  async listRecent(...args) {
    return (await loadBackupAssetOverlaysApi()).listRecent(...args);
  },
  async clearRecent(...args) {
    return (await loadBackupAssetOverlaysApi()).clearRecent(...args);
  },
};

const lazyBackupContentApi: BackupContentApi = {
  async issueTicket(...args) {
    return (await loadBackupContentApi()).issueTicket(...args);
  },
};

const lazyBackupFileSourcesApi: BackupFileSourcesApi = {
  async resolveBackupFileSourceRecoveryPoint(...args) {
    return (await loadBackupFileSourcesApi()).resolveBackupFileSourceRecoveryPoint(...args);
  },
  async listBackupFileSourceNodes(...args) {
    return (await loadBackupFileSourcesApi()).listBackupFileSourceNodes(...args);
  },
  async listBackupFileSourceSets(...args) {
    return (await loadBackupFileSourcesApi()).listBackupFileSourceSets(...args);
  },
  async listBackupFileSourceVersions(...args) {
    return (await loadBackupFileSourcesApi()).listBackupFileSourceVersions(...args);
  },
  async compareBackupFileSourceVersions(...args) {
    return (await loadBackupFileSourcesApi()).compareBackupFileSourceVersions(...args);
  },
};

const lazyRecoveryPointsApi: RecoveryPointsApi = {
  async listRecoveryPoints(...args) {
    return (await loadRecoveryPointsApi()).listRecoveryPoints(...args);
  },
  async getRecoveryPoint(...args) {
    return (await loadRecoveryPointsApi()).getRecoveryPoint(...args);
  },
  async getRecoveryPointCatalogStatus(...args) {
    return (await loadRecoveryPointsApi()).getRecoveryPointCatalogStatus(...args);
  },
  async getRecoveryPointEvidence(...args) {
    return (await loadRecoveryPointsApi()).getRecoveryPointEvidence(...args);
  },
  async preparePreviewSource(...args) {
    return (await loadRecoveryPointsApi()).preparePreviewSource(...args);
  },
};

const lazyBackupRepositoriesApi: BackupRepositoriesApi = {
  async listBackupRepositories(...args) {
    return (await loadBackupRepositoriesApi()).listBackupRepositories(...args);
  },
  async getBackupRepository(...args) {
    return (await loadBackupRepositoriesApi()).getBackupRepository(...args);
  },
  async connectBackupRepository(...args) {
    return (await loadBackupRepositoriesApi()).connectBackupRepository(...args);
  },
  async reconcileBackupRepository(...args) {
    return (await loadBackupRepositoriesApi()).reconcileBackupRepository(...args);
  },
  async disconnectBackupRepository(...args) {
    return (await loadBackupRepositoriesApi()).disconnectBackupRepository(...args);
  },
  async scanBackupRepositoryImports(...args) {
    return (await loadBackupRepositoriesApi()).scanBackupRepositoryImports(...args);
  },
  async listBackupRepositoryImportCandidates(...args) {
    return (await loadBackupRepositoriesApi()).listBackupRepositoryImportCandidates(...args);
  },
  async reviewBackupRepositoryImportCandidate(...args) {
    return (await loadBackupRepositoriesApi()).reviewBackupRepositoryImportCandidate(...args);
  },
  async rebuildBackupRepositoryImports(...args) {
    return (await loadBackupRepositoriesApi()).rebuildBackupRepositoryImports(...args);
  },
};

const lazyBackupRetentionApi: BackupRetentionApi = {
  async listRetentionPolicies(...args) {
    return (await loadBackupRetentionApi()).listRetentionPolicies(...args);
  },
  async createRetentionPolicy(...args) {
    return (await loadBackupRetentionApi()).createRetentionPolicy(...args);
  },
  async updateRetentionPolicy(...args) {
    return (await loadBackupRetentionApi()).updateRetentionPolicy(...args);
  },
  async deleteRetentionPolicy(...args) {
    return (await loadBackupRetentionApi()).deleteRetentionPolicy(...args);
  },
  async previewRetentionPolicyImpact(...args) {
    return (await loadBackupRetentionApi()).previewRetentionPolicyImpact(...args);
  },
  async listRecoveryPointHolds(...args) {
    return (await loadBackupRetentionApi()).listRecoveryPointHolds(...args);
  },
  async createRecoveryPointHold(...args) {
    return (await loadBackupRetentionApi()).createRecoveryPointHold(...args);
  },
  async releaseRecoveryPointHold(...args) {
    return (await loadBackupRetentionApi()).releaseRecoveryPointHold(...args);
  },
  async previewRepositoryPurge(...args) {
    return (await loadBackupRetentionApi()).previewRepositoryPurge(...args);
  },
  async createRepositoryPurgePlan(...args) {
    return (await loadBackupRetentionApi()).createRepositoryPurgePlan(...args);
  },
  async executeRepositoryPurge(...args) {
    return (await loadBackupRetentionApi()).executeRepositoryPurge(...args);
  },
};

export const apiClient = {
  ...createAuthApi(),
  ...createNodesApi(),
  ...createOverviewApi(),
  ...createPoliciesApi(),
  ...createTasksApi(),
  ...lazyTaskRunsApi,
  ...lazyBatchApi,
  ...createSSHKeysApi(),
  ...createIntegrationsApi(),
  ...createAlertsApi(),
  ...lazyAuditApi,
  ...lazyCredentialAuditApi,
  ...lazyCredentialAccessGrantsApi,
  ...createUsersApi(),
  ...createTOTPApi(),
  ...lazyConfigApi,
  ...createSystemApi(),
  ...createDockerApi(),
  ...createStorageGuideApi(),
  ...lazySilencesApi,
  ...lazySLOApi,
  ...lazyAnomalyApi,
  ...createAlertDeliveriesApi(),
  ...createAppCredentialsApi(),
  ...lazyRecoveryPointsApi,
  ...lazyBackupAssetsApi,
  ...lazyBackupAssetSearchApi,
  ...lazyBackupAssetOverlaysApi,
  ...lazyBackupContentApi,
  ...lazyBackupFileSourcesApi,
  ...lazyBackupRepositoriesApi,
  ...lazyBackupRetentionApi,
};
