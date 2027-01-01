import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link, useLocation } from "react-router-dom";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import { ArrowUpRight, History, Link2, Loader2, RefreshCw, X } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DataSurface, DataSurfaceContent, DataSurfaceHeader } from "@/components/ui/data-surface";
import { EmptyState } from "@/components/ui/empty-state";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Input } from "@/components/ui/input";
import { LoadingState } from "@/components/ui/loading-state";
import { SearchInput } from "@/components/ui/search-input";
import { Select } from "@/components/ui/select";
import { toast } from "@/components/ui/toast-sonner";
import {
  GUIDED_HISTORY_MAX_QUERY_BYTES,
  guidedHistoryQueryBytes,
  type GuidedHistoryFilter,
  type GuidedHistoryItem,
  type GuidedHistoryNode,
  type GuidedHistoryStatus,
} from "@/lib/api/guided-recovery-history-api";
import { formatTime, formatTimeOnly } from "@/lib/date-utils";
import { cn } from "@/lib/utils";

import { guidedFailureKey } from "./guided-recovery-model";
import {
  RECOVERY_HISTORY_ACTIVE_HASH,
  localDayBound,
  recoveryHistoryDetailHref,
  recoveryHistoryDurationParts,
  recoveryHistoryHasReadiness,
  recoveryHistoryStatus,
  type RecoveryHistoryTone,
} from "./recovery-history-model";
import {
  useRecoveryHistory,
  useRecoveryHistoryNodes,
  type RecoveryHistoryFailure,
} from "./use-recovery-history";

const H = "recoveryHistory";
const STATUS_TABS: readonly GuidedHistoryStatus[] = ["all", "active", "history"];
const SEARCH_DEBOUNCE_MS = 300;
const ACTION_CLASS = "touch-target h-auto min-h-11 max-w-full whitespace-normal lg:min-h-8";

export const RECOVERY_HISTORY_HEADING_ID = "recovery-history-title";

export interface RecoveryHistoryPanelProps {
  token: string;
  /** Route context; each starts as a removable filter. Remount the panel when the route context changes. */
  taskId?: number;
  recoveryPointId?: string;
  /** Test seam for the polling interval; 0 disables polling. */
  refreshMs?: number;
  /** Heading level for the surface header (h2 when top-level, h3 under route evidence). */
  headingLevel?: "h2" | "h3";
  /** Primary action placed in the history header, such as browsing recovery points. */
  headerAction?: ReactNode;
}

function shortId(value: string): string {
  return `${value.slice(0, 8)}…${value.slice(-8)}`;
}

function formatHistoryNodeLabel(
  t: TFunction,
  id: number,
  rawName: string | null,
  knownNode: GuidedHistoryNode | undefined,
  duplicateNames: ReadonlySet<string>,
  forceId = false,
): string {
  const name = rawName ?? knownNode?.name ?? null;
  if (name === null) return t(`${H}.row.nodeFallback`, { id });
  const withId = forceId || duplicateNames.has(name)
    ? t(`${H}.row.nodeWithId`, { name, id })
    : name;
  return knownNode?.archived === true
    ? t(`${H}.row.nodeArchived`, { name: withId })
    : withId;
}

function formatDuration(t: TFunction, ms: number): string {
  const { hours, minutes, seconds } = recoveryHistoryDurationParts(ms);
  if (hours > 0) return t(`${H}.duration.hours`, { hours, minutes });
  if (minutes > 0) return t(`${H}.duration.minutes`, { minutes, seconds });
  return t(`${H}.duration.seconds`, { seconds });
}

function failureMessage(t: TFunction, failure: RecoveryHistoryFailure): string {
  switch (failure.error) {
    case "forbidden":
      return t(`${H}.error.forbidden`);
    case "rate_limited":
      return failure.retryAfterSeconds === null
        ? t(`${H}.error.rateLimited`)
        : t(`${H}.error.rateLimitedAfter`, { seconds: failure.retryAfterSeconds });
    case "unavailable":
      return t(`${H}.error.unavailable`);
    case "invalid_response":
      return t(`${H}.error.invalidResponse`);
    case "invalid_request":
      return t(`${H}.error.invalidRequest`);
    case "generic":
      return t(`${H}.error.generic`);
  }
}

/**
 * The signed-in admin's own guided restores, across devices: in-progress and finished, filterable and paged.
 * Read-only; every row links to the guided job detail, which stays the authority for the outcome.
 */
export function RecoveryHistoryPanel({
  token,
  taskId,
  recoveryPointId,
  refreshMs,
  headingLevel = "h3",
  headerAction,
}: RecoveryHistoryPanelProps) {
  const { t } = useTranslation();
  const ids = useId();
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const { hash } = useLocation();
  const activeEntry = hash === RECOVERY_HISTORY_ACTIVE_HASH;
  const [status, setStatus] = useState<GuidedHistoryStatus>(activeEntry ? "active" : "all");

  // Arriving from an in-progress entry point lands on this list, not on the page top.
  useEffect(() => {
    if (!activeEntry) return;
    const heading = document.getElementById(RECOVERY_HISTORY_HEADING_ID);
    heading?.scrollIntoView?.({ block: "start" });
    heading?.focus();
  }, [activeEntry]);
  const [nodeId, setNodeId] = useState("");
  const [fromDay, setFromDay] = useState("");
  const [toDay, setToDay] = useState("");
  const [searchInput, setSearchInput] = useState("");
  const [q, setQ] = useState("");
  const [pointFilter, setPointFilter] = useState(recoveryPointId);
  const [taskFilter, setTaskFilter] = useState(taskId);
  const [extraFiltersOpen, setExtraFiltersOpen] = useState(false);

  useEffect(() => {
    const trimmed = searchInput.trim();
    if (trimmed === q) return;
    const timer = window.setTimeout(() => setQ(trimmed), SEARCH_DEBOUNCE_MS);
    return () => window.clearTimeout(timer);
  }, [q, searchInput]);

  const from = localDayBound(fromDay, false);
  const to = localDayBound(toDay, true);
  const rangeInvalid = from !== null && to !== null && from.getTime() > to.getTime();
  const searchTooLong = guidedHistoryQueryBytes(searchInput.trim()) > GUIDED_HISTORY_MAX_QUERY_BYTES;
  const targetNodeId = nodeId === "" ? undefined : Number(nodeId);
  const filter: GuidedHistoryFilter | null = rangeInvalid || searchTooLong ? null : {
    status,
    targetNodeId,
    recoveryPointId: pointFilter,
    taskId: taskFilter,
    from: from ?? undefined,
    to: to ?? undefined,
    q: q === "" ? undefined : q,
  };
  const filterKey = JSON.stringify([status, nodeId, fromDay, toDay, q, pointFilter ?? "", taskFilter ?? 0]);
  const filtered = nodeId !== "" || fromDay !== "" || toDay !== "" || searchInput.trim() !== "" ||
    pointFilter !== undefined || taskFilter !== undefined;

  const history = useRecoveryHistory({ token, enabled: true, filter, filterKey, refreshMs });
  const nodes = useRecoveryHistoryNodes(token, true);
  const view = history.view;
  const nodeMap = new Map<number, GuidedHistoryNode>();
  const nameCounts = new Map<string, number>();
  if (nodes.status === "ready") {
    for (const node of nodes.items) {
      nodeMap.set(node.id, node);
      nameCounts.set(node.name, (nameCounts.get(node.name) ?? 0) + 1);
    }
  }
  const duplicateNodeNames = new Set<string>(
    [...nameCounts.entries()].filter(([, count]) => count > 1).map(([name]) => name),
  );

  const clearFilters = () => {
    setNodeId("");
    setFromDay("");
    setToDay("");
    setSearchInput("");
    setQ("");
    setPointFilter(undefined);
    setTaskFilter(undefined);
  };

  const handleTabKeyDown = (event: KeyboardEvent<HTMLButtonElement>, index: number) => {
    let next: number | null = null;
    if (event.key === "ArrowRight") next = (index + 1) % STATUS_TABS.length;
    else if (event.key === "ArrowLeft") next = (index - 1 + STATUS_TABS.length) % STATUS_TABS.length;
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = STATUS_TABS.length - 1;
    if (next === null) return;
    event.preventDefault();
    setStatus(STATUS_TABS[next]);
    tabRefs.current[next]?.focus();
  };

  const searchId = `${ids}-search`;
  const searchHintId = `${ids}-search-hint`;
  const extraFiltersId = `${ids}-extra-filters`;
  const nodeSelectId = `${ids}-node`;
  const nodeHintId = `${ids}-node-hint`;
  const nodeUnavailableId = `${nodeSelectId}-hint`;
  const fromId = `${ids}-from`;
  const toId = `${ids}-to`;
  const rangeHintId = `${ids}-range-hint`;
  const panelId = `${ids}-panel`;
  const extraFilterCount = (nodeId !== "" ? 1 : 0) + (fromDay !== "" ? 1 : 0) + (toDay !== "" ? 1 : 0);
  const showExtraFilters = extraFiltersOpen || rangeInvalid;

  return (
    <DataSurface aria-labelledby={RECOVERY_HISTORY_HEADING_ID}>
      <DataSurfaceHeader
        headingLevel={headingLevel}
        title={(
          <span id={RECOVERY_HISTORY_HEADING_ID} tabIndex={-1} className="inline-flex flex-wrap items-center gap-2 outline-none">
            {t(`${H}.title`)}
            {view !== null && view.activeCount > 0 ? (
              <Badge tone="info">{t(`${H}.activeSummary`, { count: view.activeCount })}</Badge>
            ) : null}
          </span>
        )}
        actions={(
          <div className="flex flex-wrap items-center justify-end gap-2">
            {view !== null ? (
              <span className="text-xs tabular-nums text-muted-foreground">
                {history.autoRefreshing ? `${t(`${H}.autoRefresh`)} · ` : ""}
                {t(`${H}.updatedAt`, { time: formatTimeOnly(new Date(view.loadedAt).toISOString()) })}
              </span>
            ) : null}
            <Button
              variant="outline"
              size="sm"
              className={ACTION_CLASS}
              onClick={history.refresh}
              disabled={filter === null}
              aria-busy={history.loading}
            >
              {history.loading && view !== null ? (
                <Loader2 className="size-4 animate-spin" aria-hidden />
              ) : (
                <RefreshCw className="size-4" aria-hidden />
              )}
              {history.loading && view !== null ? t(`${H}.refreshing`) : t(`${H}.refresh`)}
            </Button>
            {headerAction}
          </div>
        )}
      />
      <DataSurfaceContent className="space-y-4">
        <div className="flex flex-col gap-3">
          <div
            role="tablist"
            aria-label={t(`${H}.tabs.label`)}
            className="inline-flex w-full min-w-0 max-w-md overflow-x-auto rounded-lg border border-border bg-muted/40 p-1 sm:w-auto"
          >
            {STATUS_TABS.map((tab, index) => (
              <button
                key={tab}
                ref={(element) => {
                  tabRefs.current[index] = element;
                }}
                type="button"
                role="tab"
                id={`${ids}-tab-${tab}`}
                aria-selected={status === tab}
                aria-controls={panelId}
                tabIndex={status === tab ? 0 : -1}
                onClick={() => setStatus(tab)}
                onKeyDown={(event) => handleTabKeyDown(event, index)}
                className={cn(
                  "touch-target min-h-11 flex-auto whitespace-nowrap rounded-md px-2.5 text-sm font-medium transition-colors sm:px-3 lg:min-h-8",
                  "focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                  status === tab
                    ? "bg-card text-foreground shadow-sm"
                    : "text-muted-foreground hover:text-foreground",
                )}
              >
                {t(`${H}.tabs.${tab}`)}
                {tab === "active" && view !== null && view.activeCount > 0 ? (
                  <span className="ml-1.5 tabular-nums text-xs text-muted-foreground">{view.activeCount}</span>
                ) : null}
              </button>
            ))}
          </div>

          <fieldset className="grid min-w-0 gap-3 sm:grid-cols-2 xl:grid-cols-[minmax(0,2fr)_minmax(0,1fr)_minmax(0,0.8fr)_minmax(0,0.8fr)]">
            <legend className="sr-only">{t(`${H}.filters.label`)}</legend>
            <div className="grid min-w-0 gap-1 sm:col-span-2 xl:col-span-1">
              <label htmlFor={searchId} className="text-xs font-medium text-muted-foreground">
                {t(`${H}.filters.search`)}
              </label>
              <div className="flex min-w-0 gap-2">
                <SearchInput
                  id={searchId}
                  type="search"
                  value={searchInput}
                  placeholder={t(`${H}.filters.searchPlaceholder`)}
                  onChange={(event) => setSearchInput(event.target.value)}
                  aria-invalid={searchTooLong}
                  aria-describedby={searchTooLong ? searchHintId : undefined}
                  className="min-h-11 min-w-0 flex-1 lg:min-h-9"
                />
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="touch-target min-h-11 shrink-0 sm:hidden"
                  aria-expanded={showExtraFilters}
                  aria-controls={extraFiltersId}
                  onClick={() => setExtraFiltersOpen((value) => !value)}
                >
                  {showExtraFilters ? t(`${H}.filters.hideFilters`) : t("common.moreFilters")}
                  {extraFilterCount > 0 ? <span className="ml-1 tabular-nums">({extraFilterCount})</span> : null}
                </Button>
              </div>
              {searchTooLong ? (
                <p id={searchHintId} className="text-xs text-[hsl(var(--destructive-text))]">
                  {t(`${H}.filters.searchTooLong`)}
                </p>
              ) : null}
            </div>
            <div id={extraFiltersId} className={cn(showExtraFilters ? "contents" : "hidden sm:contents")}>
              <div className="grid min-w-0 gap-1">
                <label htmlFor={nodeSelectId} className="text-xs font-medium text-muted-foreground">
                  {t(`${H}.filters.node`)}
                </label>
                <Select
                  id={nodeSelectId}
                  value={nodeId}
                  onChange={(event) => setNodeId(event.target.value)}
                  disabled={nodes.status !== "ready"}
                  aria-describedby={nodes.status === "error" ? `${nodeHintId} ${nodeUnavailableId}` : nodeHintId}
                  className="min-h-11 lg:min-h-9"
                >
                  <option value="">{t(`${H}.filters.allNodes`)}</option>
                  {nodes.status === "ready"
                    ? nodes.items.map((node) => (
                      <option key={node.id} value={String(node.id)}>
                        {formatHistoryNodeLabel(t, node.id, node.name, node, duplicateNodeNames)}
                      </option>
                    ))
                    : null}
                </Select>
                <p id={nodeHintId} className="text-xs text-muted-foreground">
                  {t(`${H}.filters.nodeHint`)}
                </p>
                {nodes.status === "error" ? (
                  <p id={nodeUnavailableId} className="text-xs text-muted-foreground">
                    {t(`${H}.filters.nodesUnavailable`)}
                  </p>
                ) : null}
              </div>
              <div className="grid min-w-0 gap-1">
                <label htmlFor={fromId} className="text-xs font-medium text-muted-foreground">
                  {t(`${H}.filters.from`)}
                </label>
                <Input
                  id={fromId}
                  type="date"
                  value={fromDay}
                  max={toDay || undefined}
                  onChange={(event) => setFromDay(event.target.value)}
                  aria-invalid={rangeInvalid}
                  aria-describedby={rangeInvalid ? rangeHintId : undefined}
                  className="min-h-11 lg:min-h-9"
                />
              </div>
              <div className="grid min-w-0 gap-1">
                <label htmlFor={toId} className="text-xs font-medium text-muted-foreground">
                  {t(`${H}.filters.to`)}
                </label>
                <Input
                  id={toId}
                  type="date"
                  value={toDay}
                  min={fromDay || undefined}
                  onChange={(event) => setToDay(event.target.value)}
                  aria-invalid={rangeInvalid}
                  aria-describedby={rangeInvalid ? rangeHintId : undefined}
                  className="min-h-11 lg:min-h-9"
                />
              </div>
              {rangeInvalid ? (
                <p id={rangeHintId} className="text-xs text-[hsl(var(--destructive-text))] sm:col-span-2 xl:col-span-4">
                  {t(`${H}.filters.rangeInvalid`)}
                </p>
              ) : null}
            </div>
          </fieldset>

          {pointFilter !== undefined || taskFilter !== undefined || filtered ? (
            <div className="flex flex-wrap items-center gap-2">
              {pointFilter !== undefined ? (
                <FilterChip
                  label={t(`${H}.filters.point`, { id: shortId(pointFilter) })}
                  removeLabel={t(`${H}.filters.removeFilter`, { label: t(`${H}.filters.point`, { id: shortId(pointFilter) }) })}
                  onRemove={() => setPointFilter(undefined)}
                />
              ) : null}
              {taskFilter !== undefined ? (
                <FilterChip
                  label={t(`${H}.filters.task`, { id: taskFilter })}
                  removeLabel={t(`${H}.filters.removeFilter`, { label: t(`${H}.filters.task`, { id: taskFilter }) })}
                  onRemove={() => setTaskFilter(undefined)}
                />
              ) : null}
              {filtered ? (
                <Button variant="ghost" size="sm" className={ACTION_CLASS} onClick={clearFilters}>
                  {t(`${H}.filters.clear`)}
                </Button>
              ) : null}
            </div>
          ) : null}
        </div>

        <div
          id={panelId}
          role="tabpanel"
          aria-labelledby={`${ids}-tab-${status}`}
          aria-busy={history.loading}
          className="min-w-0"
        >
          {filter === null ? null : view === null ? (
            history.failure !== null ? (
              <InlineAlert tone="critical" title={t(`${H}.error.title`)}>
                <p>{failureMessage(t, history.failure)}</p>
                <div className="mt-2 flex flex-wrap gap-2">
                  {history.failure.error === "invalid_request" && filtered ? (
                    <Button size="sm" variant="outline" className={ACTION_CLASS} onClick={clearFilters}>
                      {t(`${H}.filters.clear`)}
                    </Button>
                  ) : (
                    <Button size="sm" variant="outline" className={ACTION_CLASS} onClick={history.refresh}>
                      {t(`${H}.error.retry`)}
                    </Button>
                  )}
                </div>
              </InlineAlert>
            ) : (
              <LoadingState
                title={t(`${H}.loading`)}
                description={history.slow ? t(`${H}.slow`) : undefined}
                rows={3}
              />
            )
          ) : (
            <div className="space-y-3">
              {history.failure !== null ? (
                <InlineAlert tone="warning" title={t(`${H}.error.title`)}>
                  <p>
                    {failureMessage(t, history.failure)}{" "}
                    {t(`${H}.error.stale`, { time: formatTimeOnly(new Date(view.loadedAt).toISOString()) })}
                  </p>
                  <Button size="sm" variant="outline" className={cn(ACTION_CLASS, "mt-2")} onClick={history.refresh}>
                    {t(`${H}.error.retry`)}
                  </Button>
                </InlineAlert>
              ) : history.slow ? (
                <p role="status" className="text-xs text-muted-foreground">{t(`${H}.slow`)}</p>
              ) : null}
              {view.items.length === 0 ? (
                <EmptyState
                  icon={History}
                  className="border border-dashed border-border shadow-none"
                  title={filtered
                    ? t(`${H}.empty.filteredTitle`)
                    : status === "active"
                      ? t(`${H}.empty.activeTitle`)
                      : t(`${H}.empty.title`)}
                  description={filtered
                    ? t(`${H}.empty.filteredBody`)
                    : status === "active"
                      ? t(`${H}.empty.activeBody`)
                      : t(`${H}.empty.body`)}
                  action={filtered ? (
                    <Button size="sm" variant="outline" className={ACTION_CLASS} onClick={clearFilters}>
                      {t(`${H}.filters.clear`)}
                    </Button>
                  ) : undefined}
                />
              ) : (
                <ul
                  aria-label={t(`${H}.list.label`)}
                  className={cn(
                    "divide-y divide-border overflow-hidden rounded-lg border border-border",
                    history.loading && "opacity-70 transition-opacity",
                  )}
                >
                  {view.items.map((item) => (
                    <RecoveryHistoryRow
                      key={item.jobId}
                      item={item}
                      nodeMap={nodeMap}
                      duplicateNodeNames={duplicateNodeNames}
                      observedAt={view.loadedAt}
                    />
                  ))}
                </ul>
              )}
              {history.moreFailure !== null ? (
                <InlineAlert tone="warning" title={t(`${H}.error.moreTitle`)}>
                  <p>
                    {history.moreFailure.error === "invalid_request"
                      ? t(`${H}.error.expired`)
                      : failureMessage(t, history.moreFailure)}
                  </p>
                  <div className="mt-2 flex flex-wrap gap-2">
                    {history.moreFailure.error === "invalid_request" ? null : (
                      <Button size="sm" variant="outline" className={ACTION_CLASS} onClick={history.loadMore}>
                        {t(`${H}.error.retry`)}
                      </Button>
                    )}
                    <Button size="sm" variant="ghost" className={ACTION_CLASS} onClick={history.refresh}>
                      {t(`${H}.error.restart`)}
                    </Button>
                  </div>
                </InlineAlert>
              ) : null}
              {view.nextCursor !== null && history.moreFailure === null ? (
                <div className="flex justify-center">
                  <Button
                    variant="outline"
                    className={ACTION_CLASS}
                    onClick={history.loadMore}
                    disabled={history.moreLoading || history.loading}
                    aria-busy={history.moreLoading}
                  >
                    {history.moreLoading ? <Loader2 className="size-4 animate-spin" aria-hidden /> : null}
                    {history.moreLoading ? t(`${H}.list.loadingMore`) : t(`${H}.list.loadMore`)}
                  </Button>
                </div>
              ) : view.nextCursor === null && view.pages > 1 ? (
                <p className="text-center text-xs text-muted-foreground">{t(`${H}.list.end`)}</p>
              ) : null}
            </div>
          )}
        </div>
      </DataSurfaceContent>
    </DataSurface>
  );
}

function FilterChip({
  label,
  removeLabel,
  onRemove,
}: {
  label: string;
  removeLabel: string;
  onRemove: () => void;
}) {
  return (
    <span className="inline-flex min-h-8 items-center gap-1 rounded-full border border-border bg-muted/40 pl-3 pr-1 text-xs text-foreground">
      <span className="font-mono">{label}</span>
      <button
        type="button"
        onClick={onRemove}
        aria-label={removeLabel}
        className="touch-target inline-flex size-7 items-center justify-center rounded-full text-muted-foreground hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        <X className="size-3.5" aria-hidden />
      </button>
    </span>
  );
}

const STATUS_ICON_TONE: Record<RecoveryHistoryTone, string> = {
  info: "bg-info",
  success: "bg-success",
  warning: "bg-warning",
  destructive: "bg-destructive",
  neutral: "bg-muted-foreground/50",
};

function RecoveryHistoryRow({
  item,
  nodeMap,
  duplicateNodeNames,
  observedAt,
}: {
  item: GuidedHistoryItem;
  nodeMap: ReadonlyMap<number, GuidedHistoryNode>;
  duplicateNodeNames: ReadonlySet<string>;
  /** When this row was read; elapsed time is measured to it, never to a clock the list did not observe. */
  observedAt: number;
}) {
  const { t } = useTranslation();
  const status = recoveryHistoryStatus(item);
  const hasReadiness = recoveryHistoryHasReadiness(item);
  const name = item.taskName ?? t(`${H}.row.pointFallback`, { id: shortId(item.recoveryPointId) });
  const started = formatTime(new Date(item.createdAt).toISOString());
  const href = recoveryHistoryDetailHref(item);
  const destination = item.absoluteDestination ?? item.destination;
  const appNode = nodeMap.get(item.targetNodeId);
  const dbNodeId = item.databaseTargetNodeId;
  const dbNode = dbNodeId !== null ? nodeMap.get(dbNodeId) : undefined;
  const isSplit = dbNodeId !== null;
  const resolvedAppName = item.nodeName ?? appNode?.name ?? null;
  const resolvedDbName = dbNodeId !== null ? (item.databaseNodeName ?? dbNode?.name ?? null) : null;
  const sameNameInRow = isSplit && resolvedAppName !== null && resolvedAppName === resolvedDbName;
  const appNodeLabel = formatHistoryNodeLabel(t, item.targetNodeId, item.nodeName, appNode, duplicateNodeNames, sameNameInRow);
  const dbNodeLabel = dbNodeId !== null
    ? formatHistoryNodeLabel(t, dbNodeId, item.databaseNodeName, dbNode, duplicateNodeNames, sameNameInRow)
    : null;
  // A later readiness check supersedes the recorded failure; the detail keeps it in the execution record.
  const showFailure = item.failureCode !== null && !hasReadiness &&
    (status.tone === "warning" || status.tone === "destructive");
  const percent = item.totalItems > 0 ? Math.min(100, Math.round((item.completedItems / item.totalItems) * 100)) : null;

  const copyLink = async () => {
    try {
      await navigator.clipboard.writeText(new URL(href, window.location.origin).href);
      toast.success(t(`${H}.row.copied`));
    } catch {
      toast.error(t(`${H}.row.copyFailed`));
    }
  };

  return (
    <li className="relative grid gap-3 bg-card p-4 sm:grid-cols-[minmax(0,1fr)_auto] sm:items-start">
      <span aria-hidden className={cn("absolute inset-y-0 left-0 w-1", STATUS_ICON_TONE[status.tone])} />
      <div className="min-w-0 space-y-2">
        <Badge tone={status.tone} className="max-w-full whitespace-normal text-left leading-snug">
          {t(`${H}.status.${status.key}`)}
        </Badge>
        <p className="min-w-0 break-words text-sm font-semibold text-foreground [overflow-wrap:anywhere]">{name}</p>
        <dl className="grid min-w-0 gap-x-4 gap-y-1 text-xs sm:grid-cols-[auto_minmax(0,1fr)]">
          {isSplit ? (
            <>
              <dt className="text-muted-foreground">{t(`${H}.row.appTarget`)}</dt>
              <dd className="min-w-0 break-words text-foreground [overflow-wrap:anywhere]">{appNodeLabel}</dd>
              <dt className="text-muted-foreground">{t(`${H}.row.databaseTarget`)}</dt>
              <dd className="min-w-0 break-words text-foreground [overflow-wrap:anywhere]">{dbNodeLabel}</dd>
            </>
          ) : (
            <>
              <dt className="text-muted-foreground">{t(`${H}.row.target`)}</dt>
              <dd className="min-w-0 break-words text-foreground [overflow-wrap:anywhere]">{appNodeLabel}</dd>
            </>
          )}
          <dt className="text-muted-foreground">{t(isSplit ? `${H}.row.appDestination` : `${H}.row.destination`)}</dt>
          <dd className="min-w-0">
            <code className="break-all font-mono text-foreground [overflow-wrap:anywhere]">{destination}</code>
          </dd>
          <dt className="text-muted-foreground">{t(`${H}.row.started`)}</dt>
          <dd className="min-w-0 tabular-nums text-foreground">
            {started}
            <span className="text-muted-foreground">
              {" · "}
              {status.inProgress
                ? t(`${H}.row.runningFor`, {
                  duration: formatDuration(t, Math.max(observedAt, item.updatedAt) - item.createdAt),
                })
                : hasReadiness && item.guidedReadiness !== null
                  ? t(`${H}.row.rechecked`, { time: formatTime(new Date(item.guidedReadiness.checkedAt).toISOString()) })
                  : t(`${H}.row.lastUpdate`, { time: formatTime(new Date(item.updatedAt).toISOString()) })}
            </span>
          </dd>
          <dt className="text-muted-foreground">{t(`${H}.row.job`)}</dt>
          <dd className="min-w-0">
            <code className="font-mono text-muted-foreground" title={item.jobId}>{shortId(item.jobId)}</code>
          </dd>
        </dl>
        {status.inProgress && percent !== null && !item.filesPublished ? (
          <div className="max-w-md space-y-1">
            <div
              role="progressbar"
              aria-label={t(`${H}.status.${status.key}`)}
              aria-valuemin={0}
              aria-valuemax={item.totalItems}
              aria-valuenow={item.completedItems}
              aria-valuetext={t(`${H}.row.items`, { completed: item.completedItems, total: item.totalItems })}
              className="h-1.5 overflow-hidden rounded-full bg-muted"
            >
              <div className="h-full rounded-full bg-info transition-[width]" style={{ width: `${percent}%` }} />
            </div>
            <p className="text-xs tabular-nums text-muted-foreground">
              {t(`${H}.row.items`, { completed: item.completedItems, total: item.totalItems })}
            </p>
          </div>
        ) : null}
        {showFailure ? (
          <p className="max-w-2xl text-xs leading-5 text-muted-foreground">{t(guidedFailureKey(item.failureCode))}</p>
        ) : null}
      </div>
      <div className="flex flex-wrap gap-2 sm:flex-col sm:items-stretch">
        <Button size="sm" variant="outline" className={ACTION_CLASS} asChild>
          <Link to={href} aria-label={t(`${H}.row.openLabel`, { name, time: started })}>
            <ArrowUpRight className="size-4" aria-hidden />
            {t(`${H}.row.open`)}
          </Link>
        </Button>
        <Button
          size="sm"
          variant="ghost"
          className={ACTION_CLASS}
          onClick={() => void copyLink()}
          aria-label={t(`${H}.row.copyLabel`, { name, time: started })}
        >
          <Link2 className="size-4" aria-hidden />
          {t(`${H}.row.copy`)}
        </Button>
      </div>
    </li>
  );
}
