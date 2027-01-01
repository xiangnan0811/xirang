import React, { Suspense, useState } from "react";
import { useTranslation } from "react-i18next";
import { DatabaseBackup, FolderOpen, Info, RotateCcw, SearchCode } from "lucide-react";
import { DatabaseRepairDialog } from "@/components/database-repair-dialog";
import { TaskRcloneVersioningDialog } from "@/components/task-rclone-versioning-dialog";
import { TaskRsyncVersioningDialog } from "@/components/task-rsync-versioning-dialog";
import { TaskPreviewConnectDialog } from "@/components/task-preview-connect-dialog";
import { Link } from "react-router-dom";
import { ErrorBoundary } from "@/components/error-boundary";
import { BackupAssetsTaskContextLink } from "@/features/backup-assets/backup-assets-task-context-link";
import type { BackupAssetsTaskIssues } from "@/features/backup-assets/backup-assets-status-model";
import { TaskBackupFilesImpact } from "@/features/backup-assets/task-backup-files-impact";
import {
  backupAssetsRecoveryPointHref,
  backupAssetsRestoreHref,
  backupAssetsSearchHref,
} from "@/features/backup-assets/backup-assets-route-state";
import { databaseRepairTargets, useDatabaseRepairPreviews } from "@/hooks/use-database-repair-previews";
import { TaskLinkBackupAction } from "@/pages/tasks-page.link-backup";
import {
  isTaskActivelyRunning,
  taskBackupLinkState,
  taskPreviewConnectEligibility,
  needsDatabasePreview,
  type TaskFilesOpenMode,
} from "@/pages/tasks-page.utils";

const TaskEditorDialog = React.lazy(() =>
  import("@/components/task-create-dialog").then((m) => ({ default: m.TaskEditorDialog }))
);
const TaskComposedSetupDialog = React.lazy(() =>
  import("@/components/task-composed-setup-dialog").then((m) => ({ default: m.TaskComposedSetupDialog }))
);
import type { BackupGaReadiness } from "@/lib/api/backup-ga-api";
import type { InitialBackup } from "@/components/task-create-dialog.draft";
import {
  canManageTaskRcloneVersioning,
  canManageTaskRsyncVersioning,
  taskFilesEntry,
} from "@/pages/tasks-page.actions-menu.utils";
import { TaskRunDetail } from "@/components/task-run-detail";
import { TaskRunHistory } from "@/components/task-run-history";
import { Button } from "@/components/ui/button";
import { buttonVariants } from "@/components/ui/button.variants";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/confirm-dialog";
import {
  Dialog,
  DialogBody,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import type {
  NewTaskInput,
  NodeRecord,
  PolicyRecord,
  TaskRecord,
  TaskRunRecord,
  UpdateTaskInput,
} from "@/types/domain";

export interface TasksPageDialogsProps {
  createDialogOpen: boolean;
  setCreateDialogOpen: (open: boolean) => void;
  createOnCloseAutoFocus?: DialogCloseAutoFocus;
  /** Prefill for the create dialog, carried over from a node. */
  initialBackup?: InitialBackup;
  /** Leaves the create dialog for a new policy; administrators only. */
  onCreatePolicy?: () => void;
  /** Leaves the editor for the version setup of an eligible task. */
  onManageVersionsFromEditor?: (task: TaskRecord) => void;
  editDialogOpen: boolean;
  editOnCloseAutoFocus?: DialogCloseAutoFocus;
  setEditDialogOpen: (open: boolean) => void;
  editingTask: TaskRecord | null;
  setEditingTask: (task: TaskRecord | null) => void;
  onReloadTask?: (taskId: number) => Promise<TaskRecord | null>;
  historyTask: TaskRecord | null;
  setHistoryTask: (task: TaskRecord | null) => void;
  historyOnCloseAutoFocus?: DialogCloseAutoFocus;
  selectedRun: TaskRunRecord | null;
  setSelectedRun: (run: TaskRunRecord | null) => void;
  rsyncVersioningTask: TaskRecord | null;
  setRsyncVersioningTask: (task: TaskRecord | null) => void;
  /** Restores focus to the control that opened versioning; a preview handoff skips it. */
  rsyncVersioningOnCloseAutoFocus?: DialogCloseAutoFocus;
  canManageRsyncVersioning: boolean;
  onRsyncVersioningUpdated: () => void | Promise<void>;
  previewConnectTask: TaskRecord | null;
  setPreviewConnectTask: (task: TaskRecord | null) => void;
  previewConnectMode?: TaskFilesOpenMode;
  /** Execution history: view the task's current backup files, or link the directory of a blocked task. */
  onOpenHistoryTaskFiles?: (task: TaskRecord, mode: TaskFilesOpenMode) => void;
  canBrowseBackupData?: boolean;
  assetIssues?: BackupAssetsTaskIssues;
  assetsStatus?: BackupGaReadiness | null;
  /** Restores focus to the preview opener, or to the versioning opener after a handoff. */
  previewConnectOnCloseAutoFocus?: DialogCloseAutoFocus;
  onPreviewConnected?: () => void | Promise<void>;
  onBackupLinkedTask?: (task: TaskRecord) => Promise<number | undefined>;
  onRefreshOptions?: () => Promise<void>;
  optionsUnavailable?: boolean;
  canConnectTaskPreview: boolean;
  databaseRepairTask?: TaskRecord | null;
  /** Called with a task only when the history dialog hands off to the repair. */
  setDatabaseRepairTask?: (task: TaskRecord | null) => void;
  /** Restores focus to the control that opened the repair, or to the history opener after a handoff. */
  databaseRepairOnCloseAutoFocus?: DialogCloseAutoFocus;
  onDatabaseRepairUpdated?: (relatedTaskIds: readonly number[]) => void;
  rcloneVersioningTask: TaskRecord | null;
  setRcloneVersioningTask: (task: TaskRecord | null) => void;
  rcloneVersioningOnCloseAutoFocus?: DialogCloseAutoFocus;
  canManageRcloneVersioning: boolean;
  onRcloneVersioningUpdated: () => void | Promise<void>;
  nodes: NodeRecord[];
  policies: PolicyRecord[];
  tasks: TaskRecord[];
  authToken: string | null;
  canWriteTasks: boolean;
  handleCreateTask: (input: NewTaskInput) => Promise<void>;
  handleUpdateTask: (input: UpdateTaskInput) => Promise<void>;
  pauseConfirmTask: TaskRecord | null;
  setPauseConfirmTask: (task: TaskRecord | null) => void;
  pauseOnCloseAutoFocus?: DialogCloseAutoFocus;
  onConfirmPause: (taskId: number, cancelRunning: boolean) => Promise<void>;
  onSkipNext: (taskId: number) => Promise<void>;
  deleteConfirmTask: TaskRecord | null;
  setDeleteConfirmTask: (task: TaskRecord | null) => void;
  deleteOnCloseAutoFocus?: DialogCloseAutoFocus;
  onConfirmDelete: (taskId: number) => Promise<void>;
  deletingTaskId?: number | null;
  composedSetup?: { taskId: number; justCreated: boolean } | null;
  setComposedSetup?: (value: { taskId: number; justCreated: boolean } | null) => void;
  composedSetupOnCloseAutoFocus?: DialogCloseAutoFocus;
  canManageComposedSetup?: boolean;
  onComposedActivated?: () => void | Promise<void>;
  /** Existing resume action, offered after activation on the user's explicit choice. */
  onResumeTask?: (taskId: number) => Promise<void>;
  onEnableRepairedTask?: (taskId: number) => Promise<void>;
  onBackupRepairedTask?: (taskId: number) => Promise<number | undefined>;
}

export function TasksPageDialogs({
  createDialogOpen,
  setCreateDialogOpen,
  createOnCloseAutoFocus,
  initialBackup,
  onCreatePolicy,
  onManageVersionsFromEditor,
  editDialogOpen,
  editOnCloseAutoFocus,
  setEditDialogOpen,
  editingTask,
  setEditingTask,
  onReloadTask,
  historyTask,
  setHistoryTask,
  historyOnCloseAutoFocus,
  selectedRun,
  setSelectedRun,
  rsyncVersioningTask,
  setRsyncVersioningTask,
  rsyncVersioningOnCloseAutoFocus,
  canManageRsyncVersioning,
  onRsyncVersioningUpdated,
  previewConnectTask,
  setPreviewConnectTask,
  previewConnectMode = "reconnect",
  onOpenHistoryTaskFiles,
  canBrowseBackupData = false,
  assetIssues,
  assetsStatus = null,
  previewConnectOnCloseAutoFocus,
  onPreviewConnected,
  onBackupLinkedTask,
  onRefreshOptions,
  optionsUnavailable,
  canConnectTaskPreview,
  databaseRepairTask = null,
  setDatabaseRepairTask,
  databaseRepairOnCloseAutoFocus,
  onDatabaseRepairUpdated,
  rcloneVersioningTask,
  setRcloneVersioningTask,
  rcloneVersioningOnCloseAutoFocus,
  canManageRcloneVersioning,
  onRcloneVersioningUpdated,
  nodes,
  policies,
  tasks,
  authToken,
  canWriteTasks,
  handleCreateTask,
  handleUpdateTask,
  pauseConfirmTask,
  setPauseConfirmTask,
  pauseOnCloseAutoFocus,
  onConfirmPause,
  onSkipNext,
  deleteConfirmTask,
  setDeleteConfirmTask,
  deleteOnCloseAutoFocus,
  onConfirmDelete,
  deletingTaskId,
  composedSetup = null,
  setComposedSetup,
  composedSetupOnCloseAutoFocus,
  canManageComposedSetup = false,
  onComposedActivated,
  onResumeTask,
  onEnableRepairedTask,
  onBackupRepairedTask,
}: TasksPageDialogsProps) {
  const { t } = useTranslation();
  const [historyPage, setHistoryPage] = useState(1);
  const [historyFocusRunId, setHistoryFocusRunId] = useState<number | null>(null);
  const [prevHistoryTaskId, setPrevHistoryTaskId] = useState<number | null>(historyTask?.id ?? null);

  const currentHistoryTaskId = historyTask?.id ?? null;
  if (prevHistoryTaskId !== currentHistoryTaskId) {
    setPrevHistoryTaskId(currentHistoryTaskId);
    if (historyPage !== 1) {
      setHistoryPage(1);
    }
    if (historyFocusRunId !== null) {
      setHistoryFocusRunId(null);
    }
  }

  const liveHistoryTask = historyTask ? tasks.find((candidate) => candidate.id === historyTask.id) ?? null : null;
  const { previews: historyRepairs } = useDatabaseRepairPreviews(
    authToken,
    databaseRepairTargets(liveHistoryTask && needsDatabasePreview(liveHistoryTask,
      new Set(policies.filter((policy) => policy.appProfile).map((policy) => policy.id))) ? [liveHistoryTask] : []),
  );
  const historyRepair = historyTask ? historyRepairs.get(historyTask.id) : undefined;
  const historyRepairKnown = typeof historyRepair === "object" && historyRepair.state !== "not_applicable";
  // An unlinked old file cannot be opened by the recovery page. Offer recovery once no repair applies, or
  // after the prepared target has received a successful backup.
  const historyRestoreMisleading = historyRepair === "loading"
    || (historyRepairKnown && !(historyRepair.state === "ready" && historyTask?.status === "success"));

  // Resolve live task objects from the current inventory instead of relying on stale open-time snapshots.
  const currentRsyncVersioningTask = rsyncVersioningTask
    ? tasks.find((candidate) => candidate.id === rsyncVersioningTask.id) ?? null
    : null;
  const liveRsyncVersioningTask = currentRsyncVersioningTask ?? rsyncVersioningTask;
  const livePreviewConnectTask = previewConnectTask
    ? tasks.find((candidate) => candidate.id === previewConnectTask.id) ?? null
    : null;
  const liveRcloneVersioningTask = rcloneVersioningTask
    ? tasks.find((candidate) => candidate.id === rcloneVersioningTask.id) ?? rcloneVersioningTask
    : null;
  const liveComposedSetupTask = composedSetup
    ? tasks.find((candidate) => candidate.id === composedSetup.taskId) ?? null
    : null;

  const rsyncPreviewConnect = currentRsyncVersioningTask
    ? taskPreviewConnectEligibility(currentRsyncVersioningTask, canConnectTaskPreview)
    : { visible: false, disabled: false };

  const handoffRsyncVersioningToPreview = (): boolean => {
    if (!currentRsyncVersioningTask || !rsyncPreviewConnect.visible || rsyncPreviewConnect.disabled) {
      return false;
    }
    setRsyncVersioningTask(null);
    setPreviewConnectTask(currentRsyncVersioningTask);
    return true;
  };

  const liveDatabaseRepairTask = databaseRepairTask
    ? tasks.find((candidate) => candidate.id === databaseRepairTask.id) ?? databaseRepairTask
    : null;

  // Eligibility can change while the editor is open.
  const liveEditingTask = editingTask ? tasks.find((candidate) => candidate.id === editingTask.id) ?? null : null;
  const editorVersionsTask = liveEditingTask && (
    canManageTaskRsyncVersioning(liveEditingTask, canManageRsyncVersioning)
    || canManageTaskRcloneVersioning(liveEditingTask, canManageRcloneVersioning)
  ) ? liveEditingTask : null;

  // Composed tasks already have their own entry below.
  const historyFiles = liveHistoryTask && liveHistoryTask.executorType === "rsync"
    ? taskFilesEntry(liveHistoryTask, { canConnectTaskPreview, canBrowseBackupData })
    : null;

  const deleteTaskName = deleteConfirmTask
    ? deleteConfirmTask.name || deleteConfirmTask.policyName
    : "";
  const openHistoryTaskFiles = (task: TaskRecord, mode: TaskFilesOpenMode) => {
    setHistoryTask(null);
    setSelectedRun(null);
    onOpenHistoryTaskFiles?.(task, mode);
  };
  const isDeletingSelected = Boolean(deleteConfirmTask && deletingTaskId === deleteConfirmTask.id);

  return (
    <>
      {canWriteTasks ? (
        <Suspense fallback={null}>
          <TaskEditorDialog
            open={createDialogOpen}
            onOpenChange={setCreateDialogOpen}
            onCloseAutoFocus={createOnCloseAutoFocus}
            nodes={nodes}
            policies={policies}
            tasks={tasks}
            initialBackup={initialBackup}
            onCreatePolicy={onCreatePolicy}
            onCreate={handleCreateTask}
            onRefreshOptions={onRefreshOptions}
            optionsUnavailable={optionsUnavailable}
            authToken={authToken}
            canEditComposedSources={canManageComposedSetup}
            canManageVersioning={canManageRsyncVersioning}
          />
        </Suspense>
      ) : null}

      {canManageRsyncVersioning ? (
        <TaskRsyncVersioningDialog
          open={liveRsyncVersioningTask !== null}
          onOpenChange={(open) => {
            if (!open) {
              setRsyncVersioningTask(null);
            }
          }}
          task={liveRsyncVersioningTask}
          token={authToken}
          onUpdated={onRsyncVersioningUpdated}
          onCloseAutoFocus={rsyncVersioningOnCloseAutoFocus}
          onConnectPreview={rsyncPreviewConnect.visible ? handoffRsyncVersioningToPreview : undefined}
          connectPreviewDisabled={rsyncPreviewConnect.disabled}
        />
      ) : null}

      {canConnectTaskPreview ? (
        <TaskPreviewConnectDialog
          open={livePreviewConnectTask !== null}
          onOpenChange={(nextOpen) => {
            if (!nextOpen) setPreviewConnectTask(null);
          }}
          task={livePreviewConnectTask}
          mode={previewConnectMode}
          canLink={livePreviewConnectTask !== null
            && taskBackupLinkState(livePreviewConnectTask, assetIssues?.get(livePreviewConnectTask.id), true) === "available"}
          onReloadTask={onReloadTask}
          token={authToken}
          onCloseAutoFocus={previewConnectOnCloseAutoFocus}
          onConnected={onPreviewConnected}
          canBackupLinkedTask={canConnectTaskPreview && Boolean(onBackupLinkedTask)}
          onBackupLinkedTask={onBackupLinkedTask}
        />
      ) : null}

      {liveDatabaseRepairTask && setDatabaseRepairTask ? (
        <DatabaseRepairDialog
          open
          onOpenChange={(open) => {
            if (!open) setDatabaseRepairTask(null);
          }}
          taskId={liveDatabaseRepairTask.id}
          taskName={liveDatabaseRepairTask.name || liveDatabaseRepairTask.policyName}
          token={authToken}
          onUpdated={onDatabaseRepairUpdated}
          onEnableTask={canWriteTasks ? onEnableRepairedTask : undefined}
          onBackupNow={canWriteTasks ? onBackupRepairedTask : undefined}
          onCloseAutoFocus={databaseRepairOnCloseAutoFocus}
        />
      ) : null}

      {canManageRcloneVersioning ? (
        <TaskRcloneVersioningDialog
          open={liveRcloneVersioningTask !== null}
          onOpenChange={(open) => {
            if (!open) {
              setRcloneVersioningTask(null);
            }
          }}
          task={liveRcloneVersioningTask}
          token={authToken}
          onUpdated={onRcloneVersioningUpdated}
          onCloseAutoFocus={rcloneVersioningOnCloseAutoFocus}
        />
      ) : null}

      {canManageComposedSetup && setComposedSetup ? (
        <Suspense fallback={null}>
          <TaskComposedSetupDialog
            open={liveComposedSetupTask !== null}
            onOpenChange={(open) => {
              if (!open) setComposedSetup(null);
            }}
            task={liveComposedSetupTask}
            token={authToken}
            nodes={nodes}
            justCreated={composedSetup?.justCreated === true}
            onActivated={onComposedActivated ?? (() => undefined)}
            onResume={onResumeTask}
            onCloseAutoFocus={composedSetupOnCloseAutoFocus}
          />
        </Suspense>
      ) : null}

      {canWriteTasks ? (
        <Suspense fallback={null}>
          <TaskEditorDialog
            open={editDialogOpen}
            onOpenChange={(open) => {
              setEditDialogOpen(open);
              if (!open) setEditingTask(null);
            }}
            onCloseAutoFocus={editOnCloseAutoFocus}
            nodes={nodes}
            policies={policies}
            tasks={tasks}
            onManageVersions={editorVersionsTask && onManageVersionsFromEditor
              ? () => onManageVersionsFromEditor(editorVersionsTask)
              : undefined}
            onUpdate={handleUpdateTask}
            onReloadTask={onReloadTask}
            editingTask={editingTask}
            authToken={authToken}
            canEditComposedSources={canManageComposedSetup}
            canManageVersioning={canManageRsyncVersioning}
          />
        </Suspense>
      ) : null}

      <Dialog
        open={!!historyTask}
        onOpenChange={(open) => {
          if (!open) {
            setHistoryTask(null);
            setSelectedRun(null);
            setHistoryPage(1);
            setHistoryFocusRunId(null);
          }
        }}
      >
        <DialogContent size="lg" onCloseAutoFocus={historyOnCloseAutoFocus}>
          <DialogHeader>
            <DialogTitle>
              {t("tasks.executionHistory", { name: historyTask?.name || historyTask?.policyName })}
            </DialogTitle>
            <DialogDescription>
              {t("tasks.executionRecord", { id: historyTask?.id })}
            </DialogDescription>
            {liveHistoryTask ? (
              <TaskBackupFilesImpact
                detailed
                className="mr-8"
                codes={assetIssues?.get(liveHistoryTask.id)}
                status={assetsStatus}
              />
            ) : null}
            {liveHistoryTask && onOpenHistoryTaskFiles ? (
              <TaskLinkBackupAction
                className="mr-8 py-1"
                task={liveHistoryTask}
                codes={assetIssues?.get(liveHistoryTask.id)}
                canConnectTaskPreview={canConnectTaskPreview}
                onLink={(target) => openHistoryTaskFiles(target, "link")}
              />
            ) : null}
            <div className="mr-8 flex flex-wrap items-center gap-2 empty:hidden">
              {liveHistoryTask && historyFiles?.kind === "open" ? (
                <Button size="sm" variant="outline" asChild>
                  <Link to={backupAssetsRecoveryPointHref(liveHistoryTask.id, historyFiles.recoveryPointId)}>
                    <FolderOpen className="mr-1 size-3.5" aria-hidden="true" />
                    {t("backupAssets.actions.openTaskContext")}
                  </Link>
                </Button>
              ) : null}
              {liveHistoryTask && historyFiles?.kind === "connect" && onOpenHistoryTaskFiles ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={historyFiles.disabled}
                  onClick={() => openHistoryTaskFiles(liveHistoryTask, "view")}
                >
                  <FolderOpen className="mr-1 size-3.5" aria-hidden="true" />
                  {t("backupAssets.actions.openTaskContext")}
                </Button>
              ) : null}
              {historyFiles?.kind === "connect" && historyFiles.disabled ? (
                <span className="text-xs text-muted-foreground">{t("tasks.previewConnectDisabledActive")}</span>
              ) : null}
              {!selectedRun ? <>
              {historyTask?.executorType === "restic" && (
                <>
                  <BackupAssetsTaskContextLink taskId={historyTask.id} />
                  <Button size="sm" variant="outline" asChild>
                    <a href={backupAssetsSearchHref(historyTask.id)}>
                      <SearchCode className="mr-1 size-3.5" aria-hidden="true" />
                      {t("tasks.searchSnapshots")}
                    </a>
                  </Button>
                  <Button size="sm" variant="outline" asChild>
                    <a href={backupAssetsRestoreHref(historyTask.id)}>
                      <RotateCcw className="mr-1 size-3.5" aria-hidden="true" />
                      {t("tasks.chooseRecoveryPoint")}
                    </a>
                  </Button>
                </>
              )}
              {historyTask && historyRepairKnown && setDatabaseRepairTask ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    setHistoryTask(null);
                    setSelectedRun(null);
                    setDatabaseRepairTask(historyTask);
                  }}
                >
                  <DatabaseBackup className="mr-1 size-3.5" aria-hidden="true" />
                  {t(historyRepair.oldCopy ? "databaseRepair.action.oldCopy" : "databaseRepair.action.details")}
                </Button>
              ) : null}
              {historyTask?.executorType === "rsync" && historyTask.rsyncPublication?.mode === "legacy_mutable" && !historyRestoreMisleading && (
                <Button size="sm" variant="outline" asChild>
                  <a href={backupAssetsRestoreHref(historyTask.id)}>
                    <RotateCcw className="mr-1 size-3.5" aria-hidden="true" />
                    {t("tasks.chooseRecoveryPoint")}
                  </a>
                </Button>
              )}
              {historyTask?.executorType === "composed" && (
                <>
                  <BackupAssetsTaskContextLink taskId={historyTask.id} />
                  <Button size="sm" variant="outline" asChild>
                    <a href={backupAssetsRestoreHref(historyTask.id)}>
                      <RotateCcw className="mr-1 size-3.5" aria-hidden="true" />
                      {t("tasks.chooseRecoveryPoint")}
                    </a>
                  </Button>
                </>
              )}
              </> : null}
            </div>
            {!selectedRun && historyTask?.executorType === "composed" ? (
              <p className="mr-8 flex items-start gap-1.5 text-xs leading-relaxed text-muted-foreground">
                <Info className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
                {t("composedSources.inventoryNote", { inventory: ".xirang-sources.json" })}
              </p>
            ) : null}
            <DialogCloseButton />
          </DialogHeader>
          <DialogBody>
            {historyTask && !authToken && <p role="status">{t("tasks.executionGuidance.historyUnavailable")}</p>}
            {historyTask && authToken && (
              selectedRun ? (
                <ErrorBoundary>
                  <TaskRunDetail
                    run={selectedRun}
                    token={authToken}
                    onBack={() => setSelectedRun(null)}
                    onOpenCurrentTask={() => {
                      setSelectedRun(null);
                      setHistoryTask(null);
                    }}
                  />
                </ErrorBoundary>
              ) : (
                <ErrorBoundary>
                  <TaskRunHistory
                    taskId={historyTask.id}
                    token={authToken}
                    page={historyPage}
                    onPageChange={(nextPage) => {
                      setHistoryFocusRunId(null);
                      setHistoryPage(nextPage);
                    }}
                    returnFocusRunId={historyFocusRunId}
                    onSelectRun={(run) => {
                      setHistoryFocusRunId(run.id);
                      setSelectedRun(run);
                    }}
                  />
                </ErrorBoundary>
              )
            )}
          </DialogBody>
        </DialogContent>
      </Dialog>

      {canWriteTasks ? (
        <Dialog
          open={!!pauseConfirmTask}
          onOpenChange={(open) => { if (!open) setPauseConfirmTask(null); }}
        >
          <DialogContent size="sm" onCloseAutoFocus={pauseOnCloseAutoFocus}>
            <DialogHeader>
              <DialogTitle>{t("tasks.pauseCronTitle")}</DialogTitle>
              <DialogDescription>
                {t("tasks.pauseCronDesc", { name: pauseConfirmTask?.name || pauseConfirmTask?.policyName })}
              </DialogDescription>
              <DialogCloseButton />
            </DialogHeader>
            <DialogBody>
              {pauseConfirmTask ? (
                <CronPauseOptions
                  task={pauseConfirmTask}
                  onConfirmPause={async (cancelRunning) => {
                    setPauseConfirmTask(null);
                    await onConfirmPause(pauseConfirmTask.id, cancelRunning);
                  }}
                  onSkipNext={async () => {
                    setPauseConfirmTask(null);
                    await onSkipNext(pauseConfirmTask.id);
                  }}
                  onCancel={() => setPauseConfirmTask(null)}
                />
              ) : null}
            </DialogBody>
          </DialogContent>
        </Dialog>
      ) : null}

      {canWriteTasks ? (
        <AlertDialog
          open={deleteConfirmTask !== null}
          onOpenChange={(open) => {
            if (!open && !isDeletingSelected) {
              setDeleteConfirmTask(null);
            }
          }}
        >
          <AlertDialogContent onCloseAutoFocus={deleteOnCloseAutoFocus}>
            <AlertDialogHeader>
              <AlertDialogTitle>{t("tasks.deleteConfirmTitle")}</AlertDialogTitle>
              <AlertDialogDescription>
                {deleteConfirmTask
                  ? t("tasks.confirmDeleteDesc", {
                    name: deleteTaskName,
                    id: deleteConfirmTask.id,
                  })
                  : ""}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel
                disabled={isDeletingSelected}
                onClick={() => setDeleteConfirmTask(null)}
              >
                {t("common.cancel")}
              </AlertDialogCancel>
              <AlertDialogAction
                disabled={isDeletingSelected}
                className={buttonVariants({ variant: "destructive" })}
                onClick={(event) => {
                  event.preventDefault();
                  if (!deleteConfirmTask) return;
                  void onConfirmDelete(deleteConfirmTask.id);
                }}
              >
                {t("tasks.deleteAriaLabel")}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      ) : null}
    </>
  );
}

function CronPauseOptions({
  task,
  onConfirmPause,
  onSkipNext,
  onCancel,
}: {
  task: TaskRecord;
  onConfirmPause: (cancelRunning: boolean) => void;
  onSkipNext: () => void;
  onCancel: () => void;
}) {
  const { t } = useTranslation();
  const isRunning = isTaskActivelyRunning(task);
  const optionSkipNextId = `task-${task.id}-pause-skip-next`;
  const optionPauseAllId = `task-${task.id}-pause-all`;
  const optionPauseCancelId = `task-${task.id}-pause-cancel`;
  const [selected, setSelected] = useState<"skip-next" | "pause-all" | "pause-cancel">(
    task.skipNext ? "pause-all" : "skip-next"
  );

  const handleConfirm = () => {
    if (selected === "skip-next") onSkipNext();
    else if (selected === "pause-all") onConfirmPause(false);
    else onConfirmPause(true);
  };

  const confirmLabel = selected === "skip-next"
    ? t("tasks.pauseConfirmSkipNext")
    : selected === "pause-all"
      ? t("tasks.pauseConfirmPauseAll")
      : t("tasks.pauseConfirmPauseCancel");

  const skipNextDescription = task.nextRunAt
    ? t("tasks.pauseOptionSkipNextDescWithTime", { time: task.nextRunAt })
    : t("tasks.pauseOptionSkipNextDesc");

  return (
    <div className="space-y-4">
      <div className="space-y-3" role="radiogroup" aria-label={t("tasks.pauseCronTitle")}>
        {!task.skipNext ? (
          <label
            htmlFor={optionSkipNextId}
            className="flex cursor-pointer items-start gap-2.5 rounded-md border border-border/60 p-3 transition-colors hover:bg-muted/40 has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5"
          >
            <input
              id={optionSkipNextId}
              type="radio"
              name="cron-pause"
              className="mt-0.5"
              checked={selected === "skip-next"}
              onChange={() => setSelected("skip-next")}
            />
            <span className="sr-only">{t("tasks.pauseOptionSkipNext")}</span>
            <div>
              <span aria-hidden="true" className="text-sm font-medium">{t("tasks.pauseOptionSkipNext")}</span>
              <p className="mt-0.5 text-xs text-muted-foreground">{skipNextDescription}</p>
            </div>
          </label>
        ) : null}
        <label
          htmlFor={optionPauseAllId}
          className="flex cursor-pointer items-start gap-2.5 rounded-md border border-border/60 p-3 transition-colors hover:bg-muted/40 has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5"
        >
          <input
            id={optionPauseAllId}
            type="radio"
            name="cron-pause"
            className="mt-0.5"
            checked={selected === "pause-all"}
            onChange={() => setSelected("pause-all")}
          />
          <span className="sr-only">{t("tasks.pauseOptionPauseAll")}</span>
          <div>
            <span aria-hidden="true" className="text-sm font-medium">{t("tasks.pauseOptionPauseAll")}</span>
            <p className="mt-0.5 text-xs text-muted-foreground">{t("tasks.pauseOptionPauseAllDesc")}</p>
          </div>
        </label>
        {isRunning ? (
          <label
            htmlFor={optionPauseCancelId}
            className="flex cursor-pointer items-start gap-2.5 rounded-md border border-border/60 p-3 transition-colors hover:bg-muted/40 has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5"
          >
            <input
              id={optionPauseCancelId}
              type="radio"
              name="cron-pause"
              className="mt-0.5"
              checked={selected === "pause-cancel"}
              onChange={() => setSelected("pause-cancel")}
            />
            <span className="sr-only">{t("tasks.pauseOptionPauseCancel")}</span>
            <div>
              <span aria-hidden="true" className="text-sm font-medium">{t("tasks.pauseOptionPauseCancel")}</span>
              <p className="mt-0.5 text-xs text-muted-foreground">{t("tasks.pauseOptionPauseCancelDesc")}</p>
            </div>
          </label>
        ) : null}
      </div>
      <div className="flex justify-end gap-2">
        <Button type="button" variant="outline" size="sm" onClick={onCancel}>
          {t("common.cancel")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant={selected === "pause-cancel" ? "destructive" : "default"}
          onClick={handleConfirm}
        >
          {confirmLabel}
        </Button>
      </div>
    </div>
  );
}
