import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router-dom";

import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useAuth } from "@/context/auth-context.hooks";
import type { RecoveryPlan } from "@/lib/api/backup-recovery-api";
import { getAuthSessionGeneration } from "@/lib/api/core";
import { readReceipt, type Receipt } from "./plan-receipt-read";
import { defaultBackupAssetsRouteState, serializeBackupAssetsRoute } from "./backup-assets-route-state";
import { canCheckCancellation, forgetPlan, matchesSplitRefusal, pendingPlan, useCancellationRefusal, usePendingPlan, type PlanRequest } from "./recovery-plan-requests";

export interface GuidedResume {
  request: PlanRequest;
  plan: RecoveryPlan;
}

export function PlanReceipt({ item, onResume, onRetired }: {
  item: PlanRequest;
  onResume?: (resume: GuidedResume) => void;
  onRetired?: () => void;
}) {
  const { token, userId, role, authTransitioning } = useAuth();
  const { t } = useTranslation();
  const navigate = useNavigate();
  const generation = getAuthSessionGeneration();
  const binding = JSON.stringify([item.key, generation, token]);
  const active = usePendingPlan(item.owner, item.kind, item.recoveryPointId) === item;
  const refusal = useCancellationRefusal(item);
  const allowed = Boolean(active && token && !authTransitioning && role === "admin" && userId === item.owner);
  const [result, setResult] = useState<{ binding: string; receipt: Receipt | null; retry?: RecoveryPlan }>();
  const run = useRef<((retire?: RecoveryPlan) => void) | null>(null);
  useEffect(() => {
    if (!allowed || !token) return;
    const controller = new AbortController();
    const { signal } = controller;
    const live = () => !signal.aborted && generation === getAuthSessionGeneration() &&
      pendingPlan(item.owner, item.kind, item.recoveryPointId) === item;
    let busy = false;
    run.current = async (retire) => {
      if (!live() || busy || !canCheckCancellation(item, retire)) return;
      busy = true;
      setResult(undefined);
      let receipt: Receipt | null = null;
      try {
        receipt = await readReceipt(token, item, signal, live, retire);
      } catch {
        // Absence, loss of permission and a read racing commit cannot prove rejection.
      }
      busy = false;
      if (live()) setResult({ binding, receipt, retry: !receipt && !item.cancelPlanId ? retire : undefined });
    };
    run.current();
    return () => { run.current = null; controller.abort(); };
  }, [allowed, binding, generation, item, token]);
  if (!active) return <InlineAlert tone="warning">{t("backupAssets.recovery.receipt.gone")}</InlineAlert>;
  if (!allowed) return null;
  if (refusal) return <div className="grid gap-2">
    <InlineAlert tone="warning">{refusal.seconds
      ? t("backupAssets.recovery.receipt.retireLimited", { seconds: refusal.seconds })
      : t("backupAssets.recovery.receipt.retireRetry")}</InlineAlert>
    <Button type="button" variant="outline" disabled={Boolean(refusal.seconds)} onClick={() => run.current?.(refusal.plan)}>
      {t("backupAssets.recovery.replan.retire")}
    </Button>
  </div>;
  const receipt = result?.binding === binding ? result.receipt : undefined;
  const retry = result?.binding === binding ? result.retry : undefined;
  if (receipt?.status === "retired") {
    return <InlineAlert tone="info">
      {t("backupAssets.recovery.receipt.retired")}
      <Button type="button" variant="outline" onClick={() => { forgetPlan(item); onRetired?.(); }}>{t("common.close")}</Button>
    </InlineAlert>;
  }
  const resume = () => {
    if (!receipt || generation !== getAuthSessionGeneration() || pendingPlan(item.owner, item.kind, item.recoveryPointId) !== item) return;
    if (receipt.status === "resume") {
      if (item.cancelPlanId) return;
      onResume?.({ request: item, plan: receipt.plan });
      return;
    }
    if (receipt.status !== "controlled" && receipt.status !== "job") return;
    navigate(serializeBackupAssetsRoute({ ...defaultBackupAssetsRouteState("recovery"),
      recoveryPointId: item.recoveryPointId, planId: receipt.plan.id,
      ...(receipt.status === "job" ? { guided: true as const, jobId: receipt.jobId } : {}),
    }));
    forgetPlan(item);
  };
  const splitRefused = receipt?.status === "resume" && matchesSplitRefusal(item, receipt.plan);
  const stopped = receipt?.status === "expired" || receipt?.status === "blocked" || splitRefused;
  // A draft plan can only go on where its restore form can open; elsewhere it can still be looked up or dropped.
  const continuable = !splitRefused && (receipt?.status !== "resume" || onResume !== undefined);
  return (
    <div className="grid min-w-0 gap-2">
      <InlineAlert
        className="[overflow-wrap:anywhere]"
        tone={receipt && !stopped ? "info" : splitRefused ? "critical" : "warning"}
        title={splitRefused ? t("backupAssets.guided.split.rejectedTitle") : undefined}
      >
        {receipt === undefined ? t("backupAssets.recovery.receipt.checking") : receipt === null
          ? t(retry ? "backupAssets.recovery.receipt.retireNotSent" : item.cancelPlanId
            ? "backupAssets.recovery.receipt.retireUnknown" : "backupAssets.recovery.planningUnknown.body")
          : splitRefused ? t("backupAssets.guided.split.rejectedBody")
          : stopped ? t(receipt.status === "blocked" ? "backupAssets.recovery.receipt.blocked" : "backupAssets.recovery.receipt.expired")
          : t("backupAssets.recovery.receipt.found", { id: receipt.plan.id })}
      </InlineAlert>
      {!stopped && !retry && continuable ? <Button type="button" variant="outline" disabled={receipt === undefined}
        onClick={receipt ? resume : () => run.current?.()}>
        {receipt ? t("backupAssets.recovery.receipt.continue") : t("backupAssets.recovery.receipt.check")}
      </Button> : null}
      {retry || (receipt && (stopped || receipt.status === "resume")) ? <div className="grid gap-1">
        <p className="text-xs text-muted-foreground">{t("backupAssets.recovery.receipt.retireHint")}</p>
        <Button type="button" variant="outline" onClick={() => run.current?.(retry ?? receipt?.plan)}>
          {t("backupAssets.recovery.replan.retire")}
        </Button>
      </div> : null}
    </div>
  );
}
