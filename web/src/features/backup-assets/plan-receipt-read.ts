import { createBackupRecoveryApi, lookupRecoveryPlan, sameDatabaseTarget, type RecoveryPlan } from "@/lib/api/backup-recovery-api";
import { createGuidedRecoveryApi, readGuidedPreflight } from "@/lib/api/guided-recovery-api";
import { beginPlanCancellation, matchesPlanTargets, releaseRejectedCancellation, type PlanRequest } from "./recovery-plan-requests";

export type Receipt = { plan: RecoveryPlan; status: "controlled" | "resume" | "blocked" | "expired" | "retired" }
  | { plan: RecoveryPlan; status: "job"; jobId: string };

export async function readReceipt(token: string, item: PlanRequest, signal: AbortSignal, live: () => boolean,
  retire?: RecoveryPlan): Promise<Receipt | null> {
  const id = await lookupRecoveryPlan(token, item.kind, item.recoveryPointId, item.key, signal);
  if (!id || !live() || (retire && retire.id !== id)) return null;
  return reconcilePlanReceipt(token, item, id, signal, live, retire);
}

// A review already has the exact plan handle. A read after an uncertain cancellation
// must not repeat it, even if the service still reports the old revision.
export async function reconcilePlanReceipt(token: string, item: PlanRequest, id: string,
  signal: AbortSignal, live: () => boolean, retire?: RecoveryPlan): Promise<Receipt | null> {
  if ((retire && retire.id !== id) || (item.cancelPlanId && item.cancelPlanId !== id) ||
    (item.splitRefusedPlanId && item.splitRefusedPlanId !== id)) return null;
  const api = createBackupRecoveryApi();
  // Cancellation can race Start or lose its response. Only the subsequent reads
  // decide what happened. A second iteration can never issue another mutation.
  for (let pass = 0; pass < 2; pass++) {
    const read = await api.getPlan(token, id, signal);
    if (!live() || read.status !== "available") return null;
    const plan = read.value;
    if (plan.id !== id || plan.recoveryPointId !== item.recoveryPointId || plan.repositoryId !== item.repositoryId) return null;
    if (!matchesPlanTargets(item, plan) ||
      (retire && (!sameDatabaseTarget(retire.databaseTarget, plan.databaseTarget) ||
        retire.absoluteDestination !== plan.absoluteDestination))) return null;
    if (item.kind === "controlled") return { plan, status: "controlled" };
    if (plan.targetMode !== "isolated" || plan.conflictPolicy !== "fail_on_conflict" ||
      (retire && (plan.targetNodeId !== retire.targetNodeId || plan.targetRootId !== retire.targetRootId))) return null;
    const job = await createGuidedRecoveryApi().getGuidedJob(token, id, signal);
    if (!live() || job.status !== "available") return null;
    if (job.value.jobId) return { plan, status: "job", jobId: job.value.jobId };
    if (["expired", "canceled", "superseded"].includes(plan.state)) return { plan, status: "retired" };
    if (item.splitRefusedRevision && item.splitRefusedRevision !== plan.revision) return null;
    if (plan.state !== "draft" && plan.state !== "preflight_ready") return null;
    if (item.cancelPlanId) return null;
    if (retire && pass === 0) {
      if (plan.revision !== retire.revision || plan.state !== retire.state || !beginPlanCancellation(item, id)) return null;
      try {
        // Once dispatched, closing the modal must not discard a definitive refusal.
        // Follow-up reads and UI effects still require the original live operation.
        await api.cancelPlan(token, { planId: id, expectedRevision: plan.revision });
      } catch (error) {
        if (releaseRejectedCancellation(item, plan, error)) return null;
        // Any other response can follow a committed cancellation. Read only.
      }
      if (!live()) return null;
      continue;
    }
    if (retire) return null;
    const check = await readGuidedPreflight(token, plan, signal);
    if (!check) return null;
    return { plan, status: check.status === "expired" || check.status === "blocked" ? check.status : "resume" };
  }
  return null;
}
