import { useEffect, useId, useRef, useState } from "react";
import { ChevronDown, ChevronRight, Loader2, Plus, Trash2, X } from "lucide-react";
import { useTranslation } from "react-i18next";

import { StepUpPrerequisiteNotice } from "@/components/step-up-prerequisite-notice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DataSurface, DataSurfaceContent, DataSurfaceHeader } from "@/components/ui/data-surface";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Input } from "@/components/ui/input";
import { Stepper } from "@/components/ui/stepper";
import { usePhoneLayout } from "@/hooks/use-phone-layout";
import { guidedAbsoluteDestinationProblem } from "@/lib/api/guided-destination";
import { ApplicationPortList } from "./application-port-list";
import { DatabaseTargetFields, DatabaseTargetSummary } from "./database-target-fields";
import { GuidedDatabaseScopeSelection, LegacyClusterSelection } from "./guided-database-scope";
import { GuidedImageFacts } from "./guided-image-facts";
import { formatBackupTime } from "./backup-time";
import {
  RECOVERY_BATCH_MAX_ITEMS,
  isRecoveryBatchBlockingIssue,
  type RecoveryBatchIssue,
} from "@/lib/api/recovery-batch-api";
import { formatTimeOnly } from "@/lib/date-utils";
import { formatBytes } from "@/lib/utils";
import { guidedDestinationIssue } from "./guided-recovery-model";
import {
  batchResultStatus,
  canEditBatchRowSplit,
  orderBatchRowsForExecution,
  type RecoveryBatchPointOption,
  type RecoveryBatchRow,
  type RecoveryBatchStep,
} from "./recovery-batch-model";
import { PlanReceipt } from "./plan-receipt";
import { RecoveryBatchResultRow } from "./recovery-batch-result-row";
import { useRecoveryBatch, type RowEditablePatch } from "./use-recovery-batch";
import { useRecoveryBatchPoints } from "./use-recovery-batch-points";
import { useRecoveryTargetOptions, type RecoveryTargetNode } from "./use-recovery-target-options";
import type { GuidedFinish } from "./use-guided-recovery-start";

const B = "backupAssets.batch";
const STEPS: readonly RecoveryBatchStep[] = ["select", "check", "confirm", "result"];
const FIELD_CLASS = "h-11 w-full min-w-0 rounded-md border border-input bg-card px-2 text-sm disabled:cursor-not-allowed disabled:opacity-70 md:h-9";

const STATUS_TONE: Record<RecoveryBatchRow["checkStatus"], "neutral" | "info" | "success" | "warning" | "destructive"> = {
  idle: "neutral",
  planning: "info",
  scanning: "info",
  checking: "info",
  previewing: "info",
  ready: "success",
  blocked: "destructive",
  planning_unknown: "warning",
  error: "destructive",
};

function rowPointTimeText(row: RecoveryBatchRow, noPointText: string): string {
  if (!row.selectedPoint) return noPointText;
  return row.selectedPoint.capturedAt ? formatBackupTime(row.selectedPoint.capturedAt) : row.selectedPoint.label;
}

function rowTargetSummaryText(
  row: RecoveryBatchRow,
  nodeNameById: ReadonlyMap<number, string>,
  noNodeText: string,
): string {
  const nodeLabel = row.targetNodeId === null
    ? noNodeText
    : nodeNameById.get(row.targetNodeId) ?? `#${row.targetNodeId}`;
  const folderLabel = row.byPath
    ? (row.absoluteDestination || "—")
    : (row.targetRootId ? `${row.targetRootId} / ${row.destination}` : row.destination);
  return `${nodeLabel} · ${folderLabel}`;
}

function issueText(t: (key: string, options?: Record<string, unknown>) => string, issue: RecoveryBatchIssue): string {
  if (
    issue.taskId === undefined &&
    (issue.code === "path_conflict" ||
      issue.code === "port_conflict" ||
      issue.code === "container_conflict" ||
      issue.code === "database_conflict" ||
      issue.code === "database_target_unavailable")
  ) {
    return t(`${B}.issues.${issue.code}Self`);
  }
  return t(`${B}.issues.${issue.code}`, issue.taskId !== undefined ? { taskId: issue.taskId } : undefined);
}

function rowIssuesList(
  row: RecoveryBatchRow,
  previewBlocked: boolean,
  t: (key: string, options?: Record<string, unknown>) => string,
) {
  const issues = row.batchResult?.issues ?? [];
  if (!previewBlocked && row.blockReasons.length === 0 && issues.length === 0 && row.checkError === null) return null;
  return (
    <ul className="mt-1 grid gap-1 text-xs">
      {previewBlocked ? (
        <li className="text-[hsl(var(--destructive-text))]">
          {t(row.databaseTarget && (row.preview.status !== "ready" || !row.preview.preview.applicationPorts)
            ? "backupAssets.guided.split.ports.missing"
            : row.preview.status === "ready" && row.preview.preview.platformCompatible === false
              ? "guidedPreflight.preview.platformBlocked" : `${B}.check.previewBlockedNotice`)}
        </li>
      ) : null}
      {row.blockReasons.map((reason) => (
        <li key={`b-${reason}`} className="text-[hsl(var(--destructive-text))]">
          {t(`backupAssets.recovery.preflight.reasons.${reason}`)}
        </li>
      ))}
      {row.checkError !== null ? (
        <li className="text-[hsl(var(--destructive-text))]">
          {t(row.databaseTarget && row.checkError === "invalid_response" ? "backupAssets.guided.split.splitTargetDrift" : `backupAssets.guided.error.${row.checkError}`, {
            defaultValue: t("backupAssets.guided.error.unavailable"),
          })}
        </li>
      ) : null}
      {issues.map((issue, idx) => (
        <li
          key={`${issue.code}-${issue.taskId ?? idx}`}
          className={isRecoveryBatchBlockingIssue(issue.code)
            ? "text-[hsl(var(--destructive-text))]"
            : "text-[hsl(var(--warning-text))]"}
        >
          {issueText(t, issue)}
        </li>
      ))}
    </ul>
  );
}

interface RowTargetControlsProps {
  row: RecoveryBatchRow;
  points: readonly RecoveryBatchPointOption[];
  disabled: boolean;
  onUpdate: (taskId: number, patch: RowEditablePatch) => void;
  onRememberNodeName: (nodeId: number, name: string) => void;
  onLegacyClusterChange: (taskId: number, importCluster: boolean) => void;
  onRetirePlan: (taskId: number) => void;
}

function RowTargetControls({
  row,
  points,
  disabled,
  onUpdate,
  onRememberNodeName,
  onLegacyClusterChange,
  onRetirePlan,
}: RowTargetControlsProps) {
  const { t } = useTranslation();
  const fieldId = useId();
  const { nodes: targets, roots, retryNodes, retryRoots } = useRecoveryTargetOptions(row.targetNodeId);
  const sourceOnlyNodeId = row.selectedPoint?.sourceOnlyNodeId;
  const nodes = sourceOnlyNodeId !== undefined && targets.status === "ready"
    ? { ...targets, items: targets.items.filter((node) => node.id === sourceOnlyNodeId) }
    : targets;

  const splitEnabled = row.databaseTarget !== undefined;
  const detectedByPath = row.targetNodeId !== null && roots.status === "ready" && roots.items.length === 0;
  const useByPath = splitEnabled || detectedByPath;
  useEffect(() => {
    if (row.targetNodeId === null) return;
    if (splitEnabled) {
      if (!row.byPath || row.targetRootId !== "") {
        onUpdate(row.taskId, { byPath: true, targetRootId: "" });
      }
      return;
    }
    if (roots.status !== "ready") return;
    if (detectedByPath !== row.byPath) {
      onUpdate(row.taskId, {
        byPath: detectedByPath,
        ...(detectedByPath ? { targetRootId: "" } : { absoluteDestination: "" }),
      });
    }
  }, [detectedByPath, onUpdate, roots.status, row.byPath, row.targetNodeId, row.targetRootId, row.taskId, splitEnabled]);

  const destIssue = useByPath
    ? (row.absoluteDestination === "" ? null : guidedAbsoluteDestinationProblem(row.absoluteDestination))
    : guidedDestinationIssue(row.destination);

  const selectedNode = nodes.status === "ready"
    ? nodes.items.find((node) => node.id === row.targetNodeId) ?? null
    : null;

  return (
    <div className="grid min-w-0 gap-2">
      <div className="grid min-w-0 gap-1">
        <label htmlFor={`${fieldId}-point`} className="break-words text-xs font-medium">
          {t(`${B}.fields.pointLabel`, { name: row.taskName })}
        </label>
        <select
          id={`${fieldId}-point`}
          value={row.selectedPoint?.recoveryPointId ?? ""}
          disabled={disabled || points.length === 0}
          onChange={(event) => {
            const point = points.find((item) => item.recoveryPointId === event.target.value) ?? null;
            onUpdate(row.taskId, { selectedPoint: point });
          }}
          className={FIELD_CLASS}
        >
          {points.length === 0 ? (
            <option value="">{t(`${B}.inventory.noPoint`)}</option>
          ) : (
            points.map((point) => (
              <option key={point.recoveryPointId} value={point.recoveryPointId}>
                {point.label}
              </option>
            ))
          )}
        </select>
        {sourceOnlyNodeId !== undefined ? (
          <p className="text-xs text-[hsl(var(--warning-text))]">{t(`${B}.fields.sameNodeOnly`)}</p>
        ) : null}
      </div>

      <div className={useByPath ? "grid min-w-0" : "grid min-w-0 gap-1 sm:grid-cols-2 sm:gap-2"}>
        <div className="grid min-w-0 gap-1">
          <label htmlFor={`${fieldId}-node`} className={splitEnabled ? "text-xs font-medium" : "sr-only"}>
            {t(`${B}.fields.nodeLabel`, { name: row.taskName })}
          </label>
          <select
            id={`${fieldId}-node`}
            value={row.targetNodeId === null ? "" : String(row.targetNodeId)}
            disabled={disabled || nodes.status !== "ready" || nodes.items.length === 0}
            onChange={(event) => {
              const next = event.target.value === "" ? null : Number(event.target.value);
              const picked = next !== null && nodes.status === "ready"
                ? nodes.items.find((node) => node.id === next)
                : undefined;
              if (picked) onRememberNodeName(picked.id, picked.name);
              onUpdate(row.taskId, { targetNodeId: next });
            }}
            className={FIELD_CLASS}
          >
            <option value="" disabled>{t(`${B}.fields.nodePlaceholder`)}</option>
            {nodes.status === "ready"
              ? nodes.items.map((node) => <option key={node.id} value={String(node.id)}>{node.name}</option>)
              : null}
          </select>
          {nodes.status === "error" ? (
            <button type="button" className="inline-flex min-h-11 w-fit items-center text-xs text-primary underline md:min-h-0" onClick={retryNodes}>
              {t(`${B}.fields.nodesError`)} {t("common.retry")}
            </button>
          ) : null}
        </div>

        {!useByPath ? (
          <div className="grid min-w-0 gap-1">
            <label htmlFor={`${fieldId}-root`} className="sr-only">
              {t(`${B}.fields.rootLabel`, { name: row.taskName })}
            </label>
            <select
              id={`${fieldId}-root`}
              value={row.targetRootId}
              disabled={disabled || row.targetNodeId === null || roots.status !== "ready" || roots.items.length === 0}
              onChange={(event) => onUpdate(row.taskId, { targetRootId: event.target.value })}
              className={FIELD_CLASS}
            >
              <option value="" disabled>
                {row.targetNodeId === null
                  ? t(`${B}.fields.rootNeedsNode`)
                  : roots.status === "loading"
                    ? t(`${B}.fields.rootsLoading`)
                    : t(`${B}.fields.rootPlaceholder`)}
              </option>
              {roots.status === "ready"
                ? roots.items.map((root) => (
                  <option key={root.rootId} value={root.rootId}>{root.label}</option>
                ))
                : null}
            </select>
            {roots.status === "error" ? (
              <button type="button" className="inline-flex min-h-11 w-fit items-center text-xs text-primary underline md:min-h-0" onClick={retryRoots}>
                {t(`${B}.fields.rootsError`)} {t("common.retry")}
              </button>
            ) : null}
          </div>
        ) : null}
      </div>

      {useByPath && (splitEnabled || selectedNode !== null) ? (
        <div className="grid min-w-0 gap-1">
          <label htmlFor={`${fieldId}-path`} className={splitEnabled ? "text-xs font-medium" : "sr-only"}>
            {t(`${B}.fields.pathLabel`, { name: row.taskName })}
          </label>
          <Input
            id={`${fieldId}-path`}
            value={row.absoluteDestination}
            disabled={disabled}
            onChange={(event) => onUpdate(row.taskId, { absoluteDestination: event.target.value })}
            placeholder={t(`${B}.fields.pathPlaceholder`)}
            className="h-11 font-mono text-xs md:h-9"
            spellCheck={false}
            autoComplete="off"
            aria-invalid={destIssue !== null}
          />
          {destIssue !== null ? (
            <p className="text-xs text-[hsl(var(--destructive-text))]">
              {t(`backupAssets.guided.form.pathIssue.${destIssue}`)}
            </p>
          ) : splitEnabled ? (
            <p className="text-xs text-muted-foreground">{t(`${B}.split.pathHint`)}</p>
          ) : null}
        </div>
      ) : (
        <div className="grid min-w-0 gap-1">
          <label htmlFor={`${fieldId}-dir`} className="sr-only">
            {t(`${B}.fields.dirLabel`, { name: row.taskName })}
          </label>
          <Input
            id={`${fieldId}-dir`}
            value={row.destination}
            disabled={disabled}
            onChange={(event) => onUpdate(row.taskId, { destination: event.target.value })}
            className="h-11 font-mono text-xs md:h-9"
            spellCheck={false}
            autoComplete="off"
            aria-invalid={destIssue !== null}
          />
          {destIssue !== null ? (
            <p className="text-xs text-[hsl(var(--destructive-text))]">
              {t(`backupAssets.guided.form.directoryIssue.${destIssue}`)}
            </p>
          ) : (
            <p className="text-xs text-muted-foreground">{t(`${B}.fields.dirHint`)}</p>
          )}
        </div>
      )}

      {canEditBatchRowSplit(row) ? (
        <DatabaseTargetFields
          value={row.databaseTarget}
          onChange={(next) => {
            if (next && next.targetNodeId > 0 && targets.status === "ready") {
              const picked = targets.items.find((node) => node.id === next.targetNodeId);
              if (picked) onRememberNodeName(picked.id, picked.name);
            }
            onUpdate(row.taskId, next ? { databaseTarget: next } : {
              databaseTarget: undefined, byPath: detectedByPath,
              ...(!detectedByPath ? { absoluteDestination: "" } : {}),
            });
          }}
          applicationNodeId={row.targetNodeId}
          nodes={targets.status === "ready" ? targets.items : []}
          disabled={disabled}
          name={`${fieldId}-db-${row.taskId}`}
        />
      ) : null}

      {row.launchKind === "postgres_cluster" && !splitEnabled ? (
        <LegacyClusterSelection
          disabled={disabled}
          value={row.legacyClusterImport}
          onChange={(importCluster) => onLegacyClusterChange(row.taskId, importCluster)}
        />
      ) : (
        <div className="grid min-w-0 gap-1">
          <label className="flex min-h-11 cursor-pointer items-center gap-2 text-xs md:min-h-9">
            <input
              type="checkbox"
              checked={splitEnabled ? true : row.startAfterRestore}
              disabled={disabled || splitEnabled}
              onChange={(event) => onUpdate(row.taskId, { startAfterRestore: event.target.checked })}
              className="size-4 accent-primary rounded-sm"
            />
            <span>{t(`${B}.fields.startToggle`)}</span>
          </label>
        </div>
      )}

      {row.launchKind === "unsupported" ? (
        <p className="break-words text-xs text-muted-foreground">{t(`${B}.inventory.sqlSelection`)}</p>
      ) : null}
      {row.startAfterRestore && row.preview.status === "ready" ? <GuidedImageFacts preview={row.preview.preview} /> : null}
      {!splitEnabled && row.startAfterRestore && row.preview.status === "ready" && row.preview.preview.composeAvailable &&
        (row.finish === "compose" || row.batchResult?.issues.some((issue) => issue.code === "database_scope_invalid")) ? (
        <GuidedDatabaseScopeSelection
          disabled={disabled}
          value={row.databaseScope}
          onChange={(databaseScope) => onUpdate(row.taskId, { finish: "compose", databaseScope })}
        />
      ) : null}
      {row.checkStatus === "planning_unknown" && row.receipt !== null ? (
        <PlanReceipt item={row.receipt} onRetired={() => onRetirePlan(row.taskId)} />
      ) : null}
    </div>
  );
}

export interface RecoveryBatchWizardProps {
  initialTaskIds: readonly number[];
  onClose: () => void;
}

function finishOptionsForRow(row: RecoveryBatchRow): GuidedFinish[] {
  const { preview } = row;
  if (row.launchKind === "postgres_cluster" || !row.startAfterRestore) return ["files"];
  switch (preview.status) {
    case "ready":
      if (preview.preview.portsAvailable === false || preview.preview.platformCompatible === false) return ["files"];
      return preview.preview.composeAvailable ? ["compose", "engine", "files"] : ["engine", "files"];
    case "unknown":
    case "loading":
      return ["engine", "files"];
    case "skipped":
    case "not_checked":
      return ["files"];
  }
}

/**
 * Unified single- and multi-task application recovery wizard.
 * Flow: select → check (individual guided + joint POST /recovery-batches/preflight) → confirm → result.
 */
export function RecoveryBatchWizard({ initialTaskIds, onClose }: RecoveryBatchWizardProps) {
  const { t } = useTranslation();
  const fieldId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const addTaskSelectRef = useRef<HTMLSelectElement>(null);
  const pendingFocusAfterRemoveRef = useRef(false);
  const confirmButtonRef = useRef<HTMLButtonElement>(null);
  const isPhone = usePhoneLayout();
  const inventory = useRecoveryBatchPoints(true);
  const batch = useRecoveryBatch(initialTaskIds, inventory.tasks, inventory.pointsByTask);
  const [addTaskId, setAddTaskId] = useState("");
  const [selectedNodeNames, setSelectedNodeNames] = useState<ReadonlyMap<number, string>>(() => new Map());
  const [expandedMobileIds, setExpandedMobileIds] = useState<ReadonlySet<number>>(() => (
    initialTaskIds.length > 0 ? new Set([initialTaskIds[0]]) : new Set()
  ));

  useEffect(() => {
    headingRef.current?.focus();
  }, [batch.step]);

  useEffect(() => {
    if (!pendingFocusAfterRemoveRef.current) return;
    pendingFocusAfterRemoveRef.current = false;
    const select = addTaskSelectRef.current;
    if (select && !select.disabled) {
      select.focus();
    } else {
      headingRef.current?.focus();
    }
  }, [batch.rows.length]);

  const rememberNodeName = (nodeId: number, name: string) => {
    if (name.trim() === "") return;
    setSelectedNodeNames((prev) => {
      if (prev.get(nodeId) === name) return prev;
      const next = new Map(prev);
      next.set(nodeId, name);
      return next;
    });
  };

  const nodeNameById = new Map<number, string>();
  for (const task of inventory.tasks) {
    if (task.nodeName.trim() !== "") nodeNameById.set(task.nodeId, task.nodeName);
  }
  for (const row of batch.rows) {
    if (row.sourceNodeName.trim() !== "") nodeNameById.set(row.sourceNodeId, row.sourceNodeName);
    if (row.selectedPoint && row.selectedPoint.producingNodeName.trim() !== "") {
      nodeNameById.set(row.selectedPoint.producingNodeId, row.selectedPoint.producingNodeName);
    }
  }
  for (const [id, name] of selectedNodeNames) {
    nodeNameById.set(id, name);
  }
  const summaryNodes: RecoveryTargetNode[] = Array.from(nodeNameById, ([id, name]) => ({ id, name, host: "" }));

  const stepIndex = STEPS.indexOf(batch.step);
  const selectedIds = new Set(batch.rows.map((row) => row.taskId));
  const addableTasks = inventory.tasks.filter((task) => !selectedIds.has(task.id));
  const anyExpired = batch.anyExpired;
  const orderedResult = orderBatchRowsForExecution(batch.rows);
  const orderedForConfirm = orderedResult.status === "ok" ? orderedResult.ordered : batch.rows;
  const portGroups = batch.step === "confirm" ? orderedForConfirm.flatMap((row) => {
    if (!row.databaseTarget || row.targetNodeId === null || row.preview.status !== "ready" || !row.preview.preview.applicationPorts) return [];
    const node = nodeNameById.get(row.targetNodeId) ?? `#${row.targetNodeId}`;
    return [{ label: `${row.taskName} #${row.taskId} · ${node}`, ports: row.preview.preview.applicationPorts }];
  }) : [];
  const publishesPorts = portGroups.some((group) => group.ports.length > 0);

  const liveAnnouncement = batch.announcement
    ? t(`${B}.announcements.${batch.announcement}`)
    : t(`${B}.announcements.step${batch.step.charAt(0).toUpperCase()}${batch.step.slice(1)}`);

  const toggleMobileCard = (taskId: number) => {
    setExpandedMobileIds((prev) => {
      const next = new Set(prev);
      if (next.has(taskId)) next.delete(taskId);
      else next.add(taskId);
      return next;
    });
  };

  const handleAddTask = () => {
    const id = Number(addTaskId);
    const task = addableTasks.find((item) => item.id === id);
    if (!task) return;
    batch.addTask(task);
    setExpandedMobileIds((prev) => new Set(prev).add(task.id));
    setAddTaskId("");
  };

  const handleRemoveTask = (taskId: number) => {
    if (batch.checking || batch.starting) return;
    pendingFocusAfterRemoveRef.current = true;
    batch.removeTask(taskId);
  };

  const resultCounts = { completed: 0, failed: 0, unknown: 0, waiting: 0 };
  if (batch.step === "result") {
    for (const row of batch.rows) {
      const status = batchResultStatus(row);
      if (status === "completed" || status === "unknown" || status === "failed") resultCounts[status]++;
      else resultCounts.waiting++;
    }
  }

  return (
    <DataSurface aria-labelledby={`${fieldId}-title`} className="min-w-0">
      <DataSurfaceHeader
        title={<span id={`${fieldId}-title`}>{t(`${B}.title`)}</span>}
        description={<span className="block max-w-3xl">{t(`${B}.description`)}</span>}
        headingLevel="h2"
        actions={(
          <Button type="button" variant="outline" size="sm" className="recovery-batch-compact-action" onClick={onClose} disabled={batch.checking || batch.starting}>
            <X className="mr-1 size-4" aria-hidden />
            {t(`${B}.close`)}
          </Button>
        )}
      />
      <DataSurfaceContent className="space-y-5">
        <div role="status" aria-live="polite" aria-atomic="true" className="sr-only">
          {liveAnnouncement}
        </div>

        <Stepper
          aria-label={t(`${B}.stepsLabel`)}
          steps={STEPS.map((key) => t(`${B}.steps.${key}`))}
          current={stepIndex}
        />

        <StepUpPrerequisiteNotice />

        {batch.step === "select" || batch.step === "check" ? (
          <section className="space-y-4">
            <h3
              ref={headingRef}
              tabIndex={-1}
              className="rounded-sm text-sm font-semibold text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              {t(`${B}.steps.${batch.step}`)}
            </h3>

            {inventory.status === "loading" ? (
              <p className="flex items-center gap-2 text-sm text-muted-foreground">
                <Loader2 className="size-4 animate-spin motion-reduce:animate-none" aria-hidden />
                {t(`${B}.inventory.loading`)}
              </p>
            ) : inventory.status === "error" ? (
              <InlineAlert tone="critical" live={false}>
                <span className="block">{t(`${B}.inventory.error`)}</span>
                <Button type="button" size="sm" variant="outline" className="recovery-batch-compact-action mt-2" onClick={inventory.retry}>
                  {t("common.retry")}
                </Button>
              </InlineAlert>
            ) : null}

            {inventory.partialPointsError ? (
              <InlineAlert tone="warning" live={false}>
                {t(`${B}.inventory.partialError`)}
              </InlineAlert>
            ) : null}

            {batch.resumeId !== null ? (
              <InlineAlert tone="info" live={false}>
                <p>{t(`${B}.check.resumeHint`)}</p>
                <Button type="button" variant="outline" className="recovery-batch-compact-action mt-2" disabled={batch.checking} onClick={batch.returnToResults}>
                  {t(`${B}.check.results`)}
                </Button>
              </InlineAlert>
            ) : inventory.status === "ready" ? (
              <div className="flex flex-wrap items-end gap-2">
                <label className="grid min-w-[14rem] flex-1 gap-1 text-xs font-medium">
                  {t(`${B}.inventory.addTaskLabel`)}
                  <select
                    ref={addTaskSelectRef}
                    value={addTaskId}
                    disabled={batch.checking || batch.rows.length >= RECOVERY_BATCH_MAX_ITEMS || addableTasks.length === 0}
                    onChange={(event) => setAddTaskId(event.target.value)}
                    className={FIELD_CLASS}
                  >
                    <option value="">
                      {addableTasks.length === 0
                        ? t(`${B}.inventory.noTasksAvailable`)
                        : t(`${B}.inventory.addTaskPlaceholder`)}
                    </option>
                    {addableTasks.map((task) => (
                      <option key={task.id} value={String(task.id)}>
                        {`${task.name || task.policyName} (#${task.id}) · ${task.nodeName}`}
                      </option>
                    ))}
                  </select>
                </label>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="recovery-batch-compact-action"
                  disabled={!addTaskId || batch.checking || batch.rows.length >= RECOVERY_BATCH_MAX_ITEMS}
                  onClick={handleAddTask}
                >
                  <Plus className="mr-1 size-4" aria-hidden />
                  {t(`${B}.inventory.addTaskButton`)}
                </Button>
                {batch.rows.length >= RECOVERY_BATCH_MAX_ITEMS ? (
                  <p className="text-xs text-muted-foreground">
                    {t(`${B}.inventory.limitReached`, { max: RECOVERY_BATCH_MAX_ITEMS })}
                  </p>
                ) : null}
              </div>
            ) : null}

            {batch.cycleTaskIds.length > 0 ? (
              <InlineAlert tone="critical" live={false}>
                {t(`${B}.check.cycleNotice`, { tasks: batch.cycleTaskIds.map((id) => `#${id}`).join(", ") })}
              </InlineAlert>
            ) : batch.batchStatus === "stale" && batch.resumeId === null ? (
              <InlineAlert tone="warning" live={false}>{t(`${B}.check.staleNotice`)}</InlineAlert>
            ) : batch.batchStatus === "ready" ? (
              <InlineAlert tone="success" live={false}>
                {t(`${B}.check.readySummary`, { count: batch.rows.length })}
              </InlineAlert>
            ) : batch.batchStatus === "blocked" ? (
              <InlineAlert tone="critical" live={false}>{t(`${B}.check.blockedSummary`)}</InlineAlert>
            ) : batch.batchStatus === "error" && batch.batchError !== null ? (
              <InlineAlert tone="critical" live={false}>
                {t(`${B}.check.errorSummary`, { error: t(`${B}.check.batchError.${batch.batchError}`) })}
              </InlineAlert>
            ) : null}

            {batch.rows.length === 0 ? (
              <p className="rounded-lg border border-dashed border-border p-6 text-center text-sm text-muted-foreground">
                {t(`${B}.inventory.emptyRows`)}
              </p>
            ) : (
              !isPhone ? (
                <div
                  role="region"
                  // Keyboard focus enables native horizontal scrolling.
                  // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
                  tabIndex={0}
                  aria-label={t(`${B}.regionLabel`)}
                  className="overflow-x-auto rounded-lg border border-border bg-card focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
                >
                  <table className="w-full border-separate border-spacing-0 text-left text-sm [&_td]:border-b [&_td]:border-border [&_th]:border-b [&_th]:border-border">
                    <thead>
                      <tr className="bg-secondary text-mini uppercase tracking-wide text-muted-foreground">
                        <th scope="col" className="recovery-batch-col-task px-3 py-2">{t(`${B}.columns.task`)}</th>
                        <th scope="col" className="recovery-batch-col-target px-3 py-2">{t(`${B}.columns.point`)} · {t(`${B}.columns.target`)}</th>
                        <th scope="col" className="recovery-batch-col-status px-3 py-2">{t(`${B}.columns.status`)}</th>
                        <th scope="col" className="w-[1%] whitespace-nowrap px-3 py-2 text-right">{t(`${B}.columns.actions`)}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {batch.rows.map((row) => (
                        <tr key={row.taskId} className="align-top">
                          <td className="px-3 py-3">
                            <p className="break-words font-medium text-foreground">{row.taskName}</p>
                            <p className="text-xs text-muted-foreground">
                              #{row.taskId} · {row.sourceNodeName}
                            </p>
                          </td>
                          <td className="px-3 py-3">
                            <RowTargetControls
                              row={row}
                              points={inventory.pointsByTask.get(row.taskId) ?? []}
                              disabled={batch.checking}
                              onUpdate={batch.updateRow}
                              onRememberNodeName={rememberNodeName}
                              onLegacyClusterChange={batch.setLegacyClusterImport}
                              onRetirePlan={(id) => void batch.retireRowPlan(id)}
                            />
                          </td>
                          <td className="px-3 py-3">
                            <Badge tone={STATUS_TONE[row.checkStatus]}>
                              {t(`${B}.check.status.${row.checkStatus}`)}
                            </Badge>
                            {rowIssuesList(row, batch.previewBlockedIds.has(row.taskId), t)}
                          </td>
                          <td className="px-3 py-3 text-right">
                            <Button
                              type="button"
                              size="icon"
                              variant="ghost"
                              disabled={batch.checking || batch.resumeId !== null || row.checkStatus === "planning_unknown"}
                              aria-label={t(`${B}.fields.removeTask`, { name: row.taskName })}
                              onClick={() => handleRemoveTask(row.taskId)}
                            >
                              <Trash2 className="size-4" aria-hidden />
                            </Button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>

              ) : (
                <div className="space-y-3">
                  {batch.rows.map((row) => {
                    const expanded = expandedMobileIds.has(row.taskId);
                    const panelId = `${fieldId}-mobile-${row.taskId}`;
                    return (
                      <article key={row.taskId} className="rounded-lg border border-border bg-card">
                        <div className="flex items-start justify-between gap-2 p-2">
                          <button
                            type="button"
                            className="flex min-h-11 min-w-0 flex-1 items-center gap-2 rounded-sm px-1 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                            aria-expanded={expanded}
                            aria-controls={panelId}
                            aria-label={t(expanded ? `${B}.mobileToggleCollapse` : `${B}.mobileToggleExpand`, { name: row.taskName })}
                            onClick={() => toggleMobileCard(row.taskId)}
                          >
                            {expanded
                              ? <ChevronDown className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                              : <ChevronRight className="size-4 shrink-0 text-muted-foreground" aria-hidden />}
                            <span className="min-w-0 truncate text-sm font-medium text-foreground">{row.taskName}</span>
                          </button>
                          <div className="flex min-h-11 shrink-0 items-center pr-1">
                            <Badge tone={STATUS_TONE[row.checkStatus]}>
                              {t(`${B}.check.status.${row.checkStatus}`)}
                            </Badge>
                          </div>
                        </div>
                        <div className="space-y-0.5 px-3 pb-3 pl-9 text-xs text-muted-foreground">
                          <p className="break-words">{rowPointTimeText(row, t(`${B}.inventory.noPoint`))}</p>
                          <p className="font-mono [overflow-wrap:anywhere]">
                            {rowTargetSummaryText(row, nodeNameById, t(`${B}.fields.nodePlaceholder`))}
                          </p>
                          {row.databaseTarget !== undefined ? (
                            <p className="font-mono [overflow-wrap:anywhere]">
                              {t(`${B}.split.summaryLine`, { target: [nodeNameById.get(row.databaseTarget.targetNodeId), row.databaseTarget.absoluteDestination].filter(Boolean).join(" · ") || t("backupAssets.guided.split.summaryPathPending") })}
                            </p>
                          ) : null}
                        </div>
                        <div id={panelId} hidden={!expanded} className="space-y-3 border-t border-border p-3">
                          <RowTargetControls
                            row={row}
                            points={inventory.pointsByTask.get(row.taskId) ?? []}
                            disabled={batch.checking}
                            onUpdate={batch.updateRow}
                            onRememberNodeName={rememberNodeName}
                            onLegacyClusterChange={batch.setLegacyClusterImport}
                            onRetirePlan={(id) => void batch.retireRowPlan(id)}
                          />
                          {rowIssuesList(row, batch.previewBlockedIds.has(row.taskId), t)}
                          <div className="flex justify-end">
                            <Button
                              type="button"
                              size="sm"
                              variant="outline"
                              className="recovery-batch-compact-action"
                              disabled={batch.checking || batch.resumeId !== null || row.checkStatus === "planning_unknown"}
                              onClick={() => handleRemoveTask(row.taskId)}
                            >
                              <Trash2 className="mr-1 size-3.5" aria-hidden />
                              {t(`${B}.fields.removeTask`, { name: row.taskName })}
                            </Button>
                          </div>
                        </div>
                      </article>
                    );
                  })}
                </div>
              )
            )}

            <div className="flex flex-wrap items-center justify-end gap-2 border-t border-border pt-3">
              <Button
                type="button"
                variant="outline"
                className="min-h-11 md:min-h-9"
                loading={batch.checking}
                disabled={!batch.canCheck}
                onClick={() => void batch.runChecks()}
              >
                {t(batch.batchStatus === "idle" ? `${B}.check.runButton` : `${B}.check.recheckButton`)}
              </Button>
              <Button
                type="button"
                className="min-h-11 md:min-h-9"
                disabled={!batch.canProceedToConfirm}
                onClick={() => batch.setStep("confirm")}
              >
                {t(`${B}.check.proceedButton`)}
              </Button>
            </div>
          </section>
        ) : null}

        {batch.step === "confirm" ? (
          <section className="space-y-4">
            <h3
              ref={headingRef}
              tabIndex={-1}
              className="rounded-sm text-sm font-semibold text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
            >
              {t(`${B}.confirm.title`)}
            </h3>

            <InlineAlert tone="info" live={false}>
              <p>{t(`${B}.confirm.sequentialNote`)}</p>
              <p className="mt-1">{t(batch.rows.some((row) => row.databaseTarget) ? `${B}.split.scheduleNote` : `${B}.confirm.noFollowupNote`)}</p>
            </InlineAlert>

            {batch.cycleTaskIds.length > 0 ? (
              <InlineAlert tone="critical" live={false}>
                {t(`${B}.check.cycleNotice`, { tasks: batch.cycleTaskIds.map((id) => `#${id}`).join(", ") })}
              </InlineAlert>
            ) : null}
            {batch.batchStatus === "stale" ? (
              <InlineAlert tone="warning" live={false}>{t(`${B}.confirm.staleNotice`)}</InlineAlert>
            ) : null}
            {anyExpired ? (
              <InlineAlert tone="warning" live={false}>{t(`${B}.confirm.expiredNotice`)}</InlineAlert>
            ) : null}

            <div className="space-y-3">
              {orderedForConfirm.map((row) => {
                const options = finishOptionsForRow(row);
                const available = row.preview.status === "ready" ? row.preview.preview.availableBytes : null;
                const portConflict = row.preview.status === "ready" && row.preview.preview.portsAvailable === false;
                return (
                  <article key={row.taskId} className="space-y-3 rounded-lg border border-border bg-muted/25 p-4">
                    <div className="flex flex-wrap items-start justify-between gap-2">
                      <div className="min-w-0 space-y-0.5">
                        <h4 className="break-words text-sm font-semibold text-foreground">
                          {row.taskName} <span className="font-mono text-xs text-muted-foreground">#{row.taskId}</span>
                        </h4>
                        <p className="break-words text-xs text-muted-foreground">
                          {rowPointTimeText(row, t(`${B}.inventory.noPoint`))}
                        </p>
                        <p className="break-all font-mono text-xs text-muted-foreground">
                          {row.databaseTarget ? `${t("backupAssets.guided.split.summaryApp")} · ` : ""}
                          {rowTargetSummaryText(row, nodeNameById, t(`${B}.fields.nodePlaceholder`))}
                        </p>
                      </div>
                      <div className="text-xs text-muted-foreground sm:text-right">
                        {row.estimatedItems !== null && row.estimatedBytes !== null ? (
                          <p>{t(`${B}.confirm.entries`, { count: row.estimatedItems, size: formatBytes(row.estimatedBytes) })}</p>
                        ) : null}
                        <p>
                          {available !== null
                            ? t(row.databaseTarget !== undefined ? `${B}.split.appSpaceAvailable` : `${B}.confirm.spaceAvailable`, { available: formatBytes(available) })
                            : t(row.databaseTarget ? "backupAssets.guided.split.spaceSkipped" : `${B}.confirm.spaceUnknown`)}
                        </p>
                        {row.validUntil !== null ? (
                          <p>{t(`${B}.confirm.validUntil`, { time: formatTimeOnly(new Date(row.validUntil).toISOString()) })}</p>
                        ) : null}
                      </div>
                    </div>

                    {row.databaseTarget !== undefined ? (
                      <DatabaseTargetSummary
                        target={row.databaseTarget}
                        nodes={summaryNodes}
                        checked={row.checkStatus === "ready" && row.batchResult !== null && !row.batchResult.blocked && !anyExpired}
                      />
                    ) : null}
                    {rowIssuesList(row, batch.previewBlockedIds.has(row.taskId), t)}
                    {row.startAfterRestore && row.preview.status === "ready" ? <GuidedImageFacts preview={row.preview.preview} /> : null}

                    {row.databaseTarget !== undefined ? (
                      <div className="space-y-1 text-xs text-muted-foreground">
                        <p>{t("backupAssets.guided.split.ports.databaseNone")}</p>
                        {row.preview.status === "ready" && row.preview.preview.applicationPorts?.length === 0 ? (
                          <p>{t("backupAssets.guided.split.ports.none")}</p>
                        ) : null}
                        <p>{t(`${B}.split.authNote`)}</p>
                      </div>
                    ) : row.launchKind === "postgres_cluster" ? (
                      <LegacyClusterSelection
                        disabled={batch.starting || anyExpired}
                        value={row.legacyClusterImport}
                        onChange={(importCluster) => batch.setLegacyClusterImport(row.taskId, importCluster)}
                      />
                    ) : (
                      <>
                        {options.length > 1 || row.startAfterRestore ? (
                          <fieldset className="grid gap-2" disabled={batch.starting || anyExpired}>
                            <legend className="text-xs font-semibold text-foreground">
                              {t(`${B}.confirm.finishLabel`, { name: row.taskName })}
                            </legend>
                            <div className="flex flex-wrap gap-2">
                              {options.map((option) => (
                                <label
                                  key={option}
                                  className="recovery-batch-finish-option flex min-h-11 cursor-pointer items-center gap-2 rounded-md border border-border bg-background px-3 py-2 text-xs has-[:checked]:bg-primary/5 md:min-h-9"
                                >
                                  <input
                                    type="radio"
                                    name={`${fieldId}-finish-${row.taskId}`}
                                    value={option}
                                    checked={row.finish === option}
                                    onChange={() => batch.setFinish(row.taskId, option)}
                                    className="shrink-0"
                                  />
                                  <span>{t(`${B}.confirm.finish.${option}`)}</span>
                                </label>
                              ))}
                            </div>
                            {portConflict ? (
                              <p className="text-xs text-[hsl(var(--warning-text))]">{t(`${B}.confirm.portsConflict`)}</p>
                            ) : null}
                            {row.finish === "engine" && row.preview.status !== "ready" ? (
                              <p className="text-xs text-[hsl(var(--warning-text))]">{t(`${B}.confirm.engineUnchecked`)}</p>
                            ) : null}
                          </fieldset>
                        ) : null}

                        {row.finish === "compose" ? (
                          <GuidedDatabaseScopeSelection
                            disabled={batch.starting || anyExpired}
                            value={row.databaseScope}
                            onChange={(scope) => batch.setDatabaseScope(row.taskId, scope)}
                          />
                        ) : null}
                      </>
                    )}
                  </article>
                );
              })}
            </div>

            {publishesPorts ? <ApplicationPortList id={`${fieldId}-ports`} groups={portGroups} batch /> : null}
            <div className="flex flex-wrap items-center justify-end gap-2 border-t border-border pt-3">
              <Button
                type="button"
                variant="outline"
                className="min-h-11 md:min-h-9"
                disabled={batch.starting}
                onClick={() => batch.setStep("check")}
              >
                {t(`${B}.backToCheck`)}
              </Button>
              {batch.batchStatus === "stale" || anyExpired ? (
                <Button
                  type="button"
                  variant="outline"
                  className="min-h-11 md:min-h-9"
                  loading={batch.checking}
                  disabled={!batch.canCheck}
                  onClick={() => void batch.runChecks()}
                >
                  {t(`${B}.check.recheckButton`)}
                </Button>
              ) : null}
              <Button
                ref={confirmButtonRef}
                type="button"
                aria-describedby={publishesPorts ? `${fieldId}-ports` : undefined}
                className="h-auto min-h-11 max-w-full whitespace-normal py-2 md:min-h-9"
                loading={batch.starting}
                disabled={!batch.canProceedToConfirm}
                onClick={() => void batch.startBatch(confirmButtonRef.current ?? undefined)}
              >
                {t(batch.starting ? `${B}.confirm.submitting` : publishesPorts ? "backupAssets.guided.split.ports.batchSubmit" : `${B}.confirm.submitButton`)}
              </Button>
            </div>
          </section>
        ) : null}

        {batch.step === "result" ? (
          <section className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h3
                ref={headingRef}
                tabIndex={-1}
                className="rounded-sm text-sm font-semibold text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                {t(`${B}.result.title`)}
              </h3>
              <p className="text-xs text-muted-foreground">{t(`${B}.result.summary`, resultCounts)}</p>
            </div>

            <div className="space-y-4">
              {batch.rows.map((row) => (
                <div key={row.taskId} className="grid min-w-0 gap-2">
                  <RecoveryBatchResultRow
                    row={row}
                    nodeNames={nodeNameById}
                    onCheckOutcome={(id) => void batch.checkRowOutcome(id)}
                    onDeliveryState={batch.setRowDeliveryState}
                    onFollowupChoiceChange={batch.setFollowupChoice}
                    onSubmitFollowup={(id, action) => void batch.submitFollowup(id, action)}
                    onCheckFollowup={(id) => void batch.checkFollowup(id)}
                  />
                  {row.execStatus === "rejected" && row.jobId === null ? (
                    <Button
                      className="min-h-11 justify-self-end"
                      variant="outline"
                      disabled={batch.starting}
                      onClick={() => {
                        setExpandedMobileIds(new Set([row.taskId]));
                        batch.resumeRow(row.taskId);
                      }}
                    >
                      {t(`${B}.check.resume`)} · {row.taskName}
                    </Button>
                  ) : null}
                </div>
              ))}
            </div>
          </section>
        ) : null}
      </DataSurfaceContent>
    </DataSurface>
  );
}
