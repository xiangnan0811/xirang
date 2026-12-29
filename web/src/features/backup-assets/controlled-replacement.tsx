import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router-dom";

import { Button } from "@/components/ui/button";
import { useAuth } from "@/context/auth-context.hooks";
import { createBackupRecoveryApi } from "@/lib/api/backup-recovery-api";
import { getAuthSessionGeneration } from "@/lib/api/core";
import type { AssetRef } from "@/types/domain";

import { defaultBackupAssetsRouteState, serializeBackupAssetsRoute } from "./backup-assets-route-state";
import { RecoveryPlanWizard } from "./recovery-plan-wizard";
import { PlanReceipt } from "./plan-receipt";
import { usePendingPlan } from "./recovery-plan-requests";
import { useBackupRecovery, type RecoveryTargetDraft } from "./use-backup-recovery";

interface Props {
  planId: string;
  pointId: string;
  repositoryId: string;
  generationId: string;
  selection: ReadonlyMap<string, AssetRef>;
}

// History holds only a hint. Read the target and conflict policy from the owner's retired plan.
export default function ControlledReplacement({ planId, pointId, repositoryId, generationId, selection }: Props) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { token, role, userId, authTransitioning, totpEnabled, ensureStepUpProof } = useAuth();
  const [target, setTarget] = useState<RecoveryTargetDraft | null>(null);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [open, setOpen] = useState(false);
  const pending = usePendingPlan(Number(userId), "controlled", pointId);
  const recovery = useBackupRecovery({
    token, role, sessionKey: String(userId), authTransitioning, totpEnabled, ensureStepUpProof,
    onRouteChange: ({ planId: next, jobId }, options) => navigate(serializeBackupAssetsRoute({
      ...defaultBackupAssetsRouteState("recovery"), recoveryPointId: pointId,
      planId: next ?? undefined, jobId: jobId ?? undefined,
    }), options),
  });

  useEffect(() => {
    if (!token || role !== "admin" || authTransitioning) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const api = createBackupRecoveryApi();
    void Promise.all([
      api.getPlan(token, planId, controller.signal),
      api.getControlledJob(token, planId, controller.signal),
    ]).then(([plan, lookup]) => {
      if (controller.signal.aborted || generation !== getAuthSessionGeneration()) return;
      if (plan.status !== "available" || plan.value.id !== planId || plan.value.repositoryId !== repositoryId ||
          plan.value.recoveryPointId !== pointId || !["expired", "superseded", "canceled"].includes(plan.value.state) ||
          lookup.status !== "available" || lookup.value.jobId !== null) {
        setFailed(true);
        return;
      }
      const { targetMode, targetNodeId, targetRootId, conflictPolicy } = plan.value;
      setTarget({ targetMode, targetNodeId, targetRootId, conflictPolicy });
    }).catch(() => {
      if (!controller.signal.aborted && generation === getAuthSessionGeneration()) setFailed(true);
    });
    return () => controller.abort();
  }, [attempt, authTransitioning, planId, pointId, repositoryId, role, token]);

  if (pending && recovery.state.phase === "closed") return <PlanReceipt item={pending} />;
  const eligible = selection.size > 0 && selection.size <= 10_000 &&
    [...selection.values()].every((ref) => ref.recoveryPointId === pointId);
  return (
    <div className="flex max-w-md flex-wrap items-center gap-2">
      <p role="status" className="min-w-0 w-full text-xs">
        {t(failed ? "backupAssets.recovery.replan.unavailable" : "backupAssets.recovery.replan.choose")}
      </p>
      {failed ? (
        <Button variant="outline" onClick={() => { setFailed(false); setAttempt((value) => value + 1); }}>{t("common.retry")}</Button>
      ) : (
        <Button disabled={recovery.state.phase === "closed" && (!eligible || !target)} onClick={() => {
          if (recovery.state.phase === "closed") {
            if (!target || !eligible) return;
            recovery.open([...selection.values()], { repositoryId, catalogGenerationId: generationId }, target);
          }
          setOpen(true);
        }}>{t(recovery.state.phase === "closed" ? "backupAssets.recovery.replan.review" : "backupAssets.recovery.replan.viewRequest")}</Button>
      )}
      {open && recovery.state.phase !== "closed" ? (
        <RecoveryPlanWizard open recovery={recovery} authRole={role} onOpenChange={setOpen} />
      ) : null}
    </div>
  );
}
