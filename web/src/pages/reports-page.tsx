import React, {
  Suspense,
  useCallback,
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { useSearchParams } from "react-router-dom";
import { useTranslation } from "react-i18next";
import {
  BarChart3,
  ChevronDown,
  ChevronRight,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
  Zap,
} from "lucide-react";
import { useAuth } from "@/context/auth-context.hooks";
import { useReadScope } from "@/hooks/use-read-scope";
import { SLOPanel } from "./reports-page.slo";
import { formatDateOnly, formatTime } from "@/lib/api/core";
import {
  createReportsApi,
  type Report,
  type ReportConfig,
} from "@/lib/api/reports-api";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceHeader,
} from "@/components/ui/data-surface";
import { EmptyState } from "@/components/ui/empty-state";
import { LoadingState } from "@/components/ui/loading-state";
import { PageHero } from "@/components/ui/page-hero";
import { toast } from "@/components/ui/toast-sonner";
import {
  dialogOpenerFromTarget,
  restoreDialogOpenerOrFallback,
} from "@/components/ui/dialog-opener";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { useConfirm } from "@/hooks/use-confirm";
const ReportConfigDialog = React.lazy(() =>
  import("@/components/report-config-dialog").then(m => ({ default: m.ReportConfigDialog }))
);

const reportsApi = createReportsApi();
const REPORT_TABS = ["sla", "slo"] as const;
type ReportTab = (typeof REPORT_TABS)[number];
type GenerationState = "confirming" | "pending" | "unknown";

function formatDate(iso: string) {
  return formatDateOnly(iso);
}

function SuccessRateBadge({ rate }: { rate: number }) {
  const tone = rate >= 95 ? "success" : rate >= 80 ? "warning" : "destructive";
  return <Badge tone={tone}>{rate.toFixed(1)}%</Badge>;
}

function RecoveryObjectiveCard({
  title,
  actual,
  compliant,
  explanation,
}: {
  title: string;
  actual: number | null | undefined;
  compliant: boolean | null | undefined;
  explanation: string;
}) {
  const { t } = useTranslation();
  const hasActual = typeof actual === "number" && Number.isFinite(actual);
  const valueDisplay = hasActual ? String(actual) : t("reports.recoveryObjectives.unknown");

  let status: "compliant" | "nonCompliant" | "notAssessed";
  let tone: "success" | "destructive" | "neutral";

  if (compliant === true) {
    if (hasActual) {
      status = "compliant";
      tone = "success";
    } else {
      status = "notAssessed";
      tone = "neutral";
    }
  } else if (compliant === false) {
    status = "nonCompliant";
    tone = "destructive";
  } else {
    status = "notAssessed";
    tone = "neutral";
  }

  const showInsufficientEvidence = !hasActual && compliant === false;
  const statusLabel =
    status === "compliant"
      ? t("reports.recoveryObjectives.compliant")
      : status === "nonCompliant"
        ? t("reports.recoveryObjectives.nonCompliant")
        : t("reports.recoveryObjectives.notAssessed");

  return (
    <Card
      role="group"
      aria-label={title}
      className="flex flex-col justify-between border-border/60 bg-background/50"
    >
      <CardHeader className="flex flex-col gap-1.5 p-3.5 pb-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-xs font-medium text-foreground">{title}</span>
          <Badge tone={tone} dot={false}>{statusLabel}</Badge>
        </div>
        <div className="text-lg font-semibold tabular-nums text-foreground">
          {valueDisplay}
        </div>
        {showInsufficientEvidence && (
          <p className="text-xs text-[hsl(var(--destructive-text))]">
            {t("reports.recoveryObjectives.insufficientEvidence")}
          </p>
        )}
      </CardHeader>
      <CardContent className="p-3.5 pt-0">
        <p className="text-xs text-muted-foreground leading-relaxed">
          {explanation}
        </p>
      </CardContent>
    </Card>
  );
}

function ReportRow({ report }: { report: Report }) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);

  const topFailures = report.topFailures;

  return (
    <div className="border-b border-border/40 last:border-0">
      <button
        type="button"
        className="flex w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-muted/20"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
      >
        {open ? (
          <ChevronDown className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
        ) : (
          <ChevronRight className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
        )}
        <span className="flex-1 text-sm">
          {formatDate(report.periodStart)} — {formatDate(report.periodEnd)}
        </span>
        <span className="text-xs tabular-nums text-muted-foreground">
          {t("reports.generatedAt", { date: formatTime(report.generatedAt) })}
        </span>
        <SuccessRateBadge rate={report.successRate} />
        <span className="ml-3 text-xs tabular-nums text-muted-foreground">
          {t("reports.successRuns", {
            success: report.successRuns,
            total: report.totalRuns,
          })}
        </span>
        <span className="ml-3 text-xs tabular-nums text-muted-foreground">
          {t("reports.avgDuration", { ms: report.avgDurationMs })}
        </span>
      </button>

      {open && (
        <div className="overflow-x-auto px-6 pb-4 pt-2 text-sm text-muted-foreground">
          <div className="mb-4 grid gap-3">
            <RecoveryObjectiveCard
              title={t("reports.recoveryObjectives.actualRpo")}
              actual={report.actualRpoMinutes}
              compliant={report.rpoCompliant}
              explanation={t("reports.recoveryObjectives.rpoExplanation")}
            />
            <RecoveryObjectiveCard
              title={t("reports.recoveryObjectives.actualRto")}
              actual={report.actualRtoMinutes}
              compliant={report.rtoCompliant}
              explanation={t("reports.recoveryObjectives.rtoExplanation")}
            />
          </div>

          {topFailures.length > 0 ? (
            <div>
              <p className="mb-2 font-medium text-foreground">
                {t("reports.topFailures", { count: topFailures.length })}
              </p>
              <table className="w-full text-xs">
                <thead>
                  <tr className="border-b border-border/40 text-left">
                    <th scope="col" className="pb-1.5 pr-4">{t("reports.colNode")}</th>
                    <th scope="col" className="pb-1.5 pr-4">{t("reports.colTask")}</th>
                    <th scope="col" className="pb-1.5 pr-4">
                      {t("reports.colFailCount")}
                    </th>
                    <th scope="col" className="pb-1.5">{t("reports.colLastError")}</th>
                  </tr>
                </thead>
                <tbody>
                  {topFailures.map((f, i) => (
                    <tr
                      key={i}
                      className="border-b border-border/20 last:border-0"
                    >
                      <td className="max-w-[120px] truncate py-1 pr-4" title={f.nodeName}>{f.nodeName}</td>
                      <td className="max-w-[120px] truncate py-1 pr-4" title={f.taskName}>{f.taskName}</td>
                      <td className="py-1 pr-4 tabular-nums">{f.count}</td>
                      <td className="max-w-xs truncate py-1">
                        {f.lastErr || "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p>{t("reports.noFailures")}</p>
          )}
        </div>
      )}
    </div>
  );
}

function ConfigCard({
  cfg,
  isAdmin,
  token,
  onEdit,
  onDelete,
  onGenerate,
  generationState,
  generationVersion,
  onAllowGeneration,
}: {
  cfg: ReportConfig;
  isAdmin: boolean;
  token: string;
  onEdit: (cfg: ReportConfig, opener?: EventTarget | null) => void;
  onDelete: (id: number) => void;
  onGenerate: (cfg: ReportConfig) => void;
  generationState?: GenerationState;
  generationVersion: number;
  onAllowGeneration: (id: number) => void;
}) {
  const { t } = useTranslation();
  const [expanded, setExpanded] = useState(generationVersion > 0);
  const [revision, setRevision] = useState(0);
  const [reports, setReports] = useState<Report[] | null>(null);
  const [reportsError, setReportsError] = useState(false);
  const loadReports = () => {
    setReports(null);
    setReportsError(false);
    setRevision(value => value + 1);
  };
  useEffect(() => {
    if (!expanded) return;
    let active = true;
    void reportsApi.listReports(token, cfg.id).then(
      data => { if (active) setReports(data); },
      () => { if (active) setReportsError(true); },
    );
    return () => { active = false; };
  }, [token, cfg.id, expanded, revision]);
  const handleExpand = () => {
    if (expanded) {
      setReports(null);
      setReportsError(false);
    }
    setExpanded(!expanded);
  };

  const scopeLabel =
    cfg.scopeType === "all"
      ? t("reports.scopeLabels.all")
      : cfg.scopeType === "tag"
        ? t("reports.scopeTagValue", { value: cfg.scopeValue })
        : t("reports.scopeLabels.node_ids");

  return (
    <Card>
      <CardHeader className="flex flex-row items-start justify-between gap-2 pb-2">
        <div>
          <p className="font-semibold">{cfg.name}</p>
          <p className="mt-0.5 text-xs text-muted-foreground">
            {cfg.period === "weekly"
              ? t("reports.periodLabels.weekly")
              : t("reports.periodLabels.monthly")}{" "}
            · {scopeLabel} · {cfg.cron}
          </p>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <Badge tone={cfg.enabled ? "success" : "neutral"}>
            {cfg.enabled ? t("common.enabled") : t("common.disabled")}
          </Badge>
          {isAdmin && (
            <>
              <Button
                variant="ghost"
                size="icon"
                className="size-8 text-muted-foreground hover:text-foreground"
                title={t("reports.generateNow")}
                aria-label={t("reports.generateNow")}
                disabled={generationState !== undefined}
                onClick={() => onGenerate(cfg)}
              >
                {generationState === "pending" ? (
                  <RefreshCw className="size-4 animate-spin" aria-hidden="true" />
                ) : (
                  <Zap className="size-4" aria-hidden="true" />
                )}
              </Button>
              <Button
                variant="ghost"
                size="icon"
                className="size-8 text-muted-foreground hover:text-foreground"
                title={t("common.edit")}
                aria-label={t("common.edit")}
                onClick={(event) => onEdit(cfg, event.currentTarget)}
              >
                <Pencil className="size-4" aria-hidden="true" />
              </Button>
              <Button
                variant="ghost"
                size="icon"
                className="size-8 text-destructive/80 hover:text-destructive"
                title={t("reports.deleteConfig")}
                aria-label={t("reports.deleteConfig")}
                onClick={() => onDelete(cfg.id)}
              >
                <Trash2 className="size-4" aria-hidden="true" />
              </Button>
            </>
          )}
        </div>
      </CardHeader>

      <CardContent className="pt-0">
        {generationState === "unknown" && <p role="alert" className="mb-2 text-sm">{t("reports.generationUnknown")}</p>}
        {generationState === "unknown" && reports && expanded && (
          <div className="mb-2 text-sm">
            <p>{t("reports.generationReview")}</p>
            <Button variant="outline" size="sm" onClick={() => onAllowGeneration(cfg.id)}>{t("reports.generationAllowRetry")}</Button>
          </div>
        )}
        <button
          type="button"
          className="flex items-center gap-1.5 text-xs text-primary hover:underline"
          onClick={handleExpand}
          aria-expanded={expanded}
        >
          {expanded ? (
            <ChevronDown className="size-3.5" aria-hidden="true" />
          ) : (
            <ChevronRight className="size-3.5" aria-hidden="true" />
          )}
          {t("reports.historyReports")}
        </button>
        {expanded && reports && <Button variant="outline" size="sm" className="mt-2" onClick={() => void loadReports()}>{t("reports.refreshHistory")}</Button>}

        {expanded && (
          <div className="mt-2 overflow-hidden rounded-lg border border-border/50 bg-muted/10">
            {!reports && !reportsError ? (
              <LoadingState className="py-2" rows={2} title={t("common.loading")} />
            ) : reportsError ? (
              <div role="alert" className="space-y-2 p-4 text-sm text-destructive">
                <p>{t("reports.loadFailed")}</p>
                <Button variant="outline" size="sm" onClick={() => void loadReports()}>{t("common.retry")}</Button>
              </div>
            ) : reports && reports.length === 0 ? (
              <EmptyState
                className="rounded-none border-0 py-6"
                title={t("reports.noReportsHint")}
              />
            ) : (
              reports?.map((r) => <ReportRow key={r.id} report={r} />)
            )}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

function SLAContent() {
  const { token, role } = useAuth();
  const scope = useReadScope(token);
  if (scope.transitioning) return <LoadingState />;
  return <SLAContentSession key={`${scope.key}:${role}`} />;
}

function SLAContentSession() {
  const { t } = useTranslation();
  const { token, role } = useAuth();
  const isAdmin = role === "admin";
  const { confirm, dialog: confirmDialog } = useConfirm();
  const [configs, setConfigs] = useState<ReportConfig[]>([]);
  const [loading, setLoading] = useState(Boolean(token));
  const [loadError, setLoadError] = useState(false);
  const [deleteUnknown, setDeleteUnknown] = useState<number[]>([]);
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editingConfig, setEditingConfig] = useState<ReportConfig | null>(null);
  const configOpenerRef = useRef<HTMLElement | null>(null);
  const configFallbackRef = useRef<HTMLButtonElement | null>(null);
  const generationRef = useRef<Record<number, GenerationState>>({});
  const [generations, setGenerations] = useState<Record<number, GenerationState>>({});
  const [generationVersions, setGenerationVersions] = useState<Record<number, number>>({});
  const setGeneration = (id: number, value?: GenerationState) => {
    const next = { ...generationRef.current };
    if (value) next[id] = value;
    else delete next[id];
    generationRef.current = next;
    setGenerations(next);
  };
  const mountedRef = useRef(true);
  useEffect(() => { mountedRef.current = true; return () => { mountedRef.current = false; }; }, []);
  const configOnCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restoreDialogOpenerOrFallback(event, configOpenerRef.current, () => configFallbackRef.current);
  };

  const [reload, setReload] = useState(0);
  const loadConfigs = useCallback(() => {
    setLoading(Boolean(token));
    setLoadError(false);
    setConfigs([]);
    setReload((value) => value + 1);
  }, [token]);
  useEffect(() => {
    if (!token) return;
    let active = true;
    void reportsApi.listConfigs(token)
      .then((data) => { if (active) { setConfigs(data); setDeleteUnknown([]); } })
      .catch(() => { if (active) { setConfigs([]); setLoadError(true); } })
      .finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, [token, reload]);

  const handleDelete = async (id: number) => {
    if (!token || deleteUnknown.includes(id)) return;
    const ok = await confirm({ title: t("reports.deleteConfirm"), description: t("reports.deleteConfirmDesc") });
    if (!ok || !mountedRef.current) return;
    try {
      await reportsApi.deleteConfig(token, id);
      if (!mountedRef.current) return;
      toast.success(t("reports.deletedSuccess"));
      setConfigs((prev) => prev.filter((c) => c.id !== id));
    } catch {
      if (!mountedRef.current) return;
      setDeleteUnknown((prev) => [...prev, id]);
      toast.error(t("reports.writeUnknown"));
    }
  };

  const handleGenerate = async (cfg: ReportConfig) => {
    if (!token || generationRef.current[cfg.id]) return;
    setGeneration(cfg.id, "confirming");
    const ok = await confirm({
      title: t("reports.generateConfirmTitle", { name: cfg.name }),
      description: t("reports.generateConfirmDesc"),
      confirmText: t("reports.generateNow"),
    });
    if (!mountedRef.current) return;
    if (!ok) {
      setGeneration(cfg.id);
      return;
    }
    setGeneration(cfg.id, "pending");
    try {
      await reportsApi.generateNow(token, cfg.id);
      if (!mountedRef.current) return;
      setGeneration(cfg.id);
      toast.success(t("reports.generatedSuccess"));
    } catch {
      if (!mountedRef.current) return;
      setGeneration(cfg.id, "unknown");
      toast.error(t("reports.writeUnknown"));
    }
    setGenerationVersions((previous) => ({ ...previous, [cfg.id]: (previous[cfg.id] ?? 0) + 1 }));
  };

  return (
    <>
      {confirmDialog}
      <DataSurface>
        <DataSurfaceHeader
          title={t("reports.slaSurfaceTitle")}
          description={token && !loading && !loadError ? t("reports.slaSurfaceDesc", { total: configs.length }) : undefined}
          actions={
            <div className="flex items-center gap-2">
              <Button
                variant="outline"
                size="sm"
                onClick={() => void loadConfigs()}
                disabled={loading}
              >
                <RefreshCw
                  className={`mr-1.5 size-4 ${loading ? "animate-spin" : ""}`}
                  aria-hidden="true"
                />
                {t("common.refresh")}
              </Button>
              {isAdmin && (
                <Button ref={configFallbackRef} size="sm" onClick={(event) => {
                  configOpenerRef.current = dialogOpenerFromTarget(event.currentTarget);
                  setEditingConfig(null);
                  setDialogOpen(true);
                }}>
                  <Plus className="mr-1.5 size-4" aria-hidden="true" />
                  {t("reports.addConfig")}
                </Button>
              )}
            </div>
          }
        />
        <DataSurfaceContent className="space-y-4">
          {deleteUnknown.length > 0 && <p role="alert">{t("reports.writeUnknown")}</p>}
          {loading ? (
            <LoadingState title={t("reports.loading")} rows={3} />
          ) : loadError ? (
            <div role="alert" className="space-y-2 text-sm text-destructive">
              <p>{t("reports.loadFailed")}</p>
              <Button variant="outline" size="sm" onClick={loadConfigs}>{t("common.retry")}</Button>
            </div>
          ) : !token ? null : configs.length === 0 ? (
            <EmptyState
              icon={BarChart3}
              title={t("reports.emptyTitle")}
              description={
                isAdmin
                  ? t("reports.emptyDescAdmin")
                  : t("reports.emptyDescViewer")
              }
            />
          ) : (
            <div className="grid gap-4 md:grid-cols-2 lg:grid-cols-3">
              {configs.map((cfg) => (
                <ConfigCard
                  key={`${cfg.id}:${generationVersions[cfg.id] ?? 0}`}
                  cfg={cfg}
                  isAdmin={isAdmin && !deleteUnknown.includes(cfg.id)}
                  token={token ?? ""}
                  onEdit={(config, opener) => {
                    configOpenerRef.current = dialogOpenerFromTarget(opener);
                    setEditingConfig(config);
                    setDialogOpen(true);
                  }}
                  onDelete={(id) => void handleDelete(id)}
                  onGenerate={(config) => void handleGenerate(config)}
                  generationState={generations[cfg.id]}
                  generationVersion={generationVersions[cfg.id] ?? 0}
                  onAllowGeneration={(id) => setGeneration(id)}
                />
              ))}
            </div>
          )}
        </DataSurfaceContent>
      </DataSurface>

      {isAdmin && (
        <Suspense fallback={null}>
          <ReportConfigDialog
            open={dialogOpen}
            onOpenChange={(v) => { setDialogOpen(v); if (!v) setEditingConfig(null); }}
            onCloseAutoFocus={configOnCloseAutoFocus}
            onSaved={loadConfigs}
            onUncertainClose={loadConfigs}
            token={token ?? ""}
            editingConfig={editingConfig}
          />
        </Suspense>
      )}
    </>
  );
}

export function ReportsPage() {
  const { t } = useTranslation();
  const [params, setParams] = useSearchParams();
  const tabRefs = useRef<Partial<Record<ReportTab, HTMLButtonElement | null>>>({});
  const tab = params.get("tab") === "slo" ? "slo" : "sla";
  const [visitedSla, setVisitedSla] = useState(tab === "sla");
  if (tab === "sla" && !visitedSla) setVisitedSla(true);
  const setTab = useCallback(
    (next: ReportTab) => {
      const nextParams = new URLSearchParams(params);
      nextParams.set("tab", next);
      setParams(nextParams, { replace: true });
    },
    [params, setParams],
  );
  const handleTabKeyDown = useCallback(
    (event: KeyboardEvent<HTMLDivElement>) => {
      const currentIndex = REPORT_TABS.indexOf(tab);
      let nextIndex: number | null = null;

      if (event.key === "ArrowRight" || event.key === "ArrowDown") {
        nextIndex = (currentIndex + 1) % REPORT_TABS.length;
      } else if (event.key === "ArrowLeft" || event.key === "ArrowUp") {
        nextIndex =
          (currentIndex - 1 + REPORT_TABS.length) % REPORT_TABS.length;
      } else if (event.key === "Home") {
        nextIndex = 0;
      } else if (event.key === "End") {
        nextIndex = REPORT_TABS.length - 1;
      }

      if (nextIndex === null) {
        return;
      }

      event.preventDefault();
      const nextTab = REPORT_TABS[nextIndex];
      setTab(nextTab);
      tabRefs.current[nextTab]?.focus();
    },
    [setTab, tab],
  );

  return (
    <div className="space-y-5 animate-fade-in">
      <PageHero
        title={t("reports.workbenchTitle")}
        subtitle={t("reports.workbenchDesc")}
        meta={
          <>
            <Badge tone={tab === "sla" ? "info" : "neutral"}>
              {t("slo.tabSLA")}
            </Badge>
            <Badge tone={tab === "slo" ? "info" : "neutral"}>
              {t("slo.tabSLO")}
            </Badge>
          </>
        }
        actions={
          <div
            className="inline-flex flex-wrap items-center gap-1 rounded-lg border border-border bg-background/70 p-1"
            role="tablist"
            aria-label={t("reports.tabListLabel")}
            tabIndex={-1}
            onKeyDown={handleTabKeyDown}
          >
            <Button
              ref={(node) => {
                tabRefs.current.sla = node;
              }}
              type="button"
              id="reports-tab-sla"
              role="tab"
              aria-controls="reports-panel-sla"
              aria-selected={tab === "sla"}
              tabIndex={tab === "sla" ? 0 : -1}
              variant={tab === "sla" ? "default" : "ghost"}
              size="sm"
              onClick={() => setTab("sla")}
            >
              {t("slo.tabSLA")}
            </Button>
            <Button
              ref={(node) => {
                tabRefs.current.slo = node;
              }}
              type="button"
              id="reports-tab-slo"
              role="tab"
              aria-controls="reports-panel-slo"
              aria-selected={tab === "slo"}
              tabIndex={tab === "slo" ? 0 : -1}
              variant={tab === "slo" ? "default" : "ghost"}
              size="sm"
              onClick={() => setTab("slo")}
            >
              {t("slo.tabSLO")}
            </Button>
          </div>
        }
      />

      <section
        id="reports-panel-sla"
        role="tabpanel"
        aria-labelledby="reports-tab-sla"
        hidden={tab !== "sla"}
      >
        {(visitedSla || tab === "sla") && <SLAContent />}
      </section>
      <section
        id="reports-panel-slo"
        className="space-y-4"
        role="tabpanel"
        aria-labelledby="reports-tab-slo"
        hidden={tab !== "slo"}
      >
        {tab === "slo" && <SLOPanel />}
      </section>
    </div>
  );
}
