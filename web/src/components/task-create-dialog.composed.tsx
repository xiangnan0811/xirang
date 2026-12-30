import { useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Database, FolderTree, Loader2, Plus, Server, ShieldCheck, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Select } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { ComposedRequestFailureAlert, ComposedSourceCheck } from "@/components/task-composed-source-status";
import {
  classifyComposedRequestError,
  composedCreateCredentialId,
  composedDraftFingerprint,
  composedFieldId,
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
import type { AppCredential, BackupSourceKind, BackupSourcesConfig, ComposedPreflightResult } from "@/types/domain";

const composedApi = createComposedTaskApi();

export type ComposedCredentialsState = "idle" | "loading" | "ready" | "error";

type CheckState =
  | { fingerprint: string; result: ComposedPreflightResult }
  | { fingerprint: string; failure: ComposedRequestFailure };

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
  /** Validates the current rows, shows field errors and returns the config when valid. */
  onValidate: () => BackupSourcesConfig | null;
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
      <summary className="flex min-h-10 cursor-pointer items-center rounded-sm text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring sm:min-h-8">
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
}: TaskComposedSourcesProps) {
  const { t } = useTranslation();
  const [checking, setChecking] = useState(false);
  const [check, setCheck] = useState<CheckState | null>(null);
  // Focus target applied after the row list re-renders: a new row's first field, or the heading after removal.
  const pendingFocusRef = useRef<string | null>(null);
  const headingRef = useRef<HTMLHeadingElement | null>(null);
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

  const editable = !disabled && !readOnly && !unreadable;
  const postgresCredentials = credentials.filter(isPostgresCredential);

  // A result only describes the exact node and rows it checked; any edit hides it.
  const draftFingerprint = nodeId !== null ? composedDraftFingerprint(nodeId, sources) : null;
  const visibleCheck = check && check.fingerprint === draftFingerprint ? check : null;
  const resultById = new Map(
    visibleCheck && "result" in visibleCheck ? visibleCheck.result.sources.map((item) => [item.id, item]) : [],
  );

  const updateSource = (id: string, patch: Partial<ComposedSourceDraft>) => {
    setSources((prev) => prev.map((source) => (source.id === id ? { ...source, ...patch } : source)));
  };

  const addSource = (kind: BackupSourceKind) => {
    if (!editable || sources.length >= MAX_COMPOSED_SOURCES) return;
    const next = newSourceDraft(kind, sources);
    setSources((prev) => [...prev, next]);
    pendingFocusRef.current = next.kind === "postgres" ? fieldId(next.id, "credentialId") : fieldId(next.id, "path");
  };

  const removeSource = (id: string) => {
    if (!editable) return;
    setSources((prev) => prev.filter((source) => source.id !== id));
    pendingFocusRef.current = "heading";
  };

  const runCheck = async () => {
    if (checking || disabled || readOnly || unreadable || nodeId === null || !token) return;
    const config = onValidate();
    if (!config) return;
    const fingerprint = composedDraftFingerprint(nodeId, sources);
    requestRef.current?.abort();
    const controller = new AbortController();
    requestRef.current = controller;
    const generation = getAuthSessionGeneration();
    const isCurrent = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    setChecking(true);
    try {
      const result = await composedApi.preflight(token, { nodeId, backupSources: config }, controller.signal);
      if (isCurrent()) setCheck({ fingerprint, result });
    } catch (error) {
      if (isCurrent()) {
        setCheck({ fingerprint, failure: classifyComposedRequestError(error, t("composedSources.failure.generic")) });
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
            const pathError = errorFor(source.id, "path");
            const outputError = errorFor(source.id, "output");
            const excludesError = errorFor(source.id, "excludes");
            const credentialError = errorFor(source.id, "credentialId");
            const databaseError = errorFor(source.id, "database");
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

                <div className="grid gap-3 md:grid-cols-2">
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

                {checkResult && checkId ? <ComposedSourceCheck id={checkId} result={checkResult} /> : null}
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
              type="button"
              size="sm"
              variant="outline"
              className="min-h-10 sm:min-h-8"
              aria-describedby="task-composed-check-hint"
              disabled={checking || disabled || nodeId === null || !token || sources.length === 0}
              onClick={() => void runCheck()}
            >
              {checking
                ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
                : <ShieldCheck className="mr-1 size-3.5" aria-hidden />}
              {checking ? t("composedSources.check.running") : t("composedSources.check.run")}
            </Button>
          </div>
          <div>
            {visibleCheck && "result" in visibleCheck ? (
              <InlineAlert tone={visibleCheck.result.ready ? "success" : "warning"}>
                {visibleCheck.result.ready
                  ? t("composedSources.check.allReady")
                  : t("composedSources.check.someBlocked", {
                    count: visibleCheck.result.sources.filter((item) => item.status === "blocked").length,
                  })}
              </InlineAlert>
            ) : null}
            {visibleCheck && "failure" in visibleCheck ? (
              <ComposedRequestFailureAlert failure={visibleCheck.failure} action="check" />
            ) : null}
          </div>
        </div>
      ) : null}
    </section>
  );
}
