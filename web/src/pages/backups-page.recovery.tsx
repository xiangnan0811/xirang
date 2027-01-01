import { useCallback, useEffect, useMemo, useState } from "react";
import { Link, Navigate, useLocation, useNavigate, useOutletContext } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { ArrowLeft, CircleCheck, CircleDashed, ClipboardList, FolderSearch, History, Layers, LayoutDashboard } from "lucide-react";

import { Button } from "@/components/ui/button";
import {
  DataSurface,
  DataSurfaceContent,
  DataSurfaceHeader,
} from "@/components/ui/data-surface";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Reveal, Stagger } from "@/components/ui/reveal";
import { useAuth } from "@/context/auth-context.hooks";
import type { AuthRole } from "@/context/auth-context.shared";
import {
  backupAssetsRecoveryPointHref,
  backupAssetsTaskContextHref,
  defaultBackupAssetsRouteState,
  parseBackupAssetsRoute,
  serializeBackupAssetsRoute,
  type BackupAssetsRouteState,
} from "@/features/backup-assets/backup-assets-route-state";
import { RecoveryBatchWizard } from "@/features/backup-assets/recovery-batch-wizard";
import { readRecoveryBatchTaskIds } from "@/features/backup-assets/recovery-batch-model";
import { RecoveryPlanWizard } from "@/features/backup-assets/recovery-plan-wizard";
import { GuidedRecoveryProgress } from "@/features/backup-assets/guided-recovery-progress";
import { RECOVERY_HISTORY_HEADING_ID, RecoveryHistoryPanel } from "@/features/backup-assets/recovery-history-panel";
import { useBackupRecovery } from "@/features/backup-assets/use-backup-recovery";
import { BACKUP_FILES_PATH, canAccessBackupData, normalizeAppPathname } from "@/lib/backup-navigation";
import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";

const recoveryOverviewHref = serializeBackupAssetsRoute(defaultBackupAssetsRouteState("overview"));
const recoveryHistoryHref = serializeBackupAssetsRoute(defaultBackupAssetsRouteState("recovery"));

export function BackupsRecoveryPage() {
  const location = useLocation();
  if (normalizeAppPathname(location.pathname) !== "/app/backups/recovery") {
    return null;
  }

  const route = parseBackupAssetsRoute(location.pathname, location.search);

  if (route.status === "invalid") {
    return <Navigate to={route.safePath} replace />;
  }

  if (route.state.guided && route.state.planId) {
    return <GuidedJobRoute route={route.state} planId={route.state.planId} />;
  }

  return <BackupsRecoveryContent route={route.state} />;
}

function GuidedJobRoute({ route, planId }: { route: BackupAssetsRouteState; planId: string }) {
  const { token, role, authTransitioning } = useAuth();
  const { t } = useTranslation();
  const navigate = useNavigate();
  const available = Boolean(token) && role === "admin" && !authTransitioning;

  return (
    <Stagger>
      <Reveal>
        <DataSurface aria-labelledby="backup-assets-recovery-title" className="mx-auto w-full max-w-3xl">
          <h2 id="backup-assets-recovery-title" className="sr-only">{t("backups.recoveryTitle")}</h2>
          <DataSurfaceContent className="p-4 sm:p-6">
            <Button variant="ghost" size="sm" className={ACTION_CLASS} asChild>
              <Link to={recoveryHistoryHref}>
                <ArrowLeft className="size-4" aria-hidden />
                {t("recoveryHistory.backToHistory")}
              </Link>
            </Button>
            {available ? (
              <GuidedRecoveryProgress
                key={planId}
                planId={planId}
                jobId={route.jobId ?? null}
                showFollowupReceipt
                onRouteChange={({ jobId }) => navigate(serializeBackupAssetsRoute({ ...route, jobId: jobId ?? undefined }), { replace: true })}
              />
            ) : (
              <InlineAlert tone="critical" title={t("backupAssets.recovery.unavailable.title")}>
                {t("backupAssets.recovery.unavailable.body")}
              </InlineAlert>
            )}
          </DataSurfaceContent>
        </DataSurface>
      </Reveal>
    </Stagger>
  );
}

function BackupsRecoveryContent({ route }: { route: BackupAssetsRouteState }) {
  const { t } = useTranslation();
  const [wizardOpen, setWizardOpen] = useState(true);
  const navigate = useNavigate();
  const { token, role, userId, ensureStepUpProof, totpEnabled, authTransitioning } = useAuth();
  const routeToRecovery = useCallback((planId: string | null, jobId: string | null, replace: boolean) => {
    navigate(serializeBackupAssetsRoute({
      ...defaultBackupAssetsRouteState("recovery"),
      taskId: route.taskId,
      recoveryPointId: route.recoveryPointId,
      inspectorTab: route.inspectorTab,
      planId: planId ?? undefined,
      jobId: jobId ?? undefined,
    }), { replace });
  }, [navigate, route.inspectorTab, route.recoveryPointId, route.taskId]);
  const handleDownloadTicket = useCallback((contentUrl: string) => {
    window.location.assign(contentUrl);
  }, []);
  const handleRouteChange = useCallback((
    handles: { planId: string | null; jobId: string | null },
    options: { replace: boolean },
  ) => routeToRecovery(handles.planId, handles.jobId, options.replace), [routeToRecovery]);
  const handleTicket = useCallback(
    (ticket: { contentUrl: string }) => handleDownloadTicket(ticket.contentUrl),
    [handleDownloadTicket],
  );
  const recovery = useBackupRecovery({
    token,
    role,
    sessionKey: userId === null || userId === undefined ? null : String(userId),
    contextKey: JSON.stringify([route.recoveryPointId ?? "", route.taskId ?? ""]),
    planId: route.planId,
    jobId: route.jobId,
    ensureStepUpProof,
    totpEnabled,
    authTransitioning,
    onRouteChange: handleRouteChange,
    onDownloadTicket: handleTicket,
  });

  if (route.planId !== undefined && (token === null || role !== "admin" || authTransitioning)) {
    return (
      <Stagger>
        <Reveal>
          <DataSurface aria-labelledby="backup-assets-recovery-title">
            <DataSurfaceHeader
              title={<span id="backup-assets-recovery-title">{t("backups.recoveryTitle")}</span>}
              headingLevel="h2"
            />
            <DataSurfaceContent>
              <InlineAlert
                tone={authTransitioning ? "warning" : "critical"}
                live={false}
                title={t("backupAssets.recovery.unavailable.title")}
              >
                {t(authTransitioning ? "stepUp.authTransitioning" : "backupAssets.recovery.unavailable.body")}
              </InlineAlert>
            </DataSurfaceContent>
          </DataSurface>
        </Reveal>
      </Stagger>
    );
  }

  if (route.planId !== undefined) {
    return (
      <div className="min-h-[24rem]" aria-labelledby="backup-assets-recovery-title">
        <h2 id="backup-assets-recovery-title" className="sr-only">{t("backups.recoveryTitle")}</h2>
        {!wizardOpen ? <Button type="button" onClick={() => setWizardOpen(true)}>{t("backupAssets.recovery.replan.viewRequest")}</Button> : null}
        <RecoveryPlanWizard
          open={wizardOpen}
          recovery={recovery}
          authRole={role}
          preserveOnClose
          onOpenChange={setWizardOpen}
        />
      </div>
    );
  }

  return (
    <RecoveryDefaultView
      token={token}
      role={role}
      authTransitioning={authTransitioning}
      taskId={route.taskId}
      recoveryPointId={route.recoveryPointId}
    />
  );
}

const ACTION_CLASS = "touch-target h-auto min-h-11 max-w-full whitespace-normal text-left lg:min-h-9";

interface RecoveryDefaultViewProps {
  token: string | null;
  role: AuthRole | null;
  authTransitioning: boolean;
  taskId: number | undefined;
  recoveryPointId: string | undefined;
}

/**
 * Default Recovery view: route context plus exactly one role-aware primary action, then, for an admin, their
 * own guided restores filtered by the route's point or task. Browsing stays on the Files route; nothing here
 * reads backup data or writes recovery state.
 */
function RecoveryDefaultView({ token, role, authTransitioning, taskId, recoveryPointId }: RecoveryDefaultViewProps) {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const outletFilesHref = useOutletContext<string | null>() ?? null;
  const dataRole = canAccessBackupData(role);
  const canBrowse = dataRole && !authTransitioning;
  const hasPoint = recoveryPointId !== undefined;
  const filesHref = recoveryFilesHref(taskId, recoveryPointId, outletFilesHref);
  const historyToken = role === "admin" && !authTransitioning ? token : null;
  const canBatchRecover = historyToken !== null;
  const navBatchTaskIds = useMemo(() => readRecoveryBatchTaskIds(location.state), [location.state]);
  const [seenNavKey, setSeenNavKey] = useState<string | null>(() => (
    navBatchTaskIds.length > 0 ? location.key : null
  ));
  const [wizardState, setWizardState] = useState<{ open: boolean; taskIds: number[] }>(() => ({
    open: canBatchRecover && navBatchTaskIds.length > 0,
    taskIds: navBatchTaskIds,
  }));

  if (navBatchTaskIds.length > 0 && seenNavKey !== location.key) {
    setSeenNavKey(location.key);
    if (canBatchRecover) {
      setWizardState({ open: true, taskIds: navBatchTaskIds });
    }
  }

  useEffect(() => {
    if (navBatchTaskIds.length === 0) return;
    navigate(
      { pathname: location.pathname, search: location.search, hash: location.hash },
      { replace: true, state: null },
    );
  }, [location.hash, location.pathname, location.search, navBatchTaskIds.length, navigate]);

  const openWizard = () => {
    if (!canBatchRecover) return;
    setWizardState({ open: true, taskIds: taskId !== undefined ? [taskId] : [] });
  };

  if (canBatchRecover && wizardState.open) {
    return (
      <Stagger className="space-y-5">
        <Reveal>
          <RecoveryBatchWizard
            key={JSON.stringify(wizardState.taskIds)}
            initialTaskIds={wizardState.taskIds}
            onClose={() => setWizardState({ open: false, taskIds: [] })}
          />
        </Reveal>
      </Stagger>
    );
  }

  // Task context is a separate destination only once an exact point is the primary target.
  const taskDataHref = canBrowse && hasPoint && taskId !== undefined ? backupAssetsTaskContextHref(taskId) : null;
  const showOverviewSecondary = canBrowse && !hasPoint;
  const historyPanel = historyToken !== null ? (
    <Reveal>
      <RecoveryHistoryPanel
        key={JSON.stringify([taskId ?? null, recoveryPointId ?? null])}
        token={historyToken}
        taskId={taskId}
        recoveryPointId={recoveryPointId}
      />
    </Reveal>
  ) : null;

  // An admin without a chosen point or task gets Browse recovery points merged into the restore history header.
  if (historyToken !== null && canBrowse && !hasPoint && taskId === undefined) {
    return (
      <Stagger className="space-y-5">
        <StepUpPrerequisiteNotice />
        <Reveal>
          <RecoveryHistoryPanel
            key={JSON.stringify([taskId ?? null, recoveryPointId ?? null])}
            token={historyToken}
            headingLevel="h2"
            headerAction={(
              <div className="flex flex-wrap items-center gap-2">
                <Button type="button" variant="outline" size="sm" className={ACTION_CLASS} onClick={openWizard}>
                  <Layers className="size-4" aria-hidden />
                  {t("backupAssets.batch.entryButton")}
                </Button>
                <Button size="sm" className={ACTION_CLASS} asChild>
                  <Link to={filesHref}>
                    <FolderSearch className="size-4" aria-hidden />
                    {t("backups.recovery.browsePoints")}
                  </Link>
                </Button>
              </div>
            )}
          />
        </Reveal>
      </Stagger>
    );
  }

  const lead = !dataRole
    ? t("backups.recovery.viewerLead")
    : authTransitioning
      ? t("backups.recovery.pausedLead")
      : hasPoint
        ? t("backups.recovery.pointLead")
        : taskId !== undefined
          ? t("backups.recovery.taskLead")
          : t("backups.recovery.anyLead");
  const roleNote = !canBrowse
    ? null
    : role === "admin"
      ? t("backups.recovery.adminNote")
      : t("backups.recovery.operatorNote");

  return (
    <Stagger className="space-y-5">
      <Reveal>
        <DataSurface aria-labelledby="backup-assets-recovery-title">
          <DataSurfaceHeader
            title={<span id="backup-assets-recovery-title">{t("backups.recoveryTitle")}</span>}
            description={<span className="block max-w-3xl">{t("backups.recovery.description")}</span>}
            headingLevel="h2"
          />
          <DataSurfaceContent className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_minmax(16rem,20rem)] lg:items-start">
            <section
              aria-labelledby="backups-recovery-next-title"
              className="min-w-0 space-y-3"
            >
              <h3 id="backups-recovery-next-title" className="text-sm font-semibold text-foreground">
                {t("backups.recovery.nextTitle")}
              </h3>
              {role === "admin" ? <StepUpPrerequisiteNotice /> : null}
              <div className="max-w-2xl space-y-1 text-sm leading-6">
                <p className="text-foreground">{lead}</p>
                {roleNote !== null ? <p className="text-muted-foreground">{roleNote}</p> : null}
              </div>
              <div className="flex flex-wrap items-center gap-2">
                {canBrowse ? (
                  <Button className={ACTION_CLASS} asChild>
                    <Link to={filesHref}>
                      <FolderSearch className="size-4" aria-hidden />
                      {t(hasPoint
                        ? "backups.recovery.browsePoint"
                        : taskId !== undefined
                          ? "backups.recovery.choosePoint"
                          : "backups.recovery.browsePoints")}
                    </Link>
                  </Button>
                ) : (
                  <Button className={ACTION_CLASS} asChild>
                    <Link to={recoveryOverviewHref}>
                      <LayoutDashboard className="size-4" aria-hidden />
                      {t("backups.recoveryOverviewAction")}
                    </Link>
                  </Button>
                )}
                {canBatchRecover ? (
                  <Button type="button" variant="outline" className={ACTION_CLASS} onClick={openWizard}>
                    <Layers className="size-4" aria-hidden />
                    {t("backupAssets.batch.entryButton")}
                  </Button>
                ) : null}
                {historyToken !== null ? (
                  // The history sits below the evidence card, off the first screen on narrow layouts.
                  <Button
                    variant="outline"
                    className={ACTION_CLASS}
                    onClick={() => {
                      const heading = document.getElementById(RECOVERY_HISTORY_HEADING_ID);
                      heading?.scrollIntoView?.({ block: "start" });
                      heading?.focus();
                    }}
                  >
                    <History className="size-4" aria-hidden />
                    {t(hasPoint ? "recoveryHistory.pointHistory" : "recoveryHistory.title")}
                  </Button>
                ) : null}
              </div>
            </section>

            <section
              aria-labelledby="backups-recovery-context-title"
              className="min-w-0 space-y-3 rounded-lg border border-border bg-muted/30 p-3"
            >
              <h3 id="backups-recovery-context-title" className="text-xs font-semibold text-foreground">
                {t("backups.recoveryEvidenceTitle")}
              </h3>
              <p className="flex items-center gap-2 text-sm text-foreground">
                {hasPoint ? (
                  <CircleCheck className="size-4 shrink-0 text-success" aria-hidden />
                ) : (
                  <CircleDashed className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                )}
                <span>{t(hasPoint ? "backups.recoverySelectedPoint" : "backups.recoveryNoPoint")}</span>
              </p>
              {hasPoint || taskId !== undefined ? (
                <dl className="grid gap-2 text-xs">
                  {hasPoint ? (
                    <div className="grid gap-0.5">
                      <dt className="text-muted-foreground">{t("backups.recoveryPointLabel")}</dt>
                      <dd>
                        <code className="break-all font-mono text-foreground" title={recoveryPointId}>
                          {shortOpaqueId(recoveryPointId)}
                        </code>
                      </dd>
                    </div>
                  ) : null}
                  {taskId !== undefined ? (
                    <div className="grid gap-0.5">
                      <dt className="sr-only">{t("backups.taskContext")}</dt>
                      <dd className="font-mono tabular-nums text-foreground">
                        {t("backups.recoveryTaskLabel", { id: taskId })}
                      </dd>
                    </div>
                  ) : null}
                </dl>
              ) : null}
              {taskDataHref !== null || showOverviewSecondary ? (
                <div className="flex flex-wrap gap-2 border-t border-border pt-3">
                  {taskDataHref !== null ? (
                    <Button variant="outline" size="sm" className={ACTION_CLASS} asChild>
                      <Link to={taskDataHref}>
                        <ClipboardList className="size-4" aria-hidden />
                        {t("backups.taskContext")}
                      </Link>
                    </Button>
                  ) : null}
                  {showOverviewSecondary ? (
                    <Button variant="outline" size="sm" className={ACTION_CLASS} asChild>
                      <Link to={recoveryOverviewHref}>
                        <LayoutDashboard className="size-4" aria-hidden />
                        {t("backups.recoveryOverviewAction")}
                      </Link>
                    </Button>
                  ) : null}
                </div>
              ) : null}
            </section>
          </DataSurfaceContent>
        </DataSurface>
      </Reveal>
      {historyPanel}
    </Stagger>
  );
}

/** Files destination that keeps whichever exact task/point/source context the recovery route or tab state carries. */
function recoveryFilesHref(
  taskId: number | undefined,
  recoveryPointId: string | undefined,
  outletFilesHref: string | null,
): string {
  const matchedOutletHref = matchOutletFilesHref(outletFilesHref, taskId, recoveryPointId);
  if (matchedOutletHref !== null) return matchedOutletHref;
  if (recoveryPointId !== undefined) {
    return taskId !== undefined
      ? backupAssetsRecoveryPointHref(taskId, recoveryPointId)
      : serializeBackupAssetsRoute({ ...defaultBackupAssetsRouteState("data"), recoveryPointId });
  }
  return taskId !== undefined ? backupAssetsTaskContextHref(taskId) : BACKUP_FILES_PATH;
}

function matchOutletFilesHref(
  outletFilesHref: string | null,
  taskId: number | undefined,
  recoveryPointId: string | undefined,
): string | null {
  if (typeof outletFilesHref !== "string") return null;
  const isBareFiles = outletFilesHref === BACKUP_FILES_PATH;
  const hasQuery = outletFilesHref.startsWith(`${BACKUP_FILES_PATH}?`);
  if (!isBareFiles && !hasQuery) return null;
  const parsed = parseBackupAssetsRoute(
    BACKUP_FILES_PATH,
    hasQuery ? outletFilesHref.slice(BACKUP_FILES_PATH.length) : "",
  );
  if (parsed.status !== "valid" || parsed.state.page !== "data") return null;
  if (parsed.state.view === "repositories") return null;
  const sanitized = serializeBackupAssetsRoute({
    ...parsed.state,
    exportJobId: undefined,
    planId: undefined,
    jobId: undefined,
    guided: undefined,
  });
  if (taskId === undefined && recoveryPointId === undefined) return sanitized;
  if (recoveryPointId !== undefined) {
    return parsed.state.view === "browse" &&
      parsed.state.recoveryPointId === recoveryPointId &&
      (taskId === undefined || parsed.state.taskId === taskId)
      ? sanitized
      : null;
  }
  return parsed.state.taskId === taskId ? sanitized : null;
}

function shortOpaqueId(value: string): string {
  return `${value.slice(0, 8)}…${value.slice(-8)}`;
}
