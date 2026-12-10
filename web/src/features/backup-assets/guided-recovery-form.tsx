import { useId, useMemo, useRef, useState, type FormEvent, type RefObject } from "react";
import { Loader2 } from "lucide-react";
import { useTranslation } from "react-i18next";

import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Input } from "@/components/ui/input";
import { useAuth } from "@/context/auth-context.hooks";
import type { SessionExpiryReturn } from "@/lib/api/core";
import { guidedAbsoluteDestinationProblem } from "@/lib/api/guided-recovery-api";

import { backupSensitiveBlock, backupSensitiveRuntime, backupStepUpErrorKey } from "./backup-sensitive-runtime";
import {
  defaultGuidedDestination,
  guidedDestinationIssue,
  guidedSourceKey,
  validGuidedSource,
  type GuidedRecoveryRoute,
  type GuidedRecoverySource,
} from "./guided-recovery-model";
import { useGuidedLaunchOptions, useGuidedRecoveryStart, type GuidedStartState } from "./use-guided-recovery-start";
import { useRecoveryTargetOptions } from "./use-recovery-target-options";

export type { GuidedRecoveryRoute } from "./guided-recovery-model";

export interface GuidedRecoveryFormProps {
  repositoryId: string;
  recoveryPointId: string;
  generationId: string;
  /** Already-safe display label of the exact recovery point. */
  recoveryPointLabel: string;
  /** Same-point entry subset; undefined restores the whole exact recovery point. */
  entryIds?: readonly string[];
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
 * destination or, on a node without any, at one full path whose parent already exists. Before Start it only
 * reads target choices and source launch options; one Start click then plans, preflights, asks for one
 * authenticator code and starts.
 */
export function GuidedRecoveryForm({
  repositoryId,
  recoveryPointId,
  generationId,
  recoveryPointLabel,
  entryIds,
  onRouteChange,
  onBeforeDispatch,
  onDispatchRejected,
  onCancel,
}: GuidedRecoveryFormProps) {
  const { t } = useTranslation();
  const fieldId = useId();
  const { token, role, totpEnabled, authTransitioning } = useAuth();
  const source = useMemo<GuidedRecoverySource>(() => ({
    repositoryId, recoveryPointId, catalogGenerationId: generationId, entryIds,
  }), [entryIds, generationId, recoveryPointId, repositoryId]);
  const sourceKey = guidedSourceKey(source);
  const isAdmin = role === "admin";
  const sourceValid = validGuidedSource(source);

  const [nodeId, setNodeId] = useState<number | null>(null);
  const [rootId, setRootId] = useState("");
  const [destination, setDestination] = useState(() => defaultGuidedDestination(new Date()));
  // Kept in memory only: never written to the route or browser storage.
  const [absoluteDestination, setAbsoluteDestination] = useState("");
  const [startChoice, setStartChoice] = useState<{ key: string; checked: boolean } | null>(null);
  const { nodes, roots, retryNodes, retryRoots } = useRecoveryTargetOptions(nodeId);
  const launch = useGuidedLaunchOptions(source, isAdmin && sourceValid);
  const { state, start, checkOutcome, dismiss } = useGuidedRecoveryStart(source, {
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
  const startSupported = launchOptions?.status === "supported";
  const startAfterRestore = startSupported && (startChoice?.key === sourceKey ? startChoice.checked : true);
  const destinationIssue = guidedDestinationIssue(destination);
  // A node whose registered destinations loaded and are empty is restored to by full path instead.
  const byPath = selectedNode !== null && roots.status === "ready" && roots.items.length === 0;
  const absoluteIssue = guidedAbsoluteDestinationProblem(absoluteDestination);
  const stepUpBlock = backupSensitiveBlock(backupSensitiveRuntime(token, totpEnabled, authTransitioning));

  const running = state.status === "running" || (state.status === "unknown" && state.checking);
  // Leaving while the scan is awaited only stops this dialog's waiting; nothing has been planned or verified.
  const scanning = state.status === "running" && state.step === "scanning";
  const locked = running || state.status === "accepted" || state.status === "unknown";
  const coolingDown = state.status === "error" && state.retryInSeconds !== undefined;
  // Always mounted so Start can hand it to the verification prompt as its return focus: the Start button is
  // disabled while running, so without it a closed prompt drops focus outside this form.
  const statusRef = useRef<HTMLDivElement>(null);
  const targetRef = useRef<HTMLFieldSetElement>(null);
  const launchRef = useRef<HTMLFieldSetElement>(null);
  const targetReady = byPath ? absoluteIssue === null : selectedRoot !== null && destinationIssue === null;
  const canSubmit = isAdmin && sourceValid && stepUpBlock === null && !locked && !coolingDown &&
    selectedNode !== null && targetReady && launch.load.status !== "loading";

  // The same request always maps to the same plan key, so starting again after a long scan resumes it.
  const startCurrent = () => {
    if (!canSubmit || selectedNode === null) return;
    const target = byPath
      ? { kind: "path" as const, absoluteDestination }
      : selectedRoot !== null ? { kind: "root" as const, rootId: selectedRoot.rootId, destination } : null;
    if (target === null) return;
    void start({ source, targetNodeId: selectedNode.id, target, startAfterRestore }, statusRef.current ?? undefined);
  };
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    startCurrent();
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
  const startHintId = `${fieldId}-start-hint`;

  return (
    <form className="grid min-w-0 gap-5" onSubmit={submit} noValidate aria-busy={running}>
      <p className="break-words text-sm text-muted-foreground">{scope}</p>
      {!sourceValid ? <InlineAlert tone="critical">{t("backupAssets.guided.form.invalidSource")}</InlineAlert> : null}
      <StepUpPrerequisiteNotice />

      <fieldset ref={targetRef} tabIndex={-1} className="grid min-w-0 gap-3 outline-none" disabled={locked}>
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
              disabled={nodes.status !== "ready" || nodes.items.length === 0}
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

        {!byPath ? (
          <div className="grid min-w-0 gap-1">
            <label className="grid gap-1 text-xs font-medium">
              {t("backupAssets.recovery.target.root")}
              <select
                value={selectedRoot === null ? "" : selectedRoot.rootId}
                onChange={(event) => {
                  setRootId(event.target.value);
                  dismiss();
                }}
                disabled={roots.status !== "ready" || roots.items.length === 0}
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
              <p>{t("backupAssets.guided.form.pathHint", { node: selectedNode.name })}</p>
              <p>{t("backupAssets.guided.form.pathRules")}</p>
            </div>
          </div>
        ) : roots.status === "ready" && roots.items.length > 0 ? (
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
      </fieldset>

      {sourceValid ? (
        <fieldset ref={launchRef} tabIndex={-1} className="grid min-w-0 gap-2 outline-none" disabled={locked}>
          <legend className="mb-1 text-sm font-semibold">{t("backupAssets.guided.form.afterLegend")}</legend>
          {launch.load.status === "loading" ? (
            <p className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
              <Loader2 aria-hidden className="size-3.5 shrink-0 animate-spin motion-reduce:animate-none" />
              {t("backupAssets.guided.launch.checking")}
            </p>
          ) : launch.load.status === "error" ? (
            <OptionsNotice message={t("backupAssets.guided.launch.error")} onRetry={launch.retry} focusTarget={launchRef} />
          ) : startSupported ? (
            <div className="flex min-w-0 items-start gap-3">
              <Checkbox
                id={`${fieldId}-start`}
                className="mt-0.5"
                checked={startAfterRestore}
                onCheckedChange={(value) => setStartChoice({ key: sourceKey, checked: value === true })}
                aria-describedby={startHintId}
              />
              <div className="grid min-w-0 gap-1">
                <label htmlFor={`${fieldId}-start`} className="text-sm font-medium">
                  {t("backupAssets.guided.launch.start")}
                </label>
                <p id={startHintId} className="text-xs text-muted-foreground">{t("backupAssets.guided.launch.startHint")}</p>
              </div>
            </div>
          ) : launchOptions !== null ? (
            <p className="text-sm text-muted-foreground">
              {t(launchOptions.status === "unsupported" && launchOptions.method === "docker_compose"
                ? "backupAssets.guided.launch.unsupportedCompose"
                : "backupAssets.guided.launch.filesOnly")}
            </p>
          ) : null}
        </fieldset>
      ) : null}

      <div
        ref={statusRef}
        tabIndex={-1}
        className="min-w-0 rounded-lg outline-none empty:hidden focus-visible:ring-[3px] focus-visible:ring-ring/35"
      >
        <GuidedStartStatus state={state} onCheck={checkOutcome} />
      </div>

      <div className="grid gap-2">
        <div className="flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
          {onCancel ? (
            <Button type="button" variant="outline" onClick={onCancel} disabled={running && !scanning}>
              {t("common.cancel")}
            </Button>
          ) : null}
          <Button type="submit" loading={running && state.status === "running"} disabled={!canSubmit}>
            {t(startAfterRestore
              ? "backupAssets.guided.form.submitStart"
              : launch.load.status === "error"
                ? "backupAssets.guided.form.submitFilesOnly"
                : "backupAssets.guided.form.submitFiles")}
          </Button>
        </div>
        {state.status === "idle" ? (
          <p className="text-xs text-muted-foreground sm:text-right">{t("backupAssets.guided.form.submitHint")}</p>
        ) : null}
      </div>
    </form>
  );
}

function GuidedStartStatus({ state, onCheck }: {
  state: GuidedStartState;
  onCheck: () => void;
}) {
  const { t } = useTranslation();
  switch (state.status) {
    case "idle":
      return null;
    case "running":
      return (
        <div role="status" className="grid gap-1">
          <p className="flex items-center gap-2 text-sm">
            <Loader2 aria-hidden className="size-4 shrink-0 animate-spin motion-reduce:animate-none" />
            {t(`backupAssets.guided.step.${state.step}`)}
          </p>
          {state.step === "scanning" ? (
            <p className="pl-6 text-xs text-muted-foreground">{t("backupAssets.guided.scan.hint")}</p>
          ) : null}
        </div>
      );
    case "blocked":
      return (
        <InlineAlert tone="critical" title={t("backupAssets.guided.blocked.title")}>
          <ul className="grid list-disc gap-1 pl-4">
            {state.reasons.map((reason) => <li key={reason}>{t(`backupAssets.guided.blocked.${reason}`)}</li>)}
          </ul>
          <p className="mt-2">{t("backupAssets.guided.nothingWritten")}</p>
        </InlineAlert>
      );
    case "error":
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
