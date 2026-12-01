/**
 * Composed task exports (version 3.0) reference PostgreSQL sources by the
 * exporting installation's app-credential IDs. Those IDs mean nothing here, so
 * the import flow asks the operator to pick a local credential for each one.
 * The choices travel beside the unmodified export document as the request-local
 * `backup_source_credential_bindings` map; nothing is inferred from matching IDs.
 */

export const CONFIG_IMPORT_BINDINGS_FIELD = "backup_source_credential_bindings";

const COMPOSED_EXPORT_VERSION = "3.0";
const COMPOSED_EXECUTOR = "composed";
const MAX_USES_PER_REFERENCE = 1024;

export type ComposedCredentialUse = {
  taskIndex: number;
  taskName: string | null;
  sourceId: string;
  database: string;
};

export type ComposedCredentialReference = {
  foreignId: number;
  uses: ComposedCredentialUse[];
};

export type ComposedCredentialInspection =
  | { status: "embedded_bindings" }
  | { status: "ok"; references: ComposedCredentialReference[] };

/** Foreign credential ID (decimal string) → local app-credential ID. */
export type ConfigImportCredentialBindings = Record<string, number>;

/** Reads an own property of a parsed JSON object; anything else reads as absent. */
function jsonField(value: unknown, key: string): unknown {
  if (typeof value !== "object" || value === null || Array.isArray(value) || !Object.hasOwn(value, key)) return undefined;
  return Reflect.get(value, key);
}

function displayText(value: unknown): string | null {
  if (typeof value !== "string") return null;
  const trimmed = value.trim();
  if (!trimmed || trimmed.length > 120) return null;
  for (let index = 0; index < trimmed.length; index += 1) {
    const code = trimmed.charCodeAt(index);
    if (code < 32 || code === 127) return null;
  }
  return trimmed;
}

function isForeignCredentialId(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

/**
 * Lists the foreign PostgreSQL credential IDs a v3 export references, mirroring
 * where the server reads them (`data.tasks[].backup_sources.sources[]` of
 * composed tasks). Malformed entries are left for server validation to reject.
 * A file that already carries a bindings map is reported: only choices made in
 * this session may bind credentials.
 */
export function inspectComposedCredentialReferences(document: Record<string, unknown>): ComposedCredentialInspection {
  if (Object.hasOwn(document, CONFIG_IMPORT_BINDINGS_FIELD)) return { status: "embedded_bindings" };
  if (typeof document.version !== "string" || document.version.trim() !== COMPOSED_EXPORT_VERSION) {
    return { status: "ok", references: [] };
  }
  const payload = Object.hasOwn(document, "data") ? document.data : document;
  const tasks = jsonField(payload, "tasks");
  if (!Array.isArray(tasks)) return { status: "ok", references: [] };

  const byId = new Map<number, ComposedCredentialUse[]>();
  tasks.forEach((task: unknown, taskIndex: number) => {
    const executor = jsonField(task, "executor_type");
    if (typeof executor !== "string" || executor.trim().toLowerCase() !== COMPOSED_EXECUTOR) return;
    const sources = jsonField(jsonField(task, "backup_sources"), "sources");
    if (!Array.isArray(sources)) return;
    for (const source of sources) {
      const credentialId = jsonField(source, "credential_id");
      if (jsonField(source, "kind") !== "postgres" || !isForeignCredentialId(credentialId)) continue;
      const uses = byId.get(credentialId) ?? [];
      if (uses.length < MAX_USES_PER_REFERENCE) {
        uses.push({
          taskIndex,
          taskName: displayText(jsonField(task, "name")),
          sourceId: displayText(jsonField(source, "id")) ?? "",
          database: displayText(jsonField(source, "database")) ?? "",
        });
      }
      byId.set(credentialId, uses);
    }
  });

  const references = [...byId.entries()]
    .sort(([left], [right]) => left - right)
    .map(([foreignId, uses]) => ({ foreignId, uses }));
  return { status: "ok", references };
}

/**
 * Returns the request map only when every referenced foreign ID has an explicit
 * choice among the compatible local credentials; otherwise `null`.
 */
export function completeCredentialBindings(
  references: readonly ComposedCredentialReference[],
  choices: Readonly<Record<string, string>>,
  compatibleLocalIds: ReadonlySet<number>,
): ConfigImportCredentialBindings | null {
  if (references.length === 0) return null;
  const bindings: ConfigImportCredentialBindings = {};
  for (const { foreignId } of references) {
    const choice = choices[String(foreignId)];
    if (!choice || !/^[1-9]\d*$/.test(choice)) return null;
    const localId = Number(choice);
    if (!Number.isSafeInteger(localId) || !compatibleLocalIds.has(localId)) return null;
    bindings[String(foreignId)] = localId;
  }
  return bindings;
}

/** True when the bindings map covers exactly the referenced foreign IDs. */
export function bindingsMatchReferences(
  bindings: ConfigImportCredentialBindings | null,
  references: readonly ComposedCredentialReference[],
): boolean {
  if (references.length === 0) return bindings === null;
  if (!bindings) return false;
  const keys = Object.keys(bindings);
  return keys.length === references.length
    && references.every(({ foreignId }) => isForeignCredentialId(bindings[String(foreignId)]));
}

/** Builds the request body: the parsed export unchanged, plus the session's choices when present. */
export function withCredentialBindings(
  document: Record<string, unknown>,
  bindings: ConfigImportCredentialBindings | null,
): Record<string, unknown> {
  if (!bindings) return document;
  return { ...document, [CONFIG_IMPORT_BINDINGS_FIELD]: { ...bindings } };
}
