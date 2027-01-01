import { useTranslation } from "react-i18next";
import { CheckSquare, MoreHorizontal, Play, RotateCcw, Terminal } from "lucide-react";
import { Select } from "@/components/ui/select";
import { RECOVERY_BATCH_MAX_ITEMS } from "@/lib/api/recovery-batch-api";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { FilterPanel, FilterSummary } from "@/components/ui/filter-panel";
import { SearchInput } from "@/components/ui/search-input";
import { ViewModeToggle } from "@/components/ui/view-mode-toggle";
import type { TaskSortBy, TaskStatusFilter } from "@/pages/tasks-page.utils";
import type { NodeRecord } from "@/types/domain";

export type TasksFiltersProps = {
  statsUnavailable?: boolean;
  viewMode: "cards" | "list";
  onViewModeChange: (mode: "cards" | "list") => void;
  keyword: string;
  setKeyword: (value: string) => void;
  statusFilter: TaskStatusFilter;
  setStatusFilterRaw: (value: string) => void;
  nodeFilter: string;
  setNodeFilter: (value: string) => void;
  sortBy: TaskSortBy;
  setSortBy: (value: TaskSortBy) => void;
  nodes: NodeRecord[];
  filteredCount: number;
  totalCount: number;
  hasActiveFilters: boolean;
  resetFilters: () => void;
  canWriteTasks: boolean;
  canTriggerTasks: boolean;
  selectedCount: number;
  hiddenSelectedCount: number;
  hasVisibleTasks: boolean;
  allVisibleSelected: boolean;
  onToggleSelectAllVisible: (checked: boolean) => void;
  onKeepVisibleSelection: () => void;
  onClearSelection: () => void;
  onBatchTrigger: () => void;
  onBatchCommand: () => void;
  canRecover?: boolean;
  onBatchRecover?: () => void;
  selectedNodeCount: number;
  hasUnresolvedSelectedTasks: boolean;
};

export function TasksFilters({
  statsUnavailable = false,
  viewMode,
  onViewModeChange,
  keyword,
  setKeyword,
  statusFilter,
  setStatusFilterRaw,
  nodeFilter,
  setNodeFilter,
  sortBy,
  setSortBy,
  nodes,
  filteredCount,
  totalCount,
  hasActiveFilters,
  resetFilters,
  canWriteTasks,
  canTriggerTasks,
  selectedCount,
  hiddenSelectedCount,
  hasVisibleTasks,
  allVisibleSelected,
  onToggleSelectAllVisible,
  onKeepVisibleSelection,
  onClearSelection,
  onBatchTrigger,
  onBatchCommand,
  canRecover = false,
  onBatchRecover,
  selectedNodeCount,
  hasUnresolvedSelectedTasks,
}: TasksFiltersProps) {
  const { t } = useTranslation();

  return (
    <>
      <div className="flex flex-wrap items-center gap-1.5 md:gap-2">
        <ViewModeToggle
          className="hidden md:inline-flex"
          value={viewMode}
          onChange={onViewModeChange}
          groupLabel={t("tasks.viewToggleGroup")}
          cardsButtonLabel={t("tasks.viewCards")}
          listButtonLabel={t("tasks.viewList")}
        />
        {canWriteTasks || canTriggerTasks ? (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button type="button" size="sm" variant="outline">
                <MoreHorizontal className="mr-1 size-4" aria-hidden />
                {selectedCount > 0
                  ? t("tasks.batchWithCount", { count: selectedCount })
                  : t("tasks.batchLabel")}
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              <DropdownMenuItem
                disabled={!hasVisibleTasks}
                onClick={() => onToggleSelectAllVisible(!allVisibleSelected)}
              >
                <CheckSquare className="mr-2 size-4" aria-hidden />
                {allVisibleSelected ? t("tasks.deselectAllVisible") : t("tasks.selectAllVisible")}
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={selectedCount === 0}
                onClick={onClearSelection}
              >
                {t("tasks.clearSelection")}
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                disabled={selectedCount === 0 || !canTriggerTasks}
                onClick={onBatchTrigger}
              >
                <Play className="mr-2 size-3.5" aria-hidden />
                {t("tasks.triggerCount", { count: selectedCount })}
              </DropdownMenuItem>
              {canWriteTasks ? (
                <DropdownMenuItem disabled={hasUnresolvedSelectedTasks} onClick={onBatchCommand}>
                  <Terminal className="mr-2 size-3.5 shrink-0" aria-hidden />
                  <span className="max-w-64 whitespace-normal">
                    {t("nodes.batchCommandCount", { count: selectedNodeCount })}
                    {hasUnresolvedSelectedTasks ? (
                      <span className="block text-xs">{t("tasks.batchCommandUnresolvedSelection")}</span>
                    ) : null}
                  </span>
                </DropdownMenuItem>
              ) : null}
              {canRecover && onBatchRecover ? (
                <DropdownMenuItem
                  disabled={selectedCount === 0 || selectedCount > RECOVERY_BATCH_MAX_ITEMS}
                  onClick={onBatchRecover}
                >
                  <RotateCcw className="mr-2 size-3.5 shrink-0" aria-hidden />
                  <span className="max-w-64 whitespace-normal">
                    {t("backupAssets.batch.batchMenuRecover", { count: selectedCount })}
                    {selectedCount > RECOVERY_BATCH_MAX_ITEMS ? (
                      <span className="block text-xs">
                        {t("backupAssets.batch.batchMenuLimit", { max: RECOVERY_BATCH_MAX_ITEMS })}
                      </span>
                    ) : null}
                  </span>
                </DropdownMenuItem>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        ) : null}
        <Button
          type="button"
          size="sm"
          variant="outline"
          disabled={!hasActiveFilters}
          onClick={resetFilters}
        >
          {t("tasks.resetButton")}
        </Button>
      </div>

      <FilterPanel
        sticky={false}
        className="grid grid-cols-1 items-center gap-2 border-0 bg-transparent p-0 min-[360px]:grid-cols-2 md:grid-cols-3 md:gap-3 xl:grid-cols-[2fr_1fr_1fr_1fr]"
      >
        <SearchInput
          containerClassName="w-full min-[360px]:col-span-2 md:col-span-3 xl:col-span-1"
          placeholder={t("tasks.searchPlaceholder")}
          value={keyword}
          onChange={(event) => setKeyword(event.target.value)}
          aria-label={t("tasks.searchAriaLabel")}
        />

        <Select
          containerClassName="w-full"
          aria-label={t("tasks.statusFilterAriaLabel")}
          value={statusFilter}
          onChange={(event) => setStatusFilterRaw(event.target.value)}
        >
          <option value="all">{t("tasks.allStatus")}</option>
          <option value="attention">{t("tasks.statusAttention")}</option>
          <option value="active">{t("tasks.statusActive")}</option>
          <option value="pending">{t("tasks.statusPending")}</option>
          <option value="running">{t("tasks.statusRunning")}</option>
          <option value="retrying">{t("tasks.statusRetrying")}</option>
          <option value="success">{t("tasks.statusSuccess")}</option>
          <option value="failed">{t("tasks.statusFailed")}</option>
          <option value="warning">{t("tasks.statusWarning")}</option>
          <option value="canceled">{t("tasks.statusCanceled")}</option>
          <option value="skipped">{t("tasks.statusSkipped")}</option>
          <option value="paused">{t("tasks.statusPaused")}</option>
        </Select>

        <Select
          containerClassName="w-full"
          aria-label={t("tasks.nodeFilterAriaLabel")}
          value={nodeFilter}
          onChange={(event) => setNodeFilter(event.target.value)}
        >
          <option value="all">{t("tasks.allNodes")}</option>
          {nodes.map((node) => (
            <option key={node.id} value={String(node.id)}>
              {node.name}
            </option>
          ))}
        </Select>

        <Select
          containerClassName="w-full min-[360px]:col-span-2 md:col-span-1"
          aria-label={t("tasks.sortAriaLabel")}
          value={sortBy}
          onChange={(event) => setSortBy(event.target.value as TaskSortBy)}
        >
          <option value="attention_recent">{t("tasks.sortAttentionRecent")}</option>
          <option value="id_desc">{t("tasks.sortIdDesc")}</option>
          <option value="next_run_asc">{t("tasks.sortNextRunAsc")}</option>
          <option value="name_asc">{t("tasks.sortNameAsc")}</option>
        </Select>
      </FilterPanel>

      {!statsUnavailable || (canWriteTasks && hiddenSelectedCount > 0) ? (
        <div className="flex flex-wrap items-center justify-between gap-1.5 md:gap-2">
          {!statsUnavailable ? (
            <FilterSummary filtered={filteredCount} total={totalCount} unit={t("tasks.taskUnit")} />
          ) : null}
          {canWriteTasks && hiddenSelectedCount > 0 ? (
            <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground" role="status">
              <span>{t("tasks.hiddenSelectedHint", { count: hiddenSelectedCount })}</span>
              <Button
                type="button"
                variant="link"
                size="sm"
                className="h-auto p-0 text-xs"
                onClick={onKeepVisibleSelection}
              >
                {t("tasks.keepVisibleSelection")}
              </Button>
              <Button
                type="button"
                variant="link"
                size="sm"
                className="h-auto p-0 text-xs text-muted-foreground"
                onClick={onClearSelection}
              >
                {t("tasks.clearSelection")}
              </Button>
            </div>
          ) : null}
        </div>
      ) : null}
    </>
  );
}
