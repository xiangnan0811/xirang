import React, { useId } from "react";
import { useTranslation } from "react-i18next";
import { ChevronDown, ChevronRight, Plus } from "lucide-react";
import { FilteredEmptyState } from "@/components/ui/filtered-empty-state";
import { TaskBackupFilesImpact } from "@/features/backup-assets/task-backup-files-impact";
import type { BackupGaIssueCode } from "@/lib/api/backup-ga-api";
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
  isTaskActivelyRunning,
  isTaskPausedStat,
  linkedWriteRefusal,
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
  followers?: readonly string[];
  canWriteTasks: boolean;
  canTriggerTasks: boolean;
  canConnectTaskPreview: boolean;
  canBrowseBackupData: boolean;
  canRecover?: boolean;
  canManageRsyncVersioning: boolean;
  canManageRcloneVersioning: boolean;
  canManageComposedSetup?: boolean;
  databaseRepair?: DatabaseRepairLookup;
  assetIssues?: readonly BackupGaIssueCode[];
  accessLinks?: TasksViewProps["accessLinks"];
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
  followers,
  canWriteTasks,
  canTriggerTasks,
  canConnectTaskPreview,
  canBrowseBackupData,
  canRecover = false,
  canManageRsyncVersioning,
  canManageRcloneVersioning,
  canManageComposedSetup,
  databaseRepair,
  assetIssues,
  accessLinks,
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
  const taskTitle = task.name || task.policyName;
  const status = currentTaskStatus(task);
  const activelyRunning = isTaskActivelyRunning(task);

  return (
    <article
      aria-labelledby={headingId}
      className={cn(
        "flex h-full flex-col gap-3 rounded-lg border border-border bg-card p-4 shadow-sm transition-colors hover:bg-accent/40",
        status === "failed" && !linkedWriteRefusal(task) && "border-destructive/35 bg-destructive/5",
        status === "warning" && "border-warning/35 bg-warning/5",
        activelyRunning && "border-info/35 bg-info/5",
        checked && "border-primary/45 ring-1 ring-primary/40",
        isTaskPausedStat(task) && "border-dashed bg-muted/25",
        isIndentedChild && "border-l-4 border-l-primary/40",
      )}
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="flex min-w-0 items-start gap-2">
          {canWriteTasks ? (
            <input
              type="checkbox"
              className="mt-0.5 size-4 shrink-0 accent-primary rounded-sm"
              checked={checked}
              onChange={(e) => toggleTaskSelection(task.id, e.target.checked)}
              aria-label={t("tasks.selectTaskAriaLabel", { name: taskTitle })}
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
            <h2 id={headingId} className="break-words text-sm font-medium leading-snug text-foreground">
              {taskTitle}
            </h2>
            <TaskIdentity
              task={task}
              title={taskTitle}
              executorLabel={t(taskExecutorLabelKey(task.executorType))}
              nodeLabel={t("tasks.nodeLabel", { name: task.nodeName })}
            />
          </div>
        </div>
        <TaskStatusSummary task={task} databaseRepair={databaseRepair} />
      </div>

      <TaskStatusNote task={task} />
      {accessLinks?.(task)}
      <TaskBackupFilesImpact codes={assetIssues} />
      <TaskLinkBackupAction
        className="-mt-1"
        task={task}
        codes={assetIssues}
        canConnectTaskPreview={canConnectTaskPreview}
        disabled={Boolean(pendingAction)}
        onLink={(target, opener) => onConnectTaskPreview(target, opener, "link")}
      />
      <TaskActiveProgress task={task} name={taskTitle} />
      <TaskLatestRun task={task} databaseRepair={databaseRepair} />
      <TaskScheduleSummary task={task} databaseRepair={databaseRepair} />

      <div className="mt-auto border-t border-border/50 pt-3">
        <TaskActionsMenu
          layout="card"
          reviewStorage={backupRisk(assetIssues) === "mismatch"}
          task={task}
          pendingAction={pendingAction}
          followers={followers}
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
      </div>
    </article>
  );
});

export const TasksGrid = React.memo(function TasksGrid({
  loading,
  requestFailed,
  inventoryEmpty = false,
  tasks,
  visibleTasks,
  chainTasks,
  pendingByTaskId,
  followers,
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
  canRecover,
  onConnectTaskPreview,
  canManageRsyncVersioning,
  onManageRsyncVersioning,
  canManageRcloneVersioning,
  onManageRcloneVersioning,
  canManageComposedSetup,
  onSetupComposedSources,
  databaseRepairs,
  assetIssues,
  accessLinks,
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
            followers={followers?.get(task.id)}
            canWriteTasks={canWriteTasks}
            canTriggerTasks={canTriggerTasks}
            canConnectTaskPreview={canConnectTaskPreview}
            canBrowseBackupData={canBrowseBackupData}
            canRecover={canRecover}
            canManageRsyncVersioning={canManageRsyncVersioning}
            canManageRcloneVersioning={canManageRcloneVersioning}
            canManageComposedSetup={canManageComposedSetup}
            databaseRepair={databaseRepairs?.get(task.id)}
            assetIssues={assetIssues?.get(task.id)}
            accessLinks={accessLinks}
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
          inventoryEmpty ? (
            <FilteredEmptyState
              className="md:col-span-2 2xl:col-span-3"
              title={t("tasks.inventoryEmptyTitle")}
              description={t("tasks.inventoryEmptyDesc")}
              onCreate={canWriteTasks ? (event) => setCreateDialogOpen(true, event.currentTarget) : undefined}
              createLabel={t("tasks.emptyCreateLabel")}
              createIcon={Plus}
            />
          ) : (
            <FilteredEmptyState
              className="md:col-span-2 2xl:col-span-3"
              title={t("tasks.noMatches")}
              description={t("tasks.emptyDesc")}
              onReset={resetFilters}
              onCreate={canWriteTasks ? (event) => setCreateDialogOpen(true, event.currentTarget) : undefined}
              createLabel={t("tasks.emptyCreateLabel")}
              createIcon={Plus}
            />
          )
        ) : null}
      </div>
    </div>
  );
});
