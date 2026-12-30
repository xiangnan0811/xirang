import type { NewNodeInput, NodeConnectionTest, NodeDoctorCheckStatus, NodeDoctorResult, NodeHostKeyInfo, NodeHostKeyIssueCode, NodeRecord, NodeStatus } from "@/types/domain";
import { ApiError, parseNumericId, request, formatTime } from "./core";
import { finiteNumber } from "./number-utils";
import i18n from "@/i18n";

type NodeResponse = {
  id: number;
  name: string;
  host: string;
  port?: number;
  username?: string;
  auth_type?: "key" | "password";
  ssh_key_id?: number | null;
  tags?: string;
  status?: string;
  base_path?: string;
  last_seen_at?: string | null;
  last_backup_at?: string | null;
  connection_latency_ms?: number;
  maintenance_start?: string | null;
  maintenance_end?: string | null;
  expiry_date?: string | null;
  archived?: boolean;
  backup_dir?: string;
  use_sudo?: boolean;
  /** Opaque identity of the latest applied connection test; omitted unless it still matches the node's current identity. */
  probe_token?: string | null;
  /** Opaque revision of the persisted configuration; legacy servers omit it. */
  revision?: string | null;
  /** Latest completed connection test outcome and whether it still describes the current connection settings. */
  connection_test?: { status?: string; current?: boolean } | null;
};

type NodeBatchDeleteResponse = {
  deleted?: number;
  not_found_ids?: number[];
};

type TestNodeResponse = {
  ok: boolean;
  message: string;
  /** Present when the server no longer accepts this test as the node's latest; carries no health or host key. */
  stale?: boolean;
  latency_ms?: number;
  /** Immediate timestamp of this manual test. Not a periodic probe. */
  probe_at?: string;
  /** Opaque identity of this applied test. Legacy servers omit it. */
  probe_token?: string;
  error_code?: string;
  host_key?: {
    algorithm?: string;
    fingerprint_sha256?: string;
  };
};

type NodeDoctorCheckResponse = {
  check?: string;
  status?: string;
  evidence?: string;
  suggestion?: string;
};

type NodeDoctorResponse = {
  node_id?: number | string;
  node_name?: string;
  generated_at?: string;
  checks?: NodeDoctorCheckResponse[];
};

type NodeUpdateResponse = {
  node?: NodeResponse;
  warning?: string;
};

export type NodeUpdateResult = {
  node: NodeRecord;
  warning?: string;
};

export type NodeConnectionTestResult = {
  ok: boolean;
  message: string;
  /** The server superseded this test; no other field describes the node. */
  stale?: true;
  latencyMs?: number;
  /** Display time of this manual test, when the server returned one. */
  testedAt?: string;
  /** Opaque identity of this applied test, when the server returned one. */
  probeToken?: string;
  errorCode?: NodeHostKeyIssueCode;
  hostKey?: NodeHostKeyInfo;
};

export type EmergencyBackupResult = {
  triggered: number;
  taskIds: number[];
  errors: string[];
};

/** Business counts from GET /nodes/:id/summary. Not a resource-status snapshot. */
export type NodeSummary = {
  openAlerts: number;
  runningTasks: number;
};

type RawNodeSummary = {
  open_alerts?: unknown;
  running_tasks?: unknown;
};

export function mapNodeSummary(raw: RawNodeSummary | null | undefined): NodeSummary {
  return {
    openAlerts: finiteNumber(raw?.open_alerts),
    runningTasks: finiteNumber(raw?.running_tasks),
  };
}

function mapNodeStatus(raw?: string): NodeStatus {
  switch (raw) {
    case "online":
      return "online";
    case "warning":
      return "warning";
    default:
      return "offline";
  }
}

// Go RFC3339 with up to nanosecond precision and an explicit zone; zone-less local times are rejected.
const RFC3339_TIMESTAMP = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(?:Z|([+-])(\d{2}):(\d{2}))$/;

/**
 * Exact instant of a server timestamp: whole signed epoch seconds plus nanoseconds, so sub-millisecond
 * precision and the offset survive. Undefined when absent, zone-less or not a real calendar time.
 */
function parseBackupInstant(raw: string | null | undefined): NonNullable<NodeRecord["lastBackupInstant"]> | undefined {
  if (typeof raw !== "string") return undefined;
  const match = RFC3339_TIMESTAMP.exec(raw);
  if (!match) return undefined;
  const [year, month, day, hour, minute, second] = match.slice(1, 7).map(Number);
  if (hour > 23 || minute > 59 || second > 59) return undefined;
  // Read the wall clock as UTC; setUTCFullYear keeps years 0-99 literal. A rolled-over date means an impossible calendar day.
  const wallClock = new Date(Date.UTC(2000, 0, 1, hour, minute, second));
  wallClock.setUTCFullYear(year, month - 1, day);
  if (wallClock.getUTCFullYear() !== year || wallClock.getUTCMonth() !== month - 1 || wallClock.getUTCDate() !== day) {
    return undefined;
  }
  let offsetSeconds = 0;
  if (match[8]) {
    const offsetHours = Number(match[9]);
    const offsetMinutes = Number(match[10]);
    if (offsetHours > 23 || offsetMinutes > 59) return undefined;
    offsetSeconds = (match[8] === "-" ? -1 : 1) * (offsetHours * 3600 + offsetMinutes * 60);
  }
  return {
    epochSeconds: wallClock.getTime() / 1000 - offsetSeconds,
    nanoseconds: Number((match[7] ?? "").padEnd(9, "0")),
  };
}

function mapConnectionTest(raw: NodeResponse["connection_test"]): NodeConnectionTest | undefined {
  if (!raw || (raw.status !== "online" && raw.status !== "offline") || typeof raw.current !== "boolean") {
    return undefined;
  }
  return { status: raw.status, current: raw.current };
}

function mapNode(row: NodeResponse): NodeRecord {
  const probeToken = typeof row.probe_token === "string" && row.probe_token.length > 0 ? row.probe_token : undefined;
  const revision = typeof row.revision === "string" && row.revision.length > 0 ? row.revision : undefined;
  const connectionTest = mapConnectionTest(row.connection_test);
  const lastBackupInstant = parseBackupInstant(row.last_backup_at);
  return {
    id: row.id,
    name: row.name,
    host: row.host,
    address: row.host,
    ip: row.host,
    port: row.port ?? 22,
    username: row.username ?? "root",
    authType: row.auth_type ?? "key",
    keyId: row.ssh_key_id ? `key-${row.ssh_key_id}` : null,
    basePath: row.base_path ?? "/",
    status: mapNodeStatus(row.status),
    tags: row.tags ? row.tags.split(",").map((one) => one.trim()).filter(Boolean) : [],
    rawTags: row.tags ?? "",
    lastSeenAt: formatTime(row.last_seen_at),
    lastBackupAt: formatTime(row.last_backup_at),
    ...(lastBackupInstant ? { lastBackupInstant } : {}),
    connectionLatencyMs: row.connection_latency_ms,
    maintenanceStart: row.maintenance_start ?? undefined,
    maintenanceEnd: row.maintenance_end ?? undefined,
    expiryDate: row.expiry_date ?? undefined,
    archived: row.archived ?? false,
    backupDir: row.backup_dir || '',
    useSudo: row.use_sudo ?? false,
    ...(probeToken ? { probeToken } : {}),
    ...(revision ? { revision } : {}),
    ...(connectionTest ? { connectionTest } : {}),
  };
}

function mapDoctorStatus(raw?: string): NodeDoctorCheckStatus {
  switch (raw) {
    case "pass":
    case "warn":
    case "fail":
    case "skip":
      return raw;
    default:
      return "warn";
  }
}

function mapNodeDoctorResult(row: NodeDoctorResponse): NodeDoctorResult {
  return {
    nodeId: finiteNumber(row.node_id),
    nodeName: String(row.node_name ?? ""),
    generatedAt: String(row.generated_at ?? ""),
    checks: Array.isArray(row.checks)
      ? row.checks.map((check) => ({
        check: String(check.check ?? "unknown"),
        status: mapDoctorStatus(check.status),
        evidence: String(check.evidence ?? ""),
        suggestion: String(check.suggestion ?? ""),
      }))
      : [],
  };
}

export const __test__ = { mapNodeDoctorResult, mapNode };

function isNodeConflict(error: unknown, errorCode: string): boolean {
  if (!(error instanceof ApiError) || (error.status !== 409 && error.httpStatus !== 409)) {
    return false;
  }
  const detail = error.detail;
  if (!detail || typeof detail !== "object" || !("data" in detail)) {
    return false;
  }
  const data = detail.data;
  return Boolean(data && typeof data === "object" && "error_code" in data && data.error_code === errorCode);
}

/** Trust was refused because the node changed or a newer connection test applied after the reviewed one. */
export function isNodeProbeStaleError(error: unknown): boolean {
  return isNodeConflict(error, "node_probe_stale");
}

/** The update was refused before any change because the node was saved again after the editor opened it. */
export function isNodeRevisionConflictError(error: unknown): boolean {
  return isNodeConflict(error, "node_revision_conflict");
}

function isHostKeyIssueCode(value: unknown): value is NodeHostKeyIssueCode {
  return value === "ssh_host_key_unknown" || value === "ssh_host_key_mismatch";
}

function mapHostKeyIssue(row: TestNodeResponse | null | undefined): Pick<NodeConnectionTestResult, "errorCode" | "hostKey"> {
  const fingerprint = row?.host_key?.fingerprint_sha256;
  if (!isHostKeyIssueCode(row?.error_code) || typeof fingerprint !== "string" || fingerprint.length === 0) {
    return {};
  }
  const algorithm = row.host_key?.algorithm;
  return {
    errorCode: row.error_code,
    hostKey: {
      algorithm: typeof algorithm === "string" ? algorithm : "",
      fingerprintSha256: fingerprint,
    },
  };
}

export function createNodesApi() {
  return {
    async getNodes(token: string, options?: { signal?: AbortSignal }): Promise<NodeRecord[]> {
      const rows = (await request<NodeResponse[]>("/nodes", { token, signal: options?.signal })) ?? [];
      return rows.map((row) => mapNode(row));
    },

    async getNode(token: string, nodeId: number, options?: { signal?: AbortSignal }): Promise<NodeRecord> {
      const row = await request<NodeResponse>(`/nodes/${nodeId}`, { token, signal: options?.signal });
      if (!row || typeof row.id !== "number" || !row.name || !row.host) {
        throw new Error("invalid node response");
      }
      return mapNode(row);
    },

    async getNodeSummary(token: string, nodeId: number, options?: { signal?: AbortSignal }): Promise<NodeSummary> {
      const row = await request<RawNodeSummary>(`/nodes/${nodeId}/summary`, { token, signal: options?.signal });
      return mapNodeSummary(row);
    },

    async createNode(token: string, input: NewNodeInput): Promise<NodeRecord> {
      const row = await request<NodeResponse>("/nodes", {
        method: "POST",
        token,
        body: {
          name: input.name,
          host: input.host,
          port: input.port,
          username: input.username,
          auth_type: input.authType,
          password: input.password,
          ssh_key_id: input.keyId ? parseNumericId(input.keyId, "key") : null,
          private_key: input.inlinePrivateKey,
          key_type: input.inlineKeyType,
          tags: input.tags,
          base_path: input.basePath,
          backup_dir: input.backupDir,
          use_sudo: input.useSudo,
          maintenance_start: input.maintenanceStart ?? undefined,
          maintenance_end: input.maintenanceEnd ?? undefined,
          expiry_date: input.expiryDate ?? undefined,
        }
      });
      if (!row || typeof row !== "object" || !Number.isSafeInteger(row.id) || row.id <= 0) {
        throw new Error("invalid node create response");
      }
      return mapNode(row);
    },

    /** `expectedRevision` (the revision the editor opened) makes the server refuse the write if the node changed since. */
    async updateNode(token: string, nodeId: number, input: NewNodeInput): Promise<NodeUpdateResult> {
      const payload = await request<NodeUpdateResponse>(`/nodes/${nodeId}`, {
        method: "PUT",
        token,
        body: {
          name: input.name,
          host: input.host,
          port: input.port,
          username: input.username,
          auth_type: input.authType,
          password: input.password,
          ssh_key_id: input.keyId ? parseNumericId(input.keyId, "key") : null,
          private_key: input.inlinePrivateKey,
          key_type: input.inlineKeyType,
          tags: input.tags,
          base_path: input.basePath,
          backup_dir: input.backupDir,
          use_sudo: input.useSudo,
          maintenance_start: input.maintenanceStart ?? undefined,
          maintenance_end: input.maintenanceEnd ?? undefined,
          expiry_date: input.expiryDate ?? undefined,
          expected_revision: input.expectedRevision,
        }
      });
      if (!payload?.node || typeof payload.node.id !== "number" || !payload.node.name || !payload.node.host) {
        throw new Error("invalid node update response");
      }
      const warning = typeof payload.warning === "string" ? payload.warning.trim() : "";
      return {
        node: mapNode(payload.node),
        warning: warning || undefined,
      };
    },

    async deleteNode(token: string, nodeId: number): Promise<void> {
      await request(`/nodes/${nodeId}`, {
        method: "DELETE",
        token
      });
    },

    async deleteNodes(token: string, nodeIds: number[]): Promise<{ deleted: number; notFoundIds: number[] }> {
      const payload = await request<NodeBatchDeleteResponse>("/nodes/batch-delete", {
        method: "POST",
        token,
        body: {
          ids: nodeIds
        }
      });

      return {
        deleted: Number(payload.deleted ?? 0),
        notFoundIds: Array.isArray(payload.not_found_ids) ? payload.not_found_ids : []
      };
    },

    /**
     * `expectedRevision` admits the test only while the node still has that committed revision; otherwise the
     * server answers with a stale result before dialing. Only the automatic post-save test sends it.
     */
    async testNodeConnection(
      token: string,
      nodeId: number,
      options?: { expectedRevision?: string },
    ): Promise<NodeConnectionTestResult> {
      const query = options?.expectedRevision
        ? `?expected_revision=${encodeURIComponent(options.expectedRevision)}`
        : "";
      const row = await request<TestNodeResponse>(`/nodes/${nodeId}/test-connection${query}`, {
        method: "POST",
        token
      });
      if (row?.stale === true) {
        return { ok: false, stale: true, message: String(row.message ?? "") };
      }
      if (typeof row?.ok !== "boolean" || (row.stale != null && row.stale !== false)) {
        throw new Error(i18n.t("accessRecovery.unknownTest"));
      }
      const testedAt = typeof row?.probe_at === "string" ? formatTime(row.probe_at) : "";
      const probeToken = typeof row?.probe_token === "string" && row.probe_token.length > 0 ? row.probe_token : "";
      return {
        ok: row.ok,
        message: String(row?.message ?? ""),
        latencyMs: row?.latency_ms,
        ...(testedAt && testedAt !== "-" ? { testedAt } : {}),
        ...(probeToken ? { probeToken } : {}),
        ...mapHostKeyIssue(row),
      };
    },

    /**
     * `probeToken` binds the trust to the reviewed test result; the server refuses it with
     * `node_probe_stale` when that result no longer describes the node. Without it the
     * server only compares the fresh fingerprint (legacy contract).
     */
    async trustNodeHostKey(
      token: string,
      nodeId: number,
      fingerprintSha256: string,
      probeToken?: string,
    ): Promise<{ alreadyTrusted: boolean; algorithm: string; fingerprintSha256: string }> {
      const row = await request<{
        already_trusted?: boolean;
        algorithm?: string;
        fingerprint_sha256?: string;
      }>(`/nodes/${nodeId}/trust-host-key`, {
        method: "POST",
        token,
        body: probeToken
          ? { fingerprint_sha256: fingerprintSha256, probe_token: probeToken }
          : { fingerprint_sha256: fingerprintSha256 },
      });
      return {
        alreadyTrusted: Boolean(row?.already_trusted),
        algorithm: typeof row?.algorithm === "string" ? row.algorithm : "",
        fingerprintSha256: typeof row?.fingerprint_sha256 === "string" ? row.fingerprint_sha256 : "",
      };
    },

    async runNodeDoctor(token: string, nodeId: number, options?: { signal?: AbortSignal }): Promise<NodeDoctorResult> {
      const row = await request<NodeDoctorResponse>(`/nodes/${nodeId}/doctor`, {
        method: "POST",
        token,
        signal: options?.signal,
      });
      return mapNodeDoctorResult(row);
    },

    async emergencyBackup(token: string, nodeId: number, stepUpProof?: string): Promise<EmergencyBackupResult> {
      const row = await request<{ triggered?: unknown; task_ids?: unknown; errors?: unknown }>(
        `/nodes/${nodeId}/emergency-backup`,
        { token, method: "POST", stepUpProof }
      );
      return {
        triggered: finiteNumber(row?.triggered),
        taskIds: Array.isArray(row?.task_ids)
          ? row.task_ids.map((id) => finiteNumber(id)).filter((id) => id > 0)
          : [],
        errors: Array.isArray(row?.errors) ? row.errors.map((item) => String(item)) : [],
      };
    },

    async migrateNode(
      token: string,
      sourceNodeId: number,
      targetNodeId: number,
      options?: { archiveSource?: boolean; pausePolicies?: boolean; migrateData?: boolean },
    ): Promise<MigrateNodeResult> {
      return request<MigrateNodeResult>(
        `/nodes/${sourceNodeId}/migrate`,
        {
          token, method: "POST",
          body: {
            targetNodeId,
            archiveSource: options?.archiveSource ?? false,
            pausePolicies: options?.pausePolicies ?? false,
            migrateData: options?.migrateData ?? false,
          },
        }
      );
    },

    async migrateNodePreflight(
      token: string,
      sourceNodeId: number,
      targetNodeId: number,
    ): Promise<MigratePreflightResult> {
      return request<MigratePreflightResult>(
        `/nodes/${sourceNodeId}/migrate/preflight`,
        { token, method: "POST", body: { targetNodeId } }
      );
    },
  };
}

// --- 迁移预检类型 ---

export type PreflightCheckStatus = "pass" | "fail" | "warn" | "skip";

export interface PreflightCheckItem {
  name: string;
  status: PreflightCheckStatus;
  message: string;
}

export interface PreflightNodeInfo {
  id: number;
  name: string;
  host: string;
  status: string;
  diskUsedGb: number;
  diskTotalGb: number;
}

export interface PreflightPolicy {
  id: number;
  name: string;
  sourcePath: string;
  executorType: string;
}

export interface MigratePreflightResult {
  sourceNode: PreflightNodeInfo;
  targetNode: PreflightNodeInfo;
  policies: PreflightPolicy[];
  taskCount: number;
  checks: PreflightCheckItem[];
  canProceed: boolean;
  dataMigratable: boolean;
  dataSizeMb: number;
}

export interface DataMigrateItem {
  policyId: number;
  policyName: string;
  status: "copied" | "skipped" | "error";
  message: string;
}

export interface MigrateNodeResult {
  migratedPolicies: number;
  migratedTasks: number;
  archivedSource: boolean;
  dataMigration: DataMigrateItem[] | null;
}
