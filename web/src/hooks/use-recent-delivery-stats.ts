import { useEffect, useMemo, useState } from "react";
import { useAlertsContext } from "@/context/alerts-context.hooks";
import { useSharedContext } from "@/context/shared-context.hooks";
import { useNotificationContextOwner } from "@/hooks/use-notification-context-owner";
import type { AlertDeliveryStats } from "@/types/domain";

const RECENT_HOURS = 24;

export type RecentDeliveryStats = {
  status: "unavailable" | "loading" | "success" | "error";
  stats: AlertDeliveryStats | null;
  retry: () => void;
};

/** One 24-hour delivery read per view. Every channel row and badge shares it,
 * and a failed or superseded read never leaves an earlier number on screen. */
export function useRecentDeliveryStats(): RecentDeliveryStats {
  const { fetchAlertDeliveryStats } = useAlertsContext();
  const { refreshVersion } = useSharedContext();
  const { active, epoch, token, capture } = useNotificationContextOwner();
  const [attempt, setAttempt] = useState(0);
  const key = useMemo(() => ({ active, epoch, token, refreshVersion, attempt }),
    [active, epoch, token, refreshVersion, attempt]);
  const [result, setResult] = useState<{ key: typeof key; stats: AlertDeliveryStats | null } | null>(null);

  useEffect(() => {
    if (!key.active) return;
    const owns = capture();
    let current = true;
    void fetchAlertDeliveryStats(RECENT_HOURS).then(
      stats => {
        if (current && owns()) setResult({ key, stats: stats.windowHours === RECENT_HOURS ? stats : null });
      },
      () => { if (current && owns()) setResult({ key, stats: null }); },
    );
    return () => { current = false; };
  }, [capture, fetchAlertDeliveryStats, key]);

  const settled = result?.key === key ? result : null;
  return {
    status: !token ? "unavailable" : !settled ? "loading" : settled.stats ? "success" : "error",
    stats: settled?.stats ?? null,
    retry: () => setAttempt(value => value + 1),
  };
}
