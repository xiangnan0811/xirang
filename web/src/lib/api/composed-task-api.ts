import type {
  BackupSourcesConfig,
  ComposedPreflightCode,
  ComposedPreflightResult,
  ComposedPreflightSourceResult,
  TaskRecord,
} from "@/types/domain";
import { ApiError, request } from "./core";
import { wireBackupSourcesConfig } from "./backup-sources";
import { mapTaskResponse, type TaskResponse } from "./tasks-api";

/** The preflight response did not match the closed contract; no source may be treated as ready. */
export class ComposedPreflightPayloadError extends Error {
  constructor() {
    super("invalid composed preflight response");
    this.name = "ComposedPreflightPayloadError";
  }
}

function mapPreflightCode(raw: unknown): ComposedPreflightCode {
  switch (raw) {
    case "invalid_config":
    case "source_unavailable":
    case "credential_unavailable":
    case "unsupported":
    case "tool_unavailable":
      return raw;
    default:
      return "unknown";
  }
}

function mapPreflightSource(raw: unknown): ComposedPreflightSourceResult {
  if (typeof raw !== "object" || raw === null || !("id" in raw) || typeof raw.id !== "string" || raw.id === "") {
    throw new ComposedPreflightPayloadError();
  }
  const status = "status" in raw ? raw.status : undefined;
  if (status === "ready") {
    return { id: raw.id, status: "ready" };
  }
  if (status === "blocked") {
    return { id: raw.id, status: "blocked", code: mapPreflightCode("code" in raw ? raw.code : undefined) };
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
