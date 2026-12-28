import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Plus, Pencil, Target, Trash2 } from "lucide-react";
import { useAuth } from "@/context/auth-context.hooks";
import { useReadScope } from "@/hooks/use-read-scope";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadingState } from "@/components/ui/loading-state";
import { ReportSaveReview } from "@/components/report-save-review";
import { ApiError } from "@/lib/api/core";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Select } from "@/components/ui/select";
import { Badge } from "@/components/ui/badge";
import { TagChips } from "@/components/ui/tag-chips";
import {
  dialogOpenerFromTarget,
  restoreDialogOpenerOrFallback,
} from "@/components/ui/dialog-opener";
import { FormDialog, type DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { toast } from "@/components/ui/toast-sonner";
import { apiClient } from "@/lib/api/client";
import { createEscalationApi } from "@/lib/api/escalation";
import {
  parseSLOTags,
  type SLOInput,
} from "@/lib/api/slo";
import { useConfirm } from "@/hooks/use-confirm";
import type { EscalationPolicy, SLODefinition, SLOComplianceResult, SLOMetricType, SLOSummary } from "@/types/domain";

const escalationApi = createEscalationApi();

const METRIC_TYPES = [
  { value: "success_rate", i18nKey: "slo.metricType.successRate" },
] as const;

export function SLOPanel() {
  const { token, role } = useAuth();
  const scope = useReadScope(token);
  if (scope.transitioning) return <LoadingState />;
  return <SLOPanelSession key={`${scope.key}:${role}`} />;
}

function SLOPanelSession() {
  const { t } = useTranslation();
  const { token, role } = useAuth();
  const { confirm, dialog } = useConfirm();
  const isAdmin = role === "admin";
  const [rows, setRows] = useState<SLODefinition[]>([]);
  const [summary, setSummary] = useState<SLOSummary | null>(null);
  const [summaryLoading, setSummaryLoading] = useState(Boolean(token));
  const [summaryError, setSummaryError] = useState(false);
  const [summaryReload, setSummaryReload] = useState(0);
  const [deleteUnknown, setDeleteUnknown] = useState<number[]>([]);
  const [createOpen, setCreateOpen] = useState(false);
  const [editing, setEditing] = useState<SLODefinition | null>(null);
  const createOpenerRef = useRef<HTMLElement | null>(null);
  const createFallbackRef = useRef<HTMLButtonElement | null>(null);
  const mountedRef = useRef(true);
  useEffect(() => { mountedRef.current = true; return () => { mountedRef.current = false; }; }, []);
  const editOpenerRef = useRef<HTMLElement | null>(null);
  const createOnCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restoreDialogOpenerOrFallback(event, createOpenerRef.current, () => createFallbackRef.current);
  };
  const editOnCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restoreDialogOpenerOrFallback(event, editOpenerRef.current, () => createFallbackRef.current);
  };
  // First paint must show loading (not empty) when a fetch is expected.
  const [loading, setLoading] = useState(() => Boolean(token));
  const [error, setError] = useState(false);

  const [reload, setReload] = useState(0);
  const refreshList = () => { setLoading(Boolean(token)); setError(false); setRows([]); setReload((value) => value + 1); };
  const refreshSummary = () => { setSummaryLoading(Boolean(token)); setSummaryError(false); setSummary(null); setSummaryReload((value) => value + 1); };
  const refresh = () => { refreshList(); refreshSummary(); };

  useEffect(() => {
    if (!token) return;
    const controller = new AbortController();
    void apiClient.listSLOs(token, { signal: controller.signal })
      .then((list) => { if (!controller.signal.aborted) { setRows(list); setDeleteUnknown([]); } })
      .catch(() => { if (!controller.signal.aborted) { setRows([]); setError(true); } })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [token, reload]);

  useEffect(() => {
    if (!token) return;
    const controller = new AbortController();
    void apiClient.getSLOSummary(token, { signal: controller.signal })
      .then((value) => { if (!controller.signal.aborted) setSummary(value); })
      .catch(() => { if (!controller.signal.aborted) { setSummary(null); setSummaryError(true); } })
      .finally(() => { if (!controller.signal.aborted) setSummaryLoading(false); });
    return () => controller.abort();
  }, [token, summaryReload]);

  const handleDelete = async (row: SLODefinition) => {
    if (!token || deleteUnknown.includes(row.id)) return;
    const ok = await confirm({
      title: t("slo.deleteConfirm", { name: row.name }),
      description: t("common.irreversible"),
    });
    if (!ok || !mountedRef.current) return;
    try {
      await apiClient.deleteSLO(token, row.id);
      if (!mountedRef.current) return;
      toast.success(t("common.success"));
      refresh();
    } catch {
      if (!mountedRef.current) return;
      setDeleteUnknown((previous) => [...previous, row.id]);
      toast.error(t("slo.writeUnknown"));
    }
  };

  return (
    <>
      {/* Header row: title + subtitle + actions */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="text-xl font-semibold">{t("slo.tabSLO")}</h2>
          {summaryLoading && <LoadingState title={t("common.loading")} rows={1} />}
          {summaryError && <div role="alert" className="text-sm text-destructive">{t("slo.summaryLoadFailed")} <Button variant="outline" size="sm" onClick={refreshSummary}>{t("common.retry")}</Button></div>}
          {summary && !summaryLoading && !summaryError && (
            <p className="mt-0.5 text-sm text-muted-foreground">
              {t("slo.summary.assessed")}: {summary.total} · {t("slo.summary.healthy")}: {summary.healthy} · {t("slo.summary.warning")}: {summary.warning} · {t("slo.summary.breached")}: {summary.breached} · {t("slo.summary.insufficient")}: {summary.insufficient}
            </p>
          )}
        </div>
        <div className="flex items-center gap-2">
          {isAdmin && (
            <Button ref={createFallbackRef} size="sm" onClick={(event) => {
              createOpenerRef.current = dialogOpenerFromTarget(event.currentTarget);
              setCreateOpen(true);
            }}>
              <Plus className="mr-1.5 size-4" aria-hidden="true" />
              {t("slo.new")}
            </Button>
          )}
          <Button variant="outline" size="sm" onClick={refresh} disabled={loading || summaryLoading}>{t("common.refresh")}</Button>
        </div>
      </div>

      {deleteUnknown.length > 0 && <div role="alert" className="text-sm text-destructive">{t("slo.writeUnknown")} <Button variant="outline" size="sm" onClick={refresh}>{t("common.refresh")}</Button></div>}
      {loading ? (
        <LoadingState title={t("common.loading")} rows={3} />
      ) : null}
      {error && !loading ? (
        <div className="text-sm text-destructive" role="alert">{t("slo.listLoadFailed")} <Button variant="outline" size="sm" onClick={refreshList}>{t("common.retry")}</Button></div>
      ) : null}

      {/* Empty only when loaded successfully with zero rows — never alongside error */}
      {token && !loading && !error && rows.length === 0 ? (
        <EmptyState
          icon={Target}
          title={t("slo.panelEmpty")}
        />
      ) : token && !loading && !error && rows.length > 0 ? (
        <Card>
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="border-b border-border/40 text-left text-xs uppercase text-muted-foreground">
                  <th className="px-4 py-2 font-medium">{t("slo.columns.name")}</th>
                  <th className="px-4 py-2 font-medium">{t("slo.columns.type")}</th>
                  <th className="px-4 py-2 font-medium">{t("slo.columns.threshold")}</th>
                  <th className="px-4 py-2 font-medium">{t("slo.columns.observed")}</th>
                  <th className="px-4 py-2 font-medium">{t("slo.columns.budget")}</th>
                  <th className="px-4 py-2 font-medium">{t("slo.columns.status")}</th>
                  {isAdmin && <th className="px-4 py-2 font-medium">{t("slo.columns.actions")}</th>}
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => {
                  return (
                    <tr key={row.id} className="border-b border-border/20 last:border-0">
                      <td className="px-4 py-2">{row.name}</td>
                      <td className="px-4 py-2 text-muted-foreground">
                        {t(METRIC_TYPES.find((m) => m.value === row.metricType)?.i18nKey ?? "")}
                      </td>
                      <td className="px-4 py-2 tabular-nums">{(row.threshold * 100).toFixed(2)}%</td>
                      <ComplianceCells key={`${row.id}:${reload}`} token={token} row={row} />
                      {isAdmin && (
                        <td className="px-4 py-2">
                          <div className="flex items-center gap-1">
                            <Button
                              variant="ghost"
                              size="icon"
                              className="size-8 text-muted-foreground hover:text-foreground"
                              title={t("common.edit")}
                              aria-label={t("common.edit")}
                              onClick={(event) => {
                                editOpenerRef.current = dialogOpenerFromTarget(event.currentTarget);
                                setEditing(row);
                              }}
                            >
                              <Pencil className="size-4" aria-hidden="true" />
                            </Button>
                            <Button
                              variant="ghost"
                              size="icon"
                              className="size-8 text-destructive/80 hover:text-destructive"
                              title={t("slo.delete")}
                              aria-label={t("slo.delete")}
                              disabled={deleteUnknown.includes(row.id)}
                              onClick={() => void handleDelete(row)}
                            >
                              <Trash2 className="size-4" aria-hidden="true" />
                            </Button>
                          </div>
                        </td>
                      )}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </Card>
      ) : null}

      {dialog}

      {/* Dialogs */}
      <SLODialog
        open={createOpen}
        onOpenChange={setCreateOpen}
        onCloseAutoFocus={createOnCloseAutoFocus}
        onSubmitted={() => {
          setCreateOpen(false);
          void refresh();
        }}
      />
      <SLODialog
        open={editing !== null}
        onOpenChange={(open) => {
          if (!open) setEditing(null);
        }}
        onCloseAutoFocus={editOnCloseAutoFocus}
        existing={editing}
        onSubmitted={() => {
          setEditing(null);
          void refresh();
        }}
      />
    </>
  );
}

function ComplianceCells({ token, row }: { token: string | null; row: SLODefinition }) {
  const { t } = useTranslation();
  const [result, setResult] = useState<SLOComplianceResult | null>(null);
  const [loading, setLoading] = useState(Boolean(token && row.enabled));
  const [error, setError] = useState(false);
  const [reload, setReload] = useState(0);
  useEffect(() => {
    if (!token || !row.enabled) return;
    const controller = new AbortController();
    void apiClient.getSLOCompliance(token, row.id, { signal: controller.signal })
      .then((value) => { if (!controller.signal.aborted) setResult(value); })
      .catch(() => { if (!controller.signal.aborted) { setResult(null); setError(true); } })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [token, row.id, row.enabled, reload]);
  const retry = () => { setLoading(true); setError(false); setResult(null); setReload((value) => value + 1); };
  return <>
    <td className="px-4 py-2 tabular-nums">{result ? `${(result.observed * 100).toFixed(2)}%` : "—"}</td>
    <td className="px-4 py-2 tabular-nums">{result ? `${result.errorBudgetRemainingPct.toFixed(0)}%` : "—"}</td>
    <td className="px-4 py-2">
      {loading ? <span>{t("common.loading")}</span> : error ? <span role="alert" className="text-destructive">{t("slo.complianceLoadFailed")} <Button variant="outline" size="sm" onClick={retry}>{t("common.retry")}</Button></span> : result ? <StatusBadge status={result.status} /> : "—"}
    </td>
  </>;
}

function StatusBadge({ status }: { status: string }) {
  const { t } = useTranslation();
  const label = t(
    `slo.status.${status === "insufficient_data" ? "insufficient" : status}`
  );
  const tone =
    status === "healthy"
      ? "success"
      : status === "warning"
        ? "warning"
        : status === "breached"
          ? "destructive"
          : "neutral";
  return <Badge tone={tone as "success" | "warning" | "destructive" | "neutral"}>{label}</Badge>;
}

function SLODialog(props: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  existing?: SLODefinition | null;
  onSubmitted: () => void;
  onCloseAutoFocus?: DialogCloseAutoFocus;
}) {
  return props.open ? <SLODialogSession key={props.existing?.id ?? "new"} {...props} /> : null;
}

function SLODialogSession({
  open,
  onOpenChange,
  existing,
  onSubmitted,
  onCloseAutoFocus,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  existing?: SLODefinition | null;
  onSubmitted: () => void;
  onCloseAutoFocus?: DialogCloseAutoFocus;
}) {
  const { t } = useTranslation();
  const { token } = useAuth();
  const [name, setName] = useState(existing?.name ?? "");
  const [metricType, setMetricType] = useState<SLOMetricType>(existing?.metricType ?? "success_rate");
  const [tags, setTags] = useState<string[]>(existing ? parseSLOTags(existing) : []);
  const [threshold, setThreshold] = useState(existing ? (existing.threshold * 100).toString() : "99");
  const [windowDays] = useState(existing?.windowDays ?? 28);
  const [enabled, setEnabled] = useState(existing?.enabled ?? true);
  const [escalationPolicyId, setEscalationPolicyId] = useState<number | null>(existing?.escalationPolicyId ?? null);
  const [escalationPolicies, setEscalationPolicies] = useState<EscalationPolicy[]>([]);
  const [saving, setSaving] = useState(false);
  const [uncertain, setUncertain] = useState<{ id?: number; name: string } | null>(null);
  const [rejected, setRejected] = useState(false);
  const needsRefresh = useRef(false);
  const writeUnknown = uncertain !== null;
  const mountedRef = useRef(true);
  const reviewReadRef = useRef<AbortController | null>(null);
  useEffect(() => { mountedRef.current = true; return () => { mountedRef.current = false; reviewReadRef.current?.abort(); }; }, []);
  const [policiesLoading, setPoliciesLoading] = useState(Boolean(open && token));
  const [policiesError, setPoliciesError] = useState(false);
  const [policiesReload, setPoliciesReload] = useState(0);

  useEffect(() => {
    if (!open || !token) return;
    const controller = new AbortController();
    escalationApi.listEscalationPolicies(token, { signal: controller.signal })
      .then((list) => { if (!controller.signal.aborted) setEscalationPolicies(list.filter((p) => p.enabled || p.id === existing?.escalationPolicyId)); })
      .catch(() => { if (!controller.signal.aborted) { setEscalationPolicies([]); setPoliciesError(true); } })
      .finally(() => { if (!controller.signal.aborted) setPoliciesLoading(false); });
    return () => controller.abort();
  }, [open, token, existing?.escalationPolicyId, policiesReload]);

  const handleSubmit = async () => {
    if (!token || saving || writeUnknown || policiesLoading || policiesError) return;
    const n = parseFloat(threshold);
    if (!isFinite(n) || n <= 0 || n >= 100) {
      toast.error(t("slo.validationThreshold"));
      return;
    }
    const input: SLOInput = {
      name,
      metricType: metricType,
      matchTags: tags,
      threshold: n / 100,
      windowDays: windowDays,
      enabled,
      escalationPolicyId: escalationPolicyId,
    };
    setRejected(false);
    setSaving(true);
    try {
      if (existing) {
        await apiClient.updateSLO(token, existing.id, input);
      } else {
        await apiClient.createSLO(token, input);
      }
      if (!mountedRef.current) return;
      toast.success(t("common.success"));
      onSubmitted();
    } catch (error) {
      if (!mountedRef.current) return;
      if (error instanceof ApiError && [400, 422].includes(error.httpStatus ?? 0)) {
        setRejected(true);
      } else {
        needsRefresh.current = true;
        setUncertain({ id: existing?.id, name: input.name.trim() });
      }
    } finally {
      if (mountedRef.current) setSaving(false);
    }
  };

  return (
    <FormDialog
      open={open}
      onOpenChange={next => {
        if (!next && needsRefresh.current) onSubmitted();
        else onOpenChange(next);
      }}
      onCloseAutoFocus={onCloseAutoFocus}
      title={existing ? t("slo.edit") : t("slo.new")}
      description={existing ? t("slo.dialog.editDesc") : t("slo.dialog.createDesc")}
      size="md"
      saving={saving}
      lockWhileSaving
      submitDisabled={writeUnknown || policiesLoading || policiesError || !token}
      onSubmit={handleSubmit}
      submitLabel={existing ? t("slo.dialog.save") : t("slo.dialog.create")}
      savingLabel={existing ? t("slo.dialog.saving") : t("slo.dialog.creating")}
    >
      {rejected && <p role="alert">{t("reports.saveRejected")}</p>}
      {uncertain && token && <ReportSaveReview target={uncertain} read={() => {
        reviewReadRef.current?.abort();
        const controller = new AbortController();
        reviewReadRef.current = controller;
        return apiClient.listSLOs(token, { signal: controller.signal });
      }} onContinue={() => setUncertain(null)} />}
      <div className="space-y-1">
        <label htmlFor="slo-name" className="text-sm font-medium">
          {t("slo.dialog.name")}
        </label>
        <Input
          id="slo-name"
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
      </div>
      <div className="space-y-1">
        <label htmlFor="slo-type" className="text-sm font-medium">
          {t("slo.dialog.metricType")}
        </label>
        <Select
          id="slo-type"
          value={metricType}
          onChange={(e) => setMetricType(e.target.value as SLOMetricType)}
        >
          {METRIC_TYPES.map((m) => (
            <option key={m.value} value={m.value}>
              {t(m.i18nKey)}
            </option>
          ))}
        </Select>
      </div>
      <div className="space-y-1">
        <label id="slo-tags-label" className="text-sm font-medium">
          {t("slo.dialog.tags")}
        </label>
        <TagChips
          value={tags}
          onChange={setTags}
          placeholder={t("slo.dialog.tagsPlaceholder")}
          aria-labelledby="slo-tags-label"
        />
        <p className="mt-1 text-xs text-muted-foreground">{t("slo.dialog.tagsHint")}</p>
      </div>
      <div className="space-y-1">
        <label htmlFor="slo-threshold" className="text-sm font-medium">
          {t("slo.dialog.threshold")} ({t("slo.dialog.thresholdSuffix")})
        </label>
        <Input
          id="slo-threshold"
          type="number"
          step="0.01"
          value={threshold}
          onChange={(e) => setThreshold(e.target.value)}
        />
      </div>
      <div className="space-y-1">
        <label htmlFor="slo-escalation" className="text-sm font-medium">
          {t("escalation.tabTitle")}
        </label>
        {policiesLoading && <LoadingState title={t("common.loading")} rows={1} />}
        {policiesError && <div role="alert" className="text-sm text-destructive">{t("slo.policiesLoadFailed")} <Button type="button" variant="outline" size="sm" onClick={() => { setPoliciesLoading(true); setPoliciesError(false); setPoliciesReload((value) => value + 1); }}>{t("common.retry")}</Button></div>}
        {!policiesLoading && !policiesError && <Select
          id="slo-escalation"
          value={escalationPolicyId == null ? "" : String(escalationPolicyId)}
          onChange={(e) =>
            setEscalationPolicyId(e.target.value === "" ? null : Number(e.target.value))
          }
        >
          <option value="">{t("slo.noPolicy")}</option>
          {escalationPolicyId != null && !escalationPolicies.some((policy) => policy.id === escalationPolicyId) && (
            <option value={String(escalationPolicyId)}>{t("slo.policyUnavailable", { id: escalationPolicyId })}</option>
          )}
          {escalationPolicies.map((p) => (
            <option key={p.id} value={String(p.id)}>
              {p.name}
            </option>
          ))}
        </Select>}
      </div>
      <div className="flex items-center gap-2">
        <Switch id="slo-enabled" checked={enabled} onCheckedChange={setEnabled} />
        <label htmlFor="slo-enabled" className="text-sm font-medium">
          {t("slo.dialog.enabled")}
        </label>
      </div>
    </FormDialog>
  );
}
