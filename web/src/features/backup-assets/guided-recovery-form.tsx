import { useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode, type RefObject } from "react";
import { Loader2 } from "lucide-react";
import { useTranslation } from "react-i18next";

import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Input } from "@/components/ui/input";
import { useAuth } from "@/context/auth-context.hooks";
import { getAuthSessionGeneration, type SessionExpiryReturn } from "@/lib/api/core";
import type { RecoveryDatabaseTarget } from "@/lib/api/backup-recovery-api";
import { ApplicationPortList } from "./application-port-list";
import { DatabaseTargetFields, DatabaseTargetSummary } from "./database-target-fields";
import { databaseTargetValid } from "./database-target-validation";
import { GuidedDatabaseScopeSelection, LegacyClusterSelection } from "./guided-database-scope";
import { GuidedImageFacts } from "./guided-image-facts";
import { PlanReceipt, type GuidedResume } from "./plan-receipt";
import { pendingPlan, useCancellationRefusal, usePendingPlan } from "./recovery-plan-requests";
import { guidedAbsoluteDestinationProblem, guidedAbsoluteLeaf, isGuidedAbsoluteDestination } from "@/lib/api/guided-destination";
import type { GuidedDatabaseScope } from "@/lib/api/guided-recovery-api";
import { formatTimeOnly } from "@/lib/date-utils";
import { formatBytes } from "@/lib/utils";

import { backupSensitiveBlock, backupSensitiveRuntime, backupStepUpErrorKey } from "./backup-sensitive-runtime";
import {
  defaultGuidedDestination,
  guidedDestinationIssue,
  validGuidedSource,
  type GuidedRecoveryRoute,
  type GuidedRecoverySource,
} from "./guided-recovery-model";
import {
  guidedDefaultFinish,
  guidedFinishOptions,
  useGuidedLaunchOptions,
  useGuidedRecoveryStart,
  type GuidedFinish,
  type GuidedPreviewLoad,
  type GuidedReview,
  type GuidedStartState,
} from "./use-guided-recovery-start";
import { useRecoveryTargetOptions, type RecoveryTargetNode } from "./use-recovery-target-options";

export type { GuidedRecoveryRoute } from "./guided-recovery-model";

export interface GuidedRecoveryFormProps {
  resume?: GuidedResume;
  sourceOnlyNodeId?: number;
  /** True when the selected recovery point is a managed composed backup eligible for split PostgreSQL placement. */
  composedSource?: boolean;
  repositoryId: string;
  recoveryPointId: string;
  generationId: string;
  /** Already-safe display label of the exact recovery point. */
  recoveryPointLabel: string;
  /** Same-point entry subset; undefined restores the whole exact recovery point. */
  entryIds?: readonly string[];
  /** Names already on the viewer's screen, by entry id; kept in memory and shown for the selected entries only. */
  entryNames?: ReadonlyMap<string, string>;
  /**
   * Called only after Start was sent, even if this form has unmounted meanwhile: `{ planId, jobId }` once
   * accepted, or `{ planId, jobId: null }` when the outcome could not be confirmed (reattach
   * `GuidedRecoveryProgress` to reconcile it read-only). Ignore it unless the recorded handle is still current.
   */
  onRouteChange: (route: GuidedRecoveryRoute) => void;
  /**
   * Persists the opaque plan handle synchronously right before Start is sent; throwing cancels the Start.
   * May return where the login should go back to if that Start's 401 expires the session.
   */
  onBeforeDispatch?: (planId: string) => SessionExpiryReturn | void;
  /** The sent Start provably created nothing; the handle recorded by `onBeforeDispatch` is void. */
  onDispatchRejected?: (planId: string) => void;
  /** Renders a Cancel button when given. */
  onCancel?: () => void;
}

const FIELD_CLASS = "h-9 w-full min-w-0 rounded-md border border-input bg-background px-2 text-sm disabled:cursor-not-allowed disabled:opacity-70";

/**
 * Retry unmounts this notice while the options reload, so it first moves focus to its stable section;
 * otherwise the dialog itself would catch the dropped focus.
 */
function OptionsNotice({ message, onRetry, focusTarget }: {
  message: string;
  onRetry: () => void;
  focusTarget: RefObject<HTMLFieldSetElement | null>;
}) {
  const { t } = useTranslation();
  return (
    <InlineAlert tone="warning">
      <span className="block">{message}</span>
      <Button
        type="button"
        size="sm"
        variant="outline"
        className="mt-2"
        onClick={() => {
          focusTarget.current?.focus();
          onRetry();
        }}
      >
        {t("common.retry")}
      </Button>
    </InlineAlert>
  );
}

/**
 * Guided restore of one exact recovery point (or a same-point subset) into a new folder under a registered
 * destination or, on a node without any, at one full path whose parent already exists. Before Check it only
 * reads target choices and source launch options. Check plans, preflights and reads the target's launch preview,
 * then shows a review; only its explicit confirmation asks for one authenticator code and starts.
 */
export function GuidedRecoveryForm(props: GuidedRecoveryFormProps) {
  const { token, role, userId, authTransitioning } = useAuth();
  return <GuidedSession key={JSON.stringify([userId, role, token, authTransitioning, getAuthSessionGeneration(),
    props.repositoryId, props.recoveryPointId, props.generationId, props.entryIds])} {...props} />;
}

function GuidedSession(props: GuidedRecoveryFormProps) {
  const { userId, role, authTransitioning } = useAuth();
  const pending = usePendingPlan(Number(userId), "guided", props.recoveryPointId);
  const [initial] = useState(pending);
  const [resume, setResume] = useState(() => pending && pending === props.resume?.request ? props.resume : undefined);
  const [leaf, setLeaf] = useState<string>();
  const [attempt, setAttempt] = useState(0);
  if (initial && pending === initial && !resume && role === "admin" && !authTransitioning) {
    return <div className="p-4"><PlanReceipt item={initial} onResume={setResume} onRetired={props.onCancel} /></div>;
  }
  return <GuidedFields {...props} key={attempt} resume={resume}
    entryIds={resume ? resume.request.entryIds : props.entryIds}
    generationId={resume?.request.catalogGenerationId ?? props.generationId}
    originalLeaf={leaf} onResume={(next, name) => { setLeaf(name); setResume(next); setAttempt((value) => value + 1); }} />;
}

function GuidedFields({
  resume: originalResume, originalLeaf, onResume,
  sourceOnlyNodeId,
  composedSource,
  repositoryId,
  recoveryPointId,
  generationId,
  recoveryPointLabel,
  entryIds,
  entryNames,
  onRouteChange,
  onBeforeDispatch,
  onDispatchRejected,
  onCancel,
}: GuidedRecoveryFormProps & { originalLeaf?: string; onResume: (next: GuidedResume, leaf: string) => void }) {
  const { t } = useTranslation();
  const fieldId = useId();
  const { token, role, userId, totpEnabled, authTransitioning } = useAuth();
  const [resume, setResume] = useState(originalResume);
  const direct = resume?.request.direct === true;
  const source = useMemo<GuidedRecoverySource>(() => ({
    repositoryId, recoveryPointId, catalogGenerationId: generationId, entryIds,
  }), [entryIds, generationId, recoveryPointId, repositoryId]);
  const isAdmin = role === "admin";
  const sourceValid = validGuidedSource(source);

  const [nodeId, setNodeId] = useState<number | null>(resume?.plan.targetNodeId ?? null);
  const [rootId, setRootId] = useState(resume?.plan.targetRootId ?? "");
  const [destination, setDestination] = useState(() => originalLeaf ?? (resume ? "" : defaultGuidedDestination(new Date())));
  // Kept in memory only: never written to the route or browser storage.
  const [absoluteDestination, setAbsoluteDestination] = useState("");
  const [databaseTarget, setDatabaseTarget] = useState<RecoveryDatabaseTarget | undefined>(() => resume?.plan.databaseTarget);
  const [finishChoice, setFinishChoice] = useState<{ planId: string; finish: GuidedFinish } | null>(null);
  const [databaseScopeChoice, setDatabaseScopeChoice] = useState<{ planId: string; scope: GuidedDatabaseScope | null } | null>(null);
  const { nodes: targets, roots, retryNodes, retryRoots } = useRecoveryTargetOptions(nodeId);
  const nodes = sourceOnlyNodeId !== undefined && targets.status === "ready"
    ? { ...targets, items: targets.items.filter((node) => node.id === sourceOnlyNodeId) }
    : targets;
  const launch = useGuidedLaunchOptions(source, isAdmin && sourceValid);
  const { state, check, confirm, retryPreview, edit, retireForEdit, checkOutcome, dismiss } = useGuidedRecoveryStart(source, {
    onRouteChange, onBeforeDispatch, onDispatchRejected,
  });

  // A single choice is the obvious one; preselect it but keep it editable.
  if (nodeId === null && nodes.status === "ready" && nodes.items.length === 1) setNodeId(nodes.items[0]!.id);
  if (rootId === "" && roots.status === "ready" && roots.items.length === 1) setRootId(roots.items[0]!.rootId);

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

  const launchOptions = launch.load.status === "ready" ? launch.load.options : null;
  const emptyRecoveryTree = launch.load.status === "empty_recovery_tree" ||
    (state.status === "error" && state.error === "empty_recovery_tree");
  const isResumedSplit = resume?.plan.databaseTarget !== undefined;
  const resumedAppPath = isResumedSplit && isGuidedAbsoluteDestination(resume.plan.absoluteDestination)
    ? resume.plan.absoluteDestination
    : "";
  const resumedAppLeaf = resumedAppPath !== "" ? guidedAbsoluteLeaf(resumedAppPath) : "";
  const availableNodes = targets.status === "ready" ? targets.items : [];
  const canSplit = !resume && sourceOnlyNodeId === undefined && entryIds === undefined && composedSource === true &&
    launchOptions?.status === "supported" && launchOptions.method === "docker_compose" && selectedNode !== null;
  const activeDatabaseTarget = isResumedSplit ? resume.plan.databaseTarget : canSplit ? databaseTarget : undefined;
  const splitActive = activeDatabaseTarget !== undefined;
  const destinationIssue = guidedDestinationIssue(destination);
  // A node whose registered destinations loaded and are empty is restored to by full path instead;
  // enabling split PostgreSQL placement also requires a full path on X even if X has registered roots.
  const byPath = !resume && selectedNode !== null && (splitActive || (roots.status === "ready" && roots.items.length === 0));
  const absoluteIssue = guidedAbsoluteDestinationProblem(absoluteDestination);
  const databaseTargetOk = databaseTargetValid(activeDatabaseTarget, selectedNode?.id ?? null, availableNodes);
  const stepUpBlock = backupSensitiveBlock(backupSensitiveRuntime(token, totpEnabled, authTransitioning));

  const retirement = state.status === "idle" || state.status === "error" ? state.retirement : undefined;
  const splitRejected = state.status === "error" && state.error === "split_target_unavailable";
  const running = retirement === "checking" || state.status === "running" || (state.status === "unknown" && state.checking);
  // Leaving while the scan is awaited only stops this dialog's waiting; nothing has been planned or verified.
  const scanning = state.status === "running" && state.step === "scanning";
  const reviewing = state.status === "review";
  const currentRequest = pendingPlan(Number(userId), "guided", recoveryPointId);
  const refusal = useCancellationRefusal(currentRequest);
  const missingRequest = retirement !== undefined && retirement !== "retired" && !currentRequest;
  const locked = running || reviewing || missingRequest ||
    (splitRejected && retirement !== undefined) ||
    retirement === "not_sent" || retirement === "unknown" || state.status === "accepted" ||
    state.status === "unknown" || state.status === "planning_unknown";
  const coolingDown = state.status === "error" && state.retryInSeconds !== undefined;
  // The reviewed summary stays visible, read-only, while its confirmation is verified and sent.
  const review = state.status === "review" ? state.review : state.status === "running" ? state.review ?? null : null;
  const reviewSplit = review?.databaseTarget !== undefined;
  const finishOptions = review === null ? [] : guidedFinishOptions(review);
  let finish: GuidedFinish | null = null;
  if (state.status === "running" && state.finish !== undefined) finish = state.finish;
  else if (review !== null) {
    finish = finishChoice !== null && finishChoice.planId === review.planId && finishOptions.includes(finishChoice.finish)
      ? finishChoice.finish
      : guidedDefaultFinish(review);
  }
  let databaseScope: GuidedDatabaseScope | null = null;
  if (reviewSplit) databaseScope = "database";
  else if (state.status === "running" && state.databaseScope !== undefined) databaseScope = state.databaseScope;
  else if (review !== null && (finish === "compose" || review.clusterOnly) && databaseScopeChoice !== null && databaseScopeChoice.planId === review.planId) {
    databaseScope = databaseScopeChoice.scope;
  }
  const expired = state.status === "review" && state.expired;
  // A confirmed port conflict or architecture mismatch allows no start (Engine or Compose); files only remains explicit.
  const portConflict = review?.preview.status === "ready" && review.preview.preview.portsAvailable === false;
  const platformIncompatible = review?.preview.status === "ready" && review.preview.preview.platformCompatible === false;
  const splitApplicationPorts = reviewSplit && review?.preview.status === "ready"
    ? review.preview.preview.applicationPorts
    : undefined;
  const splitPortsMissing = reviewSplit && review?.preview.status === "ready" &&
    review.preview.preview.composeAvailable && !portConflict && !platformIncompatible &&
    splitApplicationPorts === undefined;
  const splitHasPorts = splitApplicationPorts !== undefined && splitApplicationPorts.length > 0;
  const portListId = `${fieldId}-application-ports`;
  // Always mounted so Start can hand it to the verification prompt as its return focus: the confirm button is
  // disabled while running, so without it a closed prompt drops focus outside this form.
  const statusRef = useRef<HTMLDivElement>(null);
  const targetRef = useRef<HTMLFieldSetElement>(null);
  const launchRef = useRef<HTMLFieldSetElement>(null);
  const reviewRef = useRef<HTMLElement>(null);
  const retireRef = useRef<HTMLButtonElement>(null);
  const pendingFocusRef = useRef<"toggle" | "node" | null>(null);
  const [focusTick, setFocusTick] = useState(0);
  const applyPendingFocus = () => {
    const target = pendingFocusRef.current;
    pendingFocusRef.current = null;
    if (target === "toggle") {
      targetRef.current?.querySelector<HTMLElement>("[data-database-target-toggle]")?.focus();
    } else if (target === "node") {
      (targetRef.current?.querySelector<HTMLElement>("[data-database-target-node]") ??
        targetRef.current?.querySelector("select"))?.focus();
    } else {
      targetRef.current?.querySelector("select")?.focus();
    }
  };
  useEffect(() => {
    if (focusTick === 0 || pendingFocusRef.current === null) return;
    applyPendingFocus();
  }, [focusTick]);
  useEffect(() => {
    if (splitRejected || state.status === "planning_unknown") {
      statusRef.current?.focus();
      return;
    }
    if (retirement === "offered" || retirement === "not_sent" || retirement === "unknown") {
      retireRef.current?.focus({ preventScroll: true });
      retireRef.current?.parentElement?.scrollIntoView?.({ block: "nearest" });
    }
    if (retirement === "retired") applyPendingFocus();
  }, [retirement, refusal, splitRejected, state.status]);
  const releaseTarget = () => {
    setResume(undefined);
    setFinishChoice(null);
    setDatabaseScopeChoice(null);
    if (direct) setRootId("");
  };
  const focusAfterSplitAction = (target: "toggle" | "node", clearSplit: boolean) => {
    const retireFirst = retirement === "offered" || retirement === "not_sent" || retirement === "unknown";
    if (retireFirst) {
      pendingFocusRef.current = target;
      void retireForEdit(() => {
        if (!clearSplit && isResumedSplit && resumedAppPath !== "") setAbsoluteDestination(resumedAppPath);
        releaseTarget();
        if (clearSplit) setDatabaseTarget(undefined);
      });
      return;
    }
    if (clearSplit) setDatabaseTarget(undefined);
    dismiss();
    pendingFocusRef.current = target;
    setFocusTick((value) => value + 1);
  };
  const targetReady = isResumedSplit
    ? resumedAppPath !== ""
    : byPath ? absoluteIssue === null : (direct || selectedRoot !== null) && destinationIssue === null;
  const canCheck = isAdmin && sourceValid && stepUpBlock === null && !locked && !coolingDown &&
    !emptyRecoveryTree && selectedNode !== null && targetReady && databaseTargetOk && launch.load.status !== "loading";
  const canConfirm = reviewing && !expired && !emptyRecoveryTree && finish !== null && stepUpBlock === null &&
    review?.preview.status !== "loading" && (!reviewSplit || (finish === "compose" && databaseScope === "database"));

  // Screen readers land on the summary the moment it replaces the running step.
  useEffect(() => {
    if (reviewing) reviewRef.current?.focus();
  }, [reviewing]);

  // The same request always maps to the same plan key, so checking again after a long scan resumes it.
  const checkCurrent = () => {
    if (selectedNode === null || emptyRecoveryTree) return;
    const target = isResumedSplit
      ? (resumedAppPath !== "" ? { kind: "path" as const, absoluteDestination: resumedAppPath } : null)
      : byPath
        ? { kind: "path" as const, absoluteDestination }
        : direct || selectedRoot !== null ? { kind: "root" as const, rootId, destination } : null;
    if (target === null) return;
    void check({
      source,
      targetNodeId: selectedNode.id,
      target,
      ...(activeDatabaseTarget !== undefined ? { databaseTarget: activeDatabaseTarget } : {}),
      launch: launchOptions === null ? "unknown" : launchOptions.status !== "supported" ? "unsupported"
        : launchOptions.method === "postgres_cluster" ? "postgres_cluster" : "supported",
    }, resume);
  };
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (reviewing) {
      if (canConfirm && finish !== null) {
        void confirm(
          finish,
          statusRef.current ?? undefined,
          reviewSplit ? "database" : databaseScope ?? undefined,
        );
      }
    } else if (canCheck) {
      checkCurrent();
    }
  };

  const scope = entryIds === undefined
    ? t("backupAssets.guided.form.scopeWhole", { label: recoveryPointLabel })
    : t("backupAssets.guided.form.scopeSelected", { count: entryIds.length, label: recoveryPointLabel });

  if (!isAdmin) {
    return <InlineAlert tone="warning">{t("backupAssets.guided.form.adminOnly")}</InlineAlert>;
  }

  const nodeStatusId = `${fieldId}-node-status`;
  const rootStatusId = `${fieldId}-root-status`;
  const directoryHintId = `${fieldId}-directory-hint`;
  const directoryErrorId = `${fieldId}-directory-error`;
  const pathHintId = `${fieldId}-path-hint`;
  const pathErrorId = `${fieldId}-path-error`;
  const pathIssueShown = absoluteIssue !== null && absoluteIssue !== "empty";
  const pending = state.status === "planning_unknown" ? currentRequest : undefined;

  return (
    <form className="flex min-h-0 min-w-0 flex-col" onSubmit={submit} noValidate aria-busy={running}>
      <div className="grid min-h-36 min-w-0 gap-5 overflow-auto px-6 py-3">
        <div className="grid gap-0.5 border-b border-border pb-2">
          {review !== null ? (
            <h3 id={`${fieldId}-review-title`} className="text-sm font-semibold">{t("guidedPreflight.review.title")}</h3>
          ) : null}
          <p className="break-words text-sm text-muted-foreground">{scope}</p>
          {review === null ? <SelectedEntryNames entryIds={entryIds} names={entryNames} /> : null}
        </div>
        {!sourceValid ? <InlineAlert tone="critical">{t("backupAssets.guided.form.invalidSource")}</InlineAlert> : null}
        <StepUpPrerequisiteNotice />
        {resume && !splitRejected ? <InlineAlert tone="info">{t(
          isResumedSplit ? "backupAssets.recovery.receipt.split"
            : direct ? "backupAssets.recovery.receipt.direct" : "backupAssets.recovery.receipt.target",
        )}</InlineAlert> : null}
        {sourceOnlyNodeId !== undefined ? <p className="text-sm text-warning">{t("backupAssets.pointFacts.sameNode")}</p> : null}

        {missingRequest ? <InlineAlert tone="warning">{t("backupAssets.recovery.receipt.gone")}</InlineAlert>
          : retirement && retirement !== "retired" && !splitRejected ? (
            <div className="grid gap-2">
              {refusal ? <InlineAlert tone="warning">{refusal.seconds
                ? t("backupAssets.recovery.receipt.retireLimited", { seconds: refusal.seconds })
                : t("backupAssets.recovery.receipt.retireRetry")}</InlineAlert>
                : retirement === "unknown" || retirement === "not_sent"
                ? <InlineAlert tone="warning">{t(retirement === "unknown"
                  ? "backupAssets.recovery.receipt.retireUnknown" : "backupAssets.recovery.receipt.retireNotSent")}</InlineAlert>
                : <p className="text-sm text-muted-foreground">{t("backupAssets.recovery.receipt.retireHint")}</p>}
              <Button ref={retireRef} type="button" variant="outline" disabled={running || Boolean(refusal?.seconds)} onClick={() => void retireForEdit(releaseTarget)}>
                {t(retirement === "unknown" ? "backupAssets.recovery.receipt.check" : retirement === "checking"
                  ? "backupAssets.recovery.receipt.checking" : "backupAssets.recovery.replan.retire")}
              </Button>
            </div>
          ) : null}
        <fieldset ref={targetRef} tabIndex={-1} className="grid min-w-0 scroll-mt-16 gap-3 outline-none" disabled={locked}>
          <legend className="mb-1 text-sm font-semibold">{t("backupAssets.guided.form.targetLegend")}</legend>
          <div className="grid min-w-0 gap-1">
            <label className="grid gap-1 text-xs font-medium">
              {t("backupAssets.recovery.target.node")}
              <select
                value={selectedNode === null ? "" : String(selectedNode.id)}
                onChange={(event) => {
                  setNodeId(event.target.value === "" ? null : Number(event.target.value));
                  setRootId("");
                  dismiss();
                }}
                disabled={Boolean(resume || currentRequest) || nodes.status !== "ready" || nodes.items.length === 0}
                aria-busy={nodes.status === "loading"}
                aria-describedby={nodes.status === "ready" && nodes.items.length > 0 ? undefined : nodeStatusId}
                className={FIELD_CLASS}
              >
                <option value="" disabled>
                  {nodes.status === "loading"
                    ? t("backupAssets.recovery.target.nodesLoading")
                    : t("backupAssets.recovery.target.nodePlaceholder")}
                </option>
                {nodes.status === "ready"
                  ? nodes.items.map((node) => <option key={node.id} value={String(node.id)}>{node.name}</option>)
                  : null}
              </select>
            </label>
            <div id={nodeStatusId}>
              {nodes.status === "error" ? (
                <OptionsNotice
                  message={t("backupAssets.recovery.target.nodesError")}
                  onRetry={retryNodes}
                  focusTarget={targetRef}
                />
              ) : nodes.status === "ready" && nodes.items.length === 0 ? (
                <p className="text-xs text-muted-foreground">{t("backupAssets.recovery.target.nodesEmpty")}</p>
              ) : null}
            </div>
          </div>

          {!byPath && !direct ? (
            <div className="grid min-w-0 gap-1">
              <label className="grid gap-1 text-xs font-medium">
                {t("backupAssets.recovery.target.root")}
                <select
                  value={selectedRoot === null ? "" : selectedRoot.rootId}
                  onChange={(event) => {
                    setRootId(event.target.value);
                    dismiss();
                  }}
                  disabled={Boolean(resume || currentRequest) || roots.status !== "ready" || roots.items.length === 0}
                  aria-busy={roots.status === "loading"}
                  aria-describedby={rootStatusId}
                  className={FIELD_CLASS}
                >
                  <option value="" disabled>
                    {selectedNode === null
                      ? t("backupAssets.recovery.target.rootNeedsNode")
                      : roots.status === "loading"
                        ? t("backupAssets.recovery.target.rootsLoading")
                        : t("backupAssets.recovery.target.rootPlaceholder")}
                  </option>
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
                  <OptionsNotice
                    message={t(roots.error === "node_unavailable"
                      ? "backupAssets.recovery.target.rootsNodeUnavailable"
                      : "backupAssets.recovery.target.rootsError")}
                    onRetry={retryRoots}
                    focusTarget={targetRef}
                  />
                ) : null}
              </div>
            </div>
          ) : null}

          {byPath && selectedNode !== null ? (
            <div className="grid min-w-0 gap-1">
              <label htmlFor={`${fieldId}-path`} className="text-xs font-medium">
                {t("backupAssets.guided.form.path")}
              </label>
              <Input
                id={`${fieldId}-path`}
                value={absoluteDestination}
                readOnly={Boolean(currentRequest)}
                onChange={(event) => {
                  setAbsoluteDestination(event.target.value);
                  dismiss();
                }}
                placeholder="/opt/kuma-restored"
                spellCheck={false}
                autoCapitalize="off"
                autoComplete="off"
                className="font-mono"
                aria-invalid={pathIssueShown}
                aria-describedby={pathIssueShown ? `${pathErrorId} ${pathHintId}` : pathHintId}
              />
              {pathIssueShown ? (
                <p id={pathErrorId} className="text-xs text-[hsl(var(--destructive-text))]">
                  {t(`backupAssets.guided.form.pathIssue.${absoluteIssue}`)}
                </p>
              ) : null}
              <div id={pathHintId} className="grid gap-1 text-xs text-muted-foreground">
                {absoluteIssue === null ? (
                  <p className="min-w-0">
                    {t("backupAssets.guided.form.directoryPreview")}{" "}
                    <span className="break-all font-mono text-foreground">{`${selectedNode.name} · ${absoluteDestination}`}</span>
                  </p>
                ) : null}
                <p>{t(splitActive ? "backupAssets.guided.split.appPathHint" : "backupAssets.guided.form.pathHint", { node: selectedNode.name })}</p>
                <p>{t("backupAssets.guided.form.pathRules")}</p>
              </div>
            </div>
          ) : isResumedSplit ? (
            <div className="grid min-w-0 gap-1">
              <p className="text-xs font-medium">{t("backupAssets.guided.split.summaryApp")}</p>
              {resumedAppPath !== "" ? (
                <p className="break-all rounded-md border border-border bg-muted/30 px-2.5 py-2 font-mono text-sm text-foreground">
                  {`${selectedNode?.name ?? t("backupAssets.guided.split.summaryNodeFallback", { id: resume!.plan.targetNodeId })} · ${resumedAppPath}`}
                </p>
              ) : (
                <InlineAlert tone="warning">{t("backupAssets.guided.split.splitTargetDrift")}</InlineAlert>
              )}
            </div>
          ) : direct || (roots.status === "ready" && roots.items.length > 0) ? (
            <div className="grid min-w-0 gap-1">
              <label htmlFor={`${fieldId}-directory`} className="text-xs font-medium">
                {t("backupAssets.guided.form.directory")}
              </label>
              <Input
                id={`${fieldId}-directory`}
                value={destination}
                onChange={(event) => {
                  setDestination(event.target.value);
                  dismiss();
                }}
                spellCheck={false}
                autoCapitalize="off"
                autoComplete="off"
                className="font-mono"
                aria-invalid={destinationIssue !== null}
                aria-describedby={destinationIssue === null ? directoryHintId : `${directoryErrorId} ${directoryHintId}`}
              />
              {destinationIssue !== null ? (
                <p id={directoryErrorId} className="text-xs text-[hsl(var(--destructive-text))]">
                  {t(`backupAssets.guided.form.directoryIssue.${destinationIssue}`)}
                </p>
              ) : null}
              <div id={directoryHintId} className="grid gap-1 text-xs text-muted-foreground">
                {selectedRoot !== null && destinationIssue === null ? (
                  <p className="min-w-0">
                    {t("backupAssets.guided.form.directoryPreview")}{" "}
                    <span className="break-all font-mono text-foreground">{`${selectedRoot.label} / ${destination}`}</span>
                  </p>
                ) : null}
                <p>{t("backupAssets.guided.form.directoryHint")}</p>
              </div>
            </div>
          ) : null}

          {isResumedSplit && resume?.plan.databaseTarget !== undefined ? (
            <DatabaseTargetSummary
              target={resume.plan.databaseTarget}
              nodes={availableNodes}
              checked={false}
            />
          ) : canSplit ? (
            <DatabaseTargetFields
              name={`${fieldId}-split`}
              value={databaseTarget}
              onChange={(next) => {
                setDatabaseTarget(next);
                dismiss();
              }}
              applicationNodeId={selectedNode?.id ?? null}
              nodes={availableNodes}
              disabled={locked}
            />
          ) : null}
        </fieldset>

        {sourceValid ? (
          <fieldset ref={launchRef} tabIndex={-1} className="grid min-w-0 scroll-mt-16 gap-2 outline-none" disabled={locked}>
            <legend className="mb-1 text-sm font-semibold">{t("backupAssets.guided.form.afterLegend")}</legend>
            {launch.load.status === "loading" ? (
              <p className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
                <Loader2 aria-hidden className="size-3.5 shrink-0 animate-spin motion-reduce:animate-none" />
                {t("backupAssets.guided.launch.checking")}
              </p>
            ) : launch.load.status === "empty_recovery_tree" ? (
              <InlineAlert tone="critical">{t("backupAssets.guided.error.empty_recovery_tree")}</InlineAlert>
            ) : launch.load.status === "error" ? (
              <OptionsNotice message={t("guidedPreflight.launch.error")} onRetry={launch.retry} focusTarget={launchRef} />
            ) : launchOptions?.status === "supported" ? (
              <p className="text-sm text-muted-foreground">
                {t(splitActive
                  ? "backupAssets.guided.split.orderHint"
                  : launchOptions.method === "postgres_cluster"
                    ? "backupAssets.batch.legacyCluster.title"
                    : "guidedPreflight.launch.supported")}
              </p>
            ) : launchOptions !== null ? (
              <p className="text-sm text-muted-foreground">
                {t(launchOptions.status === "unsupported" && launchOptions.method === "docker_compose"
                  ? "backupAssets.guided.launch.unsupportedCompose"
                  : "backupAssets.guided.launch.filesOnly")}
                {launchOptions.status === "unrecognized" && !entryIds?.length ? (
                  <span className="mt-1 block break-words">{t("backupAssets.batch.inventory.sqlSelection")}</span>
                ) : null}
              </p>
            ) : null}
          </fieldset>
        ) : null}

        {review !== null && selectedNode !== null ? (
          <section
            ref={reviewRef}
            tabIndex={-1}
            aria-labelledby={`${fieldId}-review-title`}
            className="grid min-w-0 scroll-mt-16 gap-4 rounded-lg border border-border bg-muted/30 p-4 outline-none focus-visible:ring-[3px] focus-visible:ring-ring/35"
          >
            {!reviewSplit ? <p className="text-xs text-muted-foreground">{t("guidedPreflight.review.intro")}</p> : null}
            <GuidedReviewSummary
              review={review}
              scope={(
                <>
                  {scope}
                  <SelectedEntryNames entryIds={entryIds} names={entryNames} />
                </>
              )}
              target={byPath
                ? `${selectedNode.name} · ${absoluteDestination}`
                : isResumedSplit
                  ? `${selectedNode.name} · ${review.applicationAbsoluteDestination ?? resumedAppPath}`
                  : `${selectedNode.name} · ${selectedRoot?.label ?? ""} / ${destination}`}
              databaseScope={reviewSplit ? undefined : finish === "compose" || review.clusterOnly ? databaseScope : undefined}
              databaseTarget={review.databaseTarget}
              nodes={availableNodes}
            />
            {reviewSplit && review.preview.status === "unknown" ? null : (
              <GuidedPreviewFacts preview={review.preview} onRetry={() => void retryPreview()} />
            )}
            {expired ? <InlineAlert tone="warning">{t("guidedPreflight.review.expired")}</InlineAlert> : null}
            {reviewSplit ? (
              <div className="grid min-w-0 gap-2">
                {portConflict ? <InlineAlert tone="warning">{t("guidedPreflight.finish.portsConflict")}</InlineAlert> : null}
                {platformIncompatible ? <InlineAlert tone="warning">{t("guidedPreflight.preview.platformBlocked")}</InlineAlert> : null}
                {splitPortsMissing ? (
                  <InlineAlert tone="warning">
                    <span className="block">{t("backupAssets.guided.split.ports.missing")}</span>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="mt-2"
                      disabled={!reviewing || expired}
                      onClick={() => void retryPreview()}
                    >
                      {t("common.retry")}
                    </Button>
                  </InlineAlert>
                ) : null}
                {finish === null && review.preview.status !== "loading" && !splitPortsMissing ? (
                  <InlineAlert tone="warning">
                    {t(review.preview.status === "ready" && !review.preview.preview.composeAvailable
                      ? "backupAssets.guided.split.composeRequired"
                      : "backupAssets.guided.split.previewBlocked")}
                    {review.preview.status === "unknown" ? (
                      <Button type="button" size="sm" variant="outline" className="mt-2 block"
                        disabled={!reviewing || expired} onClick={() => void retryPreview()}>
                        {t("common.retry")}
                      </Button>
                    ) : null}
                  </InlineAlert>
                ) : null}
                <InlineAlert tone="info" live={false}>
                  <span className="block">{t("backupAssets.guided.split.fixedModeHint")}</span>
                  <span className="mt-1 block">{t("backupAssets.guided.split.ports.databaseNone")}</span>
                  {splitApplicationPorts !== undefined && splitApplicationPorts.length === 0 ? (
                    <span className="mt-1 block">{t("backupAssets.guided.split.ports.none")}</span>
                  ) : null}
                </InlineAlert>
              </div>
            ) : review.clusterOnly ? (
              <LegacyClusterSelection
                disabled={!reviewing || expired}
                value={databaseScope === "cluster"}
                onChange={(selected) => setDatabaseScopeChoice({ planId: review.planId, scope: selected ? "cluster" : null })}
              />
            ) : (
            <fieldset className="grid min-w-0 gap-2" disabled={!reviewing || expired}>
              <legend className="mb-1 text-sm font-semibold">{t("guidedPreflight.finish.legend")}</legend>
              {finishOptions.map((option) => (
                <label
                  key={option}
                  className="flex min-w-0 cursor-pointer items-start gap-2.5 rounded-md border border-border/70 bg-background p-3 transition-colors has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5 has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-80"
                >
                  <input
                    type="radio"
                    name={`${fieldId}-finish`}
                    value={option}
                    checked={finish === option}
                    onChange={() => {
                      setFinishChoice({ planId: review.planId, finish: option });
                      if (option !== "compose") setDatabaseScopeChoice(null);
                    }}
                    aria-label={t(`guidedPreflight.finish.${option}`)}
                    aria-describedby={`${fieldId}-finish-${option}`}
                    className="mt-0.5 shrink-0"
                  />
                  <span className="grid min-w-0 gap-0.5">
                    <span className="text-sm font-medium">{t(`guidedPreflight.finish.${option}`)}</span>
                    <span id={`${fieldId}-finish-${option}`} className="text-xs text-muted-foreground">
                      {t(`guidedPreflight.finish.${option}Hint`)}
                    </span>
                  </span>
                </label>
              ))}
              {portConflict ? <InlineAlert tone="warning">{t("guidedPreflight.finish.portsConflict")}</InlineAlert> : null}
              {platformIncompatible ? <InlineAlert tone="warning">{t("guidedPreflight.preview.platformBlocked")}</InlineAlert> : null}
              {finish === "engine" && review.preview.status !== "ready" ? (
                <InlineAlert tone="warning">{t("guidedPreflight.finish.engineUnchecked")}</InlineAlert>
              ) : null}
              {finish === "compose" ? (
                <InlineAlert tone="info" live={false}>
                  <span className="block">{t("guidedPreflight.finish.composeFiles")}</span>
                  <span className="mt-1 block">{t("guidedPreflight.finish.composeKeeps")}</span>
                </InlineAlert>
              ) : null}
            </fieldset>
            )}
            {!reviewSplit && finish === "compose" ? (
              <GuidedDatabaseScopeSelection
                disabled={!reviewing || expired}
                value={databaseScope}
                onChange={(scope) => setDatabaseScopeChoice({ planId: review.planId, scope })}
              />
            ) : null}
          </section>
        ) : null}

        <div
          ref={statusRef}
          tabIndex={-1}
          className="min-w-0 rounded-lg outline-none empty:hidden focus-visible:ring-[3px] focus-visible:ring-ring/35"
        >
          {pending && state.status === "planning_unknown" && state.reason === "split_target_drift" ? (
            <InlineAlert tone="warning" live={false}>{t("backupAssets.guided.split.splitTargetDrift")}</InlineAlert>
          ) : null}
          {pending ? <PlanReceipt item={pending} onRetired={onCancel} onResume={(next) => onResume(next,
            byPath ? guidedAbsoluteLeaf(absoluteDestination) : isResumedSplit ? resumedAppLeaf : destination)} />
            : launch.load.status === "empty_recovery_tree" && state.status === "error" && state.error === "empty_recovery_tree"
              ? null
              : (
                <GuidedStartStatus
                  state={state}
                  onCheck={checkOutcome}
                  refusalSeconds={refusal?.seconds}
                  refusalPresent={Boolean(refusal)}
                  running={running}
                  onChangeDatabaseNode={() => focusAfterSplitAction("node", false)}
                  onCancelSplit={() => focusAfterSplitAction("toggle", true)}
                />
              )}
        </div>
      </div>

      <div className="grid shrink-0 gap-2 border-t border-border bg-card px-6 py-3">
        {reviewSplit && selectedNode !== null && splitHasPorts ? (
          <ApplicationPortList
            id={portListId}
            groups={[{ label: selectedNode.name, ports: splitApplicationPorts }]}
          />
        ) : null}
        <div className="flex flex-wrap justify-end gap-2">
          {onCancel ? (
            <Button type="button" variant="outline" onClick={onCancel} disabled={running && !scanning}>
              {t("common.cancel")}
            </Button>
          ) : null}
          {reviewing ? (
            <Button
              type="button"
              variant="outline"
              onClick={edit}
            >
              {t("guidedPreflight.review.edit")}
            </Button>
          ) : null}
          {reviewing && (expired || portConflict || (reviewSplit && platformIncompatible)) ? (
            <Button type="button" variant="outline" disabled={emptyRecoveryTree} onClick={checkCurrent}>{t("guidedPreflight.review.recheck")}</Button>
          ) : null}
          {review !== null ? (
            <Button
              type="submit"
              className={reviewSplit && splitHasPorts ? "w-full sm:w-auto" : undefined}
              loading={state.status === "running"}
              disabled={!canConfirm}
              aria-describedby={splitHasPorts ? portListId : undefined}
            >
              {t(review.clusterOnly && databaseScope === "cluster" ? "backupAssets.batch.legacyCluster.import"
                : reviewSplit && splitHasPorts ? "backupAssets.guided.split.ports.singleSubmit"
                  : finish === "files" ? "backupAssets.guided.form.submitFiles" : "backupAssets.guided.form.submitStart")}
            </Button>
          ) : (
            <Button type="submit" loading={running && state.status === "running"} disabled={!canCheck}>
              {t("guidedPreflight.form.submitCheck")}
            </Button>
          )}
        </div>
        {state.status === "idle" ? (
          <p className="text-xs text-muted-foreground sm:text-right">{t("guidedPreflight.form.checkHint")}</p>
        ) : reviewing && !expired ? (
          <p className="text-xs text-muted-foreground sm:text-right">
            {t(reviewSplit ? "backupAssets.guided.split.stepUpHint" : "backupAssets.guided.form.submitHint")}
          </p>
        ) : null}
      </div>
    </form>
  );
}

function SummaryRow({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid min-w-0 gap-0.5 sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-3">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="min-w-0 break-words text-sm">{children}</dd>
    </div>
  );
}

const MAX_LISTED_NAMES = 5;

/** The first selected names, then how many more there are; an entry without a known name only counts. */
function SelectedEntryNames({ entryIds, names }: Pick<GuidedRecoveryFormProps, "entryIds"> & { names?: ReadonlyMap<string, string> }) {
  const { t } = useTranslation();
  const listed = (entryIds ?? []).flatMap((id) => {
    const name = names?.get(id);
    return name === undefined ? [] : [{ id, name }];
  }).slice(0, MAX_LISTED_NAMES);
  if (entryIds === undefined || listed.length === 0) return null;
  return (
    <ul className="mt-1 grid min-w-0 gap-0.5 text-xs" aria-label={t("guidedPreflight.review.selectedNames")}>
      {listed.map(({ id, name }) => <li key={id} className="min-w-0 [overflow-wrap:anywhere]">{name}</li>)}
      {entryIds.length > listed.length ? (
        <li className="text-muted-foreground">{t("guidedPreflight.review.moreNames", { count: entryIds.length - listed.length })}</li>
      ) : null}
    </ul>
  );
}

/** Only facts the check established; anything without a basis says so instead of guessing. */
function GuidedReviewSummary({
  review,
  scope,
  target,
  databaseScope,
  databaseTarget,
  nodes,
}: {
  review: GuidedReview;
  scope: ReactNode;
  target: string;
  databaseScope?: GuidedDatabaseScope | null;
  databaseTarget?: RecoveryDatabaseTarget;
  nodes?: readonly RecoveryTargetNode[];
}) {
  const { t } = useTranslation();
  const unknown = <span className="text-muted-foreground">{t("guidedPreflight.review.unknown")}</span>;
  const available = review.preview.status === "ready" ? review.preview.preview.availableBytes : null;
  const needed = formatBytes(review.estimatedBytes);
  const isSplit = databaseTarget !== undefined;
  return (
    <div className="grid min-w-0 gap-2">
      <dl className="grid min-w-0 gap-2">
        <SummaryRow label={t("guidedPreflight.review.source")}>{scope}</SummaryRow>
        <SummaryRow label={t("guidedPreflight.review.entries")}>
          {t("guidedPreflight.review.entriesValue", { count: review.estimatedItems, size: needed })}
        </SummaryRow>
        <SummaryRow label={t(isSplit ? "backupAssets.guided.split.summaryApp" : "guidedPreflight.review.target")}>
          <span className="break-all font-mono">{target}</span>
          <span className="block text-xs text-muted-foreground">{t("guidedPreflight.review.newFolderOnly")}</span>
        </SummaryRow>
      </dl>
      {isSplit ? (
        <DatabaseTargetSummary target={databaseTarget} nodes={nodes ?? []} checked />
      ) : null}
      <dl className="grid min-w-0 gap-2">
        <SummaryRow label={t("guidedPreflight.review.space")}>
          {isSplit ? (
            <span className="text-muted-foreground">{t("backupAssets.guided.split.spaceSkipped")}</span>
          ) : available === null ? unknown : available < review.estimatedBytes ? (
            <span className="text-[hsl(var(--warning-text))]">
              {t("guidedPreflight.review.spaceShort", { available: formatBytes(available), needed })}
            </span>
          ) : t("guidedPreflight.review.spaceValue", { available: formatBytes(available), needed })}
        </SummaryRow>
        <SummaryRow label={t("guidedPreflight.review.duration")}>{unknown}</SummaryRow>
        <SummaryRow label={t("guidedPreflight.review.validUntil")}>
          {review.validUntil === null
            ? unknown
            : t("guidedPreflight.review.validUntilValue", { time: formatTimeOnly(new Date(review.validUntil).toISOString()) })}
        </SummaryRow>
        {databaseScope !== undefined ? (
          <SummaryRow label={t("backupAssets.batch.databaseScope.summaryLabel")}>
            {t(`backupAssets.batch.databaseScope.${databaseScope ?? "none"}`)}
          </SummaryRow>
        ) : null}
      </dl>
    </div>
  );
}

/** What the target reported about starting the app; an unknown preview offers a read-only retry and no start. */
function GuidedPreviewFacts({ preview, onRetry }: { preview: GuidedPreviewLoad; onRetry: () => void }) {
  const { t } = useTranslation();
  const unknown = <span className="text-muted-foreground">{t("guidedPreflight.review.unknown")}</span>;
  let body: ReactNode;
  switch (preview.status) {
    case "skipped":
    case "not_checked":
      body = (
        <p className="text-sm text-muted-foreground">
          {t(preview.status === "skipped" ? "guidedPreflight.preview.skipped" : "guidedPreflight.preview.notChecked")}
        </p>
      );
      break;
    case "loading":
      body = (
        <p className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
          <Loader2 aria-hidden className="size-3.5 shrink-0 animate-spin motion-reduce:animate-none" />
          {t("guidedPreflight.preview.loading")}
        </p>
      );
      break;
    case "unknown":
      body = (
        <InlineAlert tone="warning">
          <span className="block">{t("guidedPreflight.preview.unknown")}</span>
          <Button type="button" size="sm" variant="outline" className="mt-2" onClick={onRetry}>
            {t("common.retry")}
          </Button>
        </InlineAlert>
      );
      break;
    case "ready": {
      const { composeAvailable, portsAvailable, services } = preview.preview;
      body = (
        <div className="grid min-w-0 gap-2">
          <dl className="grid min-w-0 gap-2">
            <SummaryRow label={t("guidedPreflight.preview.compose")}>
              {t(composeAvailable ? "guidedPreflight.preview.composeYes" : "guidedPreflight.preview.composeNo")}
            </SummaryRow>
            <SummaryRow label={t("guidedPreflight.preview.ports")}>
              {portsAvailable === null ? unknown : portsAvailable ? t("guidedPreflight.preview.portsOk") : (
                <span className="text-[hsl(var(--warning-text))]">{t("guidedPreflight.preview.portsConflict")}</span>
              )}
            </SummaryRow>
          </dl>
          <GuidedImageFacts preview={preview.preview} />
          <dl className="grid min-w-0 gap-2">
            <SummaryRow label={t("guidedPreflight.preview.services")}>
              {services === null ? unknown : services.length === 0 ? t("guidedPreflight.preview.servicesNone") : (
                <span className="break-all font-mono">{services.join(", ")}</span>
              )}
            </SummaryRow>
          </dl>
        </div>
      );
      break;
    }
  }
  return (
    <div className="grid min-w-0 gap-2">
      <h4 className="text-xs font-semibold uppercase tracking-wide text-muted-foreground">{t("guidedPreflight.preview.title")}</h4>
      {body}
    </div>
  );
}

function GuidedStartStatus({
  state,
  onCheck,
  refusalSeconds,
  refusalPresent,
  running,
  onChangeDatabaseNode,
  onCancelSplit,
}: {
  state: GuidedStartState;
  onCheck: () => void;
  refusalSeconds?: number;
  refusalPresent: boolean;
  running: boolean;
  onChangeDatabaseNode: () => void;
  onCancelSplit: () => void;
}) {
  const { t } = useTranslation();
  switch (state.status) {
    case "idle":
    case "review":
      return null;
    case "running":
      return (
        <div role="status" className="grid gap-1">
          <p className="flex items-center gap-2 text-sm">
            <Loader2 aria-hidden className="size-4 shrink-0 animate-spin motion-reduce:animate-none" />
            {t(state.step === "previewing" ? "guidedPreflight.step.previewing" : `backupAssets.guided.step.${state.step}`)}
          </p>
          {state.step === "scanning" ? (
            <p className="pl-6 text-xs text-muted-foreground">{t("backupAssets.guided.scan.hint")}</p>
          ) : null}
        </div>
      );
    case "planning_unknown":
      return (
        <InlineAlert tone="warning" title={t("backupAssets.recovery.planningUnknown.title")}>
          {state.reason === "split_target_drift" ? (
            <p className="mb-2">{t("backupAssets.guided.split.splitTargetDrift")}</p>
          ) : null}
          <p>{t("backupAssets.recovery.planningUnknown.body")}</p>
        </InlineAlert>
      );
    case "blocked":
      return (
        <InlineAlert tone="critical" title={t("backupAssets.guided.blocked.title")}>
          <ul className="grid list-disc gap-1 pl-4">
            {state.reasons.map((reason) => <li key={reason}>{t(`backupAssets.recovery.preflight.reasons.${reason}`)}</li>)}
          </ul>
          <p className="mt-2">{t("backupAssets.recovery.preflight.recheckHint")}</p>
          <p className="mt-2">{t("backupAssets.guided.nothingWritten")}</p>
        </InlineAlert>
      );
    case "error":
      if (state.error === "split_target_unavailable") {
        const disabled = running || Boolean(refusalSeconds);
        return (
          <InlineAlert tone="critical" title={t("backupAssets.guided.split.rejectedTitle")} live={false}>
            <p>{t("backupAssets.guided.split.rejectedBody")}</p>
            {refusalPresent ? (
              <p className="mt-2 text-xs">
                {refusalSeconds
                  ? t("backupAssets.recovery.receipt.retireLimited", { seconds: refusalSeconds })
                  : t("backupAssets.recovery.receipt.retireRetry")}
              </p>
            ) : state.retirement === "unknown" || state.retirement === "not_sent" ? (
              <p className="mt-2 text-xs">
                {t(state.retirement === "unknown"
                  ? "backupAssets.recovery.receipt.retireUnknown"
                  : "backupAssets.recovery.receipt.retireNotSent")}
              </p>
            ) : null}
            <div className="mt-3 flex flex-wrap gap-2">
              <Button type="button" size="sm" variant="outline" disabled={disabled} onClick={onChangeDatabaseNode}>
                {t("backupAssets.guided.split.changeDatabaseNode")}
              </Button>
              <Button type="button" size="sm" variant="outline" disabled={disabled} onClick={onCancelSplit}>
                {t("backupAssets.guided.split.cancelSplit")}
              </Button>
            </div>
          </InlineAlert>
        );
      }
      if (state.error === "preflight_unavailable") {
        return <InlineAlert tone="critical">{t("backupAssets.recovery.preflight.unavailable")}</InlineAlert>;
      }
      if (state.error === "source_proof_missing") {
        return (
          <InlineAlert tone="critical" title={t("backupAssets.guided.sourceProofMissing.title")}>
            <p>{t("backupAssets.guided.sourceProofMissing.body")}</p>
            <p className="mt-2">{t("backupAssets.guided.nothingWritten")}</p>
          </InlineAlert>
        );
      }
      return (
        <InlineAlert tone="critical">
          {t(
            backupStepUpErrorKey(state.error) ?? `backupAssets.guided.error.${state.error}`,
            state.retryInSeconds === undefined ? undefined : { count: state.retryInSeconds },
          )}
        </InlineAlert>
      );
    case "unknown":
      return (
        <InlineAlert tone="warning">
          <span className="block">
            {t(state.noJobYet ? "backupAssets.guided.unknown.noJobYet" : "backupAssets.guided.unknown.body")}
          </span>
          <Button type="button" size="sm" variant="outline" className="mt-2" loading={state.checking} onClick={onCheck}>
            {t("backupAssets.guided.unknown.check")}
          </Button>
        </InlineAlert>
      );
    case "accepted":
      return <InlineAlert tone="success">{t("backupAssets.guided.accepted")}</InlineAlert>;
  }
}
