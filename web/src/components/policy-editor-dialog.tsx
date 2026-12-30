import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { ChevronDown, Clock3, Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useDialogDraft } from "@/hooks/use-dialog-draft";
import { useDiscardGuard } from "@/hooks/use-discard-guard";
import { RouteLeaveBlocker } from "@/components/route-leave-blocker";
import { CredentialEditorDialog } from "@/components/credential-editor-dialog";
import { credentialTypeLabel } from "@/components/credential-editor-dialog.utils";
import { CronGenerator } from "@/components/cron-generator";
import { PolicyAdvanced } from "@/components/policy-editor-dialog.advanced";
import { apiClient } from "@/lib/api/client";
import { createEscalationApi } from "@/lib/api/escalation";
import { ApiError, getAuthSessionGeneration } from "@/lib/api/core";
import { useAuth } from "@/context/auth-context.hooks";
import { policyRelatedTasksHref } from "@/lib/policy-related-tasks";
import type { AppCredential, ProfileSchema } from "@/lib/api/credentials";
import type { DatabaseBackupScope, EscalationPolicy, NewPolicyInput, NodeRecord, PolicyRecord } from "@/types/domain";

const escalationApi = createEscalationApi();

type PolicyDraft = NewPolicyInput & {
  id?: number;
};

const emptyDraft: PolicyDraft = {
  name: "",
  sourcePath: "",
  targetPath: "/backup",
  cron: "0 */2 * * *",
  criticalThreshold: 2,
  enabled: true,
  nodeIds: [],
  verifyEnabled: true,
  verifySampleRate: 0,
  preHook: "",
  postHook: "",
  hookTimeoutSeconds: 300,
  maxRetries: 2,
  retryBaseSeconds: 30,
  bandwidthSchedule: "",
  retentionDays: 7,
  retentionMode: "simple",
  keepDaily: 0,
  keepWeekly: 0,
  keepMonthly: 0,
  keepYearly: 0,
  rpoMinutes: 0,
  rtoMinutes: 0,
  escalationPolicyId: null,
  appProfile: "",
  appCredentialId: null,
  backupScope: "",
  drillEnabled: false,
  drillCron: "",
  drillTargetNodeId: null,
  drillRestorePath: "/tmp/xirang-drill",
  drillPreVerify: "",
  drillVerify: "",
  drillPostVerify: "",
  drillAutoCleanup: true,
};

function toDraft(policy: PolicyRecord): PolicyDraft {
  return {
    id: policy.id,
    name: policy.name,
    sourcePath: policy.sourcePath,
    targetPath: policy.targetPath,
    cron: policy.cron,
    criticalThreshold: policy.criticalThreshold,
    enabled: policy.enabled,
    nodeIds: policy.nodeIds ?? [],
    verifyEnabled: policy.verifyEnabled ?? false,
    verifySampleRate: policy.verifySampleRate ?? 0,
    preHook: policy.preHook ?? "",
    postHook: policy.postHook ?? "",
    hookTimeoutSeconds: policy.hookTimeoutSeconds ?? 300,
    maxRetries: policy.maxRetries ?? 2,
    retryBaseSeconds: policy.retryBaseSeconds ?? 30,
    bandwidthSchedule: policy.bandwidthSchedule ?? "",
    retentionDays: policy.retentionDays ?? 7,
    retentionMode: policy.retentionMode ?? "simple",
    keepDaily: policy.keepDaily ?? 0,
    keepWeekly: policy.keepWeekly ?? 0,
    keepMonthly: policy.keepMonthly ?? 0,
    keepYearly: policy.keepYearly ?? 0,
    rpoMinutes: policy.rpoMinutes ?? 0,
    rtoMinutes: policy.rtoMinutes ?? 0,
    escalationPolicyId: policy.escalationPolicyId ?? null,
    appProfile: policy.appProfile ?? "",
    appCredentialId: policy.appCredentialId ?? null,
    // 历史数据库策略没有声明范围：保持未定义，未经用户选择不改写。
    backupScope: policy.backupScope || (policy.appProfile ? undefined : ""),
    drillEnabled: false,
    drillCron: policy.drillCron ?? "",
    drillTargetNodeId: policy.drillTargetNodeId ?? null,
    drillRestorePath: policy.drillRestorePath ?? "/tmp/xirang-drill",
    drillPreVerify: policy.drillPreVerify ?? "",
    drillVerify: policy.drillVerify ?? "",
    drillPostVerify: policy.drillPostVerify ?? "",
    drillAutoCleanup: policy.drillAutoCleanup ?? true,
  };
}

type PolicyEditorDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  editingPolicy?: PolicyRecord | null;
  initialBackupScope?: "database_only";
  onSave: (draft: PolicyDraft) => Promise<void>;
  nodes?: NodeRecord[];
  onCloseAutoFocus?: DialogCloseAutoFocus;
  returnTask?: number | null;
  verification?: ReactNode;
  writeBlocked?: boolean;
};

type InventoryState = "loading" | "ready" | "error" | "forbidden" | "unavailable";

export function PolicyEditorDialog({
  open,
  onOpenChange,
  editingPolicy,
  initialBackupScope,
  onSave,
  nodes = [],
  onCloseAutoFocus,
  returnTask,
  verification,
  writeBlocked = false,
}: PolicyEditorDialogProps) {
  const { t } = useTranslation();
  const { token } = useAuth();
  const initialDraft = useMemo<PolicyDraft>(
    () => (initialBackupScope === "database_only" ? { ...emptyDraft, backupScope: "database_only" } : emptyDraft),
    [initialBackupScope],
  );
  const [draft, setDraft] = useDialogDraft<PolicyDraft, PolicyRecord>(open, initialDraft, editingPolicy, toDraft);
  const [saving, setSaving] = useState(false);
  const savingRef = useRef(false);
  const [cronBuilderValid, setCronBuilderValid] = useState(true);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  // Each database type remembers its own credential while the dialog is open.
  const [credentialByProfile, setCredentialByProfile] = useState<Record<string, number | null>>({});
  const [credentialEditorOpen, setCredentialEditorOpen] = useState(false);
  const credentialCreatedRef = useRef(false);
  const [escalationPolicies, setEscalationPolicies] = useState<EscalationPolicy[]>([]);
  const [profiles, setProfiles] = useState<ProfileSchema[]>([]);
  const [credentials, setCredentials] = useState<AppCredential[]>([]);
  const initial = (): Record<"profiles" | "credentials" | "escalations", InventoryState> => {
    const state = token ? "loading" : "unavailable";
    return { profiles: state, credentials: state, escalations: state };
  };
  const [owner, setOwner] = useState({ open, token });
  const [inventory, setInventory] = useState(initial);
  const [retry, setRetry] = useState({ profiles: 0, credentials: 0, escalations: 0 });
  const [showErrors, setShowErrors] = useState(false);
  const fieldId = useId();
  const sourceRef = useRef<HTMLInputElement>(null);
  const nameRef = useRef<HTMLInputElement>(null);
  const profileRef = useRef<HTMLSelectElement>(null);
  const credentialRef = useRef<HTMLSelectElement>(null);
  const createCredentialRef = useRef<HTMLButtonElement>(null);
  const removePreHookRef = useRef<HTMLButtonElement>(null);

  if (owner.open !== open || owner.token !== token) {
    setOwner({ open, token });
    setProfiles([]);
    setCredentials([]);
    setEscalationPolicies([]);
    setInventory(initial());
    setCredentialByProfile({});
    setCredentialEditorOpen(false);
    setShowErrors(false);
    setAdvancedOpen(false);
  }

  useEffect(() => {
    if (!open || !token) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const current = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    apiClient.getProfiles(token, controller.signal).then((list) => {
      if (current()) { setProfiles(list); setInventory((prev) => ({ ...prev, profiles: "ready" })); }
    }, (error: unknown) => {
      if (current()) setInventory((prev) => ({ ...prev, profiles: error instanceof ApiError && (error.httpStatus ?? error.status) === 403 ? "forbidden" : "error" }));
    });
    return () => controller.abort();
  }, [open, token, retry.profiles]);

  useEffect(() => {
    if (!open || !token) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const current = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    apiClient.getCredentials(token, controller.signal).then((list) => {
      if (current()) { setCredentials(list); setInventory((prev) => ({ ...prev, credentials: "ready" })); }
    }, (error: unknown) => {
      if (current()) setInventory((prev) => ({ ...prev, credentials: error instanceof ApiError && (error.httpStatus ?? error.status) === 403 ? "forbidden" : "error" }));
    });
    return () => controller.abort();
  }, [open, token, retry.credentials]);

  useEffect(() => {
    if (!open || !token) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const current = () => !controller.signal.aborted && generation === getAuthSessionGeneration();
    escalationApi.listEscalationPolicies(token, { signal: controller.signal }).then((list) => {
      if (current()) { setEscalationPolicies(list.filter((p) => p.enabled)); setInventory((prev) => ({ ...prev, escalations: "ready" })); }
    }, (error: unknown) => {
      if (current()) setInventory((prev) => ({ ...prev, escalations: error instanceof ApiError && (error.httpStatus ?? error.status) === 403 ? "forbidden" : "error" }));
    });
    return () => controller.abort();
  }, [open, token, retry.escalations]);

  const inventoryMessage = (kind: "profiles" | "credentials" | "escalations") => {
    const state = inventory[kind];
    if (state === "ready") return null;
    if (state === "loading") return <p role="status" className="text-xs text-muted-foreground">{t(`policyRecovery.${kind}Loading`)}</p>;
    if (state === "unavailable") return <p className="text-xs text-muted-foreground">{t(`policyRecovery.${kind}Unavailable`)}</p>;
    return (
      <InlineAlert tone="warning">
        <p id={`${fieldId}-${kind}`}>{t(`policyRecovery.${kind}${state === "forbidden" ? "Forbidden" : "Failed"}`)}</p>
        <Button type="button" size="sm" variant="outline" className="mt-2" aria-describedby={`${fieldId}-${kind}`} onClick={() => {
          setInventory((prev) => ({ ...prev, [kind]: "loading" }));
          setRetry((prev) => ({ ...prev, [kind]: prev[kind] + 1 }));
        }}>
          {t("policyRecovery.retry")}
        </Button>
      </InlineAlert>
    );
  };

  const isEditing = Boolean(draft.id);
  const targetGuidanceKey = !isEditing
    ? "policyEditor.targetGuidance.create"
    : editingPolicy?.isTemplate
      ? "policyEditor.targetGuidance.template"
      : "policyEditor.targetGuidance.edit";

  // An empty scope means files only; `undefined` is an old database policy that never declared one.
  const filesOnly = draft.backupScope === "";
  const databaseOnly = draft.backupScope === "database_only";
  const builtinExport = databaseOnly || draft.backupScope === "database_and_files";
  const hasPreHook = Boolean(draft.preHook?.trim());
  // 旧版单文件策略只能通过关联任务的处理流程切换，避免覆盖旧文件。
  const legacyLocked = Boolean(editingPolicy?.legacyExportSource);
  const canKeepScope = Boolean(editingPolicy?.appProfile && !editingPolicy.backupScope);
  // 已有任务的目标目录不能在仅数据库与文件备份之间原地切换，否则现有备份会停止更新。
  const storedDatabaseOnly = editingPolicy?.backupScope === "database_only";
  const scopeFixed = !legacyLocked && !editingPolicy?.isTemplate && (editingPolicy?.nodeIds?.length ?? 0) > 0;
  const droppedSource = databaseOnly && isEditing ? editingPolicy?.sourcePath : "";
  const scopeOptions: { value: DatabaseBackupScope | "" | undefined; key: string }[] = [
    ...(canKeepScope ? [{ value: undefined, key: "keep" }] : []),
    { value: "", key: "files" },
    { value: "database_only", key: "databaseOnly" },
    { value: "database_and_files", key: "databaseAndFiles" },
  ];

  // Hidden database choices stay in the draft for switching back, but a files policy never submits them.
  const submitted = useMemo<PolicyDraft>(
    () => (filesOnly ? { ...draft, appProfile: "", appCredentialId: null } : draft),
    [draft, filesOnly],
  );
  const baseline = useMemo(() => JSON.stringify(editingPolicy ? toDraft(editingPolicy) : initialDraft), [editingPolicy, initialDraft]);
  const dirty = open && JSON.stringify(submitted) !== baseline;
  const { requestLeave, dialog: discardDialog, cancelPending: cancelDiscard } = useDiscardGuard(dirty);
  useEffect(() => { if (!open) cancelDiscard(); }, [open, cancelDiscard]);

  const selectedProfileMeta = profiles.find((p) => p.id === draft.appProfile);
  const filteredCredentials = selectedProfileMeta
    ? credentials.filter((c) => c.type === selectedProfileMeta.credentialType)
    : [];

  const nameMissing = !draft.name.trim();
  const profileMissing = !filesOnly && !draft.appProfile;
  const credentialMissing = !filesOnly && Boolean(draft.appProfile) && draft.appCredentialId == null;
  const sourceMissing = !databaseOnly && !draft.sourcePath.trim();
  const cronMissing = !draft.cron.trim();
  const preHookConflict = builtinExport && hasPreHook;

  const handleOpenChange = (next: boolean) => {
    if (next) onOpenChange(true);
    else void requestLeave(() => onOpenChange(false));
  };

  const handleProfileChange = (profileId: string) => {
    if (profileId === draft.appProfile) return;
    const remembered = draft.appProfile
      ? { ...credentialByProfile, [draft.appProfile]: draft.appCredentialId ?? null }
      : credentialByProfile;
    setCredentialByProfile(remembered);
    setDraft((prev) => ({ ...prev, appProfile: profileId, appCredentialId: remembered[profileId] ?? null }));
  };

  const handleCredentialCreated = (credential: AppCredential) => {
    setCredentials((prev) => [...prev.filter((item) => item.id !== credential.id), credential]);
    if (credential.type !== selectedProfileMeta?.credentialType) return;
    credentialCreatedRef.current = true;
    setDraft((prev) => ({ ...prev, appCredentialId: credential.id }));
  };

  const handleSave = async () => {
    if (savingRef.current || writeBlocked) return;
    // In reading order, so focus lands on the first problem.
    const invalid: Array<HTMLElement | null> = [];
    if (profileMissing) invalid.push(profileRef.current);
    if (credentialMissing) invalid.push(credentialRef.current?.disabled ? createCredentialRef.current : credentialRef.current);
    if (preHookConflict) invalid.push(removePreHookRef.current);
    if (sourceMissing) invalid.push(sourceRef.current);
    if (!cronBuilderValid || cronMissing) invalid.push(document.getElementById("policy-edit-cron"));
    if (nameMissing) invalid.push(nameRef.current);
    if (invalid.length > 0) {
      setShowErrors(true);
      invalid[0]?.focus();
      return;
    }
    setShowErrors(false);
    savingRef.current = true;
    setSaving(true);
    try {
      await onSave(submitted);
    } finally {
      savingRef.current = false;
      setSaving(false);
    }
  };

  const handleNodeToggle = (nodeId: number, checked: boolean) => {
    setDraft((prev) => ({
      ...prev,
      nodeIds: checked
        ? [...prev.nodeIds, nodeId]
        : prev.nodeIds.filter((id) => id !== nodeId),
    }));
  };


  const errorText = (id: string, key: string) => (
    <p id={`${fieldId}-${id}-error`} role="alert" className="mt-1 text-xs text-[hsl(var(--destructive-text))]">{t(key)}</p>
  );

  return (
    <>
      <FormDialog
        open={open}
        onOpenChange={handleOpenChange}
        onCloseAutoFocus={onCloseAutoFocus}
        icon={<Clock3 className="size-5 text-primary" />}
        title={isEditing ? t("policyEditor.titleEdit", { name: draft.name }) : t("policyEditor.titleCreate")}
        description={isEditing ? t("policyEditor.descEdit") : t("policyEditor.descCreate")}
        saving={saving}
        lockWhileSaving
        extraFooter={verification}
        submitDisabled={writeBlocked}
        onSubmit={handleSave}
        submitLabel={isEditing ? t("policyEditor.submitEdit") : t("policyEditor.submitCreate")}
      >
        <fieldset disabled={saving} className="relative min-w-0 space-y-5">
          {legacyLocked && editingPolicy ? (
            <InlineAlert tone="warning" title={t("policyEditor.legacySource.title")}>
              <p>{t("policyEditor.legacySource.desc")}</p>
              <Link
                to={policyRelatedTasksHref(editingPolicy.id)}
                className="mt-1 inline-block font-medium text-primary underline underline-offset-2"
              >
                {t("policyEditor.legacySource.action")}
              </Link>
            </InlineAlert>
          ) : null}

          {!legacyLocked ? (
            <fieldset className="grid min-w-0 gap-2" aria-describedby={scopeFixed ? `${fieldId}-scope-fixed` : undefined}>
              <legend className="mb-1 text-sm font-semibold">{t("policyEditor.scope.legend")}</legend>
              {scopeOptions.map((option) => (
                <label
                  key={option.key}
                  className="flex min-w-0 cursor-pointer items-start gap-2.5 rounded-md border border-border/70 bg-background p-3 transition-colors has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5 has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-80"
                >
                  <input
                    type="radio"
                    name={`${fieldId}-scope`}
                    value={option.key}
                    checked={draft.backupScope === option.value}
                    disabled={scopeFixed && (option.value === "database_only") !== storedDatabaseOnly}
                    onChange={() => setDraft((prev) => ({ ...prev, backupScope: option.value }))}
                    aria-label={t(`policyEditor.scope.${option.key}`)}
                    aria-describedby={`${fieldId}-scope-${option.key}`}
                    className="mt-0.5 size-4 shrink-0 accent-primary dark:[color-scheme:dark]"
                  />
                  <span className="grid min-w-0 gap-0.5">
                    <span className="text-sm font-medium">{t(`policyEditor.scope.${option.key}`)}</span>
                    <span id={`${fieldId}-scope-${option.key}`} className="text-xs text-muted-foreground">
                      {t(`policyEditor.scope.${option.key}Hint`)}
                    </span>
                  </span>
                </label>
              ))}
              {scopeFixed ? (
                <p id={`${fieldId}-scope-fixed`} className="text-xs text-muted-foreground">
                  {t(storedDatabaseOnly ? "policyEditor.scope.fixedDatabaseOnly" : "policyEditor.scope.fixedFiles")}
                </p>
              ) : null}
            </fieldset>
          ) : null}

          {!filesOnly ? (
            <div className="space-y-3">
              <div>
                <label htmlFor="policy-edit-app-profile" className="mb-1 block text-sm font-medium">
                  {t("policyEditor.selectProfile")}
                </label>
                {inventoryMessage("profiles")}
                <Select
                  ref={profileRef}
                  id="policy-edit-app-profile"
                  value={draft.appProfile ?? ""}
                  disabled={legacyLocked || inventory.profiles !== "ready"}
                  aria-invalid={showErrors && profileMissing ? true : undefined}
                  aria-describedby={[
                    showErrors && profileMissing ? `${fieldId}-profile-error` : "",
                    selectedProfileMeta ? `${fieldId}-profile-hint` : "",
                  ].filter(Boolean).join(" ") || undefined}
                  onChange={(event) => handleProfileChange(event.target.value)}
                >
                  <option value="">{t("policyEditor.appProfileNone")}</option>
                  {draft.appProfile && !selectedProfileMeta ? (
                    <option value={draft.appProfile}>{credentialTypeLabel(draft.appProfile, t) ?? draft.appProfile}</option>
                  ) : null}
                  {[false, true].map((docker) => {
                    const group = profiles.filter((p) => Boolean(p.isDocker) === docker);
                    return group.length > 0 ? (
                      <optgroup key={String(docker)} label={t(docker ? "credentials.groupDocker" : "credentials.groupNonDocker")}>
                        {group.map((p) => (
                          <option key={p.id} value={p.id}>{credentialTypeLabel(p.credentialType, t) ?? p.name}</option>
                        ))}
                      </optgroup>
                    ) : null;
                  })}
                </Select>
                {inventory.profiles === "ready" && profiles.length === 0 ? (
                  <p className="mt-1 text-xs text-muted-foreground">{t("policyRecovery.profilesEmpty")}</p>
                ) : null}
                {selectedProfileMeta ? (
                  <p id={`${fieldId}-profile-hint`} className="mt-1 text-xs text-muted-foreground">
                    {t(selectedProfileMeta.credentialType.endsWith("postgres")
                      ? "policyEditor.wholePostgres"
                      : "policyEditor.wholeService")}
                  </p>
                ) : null}
                {showErrors && profileMissing ? errorText("profile", "policyEditor.profileRequired") : null}
              </div>

              {draft.appProfile ? (
                <div>
                  <label htmlFor="policy-edit-app-credential" className="mb-1 block text-sm font-medium">
                    {t("policyEditor.selectCredential")}
                  </label>
                  {inventoryMessage("credentials")}
                  <Select
                    ref={credentialRef}
                    id="policy-edit-app-credential"
                    disabled={inventory.credentials !== "ready" || inventory.profiles !== "ready"}
                    value={draft.appCredentialId == null ? "" : String(draft.appCredentialId)}
                    aria-invalid={showErrors && credentialMissing}
                    aria-describedby={showErrors && credentialMissing ? `${fieldId}-credential-error` : undefined}
                    onChange={(event) => setDraft((prev) => ({
                      ...prev,
                      appCredentialId: event.target.value === "" ? null : Number(event.target.value),
                    }))}
                  >
                    <option value="">{t("policyEditor.appCredentialNone")}</option>
                    {draft.appCredentialId != null && !filteredCredentials.some((c) => c.id === draft.appCredentialId) ? (
                      <option value={String(draft.appCredentialId)}>
                        {t("policyEditor.appCredentialCurrent", { id: draft.appCredentialId })}
                      </option>
                    ) : null}
                    {filteredCredentials.map((c) => (
                      <option key={c.id} value={String(c.id)}>{c.name}</option>
                    ))}
                  </Select>
                  {showErrors && credentialMissing ? errorText("credential", "policyEditor.credentialRequired") : null}
                  {inventory.credentials === "ready" && inventory.profiles === "ready" && filteredCredentials.length === 0 ? (
                    <p className="mt-1 text-xs text-muted-foreground">{t("policyRecovery.credentialsEmpty")}</p>
                  ) : null}
                  <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2">
                    {selectedProfileMeta ? (
                      <Button
                        ref={createCredentialRef}
                        type="button"
                        size="sm"
                        variant="outline"
                        className="min-h-10 sm:min-h-8"
                        onClick={() => { credentialCreatedRef.current = false; setCredentialEditorOpen(true); }}
                      >
                        <Plus className="size-3.5" aria-hidden="true" />
                        {t("policyEditor.createCredential")}
                      </Button>
                    ) : null}
                    {!saving && draft.appCredentialId != null && Number.isSafeInteger(draft.appCredentialId) && draft.appCredentialId > 0 ? (
                      <a
                        href={`/app/credentials?credentialId=${draft.appCredentialId}${returnTask && Number.isSafeInteger(returnTask) && returnTask > 0 ? `&returnTask=${returnTask}` : ""}`}
                        target="_blank"
                        rel="noreferrer"
                        className="text-xs font-medium text-primary underline underline-offset-2"
                      >
                        {t("policyRecovery.manageCredential")}
                      </a>
                    ) : null}
                  </div>
                  <p className="mt-1 text-xs text-muted-foreground">{t("policyRecovery.credentialExpiry")}</p>
                </div>
              ) : null}

              {droppedSource ? (
                <InlineAlert tone="warning">
                  <span className="[overflow-wrap:anywhere]">{t("policyEditor.scope.filesDropped", { path: droppedSource })}</span>
                </InlineAlert>
              ) : null}

              {hasPreHook ? (
                <InlineAlert tone="warning" title={t("policyEditor.preHookOverride.title")}>
                  <p>{t(preHookConflict ? "policyEditor.preHookOverride.conflict" : "policyEditor.preHookOverride.existing")}</p>
                  {preHookConflict ? (
                    <Button
                      ref={removePreHookRef}
                      type="button"
                      size="sm"
                      variant="outline"
                      className="mt-2"
                      onClick={() => {
                        setDraft((prev) => ({ ...prev, preHook: "" }));
                        credentialRef.current?.focus();
                      }}
                    >
                      {t("policyEditor.preHookOverride.remove")}
                    </Button>
                  ) : null}
                </InlineAlert>
              ) : null}
            </div>
          ) : null}

          {!databaseOnly ? (
            <div>
              <label htmlFor="policy-edit-source" className="mb-1 block text-sm font-medium">
                {t(builtinExport ? "policyEditor.scope.directory" : "policyEditor.sourcePath")}
              </label>
              <Input
                ref={sourceRef}
                id="policy-edit-source"
                className="font-mono"
                placeholder={t("policyEditor.sourcePathPlaceholder")}
                value={draft.sourcePath}
                readOnly={legacyLocked}
                aria-invalid={showErrors && sourceMissing}
                aria-describedby={[
                  builtinExport ? `${fieldId}-source-hint` : "",
                  showErrors && sourceMissing ? `${fieldId}-source-error` : "",
                ].filter(Boolean).join(" ") || undefined}
                onChange={(event) => setDraft((prev) => ({ ...prev, sourcePath: event.target.value }))}
              />
              {builtinExport ? (
                <p id={`${fieldId}-source-hint`} className="mt-1 text-xs text-muted-foreground">{t("policyEditor.scope.directoryHint")}</p>
              ) : null}
              {showErrors && sourceMissing ? errorText("source", "policyEditor.sourceRequired") : null}
            </div>
          ) : null}

          {nodes.length > 0 ? (
            <fieldset className="min-w-0">
              <legend className="mb-1 text-sm font-semibold">
                {t("policyEditor.relatedNodes")}{" "}
                {draft.nodeIds.length > 0 ? (
                  <span className="ml-1 text-xs font-normal text-muted-foreground">
                    {t("policyEditor.relatedNodesSelected", { count: draft.nodeIds.length })}
                  </span>
                ) : null}
              </legend>
              <div className="max-h-48 overflow-y-auto rounded-md border border-border/60 p-1.5">
                {nodes.map((node) => {
                  const checked = draft.nodeIds.includes(node.id);
                  // The built-in export runs over SSH; an already saved choice stays removable.
                  const unsupported = builtinExport && !node.host.trim();
                  return (
                    <label
                      key={node.id}
                      className="flex min-h-10 cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-sm transition-colors hover:bg-accent/40 has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-70"
                    >
                      <input
                        type="checkbox"
                        className="size-4 shrink-0 rounded-sm accent-primary dark:[color-scheme:dark]"
                        checked={checked}
                        disabled={unsupported && !checked}
                        onChange={(event) => handleNodeToggle(node.id, event.target.checked)}
                        aria-label={t("policyEditor.selectNode", { name: node.name })}
                      />
                      <span className="min-w-0 [overflow-wrap:anywhere]">{node.name}</span>
                      <span className="ml-auto shrink-0 text-xs text-muted-foreground">
                        {unsupported ? t("policyEditor.nodeNeedsSsh") : node.host}
                      </span>
                    </label>
                  );
                })}
              </div>
            </fieldset>
          ) : null}
          {isEditing || draft.nodeIds.length > 0 ? (
            <p className="text-xs text-muted-foreground">{t(targetGuidanceKey)}</p>
          ) : (
            <p className="text-xs text-muted-foreground">{t("policyEditor.noNodesSelected")}</p>
          )}

          <fieldset className="min-w-0">
            <legend className="mb-2 text-sm font-semibold">{t("policyEditor.cronExpression")}</legend>
            <CronGenerator
              consumer="policy"
              id="policy-edit-cron"
              value={draft.cron}
              onChange={(val) => setDraft((prev) => ({ ...prev, cron: val }))}
              onBuilderValidityChange={setCronBuilderValid}
              busy={saving}
            />
            {showErrors && cronMissing ? errorText("cron", "policyEditor.cronRequired") : null}
            <p className="mt-2 text-xs leading-relaxed text-muted-foreground [overflow-wrap:anywhere]">
              {t("policyEditor.scheduleZoneHint")}
            </p>
            <p className="mt-2 text-xs text-muted-foreground">{t("policyEditor.manualHint")}</p>
          </fieldset>

          <section>
            <h3 className="mb-1 text-sm font-semibold">{t("policyEditor.copiesTitle")}</h3>
            <p className="text-sm">{t(databaseOnly ? "policyEditor.copiesDatabaseOnly" : "policyEditor.copiesSingle")}</p>
            {!filesOnly ? (
              <ul className="mt-2 list-disc space-y-1 pl-4 text-xs text-muted-foreground">
                <li>{t("policyEditor.scope.ownership")}</li>
                <li>{t("policyEditor.appAwareHint")}</li>
              </ul>
            ) : null}
          </section>

          <div className="grid gap-3 md:grid-cols-2">
            <div>
              <label htmlFor="policy-edit-name" className="mb-1 block text-sm font-medium">{t("policyEditor.policyName")}</label>
              <Input
                ref={nameRef}
                id="policy-edit-name"
                placeholder={t("policyEditor.policyNamePlaceholder")}
                value={draft.name}
                aria-invalid={showErrors && nameMissing ? true : undefined}
                aria-describedby={showErrors && nameMissing ? `${fieldId}-name-error` : undefined}
                onChange={(event) => setDraft((prev) => ({ ...prev, name: event.target.value }))}
              />
              {showErrors && nameMissing ? errorText("name", "policyEditor.nameRequired") : null}
            </div>
            <div>
              <div id="policy-status-label" className="mb-1 text-sm font-medium">{t("policyEditor.policyStatus")}</div>
              <div className="flex h-9 items-center gap-2 text-sm">
                <Switch
                  aria-labelledby="policy-status-label"
                  checked={draft.enabled}
                  onCheckedChange={(checked) => setDraft((prev) => ({ ...prev, enabled: checked }))}
                />
                <span className="text-muted-foreground">{draft.enabled ? t("common.enabled") : t("common.disabled")}</span>
              </div>
            </div>
          </div>

          <div className="rounded-md border border-border/60">
            <button
              type="button"
              className="flex min-h-11 w-full items-center justify-between px-3 py-2 text-sm font-medium transition-colors hover:bg-muted/40"
              onClick={() => setAdvancedOpen(!advancedOpen)}
              aria-expanded={advancedOpen}
            >
              {t("policyEditor.advancedSettings")}
              <ChevronDown aria-hidden="true" className={`size-4 text-muted-foreground transition-transform ${advancedOpen ? "rotate-180" : ""}`} />
            </button>
            {advancedOpen ? (
              <PolicyAdvanced
                draft={draft}
                setDraft={setDraft}
                fieldId={fieldId}
                builtinExport={builtinExport}
                escalationPolicies={escalationPolicies}
                escalationsReady={inventory.escalations === "ready"}
                escalationsMessage={inventoryMessage("escalations")}
              />
            ) : null}
          </div>
        </fieldset>
      </FormDialog>

      {/* Siblings of the policy form: a nested form would bubble its submit event through the portal. */}
      {open && selectedProfileMeta ? (
        <CredentialEditorDialog
          open={credentialEditorOpen}
          onOpenChange={setCredentialEditorOpen}
          initialType={selectedProfileMeta.credentialType}
          allowedTypes={[selectedProfileMeta.credentialType]}
          onCreated={handleCredentialCreated}
          onSaved={() => undefined}
          onCloseAutoFocus={(event) => {
            event.preventDefault();
            const target = credentialCreatedRef.current ? credentialRef.current : createCredentialRef.current;
            target?.focus();
          }}
        />
      ) : null}
      {discardDialog}
      {dirty ? <RouteLeaveBlocker /> : null}
    </>
  );
}

export type { PolicyDraft };
