import type { AuthRole } from "@/context/auth-context.shared";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";

/** The one node or SSH key whose operation needed two-factor authentication. */
export type StepUpReturnTarget = {
  kind: "node" | "key";
  id: number;
};

/**
 * Where the last "enable two-factor" link was used. It lives only in this module: the settings entry's history
 * state carries the plain pathname, never this location. The auth generation makes it stale on its own after any
 * login, logout, expired session or role change.
 */
type SecurityReturn = {
  target: string;
  returnTo: string;
  userId: number;
  role: AuthRole;
  generation: number;
  /** History key of the account settings visit that claimed it, and the mount that holds the claim. */
  visit: string | null;
  claim: symbol | null;
  /** Set only once the claiming visit's activation installed its session for this very identity. */
  activated: boolean;
};

let remembered: SecurityReturn | null = null;

/** Read-only location of an operation on the Nodes or SSH Keys page; null when it does not belong to `pathname`. */
export function stepUpReturnLocation(pathname: string, { kind, id }: StepUpReturnTarget): string | null {
  if (!Number.isSafeInteger(id) || id <= 0) return null;
  if (pathname === "/app/nodes" && kind === "node") return `/app/nodes?nodeId=${id}`;
  if (pathname === "/app/ssh-keys" && kind === "key") return `/app/ssh-keys?keyId=${id}`;
  return null;
}

export function clearSecurityReturn(): void {
  remembered = null;
}

/** Replaces whatever was remembered; without a complete identity nothing is kept. */
export function rememberSecurityReturn({ target, returnTo, userId, role }: {
  target: string;
  returnTo: string;
  userId: number | null;
  role: AuthRole | null;
}): void {
  remembered = userId === null || role === null || isAuthTransitionActive()
    ? null
    : { target, returnTo, userId, role, generation: getAuthSessionGeneration(), visit: null, claim: null, activated: false };
}

/**
 * Ties the remembered location to one account settings visit; a mismatched, stale or second visit drops it.
 * The returned release forgets it once that visit is over. StrictMode releases and claims again within one
 * task, so the release waits for a microtask and yields to a newer claim.
 */
export function claimSecurityReturn(returnTo: string | undefined, visit: string): () => void {
  if (
    remembered === null ||
    remembered.returnTo !== returnTo ||
    remembered.generation !== getAuthSessionGeneration() ||
    (remembered.visit !== null && remembered.visit !== visit)
  ) {
    remembered = null;
    return () => undefined;
  }
  const claim = Symbol("security-return");
  remembered = { ...remembered, visit, claim };
  return () => queueMicrotask(() => {
    if (remembered?.claim === claim) remembered = null;
  });
}

/** The claimed location for this identity, handed out once and only after its activation succeeded. */
export function takeSecurityReturn(userId: number | null, role: AuthRole | null): string | null {
  const taken = remembered;
  remembered = null;
  return taken !== null &&
    taken.claim !== null &&
    taken.activated &&
    taken.generation === getAuthSessionGeneration() &&
    taken.userId === userId &&
    taken.role === role
    ? taken.target
    : null;
}

/**
 * Runs an auth change made by the two-factor activation itself and carries a still valid location, claimed by
 * the open account settings visit, over to the generation it creates. `installed` names the identity whose
 * activated session was persisted and is being installed: the same one makes the location usable, another user
 * or role drops it. A location no visit has claimed is dropped too.
 */
export function carrySecurityReturn(
  change: () => void,
  installed?: { id: number; role: AuthRole },
): void {
  const kept = remembered !== null &&
    remembered.claim !== null &&
    remembered.generation === getAuthSessionGeneration() &&
    (installed === undefined || (remembered.userId === installed.id && remembered.role === installed.role))
    ? remembered
    : null;
  remembered = null;
  change();
  if (kept !== null) {
    remembered = { ...kept, generation: getAuthSessionGeneration(), activated: installed !== undefined };
  }
}
