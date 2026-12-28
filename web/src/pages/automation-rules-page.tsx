import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Pencil, Trash2, Zap } from "lucide-react";
import { Navigate } from "react-router-dom";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Badge } from "@/components/ui/badge";
import { Switch } from "@/components/ui/switch";
import {
  dialogOpenerFromTarget,
  restoreConnectedDialogOpener,
} from "@/components/ui/dialog-opener";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { PageHero } from "@/components/ui/page-hero";
import { LoadingState } from "@/components/ui/loading-state";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { toast } from "@/components/ui/toast-sonner";
import { AccessDeniedRedirect } from "@/components/access-denied-navigation";
import { useAuth } from "@/context/auth-context.hooks";
import { useReadScope } from "@/hooks/use-read-scope";
import { useConfirm } from "@/hooks/use-confirm";
import { createAutomationRulesApi } from "@/lib/api/automation-rules";
import { ApiError, getAuthIdentitySnapshot, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import type { AutomationRule, AutomationRuleInput } from "@/types/domain";
import { AutomationRuleHistory } from "./automation-rules-page.history";

const EVENT_TYPES = [
  "anomaly_detected",
  "backup_failed",
  "backup_succeeded",
  "drill_failed",
] as const;

const ACTION_TYPES = [
  "pause_policy",
  "disable_policy",
  "trigger_task",
  "send_notification",
] as const;

/** Filter field labels available for each event type. */
const FILTER_KEYS_BY_EVENT: Record<string, string[]> = {
  anomaly_detected: ["detector", "metric", "severity"],
  backup_failed: ["policy_id", "node_id", "executor_type"],
  backup_succeeded: ["policy_id", "node_id", "executor_type"],
  drill_failed: ["policy_id"],
};

/** Config field labels available for each action type. */
const CONFIG_KEYS_BY_ACTION: Record<string, string[]> = {
  pause_policy: ["policy_id"],
  disable_policy: ["policy_id"],
  trigger_task: ["task_id"],
  send_notification: ["message"],
};

/** Key-value pair helper for filter / config editors. */
type KV = { key: string; value: string };

function kvToRecord(kvs: KV[]): Record<string, string> {
  const rec: Record<string, string> = {};
  for (const kv of kvs) {
    if (kv.key.trim()) {
      rec[kv.key.trim()] = kv.value;
    }
  }
  return rec;
}

function recordToKV(rec: Record<string, string> | undefined): KV[] {
  if (!rec) return [];
  return Object.entries(rec).map(([key, value]) => ({ key, value }));
}

export function AutomationRulesPage() {
  const { token, role, authTransitioning } = useAuth();
  const scope = useReadScope(token);
  if (authTransitioning || scope.transitioning) return null;
  if (role !== "admin" || !token) {
    if (token && (role === "operator" || role === "viewer")) return <AccessDeniedRedirect sourcePath="/app/automation-rules" />;
    return <Navigate to="/app/overview" replace />;
  }
  return <AutomationRulesPageContent key={scope.key} />;
}

function AutomationRulesPageContent() {
  const { t } = useTranslation();
  const { token } = useAuth();
  const { confirm, dialog } = useConfirm();

  const [ruleState, setRuleState] = useState<
    { status: "loading" } | { status: "error"; cause: "load" | "write" } | { status: "ready"; rules: AutomationRule[] }
  >({ status: "loading" });
  const rules = ruleState.status === "ready" ? ruleState.rules : [];
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  const mountedRef = useRef(false);
  const sessionRef = useRef(0);
  useLayoutEffect(() => {
    mountedRef.current = true;
    sessionRef.current = getAuthSessionGeneration();
    return () => { mountedRef.current = false; };
  }, []);
  const isCurrent = useCallback(() => {
    const identity = getAuthIdentitySnapshot();
    return mountedRef.current && identity.token === token && identity.role === "admin"
      && sessionRef.current === getAuthSessionGeneration() && !isAuthTransitionActive();
  }, [token]);

  const [editorOpen, setEditorOpen] = useState(false);
  const [editingRule, setEditingRule] = useState<AutomationRule | null>(null);
  const editorOpenerRef = useRef<HTMLElement | null>(null);
  const editorOnCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restoreConnectedDialogOpener(event, editorOpenerRef.current);
  };
  const [saving, setSaving] = useState(false);
  const [retainedDraft, setRetainedDraft] = useState(false);
  const [draftUnconfirmed, setDraftUnconfirmed] = useState(false);
  const [submitError, setSubmitError] = useState<"validation" | "duplicate" | null>(null);
  const [switchingDraft, setSwitchingDraft] = useState(false);
  const switchingDraftRef = useRef(false);

  // Form state
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [eventType, setEventType] = useState("");
  const [actionType, setActionType] = useState("");
  const [filters, setFilters] = useState<KV[]>([]);
  const [configs, setConfigs] = useState<KV[]>([]);
  const [enabled, setEnabled] = useState(true);

  const isEditing = Boolean(editingRule);
  const editingTargetMissing = ruleState.status === "ready" && editingRule !== null
    && !ruleState.rules.some((rule) => rule.id === editingRule.id);

  const [requestVersion, setRequestVersion] = useState(0);
  const fetchRules = useCallback(() => {
    if (!token) return;
    setRuleState({ status: "loading" });
    setRequestVersion((version) => version + 1);
  }, [token]);

  useEffect(() => {
    if (!token) return;
    const controller = new AbortController();
    createAutomationRulesApi().list(token, { signal: controller.signal })
      .then((data) => {
        if (!controller.signal.aborted && isCurrent()) setRuleState({ status: "ready", rules: data });
      })
      .catch(() => {
        if (!controller.signal.aborted && isCurrent()) setRuleState({ status: "error", cause: "load" });
      });
    return () => controller.abort();
  }, [token, requestVersion, isCurrent]);

  const resetForm = (editingRule: AutomationRule | null) => {
    if (editingRule) {
      setName(editingRule.name);
      setDescription(editingRule.description ?? "");
      setEventType(editingRule.eventType);
      setActionType(editingRule.actionType);
      setFilters(recordToKV(editingRule.eventFilter));
      setConfigs(recordToKV(editingRule.actionConfig));
      setEnabled(editingRule.enabled);
    } else {
      setName("");
      setDescription("");
      setEventType("");
      setActionType("");
      setFilters([]);
      setConfigs([]);
      setEnabled(true);
    }
  };

  const availableFilterKeys = useMemo(
    () => FILTER_KEYS_BY_EVENT[eventType] ?? [],
    [eventType],
  );

  const availableConfigKeys = useMemo(
    () => CONFIG_KEYS_BY_ACTION[actionType] ?? [],
    [actionType],
  );

  const openEditor = async (rule: AutomationRule | null, opener: EventTarget | null | undefined) => {
    if (switchingDraftRef.current || !isCurrent()) return;
    const sameDraft = retainedDraft && (rule === null ? editingRule === null : editingRule?.id === rule.id);
    if (retainedDraft && !sameDraft) {
      switchingDraftRef.current = true;
      setSwitchingDraft(true);
      try {
        const ok = await confirm({
          title: t("automation.confirmDiscardDraftTitle"),
          description: t("automation.confirmDiscardDraftDesc"),
        });
        if (!ok || !isCurrent()) return;
      } finally {
        switchingDraftRef.current = false;
        if (isCurrent()) setSwitchingDraft(false);
      }
    }
    if (!sameDraft) {
      resetForm(rule);
      setEditingRule(rule);
      setRetainedDraft(false);
      setDraftUnconfirmed(false);
      setSubmitError(null);
    }
    editorOpenerRef.current = dialogOpenerFromTarget(opener);
    setEditorOpen(true);
  };

  const openCreateDialog = (event: { currentTarget: EventTarget | null }) => {
    void openEditor(null, event.currentTarget);
  };

  const openEditDialog = (rule: AutomationRule, opener: EventTarget | null) => {
    void openEditor(rule, opener);
  };

  const beginWrite = () => {
    if (busyRef.current || ruleState.status !== "ready" || !isCurrent()) return false;
    busyRef.current = true;
    setBusy(true);
    return true;
  };
  const endWrite = () => {
    busyRef.current = false;
    if (isCurrent()) setBusy(false);
  };
  const writeFailed = () => {
    if (!isCurrent()) return;
    setRuleState({ status: "error", cause: "write" });
    toast.error(t("automation.writeUnconfirmed"));
  };

  const handleDelete = async (rule: AutomationRule) => {
    if (!token || !beginWrite()) return;
    try {
      const ok = await confirm({
        title: t("automation.confirmDeleteTitle"),
        description: t("automation.confirmDeleteDesc", { name: rule.name }),
      });
      if (!ok || !isCurrent()) return;
      await createAutomationRulesApi().delete(token, rule.id);
      if (!isCurrent()) return;
      toast.success(t("automation.deleted", { name: rule.name }));
      fetchRules();
    } catch {
      writeFailed();
    } finally {
      endWrite();
    }
  };

  const handleToggleEnabled = async (rule: AutomationRule) => {
    if (!token || !beginWrite()) return;
    try {
      const ok = await confirm({
        title: t(rule.enabled ? "automation.confirmDisableTitle" : "automation.confirmEnableTitle"),
        description: t(rule.enabled ? "automation.confirmDisableDesc" : "automation.confirmEnableDesc", { name: rule.name }),
      });
      if (!ok || !isCurrent()) return;
      await createAutomationRulesApi().update(token, rule.id, {
        name: rule.name,
        description: rule.description,
        eventType: rule.eventType,
        actionType: rule.actionType,
        eventFilter: rule.eventFilter,
        actionConfig: rule.actionConfig,
        enabled: !rule.enabled,
      });
      if (isCurrent()) fetchRules();
    } catch {
      writeFailed();
    } finally {
      endWrite();
    }
  };

  const handleSubmit = async () => {
    if (!token) return;
    if (!name.trim()) {
      toast.error(t("automation.validation.nameRequired"));
      return;
    }
    if (!eventType) {
      toast.error(t("automation.validation.eventTypeRequired"));
      return;
    }
    if (!actionType) {
      toast.error(t("automation.validation.actionTypeRequired"));
      return;
    }

    if (!beginWrite()) return;
    setSaving(true);
    setSubmitError(null);
    const input: AutomationRuleInput = {
      name: name.trim(),
      description: description.trim() || undefined,
      eventType: eventType,
      actionType: actionType,
      eventFilter: kvToRecord(filters),
      actionConfig: kvToRecord(configs),
      enabled,
    };

    try {
      const ok = await confirm({
        title: t("automation.confirmSaveTitle"),
        description: t(enabled ? "automation.confirmSaveEnabledDesc" : "automation.confirmSaveDisabledDesc", { name: input.name }),
      });
      if (!ok || !isCurrent()) return;
      const api = createAutomationRulesApi();
      if (isEditing && editingRule) {
        await api.update(token, editingRule.id, input);
      } else {
        await api.create(token, input);
      }
      if (!isCurrent()) return;
      toast.success(t(isEditing ? "automation.updated" : "automation.created"));
      fetchRules();
      setRetainedDraft(false);
      setDraftUnconfirmed(false);
      setEditorOpen(false);
    } catch (error) {
      if (!isCurrent()) return;
      setRetainedDraft(true);
      if (error instanceof ApiError && (error.httpStatus === 400 || error.httpStatus === 409)) {
        setDraftUnconfirmed(false);
        setSubmitError(error.httpStatus === 409 ? "duplicate" : "validation");
      } else {
        setDraftUnconfirmed(true);
        writeFailed();
      }
    } finally {
      if (isCurrent()) setSaving(false);
      endWrite();
    }
  };

  const addFilter = () => setFilters((prev) => [...prev, { key: "", value: "" }]);
  const addConfig = () => setConfigs((prev) => [...prev, { key: "", value: "" }]);

  const updateFilter = (idx: number, field: "key" | "value", val: string) => {
    setFilters((prev) => {
      const next = [...prev];
      next[idx] = { ...next[idx], [field]: val };
      return next;
    });
  };

  const removeFilter = (idx: number) =>
    setFilters((prev) => prev.filter((_, i) => i !== idx));

  const updateConfig = (idx: number, field: "key" | "value", val: string) => {
    setConfigs((prev) => {
      const next = [...prev];
      next[idx] = { ...next[idx], [field]: val };
      return next;
    });
  };

  const removeConfig = (idx: number) =>
    setConfigs((prev) => prev.filter((_, i) => i !== idx));

  // Display helpers
  const eventTypeLabel = (type: string) =>
    t(`automation.eventTypes.${type}`, type);
  const actionTypeLabel = (type: string) =>
    t(`automation.actionTypes.${type}`, type);
  const filterFieldLabel = (key: string) =>
    t(`automation.filterFields.${key}`, { defaultValue: key });
  const configFieldLabel = (key: string) =>
    t(`automation.configFields.${key}`, { defaultValue: key });

  const renderFilterSummary = (rule: AutomationRule) => {
    const entries = Object.entries(rule.eventFilter ?? {});
    if (entries.length === 0) return <span className="text-muted-foreground">—</span>;
    return entries.map(([k, v]) => (
      <Badge key={k} tone="neutral" className="mr-1">
        {filterFieldLabel(k)}: {v}
      </Badge>
    ));
  };

  const renderConfigSummary = (rule: AutomationRule) => {
    const entries = Object.entries(rule.actionConfig ?? {});
    if (entries.length === 0) return <span className="text-muted-foreground">—</span>;
    return entries.map(([k, v]) => (
      <Badge key={k} tone="info" className="mr-1">
        {configFieldLabel(k)}: {v}
      </Badge>
    ));
  };

  return (
    <div className="animate-fade-in space-y-5">
      <PageHero
        title={t("automation.pageTitle")}
        subtitle={t("automation.pageDesc")}
        actions={
          <div className="flex gap-2">
            {retainedDraft && !editorOpen && (
              <Button variant="outline" disabled={switchingDraft} onClick={(event) => {
                editorOpenerRef.current = dialogOpenerFromTarget(event.currentTarget);
                setEditorOpen(true);
              }}>{t("automation.resumeDraft")}</Button>
            )}
            <Button onClick={openCreateDialog} disabled={ruleState.status !== "ready" || busy || switchingDraft}>
              <Zap className="mr-1.5 size-4" />
              {t("automation.createBtn")}
            </Button>
          </div>
        }
      />

      {/* ── Table ── */}
      <Card className="overflow-hidden rounded-lg border border-border bg-card">
        <CardContent className="p-0">
          {ruleState.status === "loading" ? (
            <LoadingState title={t("common.loading")} />
          ) : ruleState.status === "error" ? (
            <div className="space-y-3 p-4">
              <p role="alert" className="text-sm text-destructive">{t(ruleState.cause === "write" ? "automation.writeUnconfirmed" : "automation.loadFailed")}</p>
              <Button variant="outline" size="sm" onClick={fetchRules}>{t("common.retry")}</Button>
            </div>
          ) : rules.length === 0 ? (
            <div className="flex flex-col items-center justify-center py-16 text-muted-foreground">
              <Zap className="mb-3 size-10 opacity-30" />
              <p className="text-sm">{t("automation.empty")}</p>
              <Button
                variant="outline"
                size="sm"
                className="mt-3"
                onClick={openCreateDialog}
                disabled={busy || switchingDraft}
              >
                {t("automation.createBtn")}
              </Button>
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-sm">
                <thead>
                  <tr className="border-b border-border bg-muted/50">
                    <th className="px-4 py-3 text-left font-medium text-muted-foreground">
                      {t("automation.colName")}
                    </th>
                    <th className="px-4 py-3 text-left font-medium text-muted-foreground">
                      {t("automation.colEventType")}
                    </th>
                    <th className="hidden px-4 py-3 text-left font-medium text-muted-foreground md:table-cell">
                      {t("automation.eventFilter")}
                    </th>
                    <th className="px-4 py-3 text-left font-medium text-muted-foreground">
                      {t("automation.colActionType")}
                    </th>
                    <th className="hidden px-4 py-3 text-left font-medium text-muted-foreground md:table-cell">
                      {t("automation.actionConfig")}
                    </th>
                    <th className="px-4 py-3 text-center font-medium text-muted-foreground">
                      {t("automation.colEnabled")}
                    </th>
                    <th className="px-4 py-3 text-right font-medium text-muted-foreground">
                      {t("automation.colActions")}
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {rules.map((rule) => (
                    <tr
                      key={rule.id}
                      className="border-b border-border transition-colors hover:bg-muted/30"
                    >
                      <td className="px-4 py-3 font-medium">
                        <div>{rule.name}</div>
                        {rule.description && (
                          <div className="mt-0.5 text-xs text-muted-foreground">
                            {rule.description}
                          </div>
                        )}
                      </td>
                      <td className="px-4 py-3">
                        <Badge tone="warning">{eventTypeLabel(rule.eventType)}</Badge>
                      </td>
                      <td className="hidden px-4 py-3 md:table-cell">
                        {renderFilterSummary(rule)}
                      </td>
                      <td className="px-4 py-3">
                        <Badge tone="success">{actionTypeLabel(rule.actionType)}</Badge>
                      </td>
                      <td className="hidden px-4 py-3 md:table-cell">
                        {renderConfigSummary(rule)}
                      </td>
                      <td className="px-4 py-3 text-center">
                        <Switch
                          checked={rule.enabled}
                          disabled={busy}
                          onCheckedChange={() => handleToggleEnabled(rule)}
                          aria-label={
                            rule.enabled ? t("common.disable") : t("common.enable")
                          }
                        />
                      </td>
                      <td className="px-4 py-3 text-right">
                        <div className="inline-flex items-center gap-1">
                          <Button
                            variant="ghost"
                            size="icon"
                            aria-label={t("common.edit")}
                            disabled={busy || switchingDraft}
                            onClick={(event) => openEditDialog(rule, event.currentTarget)}
                          >
                            <Pencil className="size-3.5" />
                          </Button>
                          <Button
                            variant="ghost"
                            size="icon"
                            aria-label={t("common.delete")}
                            disabled={busy}
                            onClick={() => handleDelete(rule)}
                          >
                            <Trash2 className="size-3.5 text-destructive" />
                          </Button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </CardContent>
      </Card>

      {token && <AutomationRuleHistory token={token} rules={rules} />}

      {/* ── Editor Dialog ── */}
      <FormDialog
        open={editorOpen}
        onOpenChange={setEditorOpen}
        onCloseAutoFocus={editorOnCloseAutoFocus}
        size="md"
        icon={<Zap className="size-5 text-primary" />}
        title={isEditing ? t("automation.editTitle") : t("automation.createTitle")}
        description={
          isEditing ? t("automation.editDesc") : t("automation.createDesc")
        }
        saving={saving}
        lockWhileSaving
        submitDisabled={ruleState.status !== "ready" || busy || editingTargetMissing}
        onSubmit={handleSubmit}
        submitLabel={isEditing ? t("common.save") : t("common.create")}
      >
        {ruleState.status === "error" && (
          <div className="space-y-2">
            <p role="alert">{t(ruleState.cause === "write" ? "automation.writeUnconfirmed" : "automation.loadFailed")}</p>
            <Button type="button" variant="outline" onClick={fetchRules}>{t("common.retry")}</Button>
          </div>
        )}
        {retainedDraft && ruleState.status === "ready" && (editingTargetMissing || draftUnconfirmed) && (
          <p role="alert">{t(editingTargetMissing ? "automation.draftTargetMissing" : "automation.writeUnconfirmed")}</p>
        )}
        {submitError && (
          <p id="automation-rule-submit-error" role="alert">
            {t(submitError === "duplicate" ? "automation.validation.duplicateName" : "automation.validation.serverRejected")}
          </p>
        )}
        {/* Name */}
        <div>
          <label
            htmlFor="automation-rule-name"
            className="mb-1 block text-sm font-medium"
          >
            {t("common.name")}
            <span className="ml-0.5 text-destructive" aria-hidden="true">
              *
            </span>
          </label>
          <Input
            id="automation-rule-name"
            aria-invalid={submitError === "duplicate" || undefined}
            aria-describedby={submitError === "duplicate" ? "automation-rule-submit-error" : undefined}
            value={name}
            onChange={(event) => setName(event.target.value)}
          />
        </div>

        {/* Description */}
        <div>
          <label
            htmlFor="automation-rule-desc"
            className="mb-1 block text-sm font-medium"
          >
            {t("common.description")}
          </label>
          <Input
            id="automation-rule-desc"
            value={description}
            onChange={(event) => setDescription(event.target.value)}
          />
        </div>

        {/* Event Type */}
        <div>
          <label
            htmlFor="automation-rule-event-type"
            className="mb-1 block text-sm font-medium"
          >
            {t("automation.eventType")}
            <span className="ml-0.5 text-destructive" aria-hidden="true">
              *
            </span>
          </label>
          <Select
            id="automation-rule-event-type"
            containerClassName="w-full"
            value={eventType}
            onChange={(event) => setEventType(event.target.value)}
          >
            <option value="">—</option>
            {EVENT_TYPES.map((et) => (
              <option key={et} value={et}>
                {eventTypeLabel(et)}
              </option>
            ))}
          </Select>
        </div>

        {/* Event Filter */}
        {eventType && (
          <div>
            <div className="mb-1 flex items-center justify-between">
              <label className="text-sm font-medium">
                {t("automation.eventFilter")}
              </label>
              <Button
                variant="ghost"
                size="sm"
                type="button"
                className="h-auto px-2 py-0.5 text-xs"
                onClick={addFilter}
              >
                + {t("automation.addFilterField")}
              </Button>
            </div>
            <p className="mb-2 text-xs text-muted-foreground">
              {t("automation.filterHint", {
                policyVar: "{{.PolicyID}}",
              })}
            </p>
            <div className="space-y-2">
              {filters.map((kv, idx) => (
                <div key={idx} className="flex items-center gap-2">
                  <Select
                    containerClassName="flex-1"
                    value={kv.key}
                    onChange={(event) =>
                      updateFilter(idx, "key", event.target.value)
                    }
                  >
                    <option value="">
                      {t("automation.filterKeyPlaceholder")}
                    </option>
                    {availableFilterKeys.map((k) => (
                      <option key={k} value={k}>
                        {filterFieldLabel(k)}
                      </option>
                    ))}
                  </Select>
                  <Input
                    className="flex-1"
                    placeholder={t("automation.filterValuePlaceholder")}
                    value={kv.value}
                    onChange={(event) =>
                      updateFilter(idx, "value", event.target.value)
                    }
                  />
                  <Button
                    variant="ghost"
                    size="icon"
                    type="button"
                    className="size-8 shrink-0"
                    aria-label={t("automation.removeFilterField")}
                    onClick={() => removeFilter(idx)}
                  >
                    <Trash2 className="size-3.5 text-muted-foreground" />
                  </Button>
                </div>
              ))}
              {filters.length === 0 && (
                <p className="text-xs text-muted-foreground">
                  {t("automation.filtersByEvent." + eventType, "")}
                </p>
              )}
            </div>
          </div>
        )}

        {/* Action Type */}
        <div>
          <label
            htmlFor="automation-rule-action-type"
            className="mb-1 block text-sm font-medium"
          >
            {t("automation.actionType")}
            <span className="ml-0.5 text-destructive" aria-hidden="true">
              *
            </span>
          </label>
          <Select
            id="automation-rule-action-type"
            containerClassName="w-full"
            value={actionType}
            onChange={(event) => setActionType(event.target.value)}
          >
            <option value="">—</option>
            {ACTION_TYPES.map((at) => (
              <option key={at} value={at}>
                {actionTypeLabel(at)}
              </option>
            ))}
          </Select>
        </div>

        {/* Action Config */}
        {actionType && (
          <div>
            <div className="mb-1 flex items-center justify-between">
              <label className="text-sm font-medium">
                {t("automation.actionConfig")}
              </label>
              <Button
                variant="ghost"
                size="sm"
                type="button"
                className="h-auto px-2 py-0.5 text-xs"
                onClick={addConfig}
              >
                + {t("automation.addConfigField")}
              </Button>
            </div>
            <p className="mb-2 text-xs text-muted-foreground">
              {t("automation.configHint", {
                policyVar: "{{.PolicyID}}",
              })}
            </p>
            <div className="space-y-2">
              {configs.map((kv, idx) => (
                <div key={idx} className="flex items-center gap-2">
                  <Select
                    containerClassName="flex-1"
                    value={kv.key}
                    onChange={(event) =>
                      updateConfig(idx, "key", event.target.value)
                    }
                  >
                    <option value="">
                      {t("automation.filterKeyPlaceholder")}
                    </option>
                    {availableConfigKeys.map((k) => (
                      <option key={k} value={k}>
                        {configFieldLabel(k)}
                      </option>
                    ))}
                    <option value="__custom__">
                      {t("common.unknown")}
                    </option>
                  </Select>
                  {kv.key === "__custom__" ? (
                    <div className="flex flex-1 gap-2">
                      <Input
                        className="flex-1"
                        placeholder={t("automation.filterKeyPlaceholder")}
                        value=""
                        onChange={(event) =>
                          updateConfig(idx, "key", event.target.value)
                        }
                      />
                      <Input
                        className="flex-1"
                        placeholder={t("automation.configValuePlaceholder")}
                        value={kv.value}
                        onChange={(event) =>
                          updateConfig(idx, "value", event.target.value)
                        }
                      />
                    </div>
                  ) : (
                    <Input
                      className="flex-1"
                      placeholder={t("automation.configValuePlaceholder")}
                      value={kv.value}
                      onChange={(event) =>
                        updateConfig(idx, "value", event.target.value)
                      }
                    />
                  )}
                  <Button
                    variant="ghost"
                    size="icon"
                    type="button"
                    className="size-8 shrink-0"
                    aria-label={t("automation.removeFilterField")}
                    onClick={() => removeConfig(idx)}
                  >
                    <Trash2 className="size-3.5 text-muted-foreground" />
                  </Button>
                </div>
              ))}
              {configs.length === 0 && (
                <p className="text-xs text-muted-foreground">
                  {availableConfigKeys.map((k) => configFieldLabel(k)).join(", ")}
                </p>
              )}
            </div>
          </div>
        )}

        {/* Enabled */}
        <div className="flex items-center justify-between rounded-md border border-border px-3 py-2.5">
          <label
            htmlFor="automation-rule-enabled"
            className="text-sm font-medium"
          >
            {t("common.enabled")}
          </label>
          <Switch
            id="automation-rule-enabled"
            checked={enabled}
            onCheckedChange={setEnabled}
          />
        </div>
      </FormDialog>

      {/* ── Delete Confirmation ── */}
      {dialog}
    </div>
  );
}
