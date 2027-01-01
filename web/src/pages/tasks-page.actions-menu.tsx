import { useId, useRef } from "react";
import { useTranslation } from "react-i18next";
import {
  Cloud,
  DatabaseBackup,
  FolderOpen,
  FolderSearch,
  GitBranch,
  History,
  Layers,
  Loader2,
  MoreHorizontal,
  Pause,
  Pencil,
  Play,
  RotateCcw,
  ScrollText,
  Square,
  Terminal,
  Trash2,
} from "lucide-react";
import { Link } from "react-router-dom";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { backupAssetsRecoveryPointHref } from "@/features/backup-assets/backup-assets-route-state";
import { RECOVERY_BATCH_STATE_KEY } from "@/features/backup-assets/recovery-batch-model";
import type { DatabaseRepairLookup } from "@/hooks/use-database-repair-previews";
import { cn } from "@/lib/utils";
import {
  canManageTaskRcloneVersioning,
  canSetupComposedSources,
  canManageTaskRsyncVersioning,
  hasTaskOverflowActions,
  offersSecondaryRun,
  resolveTaskPrimaryAction,
  taskFilesEntry,
  taskRunLabelKey,
  versioningUnavailableReason,
} from "@/pages/tasks-page.actions-menu.utils";
import { describeRunScope } from "@/pages/tasks-page.run-scope";
import {
  linkedWriteRefusal,
  type TaskFilesOpenMode,
  type TaskPendingAction,
} from "@/pages/tasks-page.utils";
import type { TaskRecord } from "@/types/domain";

export type TaskActionsMenuProps = {
  task: TaskRecord;
  pendingAction?: TaskPendingAction;
  /** Names of the tasks a run of this one also starts. */
  followers?: readonly string[];
  reviewStorage?: boolean;
  canWriteTasks: boolean;
  canTriggerTasks: boolean;
  canConnectTaskPreview: boolean;
  canBrowseBackupData: boolean;
  canRecover?: boolean;
  canManageRsyncVersioning: boolean;
  canManageRcloneVersioning: boolean;
  canManageComposedSetup?: boolean;
  /** Server answer about this task's database backup target; absent when it was not asked. */
  databaseRepair?: DatabaseRepairLookup;
  canManageDatabaseRepair?: boolean;
  onOpenDatabaseRepair?: (task: TaskRecord, opener?: EventTarget | null) => void;
  onOpenHistory: (task: TaskRecord, opener?: EventTarget | null) => void;
  onTrigger: (taskId: number) => Promise<void>;
  onCancel: (taskId: number) => Promise<void>;
  onRetry: (taskId: number) => Promise<void>;
  onResume: (taskId: number) => Promise<void>;
  onEdit: (task: TaskRecord, opener?: EventTarget | null) => void;
  onPause: (taskId: number, opener?: EventTarget | null) => Promise<void>;
  onConnectTaskPreview: (task: TaskRecord, opener: EventTarget | null, mode: TaskFilesOpenMode) => void;
  onManageRsyncVersioning: (task: TaskRecord, opener?: EventTarget | null) => void;
  onManageRcloneVersioning: (task: TaskRecord, opener?: EventTarget | null) => void;
  onSetupComposedSources?: (task: TaskRecord, opener?: EventTarget | null) => void;
  onDelete: (task: TaskRecord, opener?: EventTarget | null) => void;
  layout: "card" | "row";
};

export function TaskActionsMenu({
  task,
  pendingAction,
  followers,
  reviewStorage = false,
  canWriteTasks,
  canTriggerTasks,
  canConnectTaskPreview,
  canBrowseBackupData,
  canRecover = false,
  canManageRsyncVersioning,
  canManageRcloneVersioning,
  canManageComposedSetup = false,
  databaseRepair,
  canManageDatabaseRepair = false,
  onOpenDatabaseRepair,
  onOpenHistory,
  onTrigger,
  onCancel,
  onRetry,
  onResume,
  onEdit,
  onPause,
  onConnectTaskPreview,
  onManageRsyncVersioning,
  onManageRcloneVersioning,
  onSetupComposedSources,
  onDelete,
  layout,
}: TaskActionsMenuProps) {
  const { t } = useTranslation();
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  // Card and table can both be mounted, so ids cannot be built from the task.
  const scopeId = useId();
  const taskName = task.name || task.policyName;
  const isPending = Boolean(pendingAction);
  const iconButtonClass = "size-8 text-muted-foreground hover:bg-accent hover:text-foreground";

  const repair = onOpenDatabaseRepair ? databaseRepair : undefined;
  const action = resolveTaskPrimaryAction(task, repair);
  const primaryAction = reviewStorage && (action === "retry" || action === "trigger") ? null : action;
  const emphasizeLogs = action === "retry" && !linkedWriteRefusal(task);
  const showSecondaryRun = canTriggerTasks && !reviewStorage && offersSecondaryRun(task, repair);
  const showPrimaryAction = canWriteTasks || canTriggerTasks;
  const files = taskFilesEntry(task, { canConnectTaskPreview, canBrowseBackupData });
  const showRsyncVersioning = canManageTaskRsyncVersioning(task, canManageRsyncVersioning);
  const showRcloneVersioning = canManageTaskRcloneVersioning(task, canManageRcloneVersioning);
  const versioningBlocked = versioningUnavailableReason(task, {
    canWriteTasks,
    canManageVersioning: task.executorType === "rclone" ? canManageRcloneVersioning : canManageRsyncVersioning,
  });
  const runScope = describeRunScope(t, task, followers);
  const showRetryScope = showPrimaryAction && primaryAction === "retry";
  const showComposedSetup = Boolean(onSetupComposedSources) && canSetupComposedSources(task, canManageComposedSetup);
  const showRepairDetails = Boolean(onOpenDatabaseRepair)
    && typeof databaseRepair === "object"
    && databaseRepair.state !== "not_applicable"
    && primaryAction !== "repair"
    && primaryAction !== "repair_reason";
  // A failed check proves nothing about the target, so it is offered again without blocking other actions.
  const showRepairRecheck = repair === "error" && primaryAction !== "repair" && primaryAction !== "repair_reason";
  const showRecoverAction = canRecover && task.archived !== true;
  const showOverflow = showRecoverAction || showRepairDetails || showRepairRecheck || showSecondaryRun || hasTaskOverflowActions({
    task,
    canWriteTasks,
    canConnectTaskPreview,
    canBrowseBackupData,
    canManageRsyncVersioning,
    canManageRcloneVersioning,
  });

  const renderPrimaryButton = () => {
    // Reading the diagnosis needs no write permission, so this precedes the write gate.
    if (primaryAction === "repair" || primaryAction === "repair_reason") {
      if (!onOpenDatabaseRepair) return null;
      // Without a loaded preview, only an unfinished repair in the list summary leads here.
      const unfinished = typeof repair !== "object" || repair.state === "preparing";
      const label = primaryAction === "repair" && canManageDatabaseRepair
        ? unfinished
          ? t("tasks.continueRepair")
          : t(task.status === "failed" ? "databaseRepair.action.repair" : "databaseRepair.action.prepare")
        : t("databaseRepair.action.reason");
      return (
        <Button
          type="button"
          size="sm"
          disabled={isPending}
          aria-label={t("databaseRepair.action.ariaLabel", { action: label, name: taskName })}
          onClick={(event) => onOpenDatabaseRepair(task, event.currentTarget)}
        >
          <DatabaseBackup className="mr-1 size-3.5" aria-hidden />
          {label}
        </Button>
      );
    }
    if (primaryAction === "view_policy") {
      return task.policyId ? (
        <Button size="sm" variant="outline" asChild>
          <Link to={`/app/policies?policyId=${task.policyId}&returnTask=${task.id}`} aria-label={t("tasks.viewPolicyAriaLabel", { name: taskName })}>
            <ScrollText className="mr-1 size-3.5" aria-hidden />
            {t("tasks.viewPolicy")}
          </Link>
        </Button>
      ) : null;
    }
    if (!showPrimaryAction || primaryAction === null) return null;

    switch (primaryAction) {
      case "composed_setup":
        // Only an administrator can set up sources; everyone else sees the "Setup required" badge.
        if (!showComposedSetup) return null;
        return (
          <Button
            type="button"
            size="sm"
            disabled={isPending}
            aria-label={t("composedSources.setup.primaryAriaLabel", { name: taskName })}
            onClick={(event) => onSetupComposedSources?.(task, event.currentTarget)}
          >
            <Layers className="mr-1 size-3.5" aria-hidden />
            {t("composedSources.setup.primaryAction")}
          </Button>
        );
      case "repair_checking":
        return (
          <Button type="button" size="sm" variant="outline" disabled>
            <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
            {t("databaseRepair.action.checking")}
          </Button>
        );
      case "stop":
        return (
          <Button
            type="button"
            size="sm"
            variant="destructive"
            disabled={!canWriteTasks || isPending}
            onClick={() => void onCancel(task.id)}
          >
            {pendingAction === "cancel"
              ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
              : <Square className="mr-1 size-3.5" aria-hidden />}
            {t("tasks.stop")}
          </Button>
        );
      case "resume":
        return (
          <Button
            type="button"
            size="sm"
            disabled={!canWriteTasks || isPending}
            onClick={() => void onResume(task.id)}
          >
            {pendingAction === "resume"
              ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
              : <Play className="mr-1 size-3.5" aria-hidden />}
            {t("tasks.resume")}
          </Button>
        );
      case "retry":
        return (
          <Button
            type="button"
            size="sm"
            variant={emphasizeLogs ? "outline" : "default"}
            className={cn(
              "whitespace-nowrap",
              emphasizeLogs && layout === "card" && "gap-1.5 px-2.5",
            )}
            disabled={!canTriggerTasks || isPending}
            aria-describedby={scopeId}
            onClick={() => void onRetry(task.id)}
          >
            {pendingAction === "retry"
              ? <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden />
              : <RotateCcw className="size-3.5 shrink-0" aria-hidden />}
            {t("tasks.retry")}
          </Button>
        );
      case "waiting_upstream":
        return (
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled
            title={t("tasks.waitingUpstreamTooltip", { id: task.dependsOnTaskId })}
          >
            {t("tasks.waitingUpstream")}
          </Button>
        );
      case "trigger":
      default:
        return (
          <Button
            type="button"
            size="sm"
            disabled={!canTriggerTasks || isPending}
            onClick={() => void onTrigger(task.id)}
          >
            {pendingAction === "trigger"
              ? <Loader2 className="mr-1 size-3.5 animate-spin" aria-hidden />
              : <Play className="mr-1 size-3.5" aria-hidden />}
            {t(taskRunLabelKey(task))}
          </Button>
        );
    }
  };

  const renderLogAction = () => {
    if (emphasizeLogs) {
      return (
        <Button
          size="sm"
          variant="default"
          className={cn(
            "whitespace-nowrap",
            layout === "card" && "gap-1.5 px-2.5",
          )}
          title={t("tasks.viewLogsTitle")}
          asChild
        >
          <Link to={`/app/logs?task=${task.id}`}>
            <Terminal className="size-3.5 shrink-0" aria-hidden />
            {t("tasks.viewLogsTitle")}
            <span className="sr-only">
              {t("tasks.viewLogsTargetSuffix", { id: task.id, name: taskName })}
            </span>
          </Link>
        </Button>
      );
    }
    return (
      <Button
        variant="ghost"
        size="icon"
        className={iconButtonClass}
        aria-label={t("tasks.viewLogsAriaLabel", { id: task.id, name: taskName })}
        title={t("tasks.viewLogsTitle")}
        asChild
      >
        <Link to={`/app/logs?task=${task.id}`}>
          <Terminal className="size-4" aria-hidden />
        </Link>
      </Button>
    );
  };

  const historyButton = (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      className={iconButtonClass}
      aria-label={t("tasks.viewHistoryAriaLabel", { id: task.id, name: taskName })}
      title={t("tasks.viewHistoryTitle")}
      onClick={(event) => onOpenHistory(task, event.currentTarget)}
    >
      <History className="size-4" aria-hidden />
    </Button>
  );

  const overflowMenu = showOverflow ? (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          ref={triggerRef}
          type="button"
          data-task-actions-trigger={task.id}
          variant="ghost"
          size="icon"
          className={iconButtonClass}
          aria-label={t("tasks.moreActionsAriaLabel", { name: taskName })}
          title={t("common.more")}
          disabled={isPending}
        >
          {pendingAction === "delete" || pendingAction === "pause" || pendingAction === "skip-next"
            || (pendingAction === "trigger" && showSecondaryRun)
            ? <Loader2 className="size-4 animate-spin" aria-hidden />
            : <MoreHorizontal className="size-4" aria-hidden />}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        {showSecondaryRun ? (
          <DropdownMenuItem
            disabled={isPending}
            className="flex-col items-start gap-0.5"
            aria-labelledby={`${scopeId}-run`}
            aria-describedby={`${scopeId}-run-scope`}
            onClick={() => void onTrigger(task.id)}
          >
            <span className="inline-flex items-center">
              <Play className="mr-2 size-4" aria-hidden />
              <span id={`${scopeId}-run`}>{t("tasks.runCurrentConfiguration")}</span>
            </span>
            <span id={`${scopeId}-run-scope`} className="pl-6 text-[11px] text-muted-foreground">{runScope}</span>
          </DropdownMenuItem>
        ) : null}
        {showRepairRecheck ? (
          <DropdownMenuItem
            disabled={isPending}
            onClick={() => onOpenDatabaseRepair?.(task, triggerRef.current)}
          >
            <DatabaseBackup className="mr-2 size-4" aria-hidden />
            {t("tasks.repairCheckIncomplete")}
          </DropdownMenuItem>
        ) : null}
        {showRepairDetails ? (
          <DropdownMenuItem
            disabled={isPending}
            onClick={() => onOpenDatabaseRepair?.(task, triggerRef.current)}
          >
            <DatabaseBackup className="mr-2 size-4" aria-hidden />
            {t("databaseRepair.action.details")}
          </DropdownMenuItem>
        ) : null}
        {files?.kind === "open" ? (
          <DropdownMenuItem asChild>
            <Link to={backupAssetsRecoveryPointHref(task.id, files.recoveryPointId)}>
              <FolderOpen className="mr-2 size-4" aria-hidden />
              {t("tasks.viewBackupFiles")}
            </Link>
          </DropdownMenuItem>
        ) : null}
        {files?.kind === "open" && files.canReconnect ? (
          <DropdownMenuItem
            disabled={isPending}
            onClick={() => onConnectTaskPreview(task, triggerRef.current, "reconnect")}
          >
            <FolderSearch className="mr-2 size-4" aria-hidden />
            {t("tasks.rescanBackupDirectory")}
          </DropdownMenuItem>
        ) : null}
        {files?.kind === "connect" ? (
          <DropdownMenuItem
            disabled={isPending}
            aria-disabled={files.disabled || undefined}
            className={files.disabled ? "flex-col items-start gap-0.5 opacity-50" : undefined}
            onSelect={(event) => {
              if (files.disabled) event.preventDefault();
              else onConnectTaskPreview(task, triggerRef.current, "view");
            }}
          >
            <span className="inline-flex items-center">
              <FolderOpen className="mr-2 size-4" aria-hidden />
              {t("tasks.viewBackupFiles")}
            </span>
            {files.disabled ? (
              <span className="pl-6 text-[11px] text-muted-foreground">
                {t("tasks.previewConnectDisabledActive")}
              </span>
            ) : null}
          </DropdownMenuItem>
        ) : null}

        {showRecoverAction ? (
          <DropdownMenuItem asChild>
            <Link
              to="/app/backups/recovery"
              state={{ [RECOVERY_BATCH_STATE_KEY]: [task.id] }}
            >
              <RotateCcw className="mr-2 size-4" aria-hidden />
              {t("backupAssets.batch.taskMenuRecover")}
            </Link>
          </DropdownMenuItem>
        ) : null}

        {canWriteTasks ? (
          <DropdownMenuItem
            disabled={isPending}
            onClick={() => onEdit(task, triggerRef.current)}
          >
            <Pencil className="mr-2 size-4" aria-hidden />
            {t("tasks.editAriaLabel")}
          </DropdownMenuItem>
        ) : null}

        {canWriteTasks && task.enabled !== false ? (
          <DropdownMenuItem
            disabled={isPending}
            onClick={() => void onPause(task.id, triggerRef.current)}
          >
            <Pause className="mr-2 size-4" aria-hidden />
            {task.cronSpec ? t("tasks.pauseScheduleAction") : t("tasks.pauseTaskAction")}
          </DropdownMenuItem>
        ) : null}

        {showRsyncVersioning ? (
          <DropdownMenuItem
            disabled={isPending}
            onClick={() => onManageRsyncVersioning(task, triggerRef.current)}
          >
            <GitBranch className="mr-2 size-4" aria-hidden />
            {t("tasks.versioningMenuAction")}
          </DropdownMenuItem>
        ) : null}

        {showRcloneVersioning ? (
          <DropdownMenuItem
            disabled={isPending}
            onClick={() => onManageRcloneVersioning(task, triggerRef.current)}
          >
            <Cloud className="mr-2 size-4" aria-hidden />
            {t("tasks.versioningMenuAction")}
          </DropdownMenuItem>
        ) : null}

        {versioningBlocked ? (
          <DropdownMenuItem
            aria-disabled
            aria-labelledby={`${scopeId}-versions`}
            aria-describedby={`${scopeId}-versions-reason`}
            className="flex-col items-start gap-0.5 text-muted-foreground"
            onSelect={(event) => event.preventDefault()}
          >
            <span className="inline-flex items-center">
              <GitBranch className="mr-2 size-4" aria-hidden />
              <span id={`${scopeId}-versions`}>{t("tasks.versioningMenuAction")}</span>
            </span>
            <span id={`${scopeId}-versions-reason`} className="pl-6 text-[11px] text-muted-foreground">
              {t(`tasks.versioningUnavailable.${versioningBlocked}`)}
            </span>
          </DropdownMenuItem>
        ) : null}

        {canWriteTasks ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem
              disabled={isPending}
              className="text-destructive focus:text-destructive"
              onClick={() => onDelete(task, triggerRef.current)}
            >
              <Trash2 className="mr-2 size-4" aria-hidden />
              {t("tasks.deleteAriaLabel")}
            </DropdownMenuItem>
          </>
        ) : null}
      </DropdownMenuContent>
    </DropdownMenu>
  ) : null;

  const actions = (
    <div
      className={cn(
        "flex items-center",
        layout === "row"
          ? "flex-nowrap justify-end gap-1 whitespace-nowrap"
          : "flex-wrap justify-between gap-2",
      )}
    >
      {emphasizeLogs && layout === "card" ? (
        <>
          <div className="flex flex-wrap items-center gap-1.5">
            {renderLogAction()}
            {renderPrimaryButton()}
          </div>
          <div className="ml-auto flex items-center gap-1">
            {historyButton}
            {overflowMenu}
          </div>
        </>
      ) : (
        <>
          <div className="flex items-center gap-1">
            {!emphasizeLogs ? renderLogAction() : null}
            {historyButton}
          </div>

          <div className={cn("flex items-center gap-1", layout === "card" && "flex-wrap justify-end")}>
            {emphasizeLogs ? renderLogAction() : null}
            {renderPrimaryButton()}
            {overflowMenu}
          </div>
        </>
      )}
    </div>
  );

  if (!showRetryScope) return actions;
  return (
    <>
      {actions}
      <p
        id={scopeId}
        className={cn(
          "mt-2 break-words text-xs text-muted-foreground",
          layout === "row" && "ml-auto max-w-[15rem] whitespace-normal text-left",
        )}
      >
        {runScope}
      </p>
    </>
  );
}
