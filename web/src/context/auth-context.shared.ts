import { createContext } from "react";
import type { StepUpAction } from "@/lib/api/totp-api";

export type AuthRole = "admin" | "operator" | "viewer";

export type TOTPActivationUser = {
  id: number;
  username: string;
  role: AuthRole;
  totpEnabled: true;
};

export type StoredAuthState = {
  token: string | null;
  username: string | null;
  role: AuthRole | null;
  userId: number | null;
  totpEnabled: boolean;
};

export type StepUpProofOptions = {
  persist?: boolean;
  reuseCached?: boolean;
  /**
   * Owner of this proof attempt. A signalled request only shares a pending dialog with the same
   * signal/action/persist; aborting it cancels the dialog and any in-flight proof POST it owns.
   */
  signal?: AbortSignal;
  /**
   * Required for, and only accepted by, intent-bound actions (`asset.guided_recover`): the exact
   * 64-character lowercase hex plan digest. Such a proof is never cached, persisted, or shared with
   * another pending request; `persist`/`reuseCached` default to false and `true` is rejected.
   */
  intentDigest?: string;
  /**
   * Intent-bound actions only, never sent or stored: where focus returns when this attempt's dialog closes
   * (cancelled, verified or dropped by an auth change). Skipped when it is detached by then or the user has
   * already moved focus elsewhere; other prompts keep the dialog's default close focus.
   */
  returnFocus?: HTMLElement;
};

export type AuthContextValue = {
  token: string | null;
  username: string | null;
  role: AuthRole | null;
  userId: number | null;
  totpEnabled: boolean;
  isAuthenticated: boolean;
  authTransitioning: boolean;
  beginTOTPActivation: () => number;
  abortTOTPActivation: (id: number) => void;
  completeTOTPActivation: (id: number, token: string, user: TOTPActivationUser) => boolean;
  login: (
    token: string,
    username: string,
    role?: AuthRole,
    userId?: number,
    totpEnabled?: boolean
  ) => void;
  logout: () => void;
  setTotpEnabled: (enabled: boolean) => void;
  ensureStepUpProof: (action: StepUpAction, options?: StepUpProofOptions) => Promise<string>;
  clearStepUpProof: (action?: StepUpAction) => void;
};

/**
 * Escape events a guided host vetoed itself (see `vetoGuidedStepUpEscape`), which the pending guided prompt
 * may still cancel itself with; weak so no event outlives its dispatch.
 */
export const guidedStepUpEscapeVetoes = new WeakSet<Event>();

export const AuthContext = createContext<AuthContextValue | null>(null);
