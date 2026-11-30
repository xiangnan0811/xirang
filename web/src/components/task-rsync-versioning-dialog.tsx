import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useAuth } from "@/context/auth-context.hooks";
import { useTranslation } from "react-i18next";
import { Copy, FolderSearch, GitBranch, Loader2, RotateCcw, ShieldCheck } from "lucide-react";
import { Badge } from "@/components/ui/badge";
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
import { Select } from "@/components/ui/select";
import { createTaskVersioningApi } from "@/lib/api/task-versioning-api";
import { formatTime } from "@/lib/date-utils";
import { getRsyncVersioningErrorCode, type RsyncVersioningErrorCode } from "@/lib/api/task-response-mappers";
import type {
  RsyncPublicationReasonCode,
  RsyncPublicationMode,
  RsyncPublicationState,
  RsyncPublicationSummary,
  RsyncVersionedPublicationMode,
  RsyncVersioningMigrationChoice,
  RsyncVersioningPreflightResult,
  TaskRecord,
} from "@/types/domain";

const apiClient = createTaskVersioningApi();

type TaskRsyncVersioningDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  task: TaskRecord | null;
  token: string | null;
  onUpdated: () => void | Promise<void>;
  /** Restores focus to the control that opened this dialog; skipped when handing off to preview. */
  onCloseAutoFocus?: DialogCloseAutoFocus;
  /**
   * Hands off to the same task's file-preview connect dialog, which then owns focus restoration.
   * Returns true only when the handoff actually opened it.
   */
  onConnectPreview?: () => boolean;
  /** The current task has an active run, so the preview connection must wait. */
  connectPreviewDisabled?: boolean;
};

type SafeNoticeCode = RsyncPublicationReasonCode | RsyncVersioningErrorCode;

function noticeTone(code: SafeNoticeCode): "warning" | "critical" {
  switch (code) {
    case "local_source_required":
    case "local_target_required":
    case "repository_connection_required":
    case "hardlink_unavailable":
      return "warning";
    default:
      return "critical";
  }
}

function stateTone(state: RsyncPublicationState): "success" | "warning" | "destructive" | "info" | "neutral" {
  switch (state) {
    case "ready":
    case "committed":
      return "success";
    case "preparing":
    case "verifying":
      return "info";
    case "failed":
    case "blocked":
      return "destructive";
    case "preflight_required":
    case "rollback_prepared":
      return "warning";
    default:
      return "neutral";
  }
}

function defaultRequestedMode(mode?: RsyncPublicationMode): RsyncVersionedPublicationMode {
  return mode === "versioned_hardlink" || mode === "versioned_full_copy"
    ? mode
    : "versioned_hardlink";
}

function useAdminDialogAttempt(open: boolean, token: string | null, revision: string) {
  const { role, token: authToken } = useAuth();
  const generationRef = useRef(0);
  const mountedRef = useRef(false);
  const openRef = useRef(open);
  const tokenRef = useRef(token);
  const authTokenRef = useRef(authToken);
  const roleRef = useRef(role);

  useLayoutEffect(() => {
    const generation = generationRef.current + 1;
    generationRef.current = generation;
    openRef.current = open;
    tokenRef.current = token;
    authTokenRef.current = authToken;
    roleRef.current = role;
    mountedRef.current = true;
    return () => {
      generationRef.current = generation + 1;
      mountedRef.current = false;
    };
  }, [open, token, authToken, role, revision]);

  const beginAttempt = () => {
    const generation = generationRef.current;
    const attemptToken = tokenRef.current;
    const attemptAuthToken = authTokenRef.current;
    const isCurrent = () =>
      mountedRef.current
      && generationRef.current === generation
      && openRef.current
      && roleRef.current === "admin"
      && tokenRef.current === attemptToken
      && authTokenRef.current === attemptAuthToken;
    return { isCurrent };
  };

  return { beginAttempt, roleRef, openRef };
}

export function TaskRsyncVersioningDialog(props: TaskRsyncVersioningDialogProps) {
  const { role, token: authToken } = useAuth();
  return <TaskRsyncVersioningDialogContent key={JSON.stringify([
    props.open, props.task?.id, props.token, authToken, role,
  ])} {...props} />;
}

function TaskRsyncVersioningDialogContent({
  open,
  onOpenChange,
  task,
  token,
  onUpdated,
  onCloseAutoFocus,
  onConnectPreview,
  connectPreviewDisabled = false,
}: TaskRsyncVersioningDialogProps) {
  const { t } = useTranslation();
  const incomingSummary = task?.rsyncPublication;
  const incomingRevision = JSON.stringify([incomingSummary?.mode, incomingSummary?.state, incomingSummary?.taskRevision]);
  const { beginAttempt, roleRef, openRef } = useAdminDialogAttempt(open, token, incomingRevision);
  const [requestedMode, setRequestedMode] = useState<RsyncVersionedPublicationMode>(defaultRequestedMode(task?.rsyncPublication?.mode));
  const [preflight, setPreflight] = useState<RsyncVersioningPreflightResult | null>(null);
  const [migrationChoice, setMigrationChoice] = useState<RsyncVersioningMigrationChoice | null>(null);
  const [summaryOverride, setSummaryOverride] = useState<RsyncPublicationSummary | null>(null);
  const [notice, setNotice] = useState<SafeNoticeCode | null>(null);
  const [preflighting, setPreflighting] = useState(false);
  const [activating, setActivating] = useState(false);
  const [preparingRollback, setPreparingRollback] = useState(false);
  // Set only by a successful activation in this dialog, so an already-committed task gets no next step.
  const [activatedChoice, setActivatedChoice] = useState<RsyncVersioningMigrationChoice | null>(null);
  const [now, setNow] = useState(Date.now);
  const handingOffRef = useRef(false);
  const runPreflightRef = useRef<HTMLButtonElement | null>(null);
  const nextStepRef = useRef<HTMLDivElement | null>(null);
  const [previousRevision, setPreviousRevision] = useState(incomingRevision);
  if (previousRevision !== incomingRevision) {
    setPreviousRevision(incomingRevision);
    setRequestedMode(defaultRequestedMode(incomingSummary?.mode));
    setPreflight(null);
    setMigrationChoice(null);
    setSummaryOverride(null);
    setNotice(null);
    setPreflighting(false);
    setActivating(false);
    setPreparingRollback(false);
    if (!incomingSummary || incomingSummary.mode === "legacy_mutable"
      || (activatedChoice === "first_new_point" && incomingSummary.state !== "ready")
      || (activatedChoice === "imported_baseline" && incomingSummary.state !== "committed")
      || (summaryOverride && incomingSummary.mode !== summaryOverride.mode)) {
      setActivatedChoice(null);
    }
  }

  useEffect(() => {
    if (!open || !preflight) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [open, preflight]);

  const summary = summaryOverride ?? task?.rsyncPublication;
  const taskRevision = summary?.taskRevision ?? "";
  // A first-new-point activation waits for the next run; an imported baseline is already committed.
  const nextStepKey = !summary || summary.mode === "legacy_mutable"
    ? null
    : activatedChoice === "first_new_point" && summary.state === "ready"
      ? "rsyncVersioning.readyNextRun"
      : activatedChoice === "imported_baseline" && summary.state === "committed"
        ? "rsyncVersioning.baselineNextStep"
        : null;

  // Activation retires the migration controls, so hand focus to the next-step guidance instead of the body.
  useEffect(() => {
    if (nextStepKey) nextStepRef.current?.focus();
  }, [nextStepKey]);

  const isPaused = Boolean(task && !task.enabled);
  const isIdle = Boolean(task && !task.hasActiveRun && task.status !== "running" && task.status !== "retrying");
  const prerequisitesMet = isPaused && isIdle;
  const preflightExpired = Boolean(preflight && (!preflight.expiresAt || !(Date.parse(preflight.expiresAt) > now)));

  const canStartMigration = Boolean(
    task &&
      token &&
      taskRevision &&
      summary?.mode === "legacy_mutable" &&
      summary.state !== "blocked" &&
      summary.state !== "rollback_prepared",
  );
  const canActivate = Boolean(
    canStartMigration &&
      prerequisitesMet &&
      preflight?.state === "ready" &&
      preflight.preflightId &&
      preflight.mode === requestedMode &&
      !preflightExpired &&
      migrationChoice &&
      !activating,
  );
  const canPrepareRollback = Boolean(
    task &&
      token &&
      taskRevision &&
      summary &&
      summary.mode !== "legacy_mutable" &&
      summary.state !== "rollback_prepared" &&
      !preparingRollback,
  );
  const busy = preflighting || activating || preparingRollback;
  const safeNotice = useMemo(() => {
    if (!notice) {
      return null;
    }
    return t("rsyncVersioning.notice." + notice, {
      defaultValue: t("rsyncVersioning.notice.request_failed"),
    });
  }, [notice, t]);

  if (!task || !summary) {
    return null;
  }

  const modeSelectID = "rsync-versioning-mode-select-" + task.id;
  const choiceLabelID = "rsync-versioning-choice-" + task.id;

  const runPreflight = async () => {
    if (roleRef.current !== "admin" || !openRef.current) return;
    if (!canStartMigration || !prerequisitesMet || !token) {
      setNotice("unsupported");
      return;
    }
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    setPreflighting(true);
    setNotice(null);
    setPreflight(null);
    setMigrationChoice(null);
    try {
      const result = await apiClient.createRsyncVersioningPreflight(token, task.id, {
        expectedTaskRevision: taskRevision,
        requestedMode,
      });
      if (!isCurrent()) return;
      if (result.state !== "ready" || !result.preflightId || result.mode !== requestedMode) {
        setNotice(result.reasonCode);
        return;
      }
      setNow(Date.now());
      setPreflight(result);
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRsyncVersioningErrorCode(error));
    } finally {
      if (isCurrent()) {
        setPreflighting(false);
      }
    }
  };

  const activate = async () => {
    if (roleRef.current !== "admin" || !openRef.current || !canActivate || !token || !preflight || !migrationChoice) {
      return;
    }
    if (!preflight.expiresAt || !(Date.parse(preflight.expiresAt) > Date.now())) {
      setNow(Date.now());
      setNotice("preflight_expired");
      return;
    }
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    const submittedChoice = migrationChoice;
    setActivating(true);
    setNotice(null);
    try {
      const result = await apiClient.activateRsyncVersioning(token, task.id, {
        expectedTaskRevision: taskRevision,
        preflightId: preflight.preflightId,
        migrationChoice: submittedChoice,
      });
      if (!isCurrent()) return;
      setSummaryOverride(result.summary);
      setActivatedChoice(submittedChoice);
      setPreflight(null);
      setMigrationChoice(null);
      await onUpdated();
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRsyncVersioningErrorCode(error));
      void Promise.resolve(onUpdated()).catch(() => undefined);
    } finally {
      if (isCurrent()) {
        setActivating(false);
      }
    }
  };

  const prepareRollback = async () => {
    if (roleRef.current !== "admin" || !openRef.current || !canPrepareRollback || !token) {
      return;
    }
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    setPreparingRollback(true);
    setNotice(null);
    try {
      const result = await apiClient.prepareRsyncVersioningRollback(token, task.id, {
        expectedTaskRevision: taskRevision,
      });
      if (!isCurrent()) return;
      setSummaryOverride(result.summary);
      await onUpdated();
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRsyncVersioningErrorCode(error));
    } finally {
      if (isCurrent()) {
        setPreparingRollback(false);
      }
    }
  };

  const connectPreview = () => {
    if (roleRef.current !== "admin" || !openRef.current || busy || connectPreviewDisabled || !onConnectPreview) {
      return;
    }
    handingOffRef.current = true;
    if (!onConnectPreview()) {
      handingOffRef.current = false;
    }
  };

  // Full copy is a deliberate mode change only; the user still runs the next preflight explicitly.
  const selectFullCopy = () => {
    if (busy || !canStartMigration) return;
    setRequestedMode("versioned_full_copy");
    setPreflight(null);
    setMigrationChoice(null);
    setNotice(null);
    runPreflightRef.current?.focus();
  };

  const offersPreviewConnect = Boolean(onConnectPreview)
    && (notice === "local_source_required" || notice === "repository_connection_required");
  const offersFullCopy = notice === "hardlink_unavailable" && canStartMigration && requestedMode === "versioned_hardlink";
  const connectPreviewHintID = "rsync-versioning-connect-preview-hint-" + task.id;

  return (
    <Dialog open={open} onOpenChange={(nextOpen) => { if (!busy) onOpenChange(nextOpen); }}>
      <DialogContent
        size="md"
        onCloseAutoFocus={(event) => {
          // The preview dialog owns focus after a handoff and returns it to this dialog's opener.
          if (handingOffRef.current) {
            event.preventDefault();
            return;
          }
          onCloseAutoFocus?.(event);
        }}
      >
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <GitBranch className="size-5 text-primary" aria-hidden />
            {t("rsyncVersioning.dialogTitle", { name: task.name || task.policyName })}
          </DialogTitle>
          <DialogDescription>{t("rsyncVersioning.dialogDescription")}</DialogDescription>
          <DialogCloseButton aria-label={t("common.close")} />
        </DialogHeader>

        <DialogBody className="space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border/70 bg-muted/30 px-3 py-2.5">
            <div>
              <p className="text-xs text-muted-foreground">{t("rsyncVersioning.currentMode")}</p>
              <p className="text-sm font-medium">{t("rsyncVersioning.mode." + summary.mode)}</p>
            </div>
            <Badge tone={stateTone(summary.state)}>
              {t("rsyncVersioning.currentState", { state: t("rsyncVersioning.state." + summary.state) })}
            </Badge>
          </div>

          {nextStepKey ? (
            <div ref={nextStepRef} tabIndex={-1} className="rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring">
              <InlineAlert tone="success">{t(nextStepKey)}</InlineAlert>
            </div>
          ) : null}

          {summary.seedFullCopyRequired ? (
            <InlineAlert tone="warning">{t("rsyncVersioning.seedFullCopyRequired")}</InlineAlert>
          ) : null}

          {summary.state === "blocked" ? (
            <InlineAlert tone="critical">{t("rsyncVersioning.reason." + summary.reasonCode)}</InlineAlert>
          ) : null}

          {safeNotice && notice ? (
            <div className="space-y-2">
              <InlineAlert tone={noticeTone(notice)}>{safeNotice}</InlineAlert>
              {offersPreviewConnect ? (
                <div className="space-y-1 pl-1">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="aria-disabled:opacity-50"
                    aria-disabled={connectPreviewDisabled || undefined}
                    aria-describedby={connectPreviewDisabled ? connectPreviewHintID : undefined}
                    disabled={busy}
                    onClick={connectPreview}
                  >
                    <FolderSearch className="mr-1.5 size-4" aria-hidden />
                    {t("rsyncVersioning.connectPreview")}
                  </Button>
                  {connectPreviewDisabled ? (
                    <p id={connectPreviewHintID} className="text-xs text-muted-foreground">
                      {t("tasks.previewConnectDisabledActive")}
                    </p>
                  ) : null}
                </div>
              ) : null}
              {offersFullCopy ? (
                <div className="pl-1">
                  <Button type="button" size="sm" variant="outline" disabled={busy} onClick={selectFullCopy}>
                    <Copy className="mr-1.5 size-4" aria-hidden />
                    {t("rsyncVersioning.useFullCopy")}
                  </Button>
                </div>
              ) : null}
            </div>
          ) : null}

          {canStartMigration ? (
            <section className="space-y-3">
              <p className="rounded-md border border-dashed border-border/70 px-3 py-2 text-xs leading-relaxed text-muted-foreground">
                {t("rsyncVersioning.preflightPreparation")}
              </p>
              {!prerequisitesMet ? (
                <InlineAlert tone="warning" title={t("rsyncVersioning.prerequisitesTitle")}>
                  <ul className="list-disc space-y-0.5 pl-4 text-xs">
                    {!isPaused ? <li>{t("rsyncVersioning.prerequisitePauseRequired")}</li> : null}
                    {!isIdle ? <li>{t("rsyncVersioning.prerequisiteIdleRequired")}</li> : null}
                  </ul>
                </InlineAlert>
              ) : null}
              <div>
                <label htmlFor={modeSelectID} className="mb-1 block text-sm font-medium">
                  {t("rsyncVersioning.modeLabel")}
                </label>
                <Select
                  id={modeSelectID}
                  containerClassName="w-full"
                  value={requestedMode}
                  disabled={busy}
                  onChange={(event) => {
                    setRequestedMode(event.target.value as RsyncVersionedPublicationMode);
                    setPreflight(null);
                    setMigrationChoice(null);
                    setNotice(null);
                  }}
                >
                  <option value="versioned_hardlink">{t("rsyncVersioning.mode.versioned_hardlink")}</option>
                  <option value="versioned_full_copy">{t("rsyncVersioning.mode.versioned_full_copy")}</option>
                </Select>
                <p className="mt-1 text-xs text-muted-foreground">{t("rsyncVersioning.modeHint")}</p>
              </div>

              <Button ref={runPreflightRef} type="button" variant="outline" onClick={() => void runPreflight()} disabled={busy || !prerequisitesMet}>
                {preflighting ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <ShieldCheck className="mr-1.5 size-4" aria-hidden />}
                {preflighting ? t("rsyncVersioning.preflighting") : t("rsyncVersioning.runPreflight")}
              </Button>
            </section>
          ) : null}

          {preflight ? (
            <section className="space-y-3 rounded-lg border border-success/30 bg-success/5 p-3" aria-labelledby={choiceLabelID}>
              <div className="space-y-1">
                <p className="font-medium text-success">{t("rsyncVersioning.preflightReady")}</p>
                <p className="text-xs text-muted-foreground">
                  {t("rsyncVersioning.preflightExpires", { time: formatTime(preflight.expiresAt) })}
                </p>
                {preflightExpired ? (
                  <InlineAlert tone="warning">{t("rsyncVersioning.reason.preflight_expired")}</InlineAlert>
                ) : null}
                <div className="flex flex-wrap gap-2 pt-1">
                  <Badge tone={preflight.capacityEstimate === "available" ? "success" : preflight.capacityEstimate === "constrained" ? "warning" : "neutral"}>
                    {t("rsyncVersioning.capacityEstimate", { value: t("rsyncVersioning.estimate." + preflight.capacityEstimate) })}
                  </Badge>
                  <Badge tone={preflight.inodeEstimate === "available" ? "success" : preflight.inodeEstimate === "constrained" ? "warning" : "neutral"}>
                    {t("rsyncVersioning.inodeEstimate", { value: t("rsyncVersioning.estimate." + preflight.inodeEstimate) })}
                  </Badge>
                </div>
              </div>

              <div className="space-y-2" role="radiogroup" aria-labelledby={choiceLabelID}>
                <p id={choiceLabelID} className="text-sm font-medium">
                  {t("rsyncVersioning.choiceLabel")}
                </p>
                <label className="flex cursor-pointer items-start gap-2.5 rounded-md border border-border/70 p-3 transition-colors has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5">
                  <input
                    type="radio"
                    name={"rsync-versioning-choice-" + task.id}
                    aria-label={t("rsyncVersioning.choiceFirstNewPoint")}
                    checked={migrationChoice === "first_new_point"}
                    disabled={busy}
                    onChange={() => setMigrationChoice("first_new_point")}
                  />
                  <span>
                    <span className="block text-sm font-medium">{t("rsyncVersioning.choiceFirstNewPoint")}</span>
                    <span className="mt-0.5 block text-xs text-muted-foreground">{t("rsyncVersioning.choiceFirstNewPointDescription")}</span>
                  </span>
                </label>
                <label className="flex cursor-pointer items-start gap-2.5 rounded-md border border-border/70 p-3 transition-colors has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5">
                  <input
                    type="radio"
                    name={"rsync-versioning-choice-" + task.id}
                    aria-label={t("rsyncVersioning.choiceImportedBaseline")}
                    checked={migrationChoice === "imported_baseline"}
                    disabled={busy}
                    onChange={() => setMigrationChoice("imported_baseline")}
                  />
                  <span>
                    <span className="block text-sm font-medium">{t("rsyncVersioning.choiceImportedBaseline")}</span>
                    <span className="mt-0.5 block text-xs text-muted-foreground">{t("rsyncVersioning.choiceImportedBaselineDescription")}</span>
                  </span>
                </label>
              </div>
            </section>
          ) : null}

          {summary.mode !== "legacy_mutable" ? (
            <InlineAlert tone="info">{t("rsyncVersioning.managedTreeNotice")}</InlineAlert>
          ) : null}
        </DialogBody>

        <DialogFooter className="flex-wrap justify-between gap-2">
          <div>
            {canPrepareRollback ? (
              <Button type="button" variant="outline" onClick={() => void prepareRollback()} disabled={busy}>
                {preparingRollback ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <RotateCcw className="mr-1.5 size-4" aria-hidden />}
                {preparingRollback ? t("rsyncVersioning.preparingRollback") : t("rsyncVersioning.prepareRollback")}
              </Button>
            ) : null}
          </div>
          <div className="flex items-center gap-2">
            <Button type="button" variant="outline" disabled={busy} onClick={() => onOpenChange(false)}>
              {t("common.close")}
            </Button>
            <Button type="button" onClick={() => void activate()} disabled={!canActivate}>
              {activating ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <ShieldCheck className="mr-1.5 size-4" aria-hidden />}
              {activating ? t("rsyncVersioning.activating") : t("rsyncVersioning.activate")}
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
