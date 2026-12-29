import { useEffect, useId, useRef, useState } from "react";
import { ShieldAlert, X } from "lucide-react";
import { Link } from "react-router-dom";
import { useTranslation } from "react-i18next";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/confirm-dialog";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { Stepper } from "@/components/ui/stepper";
import type {
  RecoveryConflictPolicy,
  RecoverySecurityFindingCategory,
  RecoveryTargetMode,
} from "@/lib/api/backup-recovery-api";
import type { AuthRole } from "@/context/auth-context.shared";
import { useAuth } from "@/context/auth-context.hooks";
import { usePendingPlan } from "./recovery-plan-requests";

import { PlanReceipt } from "./plan-receipt";
import { RecoveryImpactPanel } from "./recovery-impact-panel";
import { RecoveryJobPanel } from "./recovery-job-panel";
import type { RecoveryTargetDraft, useBackupRecovery } from "./use-backup-recovery";
import { useRecoveryTargetOptions } from "./use-recovery-target-options";
import { backupStepUpErrorKey } from "./backup-sensitive-runtime";
import { ContentTransportGuidance } from "./content-transport-guidance";
import { backupAssetsRecoveryPointHref } from "./backup-assets-route-state";

type BackupRecoveryController = ReturnType<typeof useBackupRecovery>;

export interface RecoveryPlanWizardProps {
  open: boolean;
  recovery: BackupRecoveryController;
  authRole?: AuthRole | null;
  preserveOnClose?: boolean;
  onOpenChange: (open: boolean) => void;
}

const PHASE_STEP: Record<string, number> = {
  closed: 0,
  target: 0,
  creating: 0,
  planning_unknown: 0,
  preflighting: 1,
  preflight_blocked: 1,
  plan_stale: 1,
  replan_ready: 0,
  submission_unknown: 4,
  authority_unknown: 3,
  security: 2,
  impact: 3,
  authorizing_write: 3,
  executing: 4,
  progress: 4,
  delete_authorization: 5,
  verification: 6,
  result: 6,
  unavailable: 6,
  error: 6,
};

function announcement(value: string | null, t: (key: string) => string): string {
  if (value === null) return "";
  if (value.startsWith("job:")) return t(`backupAssets.recovery.job.outcome.${value.slice(4)}`);
  return t(`backupAssets.recovery.announcement.${value}`);
}

function SecurityOverrideForm({
  categories,
  onOverride,
}: {
  categories: RecoverySecurityFindingCategory[];
  onOverride: (category: RecoverySecurityFindingCategory, reason: string, confirmed: boolean) => Promise<void>;
}) {
  const { t } = useTranslation();
  const [category, setCategory] = useState<RecoverySecurityFindingCategory>(categories[0]!);
  const [reason, setReason] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const submit = () => {
    const submittedReason = reason.trim();
    void onOverride(category, submittedReason, true);
  };

  return (
    <div className="space-y-3 rounded-lg border border-destructive/30 bg-destructive/5 p-3">
      <label className="grid gap-1 text-xs font-medium">
        {t("backupAssets.recovery.security.category")}
        <select
          value={category}
          onChange={(event) => setCategory(event.target.value as RecoverySecurityFindingCategory)}
          className="h-9 rounded-md border border-input bg-background px-2 text-sm"
        >
          {categories.map((value) => (
            <option key={value} value={value}>{t(`backupAssets.recovery.security.finding.${value}`)}</option>
          ))}
        </select>
      </label>
      <label className="grid gap-1 text-xs font-medium">
        {t("backupAssets.recovery.security.reason")}
        <textarea
          value={reason}
          onChange={(event) => setReason(event.target.value)}
          className="min-h-24 rounded-md border border-input bg-background px-2 py-2 text-sm"
        />
      </label>
      <label className="flex items-start gap-2 text-xs">
        <Checkbox checked={confirmed} onCheckedChange={(value) => setConfirmed(value === true)} />
        <span>{t("backupAssets.recovery.security.confirm")}</span>
      </label>
      <Button
        type="button"
        variant="destructive"
        disabled={!confirmed || reason.trim() === ""}
        onClick={submit}
      >
        {t("backupAssets.recovery.security.override")}
      </Button>
    </div>
  );
}

function WriteAuthorizationControl({
  authorizing,
  authorized,
  onAuthorize,
  onExecute,
}: {
  authorizing: boolean;
  authorized: boolean;
  onAuthorize: (reason: string) => Promise<void>;
  onExecute: () => Promise<void>;
}) {
  const { t } = useTranslation();
  const [reason, setReason] = useState("");

  if (authorized) {
    return (
      <InlineAlert tone="success" live={false} title={t("backupAssets.recovery.write.authorized")}>
        <Button type="button" size="sm" onClick={() => void onExecute()}>{t("backupAssets.recovery.write.execute")}</Button>
      </InlineAlert>
    );
  }

  const submit = () => {
    const submittedReason = reason.trim();
    void onAuthorize(submittedReason);
  };
  return (
    <div className="space-y-2">
      <label className="grid gap-1 text-xs font-medium">
        {t("backupAssets.recovery.write.reason")}
        <textarea
          value={reason}
          onChange={(event) => setReason(event.target.value)}
          className="min-h-24 rounded-md border border-input bg-background px-2 py-2 text-sm"
        />
      </label>
      <Button type="button" loading={authorizing} disabled={reason.trim() === ""} onClick={submit}>
        {t("backupAssets.recovery.write.authorize")}
      </Button>
    </div>
  );
}

function DeleteAuthorizationForm({
  onAuthorize,
}: {
  onAuthorize: (reason: string, confirmed: boolean) => Promise<void>;
}) {
  const { t } = useTranslation();
  const [reason, setReason] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const submit = () => {
    const submittedReason = reason.trim();
    void onAuthorize(submittedReason, true);
  };

  return (
    <>
      <label className="grid gap-1 text-xs font-medium">
        {t("backupAssets.recovery.delete.reason")}
        <textarea
          value={reason}
          onChange={(event) => setReason(event.target.value)}
          className="min-h-24 rounded-md border border-input bg-background px-2 py-2 text-sm"
        />
      </label>
      <label className="flex items-start gap-2 text-xs">
        <Checkbox checked={confirmed} onCheckedChange={(value) => setConfirmed(value === true)} />
        <span>{t("backupAssets.recovery.delete.confirm")}</span>
      </label>
      <Button type="button" variant="destructive" disabled={!confirmed || reason.trim() === ""} onClick={submit}>
        {t("backupAssets.recovery.delete.authorize")}
      </Button>
    </>
  );
}

const FIELD_CLASS = "h-9 w-full min-w-0 rounded-md border border-input bg-background px-2 text-sm disabled:cursor-not-allowed disabled:opacity-70";

function TargetOptionsNotice({
  message,
  onRetry,
}: {
  message: string;
  onRetry: () => void;
}) {
  const { t } = useTranslation();
  return (
    <InlineAlert tone="warning">
      <span className="block">{message}</span>
      <Button type="button" size="sm" variant="outline" className="mt-2" onClick={onRetry}>
        {t("common.retry")}
      </Button>
    </InlineAlert>
  );
}

/**
 * Target step fields. Node and destination come only from the authorized node list and that node's
 * registered recovery roots; reachability and capacity remain the preflight's decision.
 */
function RecoveryTargetFields({
  creating,
  initialTarget,
  onCreate,
}: {
  creating: boolean;
  initialTarget: RecoveryTargetDraft | null;
  onCreate: (target: RecoveryTargetDraft) => void;
}) {
  const { t } = useTranslation();
  const fieldId = useId();
  const [targetMode, setTargetMode] = useState<RecoveryTargetMode>(initialTarget?.targetMode ?? "isolated");
  const [conflictPolicy, setConflictPolicy] = useState<RecoveryConflictPolicy>(initialTarget?.conflictPolicy ?? "fail_on_conflict");
  const [nodeId, setNodeId] = useState<number | null>(initialTarget?.targetNodeId ?? null);
  const [rootId, setRootId] = useState(initialTarget?.targetRootId ?? "");
  const { nodes, roots, retryNodes, retryRoots } = useRecoveryTargetOptions(nodeId);

  const selectedNode = nodes.status === "ready" ? nodes.items.find((node) => node.id === nodeId) ?? null : null;
  const selectedRoot = roots.status === "ready" ? roots.items.find((root) => root.rootId === rootId) ?? null : null;
  const duplicateLabels = new Set<string>();
  if (roots.status === "ready") {
    const labels = new Set<string>();
    for (const root of roots.items) {
      if (labels.has(root.label)) duplicateLabels.add(root.label);
      labels.add(root.label);
    }
  }

  const changeMode = (mode: RecoveryTargetMode) => {
    setTargetMode(mode);
    if (mode === "isolated" && conflictPolicy === "exact_mirror") setConflictPolicy("fail_on_conflict");
  };

  const nodePlaceholder = nodes.status === "loading"
    ? t("backupAssets.recovery.target.nodesLoading")
    : t("backupAssets.recovery.target.nodePlaceholder");
  const rootPlaceholder = selectedNode === null
    ? t("backupAssets.recovery.target.rootNeedsNode")
    : roots.status === "loading"
      ? t("backupAssets.recovery.target.rootsLoading")
      : t("backupAssets.recovery.target.rootPlaceholder");
  const nodeStatusId = `${fieldId}-node-status`;
  const rootStatusId = `${fieldId}-root-status`;

  return (
    <>
      <div className="grid gap-3 sm:grid-cols-2">
        <label className="grid min-w-0 content-start gap-1 text-xs font-medium">
          {t("backupAssets.recovery.target.mode")}
          <select
            value={targetMode}
            onChange={(event) => changeMode(event.target.value === "in_place" ? "in_place" : "isolated")}
            disabled={creating}
            className={FIELD_CLASS}
          >
            <option value="isolated">{t("backupAssets.recovery.target.isolated")}</option>
            <option value="in_place">{t("backupAssets.recovery.target.inPlace")}</option>
          </select>
        </label>
        <label className="grid min-w-0 content-start gap-1 text-xs font-medium">
          {t("backupAssets.recovery.target.conflict")}
          <select
            value={conflictPolicy}
            onChange={(event) => setConflictPolicy(event.target.value as RecoveryConflictPolicy)}
            disabled={creating}
            className={FIELD_CLASS}
          >
            <option value="fail_on_conflict">{t("backupAssets.recovery.target.fail")}</option>
            <option value="skip_existing">{t("backupAssets.recovery.target.skip")}</option>
            <option value="overwrite_selected">{t("backupAssets.recovery.target.overwrite")}</option>
            {targetMode === "in_place" ? <option value="exact_mirror">{t("backupAssets.recovery.target.exactMirror")}</option> : null}
          </select>
        </label>
        <div className="grid min-w-0 content-start gap-1">
          <label className="grid gap-1 text-xs font-medium">
            {t("backupAssets.recovery.target.node")}
            <select
              value={selectedNode === null ? "" : String(selectedNode.id)}
              onChange={(event) => {
                setNodeId(event.target.value === "" ? null : Number(event.target.value));
                setRootId("");
              }}
              disabled={creating || nodes.status !== "ready" || nodes.items.length === 0}
              aria-busy={nodes.status === "loading"}
              aria-describedby={nodes.status === "ready" && nodes.items.length > 0 ? undefined : nodeStatusId}
              className={FIELD_CLASS}
            >
              <option value="" disabled>{nodePlaceholder}</option>
              {nodes.status === "ready"
                ? nodes.items.map((node) => <option key={node.id} value={String(node.id)}>{node.name}</option>)
                : null}
            </select>
          </label>
          <div id={nodeStatusId}>
            {nodes.status === "error" ? (
              <TargetOptionsNotice message={t("backupAssets.recovery.target.nodesError")} onRetry={retryNodes} />
            ) : nodes.status === "ready" && nodes.items.length === 0 ? (
              <p className="text-xs text-muted-foreground">{t("backupAssets.recovery.target.nodesEmpty")}</p>
            ) : null}
          </div>
        </div>
        <div className="grid min-w-0 content-start gap-1">
          <label className="grid gap-1 text-xs font-medium">
            {t("backupAssets.recovery.target.root")}
            <select
              value={selectedRoot === null ? "" : selectedRoot.rootId}
              onChange={(event) => setRootId(event.target.value)}
              disabled={creating || roots.status !== "ready" || roots.items.length === 0}
              aria-busy={roots.status === "loading"}
              aria-describedby={rootStatusId}
              className={FIELD_CLASS}
            >
              <option value="" disabled>{rootPlaceholder}</option>
              {roots.status === "ready"
                ? roots.items.map((root) => (
                  <option key={root.rootId} value={root.rootId}>
                    {duplicateLabels.has(root.label) ? `${root.label} (${root.rootId})` : root.label}
                  </option>
                ))
                : null}
            </select>
          </label>
          <div id={rootStatusId}>
            {roots.status === "error" ? (
              <TargetOptionsNotice
                message={t(roots.error === "node_unavailable"
                  ? "backupAssets.recovery.target.rootsNodeUnavailable"
                  : "backupAssets.recovery.target.rootsError")}
                onRetry={retryRoots}
              />
            ) : roots.status === "ready" && roots.items.length === 0 ? (
              <p className="text-xs text-muted-foreground">{t("backupAssets.recovery.target.rootsEmpty")}</p>
            ) : (
              <p className="text-xs text-muted-foreground">{t("backupAssets.recovery.target.destinationHint")}</p>
            )}
          </div>
        </div>
      </div>
      <Button
        type="button"
        loading={creating}
        disabled={selectedNode === null || selectedRoot === null}
        onClick={() => {
          if (selectedNode === null || selectedRoot === null) return;
          onCreate({ targetMode, targetNodeId: selectedNode.id, targetRootId: selectedRoot.rootId, conflictPolicy });
        }}
      >
        {t("backupAssets.recovery.target.create")}
      </Button>
    </>
  );
}

export function RecoveryPlanWizard({ open, recovery, authRole = null, preserveOnClose = false, onOpenChange }: RecoveryPlanWizardProps) {
  const { t } = useTranslation();
  const { state } = recovery;
  const { userId } = useAuth();
  const replacement = usePendingPlan(Number(userId), "controlled", state.plan?.recoveryPointId ?? "");
  const phaseHeadingRef = useRef<HTMLHeadingElement>(null);
  const errorFocusRef = useRef<HTMLDivElement>(null);
  const [pendingInPlaceTarget, setPendingInPlaceTarget] = useState<RecoveryTargetDraft | null>(null);
  const [confirmRetirement, setConfirmRetirement] = useState(false);

  const showError = state.phase === "unavailable" || state.error !== null;

  useEffect(() => {
    if (!open) return;
    if (showError) {
      errorFocusRef.current?.focus();
      return;
    }
    phaseHeadingRef.current?.focus();
  }, [open, showError, state.phase]);

  const submitTarget = async (target: RecoveryTargetDraft) => {
    recovery.setTarget(target);
    await recovery.createPlan();
  };

  const requestCreate = (target: RecoveryTargetDraft) => {
    if (target.targetMode === "in_place") {
      setPendingInPlaceTarget(target);
      return;
    }
    void submitTarget(target);
  };

  // A hydrated plan/job carries no in-browser selection; describe it by its persisted total instead of 0.
  const savedTotal = state.job?.progress.totalItems ?? state.plan?.estimatedItems ?? null;
  const description = state.selection.length > 0
    ? t("backupAssets.recovery.description", { count: state.selection.length })
    : savedTotal !== null
      ? t("backupAssets.recovery.descriptionSaved", { count: savedTotal })
      : t("backupAssets.recovery.descriptionSavedPending");

  const close = () => {
    if (state.phase === "creating" || (!preserveOnClose && state.plan === null && state.job === null && state.phase !== "planning_unknown")) recovery.dismiss();
    onOpenChange(false);
  };

  const steps = [
    t("backupAssets.recovery.steps.target"),
    t("backupAssets.recovery.steps.preflight"),
    t("backupAssets.recovery.steps.security"),
    t("backupAssets.recovery.steps.impact"),
    t("backupAssets.recovery.steps.progress"),
    t("backupAssets.recovery.steps.delete"),
    t("backupAssets.recovery.steps.result"),
  ];

  return (
    <>
    <Dialog open={open} onOpenChange={(next) => (next ? onOpenChange(true) : close())}>
      <DialogContent
        size="lg"
        className="flex flex-col overflow-hidden p-0"
        onOpenAutoFocus={(event) => {
          event.preventDefault();
          if (showError) {
            errorFocusRef.current?.focus();
            return;
          }
          phaseHeadingRef.current?.focus();
        }}
      >
        <DialogHeader className="border-b border-border pr-10">
          <DialogTitle>{t("backupAssets.recovery.title")}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
          <Button type="button" variant="ghost" size="icon" className="absolute right-3 top-3" aria-label={t("backupAssets.recovery.close")} onClick={close}>
            <X className="size-4" aria-hidden />
          </Button>
          <Stepper
            className="mt-3 overflow-hidden [&_span]:hidden"
            aria-label={t("backupAssets.recovery.steps.label")}
            steps={steps}
            current={PHASE_STEP[state.phase] ?? 0}
          />
          <p className="text-xs text-muted-foreground">{steps[PHASE_STEP[state.phase] ?? 0]}</p>
        </DialogHeader>

        <DialogBody className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden px-4">
          {authRole === "admin" ? <StepUpPrerequisiteNotice className="mb-3" /> : null}
          {(state.phase === "target" || state.phase === "creating") ? (
            state.plan === null ? (
              <section className="space-y-4" aria-labelledby="recovery-target-title">
                <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-target-title" className="text-sm font-semibold outline-none">
                  {t("backupAssets.recovery.target.title")}
                </h2>
                <RecoveryTargetFields creating={state.phase === "creating"} initialTarget={state.target} onCreate={requestCreate} />
              </section>
            ) : (
              <section className="space-y-3" aria-labelledby="recovery-preflight-title">
                <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-preflight-title" className="text-sm font-semibold outline-none">
                  {t("backupAssets.recovery.preflight.title")}
                </h2>
                <p className="text-xs text-muted-foreground">{t("backupAssets.recovery.preflight.description")}</p>
                <Button type="button" onClick={() => void recovery.runPreflight()}>{t("backupAssets.recovery.preflight.run")}</Button>
              </section>
            )
          ) : null}

          {state.phase === "planning_unknown" ? (
            <section aria-labelledby="recovery-planning-unknown-title" className="space-y-3">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-planning-unknown-title" className="text-sm font-semibold outline-none">
                {t("backupAssets.recovery.planningUnknown.title")}
              </h2>
              {state.creation && open ? <PlanReceipt item={state.creation} /> : (
                <InlineAlert tone="warning">{t("backupAssets.recovery.planningUnknown.body")}</InlineAlert>
              )}
            </section>
          ) : null}

          {state.phase === "preflighting" ? (
            <section aria-labelledby="recovery-preflighting-title" className="space-y-2">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-preflighting-title" className="text-sm font-semibold outline-none">
                {t("backupAssets.recovery.preflight.running")}
              </h2>
              <p className="text-xs text-muted-foreground">{t("backupAssets.recovery.preflight.wait")}</p>
            </section>
          ) : null}

          {state.phase === "preflight_blocked" && state.preflight !== null ? (
            <section aria-labelledby="recovery-blocked-title" className="space-y-3">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-blocked-title" className="text-sm font-semibold outline-none">
                {t("backupAssets.guided.blocked.title")}
              </h2>
              <InlineAlert tone="critical">
                <ul className="grid list-disc gap-1 pl-4">
                  {(state.preflight.reasons.length ? state.preflight.reasons : ["generic"]).map((reason) => (
                    <li key={reason}>{t(`backupAssets.recovery.preflight.reasons.${reason}`)}</li>
                  ))}
                </ul>
                <p className="mt-2">{t("backupAssets.recovery.preflight.recheckHint")}</p>
                <p className="mt-2">{t("backupAssets.guided.nothingWritten")}</p>
              </InlineAlert>
              <Button type="button" onClick={() => void recovery.runPreflight()}>{t("backupAssets.recovery.preflight.recheck")}</Button>
            </section>
          ) : null}

          {state.phase === "plan_stale" ? (
            <section aria-labelledby="recovery-stale-title" className="space-y-3">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-stale-title" className="text-sm font-semibold outline-none">{t("backupAssets.recovery.replan.staleTitle")}</h2>
              <InlineAlert tone="warning">{t("backupAssets.recovery.replan.staleBody")}</InlineAlert>
              <Button type="button" onClick={() => void recovery.retirePlanForRecheck()}>{t("backupAssets.recovery.replan.retire")}</Button>
            </section>
          ) : null}

          {state.phase === "replan_ready" && state.plan !== null ? (
            <section aria-labelledby="recovery-replan-title" className="space-y-3">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-replan-title" className="text-sm font-semibold outline-none">{t("backupAssets.recovery.replan.readyTitle")}</h2>
              {replacement && open ? <PlanReceipt item={replacement} /> : state.selection.length > 0 && state.source !== null && state.target !== null ? (
                <><p className="text-sm">{t("backupAssets.recovery.replan.readyBody")}</p>
                <Button type="button" onClick={recovery.beginReplacement}>{t("backupAssets.recovery.replan.continue")}</Button></>
              ) : (
                <><p className="text-sm">{t("backupAssets.recovery.replan.reselectBody")}</p>
                <Button asChild><Link to={backupAssetsRecoveryPointHref(0, state.plan.recoveryPointId)}
                  state={{ retiredPlanId: state.plan.id, originalPointId: state.plan.recoveryPointId }}>
                  {t("backupAssets.recovery.replan.reselect")}
                </Link></Button></>
              )}
            </section>
          ) : null}

          {state.phase === "authority_unknown" ? (
            <section aria-labelledby="recovery-authority-unknown-title" className="space-y-3">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-authority-unknown-title" className="text-sm font-semibold outline-none">
                {t("backupAssets.recovery.authorityUnknown.title")}
              </h2>
              <InlineAlert tone="warning">{t("backupAssets.recovery.authorityUnknown.body")}</InlineAlert>
              {state.announcement === "authority_recorded" || state.announcement === "authority_unconfirmed" ? (
                <p role="status" className="text-sm">{t(`backupAssets.recovery.announcement.${state.announcement}`)}</p>
              ) : null}
              <Button type="button" onClick={recovery.checkSubmission}>{t("backupAssets.guided.unknown.check")}</Button>
              {state.job === null && (state.announcement === "authority_recorded" || state.announcement === "authority_unconfirmed") ? (
                <Button type="button" variant="outline" onClick={() => void recovery.retirePlanForRecheck()}>{t("backupAssets.recovery.replan.retire")}</Button>
              ) : null}
            </section>
          ) : null}

          {state.phase === "submission_unknown" ? (
            <section aria-labelledby="recovery-unknown-title" className="space-y-3">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-unknown-title" className="text-sm font-semibold outline-none">
                {t("backupAssets.recovery.submissionUnknown.title")}
              </h2>
              <InlineAlert tone="warning">{t("backupAssets.recovery.submissionUnknown.body")}</InlineAlert>
              <Button type="button" onClick={recovery.checkSubmission}>{t("backupAssets.guided.unknown.check")}</Button>
              {state.plan?.state === "authorized" && state.job === null ? (
                <Button type="button" variant="outline" onClick={() => setConfirmRetirement(true)}>{t("backupAssets.recovery.replan.retire")}</Button>
              ) : null}
            </section>
          ) : null}

          {state.phase === "security" && state.preflight !== null ? (
            <section aria-labelledby="recovery-security-title" className="space-y-4">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-security-title" className="text-sm font-semibold outline-none">
                {t("backupAssets.recovery.security.title")}
              </h2>
              {state.preflight.reasons.filter((reason) => reason !== "security_blocked").map((reason) => (
                <p key={reason} className="text-sm">{t(`backupAssets.recovery.preflight.reasons.${reason}`)}</p>
              ))}
              {state.preflight.security.overridableCategories.length === 0 ? (
                <InlineAlert tone="critical" live={false} icon={<ShieldAlert className="size-4" aria-hidden />}>
                  {t("backupAssets.recovery.security.notOverridable")}
                </InlineAlert>
              ) : (
                <SecurityOverrideForm
                  key={state.preflight.preflightId}
                  categories={state.preflight.security.overridableCategories}
                  onOverride={recovery.overrideSecurity}
                />
              )}
            </section>
          ) : null}

          {(state.phase === "impact" || state.phase === "authorizing_write") && state.preflight !== null ? (
            <section className="space-y-4" aria-labelledby="recovery-authority-title">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-authority-title" className="sr-only outline-none">
                {t("backupAssets.recovery.write.title")}
              </h2>
              <RecoveryImpactPanel preflight={state.preflight} />
              <WriteAuthorizationControl
                key={JSON.stringify([state.plan?.id ?? "", state.preflight.preflightId, state.writeGrant?.id ?? ""])}
                authorizing={state.phase === "authorizing_write"}
                authorized={state.writeGrant !== null}
                onAuthorize={recovery.authorizeWrite}
                onExecute={recovery.execute}
              />
            </section>
          ) : null}

          {state.phase === "delete_authorization" && state.job?.deleteCheckpoint !== null && state.job?.deleteCheckpoint !== undefined ? (
            <section aria-labelledby="recovery-delete-title" className="space-y-4">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-delete-title" className="text-sm font-semibold outline-none">
                {t("backupAssets.recovery.delete.title")}
              </h2>
              <InlineAlert tone="critical" live={false}>{t("backupAssets.recovery.delete.warning")}</InlineAlert>
              <DeleteAuthorizationForm
                key={state.job.deleteCheckpoint.id}
                onAuthorize={recovery.authorizeExactMirrorDelete}
              />
            </section>
          ) : null}

          {(["executing", "progress", "verification", "result"] as const).includes(state.phase as never) && state.job !== null ? (
            <section aria-labelledby="recovery-job-phase-title">
              <h2 ref={phaseHeadingRef} tabIndex={-1} id="recovery-job-phase-title" className="sr-only outline-none">
                {t(`backupAssets.recovery.phase.${state.phase}`)}
              </h2>
              <RecoveryJobPanel
                job={state.job}
                itemPage={state.itemPage}
                resultPage={state.resultPage}
                onLoadItems={(page, pageSize) => void recovery.loadJobItems(page, pageSize)}
                onLoadResults={(page, pageSize) => void recovery.loadJobResults(page, pageSize)}
                onDownloadResult={(resultId) => void recovery.downloadResult(resultId)}
                onRetainResults={(deadline) => void recovery.retainResults(deadline)}
                onCleanupResults={() => void recovery.cleanupResults()}
              />
            </section>
          ) : null}

          {state.phase === "unavailable" ? (
            <div ref={errorFocusRef} tabIndex={-1} data-testid="recovery-error" className="outline-none">
              <InlineAlert tone="critical" title={t("backupAssets.recovery.unavailable.title")}>
                {t("backupAssets.recovery.unavailable.body")}
              </InlineAlert>
            </div>
          ) : null}
          {state.error !== null && state.phase !== "unavailable" ? (
            <div ref={errorFocusRef} tabIndex={-1} data-testid="recovery-error" className="outline-none">
              <InlineAlert tone="critical">
                {t(state.error === "unavailable" && state.announcement === "preflight_retry_available"
                  ? "backupAssets.recovery.preflight.unavailable"
                  : backupStepUpErrorKey(state.error)
                    ?? (state.error === "secure_transport_required"
                      ? "backupAssets.errors.secureTransportRequired"
                      : `backupAssets.recovery.error.${state.error}`))}
                {state.error === "secure_transport_required" ? <ContentTransportGuidance authRole={authRole} /> : null}
              </InlineAlert>
            </div>
          ) : null}

          {state.announcement === "download_handoff" ? (
            <p role="status" className="text-xs text-muted-foreground">{t("backupAssets.recovery.announcement.download_handoff")}</p>
          ) : null}

          <p id="recovery-announcement" data-testid="recovery-announcement" aria-live="polite" aria-atomic="true" className="sr-only">
            {announcement(state.announcement, t)}
          </p>
        </DialogBody>

        <DialogFooter className="flex-wrap justify-between px-4">
          <Button type="button" size="sm" variant="ghost" onClick={close}>{t("backupAssets.recovery.close")}</Button>
          {(state.job ? ["queued", "running", "verifying"].includes(state.job.outcome)
            : state.plan && ["draft", "preflight_ready", "authorized"].includes(state.plan.state)) &&
            !["result", "unavailable", "executing", "submission_unknown", "authority_unknown", "plan_stale", "replan_ready"].includes(state.phase) ? (
            <Button type="button" size="sm" variant="outline" onClick={() => void recovery.cancelRecovery()}>
              {t("backupAssets.recovery.cancel")}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
    <AlertDialog open={confirmRetirement} onOpenChange={setConfirmRetirement}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{t("backupAssets.recovery.replan.confirmTitle")}</AlertDialogTitle>
          <AlertDialogDescription>{t("backupAssets.recovery.replan.confirmBody")}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
          <AlertDialogAction onClick={() => void recovery.retirePlanForRecheck()}>{t("backupAssets.recovery.replan.confirmRetire")}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
    <AlertDialog open={pendingInPlaceTarget !== null} onOpenChange={(next) => { if (!next) setPendingInPlaceTarget(null); }}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{t("backupAssets.recovery.target.inPlaceConfirmTitle")}</AlertDialogTitle>
          <AlertDialogDescription>{t("backupAssets.recovery.target.inPlaceConfirmDescription")}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
          <AlertDialogAction
            onClick={() => {
              const target = pendingInPlaceTarget;
              setPendingInPlaceTarget(null);
              if (target !== null) void submitTarget(target);
            }}
          >
            {t("backupAssets.recovery.target.inPlaceConfirm")}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
    </>
  );
}
