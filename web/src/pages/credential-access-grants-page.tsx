import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { Navigate } from "react-router-dom";
import { ChevronDown, Eye, RefreshCw, Search, SlidersHorizontal } from "lucide-react";
import { AccessDeniedRedirect } from "@/components/access-denied-navigation";
import { useAuth } from "@/context/auth-context.hooks";
import { usePhoneLayout } from "@/hooks/use-phone-layout";
import { useVisibilityPolling } from "@/hooks/use-visibility-polling";
import { ApiError, apiClient } from "@/lib/api/client";
import { getAuthIdentitySnapshot, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import type { CredentialAccessGrantListOptions } from "@/lib/api/credential-access-grants-api";
import { resolveTimeRange, type TimeRange } from "@/lib/time-range";
import { cn } from "@/lib/utils";
import type {
  CredentialAccessGrant,
  CredentialAccessGrantAction,
  CredentialAccessGrantPurpose,
  CredentialAccessGrantStatus,
} from "@/types/domain";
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
import { EmptyState } from "@/components/ui/empty-state";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Input } from "@/components/ui/input";
import { PageHero } from "@/components/ui/page-hero";
import { Pagination } from "@/components/ui/pagination";
import { Select } from "@/components/ui/select";
import { PhoneFilterBar } from "@/pages/audit-page.filters";

const pageSize = 30;

type GrantPage = { items: CredentialAccessGrant[]; total: number; page: number; pageSize: number };
type GrantLoadState =
  | { status: "loading" }
  | { status: "error"; forbidden: boolean }
  | { status: "ready"; data: GrantPage };

const actionOptions: Exclude<CredentialAccessGrantAction, "unknown">[] = [
  "terminal.open",
  "config.import",
  "config.export",
  "system.backup_download",
  "snapshot.restore",
  "task.restore_trigger",
  "task.manual_trigger",
  "task.batch_trigger",
  "batch_command.create",
  "batch_command.retry",
];

const purposeOptions: Exclude<CredentialAccessGrantPurpose, "unknown">[] = [
  "terminal",
  "config_import",
  "config_export",
  "system_backup_download",
  "snapshot",
  "task_restore",
  "task_command",
  "batch_command",
];

const actionLabelKeys: Record<CredentialAccessGrantAction, string> = {
  "terminal.open": "credentialGrants.actions.terminalOpen",
  "config.import": "credentialGrants.actions.configImport",
  "config.export": "credentialGrants.actions.configExport",
  "system.backup_download": "credentialGrants.actions.systemBackupDownload",
  "snapshot.restore": "credentialGrants.actions.snapshotRestore",
  "task.restore_trigger": "credentialGrants.actions.taskRestoreTrigger",
  "task.manual_trigger": "credentialGrants.actions.taskManualTrigger",
  "task.batch_trigger": "credentialGrants.actions.taskBatchTrigger",
  "batch_command.create": "credentialGrants.actions.batchCommandCreate",
  "batch_command.retry": "credentialGrants.actions.batchCommandRetry",
  unknown: "credentialGrants.actions.unknown",
};

// Filters send exact stored states; "unknown" stands for any unrecognized wire value and is never a query.
const primaryStatusOptions: CredentialAccessGrantStatus[] = ["active", "expired"];
const historicalStatusOptions: CredentialAccessGrantStatus[] = ["requested", "approved", "denied", "revoked"];

/** The ID to filter by, undefined for an empty field, or null when the text is not an ID the server can hold. */
function parseIdFilter(value: string): number | null | undefined {
  const text = value.trim();
  if (!text) return undefined;
  const parsed = Number(text);
  return /^[1-9]\d*$/.test(text) && Number.isSafeInteger(parsed) ? parsed : null;
}

// Stored states never promise current validity, so only retained denials/revocations get emphasis.
function grantStatusTone(status: CredentialAccessGrantStatus) {
  return status === "denied" || status === "revoked" ? "destructive" as const : "neutral" as const;
}

/** A stored state that still reads as usable although the grant's time is up. A denial or revocation says more. */
function outlivedExpiry(grant: CredentialAccessGrant, now: number): boolean {
  return (grant.status === "active" || grant.status === "approved" || grant.status === "requested")
    && grant.expiresAtMs !== undefined && grant.expiresAtMs <= now;
}

function resourceSummary(grant: CredentialAccessGrant, t: TFunction): string {
  const parts = [];
  if (grant.nodeId) {
    parts.push(t("credentialGrants.resourceNode", { id: grant.nodeId }));
  }
  if (grant.taskId) {
    parts.push(t("credentialGrants.resourceTask", { id: grant.taskId }));
  }
  if (grant.policyId) {
    parts.push(t("credentialGrants.resourcePolicy", { id: grant.policyId }));
  }
  return parts.length ? parts.join(" · ") : "-";
}

function roleLabel(role: string, t: TFunction): string {
  return role === "admin" || role === "operator" || role === "viewer" ? t(`users.roles.${role}`) : role;
}

function requesterIdentity(grant: CredentialAccessGrant, t: TFunction): string {
  return [
    grant.requesterRole ? roleLabel(grant.requesterRole, t) : null,
    grant.requesterUserId ? t("credentialGrants.userId", { id: grant.requesterUserId }) : null,
  ].filter(Boolean).join(" · ");
}

export function CredentialAccessGrantsPage() {
  const { t } = useTranslation();
  const { token, role, authTransitioning } = useAuth();

  if (authTransitioning) {
    return <p role="status" className="py-6 text-sm text-muted-foreground">{t("common.loading")}</p>;
  }
  if (role !== "admin" || !token) {
    if (token && (role === "operator" || role === "viewer")) {
      return <AccessDeniedRedirect sourcePath="/app/credential-access-grants" />;
    }
    return <Navigate to="/app/overview" replace />;
  }
  // A new identity or auth session owns a new page: filters, rows and details never cross it.
  return <GrantPageSession key={JSON.stringify([token, role, getAuthSessionGeneration()])} token={token} />;
}

function GrantPageSession({ token }: { token: string }) {
  const { t } = useTranslation();
  const statusHintId = useId();
  const moreFiltersId = useId();
  const [showMoreFilters, setShowMoreFilters] = useState(false);
  const isPhone = usePhoneLayout();
  const filtersId = useId();
  const [filtersOpen, setFiltersOpen] = useState(false);
  const filtersShown = !isPhone || filtersOpen;
  const [page, setPage] = useState(1);
  const [revision, setRevision] = useState(0);
  const [requesterUsername, setRequesterUsername] = useState("");
  const [requesterRole, setRequesterRole] = useState("all");
  const [requesterUserId, setRequesterUserId] = useState("");
  const [action, setAction] = useState("all");
  const [purpose, setPurpose] = useState("all");
  const [status, setStatus] = useState("all");
  const [nodeId, setNodeId] = useState("");
  const [taskId, setTaskId] = useState("");
  const [policyId, setPolicyId] = useState("");
  const [timeRange, setTimeRange] = useState<TimeRange>("24h");

  const usernameFilter = requesterUsername.trim();
  const requesterUserIdFilter = parseIdFilter(requesterUserId);
  const nodeIdFilter = parseIdFilter(nodeId);
  const taskIdFilter = parseIdFilter(taskId);
  const policyIdFilter = parseIdFilter(policyId);
  const idFilters = [
    { id: "requesterUserId", label: t("credentialGrants.colRequesterUserId"), ariaLabel: t("credentialGrants.requesterUserIdAriaLabel"), value: requesterUserId, set: setRequesterUserId, invalid: requesterUserIdFilter === null },
    { id: "nodeId", label: t("credentialGrants.colNodeId"), ariaLabel: t("credentialGrants.nodeIdAriaLabel"), value: nodeId, set: setNodeId, invalid: nodeIdFilter === null },
    { id: "taskId", label: t("credentialGrants.colTaskId"), ariaLabel: t("credentialGrants.taskIdAriaLabel"), value: taskId, set: setTaskId, invalid: taskIdFilter === null },
    { id: "policyId", label: t("credentialGrants.colPolicyId"), ariaLabel: t("credentialGrants.policyIdAriaLabel"), value: policyId, set: setPolicyId, invalid: policyIdFilter === null },
  ];
  // Dropping an unusable ID would answer a different, wider question, so nothing is asked until it is fixed.
  const invalid = idFilters.some((filter) => filter.invalid);

  // Relative time ranges resolve once per semantic query; the clock never drives a request.
  const request = useMemo(() => {
    const { from, to } = resolveTimeRange(timeRange);
    const query: CredentialAccessGrantListOptions = {
      requesterUsername: usernameFilter || undefined,
      requesterRole: requesterRole === "all" ? undefined : requesterRole,
      requesterUserId: requesterUserIdFilter ?? undefined,
      action: action === "all" ? undefined : action,
      purpose: purpose === "all" ? undefined : purpose,
      status: status === "all" ? undefined : status,
      nodeId: nodeIdFilter ?? undefined,
      taskId: taskIdFilter ?? undefined,
      policyId: policyIdFilter ?? undefined,
      from,
      to,
      page,
      pageSize,
      sortBy: "created_at",
      sortOrder: "desc",
    };
    return { query, revision };
  }, [action, nodeIdFilter, page, policyIdFilter, purpose, requesterRole, requesterUserIdFilter, revision, status, taskIdFilter, timeRange, usernameFilter]);

  const queryKey = JSON.stringify([token, request.query, request.revision]);
  const [settledKey, setSettledKey] = useState<string | null>(null);
  const loading = settledKey !== queryKey;

  const extraFilters = [
    ...(requesterRole === "all" ? [] : [{ id: "role", label: t("credentialGrants.colRole"), value: roleLabel(requesterRole, t), invalid: false }]),
    ...(purpose === "all" ? [] : [{ id: "purpose", label: t("credentialGrants.colPurpose"), value: t(`credentialGrants.purposes.${purpose}`), invalid: false }]),
    ...idFilters.filter((filter) => filter.value.trim() !== "").map((filter) => ({
      id: filter.id,
      label: filter.label,
      value: filter.value.trim(),
      invalid: filter.invalid,
    })),
  ];
  // Conditions whose control is folded away stay readable, so a short or empty list explains itself.
  const foldedFilters = [
    ...(filtersShown || action === "all" ? [] : [{ id: "action", label: t("credentialGrants.colAction"), value: t(actionLabelKeys[action as CredentialAccessGrantAction]), invalid: false }]),
    ...(filtersShown || status === "all" ? [] : [{ id: "status", label: t("credentialGrants.colStatus"), value: t(`credentialGrants.statuses.${status}`), invalid: false }]),
    ...(filtersShown && showMoreFilters ? [] : extraFilters),
  ];

  const filterChange = (apply: (value: string) => void) => (event: { target: { value: string } }) => {
    apply(event.target.value);
    setPage(1);
  };
  const clearFoldedFilters = () => {
    if (!filtersShown) {
      setAction("all");
      setStatus("all");
    }
    setRequesterRole("all");
    setPurpose("all");
    setRequesterUserId("");
    setNodeId("");
    setTaskId("");
    setPolicyId("");
    setPage(1);
  };
  const changeTimeRange = (value: TimeRange) => {
    setTimeRange(value);
    setPage(1);
  };
  // Everything back to how the page opens, unlike clearing only the folded conditions above.
  const resetFilters = () => {
    clearFoldedFilters();
    setRequesterUsername("");
    setAction("all");
    setStatus("all");
    changeTimeRange("24h");
  };
  const timeRanges = [
    { label: t("credentialGrants.timeRanges.all"), value: "all" as const },
    { label: t("credentialGrants.timeRanges.1h"), value: "1h" as const },
    { label: t("credentialGrants.timeRanges.24h"), value: "24h" as const },
    { label: t("credentialGrants.timeRanges.7d"), value: "7d" as const },
    { label: t("credentialGrants.timeRanges.30d"), value: "30d" as const },
  ];
  const searchField = (
    <div className="relative">
      <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" aria-hidden />
      <Input
        className="h-11 pl-9 md:h-9"
        placeholder={t("credentialGrants.requesterUsernamePlaceholder")}
        aria-label={t("credentialGrants.requesterUsernameAriaLabel")}
        value={requesterUsername}
        onChange={filterChange(setRequesterUsername)}
      />
    </div>
  );

  return (
    <div className="animate-fade-in space-y-5">
      <PageHero
        title={t("credentialGrants.pageTitle")}
        subtitle={t("credentialGrants.pageDescription")}
        actions={
          <Button
            size="sm"
            variant="outline"
            onClick={() => setRevision((value) => value + 1)}
            disabled={invalid || loading}
          >
            <RefreshCw className="mr-1 size-3.5" aria-hidden />
            {t("common.refresh")}
          </Button>
        }
      />

      <DataSurface>
        <DataSurfaceToolbar className="space-y-3">
          {isPhone ? (
            <PhoneFilterBar
              search={searchField}
              timeRange={timeRange}
              timeRanges={timeRanges}
              onTimeRangeChange={changeTimeRange}
              hiddenCount={extraFilters.length + (action === "all" ? 0 : 1) + (status === "all" ? 0 : 1)}
              open={filtersOpen}
              onToggle={() => setFiltersOpen((current) => !current)}
              controls={filtersId}
              summary={null}
            />
          ) : null}
          {foldedFilters.length > 0 ? (
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
              <ul aria-label={t("credentialGrants.appliedFilters")} className="contents">
                {foldedFilters.map((filter) => (
                  <li key={filter.id} className={cn("min-w-0 [overflow-wrap:anywhere]", filter.invalid && "text-destructive")}>
                    {t(filter.invalid ? "credentialGrants.appliedFilterInvalid" : "credentialGrants.appliedFilter", {
                      label: filter.label,
                      value: filter.value,
                    })}
                  </li>
                ))}
              </ul>
              <Button type="button" size="sm" variant="ghost" className="h-11 md:h-8" onClick={clearFoldedFilters}>
                {t("credentialGrants.clearExtraFilters")}
              </Button>
            </div>
          ) : null}
          <div id={filtersId} hidden={!filtersShown} className={filtersShown ? "space-y-3" : undefined}>
          {filtersShown ? <>
          <div className="filter-panel space-y-3">
            <div className="grid items-start gap-2 md:grid-cols-2 xl:grid-cols-[1fr_1fr_1.4fr_auto]">
              {isPhone ? null : searchField}
              <Select className="h-11 md:h-9" value={action} onChange={filterChange(setAction)} aria-label={t("credentialGrants.actionFilter")}>
                <option value="all">{t("credentialGrants.allActions")}</option>
                {actionOptions.map((item) => <option key={item} value={item}>{t(actionLabelKeys[item])}</option>)}
              </Select>
              <div className="space-y-1">
                <Select
                  className="h-11 md:h-9"
                  value={status}
                  onChange={filterChange(setStatus)}
                  aria-label={t("credentialGrants.statusFilter")}
                  aria-describedby={statusHintId}
                >
                  <option value="all">{t("credentialGrants.allStatuses")}</option>
                  {primaryStatusOptions.map((item) => <option key={item} value={item}>{t(`credentialGrants.statuses.${item}`)}</option>)}
                  <optgroup label={t("credentialGrants.historicalStatuses")}>
                    {historicalStatusOptions.map((item) => <option key={item} value={item}>{t(`credentialGrants.statuses.${item}`)}</option>)}
                  </optgroup>
                </Select>
                <p id={statusHintId} className="px-1 text-xs leading-relaxed text-muted-foreground">{t("credentialGrants.statusHint")}</p>
              </div>
              <Button
                type="button"
                variant="outline"
                aria-expanded={showMoreFilters}
                aria-controls={moreFiltersId}
                onClick={() => setShowMoreFilters((prev) => !prev)}
                className={cn(
                  "h-11 justify-between gap-2 md:h-9",
                  (showMoreFilters || extraFilters.length > 0) && "bg-accent text-foreground",
                )}
              >
                <span className="inline-flex items-center gap-1.5">
                  <SlidersHorizontal className="size-3.5" aria-hidden />
                  <span>{t("common.moreFilters")}</span>
                </span>
                <span className="inline-flex items-center gap-1">
                  {extraFilters.length > 0 ? (
                    <Badge tone={invalid ? "destructive" : "info"} dot={false}>{extraFilters.length}</Badge>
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
              className={showMoreFilters ? "grid items-start gap-2 border-t border-border/60 pt-3 md:grid-cols-2 xl:grid-cols-3" : undefined}
            >
              {showMoreFilters ? (
                <>
                  <Select className="h-11 md:h-9" value={requesterRole} onChange={filterChange(setRequesterRole)} aria-label={t("credentialGrants.requesterRoleFilter")}>
                    <option value="all">{t("credentialGrants.allRoles")}</option>
                    <option value="admin">{t("users.roles.admin")}</option>
                    <option value="operator">{t("users.roles.operator")}</option>
                    <option value="viewer">{t("users.roles.viewer")}</option>
                  </Select>
                  <Select className="h-11 md:h-9" value={purpose} onChange={filterChange(setPurpose)} aria-label={t("credentialGrants.purposeFilter")}>
                    <option value="all">{t("credentialGrants.allPurposes")}</option>
                    {purposeOptions.map((item) => <option key={item} value={item}>{t(`credentialGrants.purposes.${item}`)}</option>)}
                  </Select>
                  {idFilters.map((filter) => {
                    const errorId = `${moreFiltersId}-${filter.id}-error`;
                    return (
                      <div key={filter.id}>
                        <Input
                          className="h-11 md:h-9"
                          placeholder={filter.label}
                          aria-label={filter.ariaLabel}
                          aria-invalid={filter.invalid ? true : undefined}
                          aria-describedby={filter.invalid ? errorId : undefined}
                          inputMode="numeric"
                          value={filter.value}
                          onChange={filterChange((value) => {
                            filter.set(value);
                            // Fixing the ID reads the list again, even when the query equals the last one answered.
                            if (parseIdFilter(value) === null) setSettledKey(null);
                          })}
                        />
                        {filter.invalid ? (
                          <p id={errorId} className="mt-1 px-1 text-xs text-destructive">{t("credentialGrants.idFilterInvalid")}</p>
                        ) : null}
                      </div>
                    );
                  })}
                </>
              ) : null}
            </div>
          </div>

          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center gap-2">
              {isPhone ? null : timeRanges.map((item) => (
                <Button
                  key={item.value}
                  size="sm"
                  variant="outline"
                  aria-pressed={timeRange === item.value}
                  className={cn(timeRange === item.value && "bg-accent text-foreground")}
                  onClick={() => changeTimeRange(item.value)}
                >
                  {item.label}
                </Button>
              ))}
              <Button type="button" size="sm" variant="ghost" className="h-11 md:h-8" onClick={resetFilters}>{t("common.resetFilter")}</Button>
            </div>
            <p className="text-xs text-muted-foreground">{t("credentialGrants.timeRangeHint")}</p>
          </div>
          </> : null}
          </div>
        </DataSurfaceToolbar>

        {/* A new query owns a new result state: old rows, counts and details disappear synchronously. */}
        {invalid ? (
          <DataSurfaceContent>
            <p role="status" className="py-6 text-sm">{t("credentialGrants.invalidFilters")}</p>
          </DataSurfaceContent>
        ) : (
          <GrantResults
            key={queryKey}
            queryKey={queryKey}
            token={token}
            query={request.query}
            onPageChange={setPage}
            onRefresh={() => setRevision((value) => value + 1)}
            onSettled={setSettledKey}
          />
        )}
      </DataSurface>
    </div>
  );
}

function GrantResults({ queryKey, token, query, onPageChange, onRefresh, onSettled }: {
  queryKey: string;
  token: string;
  query: CredentialAccessGrantListOptions;
  onPageChange: (page: number) => void;
  onRefresh: () => void;
  onSettled: (key: string) => void;
}) {
  const { t } = useTranslation();
  const [state, setState] = useState<GrantLoadState>({ status: "loading" });
  const [selected, setSelected] = useState<CredentialAccessGrant | null>(null);
  // Browser clock for expiry indications only; it never drives requests or authorization.
  const [now, setNow] = useState(Date.now);
  const epochRef = useRef(0);
  // The detail dialog has no Radix trigger, so remember which desktop/mobile button opened it.
  const detailOpenerRef = useRef<HTMLButtonElement | null>(null);

  useLayoutEffect(() => {
    // Both passes move the epoch so a StrictMode remount cannot revive a discarded request.
    epochRef.current += 1;
    return () => {
      epochRef.current += 1;
    };
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    const epoch = epochRef.current;
    const generation = getAuthSessionGeneration();
    const current = () => {
      const identity = getAuthIdentitySnapshot();
      return epochRef.current === epoch
        && !controller.signal.aborted
        && identity.token === token
        && identity.role === "admin"
        && getAuthSessionGeneration() === generation
        && !isAuthTransitionActive();
    };
    if (current()) {
      apiClient.listCredentialAccessGrants(token, query, { signal: controller.signal }).then(
        (data) => {
          if (!current()) return;
          setNow(Date.now());
          setState({ status: "ready", data });
          onSettled(queryKey);
        },
        (error: unknown) => {
          if (!current()) return;
          const forbidden = error instanceof ApiError && (error.httpStatus ?? error.status) === 403;
          setState({ status: "error", forbidden });
          onSettled(queryKey);
        },
      );
    }
    return () => controller.abort();
  }, [token, query, queryKey, onSettled]);

  const rows = state.status === "ready" ? state.data.items : [];
  const hasPendingExpiry = rows.some((row) => row.expiresAtMs !== undefined && row.expiresAtMs > now);
  useVisibilityPolling(() => setNow(Date.now()), 1000, { enabled: hasPendingExpiry, immediate: false });

  return (
    <>
      <DataSurfaceContent className="space-y-4">
        {state.status === "ready" ? (
          <div className="flex flex-wrap items-center gap-2">
            <Badge tone="neutral" dot={false}>{t("credentialGrants.pageCount", { count: state.data.items.length })}</Badge>
            <Badge tone="neutral" dot={false}>{t("credentialGrants.total", { count: state.data.total })}</Badge>
          </div>
        ) : null}

        {state.status === "loading" ? (
          <p role="status" className="py-6 text-sm text-muted-foreground">{t("common.loading")}</p>
        ) : null}

      {state.status === "error" ? (
        <div className="space-y-3 rounded-lg border border-border p-4">
          <p role="alert" className="text-sm">{t(state.forbidden ? "credentialGrants.errorForbidden" : "credentialGrants.loadFailed")}</p>
          <Button size="sm" variant="outline" onClick={onRefresh}>{t("common.retry")}</Button>
        </div>
      ) : null}

      {state.status === "ready" && rows.length === 0 ? <EmptyState title={t("credentialGrants.emptyTitle")} /> : null}

      {rows.length > 0 ? (
        <>
          <ul aria-label={t("credentialGrants.pageTitle")} className="grid gap-3 sm:grid-cols-2 md:hidden lg:grid-cols-3">
            {rows.map((row) => (
              <li key={row.id} className="rounded-lg border border-border p-3 transition-colors hover:bg-accent">
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0">
                    <p className="font-medium [overflow-wrap:anywhere]">{row.requesterUsername || "-"}</p>
                    <p className="text-xs text-muted-foreground">{requesterIdentity(row, t)}</p>
                  </div>
                  <div className="shrink-0 text-right"><GrantStatus grant={row} now={now} /></div>
                </div>
                <p className="mt-2 text-sm">{t("credentialGrants.colExpiresAt")}：<GrantExpiry grant={row} now={now} timeOnly={outlivedExpiry(row, now)} /></p>
                <div className="mt-2 space-y-1 text-xs text-muted-foreground">
                  <p>{t("credentialGrants.colAction")}：<GrantAction action={row.action} /></p>
                  <p>{t("credentialGrants.colPurpose")}：{t(`credentialGrants.purposes.${row.purpose}`)}</p>
                  <p>{t("credentialGrants.colResource")}：{resourceSummary(row, t)}</p>
                  <p>{t("credentialGrants.colCreatedAt")}：{row.createdAt || "-"}</p>
                </div>
                <Button
                  className="mt-3 h-11 w-full"
                  size="sm"
                  variant="outline"
                  onClick={(event) => {
                    detailOpenerRef.current = event.currentTarget;
                    setSelected(row);
                  }}
                >
                  <Eye className="mr-1 size-3.5" aria-hidden />
                  {t("credentialGrants.viewDetails")}
                </Button>
              </li>
            ))}
          </ul>

          <div
            role="region"
            // Keyboard focus enables native horizontal scrolling.
            // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
            tabIndex={0}
            aria-label={t("credentialGrants.pageTitle")}
            className="hidden overflow-x-auto rounded-lg border border-border bg-card md:block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
          >
            <table className="min-w-[1100px] text-left text-sm">
              <thead>
                <tr className="border-b border-border bg-muted/35 text-mini uppercase tracking-wide text-muted-foreground">
                  <th scope="col" className="px-3 py-2.5">{t("credentialGrants.colCreatedAt")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialGrants.colRequester")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialGrants.colAction")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialGrants.colPurpose")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialGrants.colStatus")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialGrants.colExpiresAt")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialGrants.colResource")}</th>
                  <th scope="col" className="px-3 py-2.5">{t("credentialGrants.colDetails")}</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr key={row.id} className="border-b border-border transition-colors duration-200 ease-out hover:bg-muted/40">
                    <td className="px-3 py-2.5">{row.createdAt || "-"}</td>
                    <td className="px-3 py-2.5">
                      {row.requesterUsername || "-"}
                      <span className="block text-xs text-muted-foreground">{requesterIdentity(row, t)}</span>
                    </td>
                    <td className="px-3 py-2.5"><GrantAction action={row.action} /></td>
                    <td className="px-3 py-2.5 text-muted-foreground">{t(`credentialGrants.purposes.${row.purpose}`)}</td>
                    <td className="px-3 py-2.5"><GrantStatus grant={row} now={now} /></td>
                    <td className="px-3 py-2.5"><GrantExpiry grant={row} now={now} timeOnly={outlivedExpiry(row, now)} /></td>
                    <td className="px-3 py-2.5 text-muted-foreground">{resourceSummary(row, t)}</td>
                    <td className="px-3 py-2.5">
                      <Button
                        size="sm"
                        variant="outline"
                        onClick={(event) => {
                          detailOpenerRef.current = event.currentTarget;
                          setSelected(row);
                        }}
                      >
                        <Eye className="mr-1 size-3.5" aria-hidden />
                        {t("credentialGrants.viewDetails")}
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      ) : null}

      </DataSurfaceContent>

      {state.status === "ready" && state.data.total > 0 ? (
        <DataSurfaceFooter>
          <Pagination page={state.data.page} pageSize={state.data.pageSize} total={state.data.total} onPageChange={onPageChange} />
        </DataSurfaceFooter>
      ) : null}

      <Dialog open={selected !== null} onOpenChange={(open) => !open && setSelected(null)}>
        <DialogContent
          size="lg"
          onCloseAutoFocus={(event) => {
            const opener = detailOpenerRef.current;
            detailOpenerRef.current = null;
            if (!opener?.isConnected) return;
            event.preventDefault();
            opener.focus();
          }}
        >
          <DialogHeader>
            <DialogTitle>{t("credentialGrants.detailTitle")}</DialogTitle>
            <DialogDescription>{t("credentialGrants.detailDescription")}</DialogDescription>
          </DialogHeader>
          {selected ? (
            <DialogBody className="space-y-4">
              {outlivedExpiry(selected, now) ? <InlineAlert tone="info" live={false}>{t("credentialGrants.expiredNotice")}</InlineAlert> : null}
              <dl className="grid gap-2 text-sm sm:grid-cols-2">
                <Detail label={t("credentialGrants.colGrantId")} value={selected.id || "-"} />
                <Detail label={t("credentialGrants.colRequesterUserId")} value={selected.requesterUserId || "-"} />
                <Detail label={t("credentialGrants.colRequester")} value={selected.requesterUsername || "-"} />
                <Detail label={t("credentialGrants.colRole")} value={selected.requesterRole ? roleLabel(selected.requesterRole, t) : "-"} />
                <Detail label={t("credentialGrants.colAction")} value={<GrantAction action={selected.action} />} />
                <Detail label={t("credentialGrants.colPurpose")} value={t(`credentialGrants.purposes.${selected.purpose}`)} />
                <Detail
                  label={t("credentialGrants.colStatus")}
                  value={(
                    <>
                      <span>{t(`credentialGrants.statuses.${selected.status}`)}</span>
                      <span className="mt-0.5 block break-normal text-xs text-muted-foreground">{t(`credentialGrants.statusDescriptions.${selected.status}`)}</span>
                    </>
                  )}
                />
                <Detail label={t("credentialGrants.colRequestedTtl")} value={selected.requestedTtlSeconds || "-"} />
                <Detail label={t("credentialGrants.colNodeId")} value={selected.nodeId ?? "-"} />
                <Detail label={t("credentialGrants.colTaskId")} value={selected.taskId ?? "-"} />
                <Detail label={t("credentialGrants.colPolicyId")} value={selected.policyId ?? "-"} />
                <Detail label={t("credentialGrants.colRequestedAt")} value={selected.requestedAt || "-"} />
                <Detail label={t("credentialGrants.colApprovedAt")} value={selected.approvedAt || "-"} />
                <Detail label={t("credentialGrants.colApproverUserId")} value={selected.approverUserId ?? "-"} />
                <Detail label={t("credentialGrants.colApprover")} value={selected.approverUsername || "-"} />
                <Detail label={t("credentialGrants.colExpiresAt")} value={<GrantExpiry grant={selected} now={now} />} />
                <Detail label={t("credentialGrants.colRevokedAt")} value={selected.revokedAt || "-"} />
                <Detail label={t("credentialGrants.colRevokedByUserId")} value={selected.revokedByUserId ?? "-"} />
                <Detail label={t("credentialGrants.colCreatedAt")} value={selected.createdAt || "-"} />
                <Detail label={t("credentialGrants.colUpdatedAt")} value={selected.updatedAt || "-"} />
                <Detail label={t("credentialGrants.colReason")} value={selected.reason || "-"} mono />
              </dl>
            </DialogBody>
          ) : null}
          <DialogFooter>
            <Button variant="outline" className="h-11 md:h-9" onClick={() => setSelected(null)}>{t("common.close")}</Button>
          </DialogFooter>
          <DialogCloseButton className="max-md:right-1 max-md:top-1 max-md:flex max-md:size-11 max-md:items-center max-md:justify-center" />
        </DialogContent>
      </Dialog>
    </>
  );
}

/** Once a grant's time is up, that comes first. The stored state stays below it as the record it is. */
function GrantStatus({ grant, now }: { grant: CredentialAccessGrant; now: number }) {
  const { t } = useTranslation();
  const stored = t(`credentialGrants.statuses.${grant.status}`);
  if (!outlivedExpiry(grant, now)) return <Badge tone={grantStatusTone(grant.status)}>{stored}</Badge>;
  return (
    <>
      <Badge tone="neutral">{t("credentialGrants.expiryElapsed")}</Badge>
      <span className="mt-1 block text-xs text-muted-foreground">{stored}</span>
    </>
  );
}

// The expiry indication uses the browser clock and is shown beside, never instead of, the stored status.
function GrantExpiry({ grant, now, timeOnly = false }: { grant: CredentialAccessGrant; now: number; timeOnly?: boolean }) {
  const { t } = useTranslation();
  const expiresAtMs = grant.expiresAtMs;
  if (expiresAtMs === undefined || !Number.isFinite(expiresAtMs)) {
    return (
      <span className="inline-flex flex-wrap items-baseline gap-x-2">
        <span>-</span>
        <span className="text-xs text-muted-foreground">{t("credentialGrants.expiryUnknown")}</span>
      </span>
    );
  }
  return (
    <span className="inline-flex flex-wrap items-baseline gap-x-2">
      <time className="whitespace-nowrap" dateTime={new Date(expiresAtMs).toISOString()}>{grant.expiresAt}</time>
      {timeOnly ? null : (
        <span className="text-xs text-muted-foreground">
          {t(expiresAtMs <= now ? "credentialGrants.expiryElapsed" : "credentialGrants.expiryPending")}
        </span>
      )}
    </span>
  );
}

/** The action in words, with the exact code that audit records and support refer to. */
function GrantAction({ action }: { action: CredentialAccessGrantAction }) {
  const { t } = useTranslation();
  return (
    <>
      <span>{t(actionLabelKeys[action])}</span>
      {action === "unknown" ? null : <> <span className="break-all font-mono text-xs text-muted-foreground">{action}</span></>}
    </>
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
