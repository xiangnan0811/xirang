import { useState, useSyncExternalStore } from "react";
import {
  getAuthSessionGeneration,
  isAuthTransitionActive,
  subscribeAuthSessionGeneration,
  subscribeAuthTransition,
} from "@/lib/api/core";

/** Scope child state to credentials without putting bearer tokens in React keys. */
export function useReadScope(token: string | null): { generation: number; transitioning: boolean; key: string } {
  const generation = useSyncExternalStore(subscribeAuthSessionGeneration, getAuthSessionGeneration, getAuthSessionGeneration);
  const transitioning = useSyncExternalStore(subscribeAuthTransition, isAuthTransitionActive, () => false);
  const [owner, setOwner] = useState({ token, revision: 0 });
  if (owner.token !== token) setOwner({ token, revision: owner.revision + 1 });
  return { generation, transitioning, key: `${generation}:${owner.revision}` };
}
