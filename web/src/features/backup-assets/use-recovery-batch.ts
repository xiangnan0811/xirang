import { useCallback, useEffect, useRef, useState } from "react";

import { useAuth } from "@/context/auth-context.hooks";
import {
  createBackupRecoveryApi,
  generateRecoveryGrantSecret,
  sameDatabaseTarget,
  type RecoveryDatabaseTarget,
  type RecoveryPlan,
  type RecoveryPreflight,
  type RecoveryProduct,
} from "@/lib/api/backup-recovery-api";
import { ApiError, getAuthSessionGeneration } from "@/lib/api/core";
import { createGuidedLaunchPreviewApi } from "@/lib/api/guided-launch-preview-api";
import { guidedAbsoluteLeaf, isGuidedAbsoluteDestination, isGuidedDestination } from "@/lib/api/guided-destination";
import {
  createGuidedRecoveryApi,
  readGuidedPreflight,
  type GuidedDatabaseScope,
  type GuidedDatabaseStatus,
  type GuidedDeliveryPhase,
  type GuidedIntentInput,
  type GuidedPlanTarget,
  type GuidedStartReceipt,
} from "@/lib/api/guided-recovery-api";
import {
  RECOVERY_BATCH_MAX_ITEMS,
  classifyRecoveryBatchError,
  createRecoveryBatchApi,
  isRecoveryBatchBlockingIssue,
  type RecoveryBatchErrorKind,
  type RecoveryBatchPreflightItemInput,
  type RecoveryFollowupAction,
} from "@/lib/api/recovery-batch-api";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import type { TaskRecord } from "@/types/domain";
import {
  backupSensitiveBlock,
  backupSensitiveCurrent,
  backupSensitiveDenialFromError,
  backupSensitiveRuntime,
  beginBackupSensitiveAction,
} from "./backup-sensitive-runtime";
import { databaseTargetValid } from "./database-target-validation";
import { guidedPreflightBlock } from "./guided-recovery-model";
import {
  forgetPlan,
  pendingPlan,
  planCreationUncertain,
  rememberPlan,
  type PlanRequest,
} from "./recovery-plan-requests";
import {
  batchRowNodeIds,
  collectBlockedNodeIds,
  batchRowPlanBinding,
  createBatchRow,
  isRowCheckExpired,
  isRowDeliverySucceeded,
  isRowFollowupEligible,
  isRowOutcomeUnknown,
  orderBatchRowsForExecution,
  rowDestinationLeaf,
  rowIntersectsNodes,
  type RecoveryBatchPointOption,
  type RecoveryBatchRow,
  type RecoveryBatchStep,
} from "./recovery-batch-model";
import {
  classifyConflict,
  type GuidedFinish,
  type GuidedPreviewLoad,
  type GuidedStartError,
} from "./use-guided-recovery-start";

export type BatchPreflightStatus = "idle" | "checking" | "ready" | "stale" | "blocked" | "cycle" | "error";

const SCAN_POLL_MIN_SECONDS = 5;
const SCAN_POLL_MAX_SECONDS = 30;
const JOB_WAIT_POLL_MS = 3_000;
const JOB_WAIT_MAX_ERRORS = 5;
const MAX_TIMER_MS = 2_147_483_647;
const newKey = (prefix: string) => `${prefix}-${generateRecoveryGrantSecret()}`;

function pause(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve();
      return;
    }
    const done = () => {
      window.clearTimeout(timer);
      signal.removeEventListener("abort", done);
      resolve();
    };
    const timer = window.setTimeout(done, ms);
    signal.addEventListener("abort", done, { once: true });
  });
}

function classifyGuidedError(error: unknown): GuidedStartError {
  const denial = backupSensitiveDenialFromError(error);
  if (denial) return denial;
  if (error instanceof ApiError) {
    const status = error.httpStatus ?? error.status;
    if (status === 400) return "invalid";
    if (status === 401 || status === 403) return "forbidden";
    if (status === 404) return "not_found";
    if (status === 409) return classifyConflict(error);
    if (status === 413) return "selection_limit";
    if (status === 429) return "rate_limited";
  }
  return "unavailable";
}

function isAmbiguous(error: unknown): boolean {
  if (error instanceof ApiError) {
    const status = error.httpStatus ?? error.status;
    return status === 408 || status >= 500;
  }
  return error instanceof TypeError || (error instanceof Error && error.name === "AbortError");
}

function startDefinitelyRejected(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  const status = error.httpStatus ?? error.status;
  return status === 400 || status === 401 || status === 403 || status === 429;
}

function reviewValidUntil(preflight: RecoveryPreflight, receivedAt: number): number | null {
  if (preflight.observedAt === null || preflight.expiresAt === null) return null;
  const span = Date.parse(preflight.expiresAt) - Date.parse(preflight.observedAt);
  return Number.isFinite(span) && span > 0 ? receivedAt + span : null;
}

function isRowTargetValid(row: RecoveryBatchRow): boolean {
  if (row.selectedPoint === null || row.targetNodeId === null || row.checkError === "empty_recovery_tree") return false;
  if (row.selectedPoint.sourceOnlyNodeId !== undefined && row.targetNodeId !== row.selectedPoint.sourceOnlyNodeId) {
    return false;
  }
  if (row.databaseTarget !== undefined) {
    if (row.selectedPoint.composedSource !== true) return false;
    if (!row.byPath || !isGuidedAbsoluteDestination(row.absoluteDestination)) return false;
    if (!databaseTargetValid(row.databaseTarget, row.targetNodeId)) return false;
    return row.startAfterRestore && row.finish === "compose" && row.databaseScope === "database";
  }
  if (row.byPath) return isGuidedAbsoluteDestination(row.absoluteDestination);
  return row.targetRootId !== "" && isGuidedDestination(row.destination);
}

export interface RowDeliverySnapshot {
  phase: GuidedDeliveryPhase;
  filesPublished: boolean;
  finishedAt: number | null;
  databaseTarget?: RecoveryDatabaseTarget;
  databaseFilesPublished?: boolean;
  databasePhase?: GuidedDeliveryPhase;
  databaseStatus?: GuidedDatabaseStatus | null;
  fidelityLimited?: boolean | null;
  databaseConnectionVerified?: boolean;
}

export interface RowEditablePatch {
  selectedPoint?: RecoveryBatchPointOption | null;
  targetNodeId?: number | null;
  targetRootId?: string;
  destination?: string;
  absoluteDestination?: string;
  byPath?: boolean;
  startAfterRestore?: boolean;
  finish?: GuidedFinish;
  databaseScope?: GuidedDatabaseScope | null;
  databaseTarget?: RecoveryDatabaseTarget | undefined;
  legacyClusterImport?: boolean;
}

type TerminalJobOutcome = "succeeded" | "failed" | "canceled" | "unknown";

interface PendingJobRef {
  taskId: number;
  jobId: string;
  nodeIds: number[];
  databaseTarget?: RecoveryDatabaseTarget;
}

function clearJobFromNodes(map: Map<number, PendingJobRef>, ref: PendingJobRef): void {
  for (const nodeId of ref.nodeIds) {
    if (map.get(nodeId)?.jobId === ref.jobId) map.delete(nodeId);
  }
}

function assignJobToNodes(map: Map<number, PendingJobRef>, ref: PendingJobRef): void {
  for (const nodeId of ref.nodeIds) {
    map.set(nodeId, ref);
  }
}

async function waitForJobTerminal(
  token: string,
  jobId: string,
  expectedDatabaseTarget: RecoveryDatabaseTarget | undefined,
  signal: AbortSignal,
  onSnapshot: (snapshot: RowDeliverySnapshot) => void,
): Promise<TerminalJobOutcome> {
  const guided = createGuidedRecoveryApi();
  const recovery = createBackupRecoveryApi();
  let consecutiveErrors = 0;

  while (!signal.aborted) {
    try {
      const [deliveryProduct, jobProduct] = await Promise.all([
        guided.getDelivery(token, jobId, signal),
        recovery.getJob(token, jobId, signal),
      ]);
      if (signal.aborted || deliveryProduct.status !== "available" || jobProduct.status !== "available") return "unknown";
      consecutiveErrors = 0;

      const d = deliveryProduct.value;
      const outcome = jobProduct.value.outcome;
      onSnapshot(d);
      if (!sameDatabaseTarget(d.databaseTarget, expectedDatabaseTarget)) return "unknown";
      if (d.phase === "unknown" || d.databasePhase === "unknown" || d.databaseStatus === "unknown") return "unknown";
      if (expectedDatabaseTarget !== undefined && d.databasePhase === "failed") return "failed";
      if (outcome === "canceled") return "canceled";
      if (d.phase === "failed" || outcome === "failed" || outcome === "needs_attention") return "failed";
      if (d.phase === "succeeded") {
        if (
          expectedDatabaseTarget !== undefined &&
          (d.databaseFilesPublished !== true ||
            d.databasePhase !== "succeeded" ||
            d.databaseConnectionVerified !== true)
        ) {
          return "unknown";
        }
        return "succeeded";
      }
    } catch {
      consecutiveErrors += 1;
      if (consecutiveErrors >= JOB_WAIT_MAX_ERRORS) return "unknown";
    }
    await pause(JOB_WAIT_POLL_MS, signal);
  }

  return "unknown";
}

export function useRecoveryBatch(
  initialTaskIds: readonly number[],
  tasks: readonly TaskRecord[],
  pointsByTask: ReadonlyMap<number, RecoveryBatchPointOption[]>,
) {
  const { token, role, userId, totpEnabled, authTransitioning, ensureStepUpProof } = useAuth();
  const [step, setStep] = useState<RecoveryBatchStep>("select");
  const [rows, setRows] = useState<RecoveryBatchRow[]>([]);
  const [batchStatus, setBatchStatus] = useState<BatchPreflightStatus>("idle");
  const [batchError, setBatchError] = useState<RecoveryBatchErrorKind | null>(null);
  const [cycleTaskIds, setCycleTaskIds] = useState<number[]>([]);
  const [previewBlockedIds, setPreviewBlockedIds] = useState<ReadonlySet<number>>(() => new Set());
  const [expiredPlanIds, setExpiredPlanIds] = useState<ReadonlySet<string>>(() => new Set());
  const [checking, setChecking] = useState(false);
  const [starting, setStarting] = useState(false);
  const [announcement, setAnnouncement] = useState("");
  const [initialized, setInitialized] = useState(false);
  const [resumeId, setResumeId] = useState<number | null>(null);

  const rowsRef = useRef<RecoveryBatchRow[]>(rows);
  useEffect(() => {
    rowsRef.current = rows;
  }, [rows]);

  const planCacheRef = useRef<Map<number, { binding: string; idempotencyKey: string; plan: RecoveryPlan | null; receipt?: PlanRequest }>>(new Map());
  const runControllerRef = useRef<AbortController | null>(null);
  const inFlightStartRef = useRef(false);
  const inFlightCheckRef = useRef(false);

  const identity = JSON.stringify([userId, role, authTransitioning, token, getAuthSessionGeneration()]);
  const [seenIdentity, setSeenIdentity] = useState(identity);
  if (seenIdentity !== identity) {
    setSeenIdentity(identity);
    setResumeId(null);
    setStep("select");
    setRows([]);
    setInitialized(false);
    setBatchStatus("idle");
    setBatchError(null);
    setCycleTaskIds([]);
    setPreviewBlockedIds(new Set());
    setExpiredPlanIds(new Set());
    setChecking(false);
    setStarting(false);
    setAnnouncement("");
  }

  useEffect(() => () => {
    runControllerRef.current?.abort();
    runControllerRef.current = null;
    planCacheRef.current.clear();
    inFlightStartRef.current = false;
    inFlightCheckRef.current = false;
  }, [identity]);

  // Real timer tracks preflight expiration without reading Date.now() during render.
  useEffect(() => {
    let earliest: number | null = null;
    const now = Date.now();
    const newlyExpired: string[] = [];
    for (const row of rows) {
      if (row.planId === null || row.validUntil === null || expiredPlanIds.has(row.planId)) continue;
      if (now >= row.validUntil) {
        newlyExpired.push(row.planId);
      } else if (earliest === null || row.validUntil < earliest) {
        earliest = row.validUntil;
      }
    }
    if (newlyExpired.length > 0) {
      const timer = window.setTimeout(() => {
        setExpiredPlanIds((prev) => {
          const next = new Set(prev);
          for (const id of newlyExpired) next.add(id);
          return next;
        });
      }, 0);
      return () => window.clearTimeout(timer);
    }
    if (earliest === null) return;
    const timer = window.setTimeout(() => {
      const currentNow = Date.now();
      setExpiredPlanIds((prev) => {
        const next = new Set(prev);
        let changed = false;
        for (const row of rowsRef.current) {
          if (row.planId !== null && row.validUntil !== null && currentNow >= row.validUntil && !next.has(row.planId)) {
            next.add(row.planId);
            changed = true;
          }
        }
        return changed ? next : prev;
      });
    }, Math.min(MAX_TIMER_MS, Math.max(0, earliest - now)));
    return () => window.clearTimeout(timer);
  }, [expiredPlanIds, rows]);

  // Seed initial rows once the task inventory arrives for the current identity.
  if (!initialized && tasks.length > 0 && initialTaskIds.length > 0) {
    const taskById = new Map(tasks.map((task) => [task.id, task]));
    const seeded: RecoveryBatchRow[] = [];
    const now = new Date();
    for (const id of initialTaskIds) {
      const task = taskById.get(id);
      if (!task) continue;
      const point = pointsByTask.get(id)?.[0] ?? null;
      seeded.push(createBatchRow({
        id: task.id,
        name: task.name || task.policyName,
        nodeId: task.nodeId,
        nodeName: task.nodeName,
        revision: task.revision,
        dependsOnTaskId: task.dependsOnTaskId ?? undefined,
      }, point, now));
      if (seeded.length >= RECOVERY_BATCH_MAX_ITEMS) break;
    }
    setInitialized(true);
    if (seeded.length > 0) setRows(seeded);
  }

  const updateRowState = useCallback((taskId: number, updater: (row: RecoveryBatchRow) => RecoveryBatchRow) => {
    setRows((current) => current.map((row) => (row.taskId === taskId ? updater(row) : row)));
  }, []);

  const invalidateBatch = useCallback(() => {
    setBatchStatus((current) => (current === "idle" ? "idle" : "stale"));
    setBatchError(null);
    setCycleTaskIds([]);
    setRows((current) => current.map((row) => (row.execStatus === "pending" && row.batchResult !== null ? { ...row, batchResult: null } : row)));
  }, []);

  // Keep the full result ledger for target and dependency checks. Only pending rows
  // in this review may change the target or the action bound to a plan.
  const inReview = useCallback((row: RecoveryBatchRow) =>
    row.execStatus === "pending" && (resumeId === null || row.taskId === resumeId), [resumeId]);
  const editableRow = useCallback((taskId: number) => {
    if (step === "result" || inFlightCheckRef.current || inFlightStartRef.current) return;
    return rowsRef.current.find((row) => row.taskId === taskId && inReview(row));
  }, [inReview, step]);

  const addTask = useCallback((task: TaskRecord) => {
    if (checking || starting || step === "result" || resumeId !== null) return;
    setRows((current) => {
      if (current.length >= RECOVERY_BATCH_MAX_ITEMS || current.some((row) => row.taskId === task.id)) {
        return current;
      }
      const point = pointsByTask.get(task.id)?.[0] ?? null;
      return [
        ...current,
        createBatchRow({
          id: task.id,
          name: task.name || task.policyName,
          nodeId: task.nodeId,
          nodeName: task.nodeName,
          revision: task.revision,
          dependsOnTaskId: task.dependsOnTaskId ?? undefined,
        }, point),
      ];
    });
    invalidateBatch();
  }, [checking, invalidateBatch, pointsByTask, resumeId, starting, step]);

  const removeTask = useCallback((taskId: number) => {
    const row = editableRow(taskId);
    if (resumeId !== null || !row || row.checkStatus === "planning_unknown") return;
    planCacheRef.current.delete(taskId);
    setPreviewBlockedIds((prev) => {
      if (!prev.has(taskId)) return prev;
      const next = new Set(prev);
      next.delete(taskId);
      return next;
    });
    setRows((current) => current.filter((row) => row.taskId !== taskId));
    invalidateBatch();
  }, [editableRow, invalidateBatch, resumeId]);

  const updateRow = useCallback((taskId: number, patch: RowEditablePatch) => {
    const row = editableRow(taskId);
    if (!row) return;
    const next: RecoveryBatchRow = { ...row, ...patch };
    const wasSplit = row.databaseTarget !== undefined;
    if (Object.hasOwn(patch, "targetNodeId") && patch.targetNodeId !== row.targetNodeId) {
      if (!Object.hasOwn(patch, "targetRootId")) next.targetRootId = "";
      if (!Object.hasOwn(patch, "absoluteDestination")) next.absoluteDestination = "";
      if (next.targetNodeId === null) {
        next.databaseTarget = undefined;
        if (!Object.hasOwn(patch, "byPath")) next.byPath = false;
      } else if (next.databaseTarget !== undefined) {
        next.byPath = true;
        if (next.databaseTarget.targetNodeId === next.targetNodeId) {
          next.databaseTarget = { targetNodeId: 0, absoluteDestination: next.databaseTarget.absoluteDestination };
        }
      } else if (!Object.hasOwn(patch, "byPath")) {
        next.byPath = false;
      }
    }
    if (Object.hasOwn(patch, "selectedPoint") && patch.selectedPoint?.recoveryPointId !== row.selectedPoint?.recoveryPointId) {
      if (patch.selectedPoint?.composedSource !== true) {
        next.databaseTarget = undefined;
      }
      if (patch.selectedPoint?.sourceOnlyNodeId !== undefined) {
        next.targetNodeId = patch.selectedPoint.sourceOnlyNodeId;
        next.targetRootId = "";
        next.absoluteDestination = "";
        next.byPath = next.databaseTarget !== undefined;
        if (next.databaseTarget !== undefined && next.databaseTarget.targetNodeId === next.targetNodeId) {
          next.databaseTarget = { targetNodeId: 0, absoluteDestination: next.databaseTarget.absoluteDestination };
        }
      }
      next.launchSupported = "idle";
      next.launchKind = "idle";
      next.legacyClusterImport = false;
      next.databaseScope = null;
    }
    if (next.databaseTarget !== undefined && (next.targetNodeId === null || next.selectedPoint?.composedSource !== true)) {
      next.databaseTarget = undefined;
    }
    const isSplit = next.databaseTarget !== undefined;
    if (isSplit) {
      next.byPath = true;
      next.targetRootId = "";
      next.startAfterRestore = true;
      next.finish = "compose";
      next.databaseScope = "database";
      next.legacyClusterImport = false;
    } else if (wasSplit) {
      // Reverting from split to single-machine clears forced start and database import.
      next.startAfterRestore = false;
      next.finish = "files";
      next.databaseScope = null;
    } else if (next.launchKind === "postgres_cluster") {
      next.startAfterRestore = false;
      next.finish = "files";
      next.databaseScope = next.legacyClusterImport ? "cluster" : null;
    } else {
      if (next.finish !== "compose") {
        next.databaseScope = null;
      }
      if (Object.hasOwn(patch, "startAfterRestore") && !next.startAfterRestore) {
        next.finish = "files";
        next.databaseScope = null;
      }
    }
    const stillEmpty = row.checkError === "empty_recovery_tree" && next.selectedPoint?.recoveryPointId === row.selectedPoint?.recoveryPointId;
    const nextBinding = batchRowPlanBinding(next);
    const planFieldsChanged = nextBinding !== row.planBinding && row.planBinding !== null;
    const splitChanged = !sameDatabaseTarget(next.databaseTarget, row.databaseTarget);
    const checkAffected =
      planFieldsChanged ||
      splitChanged ||
      (next.databaseScope !== row.databaseScope) ||
      (next.finish !== row.finish) ||
      (patch.destination !== undefined && patch.destination !== row.destination) ||
      (patch.absoluteDestination !== undefined && patch.absoluteDestination !== row.absoluteDestination) ||
      (next.startAfterRestore !== row.startAfterRestore) ||
      (patch.legacyClusterImport !== undefined && patch.legacyClusterImport !== row.legacyClusterImport) ||
      (patch.selectedPoint !== undefined && patch.selectedPoint?.recoveryPointId !== row.selectedPoint?.recoveryPointId);

    const updated: RecoveryBatchRow = checkAffected
      ? {
        ...next,
        checkStatus: row.receipt && (planFieldsChanged || row.checkStatus === "planning_unknown") ? "planning_unknown" : stillEmpty ? "blocked" : "idle",
        preflightId: planFieldsChanged ? null : next.preflightId,
        validUntil: planFieldsChanged ? null : next.validUntil,
        blockReasons: [],
        checkError: stillEmpty ? "empty_recovery_tree" : null,
        batchResult: null,
        ...(planFieldsChanged
          ? {
            preview: { status: "skipped" as const },
            ...(isSplit
              ? { startAfterRestore: true, finish: "compose" as const, databaseScope: "database" as const }
              : { finish: "files" as const, databaseScope: null }),
          }
          : {}),
      }
      : next;

    setRows((current) => current.map((item) => (item.taskId === taskId ? updated : item)));
    if (checkAffected) {
      setPreviewBlockedIds((prev) => {
        if (!prev.has(taskId)) return prev;
        const copy = new Set(prev);
        copy.delete(taskId);
        return copy;
      });
      invalidateBatch();
      if (step === "confirm") setStep("check");
    }
  }, [editableRow, invalidateBatch, step]);

  const setFinish = useCallback((taskId: number, finish: GuidedFinish) => {
    const row = editableRow(taskId);
    if (!row || row.launchKind === "postgres_cluster" || row.databaseTarget !== undefined) return;
    const nextScope = finish === "compose" ? row.databaseScope : null;
    if (row.finish === finish && row.databaseScope === nextScope) return;
    const updated: RecoveryBatchRow = {
      ...row,
      finish,
      startAfterRestore: finish !== "files",
      databaseScope: nextScope,
      batchResult: null,
    };
    setRows((current) => current.map((item) => (item.taskId === taskId ? updated : item)));
    setPreviewBlockedIds((prev) => {
      if (!prev.has(taskId)) return prev;
      const next = new Set(prev);
      next.delete(taskId);
      return next;
    });
    invalidateBatch();
  }, [editableRow, invalidateBatch]);

  const setDatabaseScope = useCallback((taskId: number, scope: GuidedDatabaseScope | null) => {
    const row = editableRow(taskId);
    if (!row || row.launchKind === "postgres_cluster" || row.databaseTarget !== undefined || row.finish !== "compose" || row.databaseScope === scope) return;
    const updated: RecoveryBatchRow = {
      ...row,
      databaseScope: scope,
      batchResult: null,
    };
    setRows((current) => current.map((item) => (item.taskId === taskId ? updated : item)));
    invalidateBatch();
  }, [editableRow, invalidateBatch]);

  const setLegacyClusterImport = useCallback((taskId: number, importCluster: boolean) => {
    const row = editableRow(taskId);
    if (!row || row.launchKind !== "postgres_cluster" || row.databaseTarget !== undefined || row.legacyClusterImport === importCluster) return;
    const updated: RecoveryBatchRow = {
      ...row,
      legacyClusterImport: importCluster,
      startAfterRestore: false,
      finish: "files",
      databaseScope: importCluster ? "cluster" : null,
      batchResult: null,
    };
    setRows((current) => current.map((item) => (item.taskId === taskId ? updated : item)));
    setPreviewBlockedIds((prev) => {
      if (!prev.has(taskId)) return prev;
      const next = new Set(prev);
      next.delete(taskId);
      return next;
    });
    invalidateBatch();
  }, [editableRow, invalidateBatch]);

  const setFollowupChoice = useCallback((taskId: number, choice: RecoveryFollowupAction) => {
    updateRowState(taskId, (row) => {
      if (row.followupStatus === "submitting" || row.followupStatus === "confirmed") return row;
      if (row.databaseTarget !== undefined && choice === "create") return row;
      return { ...row, followupChoice: choice };
    });
  }, [updateRowState]);

  const setRowDeliveryState = useCallback((taskId: number, snapshot: RowDeliverySnapshot) => {
    updateRowState(taskId, (row) => {
      const nextDbPhase = snapshot.databaseStatus === "unknown" && row.databaseTarget !== undefined
        ? "unknown" : snapshot.databasePhase ?? null;
      const nextDbPublished = snapshot.databaseFilesPublished === true;
      const nextDbVerified = snapshot.databaseConnectionVerified === true;
      const nextDbMismatch = !sameDatabaseTarget(row.databaseTarget, snapshot.databaseTarget);
      const fidelityLimited = snapshot.fidelityLimited ?? null;
      if (
        row.deliveryPhase === snapshot.phase &&
        row.deliveryPublished === snapshot.filesPublished &&
        row.deliveryFinishedAt === snapshot.finishedAt &&
        row.deliveryDatabasePhase === nextDbPhase &&
        row.deliveryDatabasePublished === nextDbPublished &&
        row.deliveryDatabaseConnectionVerified === nextDbVerified &&
        row.deliveryDatabaseMismatch === nextDbMismatch &&
        row.deliveryFidelityLimited === fidelityLimited &&
        row.deliveryLoaded
      ) {
        return row;
      }
      return {
        ...row,
        deliveryPhase: snapshot.phase,
        deliveryPublished: snapshot.filesPublished,
        deliveryFinishedAt: snapshot.finishedAt,
        deliveryDatabasePhase: nextDbPhase,
        deliveryDatabasePublished: nextDbPublished,
        deliveryDatabaseConnectionVerified: nextDbVerified,
        deliveryDatabaseMismatch: nextDbMismatch,
        deliveryFidelityLimited: fidelityLimited,
        deliveryLoaded: true,
      };
    });
  }, [updateRowState]);

  const resumeRow = (taskId: number) => {
    const row = rowsRef.current.find((item) => item.taskId === taskId);
    if (step !== "result" || starting || checking || !row || row.execStatus !== "rejected" || row.jobId !== null) return;
    setResumeId(taskId);
    updateRowState(taskId, (item) => ({
      ...item, execStatus: "pending", execError: null, checkStatus: item.receipt ? "planning_unknown" : "idle", batchResult: null,
    }));
    setAnnouncement("");
    setBatchStatus("stale");
    setStep("check");
  };

  const returnToResults = () => {
    if (resumeId === null || checking || starting) return;
    updateRowState(resumeId, (row) => ({ ...row, execStatus: "rejected" }));
    setAnnouncement("");
    setStep("result");
  };

  // PlanReceipt clears the pending request only after checking the exact plan and its job.
  const retireRowPlan = useCallback((taskId: number) => {
    const row = editableRow(taskId);
    if (row?.checkStatus !== "planning_unknown") return;
    planCacheRef.current.delete(taskId);
    updateRowState(taskId, (row) => ({
      ...row,
      planId: null,
      planRevision: null,
      preflightId: null,
      planBinding: null,
      receipt: null,
      planIdempotencyKey: null,
      checkStatus: "idle",
      checkError: null,
      validUntil: null,
      preview: { status: "skipped" },
      batchResult: null,
    }));
    invalidateBatch();
  }, [editableRow, invalidateBatch, updateRowState]);

  /**
   * Automatic per-item guided plan + preflight + optional launch preview, followed by the single
   * joint POST /recovery-batches/preflight check across all selected rows (1..50).
   * Blocks dependency cycles strictly and NEVER silently downgrades a requested startup mode.
   */
  const runChecks = useCallback(async () => {
    if (inFlightCheckRef.current || inFlightStartRef.current || token === null || role !== "admin" || userId === null) {
      return;
    }
    const snapshot = rowsRef.current.filter(inReview);
    if (snapshot.length === 0 || !snapshot.every(isRowTargetValid) || snapshot.some((row) => row.checkStatus === "planning_unknown")) return;

    const orderResult = orderBatchRowsForExecution(snapshot);
    if (orderResult.status === "cycle") {
      setStep("check");
      setBatchStatus("cycle");
      setCycleTaskIds(orderResult.taskIds);
      setAnnouncement("cycleBlocked");
      return;
    }

    const runtime = backupSensitiveRuntime(token, totpEnabled, authTransitioning);
    const denial = backupSensitiveBlock(runtime);
    if (denial) {
      setBatchStatus("error");
      setBatchError("forbidden");
      return;
    }

    const controller = new AbortController();
    runControllerRef.current = controller;
    inFlightCheckRef.current = true;
    const generation = getAuthSessionGeneration();
    const { signal } = controller;
    const live = () => !signal.aborted && generation === getAuthSessionGeneration();

    setChecking(true);
    setBatchStatus("checking");
    setBatchError(null);
    setCycleTaskIds([]);
    setPreviewBlockedIds(new Set());
    setExpiredPlanIds(new Set());
    setStep("check");

    const guided = createGuidedRecoveryApi();
    const recovery = createBackupRecoveryApi();
    const previewApi = createGuidedLaunchPreviewApi();
    const batchApi = createRecoveryBatchApi();

    const preflightInputs: RecoveryBatchPreflightItemInput[] = [];
    const nextPreviewBlocked = new Set<number>();
    let allItemsReady = true;

    try {
      for (const row of snapshot) {
        if (!live()) return;
        const point = row.selectedPoint!;
        const targetNodeId = row.targetNodeId!;
        const expectedDatabaseTarget = row.databaseTarget;
        const binding = batchRowPlanBinding(row)!;
        const destination = row.byPath ? guidedAbsoluteLeaf(row.absoluteDestination) : row.destination;
        const planTarget: GuidedPlanTarget = row.byPath
          ? { absoluteDestination: row.absoluteDestination }
          : { targetRootId: row.targetRootId };
        const source = {
          repositoryId: point.repositoryId,
          recoveryPointId: point.recoveryPointId,
          catalogGenerationId: point.catalogGenerationId,
        };

        let cache = planCacheRef.current.get(row.taskId);
        const existingReceipt = pendingPlan(userId, "guided", point.recoveryPointId);
        const original = cache?.receipt ?? row.receipt;
        if (original && (!cache?.plan || cache.binding !== binding || original.cancelPlanId)) {
          allItemsReady = false;
          updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "planning_unknown", receipt: original }));
          continue;
        }
        if (existingReceipt && (existingReceipt.cancelPlanId || existingReceipt !== cache?.receipt)) {
          allItemsReady = false;
          updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "planning_unknown", receipt: existingReceipt }));
          continue;
        }
        if (!cache || cache.binding !== binding) {
          if (cache?.plan || existingReceipt) {
            allItemsReady = false;
            updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "planning_unknown", receipt: existingReceipt ?? cache?.receipt ?? null }));
            continue;
          }
          cache = { binding, idempotencyKey: newKey("guided-plan"), plan: null };
          planCacheRef.current.set(row.taskId, cache);
        }

        try {
          updateRowState(row.taskId, (current) => ({
            ...current,
            checkStatus: "planning",
            checkError: null,
            blockReasons: [],
            batchResult: null,
            planBinding: binding,
            planIdempotencyKey: cache!.idempotencyKey,
          }));

          let plan = cache.plan;
          let ready: { preflightId: string; validUntil: number | null } | undefined;

          if (plan !== null) {
            const fresh = await recovery.getPlan(token, plan.id, signal);
            if (!live()) return;
            if (
              fresh.status !== "available" ||
              fresh.value.id !== plan.id ||
              fresh.value.repositoryId !== plan.repositoryId ||
              fresh.value.recoveryPointId !== plan.recoveryPointId ||
              fresh.value.targetNodeId !== plan.targetNodeId ||
              fresh.value.targetRootId !== plan.targetRootId ||
              (expectedDatabaseTarget && (fresh.value.absoluteDestination !== row.absoluteDestination ||
                fresh.value.absoluteDestination !== plan.absoluteDestination)) ||
              !sameDatabaseTarget(fresh.value.databaseTarget, expectedDatabaseTarget) ||
              !sameDatabaseTarget(fresh.value.databaseTarget, plan.databaseTarget) ||
              !["draft", "preflight_ready"].includes(fresh.value.state)
            ) {
              allItemsReady = false;
              updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "planning_unknown" }));
              continue;
            }
            plan = fresh.value;
            const status = await readGuidedPreflight(token, plan, signal);
            if (!live()) return;
            if (!status || status.status === "expired" || status.status === "blocked" ||
              (status.status === "draft" && plan.revision !== cache.plan?.revision)) {
              allItemsReady = false;
              updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "planning_unknown" }));
              continue;
            }
            if (status.status === "ready") ready = status;
          } else {
            const planInput = {
              ...source,
              ...planTarget,
              targetNodeId,
              ...(expectedDatabaseTarget !== undefined ? { databaseTarget: expectedDatabaseTarget } : {}),
              idempotencyKey: cache.idempotencyKey,
              signal,
            };
            let delaySeconds = 0;
            while (true) {
              const creation = rememberPlan(
                userId,
                "guided",
                planInput.idempotencyKey,
                source,
                row.byPath,
                expectedDatabaseTarget,
                expectedDatabaseTarget ? row.absoluteDestination : undefined,
              );
              cache = { ...cache, receipt: creation };
              planCacheRef.current.set(row.taskId, cache);
              let created;
              try {
                created = await guided.createPlan(token, planInput);
              } catch (error) {
                if (!live()) return;
                if (!planCreationUncertain(error)) {
                  forgetPlan(creation);
                  planCacheRef.current.delete(row.taskId);
                  cache = undefined;
                  throw error;
                }
                allItemsReady = false;
                updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "planning_unknown", receipt: creation }));
                plan = null;
                break;
              }
              if (!live()) return;
              if (created.status === "unavailable") {
                allItemsReady = false;
                updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "planning_unknown", receipt: creation }));
                plan = null;
                break;
              }
              if (created.status === "available") {
                plan = created.value;
                cache = { ...cache, plan, receipt: creation };
                planCacheRef.current.set(row.taskId, cache);
                if (
                  plan.state !== "draft" ||
                  plan.targetNodeId !== targetNodeId ||
                  (expectedDatabaseTarget && plan.absoluteDestination !== row.absoluteDestination) ||
                  !sameDatabaseTarget(plan.databaseTarget, expectedDatabaseTarget)
                ) {
                  allItemsReady = false;
                  updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "planning_unknown", receipt: creation }));
                  plan = null;
                }
                break;
              }
              forgetPlan(creation);
              cache = { binding, idempotencyKey: planInput.idempotencyKey, plan: null };
              planCacheRef.current.set(row.taskId, cache);
              delaySeconds = Math.min(SCAN_POLL_MAX_SECONDS, Math.max(SCAN_POLL_MIN_SECONDS, created.pollAfterSeconds, delaySeconds * 2));
              updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "scanning" }));
              await pause(delaySeconds * 1000, signal);
              if (!live()) return;
            }
            if (plan === null) continue;
          }

          planCacheRef.current.set(row.taskId, { ...cache, plan });

          if (!ready) {
            updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "checking" }));
            const product = await recovery.preflight(token, {
              planId: plan.id,
              expectedRevision: plan.revision,
              signal,
            });
            if (!live()) return;
            if (
              product.status !== "available" ||
              product.value.planId !== plan.id ||
              (expectedDatabaseTarget && product.value.absoluteDestination !== row.absoluteDestination) ||
              !sameDatabaseTarget(product.value.databaseTarget, expectedDatabaseTarget) ||
              !sameDatabaseTarget(product.value.databaseTarget, plan.databaseTarget)
            ) {
              allItemsReady = false;
              updateRowState(row.taskId, (current) => ({
                ...current,
                checkStatus: expectedDatabaseTarget && cache?.receipt ? "planning_unknown" : "error",
                checkError: "invalid_response",
                receipt: cache?.receipt ?? current.receipt,
              }));
              continue;
            }
            const preflight = product.value;
            const block = guidedPreflightBlock(preflight);
            if (block !== null) {
              allItemsReady = false;
              updateRowState(row.taskId, (current) => ({
                ...current,
                checkStatus: "blocked",
                blockReasons: block,
                planId: plan!.id,
                planRevision: plan!.revision,
                receipt: cache!.receipt ?? null,
              }));
              continue;
            }
            plan = {
              ...plan,
              state: "preflight_ready",
              revision: preflight.planRevision!,
              estimatedItems: preflight.impact.estimatedItems,
              estimatedBytes: preflight.impact.estimatedBytes,
            };
            planCacheRef.current.set(row.taskId, { ...cache, plan });
            ready = { preflightId: preflight.preflightId!, validUntil: reviewValidUntil(preflight, Date.now()) };
          }

          let preview: GuidedPreviewLoad = { status: "skipped" };
          let launchSupported: RecoveryBatchRow["launchSupported"] = row.launchSupported;
          let launchKind: RecoveryBatchRow["launchKind"] = row.launchKind;
          let previewBlocked = false;
          // Always read launch-options regardless of startAfterRestore so legacy PG cluster packages are detected.
          try {
            const launchOpts = await guided.getLaunchOptions(token, { ...source, signal });
            if (!live()) return;
            if (launchOpts.status === "available" && launchOpts.value.status === "supported") {
              launchSupported = "supported";
              if (launchOpts.value.method === "postgres_cluster") {
                launchKind = "postgres_cluster";
                preview = { status: "skipped" };
              } else {
                launchKind = "docker_compose";
                if (row.startAfterRestore) {
                  updateRowState(row.taskId, (current) => ({ ...current, checkStatus: "previewing" }));
                  const previewProduct = await previewApi.getLaunchPreview(token, plan.id, signal);
                  if (!live()) return;
                  preview = previewProduct.status === "available"
                    ? { status: "ready", preview: previewProduct.value }
                    : { status: "unknown" };
                }
              }
            } else if (launchOpts.status === "available") {
              launchSupported = "unsupported";
              launchKind = "unsupported";
              preview = { status: "skipped" };
            } else {
              launchSupported = "error";
              launchKind = "error";
              preview = { status: "not_checked" };
            }
          } catch (error) {
            if (!live()) return;
            if (classifyGuidedError(error) === "empty_recovery_tree") throw error;
            launchSupported = "error";
            launchKind = "error";
            preview = { status: "unknown" };
          }

          const isSplit = expectedDatabaseTarget !== undefined;
          const isLegacyCluster = !isSplit && launchKind === "postgres_cluster";
          if (isSplit) {
            // Dual-target restores require Compose + database + start; never downgrade on missing/incompatible preview.
            if (
              launchKind !== "docker_compose" ||
              preview.status !== "ready" ||
              preview.preview.applicationPorts === undefined ||
              preview.preview.portsAvailable === false ||
              preview.preview.platformCompatible === false ||
              !preview.preview.composeAvailable
            ) {
              previewBlocked = true;
            }
          } else if (!isLegacyCluster && row.startAfterRestore) {
            // Never silently downgrade a requested startup mode to files-only or switch engines.
            if (preview.status !== "ready") {
              previewBlocked = true;
            } else if (preview.preview.portsAvailable === false || preview.preview.platformCompatible === false) {
              previewBlocked = true;
            } else if (row.finish === "compose" && !preview.preview.composeAvailable) {
              previewBlocked = true;
            }
          }

          const resolvedFinish: GuidedFinish = isSplit
            ? "compose"
            : isLegacyCluster || !row.startAfterRestore
              ? "files"
              : row.finish !== "files"
                ? row.finish
                : preview.status === "ready"
                  ? (preview.preview.composeAvailable ? "compose" : "engine")
                  : "files";
          const resolvedLegacyImport = isLegacyCluster ? row.legacyClusterImport : false;
          const resolvedStartAfterRestore = isSplit || (!isLegacyCluster && resolvedFinish !== "files");
          const effectiveScope = isSplit
            ? "database"
            : isLegacyCluster
              ? (resolvedLegacyImport ? "cluster" : undefined)
              : (resolvedFinish === "compose" && row.databaseScope !== null ? row.databaseScope : undefined);

          if (previewBlocked) {
            allItemsReady = false;
            nextPreviewBlocked.add(row.taskId);
            updateRowState(row.taskId, (current) => ({
              ...current,
              checkStatus: "blocked",
              planId: plan!.id,
              planRevision: plan!.revision,
              preflightId: ready!.preflightId,
              validUntil: ready!.validUntil,
              estimatedItems: plan!.estimatedItems,
              estimatedBytes: plan!.estimatedBytes,
              preview,
              launchSupported,
              launchKind,
              legacyClusterImport: resolvedLegacyImport,
              receipt: cache!.receipt ?? null,
            }));
            continue;
          }

          updateRowState(row.taskId, (current) => ({
            ...current,
            checkStatus: "ready",
            planId: plan!.id,
            planRevision: plan!.revision,
            preflightId: ready!.preflightId,
            validUntil: ready!.validUntil,
            estimatedItems: plan!.estimatedItems,
            estimatedBytes: plan!.estimatedBytes,
            preview,
            launchSupported,
            launchKind,
            legacyClusterImport: resolvedLegacyImport,
            startAfterRestore: resolvedStartAfterRestore,
            finish: resolvedFinish,
            databaseScope: effectiveScope ?? null,
            receipt: cache!.receipt ?? null,
          }));

          preflightInputs.push({
            taskId: row.taskId,
            recoveryPointId: point.recoveryPointId,
            planId: plan.id,
            preflightId: ready.preflightId,
            destination,
            startAfterRestore: resolvedStartAfterRestore,
            ...(resolvedFinish !== "files" ? { management: resolvedFinish } : {}),
            ...(effectiveScope !== undefined ? { databaseScope: effectiveScope } : {}),
          });
        } catch (error) {
          if (!live()) return;
          allItemsReady = false;
          const kind = isAmbiguous(error) ? "preflight_unavailable" : classifyGuidedError(error);
          updateRowState(row.taskId, (current) => ({
            ...current,
            checkStatus: kind === "split_target_unavailable" && cache?.receipt ? "planning_unknown"
              : kind === "empty_recovery_tree" || kind === "split_target_unavailable" ? "blocked" : "error",
            checkError: kind,
            receipt: cache?.receipt ?? current.receipt,
          }));
        }
      }

      if (!live()) return;
      setPreviewBlockedIds(nextPreviewBlocked);
      if (!allItemsReady || preflightInputs.length !== snapshot.length) {
        setBatchStatus("blocked");
        setAnnouncement("checkBlocked");
        return;
      }

      const joint = await batchApi.preflightBatch(token, preflightInputs, signal);
      if (!live()) return;
      if (joint.status !== "available") {
        setBatchStatus("error");
        setBatchError("unknown");
        setAnnouncement("checkError");
        return;
      }

      const snapshotByTask = new Map(snapshot.map((item) => [item.taskId, item]));
      const resultByTask = new Map(joint.value.items.map((item) => [item.taskId, item]));
      const consistent =
        resultByTask.size === snapshot.length &&
        joint.value.items.every((item) => {
          const expected = snapshotByTask.get(item.taskId);
          if (!expected || expected.targetNodeId === null) return false;
          const hasBlockingIssue = item.issues.some((issue) => isRecoveryBatchBlockingIssue(issue.code));
          if (!item.blocked && hasBlockingIssue) return false;
          const dependency = item.issues.find((issue) => issue.code === "dependency_selected");
          if (dependency && (!dependency.taskId || !snapshotByTask.has(dependency.taskId))) return false;
          if (!item.blocked && item.targetNodeId !== expected.targetNodeId) return false;
          if (item.blocked && item.targetNodeId !== 0 && item.targetNodeId !== expected.targetNodeId) return false;
          const expectedDbNodeId = expected.databaseTarget?.targetNodeId;
          if (expectedDbNodeId !== undefined) {
            if (!item.blocked && item.databaseTargetNodeId !== expectedDbNodeId) return false;
            if (
              item.blocked &&
              item.databaseTargetNodeId !== undefined &&
              item.databaseTargetNodeId !== 0 &&
              item.databaseTargetNodeId !== expectedDbNodeId
            ) {
              return false;
            }
          } else if (item.databaseTargetNodeId !== undefined) {
            return false;
          }
          return true;
        });
      if (!consistent) {
        setBatchStatus("error");
        setBatchError("unknown");
        setAnnouncement("checkError");
        return;
      }

      const anyBlocked = joint.value.items.some((item) => item.blocked);
      setRows((current) => current.map((row) => {
        if (!inReview(row)) return row;
        const result = resultByTask.get(row.taskId) ?? null;
        return {
          ...row,
          checkStatus: result?.blocked ? "blocked" : row.checkStatus,
          batchResult: result,
          dependsOnTaskId: result?.issues.find((issue) => issue.code === "dependency_selected")?.taskId ?? row.dependsOnTaskId,
          taskRevision: result?.taskRevision || row.taskRevision,
        };
      }));

      setBatchStatus(anyBlocked ? "blocked" : "ready");
      setAnnouncement(anyBlocked ? "checkBlocked" : "checkReady");
    } catch (error) {
      if (!live()) return;
      setBatchStatus("error");
      setBatchError(classifyRecoveryBatchError(error));
      setAnnouncement("checkError");
    } finally {
      inFlightCheckRef.current = false;
      if (runControllerRef.current === controller) runControllerRef.current = null;
      if (live()) setChecking(false);
    }
  }, [authTransitioning, inReview, role, token, totpEnabled, updateRowState, userId]);

  const checkRowOutcome = useCallback(async (taskId: number) => {
    const row = rowsRef.current.find((item) => item.taskId === taskId);
    if (!row || !row.planId || !token || row.checkingOutcome) return;

    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const live = () => !controller.signal.aborted && generation === getAuthSessionGeneration();

    updateRowState(taskId, (current) => ({ ...current, checkingOutcome: true }));
    try {
      const product = await createGuidedRecoveryApi().getGuidedJob(token, row.planId, controller.signal);
      if (!live()) return;
      if (product.status === "available" && product.value.jobId !== null) {
        const cache = planCacheRef.current.get(taskId);
        if (cache?.receipt) forgetPlan(cache.receipt);
        planCacheRef.current.delete(taskId);
        updateRowState(taskId, (current) => ({
          ...current,
          execStatus: "accepted",
          jobId: product.value.jobId,
          checkingOutcome: false,
          noJobYet: false,
        }));
        setAnnouncement("outcomeConfirmed");
        return;
      }
      updateRowState(taskId, (current) => ({
        ...current,
        execStatus: "unknown",
        checkingOutcome: false,
        noJobYet: product.status === "available",
      }));
      setAnnouncement("outcomeStillUnknown");
    } catch {
      if (!live()) return;
      updateRowState(taskId, (current) => ({
        ...current,
        execStatus: "unknown",
        checkingOutcome: false,
        noJobYet: false,
      }));
      setAnnouncement("outcomeStillUnknown");
    }
  }, [token, updateRowState]);

  /**
   * Executes confirmed items strictly in dependency order:
   * - Cycles are strictly blocked (never fall back to original order).
   * - Upstream dependencies must reach terminal `succeeded` before downstream items dispatch.
   * - Same-node items wait for the previous job on that node to reach a terminal state.
   * - Unknown Start or unknown delivery outcome halts subsequent items on that target node.
   */
  const startBatch = useCallback(async (returnFocus?: HTMLElement) => {
    if (inFlightStartRef.current || inFlightCheckRef.current || token === null || role !== "admin" || batchStatus !== "ready") {
      return;
    }
    const orderResult = orderBatchRowsForExecution(rowsRef.current.filter(inReview));
    if (orderResult.status === "cycle") {
      setBatchStatus("cycle");
      setCycleTaskIds(orderResult.taskIds);
      setAnnouncement("cycleBlocked");
      return;
    }
    const snapshot = orderResult.ordered;
    const now = Date.now();
    if (
      snapshot.length === 0 ||
      snapshot.some((row) => !row.planId || !row.planRevision || !row.preflightId || !row.batchResult || row.batchResult.blocked ||
        isRowCheckExpired(row, now) || (row.databaseTarget && (row.preview.status !== "ready" || !row.preview.preview.applicationPorts)))
    ) {
      return;
    }

    const runtime = backupSensitiveRuntime(token, totpEnabled, authTransitioning);
    const denial = backupSensitiveBlock(runtime);
    if (denial) {
      setBatchStatus("error");
      setBatchError("forbidden");
      return;
    }

    let sensitiveGeneration: number;
    try {
      sensitiveGeneration = beginBackupSensitiveAction(runtime);
    } catch {
      setBatchStatus("error");
      setBatchError("forbidden");
      return;
    }

    const controller = new AbortController();
    runControllerRef.current = controller;
    inFlightStartRef.current = true;
    const { signal } = controller;
    const live = () => !signal.aborted && backupSensitiveCurrent(sensitiveGeneration);
    const guided = createGuidedRecoveryApi();

    setStarting(true);
    setStep("result");
    setAnnouncement("starting");

    const selectedIds = new Set(rowsRef.current.map((row) => row.taskId));
    const succeededTasks = new Set<number>();
    const blockedNodes = collectBlockedNodeIds(rowsRef.current);
    const lastJobByNode = new Map<number, PendingJobRef>();
    // Resuming a single row must not bypass the original X/Y target or dependency fences.
    for (const prior of rowsRef.current) {
      if (isRowDeliverySucceeded(prior)) succeededTasks.add(prior.taskId);
      const priorNodeIds = batchRowNodeIds(prior);
      if (priorNodeIds.length === 0) continue;
      if (
        !isRowOutcomeUnknown(prior) &&
        prior.execStatus === "accepted" &&
        prior.jobId &&
        !isRowDeliverySucceeded(prior) &&
        prior.deliveryPhase !== "failed"
      ) {
        assignJobToNodes(lastJobByNode, {
          taskId: prior.taskId,
          jobId: prior.jobId,
          nodeIds: priorNodeIds,
          databaseTarget: prior.databaseTarget,
        });
      }
    }
    let userCancelledStepUp = false;

    try {
      for (const row of snapshot) {
        if (!live()) return;
        const rowNodeIds = batchRowNodeIds(row);
        if (row.dependsOnTaskId !== undefined && selectedIds.has(row.dependsOnTaskId) && !succeededTasks.has(row.dependsOnTaskId)) {
          updateRowState(row.taskId, (current) => ({ ...current, execStatus: "blocked_dependency" }));
          continue;
        }
        if (rowIntersectsNodes(row, blockedNodes)) {
          updateRowState(row.taskId, (current) => ({ ...current, execStatus: "waiting_node" }));
          continue;
        }
        if (userCancelledStepUp) {
          updateRowState(row.taskId, (current) => ({ ...current, execStatus: "skipped" }));
          continue;
        }
        if (isRowCheckExpired(row, Date.now())) {
          updateRowState(row.taskId, (current) => ({ ...current, execStatus: "rejected", execError: "conflict" }));
          continue;
        }

        // Wait for every overlapping previous job across both X and optional Y nodes before dispatching.
        const overlappingJobs = new Map<string, PendingJobRef>();
        for (const nodeId of rowNodeIds) {
          const prev = lastJobByNode.get(nodeId);
          if (prev) overlappingJobs.set(prev.jobId, prev);
        }
        let blockedByOverlap = false;
        for (const prev of overlappingJobs.values()) {
          updateRowState(row.taskId, (current) => ({ ...current, execStatus: "waiting_job" }));
          const prevOutcome = await waitForJobTerminal(token, prev.jobId, prev.databaseTarget, signal, (snap) => {
            if (live()) setRowDeliveryState(prev.taskId, snap);
          });
          if (!live()) return;
          clearJobFromNodes(lastJobByNode, prev);
          if (prevOutcome === "unknown") {
            for (const nodeId of prev.nodeIds) blockedNodes.add(nodeId);
            blockedByOverlap = true;
            break;
          }
          if (prevOutcome === "succeeded") succeededTasks.add(prev.taskId);
        }
        if (blockedByOverlap) {
          updateRowState(row.taskId, (current) => ({ ...current, execStatus: "waiting_node" }));
          continue;
        }

        if (isRowCheckExpired(row, Date.now())) {
          updateRowState(row.taskId, (current) => ({ ...current, execStatus: "rejected", execError: "conflict" }));
          continue;
        }

        const isSplit = row.databaseTarget !== undefined;
        const isLegacyCluster = !isSplit && row.launchKind === "postgres_cluster";
        const startAfterRestore = isSplit ? true : isLegacyCluster ? false : row.finish !== "files";
        const management = isSplit ? "compose" : (!isLegacyCluster && row.finish !== "files" ? row.finish : undefined);
        const effectiveScope = isSplit
          ? "database"
          : isLegacyCluster
            ? (row.legacyClusterImport ? "cluster" : undefined)
            : (row.finish === "compose" && row.databaseScope !== null ? row.databaseScope : undefined);
        const intentInput: GuidedIntentInput = {
          planId: row.planId!,
          expectedPlanRevision: row.planRevision!,
          preflightId: row.preflightId!,
          destination: rowDestinationLeaf(row),
          startAfterRestore,
          ...(management !== undefined ? { management } : {}),
          ...(effectiveScope !== undefined ? { databaseScope: effectiveScope } : {}),
          idempotencyKey: newKey("guided-start"),
        };

        updateRowState(row.taskId, (current) => ({ ...current, execStatus: "verifying", execError: null }));

        let intent;
        try {
          intent = await guided.requestIntent(token, { ...intentInput, signal });
        } catch (error) {
          if (!live()) return;
          updateRowState(row.taskId, (current) => ({
            ...current,
            execStatus: "rejected",
            execError: classifyGuidedError(error),
          }));
          continue;
        }
        if (!live()) return;
        if (intent.status !== "available") {
          updateRowState(row.taskId, (current) => ({
            ...current,
            execStatus: "rejected",
            execError: "invalid_response",
          }));
          continue;
        }

        let proof: string;
        try {
          proof = await ensureStepUpProof(STEP_UP_ACTIONS.assetGuidedRecover, {
            intentDigest: intent.value.intentDigest,
            signal,
            ...(returnFocus ? { returnFocus } : {}),
          });
        } catch (error) {
          if (!live()) return;
          userCancelledStepUp = true;
          updateRowState(row.taskId, (current) => ({
            ...current,
            execStatus: "rejected",
            execError: backupSensitiveDenialFromError(error) ?? "verification_incomplete",
          }));
          continue;
        }
        if (!live()) return;

        if (isRowCheckExpired(row, Date.now())) {
          updateRowState(row.taskId, (current) => ({ ...current, execStatus: "rejected", execError: "conflict" }));
          continue;
        }

        updateRowState(row.taskId, (current) => ({ ...current, execStatus: "starting" }));
        const cache = planCacheRef.current.get(row.taskId);
        let receipt: RecoveryProduct<GuidedStartReceipt> | null = null;
        let startError: unknown = null;
        try {
          // Unsignalled on purpose: once sent, keep the Start outcome readable.
          receipt = await guided.start(token, { ...intentInput, proof });
        } catch (error) {
          startError = error;
        }

        if (receipt?.status !== "available" && startError !== null && startDefinitelyRejected(startError)) {
          if (live()) {
            updateRowState(row.taskId, (current) => ({
              ...current,
              execStatus: "rejected",
              execError: classifyGuidedError(startError),
            }));
          }
          continue;
        }

        if (!backupSensitiveCurrent(sensitiveGeneration)) return;

        let acceptedJobId: string | null = null;
        if (receipt?.status === "available") {
          acceptedJobId = receipt.value.jobId;
        } else {
          for (const nodeId of rowNodeIds) blockedNodes.add(nodeId);
          try {
            const lookup = await guided.getGuidedJob(token, row.planId!, signal);
            if (!live()) return;
            if (lookup.status === "available" && lookup.value.jobId !== null) {
              acceptedJobId = lookup.value.jobId;
              for (const nodeId of rowNodeIds) blockedNodes.delete(nodeId);
            } else {
              updateRowState(row.taskId, (current) => ({
                ...current,
                execStatus: "unknown",
                noJobYet: lookup.status === "available",
              }));
            }
          } catch {
            if (!live()) return;
            updateRowState(row.taskId, (current) => ({
              ...current,
              execStatus: "unknown",
              noJobYet: false,
            }));
          }
        }

        if (acceptedJobId === null) continue;

        if (cache?.receipt) forgetPlan(cache.receipt);
        planCacheRef.current.delete(row.taskId);
        updateRowState(row.taskId, (current) => ({
          ...current,
          execStatus: "accepted",
          jobId: acceptedJobId,
        }));
        const acceptedRef: PendingJobRef = {
          taskId: row.taskId,
          jobId: acceptedJobId,
          nodeIds: rowNodeIds,
          databaseTarget: row.databaseTarget,
        };
        assignJobToNodes(lastJobByNode, acceptedRef);

        // A shared target is checked only when the next item on that target is about to run.
        if (snapshot.some((other) => other.dependsOnTaskId === row.taskId)) {
          const outcome = await waitForJobTerminal(token, acceptedJobId, row.databaseTarget, signal, (snap) => {
            if (live()) setRowDeliveryState(row.taskId, snap);
          });
          if (!live()) return;
          clearJobFromNodes(lastJobByNode, acceptedRef);
          if (outcome === "succeeded") {
            succeededTasks.add(row.taskId);
          } else if (outcome === "unknown") {
            for (const nodeId of rowNodeIds) blockedNodes.add(nodeId);
          }
        }
      }
      if (live()) setAnnouncement("startDone");
    } finally {
      inFlightStartRef.current = false;
      if (runControllerRef.current === controller) runControllerRef.current = null;
      if (live()) setStarting(false);
    }
  }, [authTransitioning, batchStatus, ensureStepUpProof, inReview, role, setRowDeliveryState, token, totpEnabled, updateRowState]);

  /**
   * Explicit follow-up backup mutation. Default `restore_only` NEVER sends a request.
   * Requires phase === "succeeded", filesPublished === true, finishedAt !== null, and taskRevision.
   */
  const submitFollowup = useCallback(async (taskId: number, action: RecoveryFollowupAction) => {
    if (action === "restore_only" || token === null || role !== "admin") return;
    const row = rowsRef.current.find((item) => item.taskId === taskId);
    if (
      !row ||
      (row.databaseTarget !== undefined && action === "create") ||
      !isRowFollowupEligible(row) ||
      row.followupStatus === "submitting" ||
      row.followupStatus === "checking" ||
      row.followupStatus === "confirmed" ||
      row.followupStatus === "unconfirmed" ||
      row.followupStatus === "conflict"
    ) {
      return;
    }

    const generation = getAuthSessionGeneration();
    const live = () => generation === getAuthSessionGeneration();
    updateRowState(taskId, (current) => ({
      ...current,
      followupChoice: action,
      followupStatus: "submitting",
      followupError: null,
    }));

    try {
      const product = await createRecoveryBatchApi().submitFollowup(token, row.jobId!, {
        action,
        expectedTaskRevision: row.taskRevision,
      });
      if (!live()) return;
      if (product.status === "available") {
        const schedulePending = product.value.action === "migrate" && product.value.schedulePending === true;
        if (product.value.action === "unconfirmed" || schedulePending) {
          updateRowState(taskId, (current) => ({
            ...current,
            followupStatus: "unconfirmed",
            followupResult: product.value,
            followupError: null,
          }));
          setAnnouncement("followupUnconfirmed");
        } else {
          updateRowState(taskId, (current) => ({
            ...current,
            followupStatus: "confirmed",
            followupResult: product.value,
            followupError: null,
          }));
          setAnnouncement("followupConfirmed");
        }
      } else {
        updateRowState(taskId, (current) => ({
          ...current,
          followupStatus: "unconfirmed",
          followupError: "unknown",
        }));
        setAnnouncement("followupUnconfirmed");
      }
    } catch (error) {
      if (!live()) return;
      const kind = classifyRecoveryBatchError(error);
      if (kind === "conflict" || kind === "scope_unverified") {
        updateRowState(taskId, (current) => ({
          ...current,
          followupStatus: "conflict",
          followupError: kind,
        }));
        setAnnouncement("followupConflict");
      } else if (kind === "unknown" || kind === "unavailable") {
        updateRowState(taskId, (current) => ({
          ...current,
          followupStatus: "unconfirmed",
          followupError: kind,
        }));
        setAnnouncement("followupUnconfirmed");
      } else {
        updateRowState(taskId, (current) => ({
          ...current,
          followupStatus: "error",
          followupError: kind,
        }));
      }
    }
  }, [role, token, updateRowState]);

  /** Read-only GET /recovery-jobs/:id/followup reconciliation. Never resends POST. */
  const checkFollowup = useCallback(async (taskId: number) => {
    const row = rowsRef.current.find((item) => item.taskId === taskId);
    if (
      !row ||
      !row.jobId ||
      !token ||
      role !== "admin" ||
      row.followupStatus === "checking" ||
      row.followupStatus === "submitting"
    ) {
      return;
    }

    const generation = getAuthSessionGeneration();
    const live = () => generation === getAuthSessionGeneration();
    updateRowState(taskId, (current) => ({ ...current, followupStatus: "checking", followupError: null }));
    try {
      const product = await createRecoveryBatchApi().getFollowup(token, row.jobId);
      if (!live()) return;
      if (product.status === "available") {
        const schedulePending = product.value.action === "migrate" && product.value.schedulePending === true;
        if (product.value.action !== "unconfirmed" && !schedulePending) {
          updateRowState(taskId, (current) => ({
            ...current,
            followupStatus: "confirmed",
            followupResult: product.value,
            followupError: null,
          }));
          setAnnouncement("followupConfirmed");
          return;
        }
        updateRowState(taskId, (current) => ({
          ...current,
          followupStatus: "unconfirmed",
          followupResult: product.value,
          followupError: null,
        }));
        setAnnouncement("followupUnconfirmed");
        return;
      }
      updateRowState(taskId, (current) => ({
        ...current,
        followupStatus: "unconfirmed",
        followupResult: current.followupResult,
        followupError: "unknown",
      }));
      setAnnouncement("followupUnconfirmed");
    } catch (error) {
      if (!live()) return;
      updateRowState(taskId, (current) => ({
        ...current,
        followupStatus: "unconfirmed",
        followupResult: current.followupResult,
        followupError: classifyRecoveryBatchError(error),
      }));
      setAnnouncement("followupUnconfirmed");
    }
  }, [role, token, updateRowState]);

  const activeRows = step === "result" ? rows : rows.filter(inReview);
  const liveOrder = orderBatchRowsForExecution(activeRows);
  const hasCycle = liveOrder.status === "cycle";
  const anyExpired = activeRows.some((row) => row.planId !== null && expiredPlanIds.has(row.planId));

  const canCheck =
    !checking &&
    !starting &&
    !hasCycle &&
    activeRows.length > 0 &&
    activeRows.length <= RECOVERY_BATCH_MAX_ITEMS &&
    activeRows.every((row) => row.checkStatus !== "planning_unknown" && isRowTargetValid(row));

  const canProceedToConfirm =
    !checking &&
    !starting &&
    !hasCycle &&
    !anyExpired &&
    previewBlockedIds.size === 0 &&
    batchStatus === "ready" &&
    activeRows.length > 0 &&
    activeRows.every((row) =>
      row.checkStatus === "ready" &&
      row.batchResult !== null &&
      !row.batchResult.blocked &&
      (row.databaseTarget === undefined ||
        (row.startAfterRestore && row.finish === "compose" && row.databaseScope === "database" &&
          row.preview.status === "ready" && row.preview.preview.applicationPorts !== undefined)),
    );

  return {
    step,
    setStep,
    rows: activeRows,
    resumeId,
    resumeRow,
    returnToResults,
    batchStatus,
    batchError,
    cycleTaskIds: liveOrder.status === "cycle" ? liveOrder.taskIds : cycleTaskIds,
    previewBlockedIds,
    anyExpired,
    checking,
    starting,
    canCheck,
    canProceedToConfirm,
    announcement,
    addTask,
    removeTask,
    updateRow,
    setFinish,
    setDatabaseScope,
    setLegacyClusterImport,
    setFollowupChoice,
    setRowDeliveryState,
    retireRowPlan,
    runChecks,
    startBatch,
    checkRowOutcome,
    submitFollowup,
    checkFollowup,
  };
}
