import React, { useId } from "react";
import { useTranslation } from "react-i18next";
import { redisBackupError } from "@/lib/redis-backup-error";
import { ChevronDown, ChevronRight, Plus } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { FilteredEmptyState } from "@/components/ui/filtered-empty-state";
import { getTaskStatusMeta } from "@/lib/status";
import { cronTimezoneNoteKey, cronToNatural } from "@/lib/cron-utils";
import { cn } from "@/lib/utils";
import { TaskActionsMenu } from "@/pages/tasks-page.actions-menu";
import { needsComposedSetup } from "@/pages/tasks-page.actions-menu.utils";
import { TaskLatestCompletion } from "@/pages/tasks-page.timing";
import type { TasksViewProps } from "@/pages/tasks-page.utils";
import {
  buildChainParentMap,
  isTaskActivelyRunning,
  rclonePublicationStateTone,
  taskExecutorLabelKey,
} from "@/pages/tasks-page.utils";
import type { DatabaseRepairLookup } from "@/hooks/use-database-repair-previews";
import type { TaskRecord } from "@/types/domain";

type TaskCardProps = {
  task: TaskRecord;
  checked: boolean;
  isParent: boolean;
  isExpanded: boolean;
  isIndentedChild: boolean;
  pendingAction?: TasksViewProps["pendingByTaskId"][number];
  canWriteTasks: boolean;
  canTriggerTasks: boolean;
  canConnectTaskPreview: boolean;
  canBrowseBackupData: boolean;
  canManageRsyncVersioning: boolean;
  canManageRcloneVersioning: boolean;
  canManageComposedSetup?: boolean;
  databaseRepair?: DatabaseRepairLookup;
  canManageDatabaseRepair?: boolean;
  onOpenDatabaseRepair?: TasksViewProps["onOpenDatabaseRepair"];
  toggleTaskSelection: (id: number, checked: boolean) => void;
  onToggleChain: (parentTaskId: number) => void;
  onViewHistory: TasksViewProps["onViewHistory"];
  handleTrigger: TasksViewProps["handleTrigger"];
  handleCancel: TasksViewProps["handleCancel"];
  handleRetry: TasksViewProps["handleRetry"];
  handleResume: TasksViewProps["handleResume"];
  onEdit: TasksViewProps["onEdit"];
  handlePause: TasksViewProps["handlePause"];
  onConnectTaskPreview: TasksViewProps["onConnectTaskPreview"];
  onManageRsyncVersioning: TasksViewProps["onManageRsyncVersioning"];
  onManageRcloneVersioning: TasksViewProps["onManageRcloneVersioning"];
  onSetupComposedSources?: TasksViewProps["onSetupComposedSources"];
  handleDelete: TasksViewProps["handleDelete"];
};

const TaskCard = React.memo(function TaskCard({
  task,
  checked,
  isParent,
  isExpanded,
  isIndentedChild,
  pendingAction,
  canWriteTasks,
  canTriggerTasks,
  canConnectTaskPreview,
  canBrowseBackupData,
  canManageRsyncVersioning,
  canManageRcloneVersioning,
  canManageComposedSetup,
  databaseRepair,
  canManageDatabaseRepair,
  onOpenDatabaseRepair,
  toggleTaskSelection,
  onToggleChain,
  onViewHistory,
  handleTrigger,
  handleCancel,
  handleRetry,
  handleResume,
  onEdit,
  handlePause,
  onConnectTaskPreview,
  onManageRsyncVersioning,
  onManageRcloneVersioning,
  onSetupComposedSources,
  handleDelete,
}: TaskCardProps) {
  const { t } = useTranslation();
  const headingId = useId();
  const lastError = redisBackupError(task.lastError, t);
  const taskTitle = task.name || task.policyName;
  const status = getTaskStatusMeta(task.status);
  const primaryStatusLabel = task.status === "warning"
    ? t("tasks.statusCompletedWithWarnings")
    : status.label;
  const showDistinctVerifyBadge = Boolean(
    task.verifyStatus
    && task.verifyStatus !== "none"
    && !(task.status === "warning" && task.verifyStatus === "warning"),
  );
  const activelyRunning = isTaskActivelyRunning(task);
  const startedDisplay = task.startedAt && task.startedAt !== "-" ? task.startedAt : "—";
  const hasStarted = startedDisplay !== "—";

  return (
    <article
      aria-labelledby={headingId}
      className={cn(
        "flex h-full flex-col gap-3 rounded-lg border border-border bg-card p-4 shadow-sm transition-colors hover:bg-accent/40",
        task.status === "failed" && "border-destructive/35 bg-destructive/5",
        activelyRunning && "border-info/35 bg-info/5",
        task.status === "warning" && "border-warning/35 bg-warning/5",
        checked && "border-primary/45 ring-1 ring-primary/40",
        task.enabled === false && "border-dashed bg-muted/25",
        isIndentedChild && "border-l-4 border-l-primary/40",
      )}
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="flex min-w-0 items-start gap-2">
          {canWriteTasks ? (
            <input
              type="checkbox"
              className="mt-1 size-4 shrink-0 accent-primary rounded-sm"
              checked={checked}
              onChange={(e) => toggleTaskSelection(task.id, e.target.checked)}
              aria-label={t("tasks.selectTaskAriaLabel", { name: taskTitle })}
            />
          ) : null}
          {activelyRunning ? (
            <span
              className="pulse-online mt-1.5 size-2 shrink-0 rounded-full"
              aria-hidden="true"
            />
          ) : null}
          {isParent ? (
            <button
              type="button"
              className="mt-0.5 shrink-0 rounded-sm text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              onClick={() => onToggleChain(task.id)}
              aria-expanded={isExpanded}
              aria-label={isExpanded ? t("tasks.collapseChain") : t("tasks.expandChain")}
            >
              {isExpanded ? (
                <ChevronDown className="size-3.5" aria-hidden />
              ) : (
                <ChevronRight className="size-3.5" aria-hidden />
              )}
            </button>
          ) : null}
          <div className="min-w-0">
            <h2 id={headingId} className="text-sm font-medium leading-snug">
              <button
                type="button"
                onClick={(event) => onViewHistory(task, event.currentTarget)}
                className="rounded-sm text-left font-medium text-foreground hover:text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                {taskTitle}
              </button>
            </h2>
            <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              <span className="tabular-nums">{t("tasks.taskIdShort", { id: task.id })}</span>
              <span>·</span>
              <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
                {t(taskExecutorLabelKey(task.executorType))}
              </Badge>
              {task.policyName && task.policyName !== taskTitle ? (
                <span className="flex min-w-0 items-center gap-1.5">
                  <span aria-hidden="true">·</span>
                  <span className="truncate max-w-[160px]" title={task.policyName}>
                    {task.policyName}
                  </span>
                </span>
              ) : null}
              {task.dependsOnTaskId ? (
                <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
                  {t("tasks.dependsOnBadge", { id: task.dependsOnTaskId })}
                </Badge>
              ) : null}
            </div>
          </div>
        </div>

        <div className="flex flex-wrap items-center justify-end gap-1.5">
          <Badge tone={task.status === "warning" ? "warning" : status.variant} className="whitespace-nowrap shrink-0">
            {primaryStatusLabel}
          </Badge>
          {showDistinctVerifyBadge ? (
            <Badge
              tone={task.verifyStatus === "passed" ? "success" : "warning"}
              className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0"
            >
              {task.verifyStatus === "passed"
                ? t("tasks.verifyPassed")
                : task.verifyStatus === "warning"
                  ? t("tasks.verifyWarning")
                  : t("tasks.verifyFailed")}
            </Badge>
          ) : null}
          {task.enabled === false ? (
            <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
              {t("tasks.paused")}
            </Badge>
          ) : null}
          {task.skipNext ? (
            <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
              {t("tasks.skipNextBadge")}
            </Badge>
          ) : null}
          {task.executorType === "rclone" && task.rclonePublication ? (
            <Badge
              tone={rclonePublicationStateTone(task.rclonePublication.state)}
              className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0"
              title={t(`rcloneVersioning.reason.${task.rclonePublication.reasonCode}`)}
            >
              {t(`rcloneVersioning.state.${task.rclonePublication.state}`)}
            </Badge>
          ) : null}
          {needsComposedSetup(task) ? (
            <Badge tone="warning" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
              {t("composedSources.setup.requiredBadge")}
            </Badge>
          ) : null}
        </div>
      </div>

      <div className="grid grid-cols-2 gap-x-3 gap-y-1.5 text-xs text-muted-foreground">
        <p className="truncate" title={task.nodeName}>
          {t("tasks.nodeLabel", { name: task.nodeName })}
        </p>
        {task.cronSpec ? <p className="tabular-nums">
          {task.enabled === false ? (
            t("tasks.nextRunAtLabel", { time: t("tasks.paused") })
          ) : task.nextRunAt ? (
            <>
              {t("tasks.nextRunPrefix")}
              <time
                dateTime={task.nextRunAtIso}
                title={task.nextRunAtIso ?? task.nextRunAt}
              >
                {task.nextRunAt}
              </time>
            </>
          ) : (
            t("tasks.nextRunAtLabel", { time: "—" })
          )}
        </p> : null}
        <p className="tabular-nums">
          {hasStarted && task.lastRunAtIso ? (
            <>
              {t("tasks.startedAtLabel", { time: "" })}
              <time dateTime={task.lastRunAtIso} title={task.lastRunAtIso}>
                {startedDisplay}
              </time>
            </>
          ) : (
            t("tasks.startedAtLabel", { time: startedDisplay })
          )}
        </p>
        <div className="col-span-2 space-y-0.5">
          <TaskLatestCompletion
            lastFinishedAt={task.lastFinishedAt}
            lastFinishedAtIso={task.lastFinishedAtIso}
            lastDurationMs={task.lastDurationMs}
            startedAt={task.startedAt}
            hasActiveRun={task.hasActiveRun}
          />
        </div>
      </div>

      {task.cronSpec ? (
        <div className="space-y-0.5 rounded-md bg-muted/40 px-2.5 py-2 text-xs text-muted-foreground">
          <div className="flex items-center gap-1.5">
            <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
              {t("tasks.typeCron")}
            </Badge>
            <span className="break-all font-mono text-foreground/90">{task.cronSpec}</span>
          </div>
          <p className="break-words">{cronToNatural(task.cronSpec)}</p>
          <p className="break-words">{t(cronTimezoneNoteKey(task.cronSpec))}</p>
        </div>
      ) : (
        <div>
          <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0 px-1.5 py-0">
            {t("tasks.typeManual")}
          </Badge>
        </div>
      )}

      {task.hasActiveRun ? (
        <div className="space-y-1">
          {task.activeProgress !== undefined ? (
            <>
              <div className="flex items-center justify-between text-xs tabular-nums text-muted-foreground">
                <span>{t("tasks.columnProgress")}</span>
                <span>{task.activeProgress}%</span>
              </div>
              <div
                className="h-2 overflow-hidden rounded-full bg-muted"
                role="progressbar"
                aria-valuenow={task.activeProgress}
                aria-valuemin={0}
                aria-valuemax={100}
                aria-label={t("tasks.progressAriaLabel", {
                  name: taskTitle,
                  progress: task.activeProgress,
                })}
              >
                <div
                  className={cn(
                    "h-2 rounded-full transition-[width]",
                    task.status === "retrying" ? "bg-warning" : "bg-info",
                  )}
                  style={{ width: `${task.activeProgress}%` }}
                />
              </div>
            </>
          ) : (
            <div
              className="h-2 overflow-hidden rounded-full bg-muted"
              role="progressbar"
              aria-label={t("tasks.progressIndeterminateAriaLabel", { name: taskTitle })}
            >
              <div className="h-2 w-1/2 animate-pulse rounded-full bg-info" />
            </div>
          )}
        </div>
      ) : null}

      {lastError ? (
        <p className="truncate text-xs text-destructive" title={lastError}>
          {t("tasks.errorLabel", { error: lastError })}
        </p>
      ) : null}

      <div className="mt-auto border-t border-border/50 pt-3">
        <TaskActionsMenu
          layout="card"
          task={task}
          pendingAction={pendingAction}
          canWriteTasks={canWriteTasks}
          canTriggerTasks={canTriggerTasks}
          canConnectTaskPreview={canConnectTaskPreview}
          canBrowseBackupData={canBrowseBackupData}
          canManageRsyncVersioning={canManageRsyncVersioning}
          canManageRcloneVersioning={canManageRcloneVersioning}
          canManageComposedSetup={canManageComposedSetup}
          databaseRepair={databaseRepair}
          canManageDatabaseRepair={canManageDatabaseRepair}
          onOpenDatabaseRepair={onOpenDatabaseRepair}
          onOpenHistory={onViewHistory}
          onTrigger={handleTrigger}
          onCancel={handleCancel}
          onRetry={handleRetry}
          onResume={handleResume}
          onEdit={onEdit}
          onPause={handlePause}
          onConnectTaskPreview={onConnectTaskPreview}
          onManageRsyncVersioning={onManageRsyncVersioning}
          onManageRcloneVersioning={onManageRcloneVersioning}
          onSetupComposedSources={onSetupComposedSources}
          onDelete={handleDelete}
        />
      </div>
    </article>
  );
});

export const TasksGrid = React.memo(function TasksGrid({
  loading,
  requestFailed,
  tasks,
  visibleTasks,
  chainTasks,
  pendingByTaskId,
  resetFilters,
  setCreateDialogOpen,
  handleRetry,
  handleCancel,
  handleDelete,
  handleTrigger,
  handlePause,
  handleResume,
  onEdit,
  onViewHistory,
  canConnectTaskPreview,
  canBrowseBackupData,
  onConnectTaskPreview,
  canManageRsyncVersioning,
  onManageRsyncVersioning,
  canManageRcloneVersioning,
  onManageRcloneVersioning,
  canManageComposedSetup,
  onSetupComposedSources,
  databaseRepairs,
  canManageDatabaseRepair,
  onOpenDatabaseRepair,
  canWriteTasks,
  canTriggerTasks,
  selectedTaskSet,
  allVisibleSelected,
  toggleTaskSelection,
  toggleSelectAllVisible,
  collapsedChains,
  onToggleChain,
}: TasksViewProps) {
  const { t } = useTranslation();
  const chainParentMap = buildChainParentMap(chainTasks ?? tasks);
  const pageTaskIdSet = new Set(tasks.map((task) => task.id));

  return (
    <div className="space-y-3">
      {canWriteTasks && !loading && !requestFailed && visibleTasks.length > 0 ? (
        <div className="flex items-center justify-between gap-2 rounded-lg border border-border bg-secondary/50 px-3 py-2 text-xs text-muted-foreground">
          <label className="inline-flex cursor-pointer items-center gap-2">
            <input
              type="checkbox"
              aria-label={t("tasks.selectAllVisible")}
              className="size-4 accent-primary rounded-sm"
              checked={allVisibleSelected}
              disabled={!visibleTasks.length}
              onChange={(event) => toggleSelectAllVisible(event.target.checked)}
            />
            <span>{t("tasks.selectAllVisible")}</span>
          </label>
          <span className="tabular-nums">
            {t("tasks.visibleCountLabel", { count: visibleTasks.length })}
          </span>
        </div>
      ) : null}

      <div className="grid gap-3 md:grid-cols-2 2xl:grid-cols-3">
        {visibleTasks.map((task) => (
          <TaskCard
            key={task.id}
            task={task}
            checked={selectedTaskSet.has(task.id)}
            isParent={chainParentMap.has(task.id)}
            isExpanded={!collapsedChains.has(task.id)}
            isIndentedChild={Boolean(task.dependsOnTaskId && pageTaskIdSet.has(task.dependsOnTaskId))}
            pendingAction={pendingByTaskId[task.id]}
            canWriteTasks={canWriteTasks}
            canTriggerTasks={canTriggerTasks}
            canConnectTaskPreview={canConnectTaskPreview}
            canBrowseBackupData={canBrowseBackupData}
            canManageRsyncVersioning={canManageRsyncVersioning}
            canManageRcloneVersioning={canManageRcloneVersioning}
            canManageComposedSetup={canManageComposedSetup}
            databaseRepair={databaseRepairs?.get(task.id)}
            canManageDatabaseRepair={canManageDatabaseRepair}
            onOpenDatabaseRepair={onOpenDatabaseRepair}
            toggleTaskSelection={toggleTaskSelection}
            onToggleChain={onToggleChain}
            onViewHistory={onViewHistory}
            handleTrigger={handleTrigger}
            handleCancel={handleCancel}
            handleRetry={handleRetry}
            handleResume={handleResume}
            onEdit={onEdit}
            handlePause={handlePause}
            onConnectTaskPreview={onConnectTaskPreview}
            onManageRsyncVersioning={onManageRsyncVersioning}
            onManageRcloneVersioning={onManageRcloneVersioning}
            onSetupComposedSources={onSetupComposedSources}
            handleDelete={handleDelete}
          />
        ))}
        {!loading && !requestFailed && !visibleTasks.length ? (
          <FilteredEmptyState
            className="md:col-span-2 2xl:col-span-3"
            title={t("tasks.emptyTitle")}
            description={t("tasks.emptyDesc")}
            onReset={resetFilters}
            onCreate={canWriteTasks ? (event) => setCreateDialogOpen(true, event.currentTarget) : undefined}
            createLabel={t("tasks.emptyCreateLabel")}
            createIcon={Plus}
          />
        ) : null}
      </div>
    </div>
  );
});
