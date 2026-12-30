import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { BellRing } from "lucide-react";
import { Button } from "@/components/ui/button";
import { useAlertsContext } from "@/context/alerts-context.hooks";
import { getAuthSessionGeneration } from "@/lib/api/core";
import { failedDeliveriesHref } from "@/lib/failed-deliveries";
import {
  isCurrentOverviewRequest,
  useOverviewAuthScope,
  useOverviewRequestKey,
} from "@/pages/hooks/use-overview-request-key";

const WINDOW_HOURS = 24;

export type OverviewDeliveryProps = {
  token: string | null;
  refreshVersion: number;
  pollVersion: number;
};

/**
 * Notifications that never arrived, kept apart from failed tasks: the backups themselves may be fine. Says nothing
 * when none failed, because an empty window does not prove that notifications work.
 */
export function OverviewDelivery({ token, refreshVersion, pollVersion }: OverviewDeliveryProps) {
  const { t } = useTranslation();
  const { fetchAlertDeliveryStats } = useAlertsContext();
  const auth = useOverviewAuthScope(token);
  const [failedCount, setFailedCount] = useState<number | null>(null);
  const [unavailable, setUnavailable] = useState(false);
  const [loading, setLoading] = useState(true);
  const [reloadKey, setReloadKey] = useState(0);
  const requestKey = useOverviewRequestKey(`${auth.scope}:${refreshVersion}:${reloadKey}`, pollVersion, loading);
  const [tracked, setTracked] = useState({ identity: auth.identity, requestKey, fetch: fetchAlertDeliveryStats });

  if (tracked.requestKey !== requestKey || tracked.fetch !== fetchAlertDeliveryStats) {
    setTracked({ identity: auth.identity, requestKey, fetch: fetchAlertDeliveryStats });
    setLoading(true);
    if (tracked.identity !== auth.identity) {
      setFailedCount(null);
      setUnavailable(false);
    }
  }

  useEffect(() => {
    if (auth.transitioning) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    void fetchAlertDeliveryStats(WINDOW_HOURS).then(
      (stats) => {
        if (!isCurrentOverviewRequest(controller.signal, generation)) return;
        // Another window's total must not be shown as today's.
        const valid = stats.windowHours === WINDOW_HOURS && Number.isSafeInteger(stats.totalFailed) && stats.totalFailed >= 0;
        setFailedCount(valid ? stats.totalFailed : null);
        setUnavailable(!valid);
        setLoading(false);
      },
      () => {
        if (!isCurrentOverviewRequest(controller.signal, generation)) return;
        setFailedCount(null);
        setUnavailable(true);
        setLoading(false);
      },
    );
    return () => controller.abort();
  }, [auth.transitioning, fetchAlertDeliveryStats, requestKey]);

  if (auth.transitioning || (!unavailable && !failedCount)) return null;

  return (
    <section
      aria-label={t("overview.delivery.regionLabel")}
      className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-warning/35 bg-warning/5 px-3.5 py-2"
    >
      <p role="status" className="flex min-w-0 items-center gap-1.5 text-sm text-[hsl(var(--warning-text))]">
        <BellRing className="size-4 shrink-0 text-warning" aria-hidden />
        <span>{unavailable ? t("overview.delivery.unavailable") : t("overview.delivery.failed", { count: failedCount ?? 0 })}</span>
      </p>
      {unavailable ? (
        <Button
          type="button"
          size="sm"
          variant="outline"
          className="h-11 sm:h-8"
          disabled={loading}
          onClick={() => setReloadKey((current) => current + 1)}
        >
          {loading ? t("common.loading") : t("common.retry")}
        </Button>
      ) : (
        <Button asChild size="sm" variant="outline" className="h-11 sm:h-8">
          <Link to={failedDeliveriesHref(WINDOW_HOURS)}>{t("overview.delivery.view")}</Link>
        </Button>
      )}
    </section>
  );
}
