import { useCallback, useContext, useEffect, useRef, useState } from "react";

import { SharedContext } from "@/context/shared-context.shared";
import { useVisibilityPolling } from "@/hooks/use-visibility-polling";
import { createBackupGaApi, type BackupGaReadiness } from "@/lib/api/backup-ga-api";
import { ApiError, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";

/** While the server is still working towards a result. */
export const BACKUP_ASSETS_STATUS_POLL_MS = 5_000;
/** A settled state can still change without this page: another administrator, or the server's own checks. */
export const BACKUP_ASSETS_STATUS_IDLE_POLL_MS = 60_000;
const POLL_AFTER_FAILURE_MS = 15_000;

const api = createBackupGaApi();

export type BackupAssetsOperation = "enable" | "disable" | "recheck";
/**
 * `conflict`: the server refused with 409 and changed nothing. `rejected`: any other definite refusal.
 * `unconfirmed`: no definite answer arrived, so only the state read afterwards counts.
 */
export type BackupAssetsOutcome = {
  operation: BackupAssetsOperation;
  result: "done" | "conflict" | "rejected" | "unconfirmed";
};

export interface BackupAssetsStatus {
  /** Last state read in this session; null until one arrived. */
  value: BackupGaReadiness | null;
  loading: boolean;
  /** The latest finished read failed, so `value`, if any, may be out of date. Stays set while the next one runs. */
  failed: boolean;
  pending: BackupAssetsOperation | null;
  outcome: BackupAssetsOutcome | null;
  refresh(): void;
  run(operation: BackupAssetsOperation): void;
}

function operationResult(error: unknown): BackupAssetsOutcome["result"] {
  if (!(error instanceof ApiError)) return "unconfirmed";
  const status = error.httpStatus ?? error.status;
  if (status === 409) return "conflict";
  return status >= 400 && status < 500 && status !== 408 ? "rejected" : "unconfirmed";
}

/**
 * The administrator's backup file service state. Pass a token only for an administrator whose session is settled:
 * without one nothing is requested. Every value is bound to the token it was read with, a new read replaces the one
 * under way, and each operation is followed by a fresh read whatever its answer was.
 */
export function useBackupAssetsStatus(token: string | null): BackupAssetsStatus {
  const refreshVersion = useContext(SharedContext)?.refreshVersion ?? 0;
  const [nonce, setNonce] = useState(0);
  const [view, setView] = useState<{ token: string; value: BackupGaReadiness } | null>(null);
  const [settled, setSettled] = useState<{ token: string; key: string; ok: boolean } | null>(null);
  const [operation, setOperation] = useState<{ token: string; name: BackupAssetsOperation } | null>(null);
  const [outcome, setOutcome] = useState<{ token: string; value: BackupAssetsOutcome } | null>(null);
  // Identifies the operation allowed to report back; a new token or unmount retires it.
  const operationRef = useRef<symbol | null>(null);
  const [seenToken, setSeenToken] = useState(token);
  if (seenToken !== token) {
    setSeenToken(token);
    setOperation(null);
    setOutcome(null);
  }
  const requestKey = token === null ? null : JSON.stringify([token, refreshVersion, nonce]);

  useEffect(() => {
    if (token === null || requestKey === null) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const live = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    api.getReadiness(token, controller.signal).then(
      (value) => {
        if (!live()) return;
        setView({ token, value });
        setSettled({ token, key: requestKey, ok: true });
      },
      () => {
        if (live()) setSettled({ token, key: requestKey, ok: false });
      },
    );
    return () => controller.abort();
  }, [requestKey, token]);

  useEffect(() => () => { operationRef.current = null; }, [token]);

  const refresh = useCallback(() => setNonce((current) => current + 1), []);

  const run = useCallback((name: BackupAssetsOperation) => {
    if (token === null || operationRef.current !== null || isAuthTransitionActive()) return;
    const id = Symbol(name);
    operationRef.current = id;
    const generation = getAuthSessionGeneration();
    setOperation({ token, name });
    setOutcome(null);
    const settle = (result: BackupAssetsOutcome["result"], value?: BackupGaReadiness) => {
      if (operationRef.current !== id) return;
      operationRef.current = null;
      setOperation(null);
      if (generation !== getAuthSessionGeneration()) return;
      if (value) setView({ token, value });
      setOutcome({ token, value: { operation: name, result } });
      // A read sent before this answer may describe the earlier state; replace it.
      setNonce((current) => current + 1);
    };
    const request = name === "recheck"
      ? api.runInventory(token)
      : api.setEnabled(token, name === "enable").then(() => undefined);
    request.then((value) => settle("done", value), (error: unknown) => settle(operationResult(error)));
  }, [token]);

  const value = view !== null && view.token === token ? view.value : null;
  const loading = requestKey !== null && settled?.key !== requestKey;
  const failed = settled !== null && settled.token === token && !settled.ok;
  const pending = operation !== null && operation.token === token ? operation.name : null;

  const working = value !== null && (value.state === "checking" || value.retrying);
  // Hidden tabs do not poll; returning to one reads at once.
  useVisibilityPolling(
    () => {
      if (!loading && pending === null) refresh();
    },
    !working ? BACKUP_ASSETS_STATUS_IDLE_POLL_MS : failed ? POLL_AFTER_FAILURE_MS : BACKUP_ASSETS_STATUS_POLL_MS,
    { enabled: token !== null, immediate: false },
  );

  return {
    value,
    loading,
    failed,
    pending,
    outcome: outcome !== null && outcome.token === token ? outcome.value : null,
    refresh,
    run,
  };
}
