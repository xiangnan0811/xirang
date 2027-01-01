import { ApiError } from "@/lib/api/core";
import { BACKUP_SOURCE_ID_PATTERN, MAX_PAUSE_TARGETS, PAUSE_TARGET_TOKEN_PATTERN } from "@/lib/api/backup-sources";
import { ComposedPreflightPayloadError, isComposedServiceUnavailable } from "@/lib/api/composed-task-api";
import type {
  AppCredential,
  BackupSource,
  BackupSourceKind,
  BackupSourceV1,
  BackupSourceV2,
  BackupSourcesConfig,
  ComposedPreflightResult,
  TaskRecord,
} from "@/types/domain";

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
  /** Used in v2 multi-node configs; empty string in v1 (inherits the task's node). */
  nodeId: string;
  path: string;
  output: string;
  excludes: string;
  credentialId: string;
  database: string;
  /** v2 files-only opt-in to pause selected exclusive Compose app services; defaults to false. */
  pauseWriters: boolean;
  /** Opaque 64-lower-hex service identity tokens confirmed via preflight; never shown in UI. */
  pauseTargets: string[];
};

export type ComposedSourceField = "nodeId" | "path" | "output" | "excludes" | "credentialId" | "database" | "pauseTargets";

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
    nodeId: config.version === 2 && "nodeId" in source ? String(source.nodeId) : "",
    path: source.kind === "postgres" ? "" : source.path,
    output: source.output,
    excludes: source.kind === "files" ? source.excludes.join("\n") : "",
    credentialId: source.kind === "postgres" ? String(source.credentialId) : "",
    database: source.kind === "postgres" ? source.database : "",
    pauseWriters: config.version === 2 && source.kind === "files" && "pauseWriters" in source
      ? source.pauseWriters === true
      : false,
    pauseTargets: config.version === 2 && source.kind === "files" && "pauseTargets" in source && source.pauseTargets
      ? [...source.pauseTargets].sort()
      : [],
  }));
}

const DEFAULT_OUTPUT_BY_KIND: Record<BackupSourceKind, string> = {
  files: "files",
  sqlite: "sqlite",
  postgres: "postgres",
};

export function newSourceDraft(
  kind: BackupSourceKind,
  existing: readonly ComposedSourceDraft[],
  defaultNodeId = "",
): ComposedSourceDraft {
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
    nodeId: defaultNodeId,
    path: "",
    output: `${base}/${kind}-${outputIndex}`,
    excludes: "",
    credentialId: "",
    database: "",
    pauseWriters: false,
    pauseTargets: [],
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

function nodeIdOf(source: BackupSource): number {
  return "nodeId" in source ? source.nodeId : 0;
}

/** Whether a SQLite copy matches a live file inside a files tree, ignoring which node owns each source. */
function isSqliteReplacementPath(files: BackupSource, sqlite: BackupSource): boolean {
  if (files.kind !== "files" || sqlite.kind !== "sqlite") return false;
  const relative = relativeBelow(files.path, sqlite.path);
  return relative !== null && sqlite.output === `${files.output}/${relative}`;
}

/** A SQLite copy may replace its live file inside a files tree only on the same node at its relative location. */
function isSqliteReplacement(files: BackupSource, sqlite: BackupSource): boolean {
  return nodeIdOf(files) === nodeIdOf(sqlite) && isSqliteReplacementPath(files, sqlite);
}

function toBaseSource(draft: ComposedSourceDraft): BackupSourceV1 {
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

function toV2Source(draft: ComposedSourceDraft): BackupSourceV2 {
  const base = toBaseSource(draft);
  const nodeId = Number(draft.nodeId);
  if (base.kind === "files") {
    const hasTargets = draft.pauseWriters && draft.pauseTargets.length > 0;
    return {
      ...base,
      nodeId,
      ...(hasTargets ? { pauseWriters: true, pauseTargets: [...draft.pauseTargets].sort() } : {}),
    };
  }
  return { ...base, nodeId };
}

/** Converts rows to the closed config; call only after `validateComposedSources` reported no errors. */
export function draftsToConfig(drafts: readonly ComposedSourceDraft[], version: 1 | 2 = 1): BackupSourcesConfig {
  if (version === 2) {
    return { version: 2, sources: drafts.map(toV2Source) };
  }
  return { version: 1, sources: drafts.map(toBaseSource) };
}

export function validateComposedSources(
  drafts: readonly ComposedSourceDraft[],
  credentials: readonly AppCredential[] | null,
  version: 1 | 2 = 1,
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
    if (version === 2) {
      const nodeId = Number(draft.nodeId);
      if (draft.nodeId === "" || !Number.isSafeInteger(nodeId) || nodeId <= 0) {
        setError(draft.id, "nodeId", "composedSources.errors.nodeRequired");
      }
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
      if (version === 2 && draft.pauseWriters && !hasValidPauseTargets(draft)) {
        setError(draft.id, "pauseTargets", "composedSources.errors.pauseWritersNeedsTarget");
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
    const sources: BackupSource[] = version === 2 ? drafts.map(toV2Source) : drafts.map(toBaseSource);
    for (let later = 1; later < sources.length; later += 1) {
      for (let earlier = 0; earlier < later; earlier += 1) {
        const left = sources[earlier];
        const right = sources[later];
        if (!outputsOverlap(left.output, right.output)) continue;
        if (isSqliteReplacement(left, right) || isSqliteReplacement(right, left)) continue;
        const crossNodeReplacement = version === 2
          && nodeIdOf(left) !== nodeIdOf(right)
          && (isSqliteReplacementPath(left, right) || isSqliteReplacementPath(right, left));
        setError(
          right.id,
          "output",
          crossNodeReplacement
            ? "composedSources.errors.outputOverlapCrossNode"
            : "composedSources.errors.outputOverlap",
        );
      }
    }
  }

  return { listError, sourceErrors };
}

export function hasComposedErrors(validation: ComposedValidation): boolean {
  return validation.listError !== null || Object.keys(validation.sourceErrors).length > 0;
}

export function sameComposedDrafts(
  left: readonly ComposedSourceDraft[],
  right: readonly ComposedSourceDraft[],
  version: 1 | 2 = 1,
): boolean {
  return left.length === right.length && left.every((source, index) => {
    const other = right[index];
    const baseSame = source.id === other.id
      && source.kind === other.kind
      && source.path === other.path
      && source.output === other.output
      && source.excludes === other.excludes
      && source.credentialId === other.credentialId
      && source.database === other.database;
    if (!baseSame) return false;
    if (version === 2) {
      if (source.nodeId !== other.nodeId || source.pauseWriters !== other.pauseWriters) {
        return false;
      }
      const leftTargets = [...source.pauseTargets].sort();
      const rightTargets = [...other.pauseTargets].sort();
      return leftTargets.length === rightTargets.length
        && leftTargets.every((token, tokenIndex) => token === rightTargets[tokenIndex]);
    }
    return true;
  });
}

/**
 * Identity of the structural source inputs a preflight candidate list belongs to.
 * Excludes pause selection so checking one service candidate does not hide the remaining candidates.
 */
export function composedProbeFingerprint(
  nodeId: number,
  drafts: readonly ComposedSourceDraft[],
  version: 1 | 2 = 1,
): string {
  return JSON.stringify([
    nodeId,
    version,
    drafts.map((source) => [
      source.id,
      source.kind,
      source.nodeId,
      source.path,
      source.output,
      source.excludes,
      source.credentialId,
      source.database,
    ]),
  ]);
}

/** Whether a v2 files source has a syntactically valid, non-empty, duplicate-free pause target list. */
export function hasValidPauseTargets(source: Pick<ComposedSourceDraft, "pauseTargets">): boolean {
  return source.pauseTargets.length > 0
    && source.pauseTargets.length <= MAX_PAUSE_TARGETS
    && source.pauseTargets.every((token) => PAUSE_TARGET_TOKEN_PATTERN.test(token))
    && new Set(source.pauseTargets).size === source.pauseTargets.length;
}

export type ComposedPauseCheckStatus =
  | { kind: "all_ready" }
  | { kind: "pause_disabled_ready" }
  | { kind: "pause_selection_updated"; count: number }
  | { kind: "pause_reconfirm_required"; count: number }
  | { kind: "pause_no_candidates"; count: number }
  | { kind: "some_blocked"; blockedCount: number; unresolvedPauseCount: number; pauseDisabled: boolean };

/**
 * Summarizes the overall preflight check banner without ever reporting overall pass
 * while a v2 files source still has unconfirmed, missing, or drifted pause targets.
 */
export function classifyComposedCheckStatus(params: {
  result: ComposedPreflightResult;
  sources: readonly ComposedSourceDraft[];
  version: 1 | 2;
  clearedPauseSourceIds: readonly string[];
  pauseSelectionChanged: boolean;
}): ComposedPauseCheckStatus {
  const { result, sources, version, clearedPauseSourceIds, pauseSelectionChanged } = params;
  const blockedCount = result.sources.filter((item) => item.status === "blocked").length;

  if (version !== 2) {
    return result.ready
      ? { kind: "all_ready" }
      : { kind: "some_blocked", blockedCount, unresolvedPauseCount: 0, pauseDisabled: false };
  }

  const resultById = new Map(result.sources.map((item) => [item.id, item]));
  const clearedSet = new Set(clearedPauseSourceIds);
  let unresolvedWithCandidates = 0;
  let unresolvedWithoutCandidates = 0;
  let selectedPauseCount = 0;
  let pauseDisabled = false;

  for (const source of sources) {
    if (source.kind !== "files") continue;
    const sourceResult = resultById.get(source.id);
    const candidates = sourceResult?.status === "ready" ? sourceResult.compose?.pauseCandidates ?? [] : [];
    const candidateTokens = new Set(candidates.map((item) => item.token));
    const validTargets = hasValidPauseTargets(source);
    const hasDrifted = validTargets
      && candidates.length > 0
      && source.pauseTargets.some((token) => !candidateTokens.has(token));

    if ((source.pauseWriters && !validTargets) || hasDrifted) {
      if (candidates.length > 0) {
        unresolvedWithCandidates += 1;
      } else {
        unresolvedWithoutCandidates += 1;
      }
    } else if (source.pauseWriters && validTargets) {
      selectedPauseCount += source.pauseTargets.length;
    } else if (!source.pauseWriters && source.pauseTargets.length === 0 && clearedSet.has(source.id)) {
      pauseDisabled = true;
    }
  }

  const unresolvedPauseCount = unresolvedWithCandidates + unresolvedWithoutCandidates;

  if (!result.ready) {
    return { kind: "some_blocked", blockedCount, unresolvedPauseCount, pauseDisabled };
  }
  if (unresolvedWithCandidates > 0) {
    return { kind: "pause_reconfirm_required", count: unresolvedPauseCount };
  }
  if (unresolvedWithoutCandidates > 0) {
    return { kind: "pause_no_candidates", count: unresolvedWithoutCandidates };
  }
  if (pauseSelectionChanged && selectedPauseCount > 0) {
    return { kind: "pause_selection_updated", count: selectedPauseCount };
  }
  if (pauseDisabled) {
    return { kind: "pause_disabled_ready" };
  }
  return { kind: "all_ready" };
}

/** Identity of the task node, schema version, and full rows (including canonical pause selection). */
export function composedDraftFingerprint(
  nodeId: number,
  drafts: readonly ComposedSourceDraft[],
  version: 1 | 2 = 1,
): string {
  return JSON.stringify([
    nodeId,
    version,
    drafts.map((source) => ({
      ...source,
      pauseTargets: [...source.pauseTargets].sort(),
    })),
  ]);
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
