import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";
import { Link, useInRouterContext, useNavigate } from "react-router-dom";
import { CheckCircle2, FolderSearch, Link2, Loader2 } from "lucide-react";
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
import { InlineAlert } from "@/components/ui/inline-alert";
import { backupAssetsRecoveryPointHref } from "@/features/backup-assets/backup-assets-route-state";
import { BACKUP_ASSETS_STATUS_HREF } from "@/features/backup-assets/backup-assets-status-model";
import { waitForRecoveryPointCatalogReady } from "@/lib/recovery-point-catalog-readiness";
import { mapBackupAssetsError } from "@/lib/api/backup-assets-error";
import { apiClient } from "@/lib/api/client";
import { ApiError, getAuthSessionGeneration, isAuthTransitionActive, subscribeAuthSessionGeneration, subscribeAuthTransition } from "@/lib/api/core";
import { cn } from "@/lib/utils";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { taskPreviewConnectEligibility, type TaskFilesOpenMode } from "@/pages/tasks-page.utils";
import { taskRunBlock } from "@/pages/tasks-page.actions-menu.utils";
import type { TaskRecord } from "@/types/domain";

export interface TaskPreviewConnectDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  task: TaskRecord | null;
  token: string | null;
  /**
   * `view` connects and indexes at once, then opens the files. `reconnect`, also used by a hand-off from another
   * dialog, waits for an explicit start. `link` reads the task again, waits for the administrator to confirm its
   * target, and reports the saved link without waiting for the index or leaving the page.
   */
  mode?: TaskFilesOpenMode;
  /** `link` only: whether the task's reported problem still calls for it. */
  canLink?: boolean;
  /** `link` only: reads the task's saved settings, so the confirmed target is not an old one. Null when that failed. */
  onReloadTask?: (taskId: number) => Promise<TaskRecord | null>;
  onCloseAutoFocus?: DialogCloseAutoFocus;
  /**
   * Read the task and the service status again. Called when the files are ready; `link` also calls it as soon as the
   * link is saved, and when it cannot tell whether it was.
   */
  onConnected?: () => void | Promise<void>;
  /** Whether the current administrator and session may start a backup after linking. */
  canBackupLinkedTask?: boolean;
  /** Receives the freshly re-read task after its saved link has been verified. */
  onBackupLinkedTask?: (task: TaskRecord) => Promise<number | undefined>;
}

type TaskPreviewConnectDialogContentProps = Omit<TaskPreviewConnectDialogProps, "task"> & {
  task: TaskRecord;
};

type PreviewPhase =
  | "reviewing"
  | "review_failed"
  | "idle"
  | "connecting"
  | "indexing"
  | "ready"
  | "blocked"
  | "failed"
  | "timed_out_background"
  | "single_file";

type SafeNotice =
  | "connectBlocked"
  | "missingPoint"
  | "catalogBlocked"
  | "catalogFailed"
  | "catalogPartial"
  | "catalogUnavailable"
  | "requestFailed"
  | "featureDisabled"
  | "conflict"
  | "singleFileUnsupported";

function RouterNavigateBridge({ target }: { target: string | null }) {
  const navigate = useNavigate();
  const navigatedTargetRef = useRef<string | null>(null);
  useEffect(() => {
    if (target && navigatedTargetRef.current !== target) {
      navigatedTargetRef.current = target;
      navigate(target);
    }
  }, [navigate, target]);
  return null;
}

export function TaskPreviewConnectDialog({
  open,
  onOpenChange,
  task,
  token,
  mode = "reconnect",
  canLink = false,
  onReloadTask,
  onCloseAutoFocus,
  onConnected,
  canBackupLinkedTask,
  onBackupLinkedTask,
}: TaskPreviewConnectDialogProps) {
  if (!task) {
    return null;
  }
  return (
    <TaskPreviewConnectDialogContent
      key={`${open}:${task.id}:${token ?? ""}`}
      open={open}
      onOpenChange={onOpenChange}
      task={task}
      token={token}
      mode={mode}
      canLink={canLink}
      onReloadTask={onReloadTask}
      onCloseAutoFocus={onCloseAutoFocus}
      onConnected={onConnected}
      canBackupLinkedTask={canBackupLinkedTask}
      onBackupLinkedTask={onBackupLinkedTask}
    />
  );
}

function TaskPreviewConnectDialogContent({
  open,
  onOpenChange,
  task,
  token,
  mode,
  canLink,
  onReloadTask,
  onCloseAutoFocus,
  onConnected,
  canBackupLinkedTask,
  onBackupLinkedTask,
}: TaskPreviewConnectDialogContentProps) {
  const { t } = useTranslation();
  const inRouter = useInRouterContext();
  const authGeneration = useSyncExternalStore(subscribeAuthSessionGeneration, getAuthSessionGeneration, getAuthSessionGeneration);
  const authTransitioning = useSyncExternalStore(subscribeAuthTransition, isAuthTransitionActive, isAuthTransitionActive);
  const eligibility = taskPreviewConnectEligibility(task, true);
  const canConnect = eligibility.visible && !eligibility.disabled && task.archived !== true;
  const [linking] = useState(mode === "link");
  const [startsAtOnce] = useState(mode === "view" && open && Boolean(token) && canConnect);
  // A linked copy whose list is still being built only needs waiting for; linking again stays an explicit choice.
  const [indexingPointId] = useState(
    task.rsyncPublication?.previewBrowseState === "indexing" ? task.rsyncPublication.previewRecoveryPointId ?? null : null,
  );
  const [phase, setPhase] = useState<PreviewPhase>(
    linking ? "reviewing" : !startsAtOnce ? "idle" : indexingPointId !== null ? "indexing" : "connecting",
  );
  const [reviewed, setReviewed] = useState<TaskRecord | null>(null);
  const [reviewGeneration, setReviewGeneration] = useState<number | null>(null);
  // The link is saved; whatever happens to the file list afterwards does not undo it.
  const [linked, setLinked] = useState(false);
  const [continueBackup, setContinueBackup] = useState(false);
  const [continuation, setContinuation] = useState<"checking" | "starting" | "notStarted" | "unknown" | "started" | "refused" | null>(null);
  const [notice, setNotice] = useState<SafeNotice | null>(null);
  const [pointId, setPointId] = useState<string | null>(null);
  const controllerRef = useRef<AbortController | null>(null);
  const requestInFlightRef = useRef(false);
  const closeRef = useRef<HTMLButtonElement>(null);
  const scanRef = useRef<HTMLButtonElement>(null);
  const statusRef = useRef<HTMLDivElement>(null);
  const currentRef = useRef({ open, task, token, canBackupLinkedTask, onBackupLinkedTask });
  useLayoutEffect(() => {
    currentRef.current = { open, task, token, canBackupLinkedTask, onBackupLinkedTask };
  });

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  const busy = phase === "connecting" || phase === "indexing";
  // Only the settings the administrator was shown may be confirmed; the server checks the same revision again.
  const linkAllowed = canConnect && canLink === true;
  // An older task list carries no revision, so a list refresh is compared by what was shown.
  const reviewCurrent = !authTransitioning && reviewGeneration === authGeneration && Boolean(reviewed?.revision && reviewed.rsyncTarget) && reviewed?.id === task.id &&
    reviewed.rsyncTarget === task.rsyncTarget && reviewed.nodeId === task.nodeId &&
    reviewed.policyId === task.policyId && reviewed.dependsOnTaskId === task.dependsOnTaskId &&
    (!task.revision || reviewed.revision === task.revision);
  const reviewedEligibility = reviewed ? taskPreviewConnectEligibility(reviewed, true) : null;
  const linkReady = linkAllowed && reviewCurrent && reviewedEligibility?.visible === true &&
    !reviewedEligibility.disabled && !reviewed?.rsyncPublication?.previewRecoveryPointId;
  const backupEligible = Boolean(canBackupLinkedTask && onBackupLinkedTask && reviewed && !taskRunBlock(reviewed) && !taskRunBlock(task));
  if (continueBackup && !linked && phase === "idle" && !backupEligible) setContinueBackup(false);
  // A refused or outdated review is repeated rather than resent.
  const reviewAgain = linkAllowed && !linked && (phase === "review_failed" ||
    ((phase === "idle" || phase === "failed" || phase === "blocked") && (!reviewCurrent || notice === "conflict" || (continueBackup && notice === "requestFailed"))));

  const reportConnected = () => {
    void Promise.resolve(onConnected?.()).catch(() => undefined);
  };

  const review = async () => {
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    setPhase("reviewing");
    setNotice(null);
    setReviewed(null);
    setReviewGeneration(null);
    const generation = getAuthSessionGeneration();
    const latest = await onReloadTask?.(task.id).catch(() => null) ?? null;
    if (controller.signal.aborted || !currentRef.current.open || currentRef.current.token !== token) return;
    if (generation !== getAuthSessionGeneration() || isAuthTransitionActive()) {
      setPhase("review_failed");
      return;
    }
    setReviewGeneration(generation);
    setReviewed(latest);
    setPhase(latest === null ? "review_failed" : "idle");
  };

  const start = async (sessionToken: string, linkedPointId: string | null, expectedRevision?: string, confirmedTask?: TaskRecord, shouldContinue = false) => {
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const generation = getAuthSessionGeneration();
    const stillCurrent = () => !controller.signal.aborted && currentRef.current.open &&
      currentRef.current.token === sessionToken && getAuthSessionGeneration() === generation && !isAuthTransitionActive();
    setPhase(linkedPointId === null ? "connecting" : "indexing");
    setNotice(null);
    setPointId(linkedPointId);
    try {
      let catalogPointId = linkedPointId;
      if (catalogPointId === null) {
        requestInFlightRef.current = true;
        let result;
        try {
          result = await apiClient.connectBackupRepository(
            sessionToken,
            { taskId: task.id, ...(expectedRevision !== undefined ? { expectedRevision } : {}) },
            controller.signal,
          );
        } finally {
          requestInFlightRef.current = false;
        }
        if (!stillCurrent()) return;
        if (result.status !== "available") {
          if (result.reason.code === "rsync_single_file_target_unsupported") {
            setNotice("singleFileUnsupported");
            setPhase("single_file");
            return;
          }
          setNotice("connectBlocked");
          setPhase("blocked");
          return;
        }
        if (linking) {
          setLinked(true);
          reportConnected();
        }
        const mutablePoint = result.value.mutablePoint;
        if (linking && shouldContinue && confirmedTask) {
          setContinuation("checking");
          const fresh = await onReloadTask?.(confirmedTask.id).catch(() => null) ?? null;
          if (!stillCurrent()) return;
          const current = currentRef.current;
          const listed = current.task;
          const scopeMatches = fresh && [fresh, listed].every((candidate) => candidate.id === confirmedTask.id &&
            (candidate.revision === confirmedTask.revision || (candidate === listed && !candidate.revision)) &&
            candidate.nodeId === confirmedTask.nodeId && candidate.rsyncTarget === confirmedTask.rsyncTarget &&
            candidate.policyId === confirmedTask.policyId && candidate.dependsOnTaskId === confirmedTask.dependsOnTaskId &&
            candidate.enabled === confirmedTask.enabled && candidate.policyEnabled === confirmedTask.policyEnabled &&
            taskPreviewConnectEligibility(candidate, true).visible && taskRunBlock(candidate) === null);
          if (!mutablePoint || !fresh || !scopeMatches ||
              fresh.rsyncPublication?.mode !== "legacy_mutable" ||
              fresh.rsyncPublication.previewRecoveryPointId !== mutablePoint.id ||
              (listed.rsyncPublication?.previewRecoveryPointId && listed.rsyncPublication.previewRecoveryPointId !== mutablePoint.id) ||
              !current.canBackupLinkedTask || !current.onBackupLinkedTask) {
            setContinuation("notStarted");
          } else {
            setContinuation("starting");
            try {
              const runId = await current.onBackupLinkedTask(fresh);
              if (!stillCurrent()) return;
              setContinuation(typeof runId === "number" && Number.isSafeInteger(runId) && runId > 0 ? "started" : "unknown");
            } catch (error) {
              if (!stillCurrent()) return;
              const status = error instanceof ApiError ? error.httpStatus ?? error.status : 0;
              setContinuation(status >= 400 && status < 500 && status !== 408 ? "refused" : "unknown");
            }
          }
        }
        if (!mutablePoint) {
          setNotice("missingPoint");
          setPhase("failed");
          return;
        }
        catalogPointId = mutablePoint.id;
        setPointId(catalogPointId);
        setPhase("indexing");
      }
      const readiness = await waitForRecoveryPointCatalogReady({
        token: sessionToken,
        recoveryPointId: catalogPointId,
        signal: controller.signal,
        waitForInitialGeneration: true,
      });
      if (!stillCurrent() || readiness.status === "aborted") return;
      if (readiness.status === "ready") {
        setPhase("ready");
        reportConnected();
        return;
      }
      if (readiness.status === "blocked") {
        setNotice("catalogBlocked");
        setPhase("blocked");
        return;
      }
      if (readiness.status === "terminal") {
        setNotice(readiness.notice);
        setPhase(readiness.notice === "catalogBlocked" ? "blocked" : "failed");
        return;
      }
      setPhase("timed_out_background");
    } catch (error) {
      if (!stillCurrent()) return;
      const { code } = mapBackupAssetsError(error, "repositories");
      const reason = code === "feature_disabled" ? "featureDisabled" : code === "conflict" ? "conflict" : "requestFailed";
      setNotice(reason);
      setPhase("failed");
      if (linking && reason === "requestFailed") reportConnected();
    }
  };

  const changeOpen = (next: boolean) => {
    // Closing drops the answer to a link request the server may already have carried out.
    if (!next && linking && phase === "connecting") reportConnected();
    if (!next) controllerRef.current?.abort();
    onOpenChange(next);
  };

  // The pressed button is about to be disabled, which would drop the keyboard focus out of the dialog.
  const releaseActionFocus = () => {
    if (document.activeElement === scanRef.current) closeRef.current?.focus({ preventScroll: true });
  };

  const connect = () => {
    if (!open || !token || busy || requestInFlightRef.current || !canConnect || isAuthTransitionActive() || (linking && (!linkReady || reviewGeneration !== getAuthSessionGeneration())) ||
        (linking && continueBackup && (!canBackupLinkedTask || !onBackupLinkedTask || !reviewed || taskRunBlock(reviewed) !== null || taskRunBlock(task) !== null))) return;
    releaseActionFocus();
    void start(token, null, linking ? reviewed?.revision : undefined, reviewed ?? undefined, linking && continueBackup);
  };

  const startRef = useRef(start);
  const reviewRef = useRef(review);
  useEffect(() => {
    startRef.current = start;
    reviewRef.current = review;
  });
  useEffect(() => {
    if (!startsAtOnce || !token) return;
    // Deferred so an effect that is set up and torn down again, as in StrictMode, sends nothing.
    const timer = window.setTimeout(() => void startRef.current(token, indexingPointId), 0);
    return () => window.clearTimeout(timer);
    // The dialog remounts for every other task, token or opening.
  }, [indexingPointId, startsAtOnce, token]);
  useEffect(() => {
    if (!linking || !open) return;
    const timer = window.setTimeout(() => void reviewRef.current(), 0);
    return () => window.clearTimeout(timer);
  }, [linking, open]);
  useEffect(() => {
    // The administrator may have scrolled down to read the consequences before confirming.
    if (linking) statusRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [linking, phase]);

  const readyHref = phase === "ready" && pointId ? backupAssetsRecoveryPointHref(task.id, pointId) : null;

  const statusText = phase === "idle"
    ? t("taskPreviewConnect.status.idle")
    : phase === "connecting"
      ? t("taskPreviewConnect.status.connecting")
      : phase === "indexing"
        ? t("taskPreviewConnect.status.indexing")
        : phase === "ready"
          ? t("taskPreviewConnect.status.ready")
          : phase === "timed_out_background"
            ? t("taskPreviewConnect.status.timedOut")
            : phase === "single_file"
              ? t("taskPreviewConnect.notice.singleFileUnsupported")
              : notice ? t(`taskPreviewConnect.notice.${notice}`) : t("taskPreviewConnect.notice.requestFailed");

  const linkBlockedText = t(linkAllowed ? "taskPreviewConnect.link.status.changed" : "taskPreviewConnect.link.status.unavailable");
  const linkText = linked
    ? t("taskPreviewConnect.link.status.linked")
    : phase === "reviewing"
      ? t("taskPreviewConnect.link.status.reviewing")
      : phase === "review_failed"
        ? t("taskPreviewConnect.link.status.reviewFailed")
        : phase === "connecting"
          ? t("taskPreviewConnect.link.status.connecting")
          : phase === "idle"
            ? linkReady ? t("taskPreviewConnect.link.status.idle") : linkBlockedText
            : notice === "featureDisabled" || notice === "conflict" || notice === "requestFailed" || notice === "singleFileUnsupported"
              ? t(`taskPreviewConnect.link.notice.${notice}`)
              : statusText;
  const linkDetail = linked && phase === "connecting"
    ? null
    : linked
    ? t(phase === "indexing"
      ? "taskPreviewConnect.link.files.indexing"
      : phase === "ready"
        ? "taskPreviewConnect.link.files.ready"
        : phase === "timed_out_background"
          ? "taskPreviewConnect.link.files.later"
          : "taskPreviewConnect.link.files.failed")
    : (phase === "failed" || phase === "blocked") && !linkReady
      ? linkBlockedText
      : null;
  const singleFilePreview = phase === "single_file" && !linking;

  const statusRegion = (
    <>
      <div ref={statusRef} className="rounded-lg border border-border/70 bg-muted/30 p-3" role="status" aria-live="polite" aria-atomic="true">
        <div className="flex items-center gap-2">
          {linked
            ? <CheckCircle2 className="size-4 shrink-0 text-success" aria-hidden />
            : busy || phase === "reviewing"
              ? <Loader2 className="size-4 shrink-0 animate-spin text-primary" aria-hidden />
              : null}
          {singleFilePreview ? (
            <DialogDescription className="text-sm font-medium text-foreground/90 [overflow-wrap:anywhere]">{statusText}</DialogDescription>
          ) : (
            <p className="font-medium">{linking ? linkText : statusText}</p>
          )}
        </div>
        {linking && linkDetail ? <p className="mt-1.5 text-sm text-muted-foreground">{linkDetail}</p> : null}
        {linking && continuation ? <p className="mt-1.5 text-sm">{t(continuation === "refused" ? "tasks.storageReview.refused" : `tasks.linkContinue.${continuation}`)}</p> : null}
      </div>
      {inRouter && (notice === "featureDisabled" || notice === "conflict") ? (
        <Link to={BACKUP_ASSETS_STATUS_HREF} className="block w-fit text-sm font-medium text-primary underline underline-offset-4">
          {t("backupAssets.service.open")}
        </Link>
      ) : null}
    </>
  );

  return (
    <Dialog open={open} onOpenChange={changeOpen}>
      {inRouter && readyHref && !linking ? <RouterNavigateBridge target={readyHref} /> : null}
      <DialogContent size="md" onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader className="max-h-[30dvh] shrink-0 overflow-y-auto thin-scrollbar pr-10">
          <DialogTitle className="flex min-w-0 items-center gap-2 [overflow-wrap:anywhere]">
            {linking
              ? <Link2 className="size-5 shrink-0 text-primary" aria-hidden />
              : <FolderSearch className="size-5 shrink-0 text-primary" aria-hidden />}
            {t(linking
              ? "taskPreviewConnect.link.title"
              : phase === "single_file"
                ? "taskPreviewConnect.singleFileTitle"
                : startsAtOnce ? "taskPreviewConnect.viewTitle" : "taskPreviewConnect.title", { name: task.name || task.policyName })}
          </DialogTitle>
          {!singleFilePreview ? (
            <DialogDescription className="[overflow-wrap:anywhere]">
              {t(linking
                ? "taskPreviewConnect.link.description"
                : startsAtOnce ? "taskPreviewConnect.viewDescription" : "taskPreviewConnect.description")}
            </DialogDescription>
          ) : null}
          <DialogCloseButton aria-label={t("common.close")} />
        </DialogHeader>

        <DialogBody className="space-y-4">
          {linking ? (
            <>
              {/* Above the facts and consequences, so a refusal and its reason are seen without scrolling. */}
              {statusRegion}
              <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2 rounded-lg border border-border/70 p-3 text-sm">
                <dt className="text-muted-foreground">{t("taskPreviewConnect.link.task")}</dt>
                <dd className="font-medium [overflow-wrap:anywhere]">
                  {task.name || task.policyName} <span className="font-normal text-muted-foreground">#{task.id}</span>
                </dd>
                <dt className="text-muted-foreground">{t("taskPreviewConnect.link.node")}</dt>
                <dd className="[overflow-wrap:anywhere]">{task.nodeName}</dd>
                <dt className="text-muted-foreground">{t("taskPreviewConnect.link.target")}</dt>
                <dd>
                  {reviewed?.rsyncTarget
                    ? <code className="break-all font-mono text-xs leading-5" translate="no">{reviewed.rsyncTarget}</code>
                    : "—"}
                </dd>
              </dl>
              {!linked ? (
                <InlineAlert tone="info" live={false} title={t("taskPreviewConnect.link.effectsTitle")}>
                  <ul className="list-disc space-y-1 pl-4">
                    <li>{t("taskPreviewConnect.link.effectSaved")}</li>
                    <li>{t(continueBackup ? "tasks.linkContinue.effectNow" : "taskPreviewConnect.link.effectNow")}</li>
                    <li>{t("taskPreviewConnect.link.effectUnproven")}</li>
                  </ul>
                </InlineAlert>
              ) : null}
              {!linked && onBackupLinkedTask ? (
                <fieldset className="space-y-2 rounded-lg border border-border/70 p-3" disabled={phase !== "idle" || !linkReady || !canBackupLinkedTask}>
                  <legend className="px-1 text-sm font-medium">{t("tasks.linkContinue.choice")}</legend>
                  <label className="flex items-start gap-2 text-sm">
                    <input type="radio" name="link-continuation" checked={!continueBackup} onChange={() => setContinueBackup(false)} />
                    {t("tasks.linkContinue.linkOnly")}
                  </label>
                  <label className="flex items-start gap-2 text-sm">
                    <input type="radio" name="link-continuation" checked={continueBackup} onChange={() => setContinueBackup(true)} disabled={!backupEligible} />
                    <span>{t("tasks.linkContinue.linkAndBackup")}<span className="mt-1 block text-muted-foreground">{t(backupEligible ? "tasks.linkContinue.impact" : "tasks.linkContinue.unavailable")}</span></span>
                  </label>
                </fieldset>
              ) : null}
            </>
          ) : phase !== "single_file" ? (
            <InlineAlert tone="info" live={false}>
              <p>{t("taskPreviewConnect.safetyProbe")}</p>
              <p className="mt-1">{t("taskPreviewConnect.safetyMutation")}</p>
            </InlineAlert>
          ) : null}

          {!linking ? statusRegion : null}
        </DialogBody>
        {/* The consequences fill a small phone; the confirmation must not hide below them. */}
        <DialogFooter className={cn("flex-wrap", linking && "sticky bottom-0 bg-secondary")}>
          <Button ref={closeRef} type="button" variant="outline" onClick={() => changeOpen(false)}>
            {t("common.close")}
          </Button>
          {readyHref ? (
            <Button asChild variant={linking ? "outline" : "default"}>
              {inRouter ? (
                <Link to={readyHref}>
                  {t("taskPreviewConnect.openPreview")}
                </Link>
              ) : (
                <a href={readyHref}>
                  {t("taskPreviewConnect.openPreview")}
                </a>
              )}
            </Button>
          ) : phase === "single_file" || linked ? null : linking ? (
            <Button
              ref={scanRef}
              type="button"
              className="h-auto min-h-9 max-w-full whitespace-normal"
              onClick={reviewAgain ? () => {
                releaseActionFocus();
                void review();
              } : connect}
              disabled={phase === "reviewing" || busy || !token || authTransitioning || (!reviewAgain && (!linkReady || (continueBackup && (!canBackupLinkedTask || !onBackupLinkedTask || !reviewed || taskRunBlock(reviewed) !== null || taskRunBlock(task) !== null))))}
            >
              {phase === "connecting" ? <Loader2 className="size-4 animate-spin" aria-hidden /> : <Link2 className="size-4" aria-hidden />}
              {t(phase === "connecting"
                ? "taskPreviewConnect.link.working"
                : reviewAgain
                  ? "taskPreviewConnect.link.review"
                  : phase === "idle" || phase === "reviewing" ? (continueBackup ? "tasks.linkContinue.confirm" : "taskPreviewConnect.link.confirm") : "common.retry")}
            </Button>
          ) : (
            <Button ref={scanRef} type="button" className="h-auto min-h-9 max-w-full whitespace-normal" onClick={connect} disabled={busy || !token || !canConnect}>
              {busy ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <FolderSearch className="mr-1.5 size-4" aria-hidden />}
              {busy ? t("taskPreviewConnect.working") : t(phase === "idle" ? "taskPreviewConnect.confirm" : "common.retry")}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
