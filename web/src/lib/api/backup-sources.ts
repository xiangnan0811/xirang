import type { BackupSource, BackupSourceV1, BackupSourceV2, BackupSourcesConfig } from "@/types/domain";

export type RawBackupSource = {
  id: string;
  kind: string;
  path?: string;
  output: string;
  database?: string;
  excludes?: string[];
  credential_id?: number;
  node_id?: number;
  pause_writers?: boolean;
  pause_targets?: string[];
};

export type RawBackupSourcesConfig = {
  version: number;
  sources: RawBackupSource[];
};

export const BACKUP_SOURCE_ID_PATTERN = /^[a-z0-9-]{1,32}$/;
export const PAUSE_TARGET_TOKEN_PATTERN = /^[0-9a-f]{64}$/;
export const MAX_PAUSE_TARGETS = 128;

const V1_FIELDS_BY_KIND: Record<BackupSource["kind"], readonly string[]> = {
  files: ["id", "kind", "path", "output", "excludes"],
  sqlite: ["id", "kind", "path", "output"],
  postgres: ["id", "kind", "credential_id", "database", "output"],
};

const V2_FIELDS_BY_KIND: Record<BackupSource["kind"], readonly string[]> = {
  files: ["id", "kind", "path", "output", "excludes", "node_id", "pause_writers", "pause_targets"],
  sqlite: ["id", "kind", "path", "output", "node_id"],
  postgres: ["id", "kind", "credential_id", "database", "output", "node_id"],
};

function isRecord(raw: unknown): raw is Record<string, unknown> {
  return typeof raw === "object" && raw !== null && !Array.isArray(raw);
}

function nonEmptyString(raw: unknown): raw is string {
  return typeof raw === "string" && raw !== "";
}

function positiveSafeInt(raw: unknown): raw is number {
  return typeof raw === "number" && Number.isSafeInteger(raw) && raw > 0;
}

function mapBaseSource(raw: Record<string, unknown>, version: 1 | 2): BackupSourceV1 | null {
  if (!nonEmptyString(raw.id) || !BACKUP_SOURCE_ID_PATTERN.test(raw.id) || !nonEmptyString(raw.output)) {
    return null;
  }
  const kind = raw.kind;
  if (kind !== "files" && kind !== "sqlite" && kind !== "postgres") {
    return null;
  }
  const allowed = version === 2 ? V2_FIELDS_BY_KIND[kind] : V1_FIELDS_BY_KIND[kind];
  if (Object.keys(raw).some((key) => !allowed.includes(key))) {
    return null;
  }
  switch (kind) {
    case "files": {
      if (!nonEmptyString(raw.path)) return null;
      let excludes: string[] = [];
      if (raw.excludes !== undefined) {
        if (!Array.isArray(raw.excludes) || !raw.excludes.every(nonEmptyString)) return null;
        excludes = [...raw.excludes];
      }
      return { id: raw.id, kind, path: raw.path, output: raw.output, excludes };
    }
    case "sqlite":
      if (!nonEmptyString(raw.path)) return null;
      return { id: raw.id, kind, path: raw.path, output: raw.output };
    case "postgres": {
      if (!positiveSafeInt(raw.credential_id) || !nonEmptyString(raw.database)) return null;
      return { id: raw.id, kind, credentialId: raw.credential_id, database: raw.database, output: raw.output };
    }
  }
}

/**
 * Maps the closed `backup_sources` document atomically: an unknown version, kind, field,
 * v1/v2 mismatch, duplicate ID or malformed source rejects the whole config instead of dropping entries.
 */
export function mapBackupSourcesConfig(raw: unknown): BackupSourcesConfig | null {
  if (!isRecord(raw) || (raw.version !== 1 && raw.version !== 2) || !Array.isArray(raw.sources)) {
    return null;
  }
  if (Object.keys(raw).some((key) => key !== "version" && key !== "sources")) {
    return null;
  }
  if (raw.sources.length === 0 || raw.sources.length > 128) {
    return null;
  }
  const ids = new Set<string>();
  if (raw.version === 1) {
    const sources: BackupSourceV1[] = [];
    for (const item of raw.sources) {
      if (!isRecord(item)) return null;
      const source = mapBaseSource(item, 1);
      if (!source || ids.has(source.id)) return null;
      ids.add(source.id);
      sources.push(source);
    }
    return { version: 1, sources };
  }
  const sources: BackupSourceV2[] = [];
  for (const item of raw.sources) {
    if (!isRecord(item) || !positiveSafeInt(item.node_id)) return null;
    const base = mapBaseSource(item, 2);
    if (!base || ids.has(base.id)) return null;
    if (base.kind === "files") {
      if (item.pause_writers !== undefined && typeof item.pause_writers !== "boolean") return null;
      let pauseTargets: string[] | undefined;
      if (item.pause_targets !== undefined) {
        if (
          !Array.isArray(item.pause_targets)
          || item.pause_targets.length === 0
          || item.pause_targets.length > MAX_PAUSE_TARGETS
          || item.pause_writers !== true
          || !item.pause_targets.every((token): token is string => typeof token === "string" && PAUSE_TARGET_TOKEN_PATTERN.test(token))
          || new Set(item.pause_targets).size !== item.pause_targets.length
        ) {
          return null;
        }
        pauseTargets = [...item.pause_targets].sort();
      }
      // Legacy `pause_writers: true` without `pause_targets` remains decodable so UI can prompt re-confirmation or disablement.
      sources.push({
        ...base,
        nodeId: item.node_id,
        ...(item.pause_writers === true ? { pauseWriters: true } : {}),
        ...(pauseTargets !== undefined ? { pauseTargets } : {}),
      });
    } else {
      if (item.pause_writers !== undefined || item.pause_targets !== undefined) return null;
      sources.push({ ...base, nodeId: item.node_id });
    }
    ids.add(base.id);
  }
  return { version: 2, sources };
}

function wireBaseSource(source: BackupSource): RawBackupSource {
  switch (source.kind) {
    case "files":
      return source.excludes.length > 0
        ? { id: source.id, kind: source.kind, path: source.path, output: source.output, excludes: [...source.excludes] }
        : { id: source.id, kind: source.kind, path: source.path, output: source.output };
    case "sqlite":
      return { id: source.id, kind: source.kind, path: source.path, output: source.output };
    case "postgres":
      return {
        id: source.id,
        kind: source.kind,
        credential_id: source.credentialId,
        database: source.database,
        output: source.output,
      };
  }
}

export function wireBackupSourcesConfig(config: BackupSourcesConfig): RawBackupSourcesConfig {
  if (config.version === 1) {
    return {
      version: 1,
      sources: config.sources.map(wireBaseSource),
    };
  }
  return {
    version: 2,
    sources: config.sources.map((source): RawBackupSource => {
      if (source.kind === "files" && source.pauseWriters === true) {
        const hasTargets = source.pauseTargets !== undefined && source.pauseTargets.length > 0;
        return {
          ...wireBaseSource(source),
          node_id: source.nodeId,
          pause_writers: true,
          ...(hasTargets ? { pause_targets: [...source.pauseTargets!].sort() } : {}),
        };
      }
      return {
        ...wireBaseSource(source),
        node_id: source.nodeId,
      };
    }),
  };
}
