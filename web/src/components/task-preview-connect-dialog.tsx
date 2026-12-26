import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link, useInRouterContext, useNavigate } from "react-router-dom";
import { FolderSearch, Loader2 } from "lucide-react";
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
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { taskPreviewConnectEligibility } from "@/pages/tasks-page.utils";
import type { TaskRecord } from "@/types/domain";

export interface TaskPreviewConnectDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  task: TaskRecord | null;
  token: string | null;
  /**
   * Opened by "View backup files": connect and index at once, then open the files. Without it the dialog waits for
   * an explicit start, as refreshing an existing link or a hand-off from another dialog requires.
   */
  autoStart?: boolean;
  onCloseAutoFocus?: DialogCloseAutoFocus;
  onConnected?: () => void | Promise<void>;
}

type TaskPreviewConnectDialogContentProps = Omit<TaskPreviewConnectDialogProps, "task"> & {
  task: TaskRecord;
};

type PreviewPhase =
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
  autoStart = false,
  onCloseAutoFocus,
  onConnected,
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
      autoStart={autoStart}
      onCloseAutoFocus={onCloseAutoFocus}
      onConnected={onConnected}
    />
  );
}

function TaskPreviewConnectDialogContent({
  open,
  onOpenChange,
  task,
  token,
  autoStart,
  onCloseAutoFocus,
  onConnected,
}: TaskPreviewConnectDialogContentProps) {
  const { t } = useTranslation();
  const inRouter = useInRouterContext();
  const eligibility = taskPreviewConnectEligibility(task, true);
  const canConnect = eligibility.visible && !eligibility.disabled && task.archived !== true;
  const [startsAtOnce] = useState(autoStart === true && open && Boolean(token) && canConnect);
  // A linked copy whose list is still being built only needs waiting for; linking again stays an explicit choice.
  const [indexingPointId] = useState(
    task.rsyncPublication?.previewBrowseState === "indexing" ? task.rsyncPublication.previewRecoveryPointId ?? null : null,
  );
  const [phase, setPhase] = useState<PreviewPhase>(
    !startsAtOnce ? "idle" : indexingPointId !== null ? "indexing" : "connecting",
  );
  const [notice, setNotice] = useState<SafeNotice | null>(null);
  const [pointId, setPointId] = useState<string | null>(null);
  const controllerRef = useRef<AbortController | null>(null);
  const closeRef = useRef<HTMLButtonElement>(null);
  const scanRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  const busy = phase === "connecting" || phase === "indexing";

  const start = async (sessionToken: string, linkedPointId: string | null) => {
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    setPhase(linkedPointId === null ? "connecting" : "indexing");
    setNotice(null);
    setPointId(linkedPointId);
    try {
      let catalogPointId = linkedPointId;
      if (catalogPointId === null) {
        const result = await apiClient.connectBackupRepository(
          sessionToken,
          { taskId: task.id },
          controller.signal,
        );
        if (controller.signal.aborted) return;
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
        const mutablePoint = result.value.mutablePoint;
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
      if (controller.signal.aborted || readiness.status === "aborted") return;
      if (readiness.status === "ready") {
        setPhase("ready");
        void Promise.resolve(onConnected?.()).catch(() => undefined);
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
      if (controller.signal.aborted) return;
      const { code } = mapBackupAssetsError(error, "repositories");
      setNotice(code === "feature_disabled" ? "featureDisabled" : code === "conflict" ? "conflict" : "requestFailed");
      setPhase("failed");
    }
  };

  const connect = () => {
    if (!open || !token || busy || !canConnect) return;
    if (document.activeElement === scanRef.current) closeRef.current?.focus({ preventScroll: true });
    void start(token, null);
  };

  const startRef = useRef(start);
  useEffect(() => { startRef.current = start; });
  useEffect(() => {
    if (!startsAtOnce || !token) return;
    // Deferred so an effect that is set up and torn down again, as in StrictMode, sends nothing.
    const timer = window.setTimeout(() => void startRef.current(token, indexingPointId), 0);
    return () => window.clearTimeout(timer);
    // The dialog remounts for every other task, token or opening.
  }, [indexingPointId, startsAtOnce, token]);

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

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {inRouter && readyHref ? <RouterNavigateBridge target={readyHref} /> : null}
      <DialogContent size="md" onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader className="max-h-[30dvh] shrink-0 overflow-y-auto thin-scrollbar pr-10">
          <DialogTitle className="flex min-w-0 items-center gap-2 [overflow-wrap:anywhere]">
            <FolderSearch className="size-5 shrink-0 text-primary" aria-hidden />
            {t(phase === "single_file"
              ? "taskPreviewConnect.singleFileTitle"
              : startsAtOnce ? "taskPreviewConnect.viewTitle" : "taskPreviewConnect.title", { name: task.name || task.policyName })}
          </DialogTitle>
          {phase !== "single_file" ? (
            <DialogDescription className="[overflow-wrap:anywhere]">
              {t(startsAtOnce ? "taskPreviewConnect.viewDescription" : "taskPreviewConnect.description")}
            </DialogDescription>
          ) : null}
          <DialogCloseButton aria-label={t("common.close")} />
        </DialogHeader>

        <DialogBody className="space-y-4">
          {phase !== "single_file" ? (
            <InlineAlert tone="info" live={false}>
              <p>{t("taskPreviewConnect.safetyProbe")}</p>
              <p className="mt-1">{t("taskPreviewConnect.safetyMutation")}</p>
            </InlineAlert>
          ) : null}

          <div className="rounded-lg border border-border/70 bg-muted/30 p-3" role="status" aria-live="polite" aria-atomic="true">
            <div className="flex items-center gap-2">
              {busy ? <Loader2 className="size-4 animate-spin text-primary" aria-hidden /> : null}
              {phase === "single_file" ? (
                <DialogDescription className="text-sm font-medium text-foreground/90 [overflow-wrap:anywhere]">{statusText}</DialogDescription>
              ) : (
                <p className="font-medium">{statusText}</p>
              )}
            </div>
          </div>
          {inRouter && (notice === "featureDisabled" || notice === "conflict") ? (
            <Link to={BACKUP_ASSETS_STATUS_HREF} className="text-sm font-medium text-primary underline underline-offset-4">
              {t("backupAssets.service.open")}
            </Link>
          ) : null}
        </DialogBody>
        <DialogFooter className="flex-wrap">
          <Button ref={closeRef} type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {t("common.close")}
          </Button>
          {readyHref ? (
            <Button asChild>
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
          ) : phase === "single_file" ? null : (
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
