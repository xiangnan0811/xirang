import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { ChevronDown, Clock3 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { Switch } from "@/components/ui/switch";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useDialogDraft } from "@/hooks/use-dialog-draft";
import { CronGenerator } from "@/components/cron-generator";
import { BandwidthScheduleEditor } from "@/components/bandwidth-schedule-editor";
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

function toBoundedInt(value: string, fallback: number, min: number, max: number): number {
  const parsed = Number.parseInt(value, 10);
  if (!Number.isFinite(parsed)) {
    return fallback;
  }
  return Math.min(max, Math.max(min, parsed));
}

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
  onSave,
  nodes = [],
  onCloseAutoFocus,
  returnTask,
  verification,
  writeBlocked = false,
}: PolicyEditorDialogProps) {
  const { t } = useTranslation();
  const { token } = useAuth();
  const [draft, setDraft] = useDialogDraft<PolicyDraft, PolicyRecord>(open, emptyDraft, editingPolicy, toDraft);
  const [saving, setSaving] = useState(false);
  const savingRef = useRef(false);
  const [cronBuilderValid, setCronBuilderValid] = useState(true);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [retentionOpen, setRetentionOpen] = useState(false);
  const [drillOpen, setDrillOpen] = useState(false);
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
  const credentialRef = useRef<HTMLSelectElement>(null);
  const removePreHookRef = useRef<HTMLButtonElement>(null);

  if (owner.open !== open || owner.token !== token) {
    setOwner({ open, token });
    setProfiles([]);
    setCredentials([]);
    setEscalationPolicies([]);
    setInventory(initial());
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
  const scopeOptions: { value: DatabaseBackupScope | undefined; key: string }[] = [
    ...(canKeepScope ? [{ value: undefined, key: "keep" }] : []),
    { value: "database_only", key: "databaseOnly" },
    { value: "database_and_files", key: "databaseAndFiles" },
  ];

  const credentialMissing = Boolean(draft.appProfile) && draft.appCredentialId == null;
  const sourceMissing = !databaseOnly && !draft.sourcePath.trim();
  const preHookConflict = builtinExport && hasPreHook;

  const handleOpenChange = (next: boolean) => {
    if (!next) setShowErrors(false);
    onOpenChange(next);
  };

  const handleProfileChange = (profileId: string) => {
    setDraft((prev) => {
      if (profileId === prev.appProfile) return prev;
      let backupScope: PolicyDraft["backupScope"] = "";
      if (profileId) {
        if (prev.appProfile) backupScope = prev.backupScope;
        // 已有文件策略加上数据库时继续备份原目录，不静默丢掉文件。
        else backupScope = scopeFixed || (prev.id && prev.sourcePath.trim()) ? "database_and_files" : "database_only";
      }
      return { ...prev, appProfile: profileId, appCredentialId: null, backupScope };
    });
  };

  const handleSave = async () => {
    if (!cronBuilderValid || savingRef.current || writeBlocked) return;
    if (credentialMissing || preHookConflict || sourceMissing) {
      setShowErrors(true);
      if (credentialMissing) credentialRef.current?.focus();
      else if (preHookConflict) removePreHookRef.current?.focus();
      else sourceRef.current?.focus();
      return;
    }
    setShowErrors(false);
    savingRef.current = true;
    setSaving(true);
    try {
      await onSave(draft);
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

  const selectedProfileMeta = profiles.find((p) => p.id === draft.appProfile);
  const filteredCredentials = credentials.filter(
    (c) => !draft.appProfile ? false : c.type === selectedProfileMeta?.credentialType
  );

  return (
    <FormDialog
      open={open}
      onOpenChange={handleOpenChange}
      onCloseAutoFocus={onCloseAutoFocus}
      icon={<Clock3 className="size-5 text-primary" />}
      title={isEditing ? t('policyEditor.titleEdit', { name: draft.name }) : t('policyEditor.titleCreate')}
      description={isEditing
        ? t('policyEditor.descEdit', { name: draft.name })
        : t('policyEditor.descCreate')}
      saving={saving}
      lockWhileSaving
      extraFooter={verification}
      submitDisabled={writeBlocked}
      onSubmit={handleSave}
      submitLabel={isEditing ? t('policyEditor.submitEdit') : t('policyEditor.submitCreate')}
    >
      <fieldset disabled={saving} className="relative min-w-0 space-y-3">
      <div>
        <label htmlFor="policy-edit-name" className="mb-1 block text-sm font-medium">{t('policyEditor.policyName')}</label>
        <Input id="policy-edit-name" placeholder={t('policyEditor.policyNamePlaceholder')}
          value={draft.name}
          onChange={(event) =>
            setDraft((prev) => ({ ...prev, name: event.target.value }))
          }
        />
      </div>

      <div>
        <label htmlFor="policy-edit-cron" className="mb-1 block text-sm font-medium">
          {t('policyEditor.cronExpression')}
        </label>
        <CronGenerator
          consumer="policy"
          id="policy-edit-cron"
          value={draft.cron}
          onChange={(val) => setDraft((prev) => ({ ...prev, cron: val }))}
          onBuilderValidityChange={setCronBuilderValid}
          busy={saving}
        />
      </div>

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

      {/* 应用感知备份：先决定备份什么，再决定是否需要源路径 */}
      {inventoryMessage("profiles")}
      {!draft.appProfile ? inventoryMessage("credentials") : null}
      {inventory.profiles === "ready" && profiles.length === 0 && !draft.appProfile ? (
        <p className="text-xs text-muted-foreground">{t("policyRecovery.profilesEmpty")}</p>
      ) : null}
      {(profiles.length > 0 || draft.appProfile) && (
        <div className="rounded-md border border-border/60 p-3 space-y-3">
          <div className="text-sm font-medium">{t('policyEditor.appAwareBackup')}</div>

          <div>
            <label htmlFor="policy-edit-app-profile" className="mb-1 block text-sm font-medium">
              {t('policyEditor.selectProfile')}
            </label>
            <Select
              id="policy-edit-app-profile"
              value={draft.appProfile ?? ""}
              disabled={legacyLocked || inventory.profiles !== "ready"}
              onChange={(e) => handleProfileChange(e.target.value)}
            >
              <option value="" disabled={scopeFixed && storedDatabaseOnly}>{t('policyEditor.appProfileNone')}</option>
              {draft.appProfile && !selectedProfileMeta ? (
                <option value={draft.appProfile}>{draft.appProfile}</option>
              ) : null}
              {profiles.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </Select>
          </div>

          {selectedProfileMeta && (
            <p className="text-xs text-muted-foreground">{selectedProfileMeta.description}</p>
          )}

          {draft.appProfile && (
            <>
              <div>
                <label htmlFor="policy-edit-app-credential" className="mb-1 block text-sm font-medium">
                  {t('policyEditor.selectCredential')}
                </label>
                {inventoryMessage("credentials")}
                <Select
                  ref={credentialRef}
                  id="policy-edit-app-credential"
                  disabled={inventory.credentials !== "ready" || inventory.profiles !== "ready"}
                  value={draft.appCredentialId == null ? "" : String(draft.appCredentialId)}
                  aria-invalid={showErrors && credentialMissing}
                  aria-describedby={showErrors && credentialMissing ? `${fieldId}-credential-error` : undefined}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      appCredentialId: e.target.value === "" ? null : Number(e.target.value),
                    }))
                  }
                >
                  <option value="">{t('policyEditor.appCredentialNone')}</option>
                  {draft.appCredentialId != null && !filteredCredentials.some((c) => c.id === draft.appCredentialId) ? (
                    <option value={String(draft.appCredentialId)}>
                      {t('policyEditor.appCredentialCurrent', { id: draft.appCredentialId })}
                    </option>
                  ) : null}
                  {filteredCredentials.map((c) => (
                    <option key={c.id} value={String(c.id)}>
                      {c.name} ({c.type})
                    </option>
                  ))}
                </Select>
                {inventory.credentials === "ready" && inventory.profiles === "ready" && filteredCredentials.length === 0 ? (
                  <p className="mt-1 text-xs text-muted-foreground">{t("policyRecovery.credentialsEmpty")}</p>
                ) : null}
                <p className="mt-1 text-xs text-muted-foreground">{t("policyRecovery.credentialExpiry")}</p>
                {!saving && draft.appCredentialId != null && Number.isSafeInteger(draft.appCredentialId) && draft.appCredentialId > 0 ? (
                  <a href={`/app/credentials?credentialId=${draft.appCredentialId}${returnTask && Number.isSafeInteger(returnTask) && returnTask > 0 ? `&returnTask=${returnTask}` : ""}`} className="text-xs font-medium text-primary underline underline-offset-2">
                    {t("policyRecovery.manageCredential")}
                  </a>
                ) : null}
                {showErrors && credentialMissing ? (
                  <p id={`${fieldId}-credential-error`} className="mt-1 text-xs text-[hsl(var(--destructive-text))]">
                    {t('policyEditor.credentialRequired')}
                  </p>
                ) : null}
              </div>

              {!legacyLocked ? (
                <fieldset
                  className="grid min-w-0 gap-2"
                  aria-describedby={scopeFixed ? `${fieldId}-scope-fixed` : undefined}
                >
                  <legend className="mb-1 text-sm font-medium">{t('policyEditor.scope.legend')}</legend>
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
                        className="mt-0.5 shrink-0"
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
                      {t(storedDatabaseOnly
                        ? 'policyEditor.scope.fixedDatabaseOnly'
                        : 'policyEditor.scope.fixedFiles')}
                    </p>
                  ) : null}
                </fieldset>
              ) : null}

              {droppedSource ? (
                <InlineAlert tone="warning">
                  <span className="[overflow-wrap:anywhere]">
                    {t('policyEditor.scope.filesDropped', { path: droppedSource })}
                  </span>
                </InlineAlert>
              ) : null}

              {hasPreHook ? (
                <InlineAlert tone="warning" title={t('policyEditor.preHookOverride.title')}>
                  <p>
                    {t(preHookConflict
                      ? 'policyEditor.preHookOverride.conflict'
                      : 'policyEditor.preHookOverride.existing')}
                  </p>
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
                      {t('policyEditor.preHookOverride.remove')}
                    </Button>
                  ) : null}
                </InlineAlert>
              ) : null}

              <ul className="list-disc space-y-1 pl-4 text-xs text-muted-foreground">
                <li>{t('policyEditor.scope.singleCopy')}</li>
                {databaseOnly ? <li>{t('policyEditor.scope.noVersioning')}</li> : null}
                <li>{t('policyEditor.scope.ownership')}</li>
                <li>{t('policyEditor.appAwareHint')}</li>
              </ul>
            </>
          )}
        </div>
      )}

      {!databaseOnly ? (
        <div>
          <label htmlFor="policy-edit-source" className="mb-1 block text-sm font-medium">
            {t(builtinExport ? 'policyEditor.scope.directory' : 'policyEditor.sourcePath')}
          </label>
          <Input
            ref={sourceRef}
            id="policy-edit-source"
            placeholder={t('policyEditor.sourcePathPlaceholder')}
            value={draft.sourcePath}
            readOnly={legacyLocked}
            aria-invalid={showErrors && sourceMissing}
            aria-describedby={[
              builtinExport ? `${fieldId}-source-hint` : "",
              showErrors && sourceMissing ? `${fieldId}-source-error` : "",
            ].filter(Boolean).join(" ") || undefined}
            onChange={(event) =>
              setDraft((prev) => ({
                ...prev,
                sourcePath: event.target.value,
              }))
            }
          />
          {builtinExport ? (
            <p id={`${fieldId}-source-hint`} className="mt-1 text-xs text-muted-foreground">
              {t('policyEditor.scope.directoryHint')}
            </p>
          ) : null}
          {showErrors && sourceMissing ? (
            <p id={`${fieldId}-source-error`} className="mt-1 text-xs text-[hsl(var(--destructive-text))]">
              {t('policyEditor.sourceRequired')}
            </p>
          ) : null}
        </div>
      ) : null}

      <div className="grid gap-3 md:grid-cols-2">
        <div>
          <label htmlFor="policy-edit-threshold" className="mb-1 block text-sm font-medium">
            {t('policyEditor.failureThreshold')}
          </label>
          <Input
            id="policy-edit-threshold"
            type="number"
            min={1}
            max={10}
            value={draft.criticalThreshold}
            onChange={(event) =>
              setDraft((prev) => ({
                ...prev,
                criticalThreshold: toBoundedInt(event.target.value, 2, 1, 10),
              }))
            }
          />
        </div>
        <div>
          <div id="policy-status-label" className="mb-1 text-sm font-medium">{t('policyEditor.policyStatus')}</div>
          <div className="glass-panel flex h-10 items-center gap-2 px-3 text-sm">
            <Switch
              aria-labelledby="policy-status-label"
              checked={draft.enabled}
              onCheckedChange={(checked) =>
                setDraft((prev) => ({ ...prev, enabled: checked }))
              }
            />
            <span className="text-muted-foreground">{draft.enabled ? t('common.enabled') : t('common.disabled')}</span>
          </div>
        </div>
      </div>

      {/* 关联节点 */}
      {nodes.length > 0 ? (
        <div>
          <div className="mb-1 text-sm font-medium">
            {t('policyEditor.relatedNodes')}
            {draft.nodeIds.length > 0 ? (
              <span className="ml-1 text-xs text-muted-foreground">
                {t('policyEditor.relatedNodesSelected', { count: draft.nodeIds.length })}
              </span>
            ) : null}
          </div>
          <div className="glass-panel max-h-40 overflow-y-auto rounded-md border border-border/60 p-2">
            <div className="flex flex-col gap-1.5">
              {nodes.map((node) => {
                const checked = draft.nodeIds.includes(node.id);
                return (
                  <label
                    key={node.id}
                    className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-sm transition-colors hover:bg-accent/40"
                  >
                    <input
                      type="checkbox"
                      className="size-4 shrink-0"
                      checked={checked}
                      onChange={(event) => handleNodeToggle(node.id, event.target.checked)}
                      aria-label={t('policyEditor.selectNode', { name: node.name })}
                    />
                    <span className="truncate">{node.name}</span>
                    <span className="ml-auto shrink-0 text-xs text-muted-foreground">{node.host}</span>
                  </label>
                );
              })}
            </div>
          </div>
        </div>
      ) : null}
      {isEditing || draft.nodeIds.length > 0 ? (
        <p className="text-xs text-muted-foreground">{t(targetGuidanceKey)}</p>
      ) : null}

      {/* 校验配置 */}
      <div className="grid gap-3 md:grid-cols-2">
        <div>
          <div id="policy-verify-label" className="mb-1 text-sm font-medium">{t('policyEditor.backupVerify')}</div>
          <div className="glass-panel flex h-10 items-center gap-2 px-3 text-sm">
            <Switch
              aria-labelledby="policy-verify-label"
              checked={draft.verifyEnabled}
              onCheckedChange={(checked) =>
                setDraft((prev) => ({ ...prev, verifyEnabled: checked }))
              }
            />
            <span className="text-muted-foreground">{draft.verifyEnabled ? t('common.enabled') : t('common.disabled')}</span>
          </div>
        </div>
        {draft.verifyEnabled ? (
          <div>
            <label htmlFor="policy-edit-sample-rate" className="mb-1 block text-sm font-medium">
              {t('policyEditor.sampleRate')}
            </label>
            <Input
              id="policy-edit-sample-rate"
              type="number"
              min={1}
              max={100}
              value={draft.verifySampleRate}
              onChange={(event) =>
                setDraft((prev) => ({
                  ...prev,
                  verifySampleRate: toBoundedInt(event.target.value, 10, 1, 100),
                }))
              }
            />
          </div>
        ) : null}
      </div>

      {/* 升级策略 */}
      <div>
        <label htmlFor="policy-edit-escalation" className="mb-1 block text-sm font-medium">
          {t("escalation.tabTitle")}
        </label>
        {inventoryMessage("escalations")}
        <Select
          id="policy-edit-escalation"
          disabled={inventory.escalations !== "ready"}
          value={draft.escalationPolicyId == null ? "" : String(draft.escalationPolicyId)}
          onChange={(e) =>
            setDraft((prev) => ({
              ...prev,
              escalationPolicyId: e.target.value === "" ? null : Number(e.target.value),
            }))
          }
        >
          <option value="">{t("policyRecovery.escalationNone")}</option>
          {draft.escalationPolicyId != null && !escalationPolicies.some((p) => p.id === draft.escalationPolicyId) ? (
            <option value={String(draft.escalationPolicyId)}>{t("policyRecovery.currentEscalation", { id: draft.escalationPolicyId })}</option>
          ) : null}
          {escalationPolicies.map((p) => (
            <option key={p.id} value={String(p.id)}>
              {p.name}
            </option>
          ))}
        </Select>
        {inventory.escalations === "ready" && escalationPolicies.length === 0 ? (
          <p className="mt-1 text-xs text-muted-foreground">{t("policyRecovery.escalationsEmpty")}</p>
        ) : null}
      </div>

      {/* 保留策略与 SLA 目标 */}
      <div className="rounded-md border border-border/60">
        <button
          type="button"
          className="flex w-full items-center justify-between px-3 py-2 text-sm font-medium hover:bg-muted/40 transition-colors"
          onClick={() => setRetentionOpen(!retentionOpen)}
          aria-expanded={retentionOpen}
        >
          {t('policyEditor.retentionTitle')}
          <ChevronDown className={`size-4 text-muted-foreground transition-transform ${retentionOpen ? "rotate-180" : ""}`} />
        </button>

        {retentionOpen && (
          <div className="space-y-3 border-t border-border/40 px-3 py-3 animate-in slide-in-from-top-1 fade-in duration-150">
            {/* 保留模式切换 */}
            <div>
              <div className="mb-1 text-sm font-medium">{t('policyEditor.retentionMode')}</div>
              <div className="flex gap-3">
                <label className="flex items-center gap-2 text-sm cursor-pointer">
                  <input
                    type="radio"
                    name="retentionMode"
                    value="simple"
                    checked={draft.retentionMode === "simple"}
                    onChange={() =>
                      setDraft((prev) => ({ ...prev, retentionMode: "simple" }))
                    }
                  />
                  {t('policyEditor.retentionSimple')}
                </label>
                <label className="flex items-center gap-2 text-sm cursor-pointer">
                  <input
                    type="radio"
                    name="retentionMode"
                    value="gfs"
                    checked={draft.retentionMode === "gfs"}
                    onChange={() =>
                      setDraft((prev) => ({ ...prev, retentionMode: "gfs" }))
                    }
                  />
                  {t('policyEditor.retentionGFS')}
                </label>
              </div>
              {draft.retentionMode === "gfs" && (
                <p className="mt-1 text-xs text-muted-foreground">{t('policyEditor.retentionGFSHint')}</p>
              )}
            </div>

            {/* Simple 模式：retentionDays */}
            {draft.retentionMode === "simple" && (
              <div>
                <label htmlFor="policy-edit-retention-days" className="mb-1 block text-sm font-medium">
                  {t('policyEditor.retentionDays')}
                </label>
                <Input
                  id="policy-edit-retention-days"
                  type="number"
                  min={1}
                  max={3650}
                  value={draft.retentionDays ?? 7}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      retentionDays: toBoundedInt(e.target.value, 7, 1, 3650),
                    }))
                  }
                />
                <p className="mt-1 text-xs text-muted-foreground">
                  {t('policyEditor.retentionDaysHint', { days: draft.retentionDays ?? 7 })}
                </p>
              </div>
            )}

            {/* GFS 模式：keepDaily/weekly/monthly/yearly */}
            {draft.retentionMode === "gfs" && (
              <>
                <div className="grid gap-3 md:grid-cols-2">
                  <div>
                    <label htmlFor="policy-edit-keep-daily" className="mb-1 block text-sm font-medium">
                      {t('policyEditor.keepDaily')}
                    </label>
                    <Input
                      id="policy-edit-keep-daily"
                      type="number"
                      min={0}
                      max={365}
                      value={draft.keepDaily ?? 0}
                      onChange={(e) =>
                        setDraft((prev) => ({
                          ...prev,
                          keepDaily: toBoundedInt(e.target.value, 0, 0, 365),
                        }))
                      }
                    />
                  </div>
                  <div>
                    <label htmlFor="policy-edit-keep-weekly" className="mb-1 block text-sm font-medium">
                      {t('policyEditor.keepWeekly')}
                    </label>
                    <Input
                      id="policy-edit-keep-weekly"
                      type="number"
                      min={0}
                      max={104}
                      value={draft.keepWeekly ?? 0}
                      onChange={(e) =>
                        setDraft((prev) => ({
                          ...prev,
                          keepWeekly: toBoundedInt(e.target.value, 0, 0, 104),
                        }))
                      }
                    />
                  </div>
                </div>
                <div className="grid gap-3 md:grid-cols-2">
                  <div>
                    <label htmlFor="policy-edit-keep-monthly" className="mb-1 block text-sm font-medium">
                      {t('policyEditor.keepMonthly')}
                    </label>
                    <Input
                      id="policy-edit-keep-monthly"
                      type="number"
                      min={0}
                      max={120}
                      value={draft.keepMonthly ?? 0}
                      onChange={(e) =>
                        setDraft((prev) => ({
                          ...prev,
                          keepMonthly: toBoundedInt(e.target.value, 0, 0, 120),
                        }))
                      }
                    />
                  </div>
                  <div>
                    <label htmlFor="policy-edit-keep-yearly" className="mb-1 block text-sm font-medium">
                      {t('policyEditor.keepYearly')}
                    </label>
                    <Input
                      id="policy-edit-keep-yearly"
                      type="number"
                      min={0}
                      max={30}
                      value={draft.keepYearly ?? 0}
                      onChange={(e) =>
                        setDraft((prev) => ({
                          ...prev,
                          keepYearly: toBoundedInt(e.target.value, 0, 0, 30),
                        }))
                      }
                    />
                  </div>
                </div>
              </>
            )}

            {/* RPO/RTO 目标 */}
            <div className="border-t border-border/20 pt-3">
              <div className="mb-2 text-sm font-medium">{t('policyEditor.slaTargets')}</div>
              <div className="grid gap-3 md:grid-cols-2">
                <div>
                  <label htmlFor="policy-edit-rpo-minutes" className="mb-1 block text-sm font-medium">
                    {t('policyEditor.rpoTarget')}
                  </label>
                  <Input
                    id="policy-edit-rpo-minutes"
                    type="number"
                    min={0}
                    max={10080}
                    value={draft.rpoMinutes ?? 0}
                    onChange={(e) =>
                      setDraft((prev) => ({
                        ...prev,
                        rpoMinutes: toBoundedInt(e.target.value, 0, 0, 10080),
                      }))
                    }
                  />
                </div>
                <div>
                  <label htmlFor="policy-edit-rto-minutes" className="mb-1 block text-sm font-medium">
                    {t('policyEditor.rtoTarget')}
                  </label>
                  <Input
                    id="policy-edit-rto-minutes"
                    type="number"
                    min={0}
                    max={10080}
                    value={draft.rtoMinutes ?? 0}
                    onChange={(e) =>
                      setDraft((prev) => ({
                        ...prev,
                        rtoMinutes: toBoundedInt(e.target.value, 0, 0, 10080),
                      }))
                    }
                  />
                </div>
              </div>
              <p className="mt-1 text-xs text-muted-foreground">{t('policyEditor.slaTargetsHint')}</p>
            </div>
          </div>
        )}
      </div>

      {/* 高级设置 */}
      <div className="rounded-md border border-border/60">
        <button
          type="button"
          className="flex w-full items-center justify-between px-3 py-2 text-sm font-medium hover:bg-muted/40 transition-colors"
          onClick={() => setAdvancedOpen(!advancedOpen)}
          aria-expanded={advancedOpen}
        >
          {t('policyEditor.advancedSettings')}
          <ChevronDown className={`size-4 text-muted-foreground transition-transform ${advancedOpen ? "rotate-180" : ""}`} />
        </button>

        {advancedOpen && (
          <div className="space-y-3 border-t border-border/40 px-3 py-3 animate-in slide-in-from-top-1 fade-in duration-150">
            <div>
              <label htmlFor="policy-edit-pre-hook" className="mb-1 block text-sm font-medium">
                {t('policyEditor.preHook')}
              </label>
              <Textarea
                id="policy-edit-pre-hook"
                className="min-h-16 text-xs font-mono"
                placeholder={builtinExport ? undefined : t('policyEditor.preHookPlaceholder')}
                value={draft.preHook ?? ""}
                readOnly={builtinExport}
                aria-describedby={builtinExport ? `${fieldId}-pre-hook-hint` : undefined}
                onChange={(e) =>
                  setDraft((prev) => ({ ...prev, preHook: e.target.value }))
                }
              />
              {builtinExport ? (
                <p id={`${fieldId}-pre-hook-hint`} className="mt-1 text-xs text-muted-foreground">
                  {t('policyEditor.preHookBuiltinHint')}
                </p>
              ) : null}
            </div>

            <div>
              <label htmlFor="policy-edit-post-hook" className="mb-1 block text-sm font-medium">
                {t('policyEditor.postHook')}
              </label>
              <Textarea
                id="policy-edit-post-hook"
                className="min-h-16 text-xs font-mono"
                placeholder={t('policyEditor.postHookPlaceholder')}
                value={draft.postHook ?? ""}
                aria-describedby={builtinExport ? `${fieldId}-post-hook-hint` : undefined}
                onChange={(e) =>
                  setDraft((prev) => ({ ...prev, postHook: e.target.value }))
                }
              />
              {builtinExport ? (
                <p id={`${fieldId}-post-hook-hint`} className="mt-1 text-xs text-muted-foreground">
                  {t('policyEditor.postHookBuiltinHint')}
                </p>
              ) : null}
            </div>

            <div>
              <label htmlFor="policy-edit-hook-timeout" className="mb-1 block text-sm font-medium">
                {t('policyEditor.hookTimeout')}
              </label>
              <Input
                id="policy-edit-hook-timeout"
                type="number"
                min={1}
                max={3600}
                value={draft.hookTimeoutSeconds ?? 300}
                onChange={(e) =>
                  setDraft((prev) => ({
                    ...prev,
                    hookTimeoutSeconds: toBoundedInt(e.target.value, 300, 1, 3600),
                  }))
                }
              />
            </div>

            <div className="grid gap-3 md:grid-cols-2">
              <div>
                <label htmlFor="policy-edit-max-retries" className="mb-1 block text-sm font-medium">
                  {t('policyEditor.maxRetries')}
                </label>
                <Input
                  id="policy-edit-max-retries"
                  type="number"
                  min={0}
                  max={10}
                  value={draft.maxRetries ?? 2}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      maxRetries: toBoundedInt(e.target.value, 2, 0, 10),
                    }))
                  }
                />
              </div>
              <div>
                <label htmlFor="policy-edit-retry-base" className="mb-1 block text-sm font-medium">
                  {t('policyEditor.retryBaseSeconds')}
                </label>
                <Input
                  id="policy-edit-retry-base"
                  type="number"
                  min={10}
                  max={3600}
                  value={draft.retryBaseSeconds ?? 30}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      retryBaseSeconds: toBoundedInt(e.target.value, 30, 10, 3600),
                    }))
                  }
                />
              </div>
            </div>

            {(draft.maxRetries ?? 0) > 0 && (
              <p className="text-xs text-muted-foreground">
                {t('policyEditor.retryPreview')}
                {Array.from({ length: draft.maxRetries ?? 0 }, (_, i) => {
                  const delay = (draft.retryBaseSeconds ?? 30) * Math.pow(2, i);
                  return delay >= 60 ? `${(delay / 60).toFixed(1)}m` : `${delay}s`;
                }).join(" → ")}
              </p>
            )}

            <BandwidthScheduleEditor
              value={draft.bandwidthSchedule ?? ""}
              onChange={(val) =>
                setDraft((prev) => ({ ...prev, bandwidthSchedule: val }))
              }
            />
          </div>
        )}
      </div>

      {/* 恢复演练 */}
      <div className="rounded-md border border-border/60">
        <button
          type="button"
          className="flex w-full items-center justify-between px-3 py-2 text-sm font-medium hover:bg-muted/40 transition-colors"
          onClick={() => setDrillOpen(!drillOpen)}
          aria-expanded={drillOpen}
        >
          {t('policyEditor.drill.title')}
          <ChevronDown className={`size-4 text-muted-foreground transition-transform ${drillOpen ? "rotate-180" : ""}`} />
        </button>

        {drillOpen && (
          <div className="space-y-3 border-t border-border/40 px-3 py-3 animate-in slide-in-from-top-1 fade-in duration-150">
            <InlineAlert tone="warning" title={t("policyEditor.drill.unavailableTitle")}>
              {t("policyEditor.drill.unavailableDesc")}
            </InlineAlert>
          </div>
        )}
      </div>
      </fieldset>
    </FormDialog>
  );
}

export type { PolicyDraft };
