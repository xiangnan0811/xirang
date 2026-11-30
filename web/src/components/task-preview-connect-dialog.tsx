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
import { waitForRecoveryPointCatalogReady } from "@/lib/recovery-point-catalog-readiness";
import { apiClient } from "@/lib/api/client";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { taskPreviewConnectEligibility } from "@/pages/tasks-page.utils";
import type { TaskRecord } from "@/types/domain";

export interface TaskPreviewConnectDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  task: TaskRecord | null;
  token: string | null;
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
  | "timed_out_background";

type SafeNotice =
  | "connectBlocked"
  | "missingPoint"
  | "catalogBlocked"
  | "catalogFailed"
  | "catalogPartial"
  | "catalogUnavailable"
  | "requestFailed";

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
  onCloseAutoFocus,
  onConnected,
}: TaskPreviewConnectDialogContentProps) {
  const { t } = useTranslation();
  const inRouter = useInRouterContext();
  const [phase, setPhase] = useState<PreviewPhase>("idle");
  const [notice, setNotice] = useState<SafeNotice | null>(null);
  const [pointId, setPointId] = useState<string | null>(null);
  const controllerRef = useRef<AbortController | null>(null);

  useEffect(() => {
    return () => {
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  const busy = phase === "connecting" || phase === "indexing";
  const eligibility = taskPreviewConnectEligibility(task, true);
  const canConnect = eligibility.visible && !eligibility.disabled && task.archived !== true;

  const connect = async () => {
    if (!open || !token || busy || !canConnect) {
      return;
    }
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    setPhase("connecting");
    setNotice(null);
    setPointId(null);
    try {
      const result = await apiClient.connectBackupRepository(
        token,
        { taskId: task.id },
        controller.signal,
      );
      if (controller.signal.aborted) return;
      if (result.status !== "available") {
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

      setPointId(mutablePoint.id);
      setPhase("indexing");
      const readiness = await waitForRecoveryPointCatalogReady({
        token,
        recoveryPointId: mutablePoint.id,
        signal: controller.signal,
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
    } catch {
      if (controller.signal.aborted) return;
      setNotice("requestFailed");
      setPhase("failed");
    }
  };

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
            : notice ? t(`taskPreviewConnect.notice.${notice}`) : t("taskPreviewConnect.notice.requestFailed");

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {inRouter && readyHref ? <RouterNavigateBridge target={readyHref} /> : null}
      <DialogContent size="md" onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <FolderSearch className="size-5 text-primary" aria-hidden />
            {t("taskPreviewConnect.title", { name: task.name || task.policyName })}
          </DialogTitle>
          <DialogDescription>{t("taskPreviewConnect.description")}</DialogDescription>
          <DialogCloseButton aria-label={t("common.close")} />
        </DialogHeader>

        <DialogBody className="space-y-4">
          <InlineAlert tone="info">
            <p>{t("taskPreviewConnect.safetyProbe")}</p>
            <p className="mt-1">{t("taskPreviewConnect.safetyMutation")}</p>
          </InlineAlert>

          <div className="rounded-lg border border-border/70 bg-muted/30 p-3" role="status" aria-live="polite" aria-atomic="true">
            <div className="flex items-center gap-2">
              {busy ? <Loader2 className="size-4 animate-spin text-primary" aria-hidden /> : null}
              <p className="font-medium">{statusText}</p>
            </div>
          </div>
        </DialogBody>

        <DialogFooter className="flex-wrap">
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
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
          ) : (
            <Button type="button" className="h-auto min-h-9 max-w-full whitespace-normal" onClick={() => void connect()} disabled={busy || !token || !canConnect}>
              {busy ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <FolderSearch className="mr-1.5 size-4" aria-hidden />}
              {busy ? t("taskPreviewConnect.working") : t("taskPreviewConnect.confirm")}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
