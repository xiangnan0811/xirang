import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { ArrowLeft, RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceFooter,
  DataSurfaceToolbar,
} from "@/components/ui/data-surface";
import { EmptyState } from "@/components/ui/empty-state";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { Select } from "@/components/ui/select";
import { useNotificationContextOwner } from "@/hooks/use-notification-context-owner";
import { ApiError } from "@/lib/api/core";
import { formatTime } from "@/lib/date-utils";
import {
  channelNumber,
  failedDeliveriesHref,
  fetchFailedDeliveries,
  type FailedDeliveryFilter,
  type FailedDeliveryPage,
} from "@/lib/failed-deliveries";
import { cn } from "@/lib/utils";

const WINDOWS = [
  { hours: 24, label: "24h" },
  { hours: 72, label: "72h" },
  { hours: 168, label: "7d" },
] as const;

type FailedDeliveriesProps = {
  token: string;
  filter: FailedDeliveryFilter | "invalid";
  /** Names for the channel picker. Empty while the channel list is unknown. */
  channels: { id: string; name: string }[];
  refreshVersion: number;
  onClose: () => void;
};

export function FailedDeliveries({ token, filter, channels, refreshVersion, onClose }: FailedDeliveriesProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const location = useLocation();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const ownNavigation = useRef(false);
  const [revision, setRevision] = useState(0);

  // Links elsewhere on the page open this panel above the fold. Its own
  // controls keep their focus.
  useEffect(() => {
    if (ownNavigation.current) ownNavigation.current = false;
    else headingRef.current?.focus();
  }, [location.key]);

  const backButton = (
    <Button size="sm" variant="outline" onClick={onClose}>
      <ArrowLeft className="size-3.5" aria-hidden="true" />
      {t("notifications.failedView.backToNormal")}
    </Button>
  );
  const heading = (
    <h2 ref={headingRef} tabIndex={-1} className="text-sm font-semibold leading-tight text-foreground focus-visible:outline-none">
      {t("notifications.failedView.title")}
    </h2>
  );

  if (filter === "invalid") {
    return (
      <DataSurface aria-label={t("notifications.failedView.title")} className="border-warning/50">
        <DataSurfaceContent className="space-y-3">
          {heading}
          <InlineAlert tone="warning" title={t("notifications.failedView.invalidFilter")}>
            {t("notifications.failedView.invalidFilterDesc")}
          </InlineAlert>
          {backButton}
        </DataSurfaceContent>
      </DataSurface>
    );
  }

  const { hours, integrationId } = filter;
  const options = channels.flatMap(channel => {
    const id = channelNumber(channel.id);
    return id === undefined ? [] : [{ id, name: channel.name }];
  });
  const selected = options.find(option => option.id === integrationId);
  const show = (nextHours: typeof hours, nextIntegration?: number) => {
    ownNavigation.current = true;
    void navigate(failedDeliveriesHref(nextHours, nextIntegration));
  };

  return (
    <DataSurface aria-label={t("notifications.failedView.title")} className="border-destructive/40">
      <div className="flex flex-wrap items-start justify-between gap-3 border-b border-border bg-secondary/30 px-4 py-3">
        <div className="min-w-0 flex-1 basis-64 space-y-1">
          {heading}
          <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">
            {integrationId === undefined
              ? t("notifications.failedView.description", { hours })
              : selected
                ? t("notifications.failedView.descriptionChannel", { hours, id: integrationId, channel: selected.name })
                : t("notifications.failedView.descriptionChannelId", { hours, id: integrationId })}
          </p>
          <p className="text-xs text-muted-foreground">{t("notifications.failedView.readOnlyHint")}</p>
        </div>
        {backButton}
      </div>
      <DataSurfaceToolbar className="flex flex-wrap items-center gap-2">
        <div role="group" aria-label={t("notifications.failedView.windowLabel")} className="flex items-center gap-1">
          {WINDOWS.map(item => (
            <Button
              key={item.hours}
              size="sm"
              variant="outline"
              aria-pressed={hours === item.hours}
              className={cn(hours === item.hours && "bg-accent text-foreground")}
              onClick={() => { if (hours !== item.hours) show(item.hours, integrationId); }}
            >
              {item.label}
            </Button>
          ))}
        </div>
        {options.length > 0 ? (
          <Select
            containerClassName="min-w-0 max-w-full sm:w-56"
            className="truncate"
            aria-label={t("notifications.failedView.colChannel")}
            value={integrationId === undefined ? "all" : String(integrationId)}
            onChange={event => show(hours, event.target.value === "all" ? undefined : Number(event.target.value))}
          >
            <option value="all">{t("notifications.failedView.allChannels")}</option>
            {options.map(option => (
              <option key={option.id} value={String(option.id)}>{option.name} (#{option.id})</option>
            ))}
            {integrationId !== undefined && !selected ? (
              <option value={String(integrationId)}>{t("notifications.failedView.channelFallback", { id: integrationId })}</option>
            ) : null}
          </Select>
        ) : integrationId !== undefined ? (
          <Button size="sm" variant="outline" onClick={() => show(hours)}>{t("notifications.failedView.allChannels")}</Button>
        ) : null}
        <Button size="sm" variant="outline" onClick={() => setRevision(value => value + 1)}>
          <RefreshCw className="size-3.5" aria-hidden="true" />
          {t("notifications.failedView.refreshLabel")}
        </Button>
      </DataSurfaceToolbar>
      {/* A cursor belongs to one window, channel and first read, so each of those starts a new list. */}
      <FailedDeliveryPages
        key={`${hours}:${integrationId ?? "all"}:${revision}:${refreshVersion}`}
        token={token}
        filter={filter}
      />
    </DataSurface>
  );
}

function FailedDeliveryPages({ token, filter }: { token: string; filter: FailedDeliveryFilter }) {
  const { t } = useTranslation();
  const { capture } = useNotificationContextOwner();
  const { hours, integrationId } = filter;
  // Cursors that led here; the first page has none.
  const [trail, setTrail] = useState<string[]>([]);
  const [attempt, setAttempt] = useState(0);
  const request = useMemo(() => ({ cursor: trail.at(-1), attempt }), [trail, attempt]);
  const [result, setResult] = useState<
    | { request: typeof request; page: FailedDeliveryPage }
    | { request: typeof request; page: null; restart: boolean }
    | null
  >(null);

  useEffect(() => {
    const controller = new AbortController();
    const owns = capture();
    void fetchFailedDeliveries(token, { hours, integrationId, cursor: request.cursor, signal: controller.signal }).then(
      page => { if (!controller.signal.aborted && owns()) setResult({ request, page }); },
      (error: unknown) => {
        if (controller.signal.aborted || !owns()) return;
        // The server rejects an expired cursor with 400; only a new first page can recover.
        const restart = request.cursor !== undefined && error instanceof ApiError && (error.httpStatus ?? error.status) === 400;
        setResult({ request, page: null, restart });
      },
    );
    return () => controller.abort();
  }, [token, hours, integrationId, request, capture]);

  const settled = result?.request === request ? result : null;
  const page = settled?.page ?? null;
  const pageNumber = trail.length + 1;

  return (
    <>
      <DataSurfaceContent className="p-0">
        {!settled ? (
          <LoadingState rows={3} />
        ) : settled.page === null ? (
          <div className="p-4">
            <InlineAlert tone="warning" title={t("notifications.failedView.loadFailed")}>
              <Button
                size="sm"
                variant="outline"
                className="mt-1"
                onClick={() => { if (settled.restart) setTrail([]); else setAttempt(value => value + 1); }}
              >
                {t("common.retry")}
              </Button>
            </InlineAlert>
          </div>
        ) : settled.page.items.length === 0 ? (
          <EmptyState
            className="rounded-none border-0 shadow-none dark:border-0"
            title={t(pageNumber > 1 ? "notifications.failedView.pageEmptyTitle" : "notifications.failedView.emptyTitle")}
            description={t(pageNumber > 1 ? "notifications.failedView.pageEmptyDesc" : "notifications.failedView.emptyDesc")}
          />
        ) : (
          <ul aria-label={t("notifications.failedView.title")} className="divide-y divide-border">
            {settled.page.items.map(row => (
              <li key={row.id} className="grid gap-x-4 gap-y-2 px-4 py-3 text-sm sm:grid-cols-[minmax(0,1fr)_auto] sm:items-center">
                <div className="min-w-0 space-y-1">
                  <p className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
                    <span className="font-medium tabular-nums">{t("notifications.failedView.deliveryId", { id: row.id })}</span>
                    <span className="min-w-0 [overflow-wrap:anywhere]">
                      {row.integrationName.trim()
                        ? `${row.integrationName} (#${row.integrationId})`
                        : t("notifications.failedView.channelFallback", { id: row.integrationId })}
                    </span>
                  </p>
                  <p className="flex flex-wrap gap-x-3 gap-y-0.5 text-xs tabular-nums text-muted-foreground">
                    <time dateTime={row.createdAt}>{t("notifications.failedView.createdAt", { time: formatTime(row.createdAt) })}</time>
                    <span>{t("notifications.failedView.attemptsCount", { count: row.attemptCount })}</span>
                    <span>
                      {row.nextRetryAt
                        ? t("notifications.deliveryNextRetry", { time: formatTime(row.nextRetryAt) })
                        : t("notifications.failedView.noNextRetry")}
                    </span>
                  </p>
                </div>
                {row.alertId === null ? (
                  <span className="text-xs text-muted-foreground">{t("notifications.failedView.orphanAlert")}</span>
                ) : (
                  <Button asChild size="sm" variant="outline" className="justify-self-start sm:justify-self-end">
                    <Link
                      to={`/app/notifications?alert=alert-${row.alertId}`}
                      aria-label={t("notifications.failedView.viewReasonAria", { id: row.id, alertId: row.alertId })}
                    >
                      {t("notifications.failedView.viewReason")}
                    </Link>
                  </Button>
                )}
              </li>
            ))}
          </ul>
        )}
      </DataSurfaceContent>
      {pageNumber > 1 || page?.nextCursor ? (
        <DataSurfaceFooter>
          <nav aria-label={t("notifications.failedView.paginationLabel")} className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
            <span role="status">
              {page
                ? t("notifications.failedView.pageInfo", { page: pageNumber, count: page.items.length })
                : t("notifications.failedView.pageNumber", { page: pageNumber })}
            </span>
            <div className="flex flex-wrap gap-2">
              <Button size="sm" variant="outline" disabled={!settled || pageNumber === 1} onClick={() => setTrail(current => current.slice(0, -1))}>
                {t("common.prevPage")}
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={!page?.nextCursor}
                onClick={() => {
                  const next = page?.nextCursor;
                  if (next) setTrail(current => [...current, next]);
                }}
              >
                {t("common.nextPage")}
              </Button>
            </div>
          </nav>
        </DataSurfaceFooter>
      ) : null}
    </>
  );
}
