import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Download, RefreshCw, Search } from "lucide-react";
import { Navigate } from "react-router-dom";
import { AccessDeniedRedirect } from "@/components/access-denied-navigation";
import { useAuth } from "@/context/auth-context.hooks";
import { ApiError, apiClient } from "@/lib/api/client";
import { resolveTimeRange, type TimeRange } from "@/lib/time-range";
import { getErrorMessage } from "@/lib/utils";
import type { AuditLogRecord } from "@/types/domain";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { PageHero } from "@/components/ui/page-hero";
import { Pagination } from "@/components/ui/pagination";
import { toast } from "@/components/ui/toast-sonner";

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

function methodBadge(method: string) {
  const normalized = method.toUpperCase();
  if (normalized === "DELETE") {
    return "destructive" as const;
  }
  if (
    normalized === "POST" ||
    normalized === "PUT" ||
    normalized === "PATCH"
  ) {
    return "warning" as const;
  }
  return "neutral" as const;
}

export function AuditPage() {
  const { token, role, authTransitioning } = useAuth();
  if (authTransitioning) return null;
  if (role !== "admin") {
    if (token && (role === "operator" || role === "viewer")) return <AccessDeniedRedirect sourcePath="/app/audit" />;
    return <Navigate to="/app/overview" replace />;
  }
  return <AuditPageContent key={token ?? ""} />;
}

function AuditPageContent() {
  const { t } = useTranslation();
  const { token } = useAuth();
  const [rows, setRows] = useState<AuditLogRecord[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [loading, setLoading] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [keyword, setKeyword] = useState("");
  const [method, setMethod] = useState("all");
  const [timeRange, setTimeRange] = useState<TimeRange>("24h");

  const autoLoadKeyRef = useRef("");
  const requestLifetimeRef = useRef({ mounted: true, loadId: 0, exportId: 0 });
  useEffect(() => {
    const lifetime = requestLifetimeRef.current;
    lifetime.mounted = true;
    return () => {
      lifetime.mounted = false;
    };
  }, []);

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

  const load = async (nextPage: number) => {
    if (!token) {
      toast.error(t("audit.errorNotLoggedIn"));
      return;
    }

    const lifetime = requestLifetimeRef.current;
    const requestId = ++lifetime.loadId;
    const stillCurrent = () => lifetime.mounted && lifetime.loadId === requestId;
    const { from, to } = resolveTimeRange(timeRange);

    setLoading(true);
    try {
      const result = await apiClient.getAuditLogs(token, {
        path: keyword.trim() || undefined,
        method: method === "all" ? undefined : method,
        from,
        to,
        pageSize,
        page: nextPage,
      });
      if (!stillCurrent()) return;
      setRows(result.items);
      setTotal(result.total);
      setPage(result.page);
    } catch (error) {
      if (!stillCurrent()) return;
      if (error instanceof ApiError && error.status === 403) {
        toast.error(t("audit.errorForbidden"));
      } else {
        toast.error(getErrorMessage(error));
      }
    } finally {
      if (stillCurrent()) setLoading(false);
    }
  };

  const exportCSV = async () => {
    if (!token) {
      toast.error(t("audit.errorExportNotLoggedIn"));
      return;
    }

    const lifetime = requestLifetimeRef.current;
    const requestId = ++lifetime.exportId;
    const stillCurrent = () => lifetime.mounted && lifetime.exportId === requestId;
    const { from, to } = resolveTimeRange(timeRange);

    setExporting(true);
    try {
      const blob = await apiClient.exportAuditLogsCSV(token, {
        path: keyword.trim() || undefined,
        method: method === "all" ? undefined : method,
        from,
        to,
        pageSize: 5000,
      });
      if (!stillCurrent()) return;

      const link = document.createElement("a");
      const url = URL.createObjectURL(blob);
      link.href = url;
      link.download = `audit-logs-${new Date().toISOString().slice(0, 19).replace(/[T:]/g, "-")}.csv`;
      link.click();
      URL.revokeObjectURL(url);

      toast.success(t("audit.exportSuccess"));
    } catch (error) {
      if (!stillCurrent()) return;
      if (error instanceof ApiError && error.status === 403) {
        toast.error(t("audit.errorExportForbidden"));
      } else {
        toast.error(getErrorMessage(error));
      }
    } finally {
      if (stillCurrent()) setExporting(false);
    }
  };

  useEffect(() => {
    if (!token) {
      autoLoadKeyRef.current = "";
      return;
    }

    const loadKey = `${token}:${timeRange}:${keyword.trim()}:${method}`;
    if (autoLoadKeyRef.current === loadKey) {
      return;
    }
    autoLoadKeyRef.current = loadKey;
    void load(1);
  // eslint-disable-next-line react-hooks/exhaustive-deps -- load is intentionally excluded to prevent loop
  }, [keyword, method, timeRange, token]);

  return (
    <div className="animate-fade-in space-y-5">
      <PageHero title={t("nav.audit")} />
      <Card className="rounded-lg border border-border bg-card">
        <CardContent className="space-y-4 pt-6">
          <div className="flex flex-wrap items-center justify-between gap-4">
            <div className="flex items-center gap-2">
              <Button
                size="sm"
                variant="outline"
                onClick={() => void load(page)}
                disabled={loading}
              >
                <RefreshCw className="mr-1 size-3.5" />
                {t("common.refresh")}
              </Button>
              <Button
                size="sm"
                variant="outline"
                onClick={() => void exportCSV()}
                disabled={exporting || loading}
              >
                <Download className="mr-1 size-3.5" />
                {exporting ? t("audit.exporting") : t("audit.exportCSV")}
              </Button>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <Badge tone="neutral">
                {t("audit.readOps", { count: auditStats.readOps })}
              </Badge>
              <Badge tone="warning">
                {t("audit.writeOps", { count: auditStats.writeOps })}
              </Badge>
              <Badge tone="destructive">
                {t("audit.errorStatus", { count: auditStats.errorStatus })}
              </Badge>
              <Badge tone="neutral">
                {t("audit.total", { count: total })}
              </Badge>
            </div>
          </div>
          <div className="filter-panel sticky-filter grid gap-2 md:grid-cols-[1fr_auto] lg:grid-cols-[1fr_auto_auto]">
            <div className="relative">
              <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
              <Input
                className="pl-9"
                placeholder={t("audit.pathFilterPlaceholder")}
                aria-label={t("audit.pathFilterAriaLabel")}
                value={keyword}
                onChange={(event) => setKeyword(event.target.value)}
              />
            </div>
            <Select
              value={method}
              onChange={(event) => setMethod(event.target.value)}
              aria-label={t("audit.methodFilter")}
            >
              <option value="all">{t("audit.allMethods")}</option>
              <option value="GET">GET</option>
              <option value="POST">POST</option>
              <option value="PUT">PUT</option>
              <option value="PATCH">PATCH</option>
              <option value="DELETE">DELETE</option>
            </Select>
            <Button
              className="md:col-span-2 lg:col-span-1"
              onClick={() => void load(1)}
              disabled={loading}
            >
              {t("audit.query")}
            </Button>
          </div>

          <div className="space-y-2">
            <p className="text-sm text-muted-foreground">{t("audit.requestEvidence")}</p>
            <div className="flex flex-wrap items-center gap-2" role="group" aria-label={t("audit.quickFilters")}>
              {taskRequestFilters.map((filter) => (
                <Button
                  key={filter.path}
                  size="sm"
                  variant="outline"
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

          <div className="flex flex-wrap items-center gap-2">
            {(
              [
                { label: t("audit.timeRanges.all"), value: "all" as const },
                { label: t("audit.timeRanges.1h"), value: "1h" as const },
                { label: t("audit.timeRanges.24h"), value: "24h" as const },
                { label: t("audit.timeRanges.7d"), value: "7d" as const },
                { label: t("audit.timeRanges.30d"), value: "30d" as const },
              ] as const
            ).map((item) => (
              <Button
                key={item.value}
                size="sm"
                variant={timeRange === item.value ? "default" : "outline"}
                onClick={() => setTimeRange(item.value)}
              >
                {item.label}
              </Button>
            ))}
          </div>

          {/* 小屏卡片，大屏表格 */}
          <div className="grid gap-3 sm:grid-cols-2 md:hidden lg:grid-cols-3">
            {rows.map((row) => (
              <div key={row.id} className="hover:bg-accent transition-colors p-3">
                <div className="flex items-center justify-between gap-2">
                  <p className="font-medium">{row.username || "-"}</p>
                  <Badge tone={methodBadge(row.method)}>{row.method}</Badge>
                </div>
                <div className="mt-2 space-y-1 text-xs text-muted-foreground">
                  <p>
                    {t("audit.colTime")}：{row.createdAt}
                  </p>
                  <p>
                    {t("audit.colRole")}：{row.role || "-"}
                  </p>
                  {taskRequestLabel(row) ? <p>{t(taskRequestLabel(row)!)}</p> : null}
                  <p>
                    {t("audit.colPath")}：
                    <span className="break-all font-mono">{row.path}</span>
                  </p>
                  <p>
                    {t("audit.colStatusCode")}：{row.statusCode}
                  </p>
                  <p>
                    {t("audit.colClientIP")}：{row.clientIP}
                  </p>
                </div>
              </div>
            ))}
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
                      <Badge tone={methodBadge(row.method)}>
                        {row.method}
                      </Badge>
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

          <Pagination
            page={page}
            pageSize={pageSize}
            total={total}
            loading={loading}
            onPageChange={(p) => void load(p)}
          />
        </CardContent>
      </Card>
    </div>
  );
}
