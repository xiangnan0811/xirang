import { useEffect, useId, useRef, useState, type CSSProperties, type ReactNode } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { ChevronRight, DatabaseBackup, Download, Loader2, ShieldCheck, Terminal } from "lucide-react";
import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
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
import { LoadingState } from "@/components/ui/loading-state";
import { useAuth } from "@/context/auth-context.hooks";
import { apiClient } from "@/lib/api/client";
import { ApiError, getAuthSessionGeneration } from "@/lib/api/core";
import { createDatabaseRepairApi } from "@/lib/api/database-repair";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { DatabaseBackupDownloadError, downloadDatabaseBackup } from "@/lib/database-backup-download";
import { assertSensitiveStepUpCurrent, assertSensitiveStepUpReady, StepUpPausedError } from "@/lib/sensitive-step-up";
import { getTaskStatusMeta } from "@/lib/status";
import { StepUpPrerequisiteError } from "@/lib/step-up-prerequisite";
import { awaitingBackupAfterRepair } from "@/lib/task-repair-state";
import { formatBytes, getErrorMessage } from "@/lib/utils";
import type { DatabaseRepairOldCopy, DatabaseRepairPreview, TaskRecord, TaskRunRecord } from "@/types/domain";

const databaseRepairApi = createDatabaseRepairApi();
const RECENT_RUNS = 20;
const LINK = "rounded-sm text-sm font-medium text-foreground underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring";
const DATABASE_NAMES: Record<string, string | undefined> = {
  mysql: "MySQL", postgres: "PostgreSQL", mongodb: "MongoDB", redis: "Redis",
};

// The shared -50% translation can put the dialog between two pixels, which fades the footer separator depending
// on the content height. Margins center it without moving the painted layer.
const WHOLE_PIXEL_CENTER: CSSProperties = { inset: 0, margin: "auto", height: "fit-content", translate: "none" };

type DatabaseRepairDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  taskId: number;
  taskName: string;
  token: string | null;
  /**
   * Called when a repair, a check or a task action has settled, including a failed one and one that settled
   * after the dialog closed. `relatedTaskIds` are the tasks to read again; the result itself is not passed on
   * because a newer repair can already have replaced it.
   */
  onUpdated?: (relatedTaskIds: readonly number[]) => void;
  /** Omit when the user may not change tasks. Rejects when the server did not accept the request. */
  onEnableTask?: (taskId: number) => Promise<void>;
  /** Resolves with the submitted run, or `undefined` when no run could be confirmed. */
  onBackupNow?: (taskId: number) => Promise<number | undefined>;
  /** Called after the dialog asked to close. Without it the run opens in the log page. */
  onViewRun?: (taskId: number, runId: number) => void;
  onCloseAutoFocus?: DialogCloseAutoFocus;
};

/** `null` marks a task that could not be read. */
type TaskReads = ReadonlyMap<number, TaskRecord | null>;
type RepairFacts = { preview: DatabaseRepairPreview; tasks: TaskReads };

type FactsLoad =
  | { status: "loading" }
  | { status: "error"; message: string }
  | ({ status: "loaded" } & RepairFacts);

/** `undefined` while loading, `null` when the run history could not be read. */
type RunFacts = { latest?: TaskRunRecord; lastSuccess?: TaskRunRecord } | null | undefined;

type RepairAction = "repair" | "verify" | "check";
type TaskAction = "enable" | "backup";

export function DatabaseRepairDialog(props: DatabaseRepairDialogProps) {
  const { role } = useAuth();
  // A new task, session or role starts from an unloaded preview; no earlier answer may carry over.
  return (
    <DatabaseRepairDialogContent
      key={JSON.stringify([props.open, props.taskId, props.token, role, getAuthSessionGeneration()])}
      {...props}
      isAdmin={role === "admin"}
    />
  );
}

function DatabaseRepairDialogContent({
  open,
  onOpenChange,
  taskId,
  taskName,
  token,
  onUpdated,
  onEnableTask,
  onBackupNow,
  onViewRun,
  onCloseAutoFocus,
  isAdmin,
}: DatabaseRepairDialogProps & { isAdmin: boolean }) {
  const { t } = useTranslation();
  const resumeId = useId();
  const [load, setLoad] = useState<FactsLoad>({ status: "loading" });
  const [reloadNonce, setReloadNonce] = useState(0);
  const [pending, setPending] = useState<RepairAction | TaskAction | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [resumeSchedule, setResumeSchedule] = useState(false);
  // Tasks switched by the repair confirmed here. The server lists them only until the repair is done.
  const [repairedTaskIds, setRepairedTaskIds] = useState<readonly number[] | null>(null);
  const [submitted, setSubmitted] = useState<{ runId?: number } | null>(null);
  const closeRef = useRef<HTMLButtonElement>(null);
  const mountedRef = useRef(false);
  // A request outlives the render that started it.
  const handlersRef = useRef({ onUpdated, onEnableTask, onBackupNow });
  useEffect(() => {
    handlersRef.current = { onUpdated, onEnableTask, onBackupNow };
  }, [onUpdated, onEnableTask, onBackupNow]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (!open || !token) return;
    const controller = new AbortController();
    const { signal } = controller;
    databaseRepairApi.getDatabaseRepair(token, taskId, { signal })
      .then(async (preview) => ({ preview, tasks: await readTasks(token, preview, [taskId]) }))
      .then(
        (facts) => {
          if (!signal.aborted) setLoad({ status: "loaded", ...facts });
        },
        (error: unknown) => {
          if (!signal.aborted) setLoad({ status: "error", message: getErrorMessage(error, "") });
        },
      );
    return () => controller.abort();
  }, [open, reloadNonce, taskId, token]);

  const facts = load.status === "loaded" ? load : null;
  const preview = facts?.preview;
  const canRepair = isAdmin && preview?.canRepair === true;
  // When blocked, this reason means the backup service is down. Whether a directory already exists is then unknown.
  const serviceNotReady = preview?.state === "blocked" && preview.reason === "binding_required";
  const step = facts && !submitted ? nextStep(facts, taskId, repairedTaskIds !== null) : null;

  const run = async (action: RepairAction, request: (token: string) => Promise<DatabaseRepairPreview>) => {
    if (pending || !token || !preview) return;
    const generation = getAuthSessionGeneration();
    const sessionCurrent = () => getAuthSessionGeneration() === generation;
    const shown = () => mountedRef.current && sessionCurrent();
    const relatedTaskIds = action === "verify" ? [taskId] : [...new Set([taskId, ...preview.affectedTaskIds])];
    const show = async (next: DatabaseRepairPreview) => {
      const repaired = action === "repair" && next.state === "ready" ? relatedTaskIds : repairedTaskIds;
      const tasks = await readTasks(token, next, repaired ?? [taskId]);
      if (!shown()) return;
      setRepairedTaskIds(repaired);
      // The choice belongs to the plan it was made for.
      if (next.revision !== preview.revision) setResumeSchedule(false);
      setLoad({ status: "loaded", preview: next, tasks });
    };
    // The submitted button can disappear with the result, so focus moves to a control that stays.
    closeRef.current?.focus({ preventScroll: true });
    setPending(action);
    setNotice(null);
    try {
      let next: DatabaseRepairPreview;
      try {
        next = await request(token);
      } catch (error) {
        if (sessionCurrent()) handlersRef.current.onUpdated?.(relatedTaskIds);
        if (!shown()) return;
        setNotice(t(`databaseRepair.${action}Failed`, { error: getErrorMessage(error) }));
        setResumeSchedule(false);
        // Reading the state again does not check the file, so it must not clear a failed check.
        if (preview.oldCopy?.integrity === "failed") return;
        // A failed repair can already have prepared the directory and paused the task, so the earlier preview
        // is never shown again.
        setLoad({ status: "loading" });
        next = await databaseRepairApi.getDatabaseRepair(token, taskId);
        if (shown()) await show(next);
        return;
      }
      if (sessionCurrent()) handlersRef.current.onUpdated?.(relatedTaskIds);
      if (shown()) await show(next);
    } catch (reloadError) {
      if (shown()) setLoad({ status: "error", message: getErrorMessage(reloadError, "") });
    } finally {
      if (mountedRef.current) setPending(null);
    }
  };

  /** Submits one task action. The state is read before it and again after it; nothing is submitted twice. */
  const runTask = async (action: TaskAction) => {
    if (pending || !token || !preview) return;
    const generation = getAuthSessionGeneration();
    const sessionCurrent = () => getAuthSessionGeneration() === generation;
    const shown = () => mountedRef.current && sessionCurrent();
    const read = async (): Promise<RepairFacts> => {
      const next = keepCheckResult(await databaseRepairApi.getDatabaseRepair(token, taskId), preview);
      const current = { preview: next, tasks: await readTasks(token, next, repairedTaskIds ?? [taskId]) };
      if (shown()) setLoad({ status: "loaded", ...current });
      return current;
    };
    closeRef.current?.focus({ preventScroll: true });
    setPending(action);
    setNotice(null);
    try {
      const before = await read();
      if (!shown()) return;
      // The handlers can be withdrawn during the read, for example with the permission to change tasks.
      const { onEnableTask: enable, onBackupNow: backup } = handlersRef.current;
      const submit = action === "enable" ? enable : backup;
      if (!submit || nextStep(before, taskId, repairedTaskIds !== null) !== action) {
        handlersRef.current.onUpdated?.([taskId]);
        setNotice(t("databaseRepair.taskChanged"));
        return;
      }
      let accepted = true;
      try {
        const runId = await submit(taskId);
        if (action === "backup" && shown()) setSubmitted({ runId: typeof runId === "number" ? runId : undefined });
      } catch (error) {
        accepted = false;
        if (shown()) {
          setNotice(t(`databaseRepair.${action}Failed`, { error: getErrorMessage(error) }));
          // The request may have started a run, so it is not offered again.
          if (action === "backup" && !isRefused(error, t)) setSubmitted({});
        }
      }
      if (sessionCurrent()) handlersRef.current.onUpdated?.([taskId]);
      if (!shown()) return;
      const after = await read();
      if (action === "enable" && accepted && shown() && after.tasks.get(taskId)?.enabled !== true) {
        setNotice(t("databaseRepair.enableUnconfirmed"));
      }
    } catch (reloadError) {
      if (shown()) setLoad({ status: "error", message: getErrorMessage(reloadError, "") });
    } finally {
      if (mountedRef.current) setPending(null);
    }
  };

  const submittedRunId = submitted?.runId;
  const viewRun = onViewRun && ((runId: number) => {
    onOpenChange(false);
    onViewRun(taskId, runId);
  });

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg" className="flex flex-col" style={WHOLE_PIXEL_CENTER} onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader className="shrink-0 pr-10">
          <DialogTitle className="flex min-w-0 items-center gap-2 [overflow-wrap:anywhere]">
            <DatabaseBackup className="size-5 shrink-0 text-primary" aria-hidden />
            {t(canRepair ? "databaseRepair.repairTitle" : "databaseRepair.title", { name: taskName })}
          </DialogTitle>
          <DialogDescription>
            {t(canRepair
              ? "databaseRepair.repairDescription"
              : preview?.state === "ready" ? "databaseRepair.readyDescription" : "databaseRepair.description")}
          </DialogDescription>
          <DialogCloseButton className="right-2 top-2 p-2" />
        </DialogHeader>

        <DialogBody className="min-h-24 flex-1 space-y-4 overflow-y-auto border-t border-border pt-3">
          {notice ? <InlineAlert tone="warning">{notice}</InlineAlert> : null}

          {submitted ? (
            <InlineAlert tone={submittedRunId === undefined ? "warning" : "info"}>
              <p>
                {submittedRunId === undefined
                  ? t("databaseRepair.backupUnconfirmed")
                  : t("databaseRepair.backupSubmitted", { id: submittedRunId })}
              </p>
              {submittedRunId === undefined ? (
                <Link to={`/app/logs?task=${taskId}`} className={LINK}>{t("databaseRepair.viewTaskLogs")}</Link>
              ) : viewRun ? null : <RunLogsLink taskId={taskId} runId={submittedRunId} />}
            </InlineAlert>
          ) : null}

          {load.status === "loading" ? <LoadingState title={t("databaseRepair.loading")} rows={3} /> : null}
          {load.status === "error" ? (
            <InlineAlert tone="critical" title={t("databaseRepair.loadFailed")}>
              {load.message ? <p>{load.message}</p> : null}
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="mt-2"
                disabled={pending !== null}
                onClick={() => {
                  setLoad({ status: "loading" });
                  setReloadNonce((nonce) => nonce + 1);
                }}
              >
                {t("common.retry")}
              </Button>
            </InlineAlert>
          ) : null}

          {facts && preview ? (
            <div role="status">
              {canRepair ? (
                <p className="font-medium text-foreground">{t(`databaseRepair.summary.${preview.reason}`)}</p>
              ) : (
                <InlineAlert
                  live={false}
                  tone={preview.state === "available" || preview.state === "blocked" ? "warning" : "info"}
                  title={t(`databaseRepair.state.${preview.state}`)}
                >
                  {preview.state === "ready" ? (
                    <TaskStateText task={facts.tasks.get(taskId)} />
                  ) : (
                    <p>
                      {t(serviceNotReady
                        ? "databaseRepair.serviceNotReady"
                        : preview.reason === ""
                          ? `databaseRepair.stateHelp.${preview.state}`
                          : `databaseRepair.reason.${preview.reason}`)}
                    </p>
                  )}
                  {serviceNotReady && isAdmin ? (
                    <Link
                      to="/app/backups/overview#backup-assets-ga"
                      onClick={() => onOpenChange(false)}
                      className={LINK}
                    >
                      {t("databaseRepair.openReadiness")}
                    </Link>
                  ) : null}
                  {step && !(step === "enable" ? onEnableTask : onBackupNow) ? (
                    <Link to={`/app/tasks?taskIds=${taskId}`} onClick={() => onOpenChange(false)} className={LINK}>
                      {t("databaseRepair.openTasks")}
                    </Link>
                  ) : null}
                  {preview.state === "blocked" || (preview.state === "ready" && !facts.tasks.get(taskId)) ? (
                    <div className="mt-2">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        disabled={pending !== null}
                        onClick={() => void run("check", (sessionToken) => isAdmin && preview.oldCopy?.integrity === "failed"
                          ? databaseRepairApi.verifyDatabaseOldCopy(sessionToken, taskId)
                          : databaseRepairApi.getDatabaseRepair(sessionToken, taskId))}
                      >
                        {pending === "check" ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden /> : null}
                        {t("databaseRepair.recheck")}
                      </Button>
                    </div>
                  ) : null}
                </InlineAlert>
              )}
            </div>
          ) : null}

          {facts && preview ? (
            <div className="space-y-3">
              {preview.oldCopy ? (
                <OldCopyFacts
                  copy={preview.oldCopy}
                  taskId={taskId}
                  // The server checks an old file only against the manifest of the run that wrote it.
                  canVerify={isAdmin && preview.oldCopy.runId !== undefined && preview.oldCopy.status !== "missing"}
                  conflict={preview.state === "blocked" && preview.reason === "evidence_conflict"}
                  verifying={pending === "verify"}
                  onVerify={pending === null
                    ? () => void run("verify", (sessionToken) => databaseRepairApi.verifyDatabaseOldCopy(sessionToken, taskId))
                    : undefined}
                  download={isAdmin && token && preview.oldCopy.runId !== undefined
                    && preview.oldCopy.status === "present" && preview.oldCopy.integrity === "passed"
                    ? <OldCopyDownload token={token} taskId={taskId} disabled={pending !== null} />
                    : null}
                />
              ) : null}
              {canRepair ? (
                <Fact label={t("databaseRepair.plan.after")}>
                  <span>{describePlan(preview, t)}</span>
                </Fact>
              ) : null}
              {canRepair || (repairedTaskIds && repairedTaskIds.length > 1 && preview.state === "ready") ? (
                <AffectedTasks
                  ids={canRepair ? preview.affectedTaskIds : repairedTaskIds ?? []}
                  tasks={facts.tasks}
                  hosts={preview.currentHosts}
                  showEnabled={!canRepair}
                />
              ) : null}
              {canRepair && preview.configurationChanged ? (
                <p className="text-[hsl(var(--warning-text))]">
                  {preview.oldCopy?.configurationChanged && preview.oldCopy.runId !== undefined
                    ? t("databaseRepair.configurationChanged.thisTask", { id: preview.oldCopy.runId })
                    : t("databaseRepair.configurationChanged.otherTask")}
                </p>
              ) : null}
            </div>
          ) : null}

          {preview && canRepair ? (
            <div className="space-y-3 rounded-md border border-border p-3">
              <p>{t("databaseRepair.plan.effect")}</p>
              {preview.canResume ? (
                <div className="flex items-start gap-2">
                  <Checkbox
                    id={resumeId}
                    className="mt-0.5 border-muted-foreground"
                    checked={resumeSchedule}
                    disabled={pending !== null}
                    aria-describedby={`${resumeId}-hint`}
                    onCheckedChange={(checked) => setResumeSchedule(checked === true)}
                  />
                  <div className="min-w-0">
                    <label htmlFor={resumeId} className="cursor-pointer text-sm font-medium">
                      {t("databaseRepair.plan.resume")}
                    </label>
                    <p id={`${resumeId}-hint`} className="mt-0.5 text-xs text-muted-foreground">
                      {describeResume(preview, t)}
                    </p>
                  </div>
                </div>
              ) : (
                <p className="text-muted-foreground">{t("databaseRepair.plan.staysPaused")}</p>
              )}
            </div>
          ) : null}

          {preview && !isAdmin && (preview.state === "available" || preview.state === "preparing") ? (
            <p className="text-sm text-muted-foreground">{t("databaseRepair.adminRequired")}</p>
          ) : null}

          {preview && token ? (
            <RepairDetails preview={preview} taskId={taskId} token={token} isAdmin={isAdmin} submittedRunId={submittedRunId} />
          ) : null}
        </DialogBody>

        <DialogFooter className="shrink-0 flex-wrap">
          <Button ref={closeRef} type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {t(canRepair && pending === null ? "common.cancel" : "common.close")}
          </Button>
          {preview && canRepair ? (
            <Button
              type="button"
              className="h-auto min-h-9 max-w-full whitespace-normal"
              disabled={pending !== null}
              onClick={() => void run("repair", (sessionToken) => databaseRepairApi.repairDatabaseBackup(sessionToken, taskId, {
                revision: preview.revision,
                resumeSchedule: preview.canResume && resumeSchedule,
              }))}
            >
              {pending === "repair" ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : null}
              {t(pending === "repair"
                ? "databaseRepair.preparing"
                : preview.state === "preparing" ? "databaseRepair.continue" : "databaseRepair.confirm")}
            </Button>
          ) : null}
          {step === "enable" && onEnableTask ? (
            <Button type="button" loading={pending === "enable"} disabled={pending !== null}
              onClick={() => void runTask("enable")}>
              {t(pending === "enable" ? "databaseRepair.enabling" : "databaseRepair.enableTask")}
            </Button>
          ) : null}
          {step === "backup" && onBackupNow ? (
            <Button type="button" loading={pending === "backup"} disabled={pending !== null}
              onClick={() => void runTask("backup")}>
              {t(pending === "backup" ? "databaseRepair.submitting" : "databaseRepair.backupNow")}
            </Button>
          ) : null}
          {submittedRunId !== undefined && viewRun ? (
            <Button type="button" onClick={() => viewRun(submittedRunId)}>
              {t("databaseRepair.viewRun", { id: submittedRunId })}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** Reads the tasks named in the confirmation, or those whose state the finished repair left behind. */
async function readTasks(token: string, preview: DatabaseRepairPreview, repairedTaskIds: readonly number[]): Promise<TaskReads> {
  const ids = preview.canRepair ? preview.affectedTaskIds : preview.state === "ready" ? repairedTaskIds : [];
  return new Map(await Promise.all(ids.map(async (id) =>
    [id, await apiClient.getTask(token, id).catch(() => null)] as const)));
}

/** A plain read never checks the file, so an earlier result for the same file stays visible. */
function keepCheckResult(next: DatabaseRepairPreview, shown: DatabaseRepairPreview): DatabaseRepairPreview {
  const before = shown.oldCopy;
  const now = next.oldCopy;
  if (!before || !now || now.integrity !== "unchecked" || now.runId !== before.runId || now.size !== before.size) return next;
  return { ...next, oldCopy: { ...now, integrity: before.integrity } };
}

/** The one action that brings the repaired task closer to its first new backup, from server facts only. */
function nextStep({ preview, tasks }: RepairFacts, taskId: number, repairedHere: boolean): TaskAction | null {
  const task = tasks.get(taskId);
  if (preview.state !== "ready" || !task || task.archived || task.policyEnabled === false || isActive(task)) return null;
  // Without a dated run the order is unknown; a repair confirmed in this dialog still comes last.
  const waiting = repairedHere
    ? task.databaseRepair?.lastFinishedRelation !== "after_repair"
    : awaitingBackupAfterRepair(task);
  if (!waiting) return null;
  if (!task.enabled) return "enable";
  return task.dependsOnTaskId ? null : "backup";
}

/** Whether the request certainly started nothing: the server rejected it or the verification step never finished. */
function isRefused(error: unknown, t: TFunction): boolean {
  if (error instanceof ApiError) {
    const status = error.httpStatus ?? error.status;
    return status >= 400 && status < 500 && status !== 408;
  }
  return error instanceof StepUpPrerequisiteError || error instanceof StepUpPausedError
    || (error instanceof Error && error.message === t("stepUp.cancelled"));
}

function isActive(task: TaskRecord): boolean {
  return task.hasActiveRun === true || task.status === "running" || task.status === "retrying";
}

function describePlan(preview: DatabaseRepairPreview, t: TFunction): string {
  // A legacy source has no saved scope yet: only the built-in export file is recognized, so the repair makes it database-only.
  const scope = preview.backupScope ?? (preview.reason === "legacy_export_source" ? "database_only" : undefined);
  const engine = DATABASE_NAMES[preview.appProfile?.replace(/^docker-/, "") ?? ""];
  return [
    scope === "database_only" && engine
      ? t("databaseRepair.plan.engineOnly", { engine })
      : scope ? t(`databaseRepair.plan.scope.${scope}`) : "",
    t("databaseRepair.plan.singleCopy"),
  ].join("");
}

function describeResume({ affectedTaskIds, resumableTaskIds }: DatabaseRepairPreview, t: TFunction): string {
  if (affectedTaskIds.length < 2) return t("databaseRepair.plan.resumeHint");
  if (!resumableTaskIds) return t("databaseRepair.plan.resumeEligible");
  const list = (ids: readonly number[]) => ids.map((id) => `#${id}`).join(", ");
  const paused = affectedTaskIds.filter((id) => !resumableTaskIds.includes(id));
  return paused.length === 0
    ? t("databaseRepair.plan.resumeAll", { tasks: list(resumableTaskIds) })
    : t("databaseRepair.plan.resumeSome", { tasks: list(resumableTaskIds), paused: list(paused) });
}

function isBackupRun(run: TaskRunRecord): boolean {
  return run.triggerType !== "restore" && run.triggerType !== "drill" && run.triggerType !== "migration";
}

/** Most specific cause the run itself recorded, as a locale key. The current configuration is not evidence for it. */
function recordedCause(run: TaskRunRecord): string | null {
  if (run.diagnostic?.protectionReason) return `databaseRepair.diagnostic.protection.${run.diagnostic.protectionReason}`;
  if (run.diagnostic?.reason) return `databaseRepair.diagnostic.reason.${run.diagnostic.reason}`;
  return run.legacyReason ? `databaseRepair.diagnostic.legacy.${run.legacyReason}` : null;
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid gap-x-3 gap-y-0.5 text-sm sm:grid-cols-[8rem_minmax(0,1fr)]">
      <span className="text-muted-foreground">{label}</span>
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">{children}</div>
    </div>
  );
}

function RunLogsLink({ taskId, runId }: { taskId: number; runId: number }) {
  const { t } = useTranslation();
  return (
    <Link to={`/app/logs?task=${taskId}&run=${runId}`} className={LINK}>
      <Terminal className="mr-1 inline size-3.5" aria-hidden />
      {t("databaseRepair.runs.viewLogs", { id: runId })}
    </Link>
  );
}

/** What the repaired task does next, from the task as the server returned it. */
function TaskStateText({ task }: { task: TaskRecord | null | undefined }) {
  const { t } = useTranslation();
  if (!task) return <p>{t("databaseRepair.taskState.unread")}</p>;
  if (task.archived) return <p>{t("databaseRepair.taskState.archived")}</p>;
  if (isActive(task)) return <p>{t("databaseRepair.taskState.active")}</p>;
  if (task.policyEnabled === false) return (
    <div>
      <p>{t("databaseRepair.taskState.policyDisabled")}</p>
      {task.policyId ? <Link to={`/app/policies?policyId=${task.policyId}&returnTask=${task.id}`} className={LINK}>{t("tasks.viewPolicy")}</Link> : null}
    </div>
  );
  if (!task.enabled) return <p>{t(task.cronSpec ? "databaseRepair.taskState.pausedSchedule" : "databaseRepair.taskState.paused")}</p>;
  return (
    <p>
      {t("databaseRepair.taskState.enabled")}
      {task.databaseRepair?.lastFinishedRelation === "after_repair" ? null : t("databaseRepair.taskState.noNewBackup")}
      {task.dependsOnTaskId
        ? t("databaseRepair.taskState.upstream", { id: task.dependsOnTaskId })
        : task.nextRunAt ? t("databaseRepair.taskState.nextRun", { time: task.nextRunAt }) : null}
    </p>
  );
}

function AffectedTasks({ ids, tasks, hosts, showEnabled }: {
  ids: readonly number[];
  tasks: TaskReads;
  hosts?: Record<number, string>;
  showEnabled: boolean;
}) {
  const { t } = useTranslation();
  return (
    <Fact label={t("databaseRepair.plan.affected")}>
      <ul className="min-w-0 space-y-1 [overflow-wrap:anywhere]">
        {ids.map((id) => {
          const task = tasks.get(id);
          return (
            <li key={id}>
              {task
                ? t("databaseRepair.plan.affectedTask", { id, name: task.name || task.policyName, node: task.nodeName })
                : t("databaseRepair.plan.affectedUnread", { id })}
              {hosts?.[id] ? <span className="ml-1 font-mono">({hosts[id]})</span> : null}
              {showEnabled && task ? (
                <Badge tone="neutral" className="ml-2">
                  {t(task.enabled ? "databaseRepair.taskState.enabledBadge" : "databaseRepair.taskState.pausedBadge")}
                </Badge>
              ) : null}
            </li>
          );
        })}
      </ul>
    </Fact>
  );
}

/** Paths and history support the decision but are not needed for it. They are read when first opened. */
function RepairDetails({ preview, taskId, token, isAdmin, submittedRunId }: {
  preview: DatabaseRepairPreview;
  taskId: number;
  token: string;
  isAdmin: boolean;
  submittedRunId?: number;
}) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  return (
    <details
      className="group min-w-0 rounded-lg border border-border"
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary className="flex min-h-11 cursor-pointer list-none items-center gap-2 rounded-lg px-3 text-xs font-semibold hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring [&::-webkit-details-marker]:hidden">
        <ChevronRight aria-hidden className="size-4 shrink-0 text-muted-foreground group-open:rotate-90 !transition-none" />
        {t("databaseRepair.details")}
      </summary>
      {open ? (
        <div className="space-y-3 px-3 pb-3">
          {preview.oldCopy?.location ? (
            <Fact label={t("databaseRepair.oldCopy.location")}>
              <span className="break-all font-mono text-xs">{preview.oldCopy.location}</span>
            </Fact>
          ) : null}
          {preview.newLocation ? (
            <Fact label={t("databaseRepair.plan.newLocation")}>
              <span className="break-all font-mono text-xs">{preview.newLocation}</span>
            </Fact>
          ) : null}
          <RunHistoryFacts
            key={submittedRunId}
            taskId={taskId}
            token={token}
            linkedRunIds={[preview.oldCopy?.runId, submittedRunId]}
          />
          {preview.oldCopy ? (
            <>
              <Fact label={t("databaseRepair.oldCopy.restore")}>
                <span>{t("databaseRepair.oldCopy.restoreUnproven")}</span>
              </Fact>
              <p className="text-xs text-muted-foreground">{t("databaseRepair.oldCopy.unlinked")}</p>
            </>
          ) : null}
          {isAdmin ? <Link to="/app/audit" className={LINK}>{t("databaseRepair.viewAudit")}</Link> : null}
        </div>
      ) : null}
    </details>
  );
}

function RunHistoryFacts({ taskId, token, linkedRunIds }: {
  taskId: number;
  token: string;
  /** Runs whose logs are already linked in the dialog. */
  linkedRunIds: readonly (number | undefined)[];
}) {
  const { t } = useTranslation();
  const [runs, setRuns] = useState<RunFacts>(undefined);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    Promise.all([
      apiClient.getTaskRuns(token, taskId, { pageSize: RECENT_RUNS, signal }),
      apiClient.getTaskRuns(token, taskId, { pageSize: RECENT_RUNS, status: "success", signal }),
    ]).then(
      ([recent, successful]) => {
        if (!signal.aborted) {
          setRuns({
            latest: recent.items.find((run) => run.taskId === taskId && isBackupRun(run)),
            lastSuccess: successful.items.find((run) => run.taskId === taskId && run.status === "success" && isBackupRun(run)),
          });
        }
      },
      () => {
        if (!signal.aborted) setRuns(null);
      },
    );
    return () => controller.abort();
  }, [taskId, token]);

  const cause = runs?.latest?.status === "failed" ? recordedCause(runs.latest) : null;
  return (
    <>
      <RunRow label={t("databaseRepair.runs.latest")} run={runs?.latest} runs={runs} linkedRunIds={linkedRunIds} />
      {cause ? <Fact label={t("databaseRepair.diagnostic.reasonLabel")}><span>{t(cause)}</span></Fact> : null}
      <RunRow
        label={t("databaseRepair.runs.lastSuccess")}
        run={runs?.lastSuccess}
        runs={runs}
        linkedRunIds={[...linkedRunIds, runs?.latest?.id]}
      />
    </>
  );
}

function RunRow({ label, run, runs, linkedRunIds }: {
  label: string;
  run?: TaskRunRecord;
  runs: RunFacts;
  linkedRunIds: readonly (number | undefined)[];
}) {
  const { t } = useTranslation();
  if (!run) {
    return (
      <Fact label={label}>
        <span>{t(runs === undefined
          ? "databaseRepair.runs.loading"
          : runs === null ? "databaseRepair.runs.unavailable" : "databaseRepair.runs.none")}</span>
      </Fact>
    );
  }
  const status = getTaskStatusMeta(run.status);
  return (
    <Fact label={label}>
      <Badge tone={status.variant}>{status.label}</Badge>
      <span className="tabular-nums">{run.finishedAt && run.finishedAt !== "-" ? run.finishedAt : run.createdAt}</span>
      {linkedRunIds.includes(run.id) ? <span>#{run.id}</span> : <RunLogsLink taskId={run.taskId} runId={run.id} />}
    </Fact>
  );
}

/** Downloads the checked old file with a one-time ticket. Each attempt needs a new verification code. */
function OldCopyDownload({ token, taskId, disabled }: { token: string; taskId: number; disabled: boolean }) {
  const { t } = useTranslation();
  const { ensureStepUpProof, totpEnabled } = useAuth();
  const [state, setState] = useState<"idle" | "working" | "downloading" | "scanning" | "started">("idle");
  const [percent, setPercent] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const controllerRef = useRef<AbortController | null>(null);
  const buttonRef = useRef<HTMLButtonElement>(null);
  const busy = state === "working" || state === "downloading";
  useEffect(() => () => controllerRef.current?.abort(), []);

  const download = async () => {
    const controller = new AbortController();
    const { signal } = controller;
    controllerRef.current = controller;
    setState("working");
    setError(null);
    try {
      const generation = assertSensitiveStepUpReady({ token, totpEnabled });
      // Register first so an unavailable file is reported before asking for a code.
      const artifactId = await databaseRepairApi.registerDatabaseOldCopy(token, taskId, { signal });
      assertSensitiveStepUpCurrent(generation);
      const proof = await ensureStepUpProof(STEP_UP_ACTIONS.assetDownload, { persist: false, reuseCached: false, signal });
      assertSensitiveStepUpCurrent(generation);
      const result = await databaseRepairApi.issueDatabaseOldCopyTicket(token, artifactId, proof, { signal });
      assertSensitiveStepUpCurrent(generation);
      if (signal.aborted) return;
      if (result.state === "pending") {
        setState("scanning");
        return;
      }
      setPercent(0);
      setState("downloading");
      await downloadDatabaseBackup(result, {
        signal,
        assertCurrent: () => assertSensitiveStepUpCurrent(generation),
        onProgress: (received, total) => setPercent(Math.floor((received / total) * 100)),
      });
      setState("started");
    } catch (cause) {
      if (signal.aborted) return;
      setState("idle");
      setError(cause instanceof DatabaseBackupDownloadError
        ? t(`databaseRepair.oldCopy.downloadError.${cause.code}`)
        : getErrorMessage(cause));
    }
  };

  const cancel = () => {
    controllerRef.current?.abort();
    setState("idle");
    // The cancel button disappears with the progress bar.
    buttonRef.current?.focus();
  };

  if (!totpEnabled) return <StepUpPrerequisiteNotice />;
  return (
    <div className="space-y-2">
      <Button
        ref={buttonRef}
        type="button"
        variant="outline"
        size="sm"
        disabled={disabled}
        // Stays focusable while busy, so focus returns here after the verification prompt.
        aria-disabled={busy}
        onClick={() => {
          if (!busy) void download();
        }}
      >
        {busy
          ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
          : <Download className="mr-1 size-3.5" aria-hidden />}
        {t(state === "working"
          ? "databaseRepair.oldCopy.downloadPreparing"
          : state === "downloading"
            ? "databaseRepair.oldCopy.downloading"
            : state === "scanning" ? "databaseRepair.oldCopy.downloadAgain" : "databaseRepair.oldCopy.download")}
      </Button>
      {state === "downloading" ? (
        <div className="flex items-center gap-3">
          <div
            role="progressbar"
            aria-label={t("databaseRepair.oldCopy.downloading")}
            aria-valuenow={percent}
            aria-valuemin={0}
            aria-valuemax={100}
            className="h-2 min-w-0 flex-1 overflow-hidden rounded-full bg-muted"
          >
            <div className="h-2 rounded-full bg-info transition-[width]" style={{ width: `${percent}%` }} />
          </div>
          <span className="text-xs tabular-nums text-muted-foreground" aria-hidden>{percent}%</span>
          <Button type="button" variant="ghost" size="sm" onClick={cancel}>
            {t("databaseRepair.oldCopy.downloadCancel")}
          </Button>
        </div>
      ) : null}
      <div role="status" className="text-xs text-muted-foreground">
        {state === "downloading" ? <p>{t("databaseRepair.oldCopy.downloadKeepOpen")}</p> : null}
        {state === "scanning" ? <p>{t("databaseRepair.oldCopy.scanPending")}</p> : null}
        {state === "started" ? <p>{t("databaseRepair.oldCopy.downloadStarted")}</p> : null}
      </div>
      {error ? <InlineAlert tone="warning">{t("databaseRepair.oldCopy.downloadFailed", { error })}</InlineAlert> : null}
    </div>
  );
}

function OldCopyFacts({ copy, taskId, canVerify, conflict, verifying, onVerify, download }: {
  copy: DatabaseRepairOldCopy;
  taskId: number;
  canVerify: boolean;
  /** Records exist but contradict the current task, which is not the same as having none. */
  conflict: boolean;
  verifying: boolean;
  onVerify?: () => void;
  download: ReactNode;
}) {
  const { t } = useTranslation();
  const statusTone = copy.status === "present" ? "info" : copy.status === "unchecked" ? "neutral" : "warning";
  const integrityTone = copy.integrity === "passed" ? "success" : copy.integrity === "failed" ? "destructive" : "neutral";
  return (
    <Fact label={t("databaseRepair.oldCopy.title")}>
      <Badge tone={statusTone}>{t(`databaseRepair.oldCopy.status.${copy.status}`)}</Badge>
      {copy.size > 0 ? <span>{formatBytes(copy.size)}</span> : null}
      {copy.runId ? <RunLogsLink taskId={taskId} runId={copy.runId} /> : null}
      {copy.status === "present" ? <p className="w-full text-muted-foreground">{t("databaseRepair.oldCopy.kept")}</p> : null}
      {copy.runId === undefined ? (
        <p className="w-full">{t(conflict ? "databaseRepair.oldCopy.conflictingRecord" : "databaseRepair.oldCopy.noRecord")}</p>
      ) : (
        <span className="text-muted-foreground">
          {t("databaseRepair.oldCopy.integrity")}{" "}
          <Badge tone={integrityTone}>{t(`databaseRepair.oldCopy.integrityStatus.${copy.integrity}`)}</Badge>
        </span>
      )}
      {canVerify ? (
        <Button type="button" variant="outline" size="sm" disabled={!onVerify} onClick={onVerify}>
          {verifying
            ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
            : <ShieldCheck className="mr-1 size-3.5" aria-hidden />}
          {t(verifying ? "databaseRepair.oldCopy.verifying" : copy.integrity === "unchecked" ? "databaseRepair.oldCopy.verify" : "databaseRepair.oldCopy.verifyAgain")}
        </Button>
      ) : null}
      {canVerify && copy.status === "present" && copy.integrity === "unchecked" ? (
        <span className="text-xs text-muted-foreground">{t("databaseRepair.oldCopy.downloadNeedsCheck")}</span>
      ) : null}
      {download ? <div className="w-full">{download}</div> : null}
    </Fact>
  );
}
