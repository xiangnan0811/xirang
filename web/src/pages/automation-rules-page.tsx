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
import { usePoliciesContext } from "@/context/policies-context.hooks";
import { useTasksContext } from "@/context/tasks-context.hooks";
import { useReadScope } from "@/hooks/use-read-scope";
import { useConfirm } from "@/hooks/use-confirm";
import { createAutomationRulesApi } from "@/lib/api/automation-rules";
import { cn } from "@/lib/utils";
import { ApiError, getAuthIdentitySnapshot, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import type { AutomationRule, AutomationRuleInput } from "@/types/domain";
import { AutomationRuleHistory } from "./automation-rules-page.history";
import { ACTION_PARAMETER, describeRule, EVENT_FIELDS, type RuleDefinition, type RuleDescription } from "./automation-rules-page.utils";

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
  anomaly_detected: ["detector", "metric", "severity", "node_id"],
  backup_failed: ["policy_id", "node_id", "task_id", "executor_type"],
  backup_succeeded: ["policy_id", "node_id", "task_id", "executor_type"],
  drill_failed: ["policy_id"],
};

/** Key-value pair helper for filter / config editors. */
type KV = { key: string; value: string };

/** Rows that a JSON object would silently drop or merge must be fixed by the user first. */
function rowProblem(rows: KV[]): "incomplete" | "duplicate" | null {
  if (rows.some((row) => !row.key || !row.value.trim())) return "incomplete";
  return new Set(rows.map((row) => row.key)).size < rows.length ? "duplicate" : null;
}

/** What a rule does, in the order it happens. Shared by the cards, the table and the editor. */
function RuleEffect({ effect, className }: { effect: RuleDescription; className?: string }) {
  return (
    <div className={cn("space-y-1 text-xs leading-relaxed [overflow-wrap:anywhere]", className)}>
      <p className="text-foreground">{effect.scope}</p>
      <p className="text-muted-foreground">
        <span aria-hidden="true">→ </span>
        {effect.outcome}
      </p>
      {effect.warnings.map((warning) => (
        <p key={warning} className="text-[hsl(var(--warning-text))]">{warning}</p>
      ))}
    </div>
  );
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
  // Stored text the rows cannot show. Kept verbatim until the user chooses to rebuild it.
  const [filterRaw, setFilterRaw] = useState<string | undefined>();
  const [configRaw, setConfigRaw] = useState<string | undefined>();
  const [showRowProblems, setShowRowProblems] = useState(false);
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

  // Names only decorate ids, so a failed read leaves the id on its own.
  const { policies, refreshPolicies } = usePoliciesContext();
  const { tasks, refreshTasks } = useTasksContext();
  useEffect(() => {
    void refreshPolicies();
    void refreshTasks();
  }, [refreshPolicies, refreshTasks]);
  const targetNames = useMemo(() => ({
    policies: new Map(policies.map((policy) => [policy.id, policy.name])),
    tasks: new Map(tasks.map((task) => [task.id, task.name ?? ""])),
  }), [policies, tasks]);

  const resetForm = (editingRule: AutomationRule | null) => {
    setFilterRaw(editingRule?.eventFilterRaw);
    setConfigRaw(editingRule?.actionConfigRaw);
    setShowRowProblems(false);
    if (editingRule) {
      setName(editingRule.name);
      setDescription(editingRule.description ?? "");
      setEventType(editingRule.eventType);
      setActionType(editingRule.actionType);
      setFilters(Object.entries(editingRule.eventFilter).map(([key, value]) => ({ key, value })));
      setConfigs(Object.entries(editingRule.actionConfig).map(([key, value]) => ({ key, value })));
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

  const configKey = ACTION_PARAMETER[actionType];
  const draft: RuleDefinition = {
    eventType,
    eventFilter: Object.fromEntries(filters.map((row) => [row.key, row.value])),
    eventFilterRaw: filterRaw,
    actionType,
    actionConfig: Object.fromEntries(configs.map((row) => [row.key, row.value])),
    actionConfigRaw: configRaw,
  };
  const filterProblem = filterRaw === undefined ? rowProblem(filters) : null;
  const configProblem = configRaw === undefined ? rowProblem(configs) : null;
  const explain = (rule: RuleDefinition) => {
    const { scope, outcome, warnings } = describeRule(rule, t, targetNames);
    return [scope, outcome, ...warnings].join(" ");
  };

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
        confirmText: t("common.delete"),
        tone: "destructive",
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
        description: rule.enabled
          ? t("automation.confirmDisableDesc", { name: rule.name })
          : `${t("automation.confirmEnableDesc", { name: rule.name })} ${explain(rule)}`,
      });
      if (!ok || !isCurrent()) return;
      await createAutomationRulesApi().update(token, rule.id, {
        name: rule.name,
        description: rule.description,
        eventType: rule.eventType,
        actionType: rule.actionType,
        eventFilter: rule.eventFilter,
        eventFilterRaw: rule.eventFilterRaw,
        actionConfig: rule.actionConfig,
        actionConfigRaw: rule.actionConfigRaw,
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

    if (filterProblem || configProblem) {
      setShowRowProblems(true);
      return;
    }

    if (!beginWrite()) return;
    setSaving(true);
    setSubmitError(null);
    const input: AutomationRuleInput = {
      name: name.trim(),
      description: description.trim() || undefined,
      ...draft,
      enabled,
    };

    try {
      const ok = await confirm({
        title: t("automation.confirmSaveTitle"),
        description: `${t(enabled ? "automation.confirmSaveEnabledDesc" : "automation.confirmSaveDisabledDesc", { name: input.name })} ${explain(draft)}`,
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

  // Green would read as "running fine"; a disabled rule does nothing at all.
  const actionTone = (rule: AutomationRule) => (rule.enabled ? "info" : "neutral");
  const eventTone = (rule: AutomationRule) => (rule.enabled ? "warning" : "neutral");

  return (
    <div className="animate-fade-in space-y-5">
      <PageHero
        title={t("automation.pageTitle")}
        actions={
          <div className="flex gap-2">
            {retainedDraft && !editorOpen && (
              <Button variant="outline" disabled={switchingDraft} onClick={(event) => {
                editorOpenerRef.current = dialogOpenerFromTarget(event.currentTarget);
                setEditorOpen(true);
              }}>{t("automation.resumeDraft")}</Button>
            )}
            <Button onClick={openCreateDialog} disabled={ruleState.status !== "ready" || busy || switchingDraft}>
              <Zap className="mr-1.5 size-4" aria-hidden="true" />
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
            <>
              <ul
                aria-label={t("automation.pageTitle")}
                className="space-y-3 p-3 md:hidden"
              >
                {rules.map((rule) => (
                    <li
                      key={rule.id}
                      className="space-y-3 rounded-lg border border-border bg-card p-3.5 text-sm"
                    >
                      <div className="flex items-start justify-between gap-3">
                        <div className="min-w-0 flex-1">
                          <p className="break-words font-medium text-foreground">{rule.name}</p>
                          {rule.description ? (
                            <p className="mt-0.5 break-words text-xs text-muted-foreground">
                              {t("automation.notePrefix")}<span>{rule.description}</span>
                            </p>
                          ) : null}
                        </div>
                        <Switch
                          checked={rule.enabled}
                          disabled={busy}
                          onCheckedChange={() => handleToggleEnabled(rule)}
                          aria-label={
                            rule.enabled ? t("common.disable") : t("common.enable")
                          }
                        />
                      </div>

                      <div className="flex flex-wrap items-center gap-1.5">
                        <Badge tone={eventTone(rule)}>{eventTypeLabel(rule.eventType)}</Badge>
                        <Badge tone={actionTone(rule)}>{actionTypeLabel(rule.actionType)}</Badge>
                      </div>

                      {rule.enabled ? null : <p className="text-xs text-muted-foreground">{t("automation.effect.disabled")}</p>}
                      <RuleEffect effect={describeRule(rule, t, targetNames)} />

                      <div className="flex items-center justify-end gap-1 border-t border-border/70 pt-2">
                        <Button
                          variant="ghost"
                          size="icon"
                          aria-label={t("common.edit")}
                          disabled={busy || switchingDraft}
                          onClick={(event) => openEditDialog(rule, event.currentTarget)}
                        >
                          <Pencil className="size-3.5" aria-hidden="true" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          aria-label={t("common.delete")}
                          disabled={busy}
                          onClick={() => handleDelete(rule)}
                        >
                          <Trash2 className="size-3.5 text-destructive" aria-hidden="true" />
                        </Button>
                      </div>
                    </li>
                ))}
              </ul>

              <div
                role="region"
                aria-label={t("automation.pageTitle")}
                // Keyboard focus enables native horizontal scrolling when the rules table overflows horizontally.
                // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
                tabIndex={0}
                className="hidden overflow-x-auto focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring md:block"
              >
                <table className="w-full min-w-[820px] text-sm">
                  <thead>
                    <tr className="border-b border-border bg-muted/50">
                      <th scope="col" className="min-w-[180px] whitespace-nowrap px-4 py-3 text-left font-medium text-muted-foreground">
                        {t("automation.colName")}
                      </th>
                      <th scope="col" className="whitespace-nowrap px-4 py-3 text-left font-medium text-muted-foreground">
                        {t("automation.colEventType")}
                      </th>
                      <th scope="col" className="whitespace-nowrap px-4 py-3 text-left font-medium text-muted-foreground">
                        {t("automation.colActionType")}
                      </th>
                      <th scope="col" className="whitespace-nowrap px-4 py-3 text-left font-medium text-muted-foreground">
                        {t("automation.colEffect")}
                      </th>
                      <th scope="col" className="whitespace-nowrap px-4 py-3 text-center font-medium text-muted-foreground">
                        {t("automation.colEnabled")}
                      </th>
                      <th scope="col" className="whitespace-nowrap px-4 py-3 text-right font-medium text-muted-foreground">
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
                        <td className="min-w-[180px] px-4 py-3 font-medium">
                          <div className="break-words">{rule.name}</div>
                          {rule.description && (
                            <div className="mt-0.5 break-words text-xs font-normal text-muted-foreground">
                              {t("automation.notePrefix")}<span>{rule.description}</span>
                            </div>
                          )}
                        </td>
                        <td className="px-4 py-3">
                          <Badge tone={eventTone(rule)}>{eventTypeLabel(rule.eventType)}</Badge>
                        </td>
                        <td className="px-4 py-3">
                          <Badge tone={actionTone(rule)}>{actionTypeLabel(rule.actionType)}</Badge>
                        </td>
                        <td className="min-w-[280px] px-4 py-3">
                          {rule.enabled ? null : <p className="text-xs text-muted-foreground">{t("automation.effect.disabled")}</p>}
                          <RuleEffect effect={describeRule(rule, t, targetNames)} />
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
                              <Pencil className="size-3.5" aria-hidden="true" />
                            </Button>
                            <Button
                              variant="ghost"
                              size="icon"
                              aria-label={t("common.delete")}
                              disabled={busy}
                              onClick={() => handleDelete(rule)}
                            >
                              <Trash2 className="size-3.5 text-destructive" aria-hidden="true" />
                            </Button>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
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
            {t("automation.noteLabel")}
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
              <p className="text-sm font-medium">{t("automation.eventFilter")}</p>
              <Button
                variant="ghost"
                size="sm"
                type="button"
                disabled={filterRaw !== undefined}
                className="h-auto px-2 py-0.5 text-xs"
                onClick={addFilter}
              >
                + {t("automation.addFilterField")}
              </Button>
            </div>
            {filterRaw !== undefined ? (
              <div className="space-y-2 rounded-md border border-border p-3 text-xs">
                <p className="text-[hsl(var(--warning-text))]">{t("automation.filterUnreadable")}</p>
                <code className="block whitespace-pre-wrap text-muted-foreground [overflow-wrap:anywhere]">{filterRaw}</code>
                <Button type="button" variant="outline" size="sm" onClick={() => setFilterRaw(undefined)}>
                  {t("automation.rebuildFilter")}
                </Button>
              </div>
            ) : (
              <>
                <p className="mb-2 text-xs text-muted-foreground">{t("automation.filterHint")}</p>
                <div className="space-y-2">
                  {filters.map((kv, idx) => (
                    <div key={idx} className="flex flex-wrap items-center gap-2 sm:flex-nowrap">
                      <Select
                        containerClassName="min-w-0 flex-1 basis-32"
                        aria-label={t("automation.filterKeyLabel", { index: idx + 1 })}
                        value={kv.key}
                        onChange={(event) => updateFilter(idx, "key", event.target.value)}
                      >
                        <option value="">{t("automation.filterKeyPlaceholder")}</option>
                        {availableFilterKeys.map((k) => (
                          <option key={k} value={k}>{filterFieldLabel(k)}</option>
                        ))}
                        {kv.key && !availableFilterKeys.includes(kv.key) ? (
                          <option value={kv.key}>{t("automation.otherField", { field: kv.key })}</option>
                        ) : null}
                      </Select>
                      <Input
                        className="min-w-0 flex-1 basis-32"
                        aria-label={t("automation.filterValueLabel", { index: idx + 1 })}
                        placeholder={t("automation.filterValuePlaceholder")}
                        value={kv.value}
                        onChange={(event) => updateFilter(idx, "value", event.target.value)}
                      />
                      <Button
                        variant="ghost"
                        size="icon"
                        type="button"
                        className="size-8 shrink-0"
                        aria-label={t("automation.removeFilterField")}
                        onClick={() => removeFilter(idx)}
                      >
                        <Trash2 className="size-3.5 text-muted-foreground" aria-hidden="true" />
                      </Button>
                    </div>
                  ))}
                  {filters.length === 0 && (
                    <p className="text-xs text-muted-foreground">
                      {t("automation.availableFields", { fields: availableFilterKeys.map(filterFieldLabel).join(", ") })}
                    </p>
                  )}
                  {showRowProblems && filterProblem ? (
                    <p role="alert" className="text-xs text-destructive">{t(`automation.validation.filter_${filterProblem}`)}</p>
                  ) : null}
                </div>
              </>
            )}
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
              <p className="text-sm font-medium">{t("automation.actionConfig")}</p>
              <Button
                variant="ghost"
                size="sm"
                type="button"
                disabled={configRaw !== undefined}
                className="h-auto px-2 py-0.5 text-xs"
                onClick={addConfig}
              >
                + {t("automation.addConfigField")}
              </Button>
            </div>
            {configRaw !== undefined ? (
              <div className="space-y-2 rounded-md border border-border p-3 text-xs">
                <p className="text-[hsl(var(--warning-text))]">{t("automation.configUnreadable")}</p>
                <code className="block whitespace-pre-wrap text-muted-foreground [overflow-wrap:anywhere]">{configRaw}</code>
                <Button type="button" variant="outline" size="sm" onClick={() => setConfigRaw(undefined)}>
                  {t("automation.rebuildConfig")}
                </Button>
              </div>
            ) : (
              <>
                {eventType ? (
                  <p className="mb-2 text-xs text-muted-foreground [overflow-wrap:anywhere]">
                    {t("automation.configHint", {
                      fields: (EVENT_FIELDS[eventType] ?? []).map((field) => `{{.${field}}}`).join(" "),
                    })}
                  </p>
                ) : null}
                <div className="space-y-2">
                  {configs.map((kv, idx) => (
                    <div key={idx} className="flex flex-wrap items-center gap-2 sm:flex-nowrap">
                      <Select
                        containerClassName="min-w-0 flex-1 basis-32"
                        aria-label={t("automation.configKeyLabel", { index: idx + 1 })}
                        value={kv.key}
                        onChange={(event) => updateConfig(idx, "key", event.target.value)}
                      >
                        <option value="">{t("automation.filterKeyPlaceholder")}</option>
                        {configKey ? <option value={configKey}>{configFieldLabel(configKey)}</option> : null}
                        {kv.key && kv.key !== configKey ? (
                          <option value={kv.key}>{t("automation.unusedParameter", { field: kv.key })}</option>
                        ) : null}
                      </Select>
                      <Input
                        className="min-w-0 flex-1 basis-32"
                        aria-label={t("automation.configValueLabel", { index: idx + 1 })}
                        placeholder={t("automation.configValuePlaceholder")}
                        value={kv.value}
                        onChange={(event) => updateConfig(idx, "value", event.target.value)}
                      />
                      <Button
                        variant="ghost"
                        size="icon"
                        type="button"
                        className="size-8 shrink-0"
                        aria-label={t("automation.removeFilterField")}
                        onClick={() => removeConfig(idx)}
                      >
                        <Trash2 className="size-3.5 text-muted-foreground" aria-hidden="true" />
                      </Button>
                    </div>
                  ))}
                  {configs.length === 0 && configKey ? (
                    <p className="text-xs text-muted-foreground">{configFieldLabel(configKey)}</p>
                  ) : null}
                  {showRowProblems && configProblem ? (
                    <p role="alert" className="text-xs text-destructive">{t(`automation.validation.config_${configProblem}`)}</p>
                  ) : null}
                </div>
              </>
            )}
          </div>
        )}

        {eventType && actionType ? (
          <section aria-labelledby="automation-rule-effect" className="space-y-1 rounded-md border border-border bg-muted/25 px-3 py-2.5">
            <h3 id="automation-rule-effect" className="text-sm font-medium">{t("automation.colEffect")}</h3>
            {filterProblem || configProblem
              ? <p className="text-xs text-muted-foreground">{t("automation.effect.pending")}</p>
              : <RuleEffect effect={describeRule(draft, t, targetNames)} />}
          </section>
        ) : null}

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
