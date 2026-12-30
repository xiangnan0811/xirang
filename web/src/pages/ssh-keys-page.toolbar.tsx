import { useTranslation } from "react-i18next";
import {
  Download,
  LayoutGrid,
  List,
  RefreshCw,
  Trash2,
  Upload,
} from "lucide-react";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import type { SSHKeysPageState, ViewMode } from "@/pages/ssh-keys-page.state";

// ---------------------------------------------------------------------------
// Props
// ---------------------------------------------------------------------------

export type SSHKeysToolbarProps = Pick<
  SSHKeysPageState,
  | "viewMode"
  | "setViewMode"
  | "selectedIds"
  | "allVisibleSelected"
  | "toggleSelectAllVisible"
  | "clearSelection"
  | "setBatchImportOpen"
  | "setExportOpen"
  | "openRotationWizard"
  | "canManageSSHKeys"
>;

export interface SSHKeysToolbarExtraProps extends SSHKeysToolbarProps {
  /** 批量删除回调，由父组件注入 */
  onBulkDelete?: () => void;
}

// ---------------------------------------------------------------------------
// Component
// ---------------------------------------------------------------------------

export function SSHKeysToolbar({
  viewMode,
  setViewMode,
  selectedIds,
  setBatchImportOpen,
  setExportOpen,
  openRotationWizard,
  canManageSSHKeys,
  onBulkDelete,
}: SSHKeysToolbarExtraProps) {
  const { t } = useTranslation();
  const selectedCount = selectedIds.size;

  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      {/* ---------- 左侧操作按钮 ---------- */}
      <div className="flex flex-wrap items-center gap-2">
        {canManageSSHKeys ? (
          <Button
            variant="outline"
            size="sm"
            className="shrink-0"
            onClick={() => setBatchImportOpen(true)}
          >
            <Upload className="mr-1 size-3.5" />
            {t("sshKeys.batchImport")}
          </Button>
        ) : null}
        <Button
          variant="outline"
          size="sm"
          className="shrink-0"
          onClick={() => setExportOpen(true)}
        >
          <Download className="mr-1 size-3.5" />
          {t("sshKeys.exportPublicKeys")}
        </Button>
        {canManageSSHKeys ? (
          <Button
            variant="ghost"
            size="sm"
            className="shrink-0"
            onClick={(event) => openRotationWizard(undefined, event.currentTarget)}
          >
            <RefreshCw className="mr-1 size-3.5" />
            {t("sshKeys.rotateKeys")}
          </Button>
        ) : null}

        {/* 选中项操作 */}
        {selectedCount > 0 && (
          <>
            <div className="hidden h-6 w-px bg-border md:block" aria-hidden="true" />
            {canManageSSHKeys ? (
              <Button
                variant="outline"
                size="sm"
                className="shrink-0 border-destructive/40 text-[hsl(var(--destructive-text))] hover:bg-destructive/10"
                onClick={onBulkDelete}
              >
                <Trash2 className="mr-1 size-3.5" aria-hidden />
                {t("sshKeys.batchDelete")}
              </Button>
            ) : null}
            <span className="text-xs text-muted-foreground">
              {t("sshKeys.selectedCount", { count: selectedCount })}
            </span>
          </>
        )}
      </div>

      {/* ---------- 右侧视图切换 ---------- */}
      <div
        className="hidden items-center gap-1 rounded-lg border border-border bg-background p-1 md:inline-flex"
        role="radiogroup"
        aria-label={t("sshKeys.viewToggleGroup")}
      >
        <Button
          type="button"
          size="sm"
          variant="ghost"
          role="radio"
          aria-checked={viewMode === "table"}
          aria-label={t("sshKeys.viewTable")}
          className={cn(viewMode === "table" && "bg-accent font-medium text-foreground")}
          onClick={() => setViewMode("table" as ViewMode)}
        >
          <List className={cn("size-4", viewMode === "table" ? "" : "mr-1")} aria-hidden />
          {viewMode !== "table" && t("sshKeys.viewTable")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          role="radio"
          aria-checked={viewMode === "cards"}
          aria-label={t("sshKeys.viewCards")}
          className={cn(viewMode === "cards" && "bg-accent font-medium text-foreground")}
          onClick={() => setViewMode("cards" as ViewMode)}
        >
          <LayoutGrid className={cn("size-4", viewMode === "cards" ? "" : "mr-1")} aria-hidden />
          {viewMode !== "cards" && t("sshKeys.viewCards")}
        </Button>
      </div>
    </div>
  );
}
