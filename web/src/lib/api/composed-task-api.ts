import type {
  BackupSourcesConfig,
  ComposeConfigStatus,
  ComposeDiscoverySummary,
  ComposeImageBytesScope,
  ComposeImageStatus,
  ComposeMissingItem,
  ComposePauseCandidate,
  ComposedPreflightCode,
  ComposedPreflightResult,
  ComposedPreflightSourceResult,
  TaskRecord,
} from "@/types/domain";
import { ApiError, request } from "./core";
import { MAX_PAUSE_TARGETS, PAUSE_TARGET_TOKEN_PATTERN, wireBackupSourcesConfig } from "./backup-sources";
import { mapTaskResponse, type TaskResponse } from "./tasks-api";

/** The preflight response did not match the closed contract; no source may be treated as ready. */
export class ComposedPreflightPayloadError extends Error {
  constructor() {
    super("invalid composed preflight response");
    this.name = "ComposedPreflightPayloadError";
  }
}

function isNonNegativeSafeInt(raw: unknown): raw is number {
  return typeof raw === "number" && Number.isSafeInteger(raw) && raw >= 0;
}

function mapImageBytesScope(raw: string): ComposeImageBytesScope {
  return raw === "project_images" ? "project_images" : "unknown";
}

function mapImageStatus(raw: string): ComposeImageStatus {
  switch (raw) {
    case "copy_planned":
    case "download_required":
    case "unknown":
      return raw;
    default:
      return "unknown";
  }
}

function mapConfigStatus(raw: string): ComposeConfigStatus {
  switch (raw) {
    case "seal_planned":
    case "unavailable":
    case "unknown":
      return raw;
    default:
      return "unknown";
  }
}

function mapMissingItem(raw: string): ComposeMissingItem {
  switch (raw) {
    case "config":
    case "secret":
    case "mount":
    case "image":
    case "architecture":
    case "dependency":
    case "encryption":
    case "project":
      return raw;
    default:
      return "unknown";
  }
}

function mapComposeDiscovery(raw: unknown): ComposeDiscoverySummary {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new ComposedPreflightPayloadError();
  }
  const record = raw as Record<string, unknown>;
  if (
    !isNonNegativeSafeInt(record.projects)
    || !isNonNegativeSafeInt(record.services)
    || !isNonNegativeSafeInt(record.named_volumes)
    || !isNonNegativeSafeInt(record.images)
    || typeof record.ready !== "boolean"
  ) {
    throw new ComposedPreflightPayloadError();
  }
  const summary: ComposeDiscoverySummary = {
    projects: record.projects,
    services: record.services,
    namedVolumes: record.named_volumes,
    images: record.images,
    ready: record.ready,
  };
  if (record.image_bytes !== undefined) {
    if (!isNonNegativeSafeInt(record.image_bytes)) throw new ComposedPreflightPayloadError();
    summary.imageBytes = record.image_bytes;
  }
  if (record.image_bytes_scope !== undefined) {
    if (typeof record.image_bytes_scope !== "string" || record.image_bytes_scope === "") {
      throw new ComposedPreflightPayloadError();
    }
    summary.imageBytesScope = mapImageBytesScope(record.image_bytes_scope);
  }
  if (record.image_status !== undefined) {
    if (typeof record.image_status !== "string" || record.image_status === "") {
      throw new ComposedPreflightPayloadError();
    }
    summary.imageStatus = mapImageStatus(record.image_status);
  }
  if (record.config_files !== undefined) {
    if (!isNonNegativeSafeInt(record.config_files)) throw new ComposedPreflightPayloadError();
    summary.configFiles = record.config_files;
  }
  if (record.secret_files !== undefined) {
    if (!isNonNegativeSafeInt(record.secret_files)) throw new ComposedPreflightPayloadError();
    summary.secretFiles = record.secret_files;
  }
  if (
    summary.configFiles !== undefined
    && summary.secretFiles !== undefined
    && summary.secretFiles > summary.configFiles
  ) {
    throw new ComposedPreflightPayloadError();
  }
  if (record.encryption_available !== undefined) {
    if (typeof record.encryption_available !== "boolean") throw new ComposedPreflightPayloadError();
    summary.encryptionAvailable = record.encryption_available;
  }
  if (record.config_status !== undefined) {
    if (typeof record.config_status !== "string" || record.config_status === "") {
      throw new ComposedPreflightPayloadError();
    }
    summary.configStatus = mapConfigStatus(record.config_status);
  }
  if (record.missing !== undefined) {
    if (!Array.isArray(record.missing) || !record.missing.every((item): item is string => typeof item === "string" && item !== "")) {
      throw new ComposedPreflightPayloadError();
    }
    const seen = new Set<ComposeMissingItem>();
    const missing: ComposeMissingItem[] = [];
    for (const item of record.missing) {
      const mapped = mapMissingItem(item);
      if (!seen.has(mapped)) {
        seen.add(mapped);
        missing.push(mapped);
      }
    }
    summary.missing = missing;
  }
  if (record.pause_candidates !== undefined) {
    if (!Array.isArray(record.pause_candidates) || record.pause_candidates.length > MAX_PAUSE_TARGETS) {
      throw new ComposedPreflightPayloadError();
    }
    const seenServices = new Set<string>();
    const seenTokens = new Set<string>();
    const candidates: ComposePauseCandidate[] = [];
    for (const entry of record.pause_candidates) {
      if (typeof entry !== "object" || entry === null || Array.isArray(entry)) {
        throw new ComposedPreflightPayloadError();
      }
      const keys = Object.keys(entry);
      if (keys.length !== 2 || !("service" in entry) || !("token" in entry)) {
        throw new ComposedPreflightPayloadError();
      }
      const { service, token } = entry as { service: unknown; token: unknown };
      if (
        typeof service !== "string"
        || service.trim() === ""
        || service !== service.trim()
        || typeof token !== "string"
        || !PAUSE_TARGET_TOKEN_PATTERN.test(token)
        || seenServices.has(service)
        || seenTokens.has(token)
      ) {
        throw new ComposedPreflightPayloadError();
      }
      seenServices.add(service);
      seenTokens.add(token);
      candidates.push({ service, token });
    }
    if (candidates.length > 0) {
      summary.pauseCandidates = candidates;
    }
  }
  return summary;
}

function mapPreflightCode(raw: unknown): ComposedPreflightCode {
  switch (raw) {
    case "invalid_config":
    case "source_unavailable":
    case "credential_unavailable":
    case "unsupported":
    case "tool_unavailable":
    case "application_incomplete":
      return raw;
    default:
      return "unknown";
  }
}

function mapPreflightSource(raw: unknown): ComposedPreflightSourceResult {
  if (typeof raw !== "object" || raw === null || !("id" in raw) || typeof raw.id !== "string" || raw.id === "") {
    throw new ComposedPreflightPayloadError();
  }
  const hasCompose = "compose" in raw && raw.compose !== undefined;
  const compose = hasCompose ? mapComposeDiscovery(raw.compose) : undefined;
  const status = "status" in raw ? raw.status : undefined;
  if (status === "ready") {
    if (compose && !compose.ready) {
      throw new ComposedPreflightPayloadError();
    }
    return compose ? { id: raw.id, status: "ready", compose } : { id: raw.id, status: "ready" };
  }
  if (status === "blocked") {
    const code = mapPreflightCode("code" in raw ? raw.code : undefined);
    return compose
      ? { id: raw.id, status: "blocked", code, compose }
      : { id: raw.id, status: "blocked", code };
  }
  throw new ComposedPreflightPayloadError();
}

/**
 * Validates the whole preflight answer against the submitted sources: every submitted ID
 * must appear once, and `ready` must agree with the per-source statuses.
 */
export function mapComposedPreflightResult(raw: unknown, submittedIds: readonly string[]): ComposedPreflightResult {
  if (typeof raw !== "object" || raw === null || !("ready" in raw) || typeof raw.ready !== "boolean"
    || !("sources" in raw) || !Array.isArray(raw.sources)) {
    throw new ComposedPreflightPayloadError();
  }
  const sources = raw.sources.map(mapPreflightSource);
  const returnedIds = sources.map((source) => source.id);
  if (
    returnedIds.length !== submittedIds.length
    || new Set(returnedIds).size !== returnedIds.length
    || !submittedIds.every((id) => returnedIds.includes(id))
  ) {
    throw new ComposedPreflightPayloadError();
  }
  const allReady = sources.every((source) => source.status === "ready");
  if (raw.ready !== allReady) {
    throw new ComposedPreflightPayloadError();
  }
  return { ready: raw.ready, sources };
}

/** HTTP answers that mean the setup service could not decide; the saved task is unaffected. */
export function isComposedServiceUnavailable(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  const status = error.httpStatus ?? error.status;
  return status === 501 || status === 502 || status === 503 || status === 504;
}

export function createComposedTaskApi() {
  return {
    async preflight(
      token: string,
      input: { nodeId: number; backupSources: BackupSourcesConfig },
      signal?: AbortSignal,
    ): Promise<ComposedPreflightResult> {
      const raw = await request<unknown>("/tasks/composed/preflight", {
        method: "POST",
        token,
        signal,
        body: {
          node_id: input.nodeId,
          backup_sources: wireBackupSourcesConfig(input.backupSources),
        },
      });
      return mapComposedPreflightResult(raw, input.backupSources.sources.map((source) => source.id));
    },

    async activate(token: string, taskId: number, input: { expectedRevision: string }): Promise<TaskRecord> {
      const row = await request<TaskResponse>(`/tasks/${taskId}/composed/activate`, {
        method: "POST",
        token,
        body: { expected_revision: input.expectedRevision },
      });
      return mapTaskResponse(row);
    },
  };
}
