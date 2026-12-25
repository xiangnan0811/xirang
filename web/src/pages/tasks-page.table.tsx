import React from "react";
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

export const TasksTable = React.memo(function TasksTable({
  loading,
  requestFailed,
  tasks,
  visibleTasks,
  pendingByTaskId,
  chainTasks,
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
  const columnCount = canWriteTasks ? 7 : 6;

  return (
    <div
      role="region"
      // Keyboard focus enables native horizontal scrolling.
      // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
      tabIndex={0}
      aria-label={t("tasks.tableRegionAriaLabel")}
      className="hidden overflow-x-auto rounded-lg border border-border bg-card md:block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
    >
      <table className="w-full min-w-[880px] text-left text-sm">
        <thead>
          <tr className="border-b border-border bg-muted/35 text-mini uppercase tracking-wide text-muted-foreground">
            {canWriteTasks ? (
              <th scope="col" className="w-10 px-2.5 py-2.5">
                <input
                  type="checkbox"
                  className="size-4 accent-primary rounded-sm"
                  checked={allVisibleSelected}
                  disabled={!visibleTasks.length}
                  onChange={(e) => toggleSelectAllVisible(e.target.checked)}
                  aria-label={t("tasks.selectAllVisible")}
                />
              </th>
            ) : null}
            <th scope="col" className="min-w-[165px] px-3 py-2.5">{t("tasks.columnTask")}</th>
            <th scope="col" className="min-w-[88px] whitespace-nowrap px-3 py-2.5">{t("tasks.columnNode")}</th>
            <th scope="col" className="min-w-[120px] px-3 py-2.5">{t("tasks.columnStatus")}</th>
            <th scope="col" className="min-w-[195px] px-3 py-2.5">{t("tasks.columnSchedule")}</th>
            <th scope="col" className="min-w-[195px] px-3 py-2.5">{t("tasks.columnLatestRun")}</th>
            <th scope="col" className="w-[1%] whitespace-nowrap px-3 py-2.5 text-right">{t("tasks.columnActions")}</th>
          </tr>
        </thead>
        <tbody>
          {visibleTasks.length ? (
            visibleTasks.map((task) => {
              const taskTitle = task.name || task.policyName;
              const lastError = redisBackupError(task.lastError, t);
              const status = getTaskStatusMeta(task.status);
              const primaryStatusLabel = task.status === "warning"
                ? t("tasks.statusCompletedWithWarnings")
                : status.label;
              const showDistinctVerifyBadge = Boolean(
                task.verifyStatus
                && task.verifyStatus !== "none"
                && !(task.status === "warning" && task.verifyStatus === "warning"),
              );
              const isParent = chainParentMap.has(task.id);
              const isExpanded = !collapsedChains.has(task.id);
              const isIndentedChild = Boolean(task.dependsOnTaskId && pageTaskIdSet.has(task.dependsOnTaskId));
              const activelyRunning = isTaskActivelyRunning(task);
              const startedDisplay = task.startedAt && task.startedAt !== "-" ? task.startedAt : "—";
              const hasStarted = startedDisplay !== "—";

              return (
                <tr
                  key={task.id}
                  data-selected={selectedTaskSet.has(task.id) ? "true" : undefined}
                  className={cn(
                    "border-b border-border transition-colors duration-200 ease-out hover:bg-muted/40 data-[selected=true]:bg-primary/5",
                    task.enabled === false && "bg-muted/20",
                    isIndentedChild && "bg-muted/20",
                  )}
                >
                  {canWriteTasks ? (
                    <td className="w-10 px-2.5 py-2.5 align-top">
                      <input
                        type="checkbox"
                        className="mt-1 size-4 accent-primary rounded-sm"
                        checked={selectedTaskSet.has(task.id)}
                        onChange={(e) => toggleTaskSelection(task.id, e.target.checked)}
                        aria-label={t("tasks.selectTaskAriaLabel", { name: taskTitle })}
                      />
                    </td>
                  ) : null}

                  <td className="min-w-[165px] px-3 py-2.5 align-top">
                    <div className={cn("flex items-start gap-1.5", isIndentedChild && "pl-6")}>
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
                        <button
                          type="button"
                          onClick={(event) => onViewHistory(task, event.currentTarget)}
                          className="rounded-sm text-left font-medium text-foreground hover:text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                        >
                          {taskTitle}
                        </button>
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
                  </td>

                  <td className="min-w-[88px] whitespace-nowrap px-3 py-2.5 align-top text-muted-foreground">
                    {task.nodeName}
                  </td>

                  <td className="min-w-[120px] px-3 py-2.5 align-top">
                    <div className="flex flex-wrap items-center gap-1">
                      <Badge tone={task.status === "warning" ? "warning" : status.variant} className="whitespace-nowrap shrink-0">
                        {primaryStatusLabel}
                      </Badge>
                      {showDistinctVerifyBadge ? (
                        <Badge
                          tone={task.verifyStatus === "passed" ? "success" : "warning"}
                          className="text-micro whitespace-nowrap shrink-0"
                        >
                          {task.verifyStatus === "passed"
                            ? t("tasks.verifyPassed")
                            : task.verifyStatus === "warning"
                              ? t("tasks.verifyWarning")
                              : t("tasks.verifyFailed")}
                        </Badge>
                      ) : null}
                      {task.enabled === false ? (
                        <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0">
                          {t("tasks.paused")}
                        </Badge>
                      ) : null}
                      {task.skipNext ? (
                        <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0">
                          {t("tasks.skipNextBadge")}
                        </Badge>
                      ) : null}
                      {task.executorType === "rclone" && task.rclonePublication ? (
                        <Badge
                          tone={rclonePublicationStateTone(task.rclonePublication.state)}
                          className="text-micro whitespace-nowrap shrink-0"
                          title={t(`rcloneVersioning.reason.${task.rclonePublication.reasonCode}`)}
                        >
                          {t(`rcloneVersioning.state.${task.rclonePublication.state}`)}
                        </Badge>
                      ) : null}
                      {needsComposedSetup(task) ? (
                        <Badge tone="warning" className="text-micro whitespace-nowrap shrink-0">
                          {t("composedSources.setup.requiredBadge")}
                        </Badge>
                      ) : null}
                    </div>
                    {lastError ? (
                      <p
                        className="mt-1 max-w-[220px] truncate text-xs text-destructive"
                        title={lastError}
                      >
                        {lastError}
                      </p>
                    ) : null}
                  </td>

                  <td className="min-w-[195px] px-3 py-2.5 align-top">
                    {task.cronSpec ? (
                      <div className="space-y-0.5 text-xs text-muted-foreground">
                        <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0">
                          {t("tasks.typeCron")}
                        </Badge>
                        <p className="break-all font-mono text-foreground/90">{task.cronSpec}</p>
                        <p className="break-words">{cronToNatural(task.cronSpec)}</p>
                        <p className="break-words">{t(cronTimezoneNoteKey(task.cronSpec))}</p>
                        <p className="whitespace-nowrap tabular-nums">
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
                        </p>
                      </div>
                    ) : (
                      <Badge tone="neutral" className="text-micro whitespace-nowrap shrink-0">
                        {t("tasks.typeManual")}
                      </Badge>
                    )}
                  </td>

                  <td className="min-w-[195px] px-3 py-2.5 align-top text-xs tabular-nums text-muted-foreground">
                    <div className="space-y-1">
                      {task.hasActiveRun ? (
                        <div className="space-y-1">
                          {task.activeProgress !== undefined ? (
                            <>
                              <div className="flex items-center justify-between">
                                <span>{t("tasks.columnProgress")}</span>
                                <span>{task.activeProgress}%</span>
                              </div>
                              <div
                                className="h-1.5 w-full overflow-hidden rounded-full bg-muted"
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
                                    "h-1.5 rounded-full transition-[width]",
                                    task.status === "retrying" ? "bg-warning" : "bg-info",
                                  )}
                                  style={{ width: `${task.activeProgress}%` }}
                                />
                              </div>
                            </>
                          ) : (
                            <div
                              className="h-1.5 w-full overflow-hidden rounded-full bg-muted"
                              role="progressbar"
                              aria-label={t("tasks.progressIndeterminateAriaLabel", { name: taskTitle })}
                            >
                              <div className="h-1.5 w-1/2 animate-pulse rounded-full bg-info" />
                            </div>
                          )}
                        </div>
                      ) : null}
                      <p className="whitespace-nowrap tabular-nums">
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
                      <TaskLatestCompletion
                        lastFinishedAt={task.lastFinishedAt}
                        lastFinishedAtIso={task.lastFinishedAtIso}
                        lastDurationMs={task.lastDurationMs}
                        startedAt={task.startedAt}
                        hasActiveRun={task.hasActiveRun}
                      />
                    </div>
                  </td>

                  <td className="w-[1%] whitespace-nowrap px-3 py-2.5 text-right align-top">
                    <TaskActionsMenu
                      layout="row"
                      task={task}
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
                  </td>
                </tr>
              );
            })
          ) : !loading && !requestFailed ? (
            <tr>
              <td colSpan={columnCount} className="px-3 py-6">
                <FilteredEmptyState
                  className="py-8"
                  title={t("tasks.emptyTitle")}
                  description={t("tasks.emptyDesc")}
                  onReset={resetFilters}
                  onCreate={canWriteTasks ? (event) => setCreateDialogOpen(true, event.currentTarget) : undefined}
                  createLabel={t("tasks.emptyCreateLabel")}
                  createIcon={Plus}
                />
              </td>
            </tr>
          ) : null}
        </tbody>
      </table>
    </div>
  );
});
