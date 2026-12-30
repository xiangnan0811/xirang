import { useEffect, useLayoutEffect, useMemo, useRef, useState, type MutableRefObject } from "react";
import { useTranslation } from "react-i18next";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router-dom";
import { Copy, Plus, ShieldCheck, Trash2, Wrench } from "lucide-react";
import { useSharedContext } from "@/context/shared-context.hooks";
import { useNodesContext } from "@/context/nodes-context.hooks";
import { usePoliciesContext } from "@/context/policies-context.hooks";
import {
  PolicyEditorDialog,
  type PolicyDraft,
} from "@/components/policy-editor-dialog";
import {
  dialogOpenerFromTarget,
  restoreConnectedDialogOpener,
} from "@/components/ui/dialog-opener";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceToolbar,
} from "@/components/ui/data-surface";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadingState } from "@/components/ui/loading-state";
import { InlineAlert } from "@/components/ui/inline-alert";
import { InventoryRetryAlert } from "@/components/ui/inventory-retry-alert";
import { Pagination } from "@/components/ui/pagination";
import { PageHero } from "@/components/ui/page-hero";
import { Switch } from "@/components/ui/switch";
import { toast } from "@/components/ui/toast-sonner";
import { useConfirm } from "@/hooks/use-confirm";
import { useClientPagination } from "@/hooks/use-client-pagination";
import { usePageFilters } from "@/hooks/use-page-filters";
import { apiClient } from "@/lib/api/client";
import { policySaveConflict } from "@/lib/api/policies-api";
import { cronToNatural, describeCron } from "@/lib/cron-utils";
import { policyRelatedTasksHref } from "@/lib/policy-related-tasks";
import { getErrorMessage } from "@/lib/utils";
import type { NewPolicyInput, PolicyRecord } from "@/types/domain";
import { useAuth } from "@/context/auth-context.hooks";
import { PolicyCard } from "@/pages/policies-page.card";
import { PoliciesFilters } from "@/pages/policies-page.filters";
import { PolicySource } from "@/pages/policies-page.source";
import { AccessReturn } from "@/components/access-return";
import { ApiError, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";

const keywordStorageKey = "xirang.policies.keyword";
const policyIdPattern = /^[1-9]\d*$/;

function parseUniquePolicyId(values: string[]): number | null | "invalid" {
  if (values.length === 0) return null;
  if (values.length !== 1) return "invalid";
  const raw = values[0];
  if (!policyIdPattern.test(raw)) return "invalid";
  const id = Number(raw);
  if (!Number.isSafeInteger(id) || String(id) !== raw) return "invalid";
  return id;
}

/** One-time request from another page to open the create dialog. */
const OPEN_CREATE_POLICY_STATE_KEY = "openCreatePolicy";
const CREATE_POLICY_SCOPE_STATE_KEY = "createPolicyScope";

function hasOpenCreatePolicyIntent(state: unknown): boolean {
  return typeof state === "object" && state !== null
    && Object.hasOwn(state, OPEN_CREATE_POLICY_STATE_KEY)
    && (state as Record<string, unknown>)[OPEN_CREATE_POLICY_STATE_KEY] === true;
}

function requestedCreatePolicyScope(state: unknown): "database_only" | undefined {
  if (!hasOpenCreatePolicyIntent(state)) return undefined;
  return (state as Record<string, unknown>)[CREATE_POLICY_SCOPE_STATE_KEY] === "database_only"
    ? "database_only"
    : undefined;
}

function withoutOpenCreatePolicyIntent(state: unknown): Record<string, unknown> | null {
  if (typeof state !== "object" || state === null) return null;
  const rest = Object.fromEntries(
    Object.entries(state).filter(([key]) => key !== OPEN_CREATE_POLICY_STATE_KEY && key !== CREATE_POLICY_SCOPE_STATE_KEY),
  );
  return Object.keys(rest).length > 0 ? rest : null;
}

type PolicyConfirm = (options: {
  title: string;
  description: string;
  confirmText?: string;
  cancelText?: string;
  tone?: "destructive";
}) => Promise<boolean>;

function policyCronDescription(policy: Pick<PolicyRecord, "cron" | "naturalLanguage">): string | null {
  const cron = policy.cron.trim();
  const raw = policy.naturalLanguage?.trim() ?? "";
  if (raw && (!cron || !raw.includes(cron))) return raw;
  return cron && describeCron(cron) !== null ? cronToNatural(cron) : null;
}

function PolicyConfirmHost({
  confirmRef,
}: {
  confirmRef: MutableRefObject<PolicyConfirm>;
}) {
  const { confirm, dialog } = useConfirm();
  useEffect(() => {
    confirmRef.current = confirm;
    return () => {
      confirmRef.current = async () => false;
    };
  }, [confirm, confirmRef]);
  return dialog;
}

function formatDuration(ms: number): string {
  if (ms <= 0) return "-";
  if (ms < 1000) return `${ms}ms`;
  const seconds = Math.floor(ms / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  const remainSec = seconds % 60;
  if (minutes < 60) return `${minutes}m${remainSec}s`;
  const hours = Math.floor(minutes / 60);
  const remainMin = minutes % 60;
  return `${hours}h${remainMin}m`;
}

function drillTone(status?: string): "success" | "destructive" | "warning" | "neutral" {
  if (status === "success") return "success";
  if (status === "failed") return "destructive";
  if (status === "running" || status === "pending") return "warning";
  return "neutral";
}

export function PoliciesPage() {
  const { t } = useTranslation();
  const { token, role, authTransitioning } = useAuth();
  const canManagePolicies = role === "admin";
  const [searchParams, setSearchParams] = useSearchParams();
  const location = useLocation();
  const navigate = useNavigate();
  const policyIdValues = searchParams.getAll("policyId");
  const policyIdTarget = parseUniquePolicyId(policyIdValues);
  const targeting = policyIdTarget !== null;
  const targetPolicyId = typeof policyIdTarget === "number" ? policyIdTarget : null;
  const returnTaskTarget = parseUniquePolicyId(searchParams.getAll("returnTask"));
  const policyIdKey = policyIdValues.join("\0");
  const mountedRef = useRef(false);
  const authIdentityRef = useRef({ role, token });
  const sessionGenerationRef = useRef(0);
  const operationAbortsRef = useRef<Set<AbortController>>(new Set());
  const isCurrentSession = (generation: number) =>
    mountedRef.current &&
    sessionGenerationRef.current === generation &&
    authIdentityRef.current.role === "admin";

  const { globalSearch, setGlobalSearch } = useSharedContext();
  const { nodes, refreshNodes } = useNodesContext();
  const {
    policies,
    policiesLoading,
    policiesError,
    policiesLoaded,
    createPolicy,
    updatePolicy,
    deletePolicy,
    togglePolicy,
    refreshPolicies,
  } = usePoliciesContext();
  const loading = (policiesLoading || !policiesLoaded) && policies.length === 0 && !policiesError;
  const requestFailed = Boolean(policiesError) && policies.length === 0;
  const inventoryTrustworthy = policiesLoaded && !policiesError && !authTransitioning;

  useEffect(() => {
    void refreshPolicies();
    void refreshNodes();
  }, [refreshPolicies, refreshNodes]);

  const {
    keyword,
    setKeyword,
    deferredKeyword,
    reset: resetFilters,
  } = usePageFilters({
    keyword: { key: keywordStorageKey, default: "" },
  }, globalSearch, setGlobalSearch);

  const [editorOpen, setEditorOpen] = useState(false);
  const [initialBackupScope, setInitialBackupScope] = useState<"database_only" | undefined>(undefined);
  // A saved database-only policy cannot back up until its tasks' directories are prepared.
  const [needsPreparation, setNeedsPreparation] = useState<{ id: number; name: string } | null>(null);
  const [unconfirmed, setUnconfirmed] = useState<{ id?: number; name: string; status: "idle" | "loading" | "error" | "ready"; matches: PolicyRecord[] } | null>(null);
  const unconfirmedRef = useRef(false);
  const recoveryReadRef = useRef<AbortController | null>(null);
  const [editingPolicy, setEditingPolicy] = useState<PolicyRecord | null>(null);
  const [selectedPolicyIds, setSelectedPolicyIds] = useState<number[]>([]);
  const confirmRef = useRef<PolicyConfirm>(async () => false);
  const targetHeadingRef = useRef<HTMLHeadingElement | null>(null);
  const focusedTargetsRef = useRef(new Set<string>());
  const policyIdKeyRef = useRef(policyIdKey);
  const selectedIds = targetPolicyId === null
    ? selectedPolicyIds
    : selectedPolicyIds.filter((id) => id === targetPolicyId);

  useLayoutEffect(() => {
    const previous = authIdentityRef.current;
    const identityChanged = previous.role !== role || previous.token !== token;
    sessionGenerationRef.current += 1;
    authIdentityRef.current = { role, token };
    mountedRef.current = true;
    if (identityChanged || authTransitioning) {
      setEditorOpen(false);
      setInitialBackupScope(undefined);
      setEditingPolicy(null);
      setUnconfirmed(null);
      setNeedsPreparation(null);
      unconfirmedRef.current = false;
      setSelectedPolicyIds((current) => (current.length === 0 ? current : []));
    }
    return () => {
      mountedRef.current = false;
      sessionGenerationRef.current += 1;
      const pending = operationAbortsRef.current;
      operationAbortsRef.current = new Set();
      for (const controller of pending) {
        controller.abort();
      }
    };
  }, [token, role, authTransitioning]);

  const togglePolicySelection = (id: number, checked: boolean) => {
    if (authIdentityRef.current.role !== "admin") return;
    if (targetPolicyId !== null && id !== targetPolicyId) return;
    if (targetPolicyId !== null) {
      setSelectedPolicyIds(checked ? [targetPolicyId] : []);
      return;
    }
    setSelectedPolicyIds((prev) =>
      checked ? (prev.includes(id) ? prev : [...prev, id]) : prev.filter((pid) => pid !== id)
    );
  };

  const showAllPolicies = () => {
    setSearchParams((current) => {
      const next = new URLSearchParams(current);
      next.delete("policyId");
      return next;
    });
  };

  const handleBatchToggle = async (enabled: boolean) => {
    if (authIdentityRef.current.role !== "admin") return;
    const requestToken = authIdentityRef.current.token;
    const policyIds = [...selectedIds];
    if (!requestToken || policyIds.length === 0) return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    const controller = new AbortController();
    operationAbortsRef.current.add(controller);
    try {
      await apiClient.batchTogglePolicies(requestToken, policyIds, enabled);
      if (controller.signal.aborted || !isCurrentSession(generation)) return;
      toast.success(t('policies.batchToggleSuccess', { action: enabled ? t('common.enable') : t('common.disable'), count: policyIds.length }));
      setSelectedPolicyIds([]);
      void refreshPolicies();
    } catch (error) {
      if (controller.signal.aborted || !isCurrentSession(generation)) return;
      toast.error(getErrorMessage(error));
    } finally {
      operationAbortsRef.current.delete(controller);
    }
  };

  const filteredPolicies = useMemo(() => {
    if (policyIdTarget !== null) {
      if (!inventoryTrustworthy) return [];
      if (targetPolicyId === null) return policies;
      return policies.filter((policy) => policy.id === targetPolicyId);
    }
    const effectiveKeyword = deferredKeyword.trim().toLowerCase();
    if (!effectiveKeyword) return policies;
    return policies.filter((policy) =>
      `${policy.name} ${policy.sourcePath} ${policy.targetPath} ${policy.cron}`
        .toLowerCase()
        .includes(effectiveKeyword)
    );
  }, [deferredKeyword, inventoryTrustworthy, policies, policyIdTarget, targetPolicyId]);

  const {
    pagedItems: pagedPolicies,
    page,
    pageSize,
    total: filteredTotal,
    setPage,
    setPageSize,
  } = useClientPagination(filteredPolicies);

  useLayoutEffect(() => {
    if (policyIdKeyRef.current === policyIdKey) return;
    policyIdKeyRef.current = policyIdKey;
    setSelectedPolicyIds((current) => (current.length === 0 ? current : []));
    setPage(1);
  }, [policyIdKey, setPage]);

  const activeCount = policies.filter((policy) => policy.enabled).length;
  const disabledCount = policies.length - activeCount;
  const locatedPolicy = targetPolicyId !== null && inventoryTrustworthy
    ? policies.find((policy) => policy.id === targetPolicyId) ?? null
    : null;
  const showTargetHeading = locatedPolicy !== null;
  const showMissingTarget = targetPolicyId !== null && inventoryTrustworthy && locatedPolicy === null;
  const focusKey = showTargetHeading && locatedPolicy
    ? `${location.pathname}${location.search}${location.hash}|${token ?? ""}|${locatedPolicy.id}`
    : null;

  useLayoutEffect(() => {
    const heading = targetHeadingRef.current;
    if (!focusKey || !heading) return;
    if (focusedTargetsRef.current.has(focusKey)) return;
    heading.focus();
    focusedTargetsRef.current.add(focusKey);
  }, [focusKey]);

  const editorOpenerRef = useRef<HTMLElement | null>(null);
  const editorOnCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restoreConnectedDialogOpener(event, editorOpenerRef.current);
  };

  const openCreateDialog = (event?: { currentTarget: EventTarget | null }) => {
    if (authIdentityRef.current.role !== "admin") return;
    editorOpenerRef.current = dialogOpenerFromTarget(event?.currentTarget);
    setInitialBackupScope(undefined);
    setEditingPolicy(null);
    setUnconfirmed(null);
    setEditorOpen(true);
  };

  const openCreateIntent = hasOpenCreatePolicyIntent(location.state);
  const intentHandledRef = useRef<string | null>(null);
  useEffect(() => {
    if (!openCreateIntent || authTransitioning || intentHandledRef.current === location.key) return;
    intentHandledRef.current = location.key;
    const requestedScope = requestedCreatePolicyScope(location.state);
    navigate(`${location.pathname}${location.search}${location.hash}`, {
      replace: true,
      state: withoutOpenCreatePolicyIntent(location.state),
    });
    // The request opens an empty form and never carries a draft; other roles only have it cleared.
    if (role !== "admin") return;
    editorOpenerRef.current = null;
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setInitialBackupScope(requestedScope);
    setEditingPolicy(null);
    setUnconfirmed(null);
    setEditorOpen(true);
  }, [authTransitioning, location, navigate, openCreateIntent, role]);

  const openEditDialog = (policy: PolicyRecord, opener?: EventTarget | null) => {
    if (authIdentityRef.current.role !== "admin") return;
    editorOpenerRef.current = dialogOpenerFromTarget(opener);
    setInitialBackupScope(undefined);
    setEditingPolicy(policy);
    setUnconfirmed(null);
    setEditorOpen(true);
  };

  const handleSave = async (draft: PolicyDraft) => {
    if (authIdentityRef.current.role !== "admin" || !authIdentityRef.current.token || isAuthTransitionActive() || unconfirmedRef.current) return;
    // Dialog validates required fields before calling this handler; early-return silently if bypassed
    const sourcePath = draft.backupScope === "database_only" ? "" : draft.sourcePath.trim();
    if (!draft.name.trim() || !draft.cron.trim()) return;
    if (!sourcePath && draft.backupScope !== "database_only") return;
    const generation = sessionGenerationRef.current;
    const authGeneration = getAuthSessionGeneration();
    if (!isCurrentSession(generation)) return;
    const controller = new AbortController();
    operationAbortsRef.current.add(controller);

    const input: NewPolicyInput = {
      name: draft.name.trim(),
      sourcePath,
      backupScope: draft.backupScope,
      targetPath: (draft.targetPath || "/backup").trim(),
      cron: draft.cron.trim(),
      criticalThreshold: Math.max(1, Number(draft.criticalThreshold || 1)),
      enabled: draft.enabled,
      nodeIds: draft.nodeIds ?? [],
      verifyEnabled: draft.verifyEnabled ?? false,
      verifySampleRate: draft.verifySampleRate ?? 0,
      preHook: draft.preHook ?? "",
      postHook: draft.postHook ?? "",
      hookTimeoutSeconds: draft.hookTimeoutSeconds,
      maxRetries: draft.maxRetries,
      retryBaseSeconds: draft.retryBaseSeconds,
      bandwidthSchedule: draft.bandwidthSchedule ?? "",
      retentionDays: draft.retentionDays,
      retentionMode: draft.retentionMode,
      keepDaily: draft.keepDaily,
      keepWeekly: draft.keepWeekly,
      keepMonthly: draft.keepMonthly,
      keepYearly: draft.keepYearly,
      rpoMinutes: draft.rpoMinutes,
      rtoMinutes: draft.rtoMinutes,
      escalationPolicyId: draft.escalationPolicyId ?? null,
      appProfile: draft.appProfile ?? "",
      appCredentialId: draft.appCredentialId ?? null,
      drillEnabled: false,
      drillCron: draft.drillCron ?? "",
      drillTargetNodeId: draft.drillTargetNodeId ?? null,
      drillRestorePath: draft.drillRestorePath ?? "/tmp/xirang-drill",
      drillPreVerify: draft.drillPreVerify ?? "",
      drillVerify: draft.drillVerify ?? "",
      drillPostVerify: draft.drillPostVerify ?? "",
      drillAutoCleanup: draft.drillAutoCleanup ?? true,
    };

    try {
      let policyId = draft.id;
      if (policyId) {
        await updatePolicy(policyId, input);
      } else {
        policyId = await createPolicy(input);
      }
      if (controller.signal.aborted || !isCurrentSession(generation) || authGeneration !== getAuthSessionGeneration() || isAuthTransitionActive()) return;
      toast.success(draft.id
        ? t('policies.updateSuccess', { name: draft.name })
        : t('policies.createSuccess', { name: draft.name }));
      const newNode = input.nodeIds.some((id) => !editingPolicy?.nodeIds?.includes(id));
      setNeedsPreparation(input.backupScope === "database_only" && newNode && !editingPolicy?.isTemplate
        ? { id: policyId, name: input.name } : null);
      setEditorOpen(false);
      setEditingPolicy(null);
    } catch (error) {
      if (controller.signal.aborted || !isCurrentSession(generation) || authGeneration !== getAuthSessionGeneration() || isAuthTransitionActive()) return;
      const policyId = draft.id;
      const status = error instanceof ApiError ? error.httpStatus ?? error.status : undefined;
      const conflict = status === 409 ? policySaveConflict(error) : null;
      if (conflict === "backup_scope_change_blocked") {
        toast.error(t("policies.scopeChangeBlocked"));
        return;
      }
      if (policyId && conflict === "database_repair_required") {
        toast.error(t("policies.legacySource"), {
          action: {
            label: t("policies.legacySourceAction"),
            onClick: () => navigate(policyRelatedTasksHref(policyId)),
          },
        });
        return;
      }
      if (typeof status !== "number" || status < 400 || status >= 500 || status === 408) {
        unconfirmedRef.current = true;
        setUnconfirmed({ id: draft.id, name: input.name, status: "idle", matches: [] });
      } else {
        toast.error(getErrorMessage(error));
      }
    } finally {
      operationAbortsRef.current.delete(controller);
    }
  };

  const checkUnconfirmed = async () => {
    const target = unconfirmed;
    const requestToken = authIdentityRef.current.token;
    if (!target || target.status === "loading" || !requestToken || isAuthTransitionActive()) return;
    const generation = sessionGenerationRef.current;
    const authGeneration = getAuthSessionGeneration();
    const controller = new AbortController();
    recoveryReadRef.current = controller;
    operationAbortsRef.current.add(controller);
    setUnconfirmed({ ...target, status: "loading", matches: [] });
    try {
      const rows = await apiClient.getPolicies(requestToken, { signal: controller.signal, strict: true });
      if (controller.signal.aborted || !isCurrentSession(generation) || authGeneration !== getAuthSessionGeneration() || isAuthTransitionActive()) return;
      setUnconfirmed({ ...target, status: "ready", matches: rows.filter((item) => target.id ? item.id === target.id : item.name === target.name) });
    } catch {
      if (controller.signal.aborted || !isCurrentSession(generation) || authGeneration !== getAuthSessionGeneration() || isAuthTransitionActive()) return;
      setUnconfirmed({ ...target, status: "error", matches: [] });
    } finally {
      if (recoveryReadRef.current === controller) recoveryReadRef.current = null;
      operationAbortsRef.current.delete(controller);
    }
  };
  const verification = unconfirmed && (
    <div className="order-first max-h-[25dvh] basis-full space-y-1 overflow-y-auto text-left text-sm [overflow-wrap:anywhere]">
      <p role="alert" className="text-destructive">{t("policyRecovery.writeUnknown")}</p>
      <p>{t("accessRecovery.readBeforeResume")}</p>
      <p>{t("accessRecovery.discardUnknown")}</p>
      <Button type="button" variant="outline" size="sm" disabled={unconfirmed.status === "loading"} onClick={() => void checkUnconfirmed()}>{t("policyRecovery.checkSaved")}</Button>
      {unconfirmed.status === "loading" && <p role="status">{t("common.loading")}</p>}
      {unconfirmed.status === "error" && <p role="alert">{t("policies.loadFailed")}</p>}
      {unconfirmed.status === "ready" && <div>
        <p>{t("policyRecovery.checkHint")}</p>
        {!unconfirmed.matches.length && <p>{t("policyRecovery.noMatch")}</p>}
        {unconfirmed.matches.map((item) => (
          <div key={item.id}>
            <p>#{item.id} · {item.name} · {item.cron} · {item.sourcePath || "—"} → {item.targetPath}</p>
            <p>{t("policyRecovery.savedBindings", {
              profile: item.appProfile || "—", credential: item.appCredentialId ?? "—", escalation: item.escalationPolicyId ?? "—",
            })}</p>
          </div>
        ))}
        <Button type="button" variant="outline" size="sm" onClick={() => { unconfirmedRef.current = false; setUnconfirmed(null); }}>{t("accessRecovery.resumeEditing")}</Button>
      </div>}
    </div>
  );

  const onDelete = async (policy: PolicyRecord) => {
    if (authIdentityRef.current.role !== "admin") return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    const controller = new AbortController();
    operationAbortsRef.current.add(controller);
    try {
      const ok = await confirmRef.current({
        title: t('policies.confirmDelete'),
        description: t('policies.confirmDeleteDesc', { name: policy.name }),
        confirmText: t('common.delete'),
        tone: "destructive",
      });
      if (!ok || controller.signal.aborted || !isCurrentSession(generation)) {
        return;
      }
      try {
        await deletePolicy(policy.id);
        if (controller.signal.aborted || !isCurrentSession(generation)) return;
        toast.success(t('policies.deleteSuccess', { name: policy.name }));
      } catch (error) {
        if (controller.signal.aborted || !isCurrentSession(generation)) return;
        toast.error(getErrorMessage(error));
      }
    } finally {
      operationAbortsRef.current.delete(controller);
    }
  };

  const onTogglePolicy = async (policy: PolicyRecord) => {
    if (authIdentityRef.current.role !== "admin") return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    const controller = new AbortController();
    operationAbortsRef.current.add(controller);
    try {
      await togglePolicy(policy.id);
      if (controller.signal.aborted || !isCurrentSession(generation)) return;
      toast.success(t('policies.toggleSuccess', { name: policy.name, action: policy.enabled ? t('common.disable') : t('common.enable') }));
    } catch (error) {
      if (controller.signal.aborted || !isCurrentSession(generation)) return;
      toast.error(getErrorMessage(error));
    } finally {
      operationAbortsRef.current.delete(controller);
    }
  };

  const onCloneFromTemplate = async (policy: PolicyRecord) => {
    if (authIdentityRef.current.role !== "admin") return;
    const requestToken = authIdentityRef.current.token;
    if (!requestToken) return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    const controller = new AbortController();
    operationAbortsRef.current.add(controller);
    try {
      await apiClient.clonePolicyFromTemplate(requestToken, policy.id);
      if (controller.signal.aborted || !isCurrentSession(generation)) return;
      toast.success(t('policies.cloneSuccess', { name: policy.name }));
      void refreshPolicies();
    } catch (error) {
      if (controller.signal.aborted || !isCurrentSession(generation)) return;
      toast.error(getErrorMessage(error));
    } finally {
      operationAbortsRef.current.delete(controller);
    }
  };

  const tableColumnCount = canManagePolicies ? 9 : 7;
  const inventoryEmpty = inventoryTrustworthy && !policiesLoading && policies.length === 0;
  const activeDisplay = inventoryTrustworthy ? activeCount : "—";
  const disabledDisplay = inventoryTrustworthy ? disabledCount : "—";
  const filteredDisplay = inventoryTrustworthy ? filteredPolicies.length : "—";

  return (
    <div className="animate-fade-in space-y-5">
      <AccessReturn />
      <PageHero
        title={t("policies.pageTitle")}
        meta={
          <>
            <Badge tone={inventoryTrustworthy && activeCount > 0 ? "success" : "neutral"}>
              {t("policies.enabledCount", { count: activeDisplay })}
            </Badge>
            <Badge tone={inventoryTrustworthy && disabledCount > 0 ? "warning" : "neutral"}>
              {t("policies.disabledCount", { count: disabledDisplay })}
            </Badge>
            <Badge tone="neutral">
              {t("policies.filteredCount", { count: filteredDisplay })}
            </Badge>
          </>
        }
        actions={canManagePolicies ? (
          <Button size="sm" onClick={openCreateDialog}>
            <Plus className="mr-1 size-4" aria-hidden="true" />
            {t('policies.addPolicy')}
          </Button>
        ) : null}
      />

      {needsPreparation ? (
        <InlineAlert tone="warning" title={t("policies.prepare.title", { name: needsPreparation.name })}>
          <p>{t("policies.prepare.description")}</p>
          <div className="mt-2 flex flex-wrap gap-2">
            <Button size="sm" asChild>
              <Link to={policyRelatedTasksHref(needsPreparation.id)}>{t("policies.prepare.action")}</Link>
            </Button>
            <Button size="sm" variant="outline" onClick={() => setNeedsPreparation(null)}>
              {t("policies.prepare.later")}
            </Button>
          </div>
        </InlineAlert>
      ) : null}

      <DataSurface>
        <DataSurfaceToolbar className="space-y-4">
          {canManagePolicies && selectedIds.length > 0 ? (
            <div className="flex flex-wrap items-center justify-between gap-4">
              <div className="flex flex-wrap items-center gap-2">
                <Button size="sm" variant="outline" onClick={() => void handleBatchToggle(true)}>
                  {t('policies.batchEnableCount', { count: selectedIds.length })}
                </Button>
                <Button size="sm" variant="outline" onClick={() => void handleBatchToggle(false)}>
                  {t('policies.batchDisableCount', { count: selectedIds.length })}
                </Button>
                <Button size="sm" variant="ghost" onClick={() => setSelectedPolicyIds([])}>
                  {t('policies.clearSelection')}
                </Button>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Badge tone="neutral">{t('policies.selectedCount', { count: selectedIds.length })}</Badge>
              </div>
            </div>
          ) : null}
          {targeting ? (
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-border bg-secondary/40 px-3 py-2">
              {policyIdTarget === "invalid" ? (
                <p className="min-w-0 text-sm text-muted-foreground">{t("policies.target.invalid")}</p>
              ) : policiesError ? null : (
                <p className="min-w-0 text-sm text-muted-foreground">
                  {showMissingTarget
                    ? t("policies.target.missing")
                    : locatedPolicy
                      ? t("policies.target.located", { name: locatedPolicy.name, id: locatedPolicy.id })
                      : t("policies.loadingTitle")}
                </p>
              )}
              <Button size="sm" variant="outline" onClick={showAllPolicies}>
                {t("policies.target.showAll")}
              </Button>
            </div>
          ) : (
            <PoliciesFilters
              keyword={keyword}
              setKeyword={setKeyword}
              resetFilters={resetFilters}
            />
          )}
        </DataSurfaceToolbar>

        <DataSurfaceContent className="space-y-4">
          {showTargetHeading && locatedPolicy ? (
            <h2
              ref={targetHeadingRef}
              tabIndex={-1}
              className="rounded-sm text-base font-semibold leading-snug text-foreground outline-none focus:ring-2 focus:ring-ring"
            >
              {t("policies.target.located", { name: locatedPolicy.name, id: locatedPolicy.id })}
            </h2>
          ) : null}
          {showMissingTarget ? (
            <InlineAlert tone="warning" title={t("policies.target.missing")}>
              <Button size="sm" variant="outline" onClick={showAllPolicies}>
                {t("policies.target.showAll")}
              </Button>
            </InlineAlert>
          ) : null}
          {policiesError ? (
            <InventoryRetryAlert error={policiesError} onRetry={() => { void refreshPolicies(); }} />
          ) : null}
          {loading ? (
            <LoadingState
              title={t('policies.loadingTitle')}
              description={t('policies.loadingDesc')}
              rows={3}
            />
          ) : null}

          {/* 小屏卡片，大屏表格 */}
          <div className="grid gap-3 sm:grid-cols-2 md:hidden">
            {pagedPolicies.map((policy) => (
              <PolicyCard
                key={policy.id}
                policy={policy}
                nodes={nodes}
                canManagePolicies={canManagePolicies}
                selected={selectedIds.includes(policy.id)}
                headingLevel={showTargetHeading ? "h3" : "h2"}
                onToggleSelect={togglePolicySelection}
                onEdit={openEditDialog}
                onDelete={onDelete}
                onToggle={onTogglePolicy}
                onCloneFromTemplate={onCloneFromTemplate}
              />
            ))}

            {!loading && !requestFailed && policyIdTarget === null && !filteredPolicies.length ? (
              <EmptyState
                as="h2"
                className="md:col-span-2 lg:col-span-3"
                title={t(inventoryEmpty ? 'policies.inventoryEmptyTitle' : 'policies.noMatches')}
                description={t(inventoryEmpty ? 'policies.inventoryEmptyDesc' : 'policies.noMatchDescAlt')}
                action={(
                  !inventoryEmpty || canManagePolicies ? (
                    <div className="flex flex-wrap items-center justify-center gap-2">
                      {!inventoryEmpty ? (
                        <Button size="sm" variant="outline" onClick={resetFilters}>
                          {t('policies.clearFilter')}
                        </Button>
                      ) : null}
                      {canManagePolicies ? (
                        <Button size="sm" onClick={openCreateDialog}>
                          <Plus className="mr-1 size-4" aria-hidden="true" />
                          {t('policies.addPolicy')}
                        </Button>
                      ) : null}
                    </div>
                  ) : undefined
                )}
              />
            ) : null}
            <Pagination
              className="col-span-full"
              page={page}
              pageSize={pageSize}
              total={filteredTotal}
              onPageChange={setPage}
              onPageSizeChange={setPageSize}
            />
          </div>

          <div
            role="region"
            // Keyboard focus enables native horizontal scrolling.
            // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
            tabIndex={0}
            aria-label={t("policies.tableRegionAriaLabel")}
            className="hidden overflow-x-auto rounded-md border border-border md:block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
          >
            <table className="w-full min-w-[980px] text-left text-sm">
              <thead>
                <tr className="border-b border-border bg-secondary text-mini uppercase tracking-wide text-muted-foreground">
                  {canManagePolicies ? (
                    <th scope="col" className="w-10 px-3 py-2.5">
                      <input
                        type="checkbox"
                        className="size-4 accent-primary rounded-sm"
                        checked={pagedPolicies.length > 0 && pagedPolicies.every((p) => selectedIds.includes(p.id))}
                        onChange={(e) => {
                          if (authIdentityRef.current.role !== "admin") return;
                          if (targetPolicyId !== null) {
                            setSelectedPolicyIds(
                              e.target.checked && pagedPolicies.some((policy) => policy.id === targetPolicyId)
                                ? [targetPolicyId]
                                : [],
                            );
                            return;
                          }
                          if (e.target.checked) {
                            setSelectedPolicyIds((prev) => Array.from(new Set([...prev, ...pagedPolicies.map((p) => p.id)])));
                          } else {
                            const pagedIds = new Set(pagedPolicies.map((p) => p.id));
                            setSelectedPolicyIds((prev) => prev.filter((id) => !pagedIds.has(id)));
                          }
                        }}
                        aria-label={t('policies.selectAllAriaLabel')}
                      />
                    </th>
                  ) : null}
                  <th scope="col" className="px-3 py-2.5">{t('policies.columnName')}</th>
                  <th scope="col" className="px-3 py-2.5">{t('policies.columnCron')}</th>
                  <th scope="col" className="px-3 py-2.5">{t('policies.columnSource')}</th>
                  <th scope="col" className="px-3 py-2.5">{t('policies.columnTarget')}</th>
                  <th scope="col" className="px-3 py-2.5">{t('policies.columnNodes')}</th>
                  <th scope="col" className="px-3 py-2.5">{t('policies.columnLatestDrill')}</th>
                  <th scope="col" className="px-3 py-2.5">{t('policies.columnStatus')}</th>
                  {canManagePolicies ? (
                    <th scope="col" className="px-3 py-2.5 text-right">{t('policies.columnActions')}</th>
                  ) : null}
                </tr>
              </thead>
              <tbody>
                {filteredPolicies.length ? (
                  pagedPolicies.map((policy) => (
                    <tr key={policy.id} className="border-b border-border transition-colors duration-200 ease-out hover:bg-accent">
                      {canManagePolicies ? (
                        <td className="px-3 py-2.5">
                          <input
                            type="checkbox"
                            className="size-4 accent-primary rounded-sm"
                            checked={selectedIds.includes(policy.id)}
                            onChange={(e) => togglePolicySelection(policy.id, e.target.checked)}
                            aria-label={t('policies.selectAriaLabel', { name: policy.name })}
                          />
                        </td>
                      ) : null}
                      <td className="px-3 py-2.5">
                        <div className="flex items-center gap-1.5">
                          <p className="font-medium">{policy.name}</p>
                          {policy.isTemplate && <Badge tone="neutral">{t('policies.template')}</Badge>}
                        </div>
                        <p className="text-xs text-muted-foreground">{t('policies.threshold', { value: policy.criticalThreshold })}</p>
                      </td>
                      <td className="px-3 py-2.5">
                        <p className="font-mono text-xs">{policy.cron}</p>
                        {(() => {
                          const cronDesc = policyCronDescription(policy);
                          return cronDesc ? <p className="text-xs text-muted-foreground">{cronDesc}</p> : null;
                        })()}
                      </td>
                      <td className="px-3 py-2.5 text-muted-foreground">
                        <PolicySource policy={policy} pathText={policy.sourcePath} />
                      </td>
                      <td className="px-3 py-2.5 text-muted-foreground">{policy.targetPath}</td>
                      <td className="px-3 py-2.5 text-muted-foreground">
                        {t('policies.nodeCount', { selected: policy.nodeIds?.length ?? 0, total: nodes?.length ?? 0 })}
                      </td>
                      <td className="px-3 py-2.5">
                        {policy.latestDrill ? (
                          <div className="space-y-1 text-xs">
                            <Badge tone={drillTone(policy.latestDrill.status)} className="w-fit">
                              <ShieldCheck className="size-3" aria-hidden="true" />
                              {t(`policies.drillStatus.${policy.latestDrill.status}`)}
                            </Badge>
                            <p className="text-muted-foreground">
                              {t('policies.latestDrillTime', { time: policy.latestDrill.finishedAt || policy.latestDrill.startedAt || '-' })}
                            </p>
                            <p className="text-muted-foreground">
                              {t('policies.latestDrillDuration', { duration: formatDuration(policy.latestDrill.durationMs) })}
                            </p>
                            {policy.latestDrill.failedStep ? (
                              <p className="text-destructive">
                                {t('policies.latestDrillFailedStep', { step: t(`policies.drillFailedStep.${policy.latestDrill.failedStep}`, { defaultValue: policy.latestDrill.failedStep }) })}
                              </p>
                            ) : null}
                          </div>
                        ) : (
                          <span className="text-xs text-muted-foreground">{t('policies.latestDrillNever')}</span>
                        )}
                      </td>
                      <td className="px-3 py-2.5">
                        {canManagePolicies ? (
                          <Switch
                            checked={policy.enabled}
                            aria-label={t('policies.toggleAriaLabel', { action: policy.enabled ? t('common.disable') : t('common.enable'), name: policy.name })}
                            onCheckedChange={() => void onTogglePolicy(policy)}
                          />
                        ) : (
                          <Badge tone={policy.enabled ? "success" : "neutral"}>
                            {policy.enabled ? t('common.enabled') : t('common.disabled')}
                          </Badge>
                        )}
                      </td>
                      {canManagePolicies ? (
                        <td className="px-3 py-2.5 text-right">
                          <div className="flex items-center justify-end gap-1">
                            {policy.isTemplate && (
                              <Button
                                variant="ghost"
                                size="icon"
                                className="size-8 text-muted-foreground hover:bg-accent hover:text-foreground"
                                onClick={() => void onCloneFromTemplate(policy)}
                                aria-label={t('policies.cloneAriaLabel', { name: policy.name })}
                              >
                                <Copy className="size-4" aria-hidden="true" />
                              </Button>
                            )}
                            <Button
                              variant="ghost"
                              size="icon"
                              className="size-8 text-muted-foreground hover:bg-accent hover:text-foreground"
                              onClick={(event) => openEditDialog(policy, event.currentTarget)}
                              aria-label={t('policies.editAriaLabel')}
                            >
                              <Wrench className="size-4" aria-hidden="true" />
                            </Button>
                            <Button
                              variant="ghost"
                              size="icon"
                              className="size-8 text-destructive/80 hover:bg-destructive/10 hover:text-destructive"
                              aria-label={t('policies.deleteAriaLabel', { name: policy.name })}
                              onClick={() => onDelete(policy)}
                            >
                              <Trash2 className="size-4" aria-hidden="true" />
                            </Button>
                          </div>
                        </td>
                      ) : null}
                    </tr>
                  ))
                ) : !loading && !requestFailed && policyIdTarget === null ? (
                  <tr>
                    <td colSpan={tableColumnCount} className="px-3 py-5">
                      <EmptyState
                        as="h2"
                        className="py-8"
                        title={t(inventoryEmpty ? 'policies.inventoryEmptyTitle' : 'policies.noMatches')}
                        description={t(inventoryEmpty ? 'policies.inventoryEmptyDesc' : 'policies.noMatchDescAlt')}
                        action={(
                          !inventoryEmpty || canManagePolicies ? (
                            <div className="flex flex-wrap items-center justify-center gap-2">
                              {!inventoryEmpty ? (
                                <Button size="sm" variant="outline" onClick={resetFilters}>
                                  {t('policies.clearFilter')}
                                </Button>
                              ) : null}
                              {canManagePolicies ? (
                                <Button size="sm" onClick={openCreateDialog}>
                                  <Plus className="mr-1 size-4" aria-hidden="true" />
                                  {t('policies.addPolicy')}
                                </Button>
                              ) : null}
                            </div>
                          ) : undefined
                        )}
                      />
                    </td>
                  </tr>
                ) : null}
              </tbody>
            </table>
            <Pagination
              className="mt-3 px-3 pb-2"
              page={page}
              pageSize={pageSize}
              total={filteredTotal}
              onPageChange={setPage}
              onPageSizeChange={setPageSize}
            />
          </div>
        </DataSurfaceContent>
      </DataSurface>

      {canManagePolicies ? (
        <PolicyEditorDialog
          open={editorOpen}
          onOpenChange={(open) => {
            if (open && authIdentityRef.current.role !== "admin") return;
            if (!open) {
              recoveryReadRef.current?.abort();
              recoveryReadRef.current = null;
              unconfirmedRef.current = false;
              setUnconfirmed(null);
              setInitialBackupScope(undefined);
              setEditingPolicy(null);
            }
            setEditorOpen(open);
          }}
          onCloseAutoFocus={editorOnCloseAutoFocus}
          editingPolicy={editingPolicy}
          initialBackupScope={initialBackupScope}
          returnTask={typeof returnTaskTarget === "number" ? returnTaskTarget : null}
          verification={verification}
          writeBlocked={Boolean(unconfirmed)}
          onSave={handleSave}
          nodes={nodes}
        />
      ) : null}

      {canManagePolicies ? <PolicyConfirmHost key={`${token}:${role}`} confirmRef={confirmRef} /> : null}
    </div>
  );
}
