import type { BackupSource, BackupSourcesConfig } from "@/types/domain";

export type RawBackupSource = {
  id: string;
  kind: string;
  path?: string;
  output: string;
  database?: string;
  excludes?: string[];
  credential_id?: number;
};

export type RawBackupSourcesConfig = {
  version: number;
  sources: RawBackupSource[];
};

export const BACKUP_SOURCE_ID_PATTERN = /^[a-z0-9-]{1,32}$/;

const FIELDS_BY_KIND: Record<BackupSource["kind"], readonly string[]> = {
  files: ["id", "kind", "path", "output", "excludes"],
  sqlite: ["id", "kind", "path", "output"],
  postgres: ["id", "kind", "credential_id", "database", "output"],
};

function isRecord(raw: unknown): raw is Record<string, unknown> {
  return typeof raw === "object" && raw !== null && !Array.isArray(raw);
}

function nonEmptyString(raw: unknown): raw is string {
  return typeof raw === "string" && raw !== "";
}

function mapBackupSource(raw: unknown): BackupSource | null {
  if (!isRecord(raw) || !nonEmptyString(raw.id) || !BACKUP_SOURCE_ID_PATTERN.test(raw.id) || !nonEmptyString(raw.output)) {
    return null;
  }
  const kind = raw.kind;
  if (kind !== "files" && kind !== "sqlite" && kind !== "postgres") {
    return null;
  }
  const allowed = FIELDS_BY_KIND[kind];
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
      const credentialId = raw.credential_id;
      if (typeof credentialId !== "number" || !Number.isSafeInteger(credentialId) || credentialId <= 0) return null;
      if (!nonEmptyString(raw.database)) return null;
      return { id: raw.id, kind, credentialId, database: raw.database, output: raw.output };
    }
  }
}

/**
 * Maps the closed `backup_sources` document atomically: an unknown version, kind, field,
 * duplicate ID or malformed source rejects the whole config instead of dropping entries.
 */
export function mapBackupSourcesConfig(raw: unknown): BackupSourcesConfig | null {
  if (!isRecord(raw) || raw.version !== 1 || !Array.isArray(raw.sources)) {
    return null;
  }
  if (Object.keys(raw).some((key) => key !== "version" && key !== "sources")) {
    return null;
  }
  const sources: BackupSource[] = [];
  const ids = new Set<string>();
  for (const item of raw.sources) {
    const source = mapBackupSource(item);
    if (!source || ids.has(source.id)) {
      return null;
    }
    ids.add(source.id);
    sources.push(source);
  }
  return { version: 1, sources };
}

export function wireBackupSourcesConfig(config: BackupSourcesConfig): RawBackupSourcesConfig {
  return {
    version: config.version,
    sources: config.sources.map((source): RawBackupSource => {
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
    }),
  };
}
