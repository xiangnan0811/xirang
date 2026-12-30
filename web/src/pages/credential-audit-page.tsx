import { Fragment, useId, useMemo, useState, type ReactNode } from "react";
import { useAuditResults } from "./hooks/use-audit-results";
import { usePhoneLayout } from "@/hooks/use-phone-layout";
import { useReadScope } from "@/hooks/use-read-scope";
import { PhoneFilterBar } from "@/pages/audit-page.filters";
import { useTranslation } from "react-i18next";
import { Navigate } from "react-router-dom";
import { ChevronDown, Download, Eye, RefreshCw, Search, SlidersHorizontal } from "lucide-react";
import { AccessDeniedRedirect } from "@/components/access-denied-navigation";
import { useAuth } from "@/context/auth-context.hooks";
import { apiClient } from "@/lib/api/client";
import { type TimeRange } from "@/lib/time-range";
import { cn } from "@/lib/utils";
import type { CredentialAuditEventRecord, CredentialAuditMetadataValue, CredentialAuditOutcome } from "@/types/domain";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceFooter,
  DataSurfaceToolbar,
} from "@/components/ui/data-surface";
import {
  Dialog,
  DialogBody,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { useDialogOpenerReturn } from "@/components/ui/dialog-opener";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { LoadingState } from "@/components/ui/loading-state";
import { PageHero } from "@/components/ui/page-hero";
import { Pagination } from "@/components/ui/pagination";
import { Select } from "@/components/ui/select";


const pageSize = 30;

/** Every action the filter offers. Requests and exports use the code; a code missing here is shown as it is. */
const actionLabelKeys: Record<string, string> = {
  "ssh_key.test_connection": "credentialAudit.actions.sshKeyTestConnection",
  "ssh_key.export": "credentialAudit.actions.sshKeyExport",
  "node.credential.test_connection": "credentialAudit.actions.nodeCredentialTestConnection",
  "auth.step_up": "credentialAudit.actions.authStepUp",
  "terminal.open": "credentialAudit.actions.terminalOpen",
  "terminal.failure": "credentialAudit.actions.terminalFailure",
  "terminal.close": "credentialAudit.actions.terminalClose",
  "task.manual_trigger": "credentialAudit.actions.taskManualTrigger",
  "task.restore_trigger": "credentialAudit.actions.taskRestoreTrigger",
  "task.batch_trigger": "credentialAudit.actions.taskBatchTrigger",
  "snapshot.restore": "credentialAudit.actions.snapshotRestore",
  "batch_command.create": "credentialAudit.actions.batchCommandCreate",
  "batch_command.retry": "credentialAudit.actions.batchCommandRetry",
  "task.credential.use": "credentialAudit.actions.taskCredentialUse",
  "drill.trigger": "credentialAudit.actions.drillTrigger",
  "drill.phase": "credentialAudit.actions.drillPhase",
  "file_browser.list": "credentialAudit.actions.fileBrowserList",
  "file_browser.preview": "credentialAudit.actions.fileBrowserPreview",
  "docker_volumes.discover": "credentialAudit.actions.dockerVolumesDiscover",
  "config.export": "credentialAudit.actions.configExport",
  "config.import": "credentialAudit.actions.configImport",
  "system.backup_download": "credentialAudit.actions.systemBackupDownload",
  "node.doctor.run": "credentialAudit.actions.nodeDoctorRun",
  "node_migration.preflight": "credentialAudit.actions.nodeMigrationPreflight",
  "probe.ssh": "credentialAudit.actions.probeSsh",
  "probe.metrics": "credentialAudit.actions.probeMetrics",
  "node_logs.collect": "credentialAudit.actions.nodeLogsCollect",
};

/** Server codes have no spaces to wrap at, so let them break after a dot or underscore instead of mid-word. */
function CodeText({ text }: { text: string }) {
  return text.match(/[^._]*[._]|[^._]+$/g)?.map((part, index) => <Fragment key={index}>{part}<wbr /></Fragment>) ?? null;
}

function ActionName({ code }: { code: string }) {
  const { t } = useTranslation();
  return (
    <>
      {/* The code is server text, so only the table's own keys may match. */}
      {Object.hasOwn(actionLabelKeys, code) ? <span className="block text-sm text-foreground">{t(actionLabelKeys[code])}</span> : null}
      <span className="block break-words font-mono text-xs"><CodeText text={code} /></span>
    </>
  );
}

function outcomeTone(outcome: CredentialAuditOutcome) {
  if (outcome === "success") {
    return "success" as const;
  }
  if (outcome === "blocked") {
    return "warning" as const;
  }
  if (outcome === "failure") {
    return "destructive" as const;
  }
  return "neutral" as const;
}

function renderMetadataValue(value: CredentialAuditMetadataValue): string {
  if (Array.isArray(value)) {
    return value.join(", ");
  }
  return String(value);
}

function positiveFilter(value: string): number | undefined {
  const parsed = Number(value.trim());
  return Number.isFinite(parsed) && parsed > 0 ? parsed : undefined;
}

export function CredentialAuditPage() {
  const { token, role, authTransitioning } = useAuth();
  const scope = useReadScope(token);
  if (authTransitioning || scope.transitioning) return null;
  if (role !== "admin") {
    if (token && (role === "operator" || role === "viewer")) return <AccessDeniedRedirect sourcePath="/app/credential-audit" />;
    return <Navigate to="/app/overview" replace />;
  }
  // Restricted requests start only after the guard admits an admin identity.
  return <CredentialAuditPageContent key={scope.key} />;
}

function CredentialAuditPageContent() {
  const { t } = useTranslation();
  const { token } = useAuth();
  const moreFiltersId = useId();
  const [showMoreFilters, setShowMoreFilters] = useState(false);
  const isPhone = usePhoneLayout();
  const filtersId = useId();
  const [filtersOpen, setFiltersOpen] = useState(false);
  const filtersShown = !isPhone || filtersOpen;

  const [username, setUsername] = useState("");
  const [role, setRole] = useState("all");
  const [userId, setUserId] = useState("");
  const [action, setAction] = useState("all");
  const [purpose, setPurpose] = useState("");
  const [credentialKind, setCredentialKind] = useState("all");
  const [credentialSource, setCredentialSource] = useState("");
  const [outcome, setOutcome] = useState("all");
  const [nodeId, setNodeId] = useState("");
  const [sshKeyId, setSSHKeyId] = useState("");
  const [taskId, setTaskId] = useState("");
  const [taskRunId, setTaskRunId] = useState("");
  const [policyId, setPolicyId] = useState("");
  const [timeRange, setTimeRange] = useState<TimeRange>("24h");
  const filterKey = JSON.stringify([timeRange, username, role, userId, action, purpose, credentialKind, credentialSource, outcome, nodeId, sshKeyId, taskId, taskRunId, policyId]);
  const buildFilters = (nextPage: number, exportMode = false) => {

    return {
      username: username.trim() || undefined,
      role: role === "all" ? undefined : role,
      userId: positiveFilter(userId),
      action: action === "all" ? undefined : action,
      purpose: purpose.trim() || undefined,
      credentialKind: credentialKind === "all" ? undefined : credentialKind,
      credentialSource: credentialSource.trim() || undefined,
      outcome: outcome === "all" ? undefined : outcome,
      nodeId: positiveFilter(nodeId),
      sshKeyId: positiveFilter(sshKeyId),
      taskId: positiveFilter(taskId),
      taskRunId: positiveFilter(taskRunId),
      policyId: positiveFilter(policyId),

      page: exportMode ? undefined : nextPage,
      pageSize: exportMode ? 5000 : pageSize,
      sortBy: "created_at" as const,
      sortOrder: "desc" as const,
    };
  };
  const { rows, total, page, loading, ready, load, loadError, exportError, exporting, exportCSV, selected, setSelected } = useAuditResults<CredentialAuditEventRecord>({
    domain: "credentialAudit", token, filterKey, timeRange,
    read: (session, next, bounds) => apiClient.getCredentialAuditEvents(session, { ...buildFilters(next), ...bounds }),
    download: (session, bounds) => apiClient.exportCredentialAuditEventsCSV(session, { ...buildFilters(1, true), ...bounds }),
  });
  const detailOpen = ready && Boolean(selected);
  const detailOpener = useDialogOpenerReturn(detailOpen);

  const stats = useMemo(() => {
    let success = 0;
    let blocked = 0;
    let failure = 0;
    for (const row of rows) {
      if (row.outcome === "success") {
        success += 1;
      } else if (row.outcome === "blocked") {
        blocked += 1;
      } else if (row.outcome === "failure") {
        failure += 1;
      }
    }
    return { success, blocked, failure };
  }, [rows]);

  const extraFilterCount = [
    role !== "all",
    Boolean(positiveFilter(userId)),
    Boolean(purpose.trim()),
    credentialKind !== "all",
    Boolean(credentialSource.trim()),
    Boolean(positiveFilter(nodeId)),
    Boolean(positiveFilter(sshKeyId)),
    Boolean(positiveFilter(taskId)),
    Boolean(positiveFilter(taskRunId)),
    Boolean(positiveFilter(policyId)),
  ].filter(Boolean).length;

  const resetFilters = () => {
    setUsername("");
    setRole("all");
    setUserId("");
    setAction("all");
    setPurpose("");
    setCredentialKind("all");
    setCredentialSource("");
    setOutcome("all");
    setNodeId("");
    setSSHKeyId("");
    setTaskId("");
    setTaskRunId("");
    setPolicyId("");
    setTimeRange("24h");
  };
  const timeRanges = [
    { label: t("credentialAudit.timeRanges.all"), value: "all" as const },
    { label: t("credentialAudit.timeRanges.1h"), value: "1h" as const },
    { label: t("credentialAudit.timeRanges.24h"), value: "24h" as const },
    { label: t("credentialAudit.timeRanges.7d"), value: "7d" as const },
    { label: t("credentialAudit.timeRanges.30d"), value: "30d" as const },
  ];
  const searchField = (
    <div className="relative">
      <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden />
      <Input
        className="h-11 pl-9 md:h-9"
        placeholder={t("credentialAudit.usernamePlaceholder")}
        aria-label={t("credentialAudit.usernameAriaLabel")}
        value={username}
        onChange={(event) => setUsername(event.target.value)}
      />
    </div>
  );

  return (
    <div className="animate-fade-in space-y-5">
      <PageHero
        title={t("credentialAudit.pageTitle")}
        subtitle={t("credentialAudit.pageDescription")}
        actions={
          <>
            <Button size="sm" variant="outline" onClick={() => void load(page, true)} disabled={loading}>
              <RefreshCw className="mr-1 size-3.5" aria-hidden />
              {t("common.refresh")}
            </Button>
            <Button size="sm" variant="outline" onClick={() => void exportCSV()} disabled={exporting || !ready}>
              <Download className="mr-1 size-3.5" aria-hidden />
              {exporting ? t("credentialAudit.exporting") : t("credentialAudit.exportCSV")}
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
              hiddenCount={extraFilterCount + (action === "all" ? 0 : 1) + (outcome === "all" ? 0 : 1)}
              open={filtersOpen}
              onToggle={() => setFiltersOpen((current) => !current)}
              controls={filtersId}
              summary={ready ? t("credentialAudit.mobileSummary", { total, failure: stats.failure, blocked: stats.blocked }) : null}
            />
          ) : null}
          <div id={filtersId} hidden={!filtersShown} className={filtersShown ? "space-y-3" : undefined}>
          {filtersShown ? <>
          <div className="filter-panel space-y-3">
            <div className="grid gap-2 md:grid-cols-2 xl:grid-cols-[1.2fr_1fr_1fr_auto]">
              {isPhone ? null : searchField}
              <Select className="h-11 md:h-9" value={action} onChange={(event) => setAction(event.target.value)} aria-label={t("credentialAudit.actionFilter")}>
                <option value="all">{t("credentialAudit.allActions")}</option>
                {Object.entries(actionLabelKeys).map(([code, labelKey]) => (
                  <option key={code} value={code}>{`${t(labelKey)} · ${code}`}</option>
                ))}
              </Select>
              <Select className="h-11 md:h-9" value={outcome} onChange={(event) => setOutcome(event.target.value)} aria-label={t("credentialAudit.outcomeFilter")}>
                <option value="all">{t("credentialAudit.allOutcomes")}</option>
                <option value="success">{t("credentialAudit.outcomes.success")}</option>
                <option value="blocked">{t("credentialAudit.outcomes.blocked")}</option>
                <option value="failure">{t("credentialAudit.outcomes.failure")}</option>
              </Select>
              <Button
                type="button"
                variant="outline"
                aria-expanded={showMoreFilters}
                aria-controls={moreFiltersId}
                onClick={() => setShowMoreFilters((prev) => !prev)}
                className={cn(
                  "h-11 justify-between gap-2 md:h-9",
                  (showMoreFilters || extraFilterCount > 0) && "bg-accent text-foreground",
                )}
              >
                <span className="inline-flex items-center gap-1.5">
                  <SlidersHorizontal className="size-3.5" aria-hidden />
                  <span>{t("common.moreFilters")}</span>
                </span>
                <span className="inline-flex items-center gap-1">
                  {extraFilterCount > 0 ? (
                    <Badge tone="info" dot={false}>{extraFilterCount}</Badge>
                  ) : null}
                  <ChevronDown
                    className={cn("size-3.5 transition-transform", showMoreFilters && "rotate-180")}
                    aria-hidden
                  />
                </span>
              </Button>
            </div>

            <div
              id={moreFiltersId}
              hidden={!showMoreFilters}
              className={showMoreFilters ? "grid gap-2 border-t border-border/60 pt-3 md:grid-cols-2 xl:grid-cols-5" : undefined}
            >
              {showMoreFilters ? (
                <>
                  <Select value={role} onChange={(event) => setRole(event.target.value)} aria-label={t("credentialAudit.roleFilter")}>
                    <option value="all">{t("credentialAudit.allRoles")}</option>
                    <option value="admin">admin</option>
                    <option value="operator">operator</option>
                    <option value="viewer">viewer</option>
                    <option value="system">system</option>
                  </Select>
                  <Input
                    placeholder={t("credentialAudit.userIdPlaceholder")}
                    aria-label={t("credentialAudit.userIdAriaLabel")}
                    inputMode="numeric"
                    value={userId}
                    onChange={(event) => setUserId(event.target.value)}
                  />
                  <Input
                    placeholder={t("credentialAudit.purposePlaceholder")}
                    aria-label={t("credentialAudit.purposeAriaLabel")}
                    value={purpose}
                    onChange={(event) => setPurpose(event.target.value)}
                  />
                  <Select value={credentialKind} onChange={(event) => setCredentialKind(event.target.value)} aria-label={t("credentialAudit.credentialKindFilter")}>
                    <option value="all">{t("credentialAudit.allCredentialKinds")}</option>
                    <option value="ssh_key">ssh_key</option>
                    <option value="password">password</option>
                    <option value="node_private_key">node_private_key</option>
                    <option value="system_setting">system_setting</option>
                    <option value="step_up">step_up</option>
                    <option value="snapshot">snapshot</option>
                    <option value="unknown">unknown</option>
                  </Select>
                  <Input
                    placeholder={t("credentialAudit.credentialSourcePlaceholder")}
                    aria-label={t("credentialAudit.credentialSourceAriaLabel")}
                    value={credentialSource}
                    onChange={(event) => setCredentialSource(event.target.value)}
                  />
                  <Input
                    placeholder={t("credentialAudit.nodeIdPlaceholder")}
                    aria-label={t("credentialAudit.nodeIdAriaLabel")}
                    inputMode="numeric"
                    value={nodeId}
                    onChange={(event) => setNodeId(event.target.value)}
                  />
                  <Input
                    placeholder={t("credentialAudit.sshKeyIdPlaceholder")}
                    aria-label={t("credentialAudit.sshKeyIdAriaLabel")}
                    inputMode="numeric"
                    value={sshKeyId}
                    onChange={(event) => setSSHKeyId(event.target.value)}
                  />
                  <Input
                    placeholder={t("credentialAudit.taskIdPlaceholder")}
                    aria-label={t("credentialAudit.taskIdAriaLabel")}
                    inputMode="numeric"
                    value={taskId}
                    onChange={(event) => setTaskId(event.target.value)}
                  />
                  <Input
                    placeholder={t("credentialAudit.taskRunIdPlaceholder")}
                    aria-label={t("credentialAudit.taskRunIdAriaLabel")}
                    inputMode="numeric"
                    value={taskRunId}
                    onChange={(event) => setTaskRunId(event.target.value)}
                  />
                  <Input
                    placeholder={t("credentialAudit.policyIdPlaceholder")}
                    aria-label={t("credentialAudit.policyIdAriaLabel")}
                    inputMode="numeric"
                    value={policyId}
                    onChange={(event) => setPolicyId(event.target.value)}
                  />
                </>
              ) : null}
            </div>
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
              <Button size="sm" variant="ghost" className="h-11 md:h-8" onClick={resetFilters}>{t("common.resetFilter")}</Button>
            </div>
            {ready ? (
              <div className="flex flex-wrap items-center gap-2">
                <Badge tone="success">{t("credentialAudit.statsSuccess", { count: stats.success })}</Badge>
                <Badge tone={stats.blocked > 0 ? "warning" : "neutral"}>{t("credentialAudit.statsBlocked", { count: stats.blocked })}</Badge>
                <Badge tone={stats.failure > 0 ? "warning" : "neutral"}>{t("credentialAudit.statsFailure", { count: stats.failure })}</Badge>
                <Badge tone="neutral">{t("credentialAudit.total", { count: total })}</Badge>
              </div>
            ) : null}
          </div>
          </> : null}
          </div>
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
          <div className="grid gap-3 sm:grid-cols-2 md:hidden lg:grid-cols-3">
            {rows.map((row) => (
              <div key={row.id} className="rounded-lg border border-border p-3 transition-colors hover:bg-accent">
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0 font-medium text-muted-foreground"><ActionName code={row.rawAction || row.action} /></div>
                  <Badge className="shrink-0" tone={outcomeTone(row.outcome)}>{t(`credentialAudit.outcomes.${row.outcome}`)}</Badge>
                </div>
                <div className="mt-2 space-y-1 text-xs text-muted-foreground">
                  <p className="flex flex-wrap gap-x-2 gap-y-0.5">
                    <span className="font-medium text-foreground [overflow-wrap:anywhere]">{row.username || "-"}</span>
                    <span className="tabular-nums">{row.createdAt}</span>
                  </p>
                  <p>{t("credentialAudit.colPurpose")}：{row.purpose || "-"}</p>
                  <p>{t("credentialAudit.colNodeId")}：{row.nodeId ?? "-"}</p>
                </div>
                <Button className="mt-3 h-11 w-full" size="sm" variant="outline" onClick={() => setSelected(row)}>
                  <Eye className="mr-1 size-3.5" aria-hidden />
                  {t("credentialAudit.viewDetails")}
                </Button>
              </div>
            ))}
            {!rows.length && !loading ? <EmptyState title={t("credentialAudit.emptyTitle")} /> : null}
          </div>

          <div
            role="region"
            // Keyboard focus enables native horizontal scrolling.
            // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
            tabIndex={0}
            aria-label={t("credentialAudit.pageTitle")}
            className="hidden overflow-x-auto rounded-lg border border-border bg-card md:block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
          >
            <table className="w-full min-w-[960px] text-left text-sm">
              <thead>
                <tr className="border-b border-border bg-muted/35 text-mini uppercase tracking-wide text-muted-foreground">
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colTime")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colUser")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colAction")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colPurpose")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colCredentialKind")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colOutcome")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colNodeId")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colSSHKeyId")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colClientIP")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialAudit.colDetails")}</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr key={row.id} className="border-b border-border transition-colors duration-200 ease-out hover:bg-muted/40">
                    <td className="px-3 py-2.5">{row.createdAt}</td>
                    <td className="min-w-[5.5rem] max-w-[10rem] px-3 py-2.5 [overflow-wrap:anywhere]">{row.username || "-"}</td>
                    <td className="min-w-[8.75rem] px-3 py-2.5 text-muted-foreground"><ActionName code={row.rawAction || row.action} /></td>
                    <td className="max-w-[14rem] break-words px-3 py-2.5 text-muted-foreground"><CodeText text={row.purpose || "-"} /></td>
                    <td className="px-3 py-2.5 text-muted-foreground"><CodeText text={row.credentialKind || "-"} /></td>
                    <td className="px-3 py-2.5"><Badge className="whitespace-nowrap" tone={outcomeTone(row.outcome)}>{t(`credentialAudit.outcomes.${row.outcome}`)}</Badge></td>
                    <td className="px-3 py-2.5">{row.nodeId ?? "-"}</td>
                    <td className="px-3 py-2.5">{row.sshKeyId ?? "-"}</td>
                    <td className="min-w-[8.25rem] px-3 py-2.5 text-muted-foreground [overflow-wrap:anywhere]">{row.clientIP || "-"}</td>
                    <td className="px-3 py-2.5">
                      <Button size="sm" variant="outline" onClick={() => setSelected(row)}>
                        <Eye className="mr-1 size-3.5" aria-hidden />
                        {t("credentialAudit.viewDetails")}
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {!rows.length && !loading ? <EmptyState className="rounded-none border-0 py-8" title={t("credentialAudit.emptyTitle")} /> : null}
          </div>

          </> : null}
        </DataSurfaceContent>

        {ready && total > 0 ? (
          <DataSurfaceFooter>
            <Pagination page={page} pageSize={pageSize} total={total} loading={loading} onPageChange={(p) => void load(p)} />
          </DataSurfaceFooter>
        ) : null}
      </DataSurface>

      <Dialog open={detailOpen} onOpenChange={(open) => !open && setSelected(null)}>
        <DialogContent
          size="lg"
          onOpenAutoFocus={detailOpener.onOpenAutoFocus}
          onCloseAutoFocus={detailOpener.onCloseAutoFocus}
        >
          <DialogHeader>
            <DialogTitle>{t("credentialAudit.detailTitle")}</DialogTitle>
            <DialogDescription>{t("credentialAudit.detailDescription")}</DialogDescription>
          </DialogHeader>
          {selected ? (
            <DialogBody className="space-y-4">
              <dl className="grid gap-2 text-sm sm:grid-cols-2">
                <Detail label={t("credentialAudit.colTime")} value={selected.createdAt} />
                <Detail label={t("credentialAudit.colUser")} value={selected.username || "-"} />
                <Detail label={t("credentialAudit.colRole")} value={selected.role || "-"} />
                <Detail label={t("credentialAudit.colAction")} value={<ActionName code={selected.rawAction || selected.action} />} />
                <Detail label={t("credentialAudit.colPurpose")} value={selected.purpose || "-"} />
                <Detail label={t("credentialAudit.colCredentialKind")} value={selected.credentialKind || "-"} />
                <Detail label={t("credentialAudit.colCredentialSource")} value={selected.credentialSource || "-"} />
                <Detail label={t("credentialAudit.colOutcome")} value={t(`credentialAudit.outcomes.${selected.outcome}`)} />
                <Detail label={t("credentialAudit.colUserId")} value={selected.userId || "-"} />
                <Detail label={t("credentialAudit.colSSHKeyId")} value={selected.sshKeyId ?? "-"} />
                <Detail label={t("credentialAudit.colNodeId")} value={selected.nodeId ?? "-"} />
                <Detail label={t("credentialAudit.colTaskId")} value={selected.taskId ?? "-"} />
                <Detail label={t("credentialAudit.colTaskRunId")} value={selected.taskRunId ?? "-"} />
                <Detail label={t("credentialAudit.colPolicyId")} value={selected.policyId ?? "-"} />
                <Detail label={t("credentialAudit.colClientIP")} value={selected.clientIP || "-"} />
                <Detail label={t("credentialAudit.colUserAgent")} value={selected.userAgent || "-"} />
              </dl>
              {selected.errorMessage ? (
                <dl>
                  <Detail label={t("credentialAudit.colErrorMessage")} value={selected.errorMessage} mono />
                </dl>
              ) : null}
              <div>
                <h2 className="text-sm font-semibold">{t("credentialAudit.metadataTitle")}</h2>
                {Object.keys(selected.metadata).length ? (
                  <dl className="mt-2 grid gap-2 rounded-lg border border-border p-3 text-sm">
                    {Object.entries(selected.metadata).map(([key, value]) => (
                      <div key={key} className="grid gap-1 sm:grid-cols-[160px_1fr]">
                        <dt className="font-mono text-xs text-muted-foreground">{key}</dt>
                        <dd className="break-all font-mono text-xs">{renderMetadataValue(value)}</dd>
                      </div>
                    ))}
                  </dl>
                ) : (
                  <p className="mt-2 text-sm text-muted-foreground">{t("credentialAudit.metadataEmpty")}</p>
                )}
              </div>
            </DialogBody>
          ) : null}
          <DialogFooter>
            <Button variant="outline" onClick={() => setSelected(null)}>{t("common.close")}</Button>
          </DialogFooter>
          <DialogCloseButton />
        </DialogContent>
      </Dialog>
    </div>
  );
}

function Detail({ label, value, mono }: { label: string; value: ReactNode; mono?: boolean }) {
  return (
    <div>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className={mono ? "break-all font-mono text-xs" : "break-all"}>{value}</dd>
    </div>
  );
}
