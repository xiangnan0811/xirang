import React from "react";
import { useTranslation } from "react-i18next";
import { ChevronDown, ChevronRight, Plus } from "lucide-react";
import { FilteredEmptyState } from "@/components/ui/filtered-empty-state";
import { TaskBackupFilesImpact } from "@/features/backup-assets/task-backup-files-impact";
import { cn } from "@/lib/utils";
import { TaskActionsMenu } from "@/pages/tasks-page.actions-menu";
import { backupRisk } from "@/pages/tasks-page.utils";
import { TaskLinkBackupAction } from "@/pages/tasks-page.link-backup";
import {
  TaskActiveProgress,
  TaskIdentity,
  TaskLatestRun,
  TaskScheduleSummary,
  TaskStatusNote,
  TaskStatusSummary,
} from "@/pages/tasks-page.summary";
import type { TasksViewProps } from "@/pages/tasks-page.utils";
import {
  buildChainParentMap,
  currentTaskStatus,
  isTaskPausedStat,
  linkedWriteRefusal,
  taskExecutorLabelKey,
} from "@/pages/tasks-page.utils";

export const TasksTable = React.memo(function TasksTable({
  loading,
  requestFailed,
  inventoryEmpty = false,
  tasks,
  visibleTasks,
  pendingByTaskId,
  followers,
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
  canRecover = false,
  onConnectTaskPreview,
  canManageRsyncVersioning,
  onManageRsyncVersioning,
  canManageRcloneVersioning,
  onManageRcloneVersioning,
  canManageComposedSetup,
  onSetupComposedSources,
  databaseRepairs,
  accessLinks,
  assetIssues,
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
  const columnCount = canWriteTasks ? 6 : 5;

  return (
    <div
      role="region"
      // Keyboard focus enables native horizontal scrolling.
      // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
      tabIndex={0}
      aria-label={t("tasks.tableRegionAriaLabel")}
      className="tasks-table-region hidden overflow-x-auto rounded-lg border border-border bg-card md:block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
    >
      <table className="w-full border-separate border-spacing-0 text-left text-sm [&_td]:border-b [&_td]:border-border [&_th]:border-b [&_th]:border-border">
        <thead>
          <tr className="bg-secondary text-mini uppercase tracking-wide text-muted-foreground">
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
            <th scope="col" className="min-w-[160px] px-2.5 py-2.5">{t("tasks.columnTask")}</th>
            <th scope="col" className="min-w-[150px] px-2.5 py-2.5">{t("tasks.columnStatus")}</th>
            <th scope="col" className="min-w-[150px] px-2.5 py-2.5">{t("tasks.columnSchedule")}</th>
            <th scope="col" className="min-w-[150px] px-2.5 py-2.5">{t("tasks.columnLatestRun")}</th>
            <th scope="col" className="sticky right-0 z-10 w-[1%] whitespace-nowrap border-l border-border bg-secondary px-2.5 py-2.5 text-right">{t("tasks.columnActions")}</th>
          </tr>
        </thead>
        <tbody>
          {visibleTasks.length ? (
            visibleTasks.map((task) => {
              const taskTitle = task.name || task.policyName;
              const isParent = chainParentMap.has(task.id);
              const isExpanded = !collapsedChains.has(task.id);
              const isIndentedChild = Boolean(task.dependsOnTaskId && pageTaskIdSet.has(task.dependsOnTaskId));
              const databaseRepair = databaseRepairs?.get(task.id);

              return (
                <tr
                  key={task.id}
                  data-selected={selectedTaskSet.has(task.id) ? "true" : undefined}
                  data-muted={isTaskPausedStat(task) || isIndentedChild ? "true" : undefined}
                  data-failed={currentTaskStatus(task) === "failed" && !linkedWriteRefusal(task) ? "true" : undefined}
                  className="tasks-table-row"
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

                  <td className="min-w-[160px] px-2.5 py-2.5 align-top">
                    <div className={cn("flex items-start gap-1.5", isIndentedChild && "pl-6")}>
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
                        <p className="break-words font-medium text-foreground">{taskTitle}</p>
                        <TaskIdentity
                          task={task}
                          title={taskTitle}
                          executorLabel={t(taskExecutorLabelKey(task.executorType))}
                          nodeLabel={task.nodeName}
                        />
                      </div>
                    </div>
                  </td>

                  <td className="min-w-[150px] max-w-[240px] space-y-1 px-2.5 py-2.5 align-top">
                    <TaskStatusSummary task={task} databaseRepair={databaseRepair} />
                    <TaskStatusNote task={task} />
                    {accessLinks?.(task)}
                    <TaskBackupFilesImpact codes={assetIssues?.get(task.id)} />
                    <TaskLinkBackupAction
                      className="pt-1"
                      task={task}
                      codes={assetIssues?.get(task.id)}
                      canConnectTaskPreview={canConnectTaskPreview}
                      disabled={Boolean(pendingByTaskId[task.id])}
                      onLink={(target, opener) => onConnectTaskPreview(target, opener, "link")}
                    />
                  </td>

                  <td className="min-w-[150px] px-2.5 py-2.5 align-top">
                    <TaskScheduleSummary task={task} databaseRepair={databaseRepair} />
                  </td>

                  <td className="min-w-[150px] space-y-1 px-2.5 py-2.5 align-top">
                    <TaskActiveProgress task={task} name={taskTitle} />
                    <TaskLatestRun task={task} databaseRepair={databaseRepair} />
                  </td>

                  <td className="tasks-table-sticky-cell sticky right-0 w-[1%] whitespace-nowrap border-l border-border px-2.5 py-2.5 text-right align-top">
                    <TaskActionsMenu
                      reviewStorage={backupRisk(assetIssues?.get(task.id)) === "mismatch"}
                      layout="row"
                      task={task}
                      pendingAction={pendingByTaskId[task.id]}
                      followers={followers?.get(task.id)}
                      canWriteTasks={canWriteTasks}
                      canTriggerTasks={canTriggerTasks}
                      canConnectTaskPreview={canConnectTaskPreview}
                      canBrowseBackupData={canBrowseBackupData}
                      canRecover={canRecover}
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
                  </td>
                </tr>
              );
            })
          ) : !loading && !requestFailed ? (
            <tr>
              <td colSpan={columnCount} className="px-3 py-6">
                {inventoryEmpty ? (
                  <FilteredEmptyState
                    className="py-8"
                    title={t("tasks.inventoryEmptyTitle")}
                    description={t("tasks.inventoryEmptyDesc")}
                    onCreate={canWriteTasks ? (event) => setCreateDialogOpen(true, event.currentTarget) : undefined}
                    createLabel={t("tasks.emptyCreateLabel")}
                    createIcon={Plus}
                  />
                ) : (
                  <FilteredEmptyState
                    className="py-8"
                    title={t("tasks.noMatches")}
                    description={t("tasks.emptyDesc")}
                    onReset={resetFilters}
                    onCreate={canWriteTasks ? (event) => setCreateDialogOpen(true, event.currentTarget) : undefined}
                    createLabel={t("tasks.emptyCreateLabel")}
                    createIcon={Plus}
                  />
                )}
              </td>
            </tr>
          ) : null}
        </tbody>
      </table>
    </div>
  );
});
