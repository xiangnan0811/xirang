import { ArchiveRestore, Download, Eye, X } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";

export interface AssetBulkBarProps {
  count: number;
  canExport?: boolean;
  canRecover?: boolean;
  onClear: () => void;
  onInspect: () => void;
  onExport?: () => void;
  onRecover?: () => void;
}

const ACTION_CLASS = "touch-target h-auto min-h-11 min-w-11 max-w-full gap-1.5 whitespace-normal text-left lg:min-h-8 lg:min-w-0";

export function AssetBulkBar({
  count,
  canExport = false,
  canRecover = false,
  onClear,
  onInspect,
  onExport,
  onRecover,
}: AssetBulkBarProps) {
  const { t } = useTranslation();
  if (count === 0) return null;
  const inspectLabel = t("backupAssets.actions.inspectSelected");
  const clearLabel = t("backupAssets.actions.clearSelection");
  return (
    <div className="flex min-h-11 shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-t border-border bg-secondary/35 px-3 py-1">
      <span role="status" aria-live="polite" className="mr-auto min-w-0 truncate text-xs font-medium tabular-nums">
        {t("backupAssets.selection.count", { count })}
      </span>
      <div className="flex min-w-0 max-w-full flex-wrap items-center justify-end gap-1.5">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className={ACTION_CLASS}
          disabled={count !== 1}
          aria-label={inspectLabel}
          title={inspectLabel}
          onClick={onInspect}
        >
          <Eye className="size-4" aria-hidden />
          <span className="hidden sm:inline">{inspectLabel}</span>
        </Button>
        {canExport && onExport ? (
          <Button type="button" variant="secondary" size="sm" className={ACTION_CLASS} onClick={onExport}>
            <Download className="size-4" aria-hidden />
            {t("backupAssets.actions.exportSelected")}
          </Button>
        ) : null}
        {canRecover && onRecover ? (
          <Button type="button" size="sm" className={ACTION_CLASS} onClick={onRecover}>
            <ArchiveRestore className="size-4" aria-hidden />
            {t("backupAssets.actions.recoverSelected")}
          </Button>
        ) : null}
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className={ACTION_CLASS}
          aria-label={clearLabel}
          title={clearLabel}
          onClick={onClear}
        >
          <X className="size-4" aria-hidden />
        </Button>
      </div>
    </div>
  );
}
