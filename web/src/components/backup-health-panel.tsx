import { useEffect, useId, useState } from "react";
import { AlertTriangle, CheckCircle2, RefreshCw, ShieldAlert, TrendingUp, ServerOff, History, Activity } from "lucide-react";
import { useTranslation } from "react-i18next";
import {
  Area,
  Bar,
  XAxis,
  YAxis,
  CartesianGrid,
  Tooltip,
  ResponsiveContainer,
  ComposedChart,
} from "recharts";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceHeader,
} from "@/components/ui/data-surface";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { StatCardsSection } from "@/components/ui/stat-cards-section";
import { BackupHealthRecentRuns } from "@/components/backup-health-panel.recent-runs";
import { useAuth } from "@/context/auth-context.hooks";
import { apiClient } from "@/lib/api/client";
import { formatTime } from "@/lib/date-utils";
import { cn, getErrorMessage } from "@/lib/utils";
import type { BackupHealthData } from "@/types/domain";

export function BackupHealthPanel() {
  const { token } = useAuth();
  const { i18n } = useTranslation();
  return <BackupHealthPanelContent key={`${token ?? ""}:${i18n.language}`} />;
}

function BackupHealthPanelContent() {
  const { t } = useTranslation();
  const { token } = useAuth();
  const canRetry = Boolean(token) || import.meta.env.VITE_ENABLE_DEMO_MODE === "true";
  const [revision, setRevision] = useState(0);
  const [data, setData] = useState<BackupHealthData | null>(null);
  const [loading, setLoading] = useState(canRetry);
  const [retrying, setRetrying] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const gradientId = useId();
  const headingId = useId();

  useEffect(() => {
    if (!token) {
      if (import.meta.env.VITE_ENABLE_DEMO_MODE === "true") {
        let cancelled = false;
        import("@/data/mock")
          .then((mocks) => {
            if (!cancelled) {
              setError(null);
              setData(mocks.buildMockBackupHealth());
            }
          })
          .catch((err) => {
            if (!cancelled) {
              setError(getErrorMessage(err, t("backupHealth.loadFailed")));
            }
          })
          .finally(() => {
            if (!cancelled) {
              setLoading(false);
              setRetrying(false);
            }
          });
        return () => {
          cancelled = true;
        };
      }
      return;
    }
    const controller = new AbortController();

    apiClient
      .getBackupHealth(token, { signal: controller.signal })
      .then((result) => {
        if (!controller.signal.aborted) {
          setError(null);
          setData(result);
        }
      })
      .catch((err) => {
        if (!controller.signal.aborted) {
          setError(getErrorMessage(err, t("backupHealth.loadFailed")));
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoading(false);
          setRetrying(false);
        }
      });

    return () => controller.abort();
  }, [token, t, revision]);

  const handleRetry = () => {
    if (!canRetry || retrying) return;
    setRetrying(true);
    setRevision((value) => value + 1);
  };

  const panelTitle = (
    <span className="inline-flex flex-wrap items-center gap-2">
      <Activity className="size-4 text-primary" aria-hidden />
      {t("backupHealth.title")}
      <Badge dot={false} tone="neutral">{t("backupHealth.scopeLabel")}</Badge>
    </span>
  );

  const renderErrorAlert = (message: string) => (
    <InlineAlert tone="warning">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <span>{message}</span>
        {canRetry ? (
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="touch-target min-h-11 shrink-0 lg:min-h-8"
            aria-busy={retrying || undefined}
            aria-disabled={retrying || undefined}
            onClick={handleRetry}
          >
            <RefreshCw className={cn("size-3.5", retrying && "animate-spin motion-reduce:animate-none")} aria-hidden="true" />
            {t("backupHealth.retry")}
          </Button>
        ) : null}
      </div>
    </InlineAlert>
  );

  if (loading && !data) {
    return (
      <DataSurface>
        <DataSurfaceHeader title={panelTitle} />
        <DataSurfaceContent>
          <LoadingState title={t("backupHealth.loadingTitle")} rows={2} />
        </DataSurfaceContent>
      </DataSurface>
    );
  }

  if (!data) {
    return (
      <DataSurface>
        <DataSurfaceHeader title={panelTitle} />
        <DataSurfaceContent>
          {renderErrorAlert(error ?? t("common.noData"))}
        </DataSurfaceContent>
      </DataSurface>
    );
  }

  const { summary, staleNodes, degradedPolicies, healthTrend, recentRuns } = data;
  const policyTotal = summary.policiesHealthy + summary.policiesDegraded;
  const staleHours = data.staleThresholdHours ?? 48;
  const hasTrendRuns = healthTrend.some((point) => point.total > 0);

  const problems = [
    ...staleNodes.map((n) => ({
      key: `node-${n.nodeId}`,
      label: n.nodeName,
      detail: n.lastBackupAt
        ? t("backupHealth.hoursSinceBackup", { hours: Math.round(n.hoursSince) })
        : t("backupHealth.neverBackedUp"),
      severity: n.hoursSince > 72 || !n.lastBackupAt ? ("critical" as const) : ("warning" as const),
    })),
    ...degradedPolicies.map((p) => ({
      key: `policy-${p.policyId}`,
      label: p.policyName,
      detail: [
        t("backupHealth.consecutiveFailures", { count: p.consecutiveFailures }),
        p.lastFailedAt ? t("backupHealth.lastFailedAt", { time: formatTime(p.lastFailedAt) }) : null,
      ].filter(Boolean).join(" · "),
      severity: "critical" as const,
    })),
  ];

  return (
    <section aria-labelledby={headingId} className="space-y-4">
      <div className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1">
        <h2 id={headingId} className="inline-flex items-center gap-2 text-sm font-semibold text-foreground">
          <Activity className="size-4 text-primary" aria-hidden />
          {t("backupHealth.title")}
        </h2>
        <Badge dot={false} tone="neutral">{t("backupHealth.scopeLabel")}</Badge>
        <span className="text-xs text-muted-foreground">{t("backupHealth.scopeNote")}</span>
      </div>

      {error ? renderErrorAlert(error) : null}

      <StatCardsSection
        as="div"
        compact
        items={[
          {
            title: t("backupHealth.neverBackedUp"),
            value: summary.neverBackedUp,
            icon: <ServerOff className="size-4" aria-hidden />,
            tone: summary.neverBackedUp > 0 ? "destructive" : "success",
          },
          {
            title: t("backupHealth.staleOverHours", { hours: staleHours }),
            value: summary.stale48h,
            icon: <History className="size-4" aria-hidden />,
            tone: summary.stale48h > 0 ? "warning" : "success",
          },
          {
            title: t("backupHealth.policiesHealthy"),
            value: `${summary.policiesHealthy}/${policyTotal}`,
            icon: <CheckCircle2 className="size-4" aria-hidden />,
            tone: summary.policiesDegraded > 0 ? "warning" : "success",
          },
          {
            title: t("backupHealth.successRate7d"),
            value: summary.successRate7d === null ? "—" : Math.round(summary.successRate7d),
            unit: summary.successRate7d === null ? undefined : "%",
            icon: <Activity className="size-4" aria-hidden />,
            tone:
              summary.successRate7d === null
                ? undefined
                : summary.successRate7d >= 95
                  ? "success"
                  : summary.successRate7d >= 80
                    ? "warning"
                    : "destructive",
            description: summary.successRate7d === null ? t("backupHealth.successRateUnknown") : undefined,
          },
        ]}
      />

      <DataSurface>
        <DataSurfaceHeader
          title={
            <span className="inline-flex items-center gap-2">
              <ShieldAlert className="size-4 text-primary" aria-hidden />
              {t("backupHealth.problemsTitle", { count: problems.length })}
            </span>
          }
          description={t("backupHealth.staleRule", { hours: staleHours })}
        />
        <DataSurfaceContent>
          {problems.length > 0 ? (
            <div className="grid grid-cols-1 gap-2 md:grid-cols-2 xl:grid-cols-3">
              {problems.map((p) => (
                <div
                  key={p.key}
                  className="relative overflow-hidden rounded-lg border border-border bg-card p-3"
                >
                  <div
                    className={`absolute top-0 left-0 h-full w-1 ${p.severity === "critical" ? "bg-destructive" : "bg-warning"}`}
                  />
                  <div className="flex items-center gap-3 pl-2">
                    <div
                      className={`flex shrink-0 items-center justify-center rounded-lg p-2.5 ${
                        p.severity === "critical" ? "bg-destructive/10 text-destructive" : "bg-warning/10 text-warning"
                      }`}
                    >
                      <AlertTriangle className="size-4" aria-hidden />
                    </div>
                    <div className="flex min-w-0 flex-col gap-0.5 text-sm">
                      <span className="truncate font-medium text-foreground/90">{p.label}</span>
                      <span className="line-clamp-2 text-xs text-muted-foreground">{p.detail}</span>
                    </div>
                  </div>
                </div>
              ))}
            </div>
          ) : (
            <div className="flex items-center gap-2.5 py-1 text-sm">
              <CheckCircle2 className="size-4 shrink-0 text-success" aria-hidden />
              <p className="font-medium text-[hsl(var(--success-text))]">{t("backupHealth.allHealthy")}</p>
            </div>
          )}
        </DataSurfaceContent>
      </DataSurface>

      <BackupHealthRecentRuns runs={recentRuns} />

      <DataSurface>
        <DataSurfaceHeader
          title={
            <span className="inline-flex items-center gap-2">
              <TrendingUp className="size-4 text-primary" aria-hidden />
              {t("backupHealth.trend7d")}
            </span>
          }
          description={t("backupHealth.trendNote")}
        />
        <DataSurfaceContent className="p-4 pt-2">
          {hasTrendRuns ? (
            <div className="relative">
              <div className="h-[220px] w-full" role="img" aria-label={t("backupHealth.trendAriaLabel")}>
                <ResponsiveContainer width="100%" height="100%">
                  <ComposedChart data={healthTrend} margin={{ top: 10, right: -10, left: -20, bottom: 0 }}>
                    <CartesianGrid strokeDasharray="4 4" stroke="hsl(var(--border))" strokeOpacity={0.4} vertical={false} />
                    <XAxis
                      dataKey="date"
                      tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }}
                      stroke="transparent"
                      tickLine={false}
                      minTickGap={20}
                      dy={5}
                    />
                    <YAxis
                      yAxisId="runs"
                      allowDecimals={false}
                      tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }}
                      stroke="transparent"
                      tickLine={false}
                      axisLine={false}
                    />
                    <YAxis
                      yAxisId="rate"
                      orientation="right"
                      domain={[0, 100]}
                      tickFormatter={(value: number) => `${value}%`}
                      tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }}
                      stroke="transparent"
                      tickLine={false}
                      axisLine={false}
                    />
                    <Tooltip
                      contentStyle={{
                        backgroundColor: "hsl(var(--card))",
                        border: "1px solid hsl(var(--border))",
                        fontSize: 12,
                        borderRadius: 8,
                        boxShadow: "var(--shadow-md)",
                      }}
                      labelStyle={{ color: "hsl(var(--muted-foreground))", fontWeight: 600, marginBottom: 4 }}
                    />
                    <Bar yAxisId="runs" dataKey="total" name={t("backupHealth.totalRuns")} fill="hsl(var(--chart-egress))" opacity={0.3} maxBarSize={32} radius={[4, 4, 0, 0]} isAnimationActive={false} />
                    <Bar yAxisId="runs" dataKey="failed" name={t("backupHealth.failedRuns")} fill="hsl(var(--destructive))" opacity={0.72} maxBarSize={32} radius={[4, 4, 0, 0]} isAnimationActive={false} />
                    {/* A null rate breaks the area, so days without runs stay blank. */}
                    <Area
                      yAxisId="rate"
                      type="monotone"
                      dataKey="rate"
                      name={t("backupHealth.successRatePercent")}
                      stroke="hsl(var(--chart-ingress))"
                      strokeWidth={3}
                      fill={`url(#${gradientId})`}
                      dot={{ fill: "hsl(var(--chart-ingress))", r: 4, strokeWidth: 0, opacity: 0.8 }}
                      activeDot={{ r: 6, strokeWidth: 0 }}
                      isAnimationActive={false}
                    />
                    <defs>
                      <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
                        <stop offset="5%" stopColor="hsl(var(--chart-ingress))" stopOpacity={0.2} />
                        <stop offset="95%" stopColor="hsl(var(--chart-ingress))" stopOpacity={0} />
                      </linearGradient>
                    </defs>
                  </ComposedChart>
                </ResponsiveContainer>
              </div>
              <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground" aria-hidden>
                <span className="inline-flex items-center gap-1.5">
                  <span className="size-2 rounded-sm" style={{ backgroundColor: "hsl(var(--chart-egress))", opacity: 0.3 }} />
                  {t("backupHealth.totalRuns")}
                </span>
                <span className="inline-flex items-center gap-1.5">
                  <span className="size-2 rounded-sm bg-destructive" style={{ opacity: 0.72 }} />
                  {t("backupHealth.failedRuns")}
                </span>
                <span className="inline-flex items-center gap-1.5">
                  <span className="size-2 rounded-full" style={{ backgroundColor: "hsl(var(--chart-ingress))" }} />
                  {t("backupHealth.successRatePercent")}
                </span>
              </div>
              <table className="sr-only">
                <caption>{t("backupHealth.trend7d")}</caption>
                <thead>
                  <tr>
                    <th scope="col">{t("backupHealth.colDate")}</th>
                    <th scope="col">{t("backupHealth.totalRuns")}</th>
                    <th scope="col">{t("backupHealth.verifiedRuns")}</th>
                    <th scope="col">{t("backupHealth.failedRuns")}</th>
                    <th scope="col">{t("backupHealth.successRatePercent")}</th>
                  </tr>
                </thead>
                <tbody>
                  {healthTrend.map((point) => (
                    <tr key={point.date}>
                      <th scope="row">{point.date}</th>
                      <td>{point.total}</td>
                      <td>{point.success}</td>
                      <td>{point.failed}</td>
                      <td>{point.rate === null ? t("backupHealth.noRunsThatDay") : `${point.rate}%`}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <div className="flex w-full items-center justify-center py-6 text-sm text-muted-foreground">
              {t("backupHealth.trendEmpty")}
            </div>
          )}
        </DataSurfaceContent>
      </DataSurface>
    </section>
  );
}
