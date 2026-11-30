import { useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { useAuth } from "@/context/auth-context.hooks";
import { useTranslation } from "react-i18next";
import { Cloud, DatabaseZap, KeyRound, Layers3, Loader2, RotateCcw, ShieldCheck } from "lucide-react";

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
import { InlineAlert } from "@/components/ui/inline-alert";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { createTaskVersioningApi } from "@/lib/api/task-versioning-api";
import { getRcloneVersioningErrorCode, type RcloneVersioningErrorCode } from "@/lib/api/task-response-mappers";
import { formatTime } from "@/lib/date-utils";
import type {
  RcloneBindingSetupResult,
  RcloneEncryptionProfile,
  RclonePublicationReasonCode,
  RclonePublicationState,
  RclonePublicationSummary,
  RcloneVersionedPublicationMode,
  RcloneVersioningMigrationChoice,
  RcloneVersioningPreflightResult,
  TaskRecord,
} from "@/types/domain";

const apiClient = createTaskVersioningApi();

type TaskRcloneVersioningDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  task: TaskRecord | null;
  token: string | null;
  onUpdated: () => void | Promise<void>;
  onCloseAutoFocus?: DialogCloseAutoFocus;
};

type BusyAction = "portable" | "native-setup" | "native" | "preflight" | "activate" | "rollback" | null;
type NoticeCode = RclonePublicationReasonCode | RcloneVersioningErrorCode;
type BootstrapMode = "workload_chain" | "static_sts_bootstrap";

function stateTone(state: RclonePublicationState): "success" | "warning" | "destructive" | "info" | "neutral" {
  switch (state) {
    case "ready":
    case "committed":
      return "success";
    case "preparing":
    case "verifying":
    case "capability_settling":
      return "info";
    case "degraded":
    case "preflight_required":
    case "credential_setup_required":
    case "rollback_prepared":
      return "warning";
    case "at_risk":
    case "failed":
    case "blocked":
      return "destructive";
    default:
      return "neutral";
  }
}

function useAdminDialogAttempt(open: boolean, token: string | null) {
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
  }, [open, token, authToken, role]);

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

/** Orders canonical unsigned decimal revisions without converting them to Number. */
function compareCanonicalRevision(left: string, right: string): number {
  if (left.length !== right.length) return left.length < right.length ? -1 : 1;
  if (left === right) return 0;
  return left < right ? -1 : 1;
}

/** Returns the setup's durable base revision only while the ticket can still be sent with secrets. */
function usableSetupBase(setup: RcloneBindingSetupResult | null, nowMs: number): string | null {
  if (!setup || !/^[a-f0-9]{32}$/.test(setup.setupId) || setup.baseBindingRevision === null) return null;
  if (!(Date.parse(setup.expiresAt) > nowMs)) return null;
  return setup.baseBindingRevision;
}

export function TaskRcloneVersioningDialog(props: TaskRcloneVersioningDialogProps) {
  const { role, token: authToken } = useAuth();
  return <TaskRcloneVersioningSummaryHost key={JSON.stringify([
    props.open, props.task?.id, props.token, authToken, role,
  ])} {...props} />;
}

type SummaryOverride = {
  summary: RclonePublicationSummary;
  /** Full-value identity of the parent summary that was on screen when this record was taken. */
  parentSnapshot: string;
  contentKey: string;
};

/** Every summary field in a fixed order, so a snapshot identity covers the whole safe DTO value. */
const summarySnapshotFields = Object.keys({
  mode: true,
  state: true,
  reasonCode: true,
  taskRevision: true,
  bindingRevision: true,
  capabilityRevision: true,
  consistencyClass: true,
  hashFidelity: true,
  estimatedReadBytes: true,
  apiCostClass: true,
  storageCostClass: true,
  egressCostClass: true,
  credentialExpiresAt: true,
  encryptionProfile: true,
  kmsKeyStatus: true,
  kmsReadKeyCount: true,
  rollbackLocatorPresent: true,
  rollbackCapability: true,
} satisfies Record<keyof RclonePublicationSummary, true>) as Array<keyof RclonePublicationSummary>;

/** Form state belongs to one mode, Task CAS, and binding; other fact changes keep it. */
function summaryContentKey(summary: RclonePublicationSummary): string {
  return JSON.stringify([summary.mode, summary.taskRevision, summary.bindingRevision]);
}

/**
 * Keeps the latest accepted summary (and its Task CAS) as a high-water mark. A successful
 * write's response stays while the parent still shows the exact pre-operation snapshot or
 * any lower task revision; a parent summary whose full value changed at an equal or later
 * task revision is authoritative and becomes the new mark. Identity changes remount this
 * host via its key.
 */
function TaskRcloneVersioningSummaryHost(props: TaskRcloneVersioningDialogProps) {
  const parentSummary = props.task?.rclonePublication;
  const parentSnapshot = parentSummary
    ? JSON.stringify(summarySnapshotFields.map((field) => parentSummary[field] ?? null))
    : "";
  const [override, setOverride] = useState<SummaryOverride | null>(null);
  let accepted = override;
  if (
    override !== null
    && parentSummary
    && override.parentSnapshot !== parentSnapshot
    && compareCanonicalRevision(parentSummary.taskRevision, override.summary.taskRevision) >= 0
  ) {
    const parentContentKey = summaryContentKey(parentSummary);
    accepted = {
      summary: parentSummary,
      parentSnapshot,
      // Same mode/CAS/binding as the shown summary: refresh facts without discarding form state.
      contentKey: parentContentKey === summaryContentKey(override.summary) ? override.contentKey : parentContentKey,
    };
    // Derived-state update: the next render keeps this record, so it settles immediately.
    setOverride(accepted);
  }
  const contentKey = accepted ? accepted.contentKey : parentSummary ? summaryContentKey(parentSummary) : "";
  const summary = accepted ? accepted.summary : parentSummary;

  const parentSnapshotRef = useRef(parentSnapshot);
  const contentKeyRef = useRef(contentKey);
  useLayoutEffect(() => {
    parentSnapshotRef.current = parentSnapshot;
    contentKeyRef.current = contentKey;
  }, [parentSnapshot, contentKey]);

  const applySummary = (next: RclonePublicationSummary) => {
    setOverride({ summary: next, parentSnapshot: parentSnapshotRef.current, contentKey: contentKeyRef.current });
  };

  return <TaskRcloneVersioningDialogContent key={contentKey} {...props} summary={summary} onSummary={applySummary} />;
}

type TaskRcloneVersioningDialogContentProps = TaskRcloneVersioningDialogProps & {
  summary: RclonePublicationSummary | undefined;
  onSummary: (summary: RclonePublicationSummary) => void;
};

function TaskRcloneVersioningDialogContent({
  open,
  onOpenChange,
  task,
  token,
  onUpdated,
  onCloseAutoFocus,
  summary,
  onSummary,
}: TaskRcloneVersioningDialogContentProps) {
  const { t } = useTranslation();
  const { beginAttempt, roleRef, openRef } = useAdminDialogAttempt(open, token);
  const [selectedMode, setSelectedMode] = useState<RcloneVersionedPublicationMode>(
    summary?.mode === "native_object_versions" ? "native_object_versions" : "versioned_prefix",
  );
  const [preflight, setPreflight] = useState<RcloneVersioningPreflightResult | null>(null);
  const [migrationChoice, setMigrationChoice] = useState<RcloneVersioningMigrationChoice>("first_new_point");
  const [confirmImportedBaseline, setConfirmImportedBaseline] = useState(false);
  const [notice, setNotice] = useState<NoticeCode | null>(null);
  const [busy, setBusy] = useState<BusyAction>(null);

  const [targetRemote, setTargetRemote] = useState("");
  const [managedRootLocator, setManagedRootLocator] = useState("");
  const [boundConfig, setBoundConfig] = useState("");

  const [nativeSetup, setNativeSetup] = useState<RcloneBindingSetupResult | null>(null);
  const [nativeSetupTaskRevision, setNativeSetupTaskRevision] = useState("");
  const [region, setRegion] = useState("");
  const [bucket, setBucket] = useState("");
  const [managedPrefix, setManagedPrefix] = useState("");
  const [roleArn, setRoleArn] = useState("");
  const [bootstrapMode, setBootstrapMode] = useState<BootstrapMode>("workload_chain");
  const [accessKeyId, setAccessKeyId] = useState("");
  const [secretAccessKey, setSecretAccessKey] = useState("");
  const [encryptionProfile, setEncryptionProfile] = useState<Exclude<RcloneEncryptionProfile, "none">>("sse_s3");
  const [kmsKeyArn, setKmsKeyArn] = useState("");

  const taskRevision = summary?.taskRevision ?? "";
  const bindingRevision = summary?.bindingRevision ?? "0";

  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (!open || !preflight) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [open, preflight]);

  const noticeText = useMemo(() => {
    if (!notice) return null;
    return t(`rcloneVersioning.reason.${notice}`, {
      defaultValue: t("rcloneVersioning.reason.request_failed"),
    });
  }, [notice, t]);

  if (!task || !summary) return null;

  const isBusy = busy !== null;
  const modeLocked = summary.mode !== "legacy_mutable" && summary.mode !== selectedMode;
  const preflightExpired = !preflight?.expiresAt || !(Date.parse(preflight.expiresAt) > now);
  const canRunPreflight = Boolean(
    token && taskRevision && summary.mode === selectedMode && bindingRevision !== "0" && !isBusy,
  );
  const isRenewal = preflight?.purpose === "renewal";
  const canActivate = Boolean(
    token &&
      preflight &&
      (preflight.purpose === "activation" || preflight.purpose === "renewal") &&
      Boolean(preflight.preflightId) &&
      !preflightExpired &&
      preflight.summary.state === "ready" &&
      preflight.summary.mode === selectedMode &&
      (isRenewal ? true : (migrationChoice === "first_new_point" || confirmImportedBaseline)) &&
      !isBusy,
  );

  const changeMode = (mode: RcloneVersionedPublicationMode) => {
    if (isBusy || (summary.mode !== "legacy_mutable" && summary.mode !== mode)) return;
    setSelectedMode(mode);
    setPreflight(null);
    setMigrationChoice("first_new_point");
    setConfirmImportedBaseline(false);
    setNotice(null);
  };

  const handleModeKeys = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key !== "ArrowLeft" && event.key !== "ArrowRight" && event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
    event.preventDefault();
    const nextMode = selectedMode === "versioned_prefix" ? "native_object_versions" : "versioned_prefix";
    const nextButton = event.currentTarget.querySelector<HTMLButtonElement>(`[data-rclone-mode="${nextMode}"]`);
    if (nextButton?.disabled) return;
    changeMode(nextMode);
    nextButton?.focus();
  };

  const savePortableBinding = async () => {
    if (roleRef.current !== "admin" || !openRef.current) return;
    if (!token || !taskRevision || !targetRemote.trim() || !managedRootLocator.trim() || !boundConfig) {
      setNotice("admission_blocked");
      return;
    }
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    setBusy("portable");
    setNotice(null);
    try {
      const setup = await apiClient.createRclonePortableBindingSetup(token, task.id, {
        expectedTaskRevision: taskRevision,
      });
      if (!isCurrent()) return;
      const setupBase = usableSetupBase(setup, Date.now());
      if (setupBase === null) {
        setNotice("admission_blocked");
        return;
      }
      const next = await apiClient.setRclonePortableBinding(token, task.id, {
        expectedTaskRevision: taskRevision,
        expectedBindingRevision: setupBase,
        setupId: setup.setupId,
        targetRemote: targetRemote.trim(),
        managedRootLocator: managedRootLocator.trim(),
        boundConfig,
      });
      if (!isCurrent()) return;
      onSummary(next);
      setPreflight(null);
      await onUpdated();
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRcloneVersioningErrorCode(error));
    } finally {
      if (isCurrent()) {
        setBoundConfig("");
        setBusy(null);
      }
    }
  };

  const createNativeSetup = async () => {
    if (roleRef.current !== "admin" || !openRef.current || !token || !taskRevision) return;
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    const setupTaskRevision = taskRevision;
    setBusy("native-setup");
    setNotice(null);
    setNativeSetup(null);
    setNativeSetupTaskRevision("");
    try {
      const setup = await apiClient.createRcloneNativeBindingSetup(token, task.id, {
        expectedTaskRevision: setupTaskRevision,
      });
      if (!isCurrent()) return;
      if (usableSetupBase(setup, Date.now()) === null) {
        setNotice("admission_blocked");
        return;
      }
      setNativeSetup(setup);
      setNativeSetupTaskRevision(setupTaskRevision);
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRcloneVersioningErrorCode(error));
    } finally {
      if (isCurrent()) {
        setBusy(null);
      }
    }
  };

  const saveNativeBinding = async () => {
    if (roleRef.current !== "admin" || !openRef.current) return;
    if (!token || !taskRevision || !nativeSetup?.setupId || !region.trim() || !bucket.trim() ||
        !managedPrefix.trim() || !roleArn.trim() || (bootstrapMode === "static_sts_bootstrap" && (!accessKeyId || !secretAccessKey)) ||
        (encryptionProfile === "sse_kms_cmk" && !kmsKeyArn.trim())) {
      setNotice("admission_blocked");
      return;
    }
    // The setup ticket is bound to the Task CAS and binding revision it was issued against.
    const setupBase = usableSetupBase(nativeSetup, Date.now());
    if (setupBase === null || nativeSetupTaskRevision !== taskRevision) {
      setNativeSetup(null);
      setNativeSetupTaskRevision("");
      setNotice("admission_blocked");
      return;
    }
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    setBusy("native");
    setNotice(null);
    try {
      const next = await apiClient.setRcloneNativeBinding(token, task.id, {
        expectedTaskRevision: nativeSetupTaskRevision,
        expectedBindingRevision: setupBase,
        setupId: nativeSetup.setupId,
        region: region.trim(),
        bucket: bucket.trim(),
        managedPrefix: managedPrefix.trim(),
        roleArn: roleArn.trim(),
        bootstrap: bootstrapMode === "workload_chain"
          ? { mode: "workload_chain" }
          : { mode: "static_sts_bootstrap", accessKeyId, secretAccessKey },
        encryptionProfile,
        kmsKeyArn: encryptionProfile === "sse_kms_cmk" ? kmsKeyArn.trim() : undefined,
      });
      if (!isCurrent()) return;
      onSummary(next);
      setNativeSetup(null);
      setNativeSetupTaskRevision("");
      setPreflight(null);
      await onUpdated();
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRcloneVersioningErrorCode(error));
    } finally {
      if (isCurrent()) {
        setAccessKeyId("");
        setSecretAccessKey("");
        setKmsKeyArn("");
        setBusy(null);
      }
    }
  };

  const runPreflight = async () => {
    if (roleRef.current !== "admin" || !openRef.current || !canRunPreflight || !token) return;
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    setBusy("preflight");
    setNotice(null);
    setPreflight(null);
    try {
      const result = await apiClient.createRcloneVersioningPreflight(token, task.id, {
        expectedTaskRevision: taskRevision,
        requestedMode: selectedMode,
      });
      if (!isCurrent()) return;
      onSummary(result.summary);
      setNow(Date.now());
      setPreflight(result);
      if (result.summary.state !== "ready") setNotice(result.summary.reasonCode);
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRcloneVersioningErrorCode(error));
    } finally {
      if (isCurrent()) {
        setBusy(null);
      }
    }
  };

  const activate = async () => {
    if (roleRef.current !== "admin" || !openRef.current || !canActivate || !token || !preflight) return;
    // The click can precede the next clock tick; admission must check real time.
    if (!(Date.parse(preflight.expiresAt) > Date.now())) {
      setNow(Date.now());
      return;
    }
    if (preflight.purpose !== "activation" && preflight.purpose !== "renewal") {
      return;
    }
    if (!preflight.preflightId) {
      return;
    }
    if (preflight.summary.state !== "ready") {
      return;
    }
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    setBusy("activate");
    setNotice(null);
    try {
      const result = await apiClient.activateRcloneVersioning(token, task.id, {
        expectedTaskRevision: taskRevision,
        preflightId: preflight.preflightId,
        migrationChoice: preflight.purpose === "renewal" ? "first_new_point" : migrationChoice,
      });
      if (!isCurrent()) return;
      onSummary(result.summary);
      setPreflight(null);
      setConfirmImportedBaseline(false);
      await onUpdated();
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRcloneVersioningErrorCode(error));
    } finally {
      if (isCurrent()) {
        setBusy(null);
      }
    }
  };

  const rollback = async (clean: boolean) => {
    if (roleRef.current !== "admin" || !openRef.current || !token || !taskRevision || !bindingRevision || isBusy) return;
    const { isCurrent } = beginAttempt();
    if (!isCurrent()) return;
    setBusy("rollback");
    setNotice(null);
    try {
      const result = clean
        ? await apiClient.cleanRollbackRcloneVersioning(token, task.id, {
            expectedTaskRevision: taskRevision,
            expectedBindingRevision: bindingRevision,
          })
        : await apiClient.prepareRcloneVersioningRollback(token, task.id, {
            expectedTaskRevision: taskRevision,
            expectedBindingRevision: bindingRevision,
          });
      if (!isCurrent()) return;
      onSummary(result.summary);
      await onUpdated();
    } catch (error) {
      if (!isCurrent()) return;
      setNotice(getRcloneVersioningErrorCode(error));
    } finally {
      if (isCurrent()) {
        setBusy(null);
      }
    }
  };

  const modeOptions: Array<{ value: RcloneVersionedPublicationMode; icon: typeof Layers3 }> = [
    { value: "versioned_prefix", icon: Layers3 },
    { value: "native_object_versions", icon: DatabaseZap },
  ];

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!isBusy) onOpenChange(next); }}>
      <DialogContent size="lg" onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader className="border-b border-border/60 pb-4">
          <DialogTitle className="flex items-center gap-2">
            <Cloud className="size-5 text-primary" aria-hidden />
            {t("rcloneVersioning.dialogTitle", { name: task.name || task.policyName })}
          </DialogTitle>
          <DialogDescription>{t("rcloneVersioning.dialogDescription")}</DialogDescription>
          <DialogCloseButton />
        </DialogHeader>

        <DialogBody className="space-y-5">
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border/60 pb-4">
            <div>
              <p className="text-xs uppercase tracking-wide text-muted-foreground">{t("rcloneVersioning.currentMode")}</p>
              <p className="mt-1 text-sm font-medium">{t(`rcloneVersioning.mode.${summary.mode}`)}</p>
            </div>
            <Badge tone={stateTone(summary.state)}>{t(`rcloneVersioning.state.${summary.state}`)}</Badge>
          </div>

          {summary.state === "blocked" ? (
            <InlineAlert tone="critical">{t("rcloneVersioning.blockedMessage")}</InlineAlert>
          ) : null}
          {noticeText ? (
            <InlineAlert tone={notice === "capability_settling" ? "info" : "critical"}>{noticeText}</InlineAlert>
          ) : null}

          <section className="space-y-3" aria-labelledby={`rclone-mode-${task.id}`}>
            <div>
              <h3 id={`rclone-mode-${task.id}`} className="text-sm font-semibold">{t("rcloneVersioning.modeLabel")}</h3>
              <p className="mt-0.5 text-xs text-muted-foreground">{t("rcloneVersioning.modeHint")}</p>
            </div>
            <div
              role="radiogroup"
              tabIndex={-1}
              aria-labelledby={`rclone-mode-${task.id}`}
              className="grid grid-cols-2 gap-2"
              onKeyDown={handleModeKeys}
            >
              {modeOptions.map(({ value, icon: Icon }) => {
                const checked = selectedMode === value;
                const disabled = isBusy || (summary.mode !== "legacy_mutable" && summary.mode !== value);
                return (
                  <button
                    key={value}
                    data-rclone-mode={value}
                    type="button"
                    role="radio"
                    aria-checked={checked}
                    tabIndex={checked ? 0 : -1}
                    disabled={disabled}
                    onClick={() => changeMode(value)}
                    className={`flex min-h-14 items-center gap-2 border px-3 text-left transition-colors focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/35 ${checked ? "border-primary bg-primary/5 text-foreground" : "border-border/70 text-muted-foreground hover:bg-muted/50"}`}
                  >
                    <Icon className="size-4 shrink-0" aria-hidden />
                    <span className="text-sm font-medium">{t(`rcloneVersioning.mode.${value}`)}</span>
                  </button>
                );
              })}
            </div>
            {modeLocked ? <InlineAlert tone="warning">{t("rcloneVersioning.modeLocked")}</InlineAlert> : null}
          </section>

          {selectedMode === "versioned_prefix" ? (
            <section className="space-y-3 border-t border-border/60 pt-4" aria-labelledby={`portable-binding-${task.id}`}>
              <h3 id={`portable-binding-${task.id}`} className="flex items-center gap-2 text-sm font-semibold">
                <Layers3 className="size-4 text-primary" aria-hidden />
                {t("rcloneVersioning.portableBinding")}
              </h3>
              <div className="grid gap-3 sm:grid-cols-2">
                <div>
                  <label htmlFor={`rclone-remote-${task.id}`} className="mb-1 block text-xs font-medium">{t("rcloneVersioning.targetRemote")}</label>
                  <Input id={`rclone-remote-${task.id}`} value={targetRemote} disabled={isBusy} autoComplete="off" onChange={(event) => setTargetRemote(event.target.value)} />
                </div>
                <div>
                  <label htmlFor={`rclone-root-${task.id}`} className="mb-1 block text-xs font-medium">{t("rcloneVersioning.managedRoot")}</label>
                  <Input id={`rclone-root-${task.id}`} value={managedRootLocator} disabled={isBusy} autoComplete="off" onChange={(event) => setManagedRootLocator(event.target.value)} />
                </div>
              </div>
              <div>
                <label htmlFor={`rclone-config-${task.id}`} className="mb-1 block text-xs font-medium">{t("rcloneVersioning.boundConfig")}</label>
                <Textarea id={`rclone-config-${task.id}`} rows={5} value={boundConfig} disabled={isBusy} autoComplete="off" spellCheck={false} className="font-mono text-xs" onChange={(event) => setBoundConfig(event.target.value)} />
              </div>
              <Button type="button" variant="outline" disabled={isBusy} onClick={() => void savePortableBinding()}>
                {busy === "portable" ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <ShieldCheck className="mr-1.5 size-4" aria-hidden />}
                {t("rcloneVersioning.savePortable")}
              </Button>
            </section>
          ) : (
            <section className="space-y-3 border-t border-border/60 pt-4" aria-labelledby={`native-binding-${task.id}`}>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 id={`native-binding-${task.id}`} className="flex items-center gap-2 text-sm font-semibold">
                  <DatabaseZap className="size-4 text-primary" aria-hidden />
                  {t("rcloneVersioning.nativeBinding")}
                </h3>
                <Button type="button" variant="outline" size="sm" disabled={isBusy} onClick={() => void createNativeSetup()}>
                  {busy === "native-setup" ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <KeyRound className="mr-1.5 size-4" aria-hidden />}
                  {t("rcloneVersioning.generateExternalId")}
                </Button>
              </div>
              {nativeSetup?.externalId ? (
                <div>
                  <label htmlFor={`rclone-external-id-${task.id}`} className="mb-1 block text-xs font-medium">External ID</label>
                  <Input id={`rclone-external-id-${task.id}`} readOnly value={nativeSetup.externalId} className="font-mono text-xs" />
                  <p className="mt-1 text-xs text-muted-foreground">{t("rcloneVersioning.setupExpires", { time: formatTime(nativeSetup.expiresAt) })}</p>
                </div>
              ) : null}
              <div className="grid gap-3 sm:grid-cols-2">
                <Field id={`rclone-region-${task.id}`} label={t("rcloneVersioning.region")} value={region} disabled={isBusy} onChange={setRegion} />
                <Field id={`rclone-bucket-${task.id}`} label={t("rcloneVersioning.bucket")} value={bucket} disabled={isBusy} onChange={setBucket} />
                <Field id={`rclone-prefix-${task.id}`} label={t("rcloneVersioning.managedPrefix")} value={managedPrefix} disabled={isBusy} onChange={setManagedPrefix} />
                <Field id={`rclone-role-${task.id}`} label={t("rcloneVersioning.roleArn")} value={roleArn} disabled={isBusy} onChange={setRoleArn} />
                <div>
                  <label htmlFor={`rclone-bootstrap-${task.id}`} className="mb-1 block text-xs font-medium">{t("rcloneVersioning.bootstrapMode")}</label>
                  <Select id={`rclone-bootstrap-${task.id}`} value={bootstrapMode} disabled={isBusy} onChange={(event) => setBootstrapMode(event.target.value as BootstrapMode)}>
                    <option value="workload_chain">{t("rcloneVersioning.bootstrap.workload_chain")}</option>
                    <option value="static_sts_bootstrap">{t("rcloneVersioning.bootstrap.static_sts_bootstrap")}</option>
                  </Select>
                </div>
                <div>
                  <label htmlFor={`rclone-encryption-${task.id}`} className="mb-1 block text-xs font-medium">{t("rcloneVersioning.encryptionProfile")}</label>
                  <Select id={`rclone-encryption-${task.id}`} value={encryptionProfile} disabled={isBusy} onChange={(event) => setEncryptionProfile(event.target.value as Exclude<RcloneEncryptionProfile, "none">)}>
                    <option value="sse_s3">SSE-S3</option>
                    <option value="sse_kms_cmk">SSE-KMS CMK</option>
                  </Select>
                </div>
              </div>
              {bootstrapMode === "static_sts_bootstrap" ? (
                <div className="grid gap-3 sm:grid-cols-2">
                  <Field id={`rclone-access-key-${task.id}`} label={t("rcloneVersioning.accessKeyId")} value={accessKeyId} disabled={isBusy} onChange={setAccessKeyId} secret />
                  <Field id={`rclone-secret-key-${task.id}`} label={t("rcloneVersioning.secretAccessKey")} value={secretAccessKey} disabled={isBusy} onChange={setSecretAccessKey} secret />
                </div>
              ) : null}
              {encryptionProfile === "sse_kms_cmk" ? (
                <Field id={`rclone-kms-key-${task.id}`} label={t("rcloneVersioning.kmsKeyArn")} value={kmsKeyArn} disabled={isBusy} onChange={setKmsKeyArn} secret />
              ) : null}
              <Button type="button" variant="outline" disabled={isBusy || !nativeSetup?.setupId} onClick={() => void saveNativeBinding()}>
                {busy === "native" ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <ShieldCheck className="mr-1.5 size-4" aria-hidden />}
                {t("rcloneVersioning.saveNative")}
              </Button>
            </section>
          )}

          <section className="space-y-3 border-t border-border/60 pt-4" aria-labelledby={`rclone-proof-${task.id}`}>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <h3 id={`rclone-proof-${task.id}`} className="text-sm font-semibold">{t("rcloneVersioning.proofTitle")}</h3>
                <p className="mt-0.5 text-xs text-muted-foreground">{t("rcloneVersioning.proofHint")}</p>
              </div>
              <Button type="button" variant="outline" disabled={!canRunPreflight} onClick={() => void runPreflight()}>
                {busy === "preflight" ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <ShieldCheck className="mr-1.5 size-4" aria-hidden />}
                {t("rcloneVersioning.runPreflight")}
              </Button>
            </div>
            <SummaryFacts summary={summary} />
            {preflight ? (
              <p className="text-xs text-muted-foreground">{t("rcloneVersioning.preflightExpires", { time: formatTime(preflight.expiresAt) })}</p>
            ) : null}
            {preflight?.purpose === "renewal" ? (
              <InlineAlert tone="info">{t("rcloneVersioning.renewalPendingNotice")}</InlineAlert>
            ) : null}
          </section>

          {preflight?.summary.state === "ready" && (preflight.purpose === "activation" || preflight.purpose === "renewal") ? (
            preflight.purpose === "renewal" ? (
              <section className="space-y-2 border-t border-border/60 pt-4" aria-labelledby={`rclone-renewal-${task.id}`}>
                <h3 id={`rclone-renewal-${task.id}`} className="text-sm font-semibold">{t("rcloneVersioning.renewalTitle")}</h3>
                <p className="text-xs text-muted-foreground">{t("rcloneVersioning.renewalExplanation")}</p>
              </section>
            ) : (
              <section className="space-y-3 border-t border-border/60 pt-4" aria-labelledby={`rclone-migration-${task.id}`}>
                <h3 id={`rclone-migration-${task.id}`} className="text-sm font-semibold">{t("rcloneVersioning.migrationChoice")}</h3>
                <div className="grid gap-2 sm:grid-cols-2" role="radiogroup" aria-labelledby={`rclone-migration-${task.id}`}>
                  <ChoiceRadio taskId={task.id} value="first_new_point" current={migrationChoice} disabled={isBusy} label={t("rcloneVersioning.firstNewPoint")} onChange={setMigrationChoice} />
                  <ChoiceRadio taskId={task.id} value="imported_baseline" current={migrationChoice} disabled={isBusy} label={t("rcloneVersioning.importedBaseline")} onChange={setMigrationChoice} />
                </div>
                {migrationChoice === "imported_baseline" ? (
                  <label className="flex items-start gap-2 border-l-2 border-warning pl-3 text-xs text-muted-foreground">
                    <input type="checkbox" checked={confirmImportedBaseline} disabled={isBusy} onChange={(event) => setConfirmImportedBaseline(event.target.checked)} />
                    <span>{t("rcloneVersioning.importedBaselineConfirm")}</span>
                  </label>
                ) : null}
              </section>
            )
          ) : null}
        </DialogBody>

        <DialogFooter className="flex-wrap justify-between gap-2">
          <div>
            {summary.mode !== "legacy_mutable" && summary.rollbackCapability === "clean_available" ? (
              <Button type="button" variant="outline" disabled={isBusy} onClick={() => void rollback(true)}>
                {busy === "rollback" ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <RotateCcw className="mr-1.5 size-4" aria-hidden />}
                {t("rcloneVersioning.cleanRollback")}
              </Button>
            ) : summary.mode !== "legacy_mutable" && summary.rollbackCapability === "preparation_only" ? (
              <Button type="button" variant="outline" disabled={isBusy} onClick={() => void rollback(false)}>
                {busy === "rollback" ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <RotateCcw className="mr-1.5 size-4" aria-hidden />}
                {t("rcloneVersioning.prepareRollback")}
              </Button>
            ) : null}
          </div>
          <div className="flex items-center gap-2">
            <Button type="button" variant="outline" disabled={isBusy} onClick={() => onOpenChange(false)}>
              {t("common.close")}
            </Button>
            <Button type="button" disabled={!canActivate} onClick={() => void activate()}>
              {busy === "activate" ? <Loader2 className="mr-1.5 size-4 animate-spin" aria-hidden /> : <ShieldCheck className="mr-1.5 size-4" aria-hidden />}
              {preflight?.purpose === "renewal" ? t("rcloneVersioning.confirmRenewal") : t("rcloneVersioning.activate")}
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

type FieldProps = {
  id: string;
  label: string;
  value: string;
  disabled: boolean;
  onChange: (value: string) => void;
  secret?: boolean;
};

function Field({ id, label, value, disabled, onChange, secret = false }: FieldProps) {
  return (
    <div>
      <label htmlFor={id} className="mb-1 block text-xs font-medium">{label}</label>
      <Input
        id={id}
        type={secret ? "password" : "text"}
        value={value}
        disabled={disabled}
        autoComplete="off"
        onChange={(event) => onChange(event.target.value)}
      />
    </div>
  );
}

function ChoiceRadio({
  taskId,
  value,
  current,
  disabled,
  label,
  onChange,
}: {
  taskId: number;
  value: RcloneVersioningMigrationChoice;
  current: RcloneVersioningMigrationChoice;
  disabled: boolean;
  label: string;
  onChange: (value: RcloneVersioningMigrationChoice) => void;
}) {
  return (
    <label className="flex cursor-pointer items-center gap-2 border border-border/70 px-3 py-2.5 text-sm has-[:checked]:border-primary has-[:checked]:bg-primary/5">
      <input
        type="radio"
        name={`rclone-migration-${taskId}`}
        value={value}
        checked={current === value}
        disabled={disabled}
        onChange={() => onChange(value)}
      />
      <span>{label}</span>
    </label>
  );
}

function SummaryFacts({ summary }: { summary: RclonePublicationSummary }) {
  const { t } = useTranslation();
  const reason = t(`rcloneVersioning.reason.${summary.reasonCode}`);
  const facts = [
    [t("rcloneVersioning.consistency"), t(`rcloneVersioning.consistencyValue.${summary.consistencyClass}`)],
    [t("rcloneVersioning.fidelity"), t(`rcloneVersioning.fidelityValue.${summary.hashFidelity}`)],
    [t("rcloneVersioning.readBytes"), `${summary.estimatedReadBytes} B`],
    [t("rcloneVersioning.apiCost"), t(`rcloneVersioning.cost.${summary.apiCostClass}`)],
    [t("rcloneVersioning.storageCost"), t(`rcloneVersioning.cost.${summary.storageCostClass}`)],
    [t("rcloneVersioning.egressCost"), t(`rcloneVersioning.cost.${summary.egressCostClass}`)],
    [t("rcloneVersioning.encryptionLabel"), t(`rcloneVersioning.encryption.${summary.encryptionProfile}`)],
    [t("rcloneVersioning.credentialExpiry"), summary.credentialExpiresAt ? formatTime(summary.credentialExpiresAt) : t("rcloneVersioning.notApplicable")],
    [t("rcloneVersioning.kmsStatusLabel"), t(`rcloneVersioning.kmsStatus.${summary.kmsKeyStatus}`)],
    [t("rcloneVersioning.kmsReadKeys"), t("rcloneVersioning.kmsReadKeyCount", { count: summary.kmsReadKeyCount })],
    [t("rcloneVersioning.rollbackLocator"), t(summary.rollbackLocatorPresent ? "rcloneVersioning.present" : "rcloneVersioning.absent")],
    [t("rcloneVersioning.rollback"), t(`rcloneVersioning.rollbackCapability.${summary.rollbackCapability}`)],
  ];
  return (
    <dl className="grid grid-cols-2 gap-x-4 gap-y-2 border-y border-border/50 py-3 sm:grid-cols-4">
      <div className="col-span-2 min-w-0 sm:col-span-4">
        <dt className="text-[11px] uppercase tracking-wide text-muted-foreground">{t("rcloneVersioning.reasonLabel")}</dt>
        <dd className="mt-0.5 break-words text-xs font-medium">{reason}</dd>
      </div>
      {facts.map(([label, value]) => (
        <div key={label} className="min-w-0">
          <dt className="text-[11px] uppercase tracking-wide text-muted-foreground">{label}</dt>
          <dd className="mt-0.5 truncate text-xs font-medium" title={value}>{value}</dd>
        </div>
      ))}
    </dl>
  );
}
