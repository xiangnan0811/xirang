import { useTranslation } from "react-i18next";

import type { BackupGaIssueCode, BackupGaReadiness } from "@/lib/api/backup-ga-api";
import { cn } from "@/lib/utils";

import { BACKUP_ASSETS_ISSUE_TONE, unavailableTaskCapabilities } from "./backup-assets-status-model";

const TONE_TEXT = {
  critical: "text-[hsl(var(--destructive-text))]",
  warning: "text-[hsl(var(--warning-text))]",
  neutral: "text-muted-foreground",
} as const;

/** Codes that only describe a task; its list row stays quiet and the execution history explains them. */
const DETAIL_ONLY: Partial<Record<BackupGaIssueCode, true>> = { unsupported: true, shared_repository: true };

/** Impact on one task's file access and cleanup, kept apart from its backup result. Uses the page's single status read. */
export function TaskBackupFilesImpact({ codes, status, detailed = false, className }: {
  codes: readonly BackupGaIssueCode[] | undefined;
  status?: BackupGaReadiness | null;
  /** Execution history: include descriptive codes and what is currently unavailable. */
  detailed?: boolean;
  className?: string;
}) {
  const { t } = useTranslation();
  const shown = (codes ?? []).filter((code) => detailed || !DETAIL_ONLY[code]);
  if (shown.length === 0) return null;
  // Nothing about a command task is a backup file, so a list of missing features would only mislead.
  const unavailable = detailed && !shown.includes("unsupported") ? unavailableTaskCapabilities(shown, status ?? null) : [];
  return (
    <div className={cn("space-y-0.5 text-xs", className)} data-testid="task-backup-files-impact">
      {shown.map((code) => (
        <p key={code} data-issue={code} className={cn("break-words", TONE_TEXT[BACKUP_ASSETS_ISSUE_TONE[code]])}>
          {t(`backupAssets.service.taskIssue.${code}`)}
        </p>
      ))}
      {unavailable.length > 0 ? (
        <p className="break-words text-muted-foreground">
          {t("backupAssets.service.taskUnavailable", {
            capabilities: unavailable
              .map((capability) => t(`backupAssets.service.capability.${capability}`))
              .join(t("backupAssets.service.listSeparator")),
          })}
        </p>
      ) : null}
    </div>
  );
}
