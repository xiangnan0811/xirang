import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import type { AuthContextValue, AuthRole } from "@/context/auth-context.shared";
import { ApiError } from "@/lib/api/core";
import { mapBackupAssetsError } from "@/lib/api/backup-assets-error";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import {
  backupAuthGeneration,
  backupSensitiveBlock,
  backupSensitiveCurrent,
  backupSensitiveDenialFromError,
  backupSensitiveRuntime,
  beginBackupSensitiveAction,
} from "@/features/backup-assets/backup-sensitive-runtime";
import type {
  AssetRef,
  BackupArchiveFallback,
  BackupArchiveIndex,
  BackupArchiveMemberStatus,
  BackupExportDownloadTicket,
} from "@/types/domain";
import type { BackupArchiveApi } from "@/lib/api/backup-archive-api";

export type { BackupArchiveApi } from "@/lib/api/backup-archive-api";

export type BackupArchivePhase = "closed" | "indexing" | "review" | "creating" | "active" | "terminal" | "error";
export type BackupArchiveError = "forbidden" | "not_found" | "unavailable" | "invalid" | "secure_transport_required" | "totp_required" | "auth_transitioning" | "create_unknown" | "cancel_unknown";

export interface BackupArchiveState {
  phase: BackupArchivePhase;
  index: BackupArchiveIndex | null;
  selectedMemberId: string | null;
  requestId: string | null;
  status: BackupArchiveMemberStatus | null;
  fallback: BackupArchiveFallback;
  ticket: BackupExportDownloadTicket | null;
  error: BackupArchiveError | null;
}

export interface BackupArchiveReceipt {
  assetKey: string;
  token: string;
  generation: number;
  index: BackupArchiveIndex;
  memberId: string;
  outcome: Promise<{ requestId: string } | { error: BackupArchiveError }>;
  cancelPending?: Promise<void>;
  cancelUnknown?: boolean;
}

export interface UseBackupArchiveOptions {
  token: string | null;
  role: AuthRole | null;
  ref: AssetRef | null;
  ensureStepUpProof?: AuthContextValue["ensureStepUpProof"];
  totpEnabled?: boolean;
  authTransitioning?: boolean;
  api?: BackupArchiveApi;
  receiptRef?: { current: BackupArchiveReceipt | null };
  contentAvailable?: boolean;
  downloadAllowed?: boolean;
  online?: boolean;
  onPrepareDownload: (ref: AssetRef) => void | Promise<void>;
  onDownloadTicket?: (ticket: BackupExportDownloadTicket) => void;
}

const OPAQUE_ID = /^[0-9a-f]{32}$/;
const TERMINAL = new Set<BackupArchiveMemberStatus["state"]>(["ready", "failed", "canceled", "expired"]);

function archiveRoleAllowed(role: AuthRole | null): boolean {
  return role === "admin" || role === "operator";
}

function initialState(): BackupArchiveState {
  return {
    phase: "closed",
    index: null,
    selectedMemberId: null,
    requestId: null,
    status: null,
    fallback: { action: null, reason: null },
    ticket: null,
    error: null,
  };
}

function classify(error: unknown): BackupArchiveError {
  const denial = backupSensitiveDenialFromError(error);
  if (denial) return denial;
  if (mapBackupAssetsError(error, "content_ticket").code === "secure_transport_required") {
    return "secure_transport_required";
  }
  if (error instanceof ApiError) {
    if (error.status === 403) return "forbidden";
    if (error.status === 404) return "not_found";
    if (error.status === 400) return "invalid";
  }
  return "unavailable";
}

function isValidMember(index: BackupArchiveIndex | null, memberId: string): boolean {
  return OPAQUE_ID.test(memberId) && Boolean(index?.entries.some((entry) => entry.id === memberId));
}

function fallbackAllowed(options: UseBackupArchiveOptions): boolean {
  return options.downloadAllowed === true && options.contentAvailable === true && options.online !== false;
}

function memberDownloadAllowed(downloadAllowed: boolean | undefined): boolean {
  return downloadAllowed !== false;
}

function effectiveFallback(fallback: BackupArchiveFallback, originalFallbackAvailable: boolean): BackupArchiveFallback {
  if (fallback.action === "download_original" && !originalFallbackAvailable) {
    return { action: null, reason: "original_download_unavailable" };
  }
  return fallback;
}

function sameFallback(left: BackupArchiveFallback, right: BackupArchiveFallback): boolean {
  return left.action === right.action && left.reason === right.reason;
}

export function useBackupArchive(options: UseBackupArchiveOptions) {
  const [state, setState] = useState<BackupArchiveState>(initialState);
  const { ensureStepUpProof, onDownloadTicket, role, token } = options;
  const authTransitioningRef = useRef(options.authTransitioning === true);
  authTransitioningRef.current = options.authTransitioning === true;
  const pausedPollRef = useRef<{ requestId: string; indexRevision: string; operation: number; generation: number } | null>(null);
  const archiveRef = useMemo(
    () => {
      const recoveryPointId = options.ref?.recoveryPointId;
      const entryId = options.ref?.entryId;
      if (recoveryPointId === undefined || entryId === undefined) return null;
      return { recoveryPointId, entryId };
    },
    [options.ref?.entryId, options.ref?.recoveryPointId],
  );
  const assetKey = archiveRef === null ? null : `${archiveRef.recoveryPointId}:${archiveRef.entryId}`;
  const stateRef = useRef(state);
  const localReceiptRef = useRef<BackupArchiveReceipt | null>(null);
  const receiptRef = options.receiptRef ?? localReceiptRef;
  const assetKeyRef = useRef(assetKey);
  const operationRef = useRef(0);
  const controllerRef = useRef<AbortController | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const createInFlightRef = useRef(false);
  const cancelInFlightRef = useRef(new Set<string>());
  const downloadAllowedRef = useRef(options.downloadAllowed);
  downloadAllowedRef.current = options.downloadAllowed;
  const originalFallbackAvailable = fallbackAllowed(options);

  const update = useCallback((next: BackupArchiveState | ((current: BackupArchiveState) => BackupArchiveState)) => {
    setState((current) => {
      const resolved = typeof next === "function" ? next(current) : next;
      stateRef.current = resolved;
      return resolved;
    });
  }, []);

  const clear = useCallback(() => {
    controllerRef.current?.abort();
    controllerRef.current = null;
    createInFlightRef.current = false;
    if (timerRef.current !== null) clearTimeout(timerRef.current);
    timerRef.current = null;
  }, []);

  const getApi = useCallback(async (): Promise<BackupArchiveApi> => {
    if (options.api) return options.api;
    const module = await import("@/lib/api/backup-archive-api");
    return module.createBackupArchiveApi();
  }, [options.api]);

  const applyStatus = useCallback((status: BackupArchiveMemberStatus, operation: number) => {
    if (operation !== operationRef.current) return;
    const fallback = effectiveFallback(status.fallback, originalFallbackAvailable);
    update((current) => ({
      ...current,
      phase: TERMINAL.has(status.state) ? "terminal" : "active",
      status,
      requestId: status.requestId,
      fallback,
      error: null,
    }));
  }, [originalFallbackAvailable, update]);

  const poll = useCallback(async (requestId: string, indexRevision: string, operation: number): Promise<void> => {
    if (!options.token || !archiveRef || operation !== operationRef.current) return;
    const generation = backupAuthGeneration();
    if (authTransitioningRef.current) {
      pausedPollRef.current = { requestId, indexRevision, operation, generation };
      return;
    }
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
    const controller = new AbortController();
    controllerRef.current?.abort();
    controllerRef.current = controller;
    try {
      const api = await getApi();
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current || operation !== operationRef.current) return;
      const status = await api.status(options.token, archiveRef, indexRevision, requestId, controller.signal);
      if (controller.signal.aborted || operation !== operationRef.current) return;
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) {
        pausedPollRef.current = { requestId, indexRevision, operation, generation };
        return;
      }
      if (receiptRef.current && !receiptRef.current.cancelPending) receiptRef.current.cancelUnknown = false;
      applyStatus(status, operation);
      if (!TERMINAL.has(status.state)) {
        timerRef.current = setTimeout(() => {
          if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) {
            pausedPollRef.current = { requestId, indexRevision, operation, generation };
            return;
          }
          void poll(requestId, indexRevision, operation);
        }, 1_000);
      }
    } catch (error) {
      if (controller.signal.aborted || operation !== operationRef.current) return;
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (error instanceof ApiError && error.status === 404) {
        receiptRef.current = null;
        update({ ...initialState(), phase: "error", error: "not_found" });
        return;
      }
      update((current) => ({ ...current, phase: "error", error: current.error === "cancel_unknown" ? "cancel_unknown" : classify(error) }));
    }
  }, [applyStatus, archiveRef, getApi, options.token, receiptRef, update]);

  const resumeReceipt = useCallback(async (receipt: BackupArchiveReceipt, operation: number) => {
    update((current) => ({
      ...current,
      phase: "creating",
      index: receipt.index,
      selectedMemberId: receipt.memberId,
      requestId: null,
      status: null,
      fallback: { action: null, reason: null },
      ticket: null,
      error: null,
    }));
    const outcome = await receipt.outcome;
    if (operation !== operationRef.current) return;
    if ("error" in outcome) {
      if (outcome.error !== "create_unknown" && receiptRef.current === receipt) receiptRef.current = null;
      update((current) => ({ ...current, phase: "error", error: outcome.error }));
      return;
    }
    if (receipt.cancelPending) await receipt.cancelPending;
    if (operation !== operationRef.current) return;
    if (authTransitioningRef.current || !backupSensitiveCurrent(receipt.generation)) {
      update((current) => ({ ...current, phase: "error", requestId: outcome.requestId, error: "auth_transitioning" }));
      return;
    }
    update((current) => ({ ...current, phase: receipt.cancelUnknown ? "error" : "active", requestId: outcome.requestId, error: receipt.cancelUnknown ? "cancel_unknown" : null }));
    await poll(outcome.requestId, receipt.index.indexRevision, operation);
  }, [poll, receiptRef, update]);

  const open = useCallback(async () => {
    clear();
    const operation = ++operationRef.current;
    if (!options.token || !archiveRoleAllowed(options.role) || !archiveRef) {
      update((current) => ({ ...current, phase: "error", error: archiveRoleAllowed(options.role) ? "unavailable" : "forbidden" }));
      return;
    }
    const receipt = receiptRef.current;
    if (receipt && receipt.assetKey === assetKey && receipt.token === options.token && backupSensitiveCurrent(receipt.generation)) {
      await resumeReceipt(receipt, operation);
      return;
    }
    receiptRef.current = null;
    const controller = new AbortController();
    controllerRef.current = controller;
    update((current) => ({
      ...current,
      phase: "indexing",
      index: null,
      selectedMemberId: null,
      requestId: null,
      status: null,
      fallback: { action: null, reason: null },
      ticket: null,
      error: null,
    }));
    try {
      const api = await getApi();
      const index = await api.listIndex(options.token, archiveRef, controller.signal);
      if (controller.signal.aborted || operation !== operationRef.current) return;
      update((current) => ({ ...current, phase: "review", index, fallback: { action: null, reason: null } }));
    } catch (error) {
      if (controller.signal.aborted || operation !== operationRef.current) return;
      update((current) => ({ ...current, phase: "error", error: classify(error) }));
    }
  }, [archiveRef, assetKey, clear, getApi, options.role, options.token, receiptRef, resumeReceipt, update]);

  const create = useCallback(async (memberId: string) => {
    if (createInFlightRef.current) return;
    const current = stateRef.current;
    const token = options.token;
    if (!token || !archiveRoleAllowed(options.role) || !archiveRef ||
        (current.phase !== "review" && current.phase !== "terminal") || !isValidMember(current.index, memberId)) {
      update((value) => ({ ...value, phase: "error", error: archiveRoleAllowed(options.role) ? "invalid" : "forbidden" }));
      return;
    }
    const index = current.index!;
    const indexRevision = index.indexRevision;
    const idempotencyKey = `archive-${crypto.randomUUID?.() ?? `${Date.now()}-${Math.random()}`}`;
    const operation = ++operationRef.current;
    clear();
    createInFlightRef.current = true;
    update((value) => ({
      ...value,
      phase: "creating",
      selectedMemberId: memberId,
      requestId: null,
      status: null,
      fallback: { action: null, reason: null },
      ticket: null,
      error: null,
    }));
    const controller = new AbortController();
    const generation = backupAuthGeneration();
    try {
      const api = await getApi();
      if (controller.signal.aborted || operation !== operationRef.current) return;
      if (authTransitioningRef.current || !backupSensitiveCurrent(generation)) {
        update((value) => ({ ...value, phase: "error", error: "auth_transitioning" }));
        return;
      }
      const outcome: BackupArchiveReceipt["outcome"] = api.create(token, archiveRef, indexRevision, memberId, idempotencyKey, controller.signal)
        .then((result) => ({ requestId: result.requestId }), (error: unknown) => ({
          error: !(error instanceof ApiError) || error.status === 408 || error.status >= 500 ? "create_unknown" as const : classify(error),
        }));
      const receipt: BackupArchiveReceipt = { assetKey: assetKey!, token, generation, index, memberId, outcome };
      receiptRef.current = receipt;
      await resumeReceipt(receipt, operation);
    } catch (error) {
      if (operation !== operationRef.current) return;
      update((value) => ({ ...value, phase: "error", error: classify(error) }));
    } finally {
      if (operation === operationRef.current) createInFlightRef.current = false;
    }
  }, [archiveRef, assetKey, clear, getApi, options.role, options.token, receiptRef, resumeReceipt, update]);

  const cancel = useCallback(async () => {
    const current = stateRef.current;
    const requestId = current.requestId;
    const indexRevision = current.index?.indexRevision;
    if (!options.token || !archiveRef) return;
    if (!requestId || current.error === "cancel_unknown" || receiptRef.current?.cancelPending || receiptRef.current?.cancelUnknown) return;
    if (!indexRevision) {
      update((value) => ({ ...value, phase: "error", error: "invalid" }));
      return;
    }
    if (cancelInFlightRef.current.has(requestId)) return;
    cancelInFlightRef.current.add(requestId);
    const operation = ++operationRef.current;
    clear();
    const controller = new AbortController();
    const receipt = receiptRef.current;
    let finishCancel: (() => void) | undefined;
    if (receipt) receipt.cancelPending = new Promise<void>((resolve) => { finishCancel = resolve; });
    let cancelStarted = false;
    try {
      const api = await getApi();
      cancelStarted = true;
      const status = await api.cancel(options.token, archiveRef, indexRevision, requestId, controller.signal);
      if (receipt) receipt.cancelUnknown = false;
      if (controller.signal.aborted || operation !== operationRef.current) return;
      applyStatus(status, operation);
      if (!TERMINAL.has(status.state)) await poll(requestId, indexRevision, operation);
    } catch (error) {
      const unknown = cancelStarted && (!(error instanceof ApiError) || error.status === 408 || error.status >= 500);
      if (receipt) receipt.cancelUnknown = unknown;
      if (controller.signal.aborted || operation !== operationRef.current) return;
      update((value) => ({ ...value, phase: "error", error: unknown ? "cancel_unknown" : classify(error) }));
    } finally {
      if (receipt) receipt.cancelPending = undefined;
      finishCancel?.();
      cancelInFlightRef.current.delete(requestId);
    }
  }, [applyStatus, archiveRef, clear, getApi, options.token, poll, receiptRef, update]);

  const downloadOriginal = useCallback(async () => {
    const status = stateRef.current.status;
    if (!status || status.fallback.action !== "download_original" || !archiveRef) {
      return;
    }
    if (!fallbackAllowed(options)) {
      update((value) => ({ ...value, fallback: { action: null, reason: "original_download_unavailable" } }));
      return;
    }
    await options.onPrepareDownload(archiveRef);
  }, [archiveRef, options, update]);

  const download = useCallback(async () => {
    const requestId = stateRef.current.requestId;
    if (!requestId || !token || !archiveRoleAllowed(role) || !archiveRef || !ensureStepUpProof || !memberDownloadAllowed(downloadAllowedRef.current) || stateRef.current.status?.state !== "ready") return;
    const runtime = backupSensitiveRuntime(token, options.totpEnabled, options.authTransitioning);
    const denial = backupSensitiveBlock(runtime);
    if (denial) {
      update((value) => ({ ...value, error: denial }));
      return;
    }
    let generation: number;
    try {
      generation = beginBackupSensitiveAction(runtime);
    } catch (error) {
      const classified = classify(error);
      update((value) => ({ ...value, error: classified }));
      return;
    }
    const operation = operationRef.current;
    const controller = new AbortController();
    controllerRef.current?.abort();
    controllerRef.current = controller;
    try {
      const proof = await ensureStepUpProof(STEP_UP_ACTIONS.assetDownload, { persist: false, reuseCached: false });
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (operation !== operationRef.current || controller.signal.aborted || !memberDownloadAllowed(downloadAllowedRef.current)) return;
      const api = await getApi();
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (operation !== operationRef.current || controller.signal.aborted || !memberDownloadAllowed(downloadAllowedRef.current)) return;
      const ticket = await api.issueTicket(token, archiveRef, requestId, proof, controller.signal);
      if (!backupSensitiveCurrent(generation) || authTransitioningRef.current) return;
      if (operation !== operationRef.current || controller.signal.aborted || !memberDownloadAllowed(downloadAllowedRef.current)) return;
      update((value) => ({ ...value, ticket, error: null }));
      onDownloadTicket?.(ticket);
      if (!onDownloadTicket && typeof document !== "undefined") {
        const anchor = document.createElement("a");
        anchor.href = ticket.contentUrl;
        anchor.rel = "noreferrer";
        anchor.click();
      }
    } catch (error) {
      if (!controller.signal.aborted && operation === operationRef.current && backupSensitiveCurrent(generation)) {
        update((value) => ({ ...value, error: classify(error) }));
      }
    } finally {
      if (operation === operationRef.current && backupSensitiveCurrent(generation)) update((value) => ({ ...value, ticket: null }));
    }
  }, [archiveRef, ensureStepUpProof, getApi, onDownloadTicket, options.authTransitioning, options.totpEnabled, role, token, update]);

  const reload = useCallback(async () => {
    const requestId = stateRef.current.requestId;
    const indexRevision = stateRef.current.index?.indexRevision;
    if (requestId && indexRevision) await poll(requestId, indexRevision, operationRef.current);
    else if (stateRef.current.error !== "create_unknown") await open();
  }, [open, poll]);

  const dismiss = useCallback(() => {
    clear();
    operationRef.current += 1;
    update(initialState());
  }, [clear, update]);

  useEffect(() => {
    if (options.authTransitioning) return;
    const paused = pausedPollRef.current;
    if (!paused || paused.operation !== operationRef.current) return;
    if (!backupSensitiveCurrent(paused.generation)) {
      pausedPollRef.current = null;
      return;
    }
    pausedPollRef.current = null;
    void poll(paused.requestId, paused.indexRevision, paused.operation);
  }, [options.authTransitioning, poll]);

  useEffect(() => {
    if (assetKeyRef.current === assetKey) return;
    assetKeyRef.current = assetKey;
    clear();
    operationRef.current += 1;
    update(initialState());
  }, [assetKey, clear, update]);

  const unmountCleanupRef = useRef<() => void>(() => undefined);
  unmountCleanupRef.current = () => {
    clear();
    operationRef.current += 1;
  };
  useEffect(() => () => unmountCleanupRef.current(), []);

  const fallback = state.status === null
    ? state.fallback
    : effectiveFallback(state.status.fallback, originalFallbackAvailable);
  const visibleState = sameFallback(state.fallback, fallback) ? state : { ...state, fallback };

  return { state: visibleState, open, create, cancel, download, downloadOriginal, reload, dismiss };
}
