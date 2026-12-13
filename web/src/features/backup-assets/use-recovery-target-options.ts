import { useCallback, useEffect, useState } from "react";

import { useAuth } from "@/context/auth-context.hooks";
import { ApiError, getAuthSessionGeneration, request } from "@/lib/api/core";
import { createNodesApi } from "@/lib/api/nodes-api";

/** A node the signed-in administrator can choose as a recovery target. */
export interface RecoveryTargetNode {
  id: number;
  name: string;
  /** The address registered for reaching the node; unvalidated, so check it before building any link. */
  host: string;
}

/** A registered recovery destination on one node: opaque root ID plus its reviewed safe label. */
export interface RecoveryTargetRoot {
  rootId: string;
  label: string;
}

export type RecoveryTargetOptionsError = "unavailable" | "node_unavailable";

export type RecoveryTargetOptionsLoad<T> =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ready"; items: T[] }
  | { status: "error"; error: RecoveryTargetOptionsError };

type Settled<T> =
  | { key: string; status: "ready"; items: T[] }
  | { key: string; status: "error"; error: RecoveryTargetOptionsError };

const ROOT_ID = /^[A-Za-z0-9._-]{1,32}$/;
const ROOT_LIST_KEYS = ["items", "schema_version"];
const ROOT_ITEM_KEYS = ["node_id", "root_id", "safe_label"];

function hasExactKeys(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
  const own = Object.keys(value).sort();
  return own.length === keys.length && own.every((key, index) => key === keys[index]);
}

/**
 * Strict decoder for `GET /settings/backup-assets/recovery/target-roots?node_id=<id>` (schema 1).
 * Any foreign node, malformed or duplicate root, blank/oversized label or extra field rejects the whole list.
 */
export function decodeRecoveryTargetRootList(value: unknown, nodeId: number): RecoveryTargetRoot[] | null {
  if (!hasExactKeys(value, ROOT_LIST_KEYS) || value.schema_version !== 1 || !Array.isArray(value.items)) return null;
  const seen = new Set<string>();
  const roots: RecoveryTargetRoot[] = [];
  for (const item of value.items) {
    if (!hasExactKeys(item, ROOT_ITEM_KEYS)) return null;
    const { node_id: itemNodeId, root_id: rootId, safe_label: label } = item;
    if (itemNodeId !== nodeId || typeof rootId !== "string" || !ROOT_ID.test(rootId) || seen.has(rootId) ||
      typeof label !== "string" || label.trim() === "" || label.length > 128) {
      return null;
    }
    seen.add(rootId);
    roots.push({ rootId, label });
  }
  return roots;
}

class InvalidTargetOptionsError extends Error {
  constructor() {
    super("invalid recovery target options");
    this.name = "InvalidTargetOptionsError";
  }
}

async function listTargetNodes(token: string, signal: AbortSignal): Promise<RecoveryTargetNode[]> {
  const nodes = await createNodesApi().getNodes(token, { signal });
  return nodes
    .filter((node) => !node.archived && Number.isSafeInteger(node.id) && node.id > 0 && node.name.trim() !== "")
    .map((node) => ({ id: node.id, name: node.name, host: node.host }))
    .sort((left, right) => left.name.localeCompare(right.name) || left.id - right.id);
}

async function listTargetRoots(token: string, nodeId: number, signal: AbortSignal): Promise<RecoveryTargetRoot[]> {
  const raw = await request<unknown>(
    `/settings/backup-assets/recovery/target-roots?node_id=${nodeId}`,
    { token, signal },
  );
  const roots = decodeRecoveryTargetRootList(raw, nodeId);
  if (roots === null) throw new InvalidTargetOptionsError();
  return roots;
}

/**
 * Settles one keyed read. A result only displays while its key is still the current one, so a node, role,
 * token or retry change never shows the previous answer; unmount or a key change aborts the request.
 */
function useKeyedLoad<T>(
  key: string | null,
  load: (signal: AbortSignal) => Promise<T[]>,
): RecoveryTargetOptionsLoad<T> {
  const [settled, setSettled] = useState<Settled<T> | null>(null);
  // Returning to a previously selected key still needs a fresh response.
  if (settled !== null && settled.key !== key) setSettled(null);

  useEffect(() => {
    if (key === null) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const live = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    load(controller.signal).then(
      (items) => {
        if (live()) setSettled({ key, status: "ready", items });
      },
      (error: unknown) => {
        if (!live()) return;
        setSettled({
          key,
          status: "error",
          error: error instanceof ApiError && error.status === 404 ? "node_unavailable" : "unavailable",
        });
      },
    );
    return () => controller.abort();
    // `load` is derived from the same inputs that build `key`.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  if (key === null) return { status: "idle" };
  if (settled === null || settled.key !== key) return { status: "loading" };
  return settled.status === "ready" ? { status: "ready", items: settled.items } : { status: "error", error: settled.error };
}

/**
 * Choices for the recovery target step: active nodes, then the registered destinations of the chosen node.
 * Reads only while mounted for a signed-in administrator outside an auth transition; never probes the target.
 */
export function useRecoveryTargetOptions(nodeId: number | null) {
  const { token, role, authTransitioning } = useAuth();
  const [nodesAttempt, setNodesAttempt] = useState(0);
  const [rootsAttempt, setRootsAttempt] = useState(0);
  const authorized = token !== null && role === "admin" && !authTransitioning;
  const generation = getAuthSessionGeneration();

  const nodes = useKeyedLoad<RecoveryTargetNode>(
    authorized ? JSON.stringify([generation, token, nodesAttempt]) : null,
    (signal) => listTargetNodes(token!, signal),
  );
  const chosenNodeId = nodes.status === "ready" && nodes.items.some((node) => node.id === nodeId) ? nodeId : null;
  const roots = useKeyedLoad<RecoveryTargetRoot>(
    authorized && chosenNodeId !== null ? JSON.stringify([generation, token, chosenNodeId, rootsAttempt]) : null,
    (signal) => listTargetRoots(token!, chosenNodeId!, signal),
  );

  const retryNodes = useCallback(() => setNodesAttempt((value) => value + 1), []);
  const retryRoots = useCallback(() => setRootsAttempt((value) => value + 1), []);

  return { nodes, roots, retryNodes, retryRoots };
}
