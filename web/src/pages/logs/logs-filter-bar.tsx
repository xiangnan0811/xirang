import { useId } from "react";
import { useTranslation } from "react-i18next";
import { Download, FileText, Maximize2 } from "lucide-react";
import type { NodeRecord, TaskRecord } from "@/types/domain";
import { Select } from "@/components/ui/select";
import { Button } from "@/components/ui/button";
import { FilterPanel, FilterSummary } from "@/components/ui/filter-panel";
import { InlineAlert } from "@/components/ui/inline-alert";
import { SearchInput } from "@/components/ui/search-input";
import { cn } from "@/lib/utils";

export interface LogsFilterBarProps {
  /**
   * task: live task workbench (node/task selectors, live connection, progress, task error).
   * run: exact-run manual snapshot; only keyword, reset, export, fullscreen and summary render.
   */
  mode: "task" | "run";
  nodes: NodeRecord[];
  tasks: TaskRecord[];
  selectedNode: string;
  selectedTask: string;
  keyword: string;
  connected: boolean;
  connectionWarning: string | null;
  /** Progress value 0-100 for the focused task (or aggregate of running tasks) */
  progressValue: number;
  normalizedProgress: number;
  showProgress: boolean;
  /** The task list cannot confirm any progress right now. */
  progressUnknown?: boolean;
  filteredCount: number;
  totalCount: number;
  errorCode: string | undefined;
  taskListReady: boolean;
  logActionsDisabled: boolean;
  diagnosticDisabled: boolean;
  diagnosticDisabledReason?: string;
  onNodeChange: (value: string) => void;
  onTaskChange: (value: string) => void;
  onKeywordChange: (value: string) => void;
  onReset: () => void;
  onExport: () => void;
  onDiagnostic: () => void;
  onFullscreen: () => void;
}

export function LogsFilterBar({
  mode,
  nodes,
  tasks,
  selectedNode,
  selectedTask,
  keyword,
  connected,
  connectionWarning,
  progressValue,
  normalizedProgress,
  showProgress,
  progressUnknown = false,
  filteredCount,
  totalCount,
  errorCode,
  taskListReady,
  logActionsDisabled,
  diagnosticDisabled,
  diagnosticDisabledReason,
  onNodeChange,
  onTaskChange,
  onKeywordChange,
  onReset,
  onExport,
  onDiagnostic,
  onFullscreen,
}: LogsFilterBarProps) {
  const { t } = useTranslation();
  const diagnosticHintId = useId();
  const isTaskMode = mode === "task";
  const showDiagnosticHint = Boolean(diagnosticDisabled && diagnosticDisabledReason);

  return (
    <>
      <FilterPanel
        sticky={false}
        className="flex min-w-0 flex-wrap items-center gap-2.5 sm:gap-3"
      >
        {isTaskMode ? (
          <>
            <Select
              containerClassName="w-full min-w-0 sm:w-[140px]"
              className="truncate"
              aria-label={t("logs.nodeFilter")}
              value={selectedNode}
              onChange={(event) => onNodeChange(event.target.value)}
            >
              <option value="all">{t("logs.allNodes")}</option>
              {nodes.map((node) => (
                <option key={node.id} value={node.name}>
                  {node.name}
                </option>
              ))}
            </Select>

            <Select
              containerClassName="w-full min-w-0 sm:w-[220px]"
              className="truncate"
              aria-label={t("logs.taskFilter")}
              value={selectedTask}
              onChange={(event) => onTaskChange(event.target.value)}
            >
              <option value="all">{t("logs.allTasks")}</option>
              {selectedTask !== "all" && !tasks.some((task) => String(task.id) === selectedTask) && (
                <option value={selectedTask}>
                  {t(taskListReady ? "logs.unavailableTask" : "logs.taskIdLabel", { id: selectedTask })}
                </option>
              )}
              {tasks.map((task) => {
                const displayName = task.name?.trim() || task.policyName?.trim();
                return (
                  <option key={task.id} value={String(task.id)}>
                    {displayName ? `#${task.id} ${displayName}` : t("logs.taskIdLabel", { id: task.id })}
                  </option>
                );
              })}
            </Select>

            <div className="hidden items-center gap-3 border-r border-border/50 pr-2 sm:flex">
              <div
                className={cn(
                  "size-2.5 rounded-full shadow-sm",
                  connected ? "bg-success" : "bg-muted",
                )}
                title={connected ? t("logs.connected") : t("logs.disconnected")}
              />

              {showProgress ? (
                <div
                  className="flex items-center gap-2"
                  title={t("logs.taskProgress")}
                >
                  <span className="text-mini font-medium text-foreground/80">
                    {t("logs.progress", {
                      value: Number.isFinite(progressValue) ? progressValue : 0,
                    })}
                  </span>
                  <div
                    className="h-1.5 w-16 overflow-hidden rounded-full bg-muted"
                    role="progressbar"
                    aria-label={t("logs.taskProgressAriaLabel")}
                    aria-valuemin={0}
                    aria-valuemax={100}
                    aria-valuenow={normalizedProgress}
                  >
                    <div
                      className={cn(
                        "h-full transition-[width] duration-500",
                        normalizedProgress < 40
                          ? "bg-destructive"
                          : normalizedProgress < 70
                            ? "bg-warning"
                            : "bg-success",
                      )}
                      style={{ width: `${normalizedProgress}%` }}
                    />
                  </div>
                </div>
              ) : progressUnknown ? (
                <span className="text-mini font-medium text-muted-foreground">{t("logs.progressUnknown")}</span>
              ) : null}
            </div>
          </>
        ) : null}

        <div className="flex w-full min-w-0 flex-wrap items-center gap-2 sm:w-auto">
          <SearchInput
            containerClassName="min-w-[120px] flex-1 sm:w-[160px] sm:flex-none"
            className="w-full"
            aria-label={t("logs.keywordFilter")}
            value={keyword}
            placeholder={t("logs.searchPlaceholder")}
            onChange={(event) => onKeywordChange(event.target.value)}
          />

          <Button
            size="sm"
            variant="outline"
            className="whitespace-nowrap"
            onClick={onReset}
          >
            {t("logs.resetFilter")}
          </Button>

          <Button
            variant="outline"
            size="sm"
            className="whitespace-nowrap"
            disabled={logActionsDisabled}
            onClick={onExport}
          >
            <Download className="mr-1 size-3.5" aria-hidden="true" />
            {t("common.export")}
          </Button>

          <Button
            variant="outline"
            size="sm"
            className="whitespace-nowrap"
            disabled={diagnosticDisabled}
            aria-describedby={showDiagnosticHint ? diagnosticHintId : undefined}
            onClick={onDiagnostic}
          >
            <FileText className="mr-1 size-3.5" aria-hidden="true" />
            {t("logs.diagnostic.title")}
          </Button>

          <Button
            variant="outline"
            size="icon"
            className="size-8"
            aria-label={t("logs.fullscreen")}
            title={t("logs.fullscreenShort")}
            disabled={logActionsDisabled}
            onClick={onFullscreen}
          >
            <Maximize2 className="size-3.5" aria-hidden="true" />
          </Button>
        </div>
      </FilterPanel>

      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <FilterSummary
          filtered={filteredCount}
          total={totalCount}
          unit={t("logs.logUnit")}
        />
        {showDiagnosticHint ? (
          <p id={diagnosticHintId} className="text-xs text-muted-foreground">
            {diagnosticDisabledReason}
          </p>
        ) : null}
      </div>

      {isTaskMode ? (
        <div
          className={cn(
            "overflow-hidden transition-[opacity,max-height] duration-300 ease-in-out",
            connectionWarning ? "max-h-24 opacity-100" : "max-h-0 opacity-0",
          )}
          aria-hidden={!connectionWarning}
        >
          <InlineAlert tone="warning">{connectionWarning ?? ""}</InlineAlert>
        </div>
      ) : null}

      {isTaskMode && errorCode ? (
        <InlineAlert tone="critical">
          {t("logs.errorCodeLabel", { code: errorCode })}
        </InlineAlert>
      ) : null}

    </>
  );
}