import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { NotificationConfigLink } from "@/components/notification-config-links";
import { BellRing, Loader2 } from "lucide-react";
import { CreateSilenceDialog } from "@/components/create-silence-dialog";
import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { useAuth } from "@/context/auth-context.hooks";
import { useNotificationContextOwner } from "@/hooks/use-notification-context-owner";
import { parseNotificationAlertId } from "@/lib/notification-config-context";
import type { AlertNavigationTarget } from "@/lib/notification-config-context";
import { sensitiveStepUpBlock } from "@/lib/sensitive-step-up";
import { useConfirm } from "@/hooks/use-confirm";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceHeader,
  DataSurfaceToolbar,
  DataSurfaceFooter,
} from "@/components/ui/data-surface";
import { FilteredEmptyState } from "@/components/ui/filtered-empty-state";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Pagination } from "@/components/ui/pagination";
import { toast } from "@/components/ui/toast-sonner";
import { usePageFilters } from "@/hooks/use-page-filters";
import { usePersistentState } from "@/hooks/use-persistent-state";
import { useStepUpAction } from "@/hooks/use-step-up-action";
import { selectQuickSilenceMatch, type QuickSilenceMatch, type QuickSilenceSelection } from "@/lib/alert-silence-match";
import { apiClient } from "@/lib/api/client";
import {
  ApiError,
  getAuthIdentitySnapshot,
  getAuthSessionGeneration,
  isAuthTransitionActive,
  subscribeAuthTransition,
} from "@/lib/api/core";
import { STEP_UP_ACTIONS } from "@/lib/api/totp-api";
import { formatTime } from "@/lib/date-utils";
import { getErrorMessage } from "@/lib/utils";
import type { AlertDeliveryRecord, AlertRecord } from "@/types/domain";
import type { ViewMode } from "@/components/ui/view-mode-toggle";
import { AlertFilters } from "./alert-filters";
import { SILENCE_ALERT_TRIGGER_ATTRIBUTE } from "./alert-bulk-actions";
import { canResendDelivery } from "./alert-delivery.utils";
import { AlertList } from "./alert-list";
import { taskRunBlock } from "@/pages/tasks-page.actions-menu.utils";
import { backupRisk } from "@/pages/tasks-page.utils";
import { createBackupGaApi } from "@/lib/api/backup-ga-api";
import { indexBackupAssetsTaskIssues } from "@/features/backup-assets/backup-assets-status-model";
import type { TaskRecord } from "@/types/domain";

type SortField = "triggered_at" | "severity" | "status" | "node_name";
type UnsupportedSilenceReason = Extract<QuickSilenceSelection, { kind: "unsupported" }>["reason"];

type SilenceFocusOwner = {
  alertId: string;
  sessionGeneration: number;
  authGeneration: number;
  token: string;
};

const SILENCE_FALLBACK_SELECTOR = "button, a[href], input, select, textarea";

function isUsableSilenceTarget(element: HTMLElement): boolean {
  if (!element.isConnected) return false;
  if (element instanceof HTMLButtonElement && element.disabled) return false;
  let current: HTMLElement | null = element;
  while (current) {
    if (current.hidden) return false;
    const style = window.getComputedStyle(current);
    if (style.display === "none" || style.visibility === "hidden" || style.visibility === "collapse") return false;
    current = current.parentElement;
  }
  return true;
}

function pickSilenceTrigger(
  scope: HTMLElement | null,
  alertId: string,
  saved: HTMLButtonElement | null,
): HTMLButtonElement | null {
  if (
    saved
    && saved.getAttribute(SILENCE_ALERT_TRIGGER_ATTRIBUTE) === alertId
    && isUsableSilenceTarget(saved)
  ) {
    return saved;
  }
  if (!scope) return null;
  for (const node of scope.querySelectorAll(`button[${SILENCE_ALERT_TRIGGER_ATTRIBUTE}]`)) {
    if (!(node instanceof HTMLButtonElement)) continue;
    if (node.getAttribute(SILENCE_ALERT_TRIGGER_ATTRIBUTE) !== alertId) continue;
    if (!isUsableSilenceTarget(node)) continue;
    return node;
  }
  return null;
}

function firstUsableControl(root: HTMLElement | null): HTMLElement | null {
  if (!root?.isConnected) return null;
  for (const node of root.querySelectorAll(SILENCE_FALLBACK_SELECTOR)) {
    if (!(node instanceof HTMLElement)) continue;
    if (node.tabIndex < 0) continue;
    if (!isUsableSilenceTarget(node)) continue;
    return node;
  }
  return null;
}

function restoreOwnedSilenceFocus(input: {
  owner: SilenceFocusOwner | null;
  mounted: boolean;
  sessionGeneration: number;
  identityToken: string | null;
  identityRole: string | null;
  list: HTMLElement | null;
  toolbar: HTMLElement | null;
  savedTrigger: HTMLButtonElement | null;
}): void {
  const { owner } = input;
  if (!owner || !input.mounted) return;
  if (isAuthTransitionActive()) return;
  if (input.sessionGeneration !== owner.sessionGeneration) return;
  if (getAuthSessionGeneration() !== owner.authGeneration) return;
  if (input.identityRole !== "admin" || input.identityToken !== owner.token) return;
  const trigger = pickSilenceTrigger(input.list, owner.alertId, input.savedTrigger);
  const fallback = trigger ?? firstUsableControl(input.toolbar) ?? firstUsableControl(input.list);
  fallback?.focus();
}

type SupportedQuickSilence = {
  alertId: string;
  match: QuickSilenceMatch;
  attempt: number;
  sessionGeneration: number;
  authGeneration: number;
  token: string;
};

type AlertCenterProps = {
  token: string;
  canWriteAlerts: boolean;
  canTriggerTasks: boolean;
  canRetryDelivery: boolean;
  integrations: { id: string; name: string }[];
  globalSearch: string;
  setGlobalSearch: (value: string) => void;
  alertTarget?: AlertNavigationTarget;
  sessionKey?: string | null;
  onClearAlertTarget?: () => void;
  onAlertMutated?: () => void;
  refreshVersion?: number;
};

type UnknownDeliveryRecord = {
  token: number;
  alertId: string;
  deliveryId: string;
  attemptCount?: number;
};

type FrozenDeliveryTarget = {
  alertId: string;
  deliveryId: string;
  attemptCount?: number;
};

type ActiveDeliveryFlight = {
  id: number;
  kind: "single" | "batch";
  alertId: string;
  deliveryId: string | null;
};

type DeliveryOwnerHandle = {
  retryingDeliveryKey: string | null;
  retryingAllAlertId: string | null;
  unknownDeliveries: ReadonlyMap<string, UnknownDeliveryRecord>;
  unknownDeliveryIds: ReadonlySet<string>;
  registerDeliveryReader: (visitToken: object, reader: (alertId: string) => void) => () => void;
  snapshotUnknown: (alertId: string) => ReadonlyMap<string, number>;
  resolveUnknown: (alertId: string, rows: AlertDeliveryRecord[], snapshot: ReadonlyMap<string, number>) => void;
  retryDelivery: (originVisitToken: object, alertId: string, original: AlertDeliveryRecord) => Promise<void>;
  retryAllFailed: (originVisitToken: object, alertId: string, deliveries: readonly AlertDeliveryRecord[]) => Promise<void>;
};

type AlertConfirm = ReturnType<typeof useConfirm>["confirm"];

type RetryNotice = { taskId: number; kind: "check" | "unknown" | "submitted"; runId?: number };

function retryTaskEligible(task: TaskRecord, taskId: number, nodeId: number): boolean {
  if (task.id !== taskId || !Number.isSafeInteger(task.nodeId) || task.nodeId <= 0
    || (nodeId > 0 && task.nodeId !== nodeId)
    || typeof task.revision !== "string" || !/^[1-9]\d*$/.test(task.revision)
    || (task.policyId != null && !task.policyRevision)
    || taskRunBlock(task) !== null) return false;
  return true;
}

function AlertWriteConfirm({ confirmRef }: { confirmRef: { current: AlertConfirm | null } }) {
  const { confirm, dialog } = useConfirm();
  useEffect(() => {
    confirmRef.current = confirm;
    return () => {
      confirmRef.current = null;
    };
  }, [confirm, confirmRef]);
  return dialog;
}

export function AlertCenter(props: AlertCenterProps) {
  const { epoch, token, role, active } = useNotificationContextOwner();
  return active && props.token === token
    ? (
      <AlertCenterDeliveryOwner
        key={JSON.stringify([epoch, props.token, role, props.canRetryDelivery])}
        {...props}
      />
    )
    : null;
}

function AlertCenterDeliveryOwner(props: AlertCenterProps) {
  const { token, canRetryDelivery, alertTarget = null, sessionKey = null } = props;
  const { t } = useTranslation();
  const { capture } = useNotificationContextOwner();

  const ownerMountedRef = useRef(true);
  const canRetryRef = useRef(canRetryDelivery);
  const activeVisitRef = useRef<object | null>(null);
  const deliveryReaderRef = useRef<((alertId: string) => void) | null>(null);
  const flightSeqRef = useRef(0);
  const flightRef = useRef<ActiveDeliveryFlight | null>(null);
  const unknownSeqRef = useRef(0);
  const unknownDeliveriesRef = useRef<ReadonlyMap<string, UnknownDeliveryRecord>>(new Map());

  const [retryingDeliveryKey, setRetryingDeliveryKey] = useState<string | null>(null);
  const [retryingAllAlertId, setRetryingAllAlertId] = useState<string | null>(null);
  const [unknownDeliveries, setUnknownDeliveries] = useState<ReadonlyMap<string, UnknownDeliveryRecord>>(new Map());
  const unknownDeliveryIds = useMemo(() => new Set(unknownDeliveries.keys()), [unknownDeliveries]);

  useLayoutEffect(() => {
    ownerMountedRef.current = true;
    canRetryRef.current = canRetryDelivery;
    return () => {
      ownerMountedRef.current = false;
      canRetryRef.current = false;
      activeVisitRef.current = null;
      deliveryReaderRef.current = null;
    };
  }, [canRetryDelivery]);

  const registerDeliveryReader = useCallback((visitToken: object, reader: (alertId: string) => void) => {
    activeVisitRef.current = visitToken;
    deliveryReaderRef.current = reader;
    return () => {
      if (activeVisitRef.current === visitToken) {
        activeVisitRef.current = null;
        deliveryReaderRef.current = null;
      }
    };
  }, []);

  const recordUnknown = useCallback((target: FrozenDeliveryTarget) => {
    const next = new Map(unknownDeliveriesRef.current);
    unknownSeqRef.current += 1;
    next.set(target.deliveryId, {
      token: unknownSeqRef.current,
      alertId: target.alertId,
      deliveryId: target.deliveryId,
      attemptCount: target.attemptCount,
    });
    unknownDeliveriesRef.current = next;
    setUnknownDeliveries(next);
  }, []);

  const snapshotUnknown = useCallback((alertId: string): ReadonlyMap<string, number> => {
    const snapshot = new Map<string, number>();
    for (const [deliveryId, record] of unknownDeliveriesRef.current) {
      if (record.alertId === alertId) snapshot.set(deliveryId, record.token);
    }
    return snapshot;
  }, []);

  const resolveUnknown = useCallback((
    alertId: string,
    rows: AlertDeliveryRecord[],
    snapshot: ReadonlyMap<string, number>,
  ) => {
    if (!ownerMountedRef.current || snapshot.size === 0) return;
    const owns = capture();
    if (!owns()) return;
    const currentMap = unknownDeliveriesRef.current;
    let next: Map<string, UnknownDeliveryRecord> | undefined;
    for (const row of rows) {
      const expectedToken = snapshot.get(row.id);
      if (expectedToken === undefined) continue;
      const original = (next ?? currentMap).get(row.id);
      if (!original || original.token !== expectedToken || original.alertId !== alertId || row.alertId !== alertId) continue;
      const terminalAttempt = row.status === "failed"
        && original.attemptCount != null
        && row.attemptCount != null
        && row.attemptCount > original.attemptCount;
      if (row.status === "sent" || terminalAttempt) {
        next ??= new Map(currentMap);
        next.delete(row.id);
      }
    }
    if (next) {
      unknownDeliveriesRef.current = next;
      setUnknownDeliveries(next);
    }
  }, [capture]);

  const retryDelivery = useCallback(async (
    originVisitToken: object,
    alertId: string,
    original: AlertDeliveryRecord,
  ) => {
    if (!canRetryRef.current || !ownerMountedRef.current || flightRef.current !== null) return;
    if (activeVisitRef.current !== originVisitToken) return;
    if (original.alertId !== alertId) return;
    if (unknownDeliveriesRef.current.has(original.id) || !canResendDelivery(original)) return;
    const owns = capture();
    const ownerActive = () => ownerMountedRef.current && owns() && canRetryRef.current;
    if (!ownerActive()) return;
    const isOriginVisit = () => activeVisitRef.current === originVisitToken;
    const target: FrozenDeliveryTarget = {
      alertId,
      deliveryId: original.id,
      attemptCount: original.attemptCount,
    };
    const flight: ActiveDeliveryFlight = {
      id: ++flightSeqRef.current,
      kind: "single",
      alertId,
      deliveryId: target.deliveryId,
    };
    flightRef.current = flight;
    setRetryingDeliveryKey(target.deliveryId);
    try {
      await apiClient.retryDelivery(token, target.deliveryId);
      if (!ownerActive()) return;
      if (isOriginVisit()) toast.success(t("notifications.resendSubmitted"));
    } catch (error) {
      if (!ownerActive()) return;
      if (error instanceof ApiError && (error.httpStatus === 401 || error.httpStatus === 403 || error.httpStatus === 404)) {
        if (isOriginVisit()) toast.error(getErrorMessage(error));
      } else {
        recordUnknown(target);
        if (isOriginVisit()) toast.error(t("notifications.resendOutcomeUnknown"));
      }
    } finally {
      if (flightRef.current?.id === flight.id && ownerActive()) {
        flightRef.current = null;
        setRetryingDeliveryKey(null);
        deliveryReaderRef.current?.(alertId);
      }
    }
  }, [token, capture, recordUnknown, t]);

  const retryAllFailed = useCallback(async (
    originVisitToken: object,
    alertId: string,
    deliveries: readonly AlertDeliveryRecord[],
  ) => {
    if (!canRetryRef.current || !ownerMountedRef.current || flightRef.current !== null) return;
    if (activeVisitRef.current !== originVisitToken) return;
    const owns = capture();
    const ownerActive = () => ownerMountedRef.current && owns() && canRetryRef.current;
    if (!ownerActive()) return;
    const isOriginVisit = () => activeVisitRef.current === originVisitToken;
    const seen = new Set<string>();
    const targets: FrozenDeliveryTarget[] = [];
    for (const delivery of deliveries) {
      if (delivery.alertId !== alertId || seen.has(delivery.id)) continue;
      if (unknownDeliveriesRef.current.has(delivery.id) || !canResendDelivery(delivery)) continue;
      seen.add(delivery.id);
      targets.push({ alertId, deliveryId: delivery.id, attemptCount: delivery.attemptCount });
    }
    if (!targets.length) return;
    const flight: ActiveDeliveryFlight = {
      id: ++flightSeqRef.current,
      kind: "batch",
      alertId,
      deliveryId: null,
    };
    flightRef.current = flight;
    setRetryingAllAlertId(alertId);
    let failed = 0;
    let submitted = 0;
    let unknown = 0;
    try {
      for (const target of targets) {
        if (flightRef.current?.id !== flight.id || !ownerActive() || !isOriginVisit()) return;
        if (unknownDeliveriesRef.current.has(target.deliveryId)) continue;
        try {
          await apiClient.retryDelivery(token, target.deliveryId);
          if (!ownerActive()) return;
          submitted += 1;
        } catch (error) {
          if (!ownerActive()) return;
          if (error instanceof ApiError && (error.httpStatus === 401 || error.httpStatus === 403 || error.httpStatus === 404)) {
            failed += 1;
          } else {
            unknown += 1;
            recordUnknown(target);
          }
        }
      }
      if (!ownerActive() || !isOriginVisit()) return;
      if (failed === 0 && unknown === 0) toast.success(t("notifications.batchResendSubmitted"));
      else toast.error(t("notifications.batchResendOutcome", { submitted, failed, unknown }));
    } finally {
      if (flightRef.current?.id === flight.id && ownerActive()) {
        flightRef.current = null;
        setRetryingAllAlertId(null);
        deliveryReaderRef.current?.(alertId);
      }
    }
  }, [token, capture, recordUnknown, t]);

  const deliveryOwner: DeliveryOwnerHandle = useMemo(() => ({
    retryingDeliveryKey,
    retryingAllAlertId,
    unknownDeliveries,
    unknownDeliveryIds,
    registerDeliveryReader,
    snapshotUnknown,
    resolveUnknown,
    retryDelivery,
    retryAllFailed,
  }), [
    retryingDeliveryKey,
    retryingAllAlertId,
    unknownDeliveries,
    unknownDeliveryIds,
    registerDeliveryReader,
    snapshotUnknown,
    resolveUnknown,
    retryDelivery,
    retryAllFailed,
  ]);

  // Each visit to a target is its own session; opening the failed list must not reset ordinary paging.
  const visitKey = JSON.stringify([alertTarget === null ? null : sessionKey, alertTarget]);
  return <AlertCenterSession key={visitKey} deliveryOwner={deliveryOwner} {...props} />;
}

function AlertCenterSession({
  deliveryOwner,
  token,
  canWriteAlerts,
  canTriggerTasks,
  canRetryDelivery,
  integrations,
  globalSearch,
  setGlobalSearch,
  alertTarget = null,
  onClearAlertTarget,
  onAlertMutated,
  refreshVersion,
}: AlertCenterProps & { deliveryOwner: DeliveryOwnerHandle }) {
  const { t } = useTranslation();
  const { role, totpEnabled } = useAuth();
  const { capture } = useNotificationContextOwner();
  const authRole = role ?? null;
  const canManageSilences = authRole === "admin";
  const withStepUp = useStepUpAction(
    STEP_UP_ACTIONS.taskManualTrigger,
    { persist: false, reuseCached: false },
  );

  // --- 筛选状态 ---
  const {
    keyword, setKeyword,
    severity: severityFilter, setSeverity: setSeverityFilter,
    status: statusFilter, setStatus: setStatusFilter,
    deferredKeyword,
    reset: resetFilters,
  } = usePageFilters({
    keyword: { key: "xirang.notifications.keyword", default: "" },
    severity: { key: "xirang.notifications.severity", default: "all" },
    status: { key: "xirang.notifications.status", default: "unresolved" },
  }, globalSearch, setGlobalSearch);

  // --- 分页与排序状态 ---
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = usePersistentState("xirang.alerts.pageSize", 20);
  const [sortBy, setSortBy] = usePersistentState<SortField>("xirang.alerts.sortBy", "triggered_at");
  const [sortOrder, setSortOrder] = usePersistentState<"asc" | "desc">("xirang.alerts.sortOrder", "desc");
  const [viewMode, setViewMode] = usePersistentState<ViewMode>("xirang.alerts.viewMode", "list");

  // --- 数据状态 ---
  const [alerts, setAlerts] = useState<AlertRecord[]>([]);
  // Null while the size of the current filter scope is not known.
  const [total, setTotal] = useState<number | null>(null);
  const [loading, setLoading] = useState(true);
  const [listFailedAt, setListFailedAt] = useState<string | null>(null);
  const [listRetry, setListRetry] = useState(0);
  const listRetryRef = useRef<HTMLButtonElement>(null);
  const listRegionRef = useRef<HTMLDivElement>(null);
  const [selectedAlertIds, setSelectedAlertIds] = useState<string[]>([]);
  const [bulkResolving, setBulkResolving] = useState(false);

  // --- 投递记录状态 ---
  const [deliveryOpenAlertId, setDeliveryOpenAlertId] = useState<string | null>(null);
  const [loadingDeliveryIds, setLoadingDeliveryIds] = useState<ReadonlySet<string>>(new Set());
  const [deliveryMap, setDeliveryMap] = useState<Record<string, AlertDeliveryRecord[]>>({});
  const [deliveryFailedAt, setDeliveryFailedAt] = useState<Record<string, string>>({});
  const {
    retryingDeliveryKey,
    retryingAllAlertId,
    unknownDeliveries,
    unknownDeliveryIds,
    registerDeliveryReader,
    snapshotUnknown,
    resolveUnknown,
    retryDelivery,
    retryAllFailed,
  } = deliveryOwner;
  const [visitToken] = useState(() => ({}));
  const [appliedAccess, setAppliedAccess] = useState({
    token,
    role: authRole,
    canWriteAlerts,
    canTriggerTasks,
    canRetryDelivery,
  });
  const confirmRef = useRef<AlertConfirm | null>(null);
  const retryFlightRef = useRef(false);
  const [retryBusy, setRetryBusy] = useState(false);
  const [retryNotices, setRetryNotices] = useState<RetryNotice[]>([]);
  const retryOutcome = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (retryNotices.length) retryOutcome.current?.focus();
  }, [retryNotices]);
  const unknownRetryTaskIds = new Set(retryNotices.filter((notice) => notice.kind === "unknown").map((notice) => notice.taskId));
  const mountedRef = useRef(true);
  const capsRef = useRef({ canWriteAlerts, canTriggerTasks, canRetryDelivery });
  const authIdentityRef = useRef({ role: authRole, token });
  const sessionGenerationRef = useRef(0);
  const bulkAttemptRef = useRef(0);
  const deliveryLoadAttemptRef = useRef<Map<string, number>>(new Map());
  const silenceReturnRef = useRef<HTMLButtonElement | null>(null);
  const silenceListRef = useRef<HTMLDivElement>(null);
  const silenceToolbarRef = useRef<HTMLDivElement>(null);
  const silenceFocusOwnerRef = useRef<SilenceFocusOwner | null>(null);
  const silenceAttemptRef = useRef(0);
  const [supportedSilence, setSupportedSilence] = useState<SupportedQuickSilence | null>(null);
  const [unsupportedSilence, setUnsupportedSilence] = useState<{
    alertId: string;
    reason: UnsupportedSilenceReason;
  } | null>(null);
  const [silenceNotice, setSilenceNotice] = useState<string | null>(null);

  const isCurrentSession = (generation: number) =>
    mountedRef.current
    && sessionGenerationRef.current === generation
    && authIdentityRef.current.role === authRole
    && authIdentityRef.current.token === token;

  // --- 分组计数缓存 ---
  // Lazy: only fetched when a delivery panel opens (the only context where
  // "+N 条同类" is useful). Keyed by alertId.
  const [groupInfoMap, setGroupInfoMap] = useState<Record<string, { count: number }>>({});

  // URL targets are verified independently of the ordinary paginated list.
  type TargetState =
    | { status: "idle" | "invalid" | "loading" | "missing" | "forbidden" | "error" }
    | { status: "ready"; alert: AlertRecord };
  const [reload, setReload] = useState(0);
  const [targetRetry, setTargetRetry] = useState(0);
  const targetKey = useMemo(() => ({ alertTarget, targetRetry, refreshVersion, reload }), [alertTarget, targetRetry, refreshVersion, reload]);
  const [targetResult, setTargetResult] = useState<{ key: typeof targetKey; state: TargetState } | null>(null);
  const targetState: TargetState = targetResult?.key === targetKey ? targetResult.state
    : { status: alertTarget === null ? "idle" : alertTarget === "invalid" ? "invalid" : "loading" };
  if (alertTarget && targetState.status !== "ready" && selectedAlertIds.some((id) => parseNotificationAlertId(id) === alertTarget)) {
    setSelectedAlertIds((ids) => ids.filter((id) => parseNotificationAlertId(id) !== alertTarget));
  }
  const targetAttemptRef = useRef(0);
  const targetExpandedRef = useRef(false);
  const targetFocusedRef = useRef(false);
  const targetScrolledRef = useRef(false);
  const targetHeadingRef = useRef<HTMLHeadingElement>(null);
  const highlightRef = useCallback((_alertId: string, el: HTMLElement | null) => {
    if (!el || targetScrolledRef.current || !isUsableSilenceTarget(el)) return;
    targetScrolledRef.current = true;
    el.scrollIntoView({ behavior: "smooth", block: "center" });
  }, []);

  const integrationNameMap = useMemo(
    () => new Map(integrations.map((i) => [i.id, i.name])),
    [integrations],
  );

  // Page size and order rearrange the same matches; only these filters change how many there are.
  const matchScope = JSON.stringify([token, statusFilter, severityFilter, deferredKeyword]);
  const filterScope = JSON.stringify([matchScope, pageSize, sortBy, sortOrder]);
  const [requestScope, setRequestScope] = useState({ matches: matchScope, filters: filterScope, page, refreshVersion, reload, listRetry });
  if (requestScope.filters !== filterScope || requestScope.page !== page || requestScope.refreshVersion !== refreshVersion
    || requestScope.reload !== reload || requestScope.listRetry !== listRetry) {
    const filtersChanged = requestScope.filters !== filterScope;
    if (filtersChanged) setPage(1);
    setRequestScope({ matches: matchScope, filters: filterScope, page: filtersChanged ? 1 : page, refreshVersion, reload, listRetry });
    if (filtersChanged || requestScope.page !== page) {
      setSelectedAlertIds([]);
      setListFailedAt(null);
    }
    if (requestScope.matches !== matchScope) setTotal(null);
    setAlerts([]);
    setLoading(true);
  }
  if (
    appliedAccess.token !== token
    || appliedAccess.role !== authRole
    || appliedAccess.canWriteAlerts !== canWriteAlerts
    || appliedAccess.canTriggerTasks !== canTriggerTasks
    || appliedAccess.canRetryDelivery !== canRetryDelivery
  ) {
    setAppliedAccess({ token, role: authRole, canWriteAlerts, canTriggerTasks, canRetryDelivery });
    if (bulkResolving) setBulkResolving(false);
  }
  if (
    (!canManageSilences || appliedAccess.token !== token || appliedAccess.role !== authRole)
    && (supportedSilence || unsupportedSilence || silenceNotice)
  ) {
    if (supportedSilence) setSupportedSilence(null);
    if (unsupportedSilence) setUnsupportedSilence(null);
    if (silenceNotice) setSilenceNotice(null);
  }
  if (!canWriteAlerts && selectedAlertIds.length > 0) setSelectedAlertIds([]);
  if (!canWriteAlerts && bulkResolving) setBulkResolving(false);
  useEffect(() => {
    const controller = new AbortController();
    void apiClient.getAlertsPaginated(token, {
      page, pageSize, sortBy, sortOrder,
      status: statusFilter !== "all" ? statusFilter : undefined,
      severity: severityFilter !== "all" ? severityFilter : undefined,
      keyword: deferredKeyword.trim() || undefined,
      signal: controller.signal,
    }).then((result) => {
      if (controller.signal.aborted || !mountedRef.current) return;
      const lastPage = Math.max(1, Math.ceil(result.total / pageSize));
      if (result.items.length === 0 && page > lastPage) {
        // Matches were resolved or removed since this page was opened.
        setTotal(result.total);
        setPage(lastPage);
        return;
      }
      // The retry button is about to go; keep focus in the list it reloaded.
      if (listRetryRef.current !== null && document.activeElement === listRetryRef.current) {
        listRegionRef.current?.focus({ preventScroll: true });
      }
      setAlerts(result.items);
      setTotal(result.total);
      setListFailedAt(null);
      setLoading(false);
      setSelectedAlertIds((current) => {
        const unresolvedIds = new Set(result.items.filter((alert) => alert.status !== "resolved").map((alert) => alert.id));
        return current.filter((alertId) => unresolvedIds.has(alertId));
      });
    }).catch(() => {
      if (controller.signal.aborted || !mountedRef.current) return;
      setTotal(null);
      setListFailedAt(formatTime(new Date().toISOString()));
      setLoading(false);
    });
    return () => { controller.abort(); };
  }, [token, page, pageSize, sortBy, sortOrder, statusFilter, severityFilter, deferredKeyword, refreshVersion, reload, listRetry]);

  useLayoutEffect(() => () => {
    silenceAttemptRef.current += 1;
  }, []);

  useLayoutEffect(() => {
    return subscribeAuthTransition(() => {
      if (!isAuthTransitionActive()) return;
      silenceAttemptRef.current += 1;
      setSupportedSilence((current) => (current === null ? current : null));
      setUnsupportedSilence((current) => (current === null ? current : null));
      setSilenceNotice(null);
    });
  }, []);

  const silenceUiOpen = supportedSilence !== null || unsupportedSilence !== null;
  const silenceUiWasOpenRef = useRef(false);
  const silenceFocusTimerRef = useRef<number | null>(null);
  useEffect(() => {
    if (silenceUiWasOpenRef.current && !silenceUiOpen) {
      // After Radix's unmount focus. Both dialogs share this restore; the saved More node may be hidden or replaced.
      if (silenceFocusTimerRef.current !== null) window.clearTimeout(silenceFocusTimerRef.current);
      silenceFocusTimerRef.current = window.setTimeout(() => {
        silenceFocusTimerRef.current = null;
        restoreOwnedSilenceFocus({
          owner: silenceFocusOwnerRef.current,
          mounted: mountedRef.current,
          sessionGeneration: sessionGenerationRef.current,
          identityToken: authIdentityRef.current.token,
          identityRole: authIdentityRef.current.role,
          list: silenceListRef.current,
          toolbar: silenceToolbarRef.current,
          savedTrigger: silenceReturnRef.current,
        });
      }, 0);
    }
    silenceUiWasOpenRef.current = silenceUiOpen;
    return () => {
      if (silenceFocusTimerRef.current !== null) {
        window.clearTimeout(silenceFocusTimerRef.current);
        silenceFocusTimerRef.current = null;
      }
    };
  }, [silenceUiOpen]);

  // 身份、权限和代次在绘制前提交。清理时先作废挂载和代次，再取消高亮定时器。
  useLayoutEffect(() => {
    mountedRef.current = true;
    capsRef.current = { canWriteAlerts, canTriggerTasks, canRetryDelivery };
    authIdentityRef.current = { role: authRole, token };
    sessionGenerationRef.current += 1;
    return () => {
      mountedRef.current = false;
      sessionGenerationRef.current += 1;
      silenceAttemptRef.current += 1;
      bulkAttemptRef.current += 1;
    };
  }, [token, authRole, canWriteAlerts, canTriggerTasks, canRetryDelivery]);

  const handlePageChange = (p: number) => {
    setPage(p);
  };

  const handlePageSizeChange = (size: number) => {
    setPageSize(size);
  };

  // --- 排序 ---
  const toggleSort = (field: SortField) => {
    if (sortBy === field) {
      setSortOrder(sortOrder === "asc" ? "desc" : "asc");
    } else {
      setSortBy(field);
      setSortOrder("desc");
    }
    setPage(1);
  };

  // --- 投递记录读取 ---
  // Reads are ordered per alert: a slower earlier response, or one that belongs
  // to a previous session, can neither replace nor clear a later result.
  const loadDeliveries = useCallback((alertId: string) => {
    const attempts = deliveryLoadAttemptRef.current;
    const attempt = (attempts.get(alertId) ?? 0) + 1;
    attempts.set(alertId, attempt);
    const owns = capture();
    const unknownSnapshot = snapshotUnknown(alertId);
    const current = () => attempts.get(alertId) === attempt && mountedRef.current && owns();
    const finish = () => setLoadingDeliveryIds((ids) => new Set([...ids].filter((id) => id !== alertId)));
    setLoadingDeliveryIds((ids) => new Set(ids).add(alertId));
    void apiClient.getAlertDeliveries(token, alertId).then((rows) => {
      if (!current()) return;
      setDeliveryMap((previous) => ({ ...previous, [alertId]: rows }));
      resolveUnknown(alertId, rows, unknownSnapshot);
      setDeliveryFailedAt((previous) => Object.fromEntries(Object.entries(previous).filter(([id]) => id !== alertId)));
      finish();
    }, () => {
      if (!current()) return;
      setDeliveryMap((previous) => Object.fromEntries(Object.entries(previous).filter(([id]) => id !== alertId)));
      setDeliveryFailedAt((previous) => ({ ...previous, [alertId]: formatTime(new Date().toISOString()) }));
      finish();
    });
    // The group badge is optional and is not proof that the alert exists.
    void apiClient.getAlertGroupInfo(token, alertId).then((group) => {
      if (current()) setGroupInfoMap((previous) => ({ ...previous, [alertId]: { count: group.count } }));
    }).catch(() => undefined);
  }, [token, capture, snapshotUnknown, resolveUnknown]);

  useLayoutEffect(() => registerDeliveryReader(visitToken, loadDeliveries), [registerDeliveryReader, visitToken, loadDeliveries]);

  useEffect(() => {
    if (!alertTarget || alertTarget === "invalid") return;
    const controller = new AbortController();
    const attempt = ++targetAttemptRef.current;
    const owns = capture();
    const current = () => !controller.signal.aborted && attempt === targetAttemptRef.current && owns();
    void apiClient.getAlert(token, alertTarget, { signal: controller.signal }).then((target) => {
      if (!current()) return;
      if (parseNotificationAlertId(target.id) !== alertTarget) {
        setTargetResult({ key: targetKey, state: { status: "error" } });
        return;
      }
      setTargetResult({ key: targetKey, state: { status: "ready", alert: target } });
      if (!targetExpandedRef.current) {
        targetExpandedRef.current = true;
        setDeliveryOpenAlertId(target.id);
      }
      loadDeliveries(target.id);
    }).catch((error: unknown) => {
      if (!current()) return;
      const status = error instanceof ApiError ? error.httpStatus ?? error.status : null;
      setTargetResult({ key: targetKey, state: { status: status === 404 ? "missing" : status === 403 ? "forbidden" : "error" } });
    });
    return () => { controller.abort(); };
  }, [alertTarget, token, capture, targetKey, loadDeliveries]);

  useLayoutEffect(() => {
    if (targetFocusedRef.current || targetState.status === "idle" || targetState.status === "loading") return;
    targetFocusedRef.current = true;
    targetHeadingRef.current?.focus({ preventScroll: true });
  }, [targetState.status]);

  // --- 投递记录操作 ---
  const toggleDeliveries = (alertId: string) => {
    if (deliveryOpenAlertId === alertId) {
      setDeliveryOpenAlertId(null);
      return;
    }
    setDeliveryOpenAlertId(alertId);
    if (!deliveryMap[alertId]) {
      loadDeliveries(alertId);
    }
  };

  // --- 告警操作 ---
  const handleAck = async (alert: AlertRecord) => {
    if (!capsRef.current.canWriteAlerts) return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    try {
      await apiClient.ackAlert(token, alert.id);
      if (!isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;
      toast.success(t("notifications.ackSuccess", { code: alert.errorCode }));
      setReload((value) => value + 1);
      onAlertMutated?.();
    } catch (err) {
      if (!isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;
      toast.error(getErrorMessage(err));
    }
  };

  const handleResolve = async (alert: AlertRecord) => {
    if (!capsRef.current.canWriteAlerts) return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    try {
      await apiClient.resolveAlert(token, alert.id);
      if (!isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;
      toast.success(t("notifications.resolveSuccess", { code: alert.errorCode }));
      setSelectedAlertIds((current) => current.filter((alertId) => alertId !== alert.id));
      setReload((value) => value + 1);
      onAlertMutated?.();
    } catch (err) {
      if (!isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;
      toast.error(getErrorMessage(err));
    }
  };

  const handleSelectionChange = (alertId: string, selected: boolean) => {
    if (!capsRef.current.canWriteAlerts) return;
    if (selected && !listAlertIds.has(alertId)) return;
    setSelectedAlertIds((current) => {
      if (selected) {
        return current.includes(alertId) ? current : [...current, alertId];
      }
      return current.filter((id) => id !== alertId);
    });
  };

  const handleSelectAllVisible = (selected: boolean) => {
    if (!capsRef.current.canWriteAlerts) return;
    const visibleUnresolvedIds = alerts.filter((alert) => alert.status !== "resolved").map((alert) => alert.id);
    setSelectedAlertIds((current) => {
      if (!selected) {
        const visibleSet = new Set(visibleUnresolvedIds);
        return current.filter((alertId) => !visibleSet.has(alertId));
      }
      const merged = new Set([...current, ...visibleUnresolvedIds]);
      return Array.from(merged);
    });
  };

  const handleBulkResolveSelected = async () => {
    if (!capsRef.current.canWriteAlerts) return;
    if (!visibleSelectedIds.length || bulkResolving) return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    const alertIds = visibleSelectedIds;
    const attempt = ++bulkAttemptRef.current;
    setBulkResolving(true);
    try {
      const result = await apiClient.resolveAlertsBulk(token, { alertIds });
      if (bulkAttemptRef.current !== attempt || !isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;
      toast.success(t("notifications.bulkResolveSuccess", { count: result.resolvedCount }));
      setSelectedAlertIds([]);
      setReload((value) => value + 1);
      onAlertMutated?.();
    } catch (err) {
      if (bulkAttemptRef.current !== attempt || !isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;
      toast.error(getErrorMessage(err));
    } finally {
      if (bulkAttemptRef.current === attempt && isCurrentSession(generation)) setBulkResolving(false);
    }
  };

  const handleResolveNodeAlerts = async (alert: AlertRecord) => {
    if (!capsRef.current.canWriteAlerts) return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    const requestConfirm = confirmRef.current;
    if (!requestConfirm) return;
    const ok = await requestConfirm({
      title: t("notifications.resolveNodeConfirmTitle"),
      description: `${t("notifications.resolveNodeConfirmDesc", { node: alert.nodeName })} ${t("tasks.executionGuidance.alertMeaning")}`,
      confirmText: t("notifications.resolveNodeConfirmAction"),
    });
    if (!ok || !isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;

    try {
      const result = await apiClient.resolveAlertsBulk(token, { nodeId: alert.nodeId });
      if (!isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;
      toast.success(t("notifications.resolveNodeSuccess", { node: alert.nodeName, count: result.resolvedCount }));
      setSelectedAlertIds((current) => current.filter((alertId) => {
        const row = displayAlerts.find((item) => item.id === alertId);
        return row ? row.nodeId !== alert.nodeId : true;
      }));
      setReload((value) => value + 1);
      onAlertMutated?.();
    } catch (err) {
      if (!isCurrentSession(generation) || !capsRef.current.canWriteAlerts) return;
      toast.error(getErrorMessage(err));
    }
  };

  const handleRetry = async (alert: AlertRecord) => {
    const taskId = alert.taskId;
    if (!capsRef.current.canTriggerTasks || retryFlightRef.current || !alert.retryable || alert.status === "resolved"
      || !taskId || !Number.isSafeInteger(taskId) || taskId <= 0 || unknownRetryTaskIds.has(taskId)) return;
    if (sensitiveStepUpBlock({ token, totpEnabled }) !== "ready") return;
    const generation = sessionGenerationRef.current;
    const authGeneration = getAuthSessionGeneration();
    const retryStillCurrent = () => isCurrentSession(generation)
      && !isAuthTransitionActive()
      && getAuthSessionGeneration() === authGeneration
      && capsRef.current.canTriggerTasks;
    if (!retryStillCurrent()) return;
    const notice = (kind: RetryNotice["kind"], runId?: number) => {
      if (retryStillCurrent()) setRetryNotices((current) => [...current.filter((entry) => entry.taskId !== taskId), { taskId, kind, runId }]);
    };
    retryFlightRef.current = true;
    setRetryBusy(true);
    let writeAttempted = false;
    const reviewTask = async () => {
      const task = await apiClient.getTask(token, taskId);
      if (!retryStillCurrent() || !retryTaskEligible(task, taskId, alert.nodeId)) return null;
      if (authRole === "admin" && (task.executorType === "rsync" || task.executorType === "restic" || task.executorType === "rclone")) {
        const status = await createBackupGaApi().getReadiness(token);
        if (backupRisk(indexBackupAssetsTaskIssues(status).get(taskId))) return null;
      }
      return task;
    };
    try {
      const reviewed = await reviewTask();
      if (!retryStillCurrent()) return;
      if (!reviewed) { notice("check"); return; }
      const confirm = confirmRef.current;
      if (!confirm) return;
      const confirmed = await confirm({
        title: t("tasks.executionGuidance.retryConfirmTitle"),
        description: [
          t("tasks.executionGuidance.retryConfirmDescription", {
            id: taskId, name: reviewed.name || reviewed.policyName || `#${taskId}`,
            node: reviewed.nodeName || `#${reviewed.nodeId}`,
          }),
          t("tasks.executionGuidance.retryScope", {
            policy: reviewed.policyName || t("tasks.executionGuidance.retryUnspecified"),
            executor: reviewed.executorType || t("tasks.executionGuidance.retryUnspecified"),
          }),
          t("notifications.alertListRetryConfirmHint"),
        ].join(" "),
        confirmText: t("tasks.executionGuidance.retryConfirmAction"),
      });
      if (!confirmed || !retryStillCurrent()) return;
      await withStepUp(async (proof) => {
        if (!retryStillCurrent() || writeAttempted) return;
        await apiClient.requestTaskManualTriggerCredentialGrant(token, {
          taskId, reason: t("tasks.manualTriggerGrantReason", { id: taskId }), requestedTtlSeconds: 600,
        }, proof);
        if (!retryStillCurrent()) return;
        const latest = await reviewTask();
        if (!retryStillCurrent()) return;
        if (!latest
          || reviewed.revision !== latest.revision || reviewed.nodeId !== latest.nodeId
          || reviewed.policyId !== latest.policyId || reviewed.policyRevision !== latest.policyRevision || reviewed.policyEnabled !== latest.policyEnabled
          || reviewed.dependsOnTaskId !== latest.dependsOnTaskId || reviewed.enabled !== latest.enabled
          || reviewed.archived !== latest.archived || reviewed.executorType !== latest.executorType) { notice("check"); return; }
        writeAttempted = true;
        try {
          const receipt = await apiClient.triggerTask(token, taskId, proof, reviewed.revision, reviewed.policyRevision);
          if (!retryStillCurrent()) return;
          if (typeof receipt?.runId === "number" && Number.isSafeInteger(receipt.runId) && receipt.runId > 0) {
            notice("submitted", receipt.runId);
            return;
          }
        } catch (error) {
          if (!retryStillCurrent()) return;
          // Never let a response from a submitted write reach the step-up hook's replay path.
          if (error instanceof ApiError && error.httpStatus !== undefined && error.httpStatus >= 400
            && error.httpStatus < 500 && error.httpStatus !== 408) {
            notice("check");
            return;
          }
        }
        if (!retryStillCurrent()) return;
        notice("unknown");
        // Read back the task only; it cannot identify this particular attempted run.
        await apiClient.getTask(token, taskId).catch(() => null);
      });
    } catch {
      if (!retryStillCurrent()) return;
      if (writeAttempted) {
        notice("unknown");
        await apiClient.getTask(token, taskId).catch(() => null);
      } else {
        notice("check");
      }
    } finally {
      retryFlightRef.current = false;
      if (retryStillCurrent()) setRetryBusy(false);
    }
  };

  const handleRetryDelivery = (alertId: string, deliveryId: string) => {
    if (!capsRef.current.canRetryDelivery) return;
    const original = (deliveryMap[alertId] ?? []).find((delivery) => delivery.id === deliveryId);
    if (!original) return;
    void retryDelivery(visitToken, alertId, original);
  };

  const handleRetryAllFailed = (alertId: string) => {
    if (!capsRef.current.canRetryDelivery) return;
    void retryAllFailed(visitToken, alertId, deliveryMap[alertId] ?? []);
  };

  // 快捷静音只属于当前 admin 代次。身份、过渡和卸载都会作废尚未落地的成功提示。
  const handleSilence = (alert: AlertRecord) => {
    if (!canManageSilences || authRole !== "admin" || token.length === 0) return;
    if (isAuthTransitionActive()) return;
    const generation = sessionGenerationRef.current;
    if (!isCurrentSession(generation)) return;
    const snapshot = getAuthIdentitySnapshot();
    if (snapshot.role !== "admin" || snapshot.token !== token) return;
    const authGeneration = getAuthSessionGeneration();
    const selection = selectQuickSilenceMatch(alert);
    if (supportedSilence) silenceAttemptRef.current += 1;
    const attempt = silenceAttemptRef.current;
    silenceFocusOwnerRef.current = {
      alertId: alert.id,
      sessionGeneration: generation,
      authGeneration,
      token,
    };
    if (selection.kind === "supported") {
      setUnsupportedSilence(null);
      setSupportedSilence({
        alertId: alert.id,
        match: selection.match,
        attempt,
        sessionGeneration: generation,
        authGeneration,
        token,
      });
      return;
    }
    setSupportedSilence(null);
    setUnsupportedSilence({ alertId: alert.id, reason: selection.reason });
  };

  const acceptSilenceCreated = (opened: SupportedQuickSilence) => {
    if (silenceAttemptRef.current !== opened.attempt) return;
    if (!mountedRef.current || !isCurrentSession(opened.sessionGeneration)) return;
    if (isAuthTransitionActive() || getAuthSessionGeneration() !== opened.authGeneration) return;
    if (authRole !== "admin" || token !== opened.token) return;
    const snapshot = getAuthIdentitySnapshot();
    if (snapshot.role !== "admin" || snapshot.token !== opened.token) return;
    setSilenceNotice(opened.alertId);
  };

  const unsupportedCopy = (reason: UnsupportedSilenceReason) => {
    if (reason === "platform") return t("notifications.silenceUnsupportedPlatform");
    if (reason === "unknown-node") return t("notifications.silenceUnsupportedNode");
    return t("notifications.silenceUnsupportedSource");
  };

  const listAlertIds = new Set(alerts.map((alert) => alert.id));
  const ordinaryAlerts = alertTarget && alertTarget !== "invalid"
    ? alerts.filter((alert) => parseNotificationAlertId(alert.id) !== alertTarget)
    : alerts;
  const displayAlerts = targetState.status === "ready" ? [targetState.alert, ...ordinaryAlerts] : ordinaryAlerts;
  const pinnedTargetAlertId = targetState.status === "ready" && !listAlertIds.has(targetState.alert.id)
    ? targetState.alert.id
    : null;
  // Batch selection is restricted to rows returned by the list query; an extra targeted alert stays single-item only.
  const visibleSelectedIds = selectedAlertIds.filter((id) => listAlertIds.has(id));
  const silenceDialogMounted = canManageSilences && token.length > 0;

  return (
      <DataSurface>
      {canTriggerTasks && totpEnabled === false ? <StepUpPrerequisiteNotice className="mb-3" /> : null}
      {silenceNotice ? (
        <div role="status" className="mb-3 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 rounded-md border border-border bg-card px-3 py-2 text-sm">
          <span className="min-w-0 break-words">{t("notifications.silenceCreated")}</span>
          <NotificationConfigLink tab="silences" alertId={silenceNotice}>
            {t("notifications.silenceRulesLink")}
          </NotificationConfigLink>
        </div>
      ) : null}
      {retryNotices.map((entry) => (
        <div key={entry.taskId} role="status" tabIndex={-1} ref={entry === retryNotices.at(-1) ? retryOutcome : undefined}
          className="mb-3 space-y-1 rounded-md border border-border bg-card px-3 py-2 text-sm">
          <p>{entry.kind === "submitted"
            ? t("tasks.executionGuidance.retrySubmitted", { id: entry.taskId, runId: entry.runId })
            : t(entry.kind === "unknown" ? "tasks.executionGuidance.retryUnknown" : "tasks.executionGuidance.retryCheckTask", { id: entry.taskId })}</p>
          <div className="flex flex-wrap gap-2">
            <Link className="text-primary underline" to={`/app/tasks?taskIds=${entry.taskId}`}>{t("tasks.executionGuidance.currentTask")}</Link>
            {entry.kind === "submitted" && entry.runId ? (
              <Link className="text-primary underline" to={`/app/logs?task=${entry.taskId}&run=${entry.runId}`}>{t("tasks.executionGuidance.retryViewLogs")}</Link>
            ) : null}
          </div>
        </div>
      ))}
      <DataSurfaceHeader
        title={t("notifications.alertCenterTitle")}
        description={total === null
          ? t(loading && listFailedAt === null ? "common.loading" : "notifications.alertListTotalUnknown")
          : t("notifications.alertCenterDesc", { total })}
      />
      {alertTarget !== null ? (
        <section className="min-w-0 space-y-2 border-b border-border px-4 py-3" aria-live="polite">
          <h2 ref={targetHeadingRef} tabIndex={-1} className="break-words text-sm font-semibold">
            {alertTarget === "invalid" ? t("notifications.configContext.targetInvalid") : t("notifications.configContext.targetTitle", { id: alertTarget })}
          </h2>
          {targetState.status === "loading" ? <p className="text-sm text-muted-foreground">{t("notifications.configContext.targetLoading")}</p> : null}
          {targetState.status === "missing" ? <p className="text-sm text-muted-foreground">{t("notifications.configContext.targetMissing")}</p> : null}
          {targetState.status === "forbidden" ? <p className="text-sm text-muted-foreground">{t("notifications.configContext.targetForbidden")}</p> : null}
          {targetState.status === "error" ? <p className="text-sm text-muted-foreground">{t("notifications.configContext.targetError")}</p> : null}
          <div className="flex flex-wrap gap-2">
            {targetState.status === "missing" || targetState.status === "forbidden" || targetState.status === "error" ? (
              <Button variant="outline" size="sm" onClick={() => setTargetRetry((value) => value + 1)}>{t("common.retry")}</Button>
            ) : null}
            <Button variant="outline" size="sm" onClick={onClearAlertTarget}>{t("notifications.configContext.returnList")}</Button>
          </div>
        </section>
      ) : null}
      <DataSurfaceToolbar>
        <div ref={silenceToolbarRef} data-silence-focus-fallback="" className="space-y-4">
        <AlertFilters
          keyword={keyword}
          onKeywordChange={setKeyword}
          severityFilter={severityFilter}
          onSeverityChange={(v) => setSeverityFilter(v as typeof severityFilter)}
          statusFilter={statusFilter}
          onStatusChange={(v) => setStatusFilter(v as typeof statusFilter)}
          viewMode={viewMode}
          onViewModeChange={setViewMode}
          total={total}
          totalLoading={loading && listFailedAt === null}
          keywordPending={keyword !== deferredKeyword}
          onReset={() => { resetFilters(); setPage(1); setSelectedAlertIds([]); }}
        />
        {canWriteAlerts && visibleSelectedIds.length > 0 ? (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-card px-3 py-2">
            <span className="text-sm text-muted-foreground">
              <span>{t("notifications.selectedAlerts", { count: visibleSelectedIds.length })}</span> {t("tasks.executionGuidance.alertMeaning")}
            </span>
            <div className="flex items-center gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => setSelectedAlertIds([])}
              >
                {t("notifications.clearSelection")}
              </Button>
              <Button
                type="button"
                size="sm"
                disabled={bulkResolving}
                onClick={() => void handleBulkResolveSelected()}
              >
                {bulkResolving && <Loader2 className="mr-1 size-4 animate-spin" aria-hidden="true" />}
                {t("notifications.resolveSelectedAlerts")}
              </Button>
            </div>
          </div>
        ) : null}
        </div>
      </DataSurfaceToolbar>

      <DataSurfaceContent className="p-0">
        <div ref={listRegionRef} role="group" tabIndex={-1} aria-label={t("notifications.alertCenterTitle")} aria-busy={loading}
          className="space-y-4 p-4 focus-visible:outline-none">
        {listFailedAt !== null ? (
          <InlineAlert tone="warning" title={t("notifications.alertListLoadFailed")}>
            <p>{t("notifications.alertListLoadFailedDesc")}</p>
            <p className="tabular-nums">{t("notifications.alertListFailedAt", { time: listFailedAt })}</p>
            {/* Stays focusable while the retry runs so the outcome can be heard in place. */}
            <Button
              ref={listRetryRef}
              size="sm"
              variant="outline"
              className="mt-2 aria-disabled:opacity-50"
              aria-disabled={loading || undefined}
              onClick={() => { if (!loading) setListRetry((value) => value + 1); }}
            >
              {loading ? <Loader2 className="size-3.5 animate-spin" aria-hidden="true" /> : null}
              {t(loading ? "notifications.alertListRetrying" : "common.retry")}
            </Button>
          </InlineAlert>
        ) : null}
        {loading && listFailedAt === null && !displayAlerts.length ? (
          <div className="flex items-center justify-center py-12 text-muted-foreground">
            <Loader2 className="mr-2 size-5 animate-spin" aria-hidden="true" />
            {t("common.loading")}
          </div>
        ) : displayAlerts.length ? (
          <AlertList
            token={token}
            alerts={displayAlerts}
            pinnedTargetAlertId={pinnedTargetAlertId}
            highlightedAlertId={targetState.status === "ready" ? targetState.alert.id : null}
            highlightRef={highlightRef}
            viewMode={viewMode}
            sortBy={sortBy}
            sortOrder={sortOrder}
            onToggleSort={toggleSort}
            deliveryOpenAlertId={deliveryOpenAlertId}
            deliveryLoadingAlertId={deliveryOpenAlertId !== null && loadingDeliveryIds.has(deliveryOpenAlertId) ? deliveryOpenAlertId : null}
            deliveryMap={deliveryMap}
            deliveryFailedAt={deliveryFailedAt}
            groupInfoMap={groupInfoMap}
            retryingDeliveryKey={retryingDeliveryKey}
            retryingAllAlertId={retryingAllAlertId}
            unknownDeliveryIds={unknownDeliveryIds}
            hasUnknownDeliveries={deliveryOpenAlertId !== null && Array.from(unknownDeliveries.values()).some((delivery) => delivery.alertId === deliveryOpenAlertId)}
            integrationNameMap={integrationNameMap}
            selectedAlertIds={visibleSelectedIds}
            bulkResolving={bulkResolving}
            canWriteAlerts={canWriteAlerts}
            canTriggerTasks={canTriggerTasks}
            retryBusy={retryBusy}
            unknownRetryTaskIds={unknownRetryTaskIds}
            canRetryDelivery={canRetryDelivery}
            canManageSilences={canManageSilences}
            onSelectionChange={handleSelectionChange}
            onSelectAllVisible={handleSelectAllVisible}
            onRetry={(alert) => void handleRetry(alert)}
            onAck={(alert) => void handleAck(alert)}
            onResolve={(alert) => void handleResolve(alert)}
            onResolveNodeAlerts={(alert) => void handleResolveNodeAlerts(alert)}
            onToggleDeliveries={toggleDeliveries}
            onRecheckDeliveries={loadDeliveries}
            onRetryDelivery={handleRetryDelivery}
            onRetryAllFailed={handleRetryAllFailed}
            onSilence={handleSilence}
            silenceReturnRef={silenceReturnRef}
            silenceFocusScopeRef={silenceListRef}
          />
        ) : listFailedAt !== null ? null : (
          <FilteredEmptyState
            icon={BellRing}
            title={t("notifications.emptyTitle")}
            description={t("notifications.emptyDesc")}
            onReset={() => { resetFilters(); setPage(1); }}
          />
        )}
        </div>
      </DataSurfaceContent>

      <DataSurfaceFooter>
        {canWriteAlerts || canTriggerTasks ? <AlertWriteConfirm key={`${authRole}:${canTriggerTasks}:${canRetryDelivery}`} confirmRef={confirmRef} /> : null}
        {total !== null && listFailedAt === null ? <Pagination
          page={page}
          pageSize={pageSize}
          total={total}
          loading={loading}
          onPageChange={handlePageChange}
          onPageSizeChange={handlePageSizeChange}
        /> : null}
      </DataSurfaceFooter>
      {silenceDialogMounted && supportedSilence ? (
        <CreateSilenceDialog
          key={`${supportedSilence.alertId}:${supportedSilence.match.nodeId}:${supportedSilence.match.category}`}
          open
          onOpenChange={(open) => {
            if (!open) setSupportedSilence(null);
          }}
          onCreated={() => acceptSilenceCreated(supportedSilence)}
          token={token}
          initialMatch={supportedSilence.match}
        />
      ) : null}
      {silenceDialogMounted && unsupportedSilence ? (
        <Dialog
          open
          onOpenChange={(open) => {
            if (!open) setUnsupportedSilence(null);
          }}
        >
          <DialogContent
            onCloseAutoFocus={(event) => {
              // Same restore as the create dialog, queued by the close effect. Don't focus the saved node here.
              event.preventDefault();
            }}
          >
            <DialogHeader>
              <DialogTitle>{t("notifications.silenceUnsupportedTitle")}</DialogTitle>
              <DialogDescription className="break-words text-sm leading-5 text-foreground/80">
                {unsupportedCopy(unsupportedSilence.reason)}
              </DialogDescription>
              <DialogCloseButton />
            </DialogHeader>
            <DialogFooter className="flex-wrap">
              <NotificationConfigLink tab="silences" alertId={unsupportedSilence.alertId}>
                {t("notifications.silenceRulesLink")}
              </NotificationConfigLink>
              <Button type="button" variant="secondary" size="sm" onClick={() => setUnsupportedSilence(null)}>
                {t("common.close")}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      ) : null}
    </DataSurface>
  );
}
