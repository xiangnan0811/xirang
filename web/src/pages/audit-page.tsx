import { useId, useMemo, useState } from "react";
import { useAuditResults } from "./hooks/use-audit-results";
import { usePhoneLayout } from "@/hooks/use-phone-layout";
import { useReadScope } from "@/hooks/use-read-scope";
import { PhoneFilterBar } from "@/pages/audit-page.filters";
import { useTranslation } from "react-i18next";
import { Download, RefreshCw, Search } from "lucide-react";
import { Navigate } from "react-router-dom";
import { AccessDeniedRedirect } from "@/components/access-denied-navigation";
import { useAuth } from "@/context/auth-context.hooks";
import { apiClient } from "@/lib/api/client";
import { type TimeRange } from "@/lib/time-range";
import type { AuditLogRecord } from "@/types/domain";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceFooter,
  DataSurfaceToolbar,
} from "@/components/ui/data-surface";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { LoadingState } from "@/components/ui/loading-state";
import { Select } from "@/components/ui/select";
import { PageHero } from "@/components/ui/page-hero";
import { Pagination } from "@/components/ui/pagination";
import { cn } from "@/lib/utils";


const pageSize = 30;

const taskRequestFilters = [
  { path: "/database-repair", label: "audit.actions.repair" },
  { path: "/database-repair/verify", label: "audit.actions.verify" },
  { path: "/database-repair/artifact", label: "audit.actions.artifact" },
  { path: "/resume", label: "audit.actions.enable" },
  { path: "/pause", label: "audit.actions.pause" },
  { path: "/trigger", label: "audit.actions.trigger" },
] as const;

function taskRequestLabel(row: AuditLogRecord): string | undefined {
  if (row.method.toUpperCase() !== "POST") return undefined;
  const match = /^\/api\/v1\/tasks\/(?::id|[1-9]\d*)\/(database-repair(?:\/(?:verify|artifact))?|resume|pause|trigger)$/.exec(row.path);
  switch (match?.[1]) {
    case "database-repair":
      return "audit.actions.repair";
    case "database-repair/verify":
      return "audit.actions.verify";
    case "database-repair/artifact":
      return "audit.actions.artifact";
    case "resume":
      return "audit.actions.enable";
    case "pause":
      return "audit.actions.pause";
    case "trigger":
      return "audit.actions.trigger";
    default:
      return undefined;
  }
}

const methodOptions = ["GET", "POST", "PUT", "PATCH", "DELETE"];

/** Red is kept for failures, so a deletion only stands out from the rest. */
function MethodBadge({ method }: { method: string }) {
  const { t } = useTranslation();
  const normalized = method.toUpperCase();
  return (
    <Badge tone={normalized === "DELETE" ? "warning" : "neutral"} dot={false}>
      {methodOptions.includes(normalized) ? t(`audit.methods.${normalized}`) : method}
    </Badge>
  );
}

export function AuditPage() {
  const { token, role, authTransitioning } = useAuth();
  const scope = useReadScope(token);
  if (authTransitioning || scope.transitioning) return null;
  if (role !== "admin") {
    if (token && (role === "operator" || role === "viewer")) return <AccessDeniedRedirect sourcePath="/app/audit" />;
    return <Navigate to="/app/overview" replace />;
  }
  return <AuditPageContent key={scope.key} />;
}

function AuditPageContent() {
  const { t } = useTranslation();
  const { token } = useAuth();

  const [keyword, setKeyword] = useState("");
  const [method, setMethod] = useState("all");
  const [timeRange, setTimeRange] = useState<TimeRange>("24h");
  const isPhone = usePhoneLayout();
  const filtersId = useId();
  const [filtersOpen, setFiltersOpen] = useState(false);
  const filtersShown = !isPhone || filtersOpen;

  const filterKey = JSON.stringify([timeRange, keyword, method]);
  const buildFilters = (page?: number) => ({
    path: keyword.trim() || undefined,
    method: method === "all" ? undefined : method,

    pageSize: page ? pageSize : 5000,
    ...(page ? { page } : {}),
  });
  const { rows, total, page, loading, ready, load, loadError, exportError, exporting, exportCSV } = useAuditResults<AuditLogRecord>({
    domain: "audit", token, filterKey, timeRange,
    read: (session, next, bounds) => apiClient.getAuditLogs(session, { ...buildFilters(next), ...bounds }),
    download: (session, bounds) => apiClient.exportAuditLogsCSV(session, { ...buildFilters(), ...bounds }),
  });

  const auditStats = useMemo(() => {
    let writeOps = 0;
    let readOps = 0;
    let errorStatus = 0;
    for (const row of rows) {
      const methodValue = row.method.toUpperCase();
      if (
        methodValue === "POST" ||
        methodValue === "PUT" ||
        methodValue === "PATCH" ||
        methodValue === "DELETE"
      ) {
        writeOps += 1;
      } else {
        readOps += 1;
      }
      if (row.statusCode >= 400) {
        errorStatus += 1;
      }
    }
    return { writeOps, readOps, errorStatus };
  }, [rows]);

  const timeRanges = [
    { label: t("audit.timeRanges.all"), value: "all" as const },
    { label: t("audit.timeRanges.1h"), value: "1h" as const },
    { label: t("audit.timeRanges.24h"), value: "24h" as const },
    { label: t("audit.timeRanges.7d"), value: "7d" as const },
    { label: t("audit.timeRanges.30d"), value: "30d" as const },
  ];
  const searchField = (
    <div className="relative">
      <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden="true" />
      <Input
        className="h-11 pl-9 md:h-9"
        placeholder={t("audit.pathFilterPlaceholder")}
        aria-label={t("audit.pathFilterAriaLabel")}
        value={keyword}
        onChange={(event) => setKeyword(event.target.value)}
      />
    </div>
  );

  return (
    <div className="animate-fade-in space-y-5">
      <PageHero
        title={t("nav.audit")}
        actions={
          <>
            <Button
              size="sm"
              variant="outline"
              onClick={() => void load(page, true)}
              disabled={loading}
            >
              <RefreshCw className="mr-1 size-3.5" aria-hidden="true" />
              {t("common.refresh")}
            </Button>
            <Button
              size="sm"
              variant="outline"
              onClick={() => void exportCSV()}
              disabled={exporting || !ready}
            >
              <Download className="mr-1 size-3.5" aria-hidden="true" />
              {exporting ? t("audit.exporting") : t("audit.exportCSV")}
            </Button>
          </>
        }
      />

      <DataSurface>
        <DataSurfaceToolbar className="space-y-3">
          {isPhone ? (
            <PhoneFilterBar
              search={searchField}
              timeRange={timeRange}
              timeRanges={timeRanges}
              onTimeRangeChange={setTimeRange}
              hiddenCount={method === "all" ? 0 : 1}
              open={filtersOpen}
              onToggle={() => setFiltersOpen((current) => !current)}
              controls={filtersId}
              summary={ready ? t("audit.mobileSummary", { total, errors: auditStats.errorStatus }) : null}
            />
          ) : null}

          <div id={filtersId} hidden={!filtersShown} className={filtersShown ? "space-y-3" : undefined}>
            {filtersShown ? (
              <>
                <div className="filter-panel grid gap-2 md:grid-cols-[1fr_auto]">
                  {isPhone ? null : searchField}
                  <Select
                    className="h-11 md:h-9"
                    value={method}
                    onChange={(event) => setMethod(event.target.value)}
                    aria-label={t("audit.methodFilter")}
                  >
                    <option value="all">{t("audit.allMethods")}</option>
                    {methodOptions.map((item) => <option key={item} value={item}>{t(`audit.methods.${item}`)}</option>)}
                  </Select>
                </div>

                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="flex flex-wrap items-center gap-2">
                    {isPhone ? null : timeRanges.map((item) => (
                      <Button
                        key={item.value}
                        size="sm"
                        variant="outline"
                        aria-pressed={timeRange === item.value}
                        className={cn(timeRange === item.value && "bg-accent text-foreground")}
                        onClick={() => setTimeRange(item.value)}
                      >
                        {item.label}
                      </Button>
                    ))}
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-11 md:h-8"
                      onClick={() => {
                        setKeyword("");
                        setMethod("all");
                        setTimeRange("24h");
                      }}
                    >
                      {t("common.resetFilter")}
                    </Button>
                  </div>
                  {ready ? (
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge tone="neutral">
                        {t("audit.readOps", { count: auditStats.readOps })}
                      </Badge>
                      <Badge tone="neutral">
                        {t("audit.writeOps", { count: auditStats.writeOps })}
                      </Badge>
                      <Badge tone={auditStats.errorStatus > 0 ? "warning" : "neutral"}>
                        {t("audit.errorStatus", { count: auditStats.errorStatus })}
                      </Badge>
                      <Badge tone="neutral">
                        {t("audit.total", { count: total })}
                      </Badge>
                    </div>
                  ) : null}
                </div>

                <div className="space-y-2">
                  <div className="flex flex-wrap items-center gap-2" role="group" aria-label={t("audit.quickFilters")}>
                    {taskRequestFilters.map((filter) => (
                      <Button
                        key={filter.path}
                        size="sm"
                        variant="outline"
                        className="h-11 md:h-8"
                        onClick={() => {
                          setKeyword(filter.path);
                          setMethod("POST");
                        }}
                      >
                        {t(filter.label)}
                      </Button>
                    ))}
                  </div>
                  <p className="text-xs text-muted-foreground">{t("audit.filterScope")}</p>
                </div>
              </>
            ) : null}
          </div>
          <p className="text-xs text-muted-foreground">{t("audit.requestEvidence")}</p>
        </DataSurfaceToolbar>

        <DataSurfaceContent className="space-y-4">
          {exportError ? (
            <div role="alert" className="space-y-2 text-sm text-destructive">
              <p>{exportError}</p>
              {ready ? <Button size="sm" variant="outline" onClick={() => void exportCSV()}>{t("common.retry")}</Button> : null}
            </div>
          ) : null}
          {loadError ? (
            <div role="alert" className="space-y-2 text-sm text-destructive">
              <p>{loadError}</p>
              <Button size="sm" variant="outline" onClick={() => void load(page)}>{t("common.retry")}</Button>
            </div>
          ) : null}

          {loading ? <LoadingState title={t("common.loading")} rows={3} /> : null}
          {ready ? <>
          {/* 小屏卡片，大屏表格 */}
          <div className="grid gap-3 sm:grid-cols-2 md:hidden lg:grid-cols-3">
            {rows.map((row) => {
              const requestLabel = taskRequestLabel(row);
              return (
                <div key={row.id} className="space-y-2 rounded-lg border border-border p-3 text-xs text-muted-foreground transition-colors hover:bg-accent">
                  <div className="flex flex-wrap items-center gap-2">
                    {requestLabel ? <p className="text-sm font-medium text-foreground">{t(requestLabel)}</p> : null}
                    <MethodBadge method={row.method} />
                  </div>
                  <p className="break-all font-mono text-foreground">{row.path}</p>
                  <p className="flex flex-wrap gap-x-2 gap-y-0.5">
                    <span className="font-medium text-foreground [overflow-wrap:anywhere]">{row.username || "-"}</span>
                    <span>{row.role || "-"}</span>
                    <span className="tabular-nums">{row.createdAt}</span>
                  </p>
                  <p className="flex flex-wrap gap-x-2 gap-y-0.5 tabular-nums">
                    <span className={cn(row.statusCode >= 400 && "text-[hsl(var(--warning-text))]")}>
                      {t("audit.statusReturned", { code: row.statusCode })}
                    </span>
                    <span>{t("audit.colClientIP")}：{row.clientIP}</span>
                  </p>
                </div>
              );
            })}
            {!rows.length && !loading ? (
              <EmptyState title={t("audit.emptyTitle")} />
            ) : null}
          </div>

          <div
            role="region"
            // Keyboard focus enables native horizontal scrolling.
            // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
            tabIndex={0}
            aria-label={t("audit.title")}
            className="rounded-lg border border-border bg-card hidden overflow-x-auto md:block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
          >
            <table className="min-w-[1080px] text-left text-sm">
              <thead>
                <tr className="border-b border-border bg-muted/35 text-mini uppercase tracking-wide text-muted-foreground">
                  <th scope="col" className="px-3 py-2.5">{t("audit.colTime")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("audit.colUser")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("audit.colRole")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("audit.colMethod")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("audit.colPath")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("audit.colStatusCode")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("audit.colClientIP")}</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr
                    key={row.id}
                    className="border-b border-border transition-colors duration-200 ease-out hover:bg-muted/40"
                  >
                    <td className="px-3 py-2.5">{row.createdAt}</td>
                    <td className="px-3 py-2.5">{row.username || "-"}</td>
                    <td className="px-3 py-2.5">{row.role || "-"}</td>
                    <td className="px-3 py-2.5">
                      <MethodBadge method={row.method} />
                    </td>
                    <td className="px-3 py-2.5 text-xs text-muted-foreground">
                      {taskRequestLabel(row) ? <div className="mb-1 font-sans">{t(taskRequestLabel(row)!)}</div> : null}
                      <span className="font-mono">{row.path}</span>
                    </td>
                    <td className="px-3 py-2.5">{row.statusCode}</td>
                    <td className="px-3 py-2.5 text-muted-foreground">
                      {row.clientIP}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {!rows.length && !loading ? (
              <EmptyState
                className="rounded-none border-0 py-8"
                title={t("audit.emptyTitle")}
              />
            ) : null}
          </div>

          </> : null}
        </DataSurfaceContent>

        {ready && total > 0 ? (
          <DataSurfaceFooter>
            <Pagination
              page={page}
              pageSize={pageSize}
              total={total}
              loading={loading}
              onPageChange={(p) => void load(p)}
            />
          </DataSurfaceFooter>
        ) : null}
      </DataSurface>
    </div>
  );
}
