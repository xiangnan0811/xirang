import { getAuthIdentitySnapshot, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";

export type NodeBackupIntentSource = "files" | "sqlite" | "postgres" | "composed";
export type NodeBackupIntentOrigin = "docker";

export type NodeBackupIntent = {
  nodeId: number;
  sourcePath?: string;
  source?: NodeBackupIntentSource;
  origin?: NodeBackupIntentOrigin;
};

/** Complete router state for `navigate("/app/tasks", { state })`; it carries only an opaque id. */
export type NodeBackupIntentState = {
  openCreateTask: true;
  nodeBackupIntent: string;
};

type PendingIntent = {
  id: string;
  intent: NodeBackupIntent;
  authGeneration: number;
  token: string | null;
  role: string | null;
  expiresAt: number;
};

// Long enough for a lazily loaded task page, short enough that an abandoned navigation cannot resurface.
const INTENT_TTL_MS = 5 * 60 * 1000;
const INTENT_SOURCES: readonly string[] = ["files", "sqlite", "postgres", "composed"];

// Only one navigation can be in flight. Never persisted: a reload or an identity change drops the prefill.
let pendingIntent: PendingIntent | null = null;
let nextIntentId = 0;

function normalizeIntent(
  nodeId: number,
  sourcePath?: string,
  source?: NodeBackupIntentSource,
  origin?: NodeBackupIntentOrigin,
): NodeBackupIntent | null {
  if (!Number.isSafeInteger(nodeId) || nodeId <= 0) return null;
  if (source !== undefined && !INTENT_SOURCES.includes(source)) return null;
  if (origin !== undefined && origin !== "docker") return null;
  const hasPath = Boolean(sourcePath?.trim());
  return {
    nodeId,
    ...(hasPath ? { sourcePath } : {}),
    ...(source ? { source } : {}),
    ...(hasPath && origin === "docker" ? { origin } : {}),
  };
}

/**
 * Issues the one-time prefill for a backup of `nodeId` and returns the full router state. Call it from
 * the click handler, never during render: a newer intent replaces the previous one. Invalid input still
 * opens the create dialog, but its id resolves to nothing.
 */
export function createNodeBackupIntent(
  nodeId: number,
  sourcePath?: string,
  source?: NodeBackupIntentSource,
  origin?: NodeBackupIntentOrigin,
): NodeBackupIntentState {
  nextIntentId += 1;
  const id = `node-backup-${Date.now().toString(36)}-${nextIntentId}`;
  const intent = isAuthTransitionActive() ? null : normalizeIntent(nodeId, sourcePath, source, origin);
  pendingIntent = intent && {
    id,
    intent,
    authGeneration: getAuthSessionGeneration(),
    ...getAuthIdentitySnapshot(),
    expiresAt: Date.now() + INTENT_TTL_MS,
  };
  return { openCreateTask: true, nodeBackupIntent: id };
}

/**
 * Redeems an intent id from router state exactly once; null when it is malformed, unknown, already used,
 * expired, or was issued under another identity.
 *
 * Consuming is a side effect. Never call it during render, in `useMemo` or in a `useState` initializer:
 * StrictMode runs those twice and the second call gets null. Call it from an effect that records the
 * handled id in a ref first (refs survive StrictMode's effect replay), then keep the result in state.
 */
export function consumeNodeBackupIntent(id: unknown): NodeBackupIntent | null {
  const pending = pendingIntent;
  if (typeof id !== "string" || !pending || pending.id !== id) return null;
  pendingIntent = null;
  const identity = getAuthIdentitySnapshot();
  if (
    isAuthTransitionActive()
    || pending.authGeneration !== getAuthSessionGeneration()
    || pending.token !== identity.token
    || pending.role !== identity.role
    || Date.now() >= pending.expiresAt
  ) {
    return null;
  }
  return pending.intent;
}
