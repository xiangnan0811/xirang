import { ApiError } from "@/lib/api/core";
import { BACKUP_SOURCE_ID_PATTERN } from "@/lib/api/backup-sources";
import { ComposedPreflightPayloadError, isComposedServiceUnavailable } from "@/lib/api/composed-task-api";
import type { AppCredential, BackupSource, BackupSourceKind, BackupSourcesConfig, TaskRecord } from "@/types/domain";

export const MAX_COMPOSED_SOURCES = 128;
export const MAX_FILES_EXCLUDES = 256;
export const MAX_EXCLUDE_BYTES = 4096;
export const RESERVED_SOURCE_INVENTORY = ".xirang-sources.json";

/**
 * Setup phase of a composed task from its managed publication summary. An
 * unbound task has no repository link, so the backend projects the legacy
 * default (mode `legacy_mutable`, state `legacy`); a missing summary or
 * `preflight_required` is treated the same way. Any other summary means the
 * task is bound to its managed repository, whose node coordinates are fixed.
 */
export function composedSetupPhase(task: Pick<TaskRecord, "executorType" | "rsyncPublication">): "pending" | "activated" | null {
  if (task.executorType !== "composed") return null;
  const summary = task.rsyncPublication;
  if (!summary || summary.state === "legacy" || summary.state === "preflight_required") return "pending";
  return "activated";
}

export const POSTGRES_CREDENTIAL_TYPES: readonly string[] = ["postgres", "docker-postgres"];

/** Editable row; `kind` is fixed for the row's lifetime, so kind-specific fields never leak across kinds. */
export type ComposedSourceDraft = {
  id: string;
  kind: BackupSourceKind;
  path: string;
  output: string;
  excludes: string;
  credentialId: string;
  database: string;
};

export type ComposedSourceField = "path" | "output" | "excludes" | "credentialId" | "database";

/** DOM ID of a row's field, shared with the editor that moves focus there. */
export function composedFieldId(sourceId: string, field: ComposedSourceField): string {
  return `task-composed-${sourceId}-${field}`;
}

export function composedCreateCredentialId(sourceId: string): string {
  return `task-composed-${sourceId}-create-credential`;
}

/** i18n keys under `composedSources.errors`, keyed by row ID and field. */
export type ComposedSourceErrors = Record<string, Partial<Record<ComposedSourceField, string>>>;

export type ComposedValidation = {
  listError: string | null;
  sourceErrors: ComposedSourceErrors;
};

export function isPostgresCredential(credential: Pick<AppCredential, "type">): boolean {
  return POSTGRES_CREDENTIAL_TYPES.includes(credential.type);
}

export function sourcesToDrafts(config: BackupSourcesConfig | null | undefined): ComposedSourceDraft[] {
  if (!config) return [];
  return config.sources.map((source) => ({
    id: source.id,
    kind: source.kind,
    path: source.kind === "postgres" ? "" : source.path,
    output: source.output,
    excludes: source.kind === "files" ? source.excludes.join("\n") : "",
    credentialId: source.kind === "postgres" ? String(source.credentialId) : "",
    database: source.kind === "postgres" ? source.database : "",
  }));
}

const DEFAULT_OUTPUT_BY_KIND: Record<BackupSourceKind, string> = {
  files: "files",
  sqlite: "sqlite",
  postgres: "postgres",
};

export function newSourceDraft(kind: BackupSourceKind, existing: readonly ComposedSourceDraft[]): ComposedSourceDraft {
  const usedIds = new Set(existing.map((source) => source.id));
  const usedOutputs = new Set(existing.map((source) => source.output.trim()));
  let index = 1;
  while (usedIds.has(`${kind}-${index}`)) index += 1;
  const base = DEFAULT_OUTPUT_BY_KIND[kind];
  let outputIndex = index;
  while (usedOutputs.has(`${base}/${kind}-${outputIndex}`)) outputIndex += 1;
  return {
    id: `${kind}-${index}`,
    kind,
    path: "",
    output: `${base}/${kind}-${outputIndex}`,
    excludes: "",
    credentialId: "",
    database: "",
  };
}

export function parseExcludeLines(raw: string): string[] {
  return raw.split("\n").map((line) => line.replace(/\r$/, "")).filter((line) => line.trim() !== "");
}

function isCanonicalAbsolutePath(path: string): boolean {
  if (!path.startsWith("/") || path.includes("\0")) return false;
  if (path === "/") return true;
  if (path.endsWith("/")) return false;
  return path.slice(1).split("/").every((segment) => segment !== "" && segment !== "." && segment !== "..");
}

function isNormalizedRelativePath(path: string): boolean {
  if (path === "" || path.startsWith("/") || path.endsWith("/") || path.includes("\0")) return false;
  return path.split("/").every((segment) => segment !== "" && segment !== "." && segment !== "..");
}

function outputsOverlap(left: string, right: string): boolean {
  return left === right || left.startsWith(`${right}/`) || right.startsWith(`${left}/`);
}

/** Relative path of `child` under `root`, or null when `child` is not strictly below `root`. */
function relativeBelow(root: string, child: string): string | null {
  if (root === "/") return child === "/" ? null : child.slice(1);
  return child.startsWith(`${root}/`) ? child.slice(root.length + 1) : null;
}

/** A SQLite copy may replace its live file inside a files tree only at that file's own relative location. */
function isSqliteReplacement(files: BackupSource, sqlite: BackupSource): boolean {
  if (files.kind !== "files" || sqlite.kind !== "sqlite") return false;
  const relative = relativeBelow(files.path, sqlite.path);
  return relative !== null && sqlite.output === `${files.output}/${relative}`;
}

function toSource(draft: ComposedSourceDraft): BackupSource {
  const output = draft.output.trim();
  switch (draft.kind) {
    case "files":
      return { id: draft.id, kind: "files", path: draft.path.trim(), output, excludes: parseExcludeLines(draft.excludes) };
    case "sqlite":
      return { id: draft.id, kind: "sqlite", path: draft.path.trim(), output };
    case "postgres":
      return {
        id: draft.id,
        kind: "postgres",
        credentialId: Number(draft.credentialId),
        database: draft.database.trim(),
        output,
      };
  }
}

/** Converts rows to the closed config; call only after `validateComposedSources` reported no errors. */
export function draftsToConfig(drafts: readonly ComposedSourceDraft[]): BackupSourcesConfig {
  return { version: 1, sources: drafts.map(toSource) };
}

export function validateComposedSources(
  drafts: readonly ComposedSourceDraft[],
  credentials: readonly AppCredential[] | null,
): ComposedValidation {
  const sourceErrors: ComposedSourceErrors = {};
  const setError = (id: string, field: ComposedSourceField, key: string) => {
    sourceErrors[id] = { ...sourceErrors[id], [field]: sourceErrors[id]?.[field] ?? key };
  };

  let listError: string | null = null;
  if (drafts.length === 0) listError = "composedSources.errors.sourcesRequired";
  if (drafts.length > MAX_COMPOSED_SOURCES) listError = "composedSources.errors.tooManySources";

  const encoder = new TextEncoder();
  for (const draft of drafts) {
    if (!BACKUP_SOURCE_ID_PATTERN.test(draft.id)) {
      listError = "composedSources.errors.invalidSourceId";
    }
    const output = draft.output.trim();
    if (output === "") {
      setError(draft.id, "output", "composedSources.errors.outputRequired");
    } else if (!isNormalizedRelativePath(output)) {
      setError(draft.id, "output", "composedSources.errors.outputInvalid");
    } else if (output.split("/")[0] === RESERVED_SOURCE_INVENTORY) {
      setError(draft.id, "output", "composedSources.errors.outputReserved");
    }

    if (draft.kind === "files" || draft.kind === "sqlite") {
      const path = draft.path.trim();
      if (path === "") {
        setError(draft.id, "path", "composedSources.errors.pathRequired");
      } else if (!isCanonicalAbsolutePath(path)) {
        setError(draft.id, "path", "composedSources.errors.pathInvalid");
      } else if (draft.kind === "sqlite" && path === "/") {
        setError(draft.id, "path", "composedSources.errors.sqlitePathRoot");
      }
    }

    if (draft.kind === "files") {
      const excludes = parseExcludeLines(draft.excludes);
      if (excludes.length > MAX_FILES_EXCLUDES) {
        setError(draft.id, "excludes", "composedSources.errors.tooManyExcludes");
      } else if (excludes.some((pattern) => encoder.encode(pattern).length > MAX_EXCLUDE_BYTES)) {
        setError(draft.id, "excludes", "composedSources.errors.excludeTooLong");
      }
    }

    if (draft.kind === "postgres") {
      const credentialId = Number(draft.credentialId);
      if (draft.credentialId === "" || !Number.isSafeInteger(credentialId) || credentialId <= 0) {
        setError(draft.id, "credentialId", "composedSources.errors.credentialRequired");
      } else if (credentials && !credentials.some((item) => item.id === credentialId && isPostgresCredential(item))) {
        setError(draft.id, "credentialId", "composedSources.errors.credentialUnsupported");
      }
      if (draft.database.trim() === "") {
        setError(draft.id, "database", "composedSources.errors.databaseRequired");
      }
    }
  }

  if (Object.keys(sourceErrors).length === 0 && listError === null) {
    const sources = drafts.map(toSource);
    for (let later = 1; later < sources.length; later += 1) {
      for (let earlier = 0; earlier < later; earlier += 1) {
        const left = sources[earlier];
        const right = sources[later];
        if (!outputsOverlap(left.output, right.output)) continue;
        if (isSqliteReplacement(left, right) || isSqliteReplacement(right, left)) continue;
        setError(right.id, "output", "composedSources.errors.outputOverlap");
      }
    }
  }

  return { listError, sourceErrors };
}

export function hasComposedErrors(validation: ComposedValidation): boolean {
  return validation.listError !== null || Object.keys(validation.sourceErrors).length > 0;
}

export function sameComposedDrafts(left: readonly ComposedSourceDraft[], right: readonly ComposedSourceDraft[]): boolean {
  return left.length === right.length && left.every((source, index) => {
    const other = right[index];
    return source.id === other.id
      && source.kind === other.kind
      && source.path === other.path
      && source.output === other.output
      && source.excludes === other.excludes
      && source.credentialId === other.credentialId
      && source.database === other.database;
  });
}

/** Identity of the node and rows a preflight answer describes; any later edit makes it stale. */
export function composedDraftFingerprint(nodeId: number, drafts: readonly ComposedSourceDraft[]): string {
  return JSON.stringify([nodeId, drafts]);
}

/** Request-level preflight/activation failure, separate from per-source blocked results. */
export type ComposedRequestFailure =
  | { kind: "unavailable" }
  | { kind: "rejected"; message: string }
  | { kind: "conflict" }
  | { kind: "invalid_response" }
  | { kind: "failed"; message: string };

export function classifyComposedRequestError(error: unknown, fallbackMessage: string): ComposedRequestFailure {
  if (error instanceof ComposedPreflightPayloadError) return { kind: "invalid_response" };
  if (isComposedServiceUnavailable(error)) return { kind: "unavailable" };
  if (error instanceof ApiError) {
    const status = error.httpStatus ?? error.status;
    if (status === 409) return { kind: "conflict" };
    if (status === 400 || status === 422) return { kind: "rejected", message: error.message || fallbackMessage };
    return { kind: "failed", message: error.message || fallbackMessage };
  }
  return { kind: "failed", message: error instanceof Error && error.message ? error.message : fallbackMessage };
}
