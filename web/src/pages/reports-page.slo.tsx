import { useCallback, useEffect, useRef, useState } from "react";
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
  focusablePeerOf,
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
  const listRootRef = useRef<HTMLDivElement | null>(null);
  const mountedRef = useRef(true);
  useEffect(() => { mountedRef.current = true; return () => { mountedRef.current = false; }; }, []);
  const editOpenerRef = useRef<HTMLElement | null>(null);
  const createOnCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restoreDialogOpenerOrFallback(event, createOpenerRef.current, () => createFallbackRef.current);
  };
  const editOnCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restoreDialogOpenerOrFallback(
      event,
      editOpenerRef.current,
      (opener) =>
        focusablePeerOf(opener, "data-slo-edit-id", listRootRef.current)
        ?? createFallbackRef.current,
    );
  };
  // First paint must show loading (not empty) when a fetch is expected.
  const [loading, setLoading] = useState(() => Boolean(token));
  const [error, setError] = useState(false);

  const [reload, setReload] = useState(0);
  const { getCompliance, retryRow } = useSLOComplianceMap(token, rows, reload);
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
      tone: "destructive",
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
        <Card ref={listRootRef} className="overflow-hidden">
          <ul aria-label={t("slo.tabSLO")} className="space-y-3 p-3 md:hidden">
            {rows.map((row) => {
              const compliance = getCompliance(row);
              const measured = compliance.result?.status === "insufficient_data" ? null : compliance.result;
              return (
                <li
                  key={row.id}
                  className="space-y-3 rounded-lg border border-border bg-card p-3.5 text-sm"
                >
                  <div className="flex flex-wrap items-start justify-between gap-2">
                    <div className="min-w-0 flex-1">
                      <p className="break-words font-medium text-foreground">{row.name}</p>
                      <p className="mt-0.5 text-xs text-muted-foreground">
                        {t(METRIC_TYPES.find((m) => m.value === row.metricType)?.i18nKey ?? "")}
                      </p>
                    </div>
                    {!compliance.error ? (
                      <div className="shrink-0">
                        {compliance.loading ? (
                          <span className="text-xs text-muted-foreground">{t("common.loading")}</span>
                        ) : compliance.result ? (
                          <StatusBadge status={compliance.result.status} />
                        ) : (
                          <span className="text-xs text-muted-foreground">—</span>
                        )}
                      </div>
                    ) : null}
                  </div>

                  <dl className="grid grid-cols-3 gap-2 text-xs">
                    <div className="min-w-0">
                      <dt className="break-words text-muted-foreground">{t("slo.columns.threshold")}</dt>
                      <dd className="mt-0.5 font-medium tabular-nums text-foreground">
                        {(row.threshold * 100).toFixed(2)}%
                      </dd>
                    </div>
                    <div className="min-w-0">
                      <dt className="break-words text-muted-foreground">{t("slo.columns.observed")}</dt>
                      <dd className="mt-0.5 font-medium tabular-nums text-foreground">
                        {measured ? `${(measured.observed * 100).toFixed(2)}%` : "—"}
                      </dd>
                    </div>
                    <div className="min-w-0">
                      <dt className="break-words text-muted-foreground">{t("slo.columns.budget")}</dt>
                      <dd className="mt-0.5 font-medium tabular-nums text-foreground">
                        {measured ? `${measured.errorBudgetRemainingPct.toFixed(0)}%` : "—"}
                      </dd>
                    </div>
                  </dl>

                  {compliance.error ? (
                    <div
                      role="alert"
                      className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-destructive/30 bg-destructive/10 px-2.5 py-2 text-xs text-[hsl(var(--destructive-text))]"
                    >
                      <span>{t("slo.complianceLoadFailed")}</span>
                      <Button variant="outline" size="sm" onClick={() => retryRow(row)}>
                        {t("common.retry")}
                      </Button>
                    </div>
                  ) : null}

                  {isAdmin ? (
                    <div className="flex items-center justify-end gap-1 border-t border-border/70 pt-2">
                      <Button
                        variant="ghost"
                        size="icon"
                        className="size-8 text-muted-foreground hover:text-foreground"
                        data-slo-edit-id={row.id}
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
                  ) : null}
                </li>
              );
            })}
          </ul>

          <div
            role="region"
            aria-label={t("slo.tabSLO")}
            // Keyboard focus enables native horizontal scrolling, as on the audit tables.
            // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
            tabIndex={0}
            className="hidden overflow-x-auto rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring md:block"
          >
            <table className="w-full min-w-[720px] text-sm">
              <thead>
                <tr className="border-b border-border bg-muted/35 text-mini uppercase tracking-wide text-muted-foreground">
                  <th scope="col" className="min-w-[12rem] px-4 py-2.5 text-left font-medium">{t("slo.columns.name")}</th>
                  <th scope="col" className="whitespace-nowrap px-4 py-2.5 text-left font-medium">{t("slo.columns.type")}</th>
                  <th scope="col" className="whitespace-nowrap px-4 py-2.5 text-right font-medium">{t("slo.columns.threshold")}</th>
                  <th scope="col" className="whitespace-nowrap px-4 py-2.5 text-right font-medium">{t("slo.columns.observed")}</th>
                  <th scope="col" className="whitespace-nowrap px-4 py-2.5 text-right font-medium">{t("slo.columns.budget")}</th>
                  <th scope="col" className="whitespace-nowrap px-4 py-2.5 text-left font-medium">{t("slo.columns.status")}</th>
                  {isAdmin && (
                    <th scope="col" className="whitespace-nowrap px-4 py-2.5 text-right font-medium">{t("slo.columns.actions")}</th>
                  )}
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => {
                  const compliance = getCompliance(row);
                  const measured = compliance.result?.status === "insufficient_data" ? null : compliance.result;
                  return (
                    <tr key={row.id} className="border-b border-border transition-colors hover:bg-muted/30 last:border-0">
                      <td className="min-w-[12rem] px-4 py-2.5 text-left font-medium text-foreground">{row.name}</td>
                      <td className="whitespace-nowrap px-4 py-2.5 text-left text-muted-foreground">
                        {t(METRIC_TYPES.find((m) => m.value === row.metricType)?.i18nKey ?? "")}
                      </td>
                      <td className="whitespace-nowrap px-4 py-2.5 text-right tabular-nums">{(row.threshold * 100).toFixed(2)}%</td>
                      <td className="whitespace-nowrap px-4 py-2.5 text-right tabular-nums">
                        {measured ? `${(measured.observed * 100).toFixed(2)}%` : "—"}
                      </td>
                      <td className="whitespace-nowrap px-4 py-2.5 text-right tabular-nums">
                        {measured ? `${measured.errorBudgetRemainingPct.toFixed(0)}%` : "—"}
                      </td>
                      <td className="px-4 py-2.5 text-left">
                        <ComplianceStatusCell compliance={compliance} onRetry={() => retryRow(row)} />
                      </td>
                      {isAdmin && (
                        <td className="whitespace-nowrap px-4 py-2.5 text-right">
                          <div className="inline-flex items-center justify-end gap-1">
                            <Button
                              variant="ghost"
                              size="icon"
                              className="size-8 text-muted-foreground hover:text-foreground"
                              data-slo-edit-id={row.id}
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

type ComplianceEntry = {
  result: SLOComplianceResult | null;
  loading: boolean;
  error: boolean;
};

function useSLOComplianceMap(
  token: string | null,
  rows: SLODefinition[],
  listReload: number,
) {
  const [state, setState] = useState<{
    epoch: number;
    byId: Record<number, ComplianceEntry>;
  }>({ epoch: listReload, byId: {} });
  const controllersRef = useRef<Map<number, AbortController>>(new Map());
  const epochRef = useRef(listReload);

  const fetchOne = useCallback(
    (row: SLODefinition, currentToken: string, expectedEpoch: number) => {
      controllersRef.current.get(row.id)?.abort();
      const controller = new AbortController();
      controllersRef.current.set(row.id, controller);
      void apiClient
        .getSLOCompliance(currentToken, row.id, { signal: controller.signal })
        .then((value) => {
          if (controller.signal.aborted || epochRef.current !== expectedEpoch) return;
          setState((prev) =>
            prev.epoch > expectedEpoch
              ? prev
              : {
                  epoch: expectedEpoch,
                  byId: {
                    ...(prev.epoch === expectedEpoch ? prev.byId : {}),
                    [row.id]: { result: value, loading: false, error: false },
                  },
                },
          );
        })
        .catch(() => {
          if (controller.signal.aborted || epochRef.current !== expectedEpoch) return;
          setState((prev) =>
            prev.epoch > expectedEpoch
              ? prev
              : {
                  epoch: expectedEpoch,
                  byId: {
                    ...(prev.epoch === expectedEpoch ? prev.byId : {}),
                    [row.id]: { result: null, loading: false, error: true },
                  },
                },
          );
        });
    },
    [],
  );

  useEffect(() => {
    epochRef.current = listReload;
    const controllers = controllersRef.current;
    for (const controller of controllers.values()) controller.abort();
    controllers.clear();

    if (!token || rows.length === 0) return;
    for (const row of rows) {
      if (row.enabled) fetchOne(row, token, listReload);
    }
    return () => {
      for (const controller of controllers.values()) controller.abort();
      controllers.clear();
    };
  }, [token, rows, listReload, fetchOne]);

  const retryRow = useCallback(
    (row: SLODefinition) => {
      if (!token || !row.enabled) return;
      setState((prev) => ({
        epoch: listReload,
        byId: {
          ...(prev.epoch === listReload ? prev.byId : {}),
          [row.id]: { result: null, loading: true, error: false },
        },
      }));
      fetchOne(row, token, listReload);
    },
    [token, listReload, fetchOne],
  );

  const getCompliance = (row: SLODefinition): ComplianceEntry => {
    if (state.epoch === listReload && state.byId[row.id]) {
      return state.byId[row.id];
    }
    return { result: null, loading: Boolean(token && row.enabled), error: false };
  };

  return { getCompliance, retryRow };
}

function ComplianceStatusCell({
  compliance,
  onRetry,
}: {
  compliance: ComplianceEntry;
  onRetry: () => void;
}) {
  const { t } = useTranslation();
  if (compliance.loading) {
    return <span className="text-muted-foreground">{t("common.loading")}</span>;
  }
  if (compliance.error) {
    return (
      <span role="alert" className="inline-flex flex-wrap items-center gap-2 text-[hsl(var(--destructive-text))]">
        {t("slo.complianceLoadFailed")}
        <Button variant="outline" size="sm" onClick={onRetry}>
          {t("common.retry")}
        </Button>
      </span>
    );
  }
  if (compliance.result) {
    return <StatusBadge status={compliance.result.status} />;
  }
  return <>—</>;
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
