import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";
import type { AuthRole } from "@/context/auth-context.shared";
import {
  getAuthSessionGeneration,
  isAuthTransitionActive,
  subscribeAuthSessionGeneration,
  subscribeAuthTransition,
} from "@/lib/api/core";
import {
  guidedRecoveryNotificationsApi,
  type GuidedRecoveryNotification,
  type GuidedRecoveryNotifications,
  type GuidedRecoveryOutcome,
} from "@/lib/api/guided-recovery-notifications-api";
import { useVisibilityPolling } from "@/hooks/use-visibility-polling";
import { formatRelativeTime } from "@/lib/date-utils";

export type GuidedRecoveryNotificationsStatus = "idle" | "loading" | "success" | "error";

export interface GuidedRecoveryNotificationsState {
  /** Only the signed-in admin's own guided restores produce notices. */
  enabled: boolean;
  status: GuidedRecoveryNotificationsStatus;
  items: GuidedRecoveryNotification[];
  unreadCount: number;
  reload: () => void;
  /** Resolves true when the server recorded the read; every mounted reader then reloads. */
  markRead: (jobId: string) => Promise<boolean>;
}

type Snapshot =
  | { identity: string; status: "success"; data: GuidedRecoveryNotifications }
  | { identity: string; status: "error" };

// Recovery routes share one per-IP budget with restore progress polling; stay well below it.
const POLL_INTERVAL_MS = 60_000;
const EMPTY: GuidedRecoveryNotification[] = [];
// Bell and notification center read the same list; a read or a readiness recheck refreshes both.
const changeListeners = new Set<() => void>();

/** Reloads every mounted notice reader; call after a recorded read or a settled readiness recheck. */
export function announceGuidedRecoveryChange(): void {
  for (const listener of [...changeListeners]) listener();
}

const OUTCOME_TONE: Record<GuidedRecoveryOutcome, "success" | "warning" | "destructive" | "neutral"> = {
  success: "success",
  files_success: "success",
  partial: "warning",
  unknown: "warning",
  failed: "destructive",
  canceled: "neutral",
};

/** Outcome, badge tone, short job reference and relative time shared by the bell and the notification center. */
export function useGuidedNoticeText() {
  const { t, i18n } = useTranslation();
  const locale = i18n.language.startsWith("zh") ? "zh" : "en";
  return (item: GuidedRecoveryNotification) => ({
    tone: OUTCOME_TONE[item.outcome],
    outcome: t(`guidedNotifications.outcome.${item.outcome}`),
    job: t("guidedNotifications.job", { id: item.jobId.slice(0, 8) }),
    time: formatRelativeTime(new Date(item.createdAt), locale),
  });
}

export function useGuidedRecoveryNotifications(token: string | null, role: AuthRole | null): GuidedRecoveryNotificationsState {
  const enabled = Boolean(token) && role === "admin";
  const generation = useSyncExternalStore(subscribeAuthSessionGeneration, getAuthSessionGeneration, () => 0);
  const authTransitioning = useSyncExternalStore(subscribeAuthTransition, isAuthTransitionActive, () => false);
  // A login, logout, expiry or activation bumps the generation, so another identity never sees this list.
  const identity = enabled ? JSON.stringify([generation, token]) : null;
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const controllerRef = useRef<AbortController | null>(null);

  // Resolves the snapshot to show, or null when the read was superseded, aborted or outlived its identity.
  const read = useCallback((): Promise<Snapshot | null> => {
    if (!identity || !token || isAuthTransitionActive()) return Promise.resolve(null);
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const requestGeneration = getAuthSessionGeneration();
    const current = () =>
      !controller.signal.aborted && !isAuthTransitionActive() && getAuthSessionGeneration() === requestGeneration;
    return guidedRecoveryNotificationsApi.list(token, controller.signal).then(
      (data): Snapshot | null => (current() ? { identity, status: "success", data } : null),
      (): Snapshot | null => (current() ? { identity, status: "error" } : null),
    );
  }, [identity, token]);

  const load = useCallback(() => {
    void read().then((next) => { if (next) setSnapshot(next); });
  }, [read]);

  // Every new identity reads at once; leaving it (or unmounting) drops the in-flight read.
  useEffect(() => {
    if (authTransitioning) return;
    void read().then((next) => { if (next) setSnapshot(next); });
    return () => controllerRef.current?.abort();
  }, [read, authTransitioning]);

  useVisibilityPolling(load, POLL_INTERVAL_MS, {
    enabled: identity !== null && !authTransitioning,
    immediate: false,
  });

  useEffect(() => {
    if (!identity) return;
    changeListeners.add(load);
    return () => { changeListeners.delete(load); };
  }, [identity, load]);

  const markRead = useCallback(async (jobId: string) => {
    if (!identity || !token || isAuthTransitionActive()) return false;
    const requestGeneration = getAuthSessionGeneration();
    let recorded = false;
    try {
      await guidedRecoveryNotificationsApi.markRead(token, jobId);
      recorded = true;
    } catch {
      // Unrecorded reads stay unread; the reload below shows the server's list either way.
    }
    if (getAuthSessionGeneration() !== requestGeneration) return false;
    announceGuidedRecoveryChange();
    return recorded;
  }, [identity, token]);

  let status: GuidedRecoveryNotificationsStatus;
  if (!identity) status = "idle";
  else if (!snapshot || snapshot.identity !== identity) status = "loading";
  else status = snapshot.status;
  const items = status === "success" && snapshot?.status === "success" ? snapshot.data.items : EMPTY;

  return { enabled, status, items, unreadCount: items.length, reload: load, markRead };
}
