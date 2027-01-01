import type {
  AssetRef,
  BackupAsset,
  BackupAssetDirectoryContext,
  BackupAssetPage,
  BackupAssetVersion,
  BackupAssetVersionPage,
  CatalogEntryType,
  CatalogFingerprintStrength,
  CatalogProjection,
  ComposedRecoveryPointSource,
  ComposedRecoveryPointSources,
  RecoveryPointDiff,
  RecoveryPointDiffChangedField,
  RecoveryPointDiffContentEquality,
  RecoveryPointDiffItem,
  RecoveryPointDiffKind,
  RecoveryPointDiffProviderStatus,
  RecoveryPointDiffSide,
} from "@/types/domain";
import { request } from "./core";
import {
  blockedBackupAssetProjection,
  isRawBackupAssetObject,
  mapAssetRef,
  mapBackupAssetEntryId,
  mapOpaqueBackupAssetId,
  mapUTCInstant,
} from "./backup-assets-boundary";
import { BACKUP_SOURCE_ID_PATTERN } from "./backup-sources";
import {
  mapCatalogCapabilityReason,
  normalizeNullableCatalogTime,
} from "./recovery-points-api";
import { finiteInteger } from "./lifecycle-integers";

export type BackupAssetSort = "name_asc" | "name_desc" | "size_desc" | "modified_desc";
export type RecoveryPointDiffSort = "path_asc";

export interface ListBackupAssetsOptions {
  parent?: AssetRef;
  limit?: number;
  cursor?: string;
  sort?: BackupAssetSort;
  /** Fails with 409 unless it is still the point's active Catalog generation. */
  catalogGenerationId?: string;
  /** Lists only this regular file directly under `parent`; requires a generation and no cursor. */
  onlyEntryId?: string;
  signal?: AbortSignal;
}

export const MAX_COMPOSED_RECOVERY_POINT_SOURCES = 128;
const COMPOSED_SOURCES_KEYS = ["schema_version", "recovery_point_id", "catalog_generation_id", "sources"];
const COMPOSED_SOURCE_KEYS = [
  "id", "kind", "output", "captured_at", "verified", "output_ref", "output_type", "parent_ref",
];
const COMPOSED_SOURCE_OPTIONAL_KEYS = ["started_at"];
const UTC_RFC3339_PATTERN = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(?:Z|\+00:00|-00:00)$/;

function isNotAfterUTC(earlier: string, later: string): boolean {
  const earlierMs = Date.parse(earlier);
  const laterMs = Date.parse(later);
  if (!Number.isFinite(earlierMs) || !Number.isFinite(laterMs)) return false;
  if (earlierMs !== laterMs) return earlierMs < laterMs;
  const earlierFrac = (UTC_RFC3339_PATTERN.exec(earlier)?.[2] ?? "").padEnd(9, "0").slice(0, 9);
  const laterFrac = (UTC_RFC3339_PATTERN.exec(later)?.[2] ?? "").padEnd(9, "0").slice(0, 9);
  return earlierFrac <= laterFrac;
}

function hasClosedKeysWithOptional(
  value: Record<string, unknown>,
  required: readonly string[],
  optional: readonly string[],
): boolean {
  const allowed = new Set([...required, ...optional]);
  return required.every((key) => hasOwn(value, key))
    && Object.keys(value).every((key) => allowed.has(key));
}
const ASSET_REF_KEYS = ["recovery_point_id", "entry_id"];
const COMPOSED_INVENTORY_PATH = ".xirang-sources.json";

export interface RecoveryPointDiffInput {
  baseRecoveryPointId: string;
  compareRecoveryPointId: string;
  baseParent?: AssetRef;
  compareParent?: AssetRef;
  sort?: RecoveryPointDiffSort;
  limit?: number;
  cursor?: string;
}

function blocked<T>(): CatalogProjection<T> {
  return blockedBackupAssetProjection();
}


export function mapCatalogEntryType(value: unknown): CatalogEntryType | null {
  switch (value) {
    case "file":
    case "directory":
    case "symlink":
    case "hardlink":
    case "special":
    case "unknown":
      return value;
    default:
      return null;
  }
}

export function mapCatalogFingerprintStrength(value: unknown): CatalogFingerprintStrength | null {
  switch (value) {
    case "strong":
    case "weak":
    case "none":
      return value;
    default:
      return null;
  }
}

export function mapRecoveryPointDiffKind(value: unknown): RecoveryPointDiffKind | null {
  switch (value) {
    case "added":
    case "removed":
    case "modified":
    case "type_changed":
      return value;
    default:
      return null;
  }
}

export function mapRecoveryPointDiffContentEquality(value: unknown): RecoveryPointDiffContentEquality | null {
  switch (value) {
    case "equal":
    case "different":
    case "unknown":
      return value;
    default:
      return null;
  }
}

function providerDiffStatus(value: unknown): RecoveryPointDiffProviderStatus | null {
  switch (value) {
    case "supported":
    case "unavailable":
    case "not_applicable":
      return value;
    default:
      return null;
  }
}

export function mapRecoveryPointDiffChangedField(value: unknown): RecoveryPointDiffChangedField | null {
  switch (value) {
    case "name":
    case "entry_type":
    case "size":
    case "modified_at":
    case "mode":
    case "owner":
    case "mime_type":
    case "fingerprint_strength":
    case "content":
      return value;
    default:
      return null;
  }
}

function mapBreadcrumb(value: unknown, recoveryPointId: string) {
  if (!Array.isArray(value)) {
    return [];
  }
  const result = [];
  for (const item of value) {
    if (!isRawBackupAssetObject(item)) {
      return null;
    }
    const ref = mapAssetRef(item);
    const name = mapDirectoryName(item.name);
    if (ref === null || ref.recoveryPointId !== recoveryPointId || name === null) {
      return null;
    }
    result.push({ ref, name });
  }
  return result;
}

export function mapBackupAsset(value: unknown): CatalogProjection<BackupAsset> {
  if (!isRawBackupAssetObject(value)) {
    return blocked();
  }
  const ref = mapAssetRef(value);
  const mappedEntryType = mapCatalogEntryType(value.entry_type);
  const size = finiteInteger(value.size);
  const strength = mapCatalogFingerprintStrength(value.fingerprint_strength);
  const name = mapDirectoryName(value.name);
  if (ref === null || mappedEntryType === null || size === null || strength === null ||
    name === null) {
    return blocked();
  }
  let parentRef: AssetRef | null = null;
  if (value.parent_entry_id !== null && value.parent_entry_id !== undefined && value.parent_entry_id !== "") {
    const parentEntryId = mapBackupAssetEntryId(value.parent_entry_id);
    if (parentEntryId === null) {
      return blocked();
    }
    parentRef = { recoveryPointId: ref.recoveryPointId, entryId: parentEntryId };
  }
  const breadcrumb = mapBreadcrumb(value.breadcrumb, ref.recoveryPointId);
  if (breadcrumb === null) {
    return blocked();
  }
  return {
    status: "available",
    value: {
      ref,
      parentRef,
      name,
      entryType: mappedEntryType,
      size,
      modifiedAt: normalizeNullableCatalogTime(value.modified_at),
      mode: typeof value.mode === "string" ? value.mode : "",
      owner: typeof value.owner === "string" ? value.owner : "",
      mimeType: typeof value.mime_type === "string" ? value.mime_type : "",
      fingerprintStrength: strength,
      breadcrumb,
    },
  };
}

function mapDiffSide(value: unknown): RecoveryPointDiffSide | null | undefined {
  if (value === null || value === undefined) {
    return null;
  }
  if (!isRawBackupAssetObject(value)) {
    return undefined;
  }
  const ref = mapAssetRef(value);
  const mappedEntryType = mapCatalogEntryType(value.entry_type);
  const size = finiteInteger(value.size);
  const strength = mapCatalogFingerprintStrength(value.fingerprint_strength);
  if (ref === null || mappedEntryType === null || size === null || strength === null ||
    typeof value.name !== "string" || value.name === "") {
    return undefined;
  }
  return {
    ref,
    name: value.name,
    entryType: mappedEntryType,
    size,
    modifiedAt: normalizeNullableCatalogTime(value.modified_at),
    mode: typeof value.mode === "string" ? value.mode : "",
    owner: typeof value.owner === "string" ? value.owner : "",
    mimeType: typeof value.mime_type === "string" ? value.mime_type : "",
    fingerprintStrength: strength,
  };
}

function mapDiffItem(value: unknown): RecoveryPointDiffItem | null {
  if (!isRawBackupAssetObject(value)) {
    return null;
  }
  const kind = mapRecoveryPointDiffKind(value.kind);
  const equality = mapRecoveryPointDiffContentEquality(value.content_equality);
  const base = mapDiffSide(value.base);
  const compare = mapDiffSide(value.compare);
  if (kind === null || equality === null || base === undefined || compare === undefined ||
    (kind === "added" && (base !== null || compare === null)) ||
    (kind === "removed" && (base === null || compare !== null)) ||
    ((kind === "modified" || kind === "type_changed") && (base === null || compare === null)) ||
    !Array.isArray(value.changed_fields)) {
    return null;
  }
  const changedFields: RecoveryPointDiffChangedField[] = [];
  for (const rawField of value.changed_fields) {
    const field = mapRecoveryPointDiffChangedField(rawField);
    if (field === null) {
      return null;
    }
    changedFields.push(field);
  }
  return { kind, base, compare, changedFields, contentEquality: equality };
}

export function mapRecoveryPointDiff(value: unknown): CatalogProjection<RecoveryPointDiff> {
  if (!isRawBackupAssetObject(value) || !Array.isArray(value.items) || !isRawBackupAssetObject(value.provider_evidence)) {
    return blocked();
  }
  const providerStatus = providerDiffStatus(value.provider_evidence.status);
  if (providerStatus === null) {
    return blocked();
  }
  const items: RecoveryPointDiffItem[] = [];
  for (const rawItem of value.items) {
    const item = mapDiffItem(rawItem);
    if (item === null) {
      return blocked();
    }
    items.push(item);
  }
  return {
    status: "available",
    value: {
      items,
      nextCursor: typeof value.next_cursor === "string" && value.next_cursor !== "" ? value.next_cursor : null,
      providerEvidence: {
        status: providerStatus,
        reason: mapCatalogCapabilityReason(value.provider_evidence.reason),
      },
    },
  };
}

function mapBackupAssetVersionPage(value: unknown): CatalogProjection<BackupAssetVersionPage> {
  if (!isRawBackupAssetObject(value) || !Array.isArray(value.items)) {
    return blockedBackupAssetProjection();
  }
  const items: BackupAssetVersion[] = [];
  for (const rawItem of value.items) {
    if (!isRawBackupAssetObject(rawItem)) {
      return blockedBackupAssetProjection();
    }
    const ref = mapAssetRef({
      recovery_point_id: rawItem.recovery_point_id,
      entry_id: rawItem.entry_id,
    });
    const size = finiteInteger(rawItem.size);
    const mappedType = mapCatalogEntryType(rawItem.entry_type);
    if (ref === null || size === null || size < 0 || mappedType === null) {
      return blockedBackupAssetProjection();
    }
    items.push({
      ref,
      capturedAt: normalizeNullableCatalogTime(rawItem.captured_at),
      size,
      entryType: mappedType,
    });
  }
  return { status: "available", value: { items } };
}

function invalidBackupAssetPage(): never {
  throw new Error("invalid backup asset page response");
}

function hasOwn(value: Record<string, unknown>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(value, key);
}

export function mapDirectoryName(value: unknown): string | null {
  return typeof value === "string" && value.trim().length > 0 && value.length <= 4096 && !value.includes("\0")
    ? value
    : null;
}

function mapDirectoryContext(
  value: unknown,
  recoveryPointId: string,
  currentEntryId: string | undefined,
): BackupAssetDirectoryContext | null {
  if (!isRawBackupAssetObject(value) ||
    !hasOwn(value, "current") || !hasOwn(value, "parent") || !hasOwn(value, "breadcrumb") ||
    !Array.isArray(value.breadcrumb) || value.breadcrumb.length > 256) {
    return null;
  }
  if (currentEntryId === undefined) {
    return value.current === null && value.parent === null && value.breadcrumb.length === 0
      ? { current: null, parent: null, breadcrumb: [] }
      : null;
  }
  if (!isRawBackupAssetObject(value.current)) return null;
  const currentRef = mapAssetRef(value.current);
  const currentName = mapDirectoryName(value.current.name);
  if (currentRef === null || currentName === null ||
    currentRef.recoveryPointId !== recoveryPointId || currentRef.entryId !== currentEntryId ||
    value.breadcrumb.length === 0) {
    return null;
  }

  const breadcrumb = [];
  const seen = new Set<string>();
  for (const rawItem of value.breadcrumb) {
    if (!isRawBackupAssetObject(rawItem)) return null;
    const ref = mapAssetRef(rawItem);
    const name = mapDirectoryName(rawItem.name);
    if (ref === null || name === null || ref.recoveryPointId !== recoveryPointId || seen.has(ref.entryId)) {
      return null;
    }
    seen.add(ref.entryId);
    breadcrumb.push({ ref, name });
  }
  const last = breadcrumb[breadcrumb.length - 1];
  if (last.ref.entryId !== currentRef.entryId || last.name !== currentName) return null;

  if (breadcrumb.length === 1) {
    if (value.parent !== null) return null;
    return { current: { ref: currentRef, name: currentName }, parent: null, breadcrumb };
  }
  const parent = mapAssetRef(value.parent);
  const expectedParent = breadcrumb[breadcrumb.length - 2].ref;
  if (parent === null || parent.recoveryPointId !== recoveryPointId || parent.entryId !== expectedParent.entryId) {
    return null;
  }
  return { current: { ref: currentRef, name: currentName }, parent, breadcrumb };
}

export function mapBackupAssetPage(
  value: unknown,
  recoveryPointId: string,
  currentEntryId?: string,
): BackupAssetPage {
  if (!isRawBackupAssetObject(value) || !Array.isArray(value.items)) invalidBackupAssetPage();
  const directory = mapDirectoryContext(value.directory, recoveryPointId, currentEntryId);
  if (directory === null) invalidBackupAssetPage();
  const items = value.items.map(mapBackupAsset);
  if (items.some((item) => item.status !== "available")) invalidBackupAssetPage();
  for (const item of items) {
    if (item.status !== "available" || item.value.ref.recoveryPointId !== recoveryPointId) {
      invalidBackupAssetPage();
    }
    const expectedParentEntryId = currentEntryId ?? null;
    if (expectedParentEntryId === null) {
      if (item.value.parentRef !== null) invalidBackupAssetPage();
    } else if (item.value.parentRef === null ||
      item.value.parentRef.recoveryPointId !== recoveryPointId ||
      item.value.parentRef.entryId !== expectedParentEntryId) {
      invalidBackupAssetPage();
    }
  }
  const nextCursor = value.next_cursor === undefined || value.next_cursor === null || value.next_cursor === ""
    ? null
    : typeof value.next_cursor === "string" && value.next_cursor.length <= 8192
      ? value.next_cursor
      : invalidBackupAssetPage();
  return { items, nextCursor, directory };
}

function appendQuery(path: string, query: URLSearchParams): string {
  const encoded = query.toString();
  return encoded === "" ? path : `${path}?${encoded}`;
}

function assertScopedParent(parent: AssetRef | undefined, recoveryPointId: string): void {
  if (parent !== undefined && parent.recoveryPointId !== recoveryPointId) {
    throw new Error("asset reference recovery point mismatch");
  }
}

export function createBackupAssetsApi() {
  return {
    async listBackupAssets(
      token: string,
      recoveryPointId: string,
      options: ListBackupAssetsOptions = {},
    ): Promise<BackupAssetPage> {
      assertScopedParent(options.parent, recoveryPointId);
      const onlyEntryId = options.onlyEntryId;
      if ((options.catalogGenerationId !== undefined && mapOpaqueBackupAssetId(options.catalogGenerationId) === null) ||
        (onlyEntryId !== undefined && (mapBackupAssetEntryId(onlyEntryId) === null ||
          options.catalogGenerationId === undefined || options.cursor !== undefined || options.limit !== undefined))) {
        throw new Error("invalid scoped backup asset request");
      }
      const query = new URLSearchParams();
      if (options.parent) query.set("parent", options.parent.entryId);
      if (options.limit !== undefined) query.set("limit", String(options.limit));
      if (options.cursor) query.set("cursor", options.cursor);
      if (options.sort) query.set("sort", options.sort);
      if (options.catalogGenerationId !== undefined) query.set("catalog_generation_id", options.catalogGenerationId);
      if (onlyEntryId !== undefined) query.set("only_entry_id", onlyEntryId);
      const raw = await request<unknown>(
        appendQuery(`/recovery-points/${encodeURIComponent(recoveryPointId)}/entries`, query),
        { token, signal: options.signal },
      );
      const page = mapBackupAssetPage(raw, recoveryPointId, options.parent?.entryId);
      if (onlyEntryId !== undefined) {
        const only = page.items.length === 1 ? page.items[0] : null;
        if (only?.status !== "available" || only.value.ref.entryId !== onlyEntryId ||
          only.value.entryType !== "file" || page.nextCursor !== null) {
          invalidBackupAssetPage();
        }
      }
      return page;
    },

    async listAssetVersions(
      token: string,
      ref: AssetRef,
      signal?: AbortSignal,
    ): Promise<CatalogProjection<BackupAssetVersionPage>> {
      const raw = await request<unknown>(
        `/recovery-points/${encodeURIComponent(ref.recoveryPointId)}/entries/${encodeURIComponent(ref.entryId)}/versions`,
        { token, signal },
      );
      return mapBackupAssetVersionPage(raw);
    },

    async getBackupAsset(
      token: string,
      ref: AssetRef,
      signal?: AbortSignal,
    ): Promise<CatalogProjection<BackupAsset>> {
      const raw = await request<unknown>(
        `/recovery-points/${encodeURIComponent(ref.recoveryPointId)}/entries/${encodeURIComponent(ref.entryId)}`,
        { token, signal },
      );
      return mapBackupAsset(raw);
    },

    async diffRecoveryPoints(
      token: string,
      input: RecoveryPointDiffInput,
      signal?: AbortSignal,
    ): Promise<CatalogProjection<RecoveryPointDiff>> {
      assertScopedParent(input.baseParent, input.baseRecoveryPointId);
      assertScopedParent(input.compareParent, input.compareRecoveryPointId);
      const body: Record<string, string | number> = {
        base_recovery_point_id: input.baseRecoveryPointId,
        compare_recovery_point_id: input.compareRecoveryPointId,
      };
      if (input.baseParent) body.base_parent_entry_id = input.baseParent.entryId;
      if (input.compareParent) body.compare_parent_entry_id = input.compareParent.entryId;
      if (input.sort) body.sort = input.sort;
      if (input.limit !== undefined) body.limit = input.limit;
      if (input.cursor) body.cursor = input.cursor;
      const raw = await request<unknown>("/recovery-point-diffs", {
        method: "POST",
        token,
        signal,
        body,
      });
      return mapRecoveryPointDiff(raw);
    },

    async listComposedSources(
      token: string,
      recoveryPointId: string,
      catalogGenerationId: string,
      signal?: AbortSignal,
    ): Promise<CatalogProjection<ComposedRecoveryPointSources>> {
      if (mapOpaqueBackupAssetId(recoveryPointId) === null || mapOpaqueBackupAssetId(catalogGenerationId) === null) {
        throw new Error("invalid composed source request");
      }
      const raw = await request<unknown>(
        `/recovery-points/${encodeURIComponent(recoveryPointId)}/composed-sources`,
        {
          method: "POST",
          token,
          signal,
          body: { schema_version: 1, catalog_generation_id: catalogGenerationId },
        },
      );
      const mapped = mapComposedRecoveryPointSources(raw, recoveryPointId, catalogGenerationId);
      return mapped === null ? blocked() : { status: "available", value: mapped };
    },
  };
}

function hasExactKeys(value: Record<string, unknown>, keys: readonly string[]): boolean {
  const actual = Object.keys(value);
  return actual.length === keys.length && keys.every((key) => hasOwn(value, key));
}

function mapExactAssetRef(value: unknown, recoveryPointId: string): AssetRef | null {
  if (!isRawBackupAssetObject(value) || !hasExactKeys(value, ASSET_REF_KEYS)) return null;
  const ref = mapAssetRef(value);
  return ref !== null && ref.recoveryPointId === recoveryPointId ? ref : null;
}

/** Mirrors the capture-time output rules: a clean, non-empty relative path outside the inventory file. */
export function isComposedSourceOutput(value: unknown): value is string {
  if (typeof value !== "string" || value === "" ||
    value === COMPOSED_INVENTORY_PATH || value.startsWith(`${COMPOSED_INVENTORY_PATH}/`)) {
    return false;
  }
  // eslint-disable-next-line no-control-regex
  if (/[\u0000\r\n\\\uD800-\uDFFF]/u.test(value)) return false;
  return value.split("/").every((segment) => segment !== "" && segment !== "." && segment !== "..");
}

function mapComposedSource(value: unknown, recoveryPointId: string): ComposedRecoveryPointSource | null {
  if (!isRawBackupAssetObject(value) || !hasClosedKeysWithOptional(value, COMPOSED_SOURCE_KEYS, COMPOSED_SOURCE_OPTIONAL_KEYS)) return null;
  const kind = value.kind;
  const outputType = value.output_type;
  const capturedAt = mapUTCInstant(value.captured_at);
  const outputRef = mapExactAssetRef(value.output_ref, recoveryPointId);
  const parentRef = value.parent_ref === null ? null : mapExactAssetRef(value.parent_ref, recoveryPointId);
  if (typeof value.id !== "string" || !BACKUP_SOURCE_ID_PATTERN.test(value.id) ||
    (kind !== "files" && kind !== "sqlite" && kind !== "postgres") ||
    (outputType !== "file" && outputType !== "directory") ||
    (kind !== "files" && outputType !== "file") ||
    !isComposedSourceOutput(value.output) || capturedAt === null || value.verified !== true ||
    outputRef === null || (value.parent_ref !== null && parentRef === null) ||
    (parentRef === null) !== !value.output.includes("/") ||
    (parentRef !== null && parentRef.entryId === outputRef.entryId)) {
    return null;
  }
  let startedAt: string | undefined;
  if (hasOwn(value, "started_at")) {
    if (typeof value.started_at !== "string" || !UTC_RFC3339_PATTERN.test(value.started_at) ||
      typeof value.captured_at !== "string" || !UTC_RFC3339_PATTERN.test(value.captured_at) ||
      !isNotAfterUTC(value.started_at, value.captured_at)) {
      return null;
    }
    const mappedStartedAt = mapUTCInstant(value.started_at);
    if (mappedStartedAt === null) return null;
    startedAt = mappedStartedAt;
  }
  return {
    id: value.id,
    kind,
    output: value.output,
    ...(startedAt !== undefined ? { startedAt } : {}),
    capturedAt,
    verified: true,
    outputRef,
    outputType,
    parentRef,
  };
}

/**
 * Maps the authenticated inventory atomically for the requested point and generation. Any
 * malformed, duplicate or foreign source makes the whole inventory unavailable.
 */
export function mapComposedRecoveryPointSources(
  value: unknown,
  recoveryPointId: string,
  catalogGenerationId: string,
): ComposedRecoveryPointSources | null {
  if (!isRawBackupAssetObject(value) || !hasExactKeys(value, COMPOSED_SOURCES_KEYS) ||
    value.schema_version !== 1 || value.recovery_point_id !== recoveryPointId ||
    value.catalog_generation_id !== catalogGenerationId || !Array.isArray(value.sources) ||
    value.sources.length === 0 || value.sources.length > MAX_COMPOSED_RECOVERY_POINT_SOURCES) {
    return null;
  }
  const sources: ComposedRecoveryPointSource[] = [];
  const ids = new Set<string>();
  const paths = new Set<string>();
  const outputRefs = new Set<string>();
  for (const rawSource of value.sources) {
    const source = mapComposedSource(rawSource, recoveryPointId);
    if (source === null || ids.has(source.id) || paths.has(source.output) || outputRefs.has(source.outputRef.entryId)) return null;
    ids.add(source.id);
    paths.add(source.output);
    outputRefs.add(source.outputRef.entryId);
    sources.push(source);
  }
  return { recoveryPointId, catalogGenerationId, sources };
}
