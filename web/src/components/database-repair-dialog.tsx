import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { DatabaseBackup, Download, Loader2, ShieldCheck, Terminal } from "lucide-react";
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
import { createDatabaseRepairApi } from "@/lib/api/database-repair";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { DatabaseBackupDownloadError, downloadDatabaseBackup } from "@/lib/database-backup-download";
import { formatTime } from "@/lib/date-utils";
import { assertSensitiveStepUpCurrent, assertSensitiveStepUpReady } from "@/lib/sensitive-step-up";
import { getTaskStatusMeta } from "@/lib/status";
import { formatBytes, getErrorMessage } from "@/lib/utils";
import type { DatabaseRepairOldCopy, DatabaseRepairPreview, TaskRecord, TaskRunRecord } from "@/types/domain";

const databaseRepairApi = createDatabaseRepairApi();
const RECENT_RUNS = 20;

type DatabaseRepairDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  taskId: number;
  taskName: string;
  token: string | null;
  /**
   * Called with the current state after a repair or a check, including a failed one. `relatedTaskIds` are
   * the tasks whose state may have changed with it.
   */
  onUpdated?: (preview: DatabaseRepairPreview, relatedTaskIds: readonly number[]) => void;
  onCloseAutoFocus?: DialogCloseAutoFocus;
};

type PreviewLoad =
  | { status: "loading" }
  | { status: "error"; message: string }
  | { status: "loaded"; preview: DatabaseRepairPreview };

/** `undefined` while loading, `null` when the run history could not be read. */
type RunFacts = { latest?: TaskRunRecord; lastSuccess?: TaskRunRecord } | null | undefined;

type RepairAction = "repair" | "verify" | "check";

export function DatabaseRepairDialog(props: DatabaseRepairDialogProps) {
  const { role } = useAuth();
  // A new task, session or role starts from an unloaded preview; no earlier answer may carry over.
  return (
    <DatabaseRepairDialogContent
      key={JSON.stringify([props.open, props.taskId, props.token, role])}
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
  onCloseAutoFocus,
  isAdmin,
}: DatabaseRepairDialogProps & { isAdmin: boolean }) {
  const { t } = useTranslation();
  const resumeId = useId();
  const [load, setLoad] = useState<PreviewLoad>({ status: "loading" });
  const [runs, setRuns] = useState<RunFacts>(undefined);
  const [reloadNonce, setReloadNonce] = useState(0);
  // `null` when a task could not be read; a missing entry is still loading.
  const [affectedTasks, setAffectedTasks] = useState<ReadonlyMap<number, TaskRecord | null>>(() => new Map());
  const [pending, setPending] = useState<RepairAction | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [resumeSchedule, setResumeSchedule] = useState(false);
  const [prepared, setPrepared] = useState<{ resumed: boolean } | null>(null);
  const closeRef = useRef<HTMLButtonElement>(null);
  const mountedRef = useRef(false);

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
    databaseRepairApi.getDatabaseRepair(token, taskId, { signal }).then(
      (preview) => {
        if (!signal.aborted) setLoad({ status: "loaded", preview });
      },
      (error: unknown) => {
        if (!signal.aborted) {
          setLoad({ status: "error", message: getErrorMessage(error, t("databaseRepair.loadFailed")) });
        }
      },
    );
    return () => controller.abort();
  }, [open, reloadNonce, t, taskId, token]);

  useEffect(() => {
    if (!open || !token) return;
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
  }, [open, taskId, token]);

  const preview = load.status === "loaded" ? load.preview : null;
  const canRepair = isAdmin && preview?.canRepair === true;
  const revision = preview?.revision;
  const affectedKey = canRepair ? preview.affectedTaskIds.join(",") : "";
  // The confirmation names the node each task uses now, read together with the revision being confirmed.
  useEffect(() => {
    if (!token || affectedKey === "") return;
    let current = true;
    const settle = (id: number, task: TaskRecord | null) => {
      if (current) setAffectedTasks((tasks) => new Map(tasks).set(id, task));
    };
    for (const id of affectedKey.split(",").map(Number)) {
      apiClient.getTask(token, id).then((task) => settle(id, task), () => settle(id, null));
    }
    return () => {
      current = false;
    };
  }, [affectedKey, revision, token]);

  // Not an obstacle by itself, so it is explained only where a repair is the next step.
  const configurationChanged = preview?.configurationChanged === true
    && (preview.state === "available" || preview.state === "preparing");
  // When blocked, this reason means the backup service is down. Whether a directory already exists is then unknown.
  const serviceNotReady = preview?.state === "blocked" && preview.reason === "binding_required";
  const latestCause = runs?.latest?.status === "failed" ? recordedCause(runs.latest) : null;
  // The server checks an old file only against the manifest of the run that wrote it.
  const canVerify = isAdmin && preview?.oldCopy?.runId !== undefined && preview.oldCopy.status !== "missing";
  // A legacy source has no saved scope yet: only the built-in export file is recognized, so the repair makes it database-only.
  const plannedScope = preview?.backupScope
    ?? (preview?.reason === "legacy_export_source" ? "database_only" : undefined);

  const run = async (action: RepairAction, request: (token: string) => Promise<DatabaseRepairPreview>) => {
    if (pending || !token) return;
    const relatedTaskIds = action === "verify" ? [] : preview?.affectedTaskIds ?? [];
    // The submitted button can disappear with the result, so focus moves to a control that stays.
    closeRef.current?.focus({ preventScroll: true });
    setPending(action);
    setNotice(null);
    try {
      const next = await request(token);
      onUpdated?.(next, relatedTaskIds);
      if (!mountedRef.current) return;
      setLoad({ status: "loaded", preview: next });
      if (action === "repair" && next.state === "ready") setPrepared({ resumed: resumeSchedule });
    } catch (error) {
      if (mountedRef.current) {
        setNotice(t(`databaseRepair.${action}Failed`, { error: getErrorMessage(error) }));
        setResumeSchedule(false);
        setLoad({ status: "loading" });
      }
      // A failed repair can already have prepared the directory and paused the task, so the earlier preview
      // is never shown again and the caller learns the current state too.
      try {
        if (preview?.oldCopy?.integrity === "failed") {
          setLoad({ status: "loaded", preview });
          return;
        }
        const current = await databaseRepairApi.getDatabaseRepair(token, taskId);
        onUpdated?.(current, relatedTaskIds);
        if (mountedRef.current) setLoad({ status: "loaded", preview: current });
      } catch (reloadError) {
        if (mountedRef.current) {
          setLoad({ status: "error", message: getErrorMessage(reloadError, t("databaseRepair.loadFailed")) });
        }
      }
    } finally {
      if (mountedRef.current) setPending(null);
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg" className="flex flex-col" onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader className="shrink-0 pr-10">
          <DialogTitle className="flex min-w-0 items-center gap-2 [overflow-wrap:anywhere]">
            <DatabaseBackup className="size-5 shrink-0 text-primary" aria-hidden />
            {t("databaseRepair.title", { name: taskName })}
          </DialogTitle>
          <DialogDescription>{t(canRepair ? "databaseRepair.reviewPlan" : "databaseRepair.description")}</DialogDescription>
          <DialogCloseButton className="right-2 top-2 p-2" />
        </DialogHeader>

        <DialogBody className="min-h-24 flex-1 space-y-5 overflow-y-auto border-t border-border pt-3">
          {notice ? <InlineAlert tone="warning">{notice}</InlineAlert> : null}

          {load.status === "loading" ? <LoadingState title={t("databaseRepair.loading")} rows={3} /> : null}
          {load.status === "error" ? (
            <InlineAlert tone="critical" title={t("databaseRepair.loadFailed")}>
              <p>{load.message}</p>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="mt-2"
                onClick={() => {
                  setLoad({ status: "loading" });
                  setReloadNonce((nonce) => nonce + 1);
                }}
              >
                {t("common.retry")}
              </Button>
            </InlineAlert>
          ) : null}

          {preview ? (
            <div role="status" className="space-y-3">
              <InlineAlert
                live={false}
                tone={preview.state === "available" || preview.state === "blocked" ? "warning" : "info"}
                title={t(`databaseRepair.state.${preview.state}`)}
              >
                <p>
                  {t(serviceNotReady
                    ? "databaseRepair.serviceNotReady"
                    : preview.reason === ""
                      ? `databaseRepair.stateHelp.${preview.state}`
                      : `databaseRepair.reason.${preview.reason}`)}
                </p>
                {serviceNotReady && isAdmin ? (
                  <Link
                    to="/app/backups/overview#backup-assets-ga"
                    onClick={() => onOpenChange(false)}
                    className="mt-1 inline-block rounded-sm font-medium text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    {t("databaseRepair.openReadiness")}
                  </Link>
                ) : null}
                {preview.state === "blocked" ? (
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
                {prepared ? (
                  <p className="mt-1">{t(prepared.resumed ? "databaseRepair.scheduleResumed" : "databaseRepair.schedulePaused")}</p>
                ) : null}
              </InlineAlert>
              {configurationChanged ? (
                <InlineAlert live={false} tone="info" title={t("databaseRepair.configurationChanged.title")}>
                  <p>
                    {preview.oldCopy?.configurationChanged && preview.oldCopy.runId !== undefined
                      ? t("databaseRepair.configurationChanged.thisTask", { id: preview.oldCopy.runId })
                      : t("databaseRepair.configurationChanged.otherTask")}
                  </p>
                  <p className="mt-1">{t("databaseRepair.configurationChanged.effect")}</p>
                </InlineAlert>
              ) : null}
            </div>
          ) : null}

          <Section title={t("databaseRepair.runs.title")}>
            <RunRow label={t("databaseRepair.runs.latest")} run={runs?.latest} runs={runs} />
            {latestCause ? <Fact label={t("databaseRepair.diagnostic.reasonLabel")}>{t(latestCause)}</Fact> : null}
            <RunRow label={t("databaseRepair.runs.lastSuccess")} run={runs?.lastSuccess} runs={runs} />
          </Section>

          {preview?.oldCopy ? (
            <OldCopySection
              copy={preview.oldCopy}
              taskId={taskId}
              verifying={pending === "verify"}
              onVerify={pending === null
                ? () => void run("verify", (sessionToken) => databaseRepairApi.verifyDatabaseOldCopy(sessionToken, taskId))
                : undefined}
              canVerify={canVerify}
              conflict={preview.state === "blocked" && preview.reason === "evidence_conflict"}
              download={canVerify && token && preview.oldCopy.status === "present" ? (
                preview.oldCopy.integrity === "passed"
                  ? <OldCopyDownload token={token} taskId={taskId} disabled={pending !== null} />
                  : <p className="text-xs text-muted-foreground">{t("databaseRepair.oldCopy.downloadNeedsCheck")}</p>
              ) : null}
            />
          ) : null}

          {preview && canRepair ? (
            <Section title={t("databaseRepair.plan.title")}>
              {preview.newLocation ? (
                <Fact label={t("databaseRepair.plan.newLocation")}>
                  <span className="break-all font-mono text-xs">{preview.newLocation}</span>
                </Fact>
              ) : null}
              {plannedScope ? (
                <Fact label={t("databaseRepair.plan.scope")}>{t(`databaseRepair.scope.${plannedScope}`)}</Fact>
              ) : null}
              {preview.affectedTaskIds.length > 0 ? (
                <Fact label={t("databaseRepair.plan.affected")}>
                  <ul className="min-w-0 space-y-1 [overflow-wrap:anywhere]">
                    {preview.affectedTaskIds.map((id) => {
                      const task = affectedTasks.get(id);
                      return (
                        <li key={id}>
                          {task
                            ? t("databaseRepair.plan.affectedTask", {
                                id, name: task.name || task.policyName, node: task.nodeName,
                              })
                            : task === null ? t("databaseRepair.plan.affectedUnread", { id }) : `#${id}`}
                          {preview.currentHosts?.[id] && <span className="ml-1 font-mono">({preview.currentHosts[id]})</span>}
                        </li>
                      );
                    })}
                  </ul>
                </Fact>
              ) : null}
              <ul className="list-disc space-y-1 pl-5 text-sm text-muted-foreground">
                {preview.configurationChanged ? <li>{t("databaseRepair.plan.currentConfiguration")}</li> : null}
                <li>{t("databaseRepair.plan.sameTask")}</li>
                {preview.oldCopy ? <li>{t("databaseRepair.plan.keepsOld")}</li> : null}
                <li>{t("databaseRepair.plan.singleCopy")}</li>
                <li>{t("databaseRepair.plan.noRun")}</li>
                {preview.canResume ? null : <li>{t("databaseRepair.plan.staysPaused")}</li>}
              </ul>
              {preview.canResume ? (
                <div className="flex items-start gap-2 rounded-md border border-border p-3">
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
                      {t("databaseRepair.plan.resumeHint")}
                    </p>
                  </div>
                </div>
              ) : null}
            </Section>
          ) : null}

          {preview && !isAdmin && (preview.state === "available" || preview.state === "preparing") ? (
            <p className="text-sm text-muted-foreground">{t("databaseRepair.adminRequired")}</p>
          ) : null}

        <DialogFooter className="flex-wrap px-0 pb-0">
          <Button ref={closeRef} type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {t("common.close")}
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
        </DialogFooter>
        </DialogBody>
      </DialogContent>
    </Dialog>
  );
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

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-semibold text-foreground">{title}</h3>
      {children}
    </section>
  );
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
    <Link
      to={`/app/logs?task=${taskId}&run=${runId}`}
      className="inline-flex items-center gap-1 rounded-sm text-sm font-medium text-foreground underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
    >
      <Terminal className="size-3.5" aria-hidden />
      {t("databaseRepair.runs.viewLogs", { id: runId })}
    </Link>
  );
}

function RunRow({ label, run, runs }: { label: string; run?: TaskRunRecord; runs: RunFacts }) {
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
      <RunLogsLink taskId={run.taskId} runId={run.id} />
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

function OldCopySection({ copy, taskId, canVerify, conflict, verifying, onVerify, download }: {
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
    <Section title={t("databaseRepair.oldCopy.title")}>
      <Fact label={t("databaseRepair.oldCopy.file")}>
        <Badge tone={statusTone}>{t(`databaseRepair.oldCopy.status.${copy.status}`)}</Badge>
        {copy.size > 0 ? <span>{formatBytes(copy.size)}</span> : null}
        {copy.checkedAt ? (
          <time dateTime={copy.checkedAt} className="text-muted-foreground">
            {t("databaseRepair.oldCopy.checkedAt", { time: formatTime(copy.checkedAt) })}
          </time>
        ) : null}
        {copy.runId ? <RunLogsLink taskId={taskId} runId={copy.runId} /> : null}
      </Fact>
      {copy.location ? (
        <Fact label={t("databaseRepair.oldCopy.location")}>
          <span className="break-all font-mono text-xs">{copy.location}</span>
        </Fact>
      ) : null}
      <Fact label={t("databaseRepair.oldCopy.integrity")}>
        <Badge tone={integrityTone}>{t(`databaseRepair.oldCopy.integrityStatus.${copy.integrity}`)}</Badge>
        {copy.runId === undefined ? (
          <span>{t(conflict ? "databaseRepair.oldCopy.conflictingRecord" : "databaseRepair.oldCopy.noRecord")}</span>
        ) : null}
        {canVerify ? (
          <Button type="button" variant="outline" size="sm" disabled={!onVerify} onClick={onVerify}>
            {verifying
              ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
              : <ShieldCheck className="mr-1 size-3.5" aria-hidden />}
            {t(verifying ? "databaseRepair.oldCopy.verifying" : "databaseRepair.oldCopy.verify")}
          </Button>
        ) : null}
      </Fact>
      {download}
      <Fact label={t("databaseRepair.oldCopy.restore")}>{t("databaseRepair.oldCopy.restoreUnproven")}</Fact>
      <p className="text-xs text-muted-foreground">{t("databaseRepair.oldCopy.unlinked")}</p>
    </Section>
  );
}
