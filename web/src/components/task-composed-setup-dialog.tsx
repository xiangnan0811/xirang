import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { Database, FolderTree, Layers, Loader2, Play, RotateCcw, Server, ShieldCheck } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogBody,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { ComposedRequestFailureAlert, ComposedSourceCheck } from "@/components/task-composed-source-status";
import {
  classifyComposedRequestError,
  RESERVED_SOURCE_INVENTORY,
  type ComposedRequestFailure,
} from "@/components/task-create-dialog.composed.utils";
import { BackupAssetsTaskContextLink } from "@/features/backup-assets/backup-assets-task-context-link";
import { backupAssetsRestoreHref } from "@/features/backup-assets/backup-assets-route-state";
import { createComposedTaskApi } from "@/lib/api/composed-task-api";
import { getAuthSessionGeneration } from "@/lib/api/core";
import type { BackupSource, ComposedPreflightResult, NodeRecord, TaskRecord } from "@/types/domain";

const composedApi = createComposedTaskApi();

const KIND_ICON = {
  files: FolderTree,
  sqlite: Database,
  postgres: Server,
} satisfies Record<BackupSource["kind"], typeof FolderTree>;

type CheckState =
  | { key: string; result: ComposedPreflightResult }
  | { key: string; failure: ComposedRequestFailure };

type TaskComposedSetupDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  task: TaskRecord | null;
  token: string | null;
  /** Optional node list for resolving per-source node names in v2 tasks. */
  nodes?: NodeRecord[];
  /** Shown right after creation: the task was saved paused. */
  justCreated?: boolean;
  /** Refreshes the inventory after activation or a revision conflict. */
  onActivated: () => void | Promise<void>;
  /** Existing resume action; only invoked on the user's explicit choice. */
  onResume?: (taskId: number) => Promise<void>;
  onCloseAutoFocus?: DialogCloseAutoFocus;
};

/** Saved config + node + revision: a check answer is valid only for this exact task state. */
function setupKey(task: TaskRecord): string {
  return JSON.stringify([task.id, task.nodeId, task.revision ?? "", task.backupSources ?? null]);
}

export function TaskComposedSetupDialog({
  open,
  onOpenChange,
  task,
  token,
  nodes = [],
  justCreated = false,
  onActivated,
  onResume,
  onCloseAutoFocus,
}: TaskComposedSetupDialogProps) {
  const { t } = useTranslation();
  const [check, setCheck] = useState<CheckState | null>(null);
  const [checking, setChecking] = useState(false);
  const [activating, setActivating] = useState(false);
  const [activationFailure, setActivationFailure] = useState<ComposedRequestFailure | null>(null);
  const [activatedTask, setActivatedTask] = useState<TaskRecord | null>(null);
  const [resuming, setResuming] = useState(false);
  const [trackedTaskId, setTrackedTaskId] = useState<number | null>(task?.id ?? null);
  const [trackedOpen, setTrackedOpen] = useState(open);
  const sessionRef = useRef(0);
  const nextStepRef = useRef<HTMLDivElement | null>(null);

  const taskId = task?.id ?? null;
  if (trackedTaskId !== taskId || trackedOpen !== open) {
    setTrackedTaskId(taskId);
    setTrackedOpen(open);
    setCheck(null);
    setChecking(false);
    setActivating(false);
    setActivationFailure(null);
    setActivatedTask(null);
    setResuming(false);
  }

  useLayoutEffect(() => {
    sessionRef.current += 1;
  }, [taskId, open, token]);

  useEffect(() => {
    if (activatedTask) nextStepRef.current?.focus();
  }, [activatedTask]);

  if (!task) return null;

  const displayTask = activatedTask ?? task;
  const sources = displayTask.backupSources;
  const isV2 = sources?.version === 2;
  const nodeById = new Map(nodes.map((node) => [node.id, node]));
  const currentKey = setupKey(task);
  const visibleCheck = check && check.key === currentKey ? check : null;
  const checkResult = visibleCheck && "result" in visibleCheck ? visibleCheck.result : null;
  const resultById = new Map(checkResult?.sources.map((item) => [item.id, item]) ?? []);
  const busy = checking || activating || resuming;
  const revision = task.revision ?? "";
  const canActivate = !busy && !activatedTask && Boolean(sources) && Boolean(revision) && checkResult?.ready === true;
  const stillPaused = displayTask.enabled === false;
  const pausedNoticeKey = displayTask.cronSpec?.trim()
    ? "composedSources.setup.activatedPausedScheduled"
    : displayTask.cronSpec === "" && displayTask.dependsOnTaskId == null
      ? "composedSources.setup.activatedPausedManual"
      : "composedSources.setup.activatedPaused";

  const isCurrent = (session: number, generation: number) =>
    sessionRef.current === session && generation === getAuthSessionGeneration();

  const runCheck = async () => {
    if (busy || !token || !sources || activatedTask) return;
    const session = sessionRef.current;
    const generation = getAuthSessionGeneration();
    const key = currentKey;
    setChecking(true);
    setActivationFailure(null);
    try {
      const result = await composedApi.preflight(token, { nodeId: task.nodeId, backupSources: sources });
      if (isCurrent(session, generation)) setCheck({ key, result });
    } catch (error) {
      if (isCurrent(session, generation)) {
        setCheck({ key, failure: classifyComposedRequestError(error, t("composedSources.failure.generic")) });
      }
    } finally {
      if (isCurrent(session, generation)) setChecking(false);
    }
  };

  const activate = async () => {
    if (!canActivate || !token) return;
    const session = sessionRef.current;
    const generation = getAuthSessionGeneration();
    setActivating(true);
    setActivationFailure(null);
    try {
      const updated = await composedApi.activate(token, task.id, { expectedRevision: revision });
      if (!isCurrent(session, generation)) return;
      setActivatedTask(updated);
      void onActivated();
    } catch (error) {
      if (!isCurrent(session, generation)) return;
      const failure = classifyComposedRequestError(error, t("composedSources.failure.generic"));
      setActivationFailure(failure);
      if (failure.kind === "conflict") {
        setCheck(null);
        void onActivated();
      }
    } finally {
      if (isCurrent(session, generation)) setActivating(false);
    }
  };

  const resume = async () => {
    if (!onResume || busy) return;
    const session = sessionRef.current;
    setResuming(true);
    try {
      await onResume(task.id);
      if (sessionRef.current === session) onOpenChange(false);
    } finally {
      if (sessionRef.current === session) setResuming(false);
    }
  };

  const taskName = task.name || task.policyName;

  return (
    <Dialog open={open} onOpenChange={(nextOpen) => { if (!busy) onOpenChange(nextOpen); }}>
      <DialogContent size="md" onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader className="pr-10">
          <div className="flex min-w-0 items-center gap-2">
            <Layers className="size-5 shrink-0 text-primary" aria-hidden />
            <DialogTitle className="min-w-0 [overflow-wrap:anywhere]">
              {t("composedSources.setup.title", { name: taskName })}
            </DialogTitle>
          </div>
          <DialogDescription className="[overflow-wrap:anywhere]">
            {t(isV2 ? "composedSources.setup.descriptionV2" : "composedSources.setup.description", { node: task.nodeName })}
          </DialogDescription>
          <DialogCloseButton aria-label={t("common.close")} disabled={busy} />
        </DialogHeader>

        <DialogBody className="space-y-4">
          {justCreated && !activatedTask ? (
            <InlineAlert tone="success">{t("composedSources.setup.createdPaused", { id: task.id })}</InlineAlert>
          ) : null}

          {!sources ? (
            <InlineAlert tone="critical" title={t("composedSources.unreadableTitle")}>
              {t("composedSources.setup.unreadable")}
            </InlineAlert>
          ) : (
            <section aria-labelledby="composed-setup-sources-heading" className="space-y-2">
              <h3 id="composed-setup-sources-heading" className="text-sm font-medium">
                {t("composedSources.setup.sourcesHeading", { count: sources.sources.length })}
              </h3>
              <ul className="divide-y divide-border/70 rounded-lg border border-border/70">
                {sources.sources.map((source) => {
                  const Icon = KIND_ICON[source.kind];
                  const result = resultById.get(source.id);
                  const sourceNode = isV2 && "nodeId" in source ? nodeById.get(source.nodeId) : undefined;
                  const sourceNodeLabel = isV2 && "nodeId" in source
                    ? sourceNode
                      ? `${sourceNode.name} (${sourceNode.host})`
                      : t("composedSources.v2.nodeFallback", { id: source.nodeId })
                    : null;
                  const pauseTargets = isV2 && source.kind === "files" && "pauseTargets" in source && source.pauseTargets
                    ? source.pauseTargets
                    : [];
                  const pauseWriters = isV2 && source.kind === "files" && "pauseWriters" in source && source.pauseWriters === true;
                  const isLegacyPause = pauseWriters && pauseTargets.length === 0;
                  const needsPauseReconfirm = isLegacyPause || (pauseWriters && result?.status === "blocked");
                  return (
                    <li key={source.id} className="space-y-1.5 px-3 py-2.5">
                      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                        <Icon className="size-4 shrink-0 text-primary" aria-hidden />
                        <span className="text-sm font-medium">{t(`composedSources.kind.${source.kind}`)}</span>
                        <span className="font-mono text-xs text-muted-foreground">{source.id}</span>
                      </div>
                      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-0.5 text-xs">
                        {sourceNodeLabel ? (
                          <>
                            <dt className="text-muted-foreground">{t("composedSources.fields.node")}</dt>
                            <dd className="min-w-0 [overflow-wrap:anywhere]">{sourceNodeLabel}</dd>
                          </>
                        ) : null}
                        <dt className="text-muted-foreground">
                          {t(source.kind === "postgres" ? "composedSources.fields.database" : "composedSources.setup.sourceLabel")}
                        </dt>
                        <dd className="break-all font-mono">{source.kind === "postgres" ? source.database : source.path}</dd>
                        <dt className="text-muted-foreground">{t("composedSources.fields.output")}</dt>
                        <dd className="break-all font-mono">{source.output}</dd>
                        {isV2 && source.kind === "files" ? (
                          <>
                            <dt className="text-muted-foreground">{t("composedSources.v2.writerPolicyLabel")}</dt>
                            <dd className="min-w-0 [overflow-wrap:anywhere]">
                              {isLegacyPause
                                ? t("composedSources.v2.writerPolicyLegacy")
                                : pauseWriters && pauseTargets.length > 0
                                  ? t("composedSources.v2.writerPolicySelected", { count: pauseTargets.length })
                                  : t("composedSources.v2.writerPolicyRunning")}
                            </dd>
                          </>
                        ) : null}
                      </dl>
                      {result ? (
                        <ComposedSourceCheck
                          result={result}
                          sourceKind={source.kind}
                          showComposeEvidence={isV2}
                        />
                      ) : null}
                      {needsPauseReconfirm ? (
                        <InlineAlert tone="warning">
                          <p className="[overflow-wrap:anywhere]">{t("composedSources.v2.setupPauseActionHint")}</p>
                        </InlineAlert>
                      ) : null}
                    </li>
                  );
                })}
              </ul>
            </section>
          )}

          <div className="space-y-2">
            {checkResult && !activatedTask ? (
              <InlineAlert tone={checkResult.ready ? "success" : "warning"}>
                {checkResult.ready
                  ? t("composedSources.setup.readyToActivate")
                  : t("composedSources.check.someBlocked", {
                    count: checkResult.sources.filter((item) => item.status === "blocked").length,
                  })}
              </InlineAlert>
            ) : null}
            {visibleCheck && "failure" in visibleCheck ? (
              <ComposedRequestFailureAlert failure={visibleCheck.failure} action="check" />
            ) : null}
            {activationFailure ? <ComposedRequestFailureAlert failure={activationFailure} action="activate" /> : null}
          </div>

          {activatedTask ? (
            <div
              ref={nextStepRef}
              tabIndex={-1}
              className="space-y-3 rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              <InlineAlert tone="success" title={t("composedSources.setup.activatedTitle")}>
                {stillPaused ? t(pausedNoticeKey) : t("composedSources.setup.activated")}
              </InlineAlert>
              <div className="space-y-2 rounded-md border border-dashed border-border/70 px-3 py-2.5">
                <p className="text-xs leading-relaxed text-muted-foreground">
                  {t("composedSources.inventoryNote", { inventory: RESERVED_SOURCE_INVENTORY })}
                </p>
                <div className="flex flex-wrap gap-2">
                  <BackupAssetsTaskContextLink taskId={task.id} />
                  <Button size="sm" variant="ghost" asChild>
                    <Link to={backupAssetsRestoreHref(task.id)}>
                      <RotateCcw className="mr-1 size-3.5" aria-hidden />
                      {t("composedSources.openIsolatedRecovery")}
                    </Link>
                  </Button>
                </div>
              </div>
            </div>
          ) : null}
        </DialogBody>

        <DialogFooter className="flex-wrap justify-end gap-2">
          {activatedTask ? (
            <>
              <Button type="button" variant="outline" disabled={busy} onClick={() => onOpenChange(false)}>
                {stillPaused ? t("composedSources.setup.keepPaused") : t("common.close")}
              </Button>
              {stillPaused && onResume ? (
                <Button type="button" disabled={busy} onClick={() => void resume()}>
                  {resuming
                    ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden />
                    : <Play className="mr-1.5 size-4" aria-hidden />}
                  {t("tasks.resume")}
                </Button>
              ) : null}
            </>
          ) : (
            <>
              <Button type="button" variant="outline" disabled={busy} onClick={() => onOpenChange(false)}>
                {t("composedSources.setup.later")}
              </Button>
              <Button
                type="button"
                variant="outline"
                disabled={busy || !token || !sources}
                onClick={() => void runCheck()}
              >
                {checking
                  ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden />
                  : <RotateCcw className="mr-1.5 size-4" aria-hidden />}
                {checking
                  ? t("composedSources.check.running")
                  : visibleCheck ? t("composedSources.check.rerun") : t("composedSources.check.run")}
              </Button>
              <Button type="button" disabled={!canActivate} onClick={() => void activate()}>
                {activating
                  ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden />
                  : <ShieldCheck className="mr-1.5 size-4" aria-hidden />}
                {activating ? t("composedSources.setup.activating") : t("composedSources.setup.activate")}
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
