import { useSyncExternalStore } from "react";

import { ApiError, RECOVERY_PLAN_REQUESTS_KEY, subscribeAuthSessionGeneration } from "@/lib/api/core";
import { sameDatabaseTarget, type RecoveryDatabaseTarget, type RecoveryPlan } from "@/lib/api/backup-recovery-api";
import { isGuidedAbsoluteDestination } from "@/lib/api/guided-destination";
import { validGuidedSource, type GuidedRecoverySource } from "./guided-recovery-model";

// Never spread a form or an API input into storage. In particular no target, token,
// path, proof, grant or display label belongs to a request handle.
export interface PlanRequest extends GuidedRecoverySource {
  owner: number;
  kind: "guided" | "controlled";
  key: string;
  expires: number;
  direct: boolean;
  split?: true;
  cancelPlanId?: string;
  splitRefusedPlanId?: string;
  splitRefusedRevision?: string;
}

const lifetime = 30 * 60 * 1000;
const listeners = new Set<() => void>();
function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

const fields = new Set([
  "owner", "kind", "key", "expires", "direct", "split", "repositoryId",
  "recoveryPointId", "catalogGenerationId", "entryIds", "cancelPlanId",
  "splitRefusedPlanId", "splitRefusedRevision",
]);
function validHandle(item: PlanRequest, now: number) {
  const hasRefusedPlan = item?.splitRefusedPlanId !== undefined;
  const hasRefusedRevision = item?.splitRefusedRevision !== undefined;
  const validSplitRefusal = (!hasRefusedPlan && !hasRefusedRevision) || (
    hasRefusedPlan && hasRefusedRevision && item.split === true &&
    typeof item.splitRefusedPlanId === "string" && /^[0-9a-f]{32}$/.test(item.splitRefusedPlanId) &&
    typeof item.splitRefusedRevision === "string" && /^[1-9][0-9]*$/.test(item.splitRefusedRevision)
  );
  return item && Object.keys(item).every((key) => fields.has(key)) && Number.isSafeInteger(item.owner) && item.owner > 0 &&
    (item.kind === "controlled" || item.kind === "guided") && typeof item.direct === "boolean" &&
    (item.split === undefined || (item.split === true && item.direct && item.kind === "guided" && item.entryIds === undefined)) &&
    (item.cancelPlanId === undefined || (item.kind === "guided" && typeof item.cancelPlanId === "string" && /^[0-9a-f]{32}$/.test(item.cancelPlanId))) &&
    validSplitRefusal &&
    typeof item.key === "string" && /^[A-Za-z0-9_.~-]{16,256}$/.test(item.key) &&
    Number.isSafeInteger(item.expires) && item.expires > now && item.expires <= now + lifetime &&
    (item.entryIds === undefined || Array.isArray(item.entryIds)) && validGuidedSource(item);
}

function readRequests(): PlanRequest[] {
  try {
    const raw: unknown = JSON.parse(sessionStorage.getItem(RECOVERY_PLAN_REQUESTS_KEY) ?? "[]");
    const now = Date.now();
    if (!Array.isArray(raw)) return [];
    const live = raw.filter((item) => validHandle(item, now));
    if (live.length !== raw.length) sessionStorage.setItem(RECOVERY_PLAN_REQUESTS_KEY, JSON.stringify(live));
    return live;
  } catch {
    return [];
  }
}

let requests = readRequests();
let expiryTimer: ReturnType<typeof setTimeout> | undefined;
function scheduleExpiry() {
  clearTimeout(expiryTimer);
  if (requests.length === 0) return;
  const expires = Math.min(...requests.map((item) => item.expires));
  expiryTimer = setTimeout(() => publish(requests.filter((item) => item.expires > Date.now())), Math.max(0, expires - Date.now()));
}
scheduleExpiry();
function publish(next: PlanRequest[]) {
  requests = next;
  scheduleExpiry();
  try {
    if (next.length) sessionStorage.setItem(RECOVERY_PLAN_REQUESTS_KEY, JSON.stringify(next));
    else sessionStorage.removeItem(RECOVERY_PLAN_REQUESTS_KEY);
  } catch {
    // Keep the live tab usable even if browser storage is blocked or full.
  }
  for (const listener of listeners) listener();
}
subscribeAuthSessionGeneration(() => publish([]));

export function pendingPlan(owner: number, kind: PlanRequest["kind"], pointId: string) {
  return requests.find((r) => r.owner === owner && r.kind === kind && r.recoveryPointId === pointId && r.expires > Date.now());
}

// The server resolves the original key after reload. Only the target kind survives in storage.
const pendingDatabaseTargets = new WeakMap<PlanRequest, RecoveryDatabaseTarget>();
const pendingApplicationPaths = new WeakMap<PlanRequest, string>();

export function matchesPlanTargets(item: PlanRequest, plan: RecoveryPlan) {
  const expected = pendingDatabaseTargets.get(item);
  const expectedApplicationPath = pendingApplicationPaths.get(item);
  const isSplit = plan.databaseTarget !== undefined;
  return (item.split === true) === isSplit &&
    (!isSplit || isGuidedAbsoluteDestination(plan.absoluteDestination)) &&
    (expected === undefined || sameDatabaseTarget(expected, plan.databaseTarget)) &&
    (expectedApplicationPath === undefined || plan.absoluteDestination === expectedApplicationPath);
}

export function rememberPlan(owner: number, kind: PlanRequest["kind"], key: string, source: GuidedRecoverySource, direct = false,
  databaseTarget?: RecoveryDatabaseTarget, applicationAbsoluteDestination?: string) {
  const now = Date.now();
  const item: PlanRequest = { owner, kind, key, expires: now + lifetime, direct,
    repositoryId: source.repositoryId, recoveryPointId: source.recoveryPointId,
    catalogGenerationId: source.catalogGenerationId, entryIds: source.entryIds };
  if (databaseTarget !== undefined) {
    item.split = true;
    pendingDatabaseTargets.set(item, databaseTarget);
    if (isGuidedAbsoluteDestination(applicationAbsoluteDestination)) {
      pendingApplicationPaths.set(item, applicationAbsoluteDestination);
    }
  }
  if (validHandle(item, now)) publish([...requests.filter((r) => r.expires > now), item]);
  return item;
}

export function matchesSplitRefusal(item: PlanRequest, plan: RecoveryPlan): boolean {
  return item.splitRefusedPlanId === plan.id && item.splitRefusedRevision === plan.revision;
}

// Record the explicitly refused revision before the read-only job lookup, which can fail or be interrupted.
export function markSplitRefused(item: PlanRequest, planId: string, planRevision: string): boolean {
  if (item.kind !== "guided" || item.split !== true ||
    !/^[0-9a-f]{32}$/.test(planId) || !/^[1-9][0-9]*$/.test(planRevision) ||
    pendingPlan(item.owner, item.kind, item.recoveryPointId) !== item) return false;
  const previousPlanId = item.splitRefusedPlanId;
  const previousRevision = item.splitRefusedRevision;
  item.splitRefusedPlanId = planId;
  item.splitRefusedRevision = planRevision;
  try {
    sessionStorage.setItem(RECOVERY_PLAN_REQUESTS_KEY, JSON.stringify(requests));
    for (const listener of listeners) listener();
    return true;
  } catch {
    if (previousPlanId === undefined) delete item.splitRefusedPlanId;
    else item.splitRefusedPlanId = previousPlanId;
    if (previousRevision === undefined) delete item.splitRefusedRevision;
    else item.splitRefusedRevision = previousRevision;
    return false;
  }
}

// The captured plan is only retained in this document. Neither the snapshot nor
// the cooldown changes the stored request schema or its original expiry.
interface CancellationRefusal {
  plan: RecoveryPlan;
  seconds: number;
}
const refusals = new WeakMap<PlanRequest, CancellationRefusal>();

export function useCancellationRefusal(item?: PlanRequest) {
  return useSyncExternalStore(subscribe, () => item && refusals.get(item));
}

// Only a new explicit click on the originally reviewed plan consumes a refusal.
// Remounting a receipt must not restart the check or rebase its revision.
export function canCheckCancellation(item: PlanRequest, plan?: RecoveryPlan): boolean {
  const refusal = refusals.get(item);
  if (!refusal) return true;
  if (refusal.seconds || refusal.plan.id !== plan?.id || refusal.plan.revision !== plan.revision ||
    refusal.plan.targetNodeId !== plan.targetNodeId || refusal.plan.targetRootId !== plan.targetRootId ||
    !sameDatabaseTarget(refusal.plan.databaseTarget, plan.databaseTarget)) return false;
  refusals.delete(item);
  for (const listener of listeners) listener();
  return true;
}

export function releaseRejectedCancellation(item: PlanRequest, plan: RecoveryPlan, error: unknown): boolean {
  if (!(error instanceof ApiError) || !error.middlewareRateLimit || !error.retryAfter ||
    item.cancelPlanId !== plan.id || pendingPlan(item.owner, "guided", item.recoveryPointId) !== item) return false;
  delete item.cancelPlanId;
  try {
    sessionStorage.setItem(RECOVERY_PLAN_REQUESTS_KEY, JSON.stringify(requests));
  } catch {
    item.cancelPlanId = plan.id;
    return false;
  }
  const refusal = { plan, seconds: error.retryAfter };
  refusals.set(item, refusal);
  for (const listener of listeners) listener();
  setTimeout(() => {
    if (refusals.get(item) !== refusal || pendingPlan(item.owner, "guided", item.recoveryPointId) !== item) return;
    refusals.set(item, { plan, seconds: 0 });
    for (const listener of listeners) listener();
  }, Math.min(error.retryAfter * 1000, item.expires - Date.now()));
  return true;
}

// Keep the exact request object used by in-flight identity guards. Persist before
// dispatch so a reload cannot restore an earlier, still cancelable receipt.
export function beginPlanCancellation(item: PlanRequest, planId: string): boolean {
  if (item.kind !== "guided" || item.cancelPlanId || refusals.get(item)?.seconds ||
    pendingPlan(item.owner, item.kind, item.recoveryPointId) !== item) return false;
  item.cancelPlanId = planId;
  try {
    sessionStorage.setItem(RECOVERY_PLAN_REQUESTS_KEY, JSON.stringify(requests));
    return true;
  } catch {
    delete item.cancelPlanId;
    return false;
  }
}

export function forgetPlan(item: PlanRequest) {
  if (requests.includes(item)) publish(requests.filter((r) => r !== item));
}

export function usePendingPlan(owner: number, kind: PlanRequest["kind"], pointId: string) {
  return useSyncExternalStore(subscribe, () => pendingPlan(owner, kind, pointId));
}

export function planCreationUncertain(error: unknown) {
  if (!(error instanceof ApiError)) return true;
  const status = error.httpStatus ?? error.status;
  return status < 400 || status === 408 || status >= 500;
}
