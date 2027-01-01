import { useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Database, FolderTree, Loader2, Plus, Server, ShieldCheck, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Select } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import {
  ComposedRequestFailureAlert,
  ComposedSourceCheck,
  type ComposedSourcePauseStatus,
} from "@/components/task-composed-source-status";
import {
  classifyComposedCheckStatus,
  classifyComposedRequestError,
  composedCreateCredentialId,
  composedDraftFingerprint,
  composedFieldId,
  composedProbeFingerprint,
  hasValidPauseTargets,
  isPostgresCredential,
  MAX_COMPOSED_SOURCES,
  newSourceDraft,
  RESERVED_SOURCE_INVENTORY,
  type ComposedRequestFailure,
  type ComposedSourceDraft,
  type ComposedSourceField,
  type ComposedValidation,
} from "@/components/task-create-dialog.composed.utils";
import { createComposedTaskApi } from "@/lib/api/composed-task-api";
import { getAuthSessionGeneration } from "@/lib/api/core";
import type {
  AppCredential,
  BackupSourceKind,
  BackupSourcesConfig,
  ComposedPreflightResult,
  NodeRecord,
} from "@/types/domain";

const composedApi = createComposedTaskApi();

export type ComposedCredentialsState = "idle" | "loading" | "ready" | "error";

type CheckState =
  | {
    probeFingerprint: string;
    draftFingerprint: string;
    clearedPauseSourceIds: string[];
    result: ComposedPreflightResult;
  }
  | { probeFingerprint: string; draftFingerprint: string; failure: ComposedRequestFailure };

type TaskComposedSourcesProps = {
  sources: ComposedSourceDraft[];
  setSources: (update: (prev: ComposedSourceDraft[]) => ComposedSourceDraft[]) => void;
  /** Form busy or task archived. */
  disabled: boolean;
  /** Sources are admin-written; other roles see them read-only. */
  readOnly: boolean;
  /** The saved config could not be read; it is kept as-is and cannot be edited here. */
  unreadable: boolean;
  validation: ComposedValidation | null;
  /** Validates the given (or current) rows, shows field errors and returns the config when valid. */
  onValidate: (sourcesOverride?: ComposedSourceDraft[]) => BackupSourcesConfig | null;
  nodeId: number | null;
  token: string | null;
  /** Selectable credentials: the loaded list plus any created from this form. */
  credentials: AppCredential[];
  credentialsState: ComposedCredentialsState;
  onRetryCredentials: () => void;
  /** Opens the credential editor for one row; the result is matched back by this row ID. */
  onCreateCredential?: (sourceId: string) => void;
  /** Exactly one fixed row, without adding, removing or counting. */
  single?: boolean;
  /** Schema version: v1 inherits the task node; v2 requires per-source nodeId and optional files pauseWriters. */
  version?: 1 | 2;
  /** Prevents downgrading an already-saved v2 task back to v1. */
  versionLocked?: boolean;
  onVersionChange?: (version: 1 | 2) => void;
  /** Selectable nodes for v2 per-source node assignment. */
  nodes?: NodeRecord[];
  /** Notifies the parent dialog when a completed re-probe leaves pause targets awaiting confirmation. */
  onPauseConfirmationPendingChange?: (pending: boolean) => void;
};

const KIND_ICON = {
  files: FolderTree,
  sqlite: Database,
  postgres: Server,
} satisfies Record<BackupSourceKind, typeof FolderTree>;

const KINDS: readonly BackupSourceKind[] = ["files", "sqlite", "postgres"];

function fieldId(sourceId: string, field: ComposedSourceField | "check"): string {
  return field === "check" ? `task-composed-${sourceId}-check` : composedFieldId(sourceId, field);
}

function describedBy(...ids: Array<string | false | null | undefined>): string | undefined {
  const value = ids.filter(Boolean).join(" ");
  return value === "" ? undefined : value;
}

/** Rarely changed settings of one source. An error inside always shows them. */
function SourceDetails({ label, forceOpen, children }: { label: string; forceOpen: boolean; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <details
      open={open || forceOpen}
      onToggle={(event) => setOpen(event.currentTarget.open)}
      className="min-w-0 md:col-span-2"
    >
      <summary className="list-item min-h-10 cursor-pointer rounded-sm py-2 text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring sm:min-h-8">
        {label}
      </summary>
      <div className="space-y-3 pt-2">{children}</div>
    </details>
  );
}

export function TaskComposedSources({
  sources,
  setSources,
  disabled,
  readOnly,
  unreadable,
  validation,
  onValidate,
  nodeId,
  token,
  credentials,
  credentialsState,
  onRetryCredentials,
  onCreateCredential,
  single = false,
  version = 1,
  versionLocked = false,
  onVersionChange,
  nodes = [],
  onPauseConfirmationPendingChange,
}: TaskComposedSourcesProps) {
  const { t } = useTranslation();
  const [checking, setChecking] = useState(false);
  const [check, setCheck] = useState<CheckState | null>(null);
  // Focus target applied after the row list re-renders: a new row's first field, or the heading after removal.
  const pendingFocusRef = useRef<string | null>(null);
  const headingRef = useRef<HTMLHeadingElement | null>(null);
  const checkButtonRef = useRef<HTMLButtonElement | null>(null);
  const checkResultRef = useRef<HTMLDivElement | null>(null);
  const pendingCheckFocusRef = useRef(false);
  const restoreFocusAfterCheckRef = useRef(false);
  const requestRef = useRef<AbortController | null>(null);

  useEffect(() => () => requestRef.current?.abort(), []);

  useEffect(() => {
    const target = pendingFocusRef.current;
    if (target === null) return;
    pendingFocusRef.current = null;
    if (target === "heading") {
      headingRef.current?.focus();
    } else {
      document.getElementById(target)?.focus();
    }
  });

  useEffect(() => {
    if (checking || !pendingCheckFocusRef.current) return;
    pendingCheckFocusRef.current = false;
    const hadCheckFocus = restoreFocusAfterCheckRef.current;
    restoreFocusAfterCheckRef.current = false;
    const active = document.activeElement;
    const checkButton = checkButtonRef.current;
    const dialog = checkButton?.closest('[role="dialog"], [role="alertdialog"]');
    const lostToDialogOrBody = active === document.body || active === null || (dialog != null && active === dialog);
    if (active === checkButton || (hadCheckFocus && lostToDialogOrBody)) {
      const target = checkResultRef.current ?? (checkButton && !checkButton.disabled ? checkButton : null);
      target?.focus({ preventScroll: true });
    }
  }, [checking, check]);

  const editable = !disabled && !readOnly && !unreadable;
  const isV2 = !single && version === 2;
  const postgresCredentials = credentials.filter(isPostgresCredential);

  const probeVersion = isV2 ? 2 : 1;
  // Candidates stay visible while checking/unchecking pause targets; structural edits invalidate everything.
  const currentProbeFingerprint = nodeId !== null ? composedProbeFingerprint(nodeId, sources, probeVersion) : null;
  const currentDraftFingerprint = nodeId !== null ? composedDraftFingerprint(nodeId, sources, probeVersion) : null;
  const visibleCheck = check && check.probeFingerprint === currentProbeFingerprint ? check : null;
  const pauseSelectionChanged = Boolean(
    visibleCheck
    && "result" in visibleCheck
    && currentDraftFingerprint !== null
    && visibleCheck.draftFingerprint !== currentDraftFingerprint,
  );
  const resultById = new Map(
    visibleCheck && "result" in visibleCheck ? visibleCheck.result.sources.map((item) => [item.id, item]) : [],
  );
  const checkBannerStatus = visibleCheck && "result" in visibleCheck
    ? classifyComposedCheckStatus({
      result: visibleCheck.result,
      sources,
      version: isV2 ? 2 : 1,
      clearedPauseSourceIds: visibleCheck.clearedPauseSourceIds,
      pauseSelectionChanged,
    })
    : null;
  const pauseReprobePending = Boolean(
    checkBannerStatus && (
      checkBannerStatus.kind === "pause_reconfirm_required"
      || checkBannerStatus.kind === "pause_no_candidates"
      || (checkBannerStatus.kind === "some_blocked" && checkBannerStatus.unresolvedPauseCount > 0)
    ),
  );

  useEffect(() => {
    onPauseConfirmationPendingChange?.(pauseReprobePending);
    return () => {
      onPauseConfirmationPendingChange?.(false);
    };
  }, [onPauseConfirmationPendingChange, pauseReprobePending]);

  const updateSource = (id: string, patch: Partial<ComposedSourceDraft>) => {
    setSources((prev) => prev.map((source) => {
      if (source.id !== id) return source;
      const identityChanged = source.kind === "files" && (
        (patch.nodeId !== undefined && patch.nodeId !== source.nodeId)
        || (patch.path !== undefined && patch.path !== source.path)
      );
      if (identityChanged) {
        return { ...source, ...patch, pauseWriters: false, pauseTargets: [] };
      }
      return { ...source, ...patch };
    }));
  };

  const addSource = (kind: BackupSourceKind) => {
    if (!editable || sources.length >= MAX_COMPOSED_SOURCES) return;
    const defaultNodeId = isV2 && nodeId !== null ? String(nodeId) : "";
    const next = newSourceDraft(kind, sources, defaultNodeId);
    setSources((prev) => [...prev, next]);
    pendingFocusRef.current = isV2
      ? fieldId(next.id, "nodeId")
      : next.kind === "postgres" ? fieldId(next.id, "credentialId") : fieldId(next.id, "path");
  };

  const removeSource = (id: string) => {
    if (!editable) return;
    setSources((prev) => prev.filter((source) => source.id !== id));
    pendingFocusRef.current = "heading";
  };

  const runCheck = async () => {
    if (checking || disabled || readOnly || unreadable || nodeId === null || !token) return;
    // Re-probing must send unselected files sources (omitting pause_writers/pause_targets) and never auto-confirm old targets.
    const clearedPauseSourceIds = isV2
      ? sources
        .filter((source) => source.kind === "files" && (source.pauseWriters || source.pauseTargets.length > 0))
        .map((source) => source.id)
      : [];
    const clearedSources = isV2
      ? sources.map((source) => (
        source.kind === "files" && (source.pauseWriters || source.pauseTargets.length > 0)
          ? { ...source, pauseWriters: false, pauseTargets: [] }
          : source
      ))
      : sources;
    const config = onValidate(clearedSources);
    if (!config) return;
    setCheck(null);
    const probeFingerprint = composedProbeFingerprint(nodeId, clearedSources, probeVersion);
    const draftFingerprint = composedDraftFingerprint(nodeId, clearedSources, probeVersion);
    requestRef.current?.abort();
    const controller = new AbortController();
    requestRef.current = controller;
    const generation = getAuthSessionGeneration();
    const isCurrent = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    restoreFocusAfterCheckRef.current = document.activeElement === checkButtonRef.current;
    pendingCheckFocusRef.current = false;
    setChecking(true);
    try {
      const result = await composedApi.preflight(token, { nodeId, backupSources: config }, controller.signal);
      if (isCurrent()) {
        // A successful fresh probe never approves previously saved identities, even when another source is blocked.
        // A failed request leaves the draft intact in the catch branch.
        if (isV2) {
          setSources((prev) => {
            if (composedProbeFingerprint(nodeId, prev, probeVersion) !== probeFingerprint) return prev;
            if (!prev.some((source) => source.kind === "files" && source.pauseTargets.length > 0)) return prev;
            return prev.map((source) => (
              source.kind === "files" && source.pauseTargets.length > 0
                ? { ...source, pauseTargets: [] }
                : source
            ));
          });
        }
        pendingCheckFocusRef.current = true;
        setCheck({ probeFingerprint, draftFingerprint, clearedPauseSourceIds, result });
      }
    } catch (error) {
      if (isCurrent()) {
        pendingCheckFocusRef.current = true;
        setCheck({ probeFingerprint, draftFingerprint, failure: classifyComposedRequestError(error, t("composedSources.failure.generic")) });
      }
    } finally {
      if (requestRef.current === controller) {
        requestRef.current = null;
        setChecking(false);
      }
    }
  };

  const errorFor = (id: string, field: ComposedSourceField): string | null => {
    const key = validation?.sourceErrors[id]?.[field];
    return key ? t(key) : null;
  };

  if (unreadable) {
    return (
      <section aria-labelledby="task-composed-heading" className="space-y-2">
        <h3 id="task-composed-heading" className="text-sm font-medium">{t("composedSources.title")}</h3>
        <InlineAlert tone="critical" title={t("composedSources.unreadableTitle")}>
          {t("composedSources.unreadable")}
        </InlineAlert>
      </section>
    );
  }

  return (
    <section aria-labelledby="task-composed-heading" aria-describedby={single ? undefined : "task-composed-description"} className="space-y-3">
      <div className="space-y-1">
        <h3
          id="task-composed-heading"
          ref={headingRef}
          tabIndex={-1}
          className="rounded-sm text-sm font-semibold outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          {t(single ? "composedSources.singleTitle" : "composedSources.title")}
          {!single ? (
            <span className="ml-2 text-xs font-normal text-muted-foreground tabular-nums">
              {t("composedSources.count", { count: sources.length, max: MAX_COMPOSED_SOURCES })}
            </span>
          ) : null}
        </h3>
        {!single ? (
          <p id="task-composed-description" className="text-xs leading-relaxed text-muted-foreground">
            {t("composedSources.description", { inventory: RESERVED_SOURCE_INVENTORY })}
          </p>
        ) : null}
      </div>

      {readOnly ? (
        <InlineAlert tone="info">{t("composedSources.adminOnly")}</InlineAlert>
      ) : null}

      {!single && onVersionChange && !readOnly && !versionLocked ? (
        <div className="rounded-md border border-border/70 bg-muted/20 px-3 py-2.5">
          <div className="flex items-start gap-2.5">
            <Checkbox
              id="task-composed-v2-toggle"
              className="mt-0.5"
              checked={isV2}
              disabled={!editable}
              aria-describedby="task-composed-v2-hint"
              onCheckedChange={(checked) => onVersionChange(checked === true ? 2 : 1)}
            />
            <div className="min-w-0 space-y-0.5">
              <label htmlFor="task-composed-v2-toggle" className="block cursor-pointer text-xs font-medium text-foreground">
                {t("composedSources.v2.toggleLabel")}
              </label>
              <p id="task-composed-v2-hint" className="text-xs leading-relaxed text-muted-foreground [overflow-wrap:anywhere]">
                {t("composedSources.v2.toggleHint")}
              </p>
            </div>
          </div>
        </div>
      ) : null}

      {!single && isV2 && (readOnly || versionLocked) ? (
        <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">
          {t("composedSources.v2.activeNotice")}
        </p>
      ) : null}

      {validation?.listError ? (
        <p id="task-composed-list-error" role="alert" className="text-xs text-destructive">
          {t(validation.listError, { max: MAX_COMPOSED_SOURCES })}
        </p>
      ) : null}

      {sources.length === 0 ? (
        <p className="rounded-md border border-dashed border-border/70 px-3 py-4 text-center text-xs text-muted-foreground">
          {t("composedSources.empty")}
        </p>
      ) : (
        <ol className="space-y-3" aria-label={t("composedSources.listLabel")}>
          {sources.map((source, index) => {
            const Icon = KIND_ICON[source.kind];
            const kindLabel = t(`composedSources.kind.${source.kind}`);
            const checkResult = resultById.get(source.id);
            const checkId = checkResult ? fieldId(source.id, "check") : null;
            const sourceNodeError = errorFor(source.id, "nodeId");
            const pathError = errorFor(source.id, "path");
            const outputError = errorFor(source.id, "output");
            const excludesError = errorFor(source.id, "excludes");
            const credentialError = errorFor(source.id, "credentialId");
            const databaseError = errorFor(source.id, "database");
            const pauseTargetsError = errorFor(source.id, "pauseTargets");
            const pauseCandidates = isV2 && source.kind === "files" && checkResult?.status === "ready"
              ? checkResult.compose?.pauseCandidates ?? []
              : [];
            const isLegacyPause = isV2 && source.kind === "files" && source.pauseWriters && source.pauseTargets.length === 0;
            const checkFailedForRow = Boolean(visibleCheck && "failure" in visibleCheck);
            const wasClearedByCheck = Boolean(
              visibleCheck && "result" in visibleCheck && visibleCheck.clearedPauseSourceIds.includes(source.id),
            );
            const pauseTurnedOffByCheck = isV2
              && source.kind === "files"
              && wasClearedByCheck
              && !source.pauseWriters
              && source.pauseTargets.length === 0;
            const candidateTokens = new Set(pauseCandidates.map((item) => item.token));
            const hasDriftedPauseTargets = pauseCandidates.length > 0
              && source.pauseTargets.some((token) => !candidateTokens.has(token));
            const hasUnresolvedPauseForRow = isV2
              && source.kind === "files"
              && ((source.pauseWriters && !hasValidPauseTargets(source)) || hasDriftedPauseTargets);
            const pauseStatusForRow: ComposedSourcePauseStatus | undefined =
              hasUnresolvedPauseForRow && checkResult?.status === "ready"
                ? (pauseCandidates.length > 0 ? "reconfirm" : "no_candidates")
                : undefined;
            const savedNodeMissing = isV2
              && source.nodeId !== ""
              && !nodes.some((item) => String(item.id) === source.nodeId);
            const selectedCredentialMissing = source.kind === "postgres"
              && source.credentialId !== ""
              && credentialsState === "ready"
              && !postgresCredentials.some((item) => String(item.id) === source.credentialId);
            return (
              <li
                key={source.id}
                aria-label={t("composedSources.rowLabel", { index: index + 1, kind: kindLabel, id: source.id })}
                className={single ? "space-y-3" : "space-y-3 rounded-lg border border-border/70 bg-muted/20 p-3"}
              >
                {!single ? <div className="flex items-center justify-between gap-2">
                  <div className="flex min-w-0 items-center gap-2">
                    <Icon className="size-4 shrink-0 text-primary" aria-hidden />
                    <span className="text-sm font-medium">{kindLabel}</span>
                    <span className="truncate font-mono text-xs text-muted-foreground">{source.id}</span>
                  </div>
                  {!readOnly ? (
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="size-10 shrink-0 text-muted-foreground hover:text-destructive sm:size-8"
                      aria-label={t("composedSources.remove", { id: source.id })}
                      title={t("composedSources.remove", { id: source.id })}
                      disabled={!editable}
                      onClick={() => removeSource(source.id)}
                    >
                      <Trash2 className="size-4" aria-hidden />
                    </Button>
                  ) : null}
                </div> : null}

                <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
                  {isV2 ? (
                    <div className="min-w-0 md:col-span-2">
                      <label htmlFor={fieldId(source.id, "nodeId")} className="mb-1 block text-xs font-medium">
                        {t("composedSources.fields.node")}
                      </label>
                      <Select
                        id={fieldId(source.id, "nodeId")}
                        containerClassName="w-full"
                        className="h-10 sm:h-9"
                        value={source.nodeId}
                        disabled={!editable}
                        aria-invalid={sourceNodeError ? true : undefined}
                        aria-describedby={describedBy(
                          sourceNodeError && `${fieldId(source.id, "nodeId")}-error`,
                        )}
                        onChange={(event) => updateSource(source.id, { nodeId: event.target.value })}
                      >
                        <option value="">{t("composedSources.v2.selectNode")}</option>
                        {savedNodeMissing ? (
                          <option value={source.nodeId}>
                            {t("composedSources.v2.nodeFallback", { id: source.nodeId })}
                          </option>
                        ) : null}
                        {nodes.map((item) => (
                          <option key={item.id} value={String(item.id)}>
                            {item.name} ({item.host})
                          </option>
                        ))}
                      </Select>
                      {sourceNodeError ? (
                        <p id={`${fieldId(source.id, "nodeId")}-error`} role="alert" className="mt-1 text-xs text-destructive">
                          {sourceNodeError}
                        </p>
                      ) : null}
                    </div>
                  ) : null}

                  {source.kind === "postgres" ? (
                    <>
                      <div>
                        <label htmlFor={fieldId(source.id, "credentialId")} className="mb-1 block text-xs font-medium">
                          {t("composedSources.fields.credential")}
                        </label>
                        <Select
                          id={fieldId(source.id, "credentialId")}
                          containerClassName="w-full"
                          value={source.credentialId}
                          disabled={!editable}
                          aria-invalid={credentialError || selectedCredentialMissing ? true : undefined}
                          aria-describedby={describedBy(
                            credentialError && `${fieldId(source.id, "credentialId")}-error`,
                            `${fieldId(source.id, "credentialId")}-hint`,
                          )}
                          onChange={(event) => updateSource(source.id, { credentialId: event.target.value })}
                        >
                          <option value="">
                            {credentialsState === "loading"
                              ? t("composedSources.credentialsLoading")
                              : t("composedSources.selectCredential")}
                          </option>
                          {source.credentialId !== "" && !postgresCredentials.some((item) => String(item.id) === source.credentialId) ? (
                            <option value={source.credentialId}>
                              {t("composedSources.credentialFallback", { id: source.credentialId })}
                            </option>
                          ) : null}
                          {postgresCredentials.map((credential) => (
                            <option key={credential.id} value={String(credential.id)}>
                              {credential.name} · {t(`composedSources.credentialType.${credential.type === "docker-postgres" ? "dockerPostgres" : "postgres"}`)}
                            </option>
                          ))}
                        </Select>
                        <div id={`${fieldId(source.id, "credentialId")}-hint`} className="mt-1 text-xs text-muted-foreground">
                          {credentialsState === "error" ? (
                            <span className="inline-flex flex-wrap items-center gap-1.5">
                              {t("composedSources.credentialsUnavailable")}
                              <Button type="button" size="sm" variant="link" className="h-auto p-0 text-xs" onClick={onRetryCredentials}>
                                {t("composedSources.retryCredentials")}
                              </Button>
                            </span>
                          ) : credentialsState === "ready" && postgresCredentials.length === 0 ? (
                            t("composedSources.noPostgresCredentials")
                          ) : selectedCredentialMissing ? (
                            t("composedSources.credentialMissing")
                          ) : (
                            t("composedSources.credentialHint")
                          )}
                        </div>
                        {credentialError ? (
                          <p id={`${fieldId(source.id, "credentialId")}-error`} role="alert" className="mt-1 text-xs text-destructive">
                            {credentialError}
                          </p>
                        ) : null}
                        {onCreateCredential && !readOnly ? (
                          <Button
                            id={composedCreateCredentialId(source.id)}
                            type="button"
                            size="sm"
                            variant="outline"
                            className="mt-2 min-h-10 sm:min-h-8"
                            disabled={!editable}
                            onClick={() => onCreateCredential(source.id)}
                          >
                            <Plus className="size-3.5" aria-hidden />
                            {t("composedSources.createCredential")}
                          </Button>
                        ) : null}
                      </div>
                      <div>
                        <label htmlFor={fieldId(source.id, "database")} className="mb-1 block text-xs font-medium">
                          {t("composedSources.fields.database")}
                        </label>
                        <Input
                          id={fieldId(source.id, "database")}
                          value={source.database}
                          placeholder="app"
                          autoComplete="off"
                          spellCheck={false}
                          disabled={!editable}
                          aria-invalid={databaseError ? true : undefined}
                          aria-describedby={databaseError ? `${fieldId(source.id, "database")}-error` : undefined}
                          onChange={(event) => updateSource(source.id, { database: event.target.value })}
                        />
                        {databaseError ? (
                          <p id={`${fieldId(source.id, "database")}-error`} role="alert" className="mt-1 text-xs text-destructive">
                            {databaseError}
                          </p>
                        ) : null}
                      </div>
                    </>
                  ) : (
                    <div className="md:col-span-2">
                      <label htmlFor={fieldId(source.id, "path")} className="mb-1 block text-xs font-medium">
                        {t(source.kind === "files" ? "composedSources.fields.filesPath" : "composedSources.fields.sqlitePath")}
                      </label>
                      <Input
                        id={fieldId(source.id, "path")}
                        value={source.path}
                        placeholder={source.kind === "files" ? "/srv/app/data" : "/srv/app/app.db"}
                        className="font-mono"
                        autoComplete="off"
                        spellCheck={false}
                        disabled={!editable}
                        aria-invalid={pathError ? true : undefined}
                        aria-describedby={pathError ? `${fieldId(source.id, "path")}-error` : undefined}
                        onChange={(event) => updateSource(source.id, { path: event.target.value })}
                      />
                      {pathError ? (
                        <p id={`${fieldId(source.id, "path")}-error`} role="alert" className="mt-1 text-xs text-destructive">
                          {pathError}
                        </p>
                      ) : null}
                    </div>
                  )}

                  {isV2 && source.kind === "files" && (
                    isLegacyPause
                    || pauseCandidates.length > 0
                    || (source.pauseWriters && source.pauseTargets.length > 0)
                    || pauseTurnedOffByCheck
                    || Boolean(pauseTargetsError)
                  ) ? (
                    <div className="min-w-0 space-y-2 md:col-span-2">
                      {isLegacyPause && pauseCandidates.length === 0 ? (
                        <InlineAlert tone="warning">
                          <div className="space-y-2">
                            <p className="[overflow-wrap:anywhere]">
                              {t(
                                wasClearedByCheck
                                  ? checkResult?.status === "blocked"
                                    ? "composedSources.v2.reprobedBlockedPauseNotice"
                                    : "composedSources.v2.reprobedNoCandidatesNotice"
                                  : "composedSources.v2.legacyPauseNotice",
                              )}
                            </p>
                            {editable ? (
                              <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                className="min-h-10 sm:min-h-8"
                                onClick={() => updateSource(source.id, { pauseWriters: false, pauseTargets: [] })}
                              >
                                {t("composedSources.v2.disablePause")}
                              </Button>
                            ) : null}
                          </div>
                        </InlineAlert>
                      ) : pauseCandidates.length > 0 ? (
                        <fieldset className="min-w-0 space-y-2 rounded-md border border-border/60 bg-background/50 px-3 py-2.5">
                          <legend className="px-1 text-xs font-medium text-foreground">
                            {t("composedSources.v2.pauseServicesHeading")}
                          </legend>
                          <p
                            id={`task-composed-${source.id}-pause-guidance`}
                            className="text-xs leading-relaxed text-muted-foreground [overflow-wrap:anywhere]"
                          >
                            {t("composedSources.v2.pauseServicesGuidance")}
                          </p>
                          {isLegacyPause || hasDriftedPauseTargets ? (
                            <InlineAlert tone="warning">
                              <p className="[overflow-wrap:anywhere]">
                                {t(
                                  wasClearedByCheck && !hasDriftedPauseTargets
                                    ? "composedSources.v2.reprobedCandidatesNotice"
                                    : "composedSources.v2.driftPauseNotice",
                                )}
                              </p>
                            </InlineAlert>
                          ) : pauseTurnedOffByCheck ? (
                            <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">
                              {t("composedSources.v2.pauseDisabledNotice")}
                            </p>
                          ) : null}
                          <ul className="space-y-1.5" aria-describedby={`task-composed-${source.id}-pause-guidance`}>
                            {pauseCandidates.map((candidate, candidateIndex) => {
                              const inputId = `task-composed-${source.id}-pause-service-${candidateIndex}`;
                              const checked = source.pauseTargets.includes(candidate.token);
                              return (
                                <li key={candidate.service} className="flex min-w-0 items-center gap-2.5">
                                  <Checkbox
                                    id={inputId}
                                    className="size-6 shrink-0"
                                    checked={checked}
                                    disabled={!editable}
                                    onCheckedChange={(next) => {
                                      const nextTargets = next === true
                                        ? [...new Set([...source.pauseTargets.filter((token) => candidateTokens.has(token)), candidate.token])].sort()
                                        : source.pauseTargets.filter((token) => token !== candidate.token && candidateTokens.has(token));
                                      updateSource(source.id, {
                                        pauseWriters: nextTargets.length > 0,
                                        pauseTargets: nextTargets,
                                      });
                                    }}
                                  />
                                  <label
                                    htmlFor={inputId}
                                    className="flex min-h-11 min-w-0 flex-1 cursor-pointer items-center font-mono text-sm font-medium text-foreground [overflow-wrap:anywhere] sm:min-h-8"
                                  >
                                    {candidate.service}
                                  </label>
                                </li>
                              );
                            })}
                          </ul>
                          {editable && (source.pauseWriters || source.pauseTargets.length > 0) ? (
                            <Button
                              type="button"
                              size="sm"
                              variant="outline"
                              className="min-h-10 sm:min-h-8"
                              onClick={() => updateSource(source.id, { pauseWriters: false, pauseTargets: [] })}
                            >
                              {t("composedSources.v2.disablePause")}
                            </Button>
                          ) : null}
                        </fieldset>
                      ) : source.pauseWriters && source.pauseTargets.length > 0 ? (
                        checkResult?.status === "blocked" ? (
                          <InlineAlert tone="warning">
                            <div className="space-y-2">
                              <p className="[overflow-wrap:anywhere]">
                                {t("composedSources.v2.blockedPauseNotice", { count: source.pauseTargets.length })}
                              </p>
                              {editable ? (
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="outline"
                                  className="min-h-10 sm:min-h-8"
                                  onClick={() => updateSource(source.id, { pauseWriters: false, pauseTargets: [] })}
                                >
                                  {t("composedSources.v2.disablePause")}
                                </Button>
                              ) : null}
                            </div>
                          </InlineAlert>
                        ) : checkFailedForRow ? (
                          <InlineAlert tone="warning">
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="min-w-0 space-y-0.5">
                                <p className="font-medium [overflow-wrap:anywhere]">
                                  {t("composedSources.v2.savedPauseCount", { count: source.pauseTargets.length })}
                                </p>
                                <p className="[overflow-wrap:anywhere]">
                                  {t("composedSources.v2.pauseCheckFailedKeepSaved")}
                                </p>
                              </div>
                              {editable ? (
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="outline"
                                  className="min-h-10 shrink-0 sm:min-h-8"
                                  onClick={() => updateSource(source.id, { pauseWriters: false, pauseTargets: [] })}
                                >
                                  {t("composedSources.v2.disablePause")}
                                </Button>
                              ) : null}
                            </div>
                          </InlineAlert>
                        ) : (
                          <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border/60 bg-background/50 px-3 py-2.5 text-xs">
                            <div className="min-w-0 space-y-0.5">
                              <p className="font-medium text-foreground [overflow-wrap:anywhere]">
                                {t("composedSources.v2.savedPauseCount", { count: source.pauseTargets.length })}
                              </p>
                              <p className="text-muted-foreground [overflow-wrap:anywhere]">
                                {t("composedSources.v2.savedPauseHint")}
                              </p>
                            </div>
                            {editable ? (
                              <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                className="min-h-10 shrink-0 sm:min-h-8"
                                onClick={() => updateSource(source.id, { pauseWriters: false, pauseTargets: [] })}
                              >
                                {t("composedSources.v2.disablePause")}
                              </Button>
                            ) : null}
                          </div>
                        )
                      ) : pauseTurnedOffByCheck ? (
                        <p className="rounded-md border border-border/60 bg-background/50 px-3 py-2 text-xs text-muted-foreground [overflow-wrap:anywhere]">
                          {t("composedSources.v2.pauseDisabledNotice")}
                        </p>
                      ) : null}
                      {pauseTargetsError ? (
                        <p id={`${fieldId(source.id, "pauseTargets")}-error`} role="alert" className="text-xs text-destructive">
                          {pauseTargetsError}
                        </p>
                      ) : null}
                    </div>
                  ) : null}

                  <SourceDetails
                    label={t(source.kind === "files" ? "composedSources.moreFiles" : "composedSources.more")}
                    forceOpen={Boolean(outputError || excludesError)}
                  >
                  <div>
                    <label htmlFor={fieldId(source.id, "output")} className="mb-1 block text-xs font-medium">
                      {t("composedSources.fields.output")}
                    </label>
                    <Input
                      id={fieldId(source.id, "output")}
                      value={source.output}
                      className="font-mono"
                      autoComplete="off"
                      spellCheck={false}
                      disabled={!editable}
                      aria-invalid={outputError ? true : undefined}
                      aria-describedby={describedBy(
                        `${fieldId(source.id, "output")}-hint`,
                        outputError && `${fieldId(source.id, "output")}-error`,
                      )}
                      onChange={(event) => updateSource(source.id, { output: event.target.value })}
                    />
                    <p id={`${fieldId(source.id, "output")}-hint`} className="mt-1 text-xs text-muted-foreground">
                      {t("composedSources.outputHint")}
                    </p>
                    {outputError ? (
                      <p id={`${fieldId(source.id, "output")}-error`} role="alert" className="mt-1 text-xs text-destructive">
                        {outputError}
                      </p>
                    ) : null}
                  </div>

                  {source.kind === "files" ? (
                    <div>
                      <label htmlFor={fieldId(source.id, "excludes")} className="mb-1 block text-xs font-medium">
                        {t("composedSources.fields.excludes")}
                      </label>
                      <Textarea
                        id={fieldId(source.id, "excludes")}
                        value={source.excludes}
                        placeholder={"*.tmp\ncache/"}
                        className="min-h-[64px] resize-y font-mono text-xs"
                        spellCheck={false}
                        disabled={!editable}
                        aria-invalid={excludesError ? true : undefined}
                        aria-describedby={describedBy(
                          `${fieldId(source.id, "excludes")}-hint`,
                          excludesError && `${fieldId(source.id, "excludes")}-error`,
                        )}
                        onChange={(event) => updateSource(source.id, { excludes: event.target.value })}
                      />
                      <p id={`${fieldId(source.id, "excludes")}-hint`} className="mt-1 text-xs text-muted-foreground">
                        {t("composedSources.excludesHint")}
                      </p>
                      {excludesError ? (
                        <p id={`${fieldId(source.id, "excludes")}-error`} role="alert" className="mt-1 text-xs text-destructive">
                          {excludesError}
                        </p>
                      ) : null}
                    </div>
                  ) : null}
                  </SourceDetails>
                </div>

                {checkResult && checkId ? (
                  <ComposedSourceCheck
                    id={checkId}
                    result={checkResult}
                    sourceKind={source.kind}
                    showComposeEvidence={isV2}
                    pauseStatus={pauseStatusForRow}
                  />
                ) : null}
              </li>
            );
          })}
        </ol>
      )}

      {!readOnly && !single ? (
        <div className="flex flex-wrap items-center gap-2">
          {KINDS.map((kind) => (
            <Button
              key={kind}
              type="button"
              size="sm"
              variant="outline"
              className="min-h-10 sm:min-h-8"
              disabled={!editable || sources.length >= MAX_COMPOSED_SOURCES}
              onClick={() => addSource(kind)}
            >
              <Plus className="mr-1 size-3.5" aria-hidden />
              {t(`composedSources.add.${kind}`)}
            </Button>
          ))}
        </div>
      ) : null}

      {!readOnly ? (
        <div className="space-y-2 rounded-md border border-border/70 px-3 py-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <p id="task-composed-check-hint" className="text-xs text-muted-foreground">
              {nodeId === null ? t("composedSources.check.nodeRequired") : t("composedSources.check.hint")}
            </p>
            <Button
              ref={checkButtonRef}
              type="button"
              size="sm"
              variant="outline"
              className="min-h-10 aria-disabled:cursor-not-allowed aria-disabled:opacity-50 sm:min-h-8"
              aria-describedby="task-composed-check-hint"
              aria-disabled={checking || undefined}
              disabled={disabled || nodeId === null || !token || sources.length === 0}
              onClick={() => {
                if (!checking) void runCheck();
              }}
            >
              {checking
                ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
                : <ShieldCheck className="mr-1 size-3.5" aria-hidden />}
              {checking ? t("composedSources.check.running") : t("composedSources.check.run")}
            </Button>
          </div>
          {visibleCheck ? (
            <div
              ref={checkResultRef}
              tabIndex={-1}
              className="rounded-md outline-none focus:ring-2 focus:ring-ring"
            >
              {"result" in visibleCheck && checkBannerStatus ? (
                checkBannerStatus.kind === "pause_reconfirm_required" ? (
                  <InlineAlert tone="warning">
                    {t("composedSources.check.pauseReconfirmRequired", { count: checkBannerStatus.count })}
                  </InlineAlert>
                ) : checkBannerStatus.kind === "pause_no_candidates" ? (
                  <InlineAlert tone="warning">
                    {t("composedSources.check.pauseNoCandidates", { count: checkBannerStatus.count })}
                  </InlineAlert>
                ) : checkBannerStatus.kind === "pause_selection_updated" ? (
                  <InlineAlert tone="info">
                    {t("composedSources.check.pauseSelectionUpdated", { count: checkBannerStatus.count })}
                  </InlineAlert>
                ) : checkBannerStatus.kind === "pause_disabled_ready" ? (
                  <InlineAlert tone="success">
                    {t("composedSources.check.pauseDisabledReady")}
                  </InlineAlert>
                ) : checkBannerStatus.kind === "all_ready" ? (
                  <InlineAlert tone="success">
                    {t("composedSources.check.allReady")}
                  </InlineAlert>
                ) : (
                  <InlineAlert tone="warning">
                    {checkBannerStatus.unresolvedPauseCount > 0
                      ? t("composedSources.check.someBlockedWithPauseReconfirm", {
                        count: checkBannerStatus.blockedCount,
                        pauseCount: checkBannerStatus.unresolvedPauseCount,
                      })
                      : checkBannerStatus.pauseDisabled
                        ? t("composedSources.check.someBlockedPauseDisabled", {
                          count: checkBannerStatus.blockedCount,
                        })
                        : t("composedSources.check.someBlocked", {
                          count: checkBannerStatus.blockedCount,
                        })}
                  </InlineAlert>
                )
              ) : "failure" in visibleCheck ? (
                <ComposedRequestFailureAlert failure={visibleCheck.failure} action="check" />
              ) : null}
            </div>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}
