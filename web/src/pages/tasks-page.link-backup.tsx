import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { Button } from "@/components/ui/button";
import type { BackupGaIssueCode } from "@/lib/api/backup-ga-api";
import { cn } from "@/lib/utils";
import { backupRisk, taskBackupLinkState } from "@/pages/tasks-page.utils";
import { BACKUP_ASSETS_STATUS_HREF } from "@/features/backup-assets/backup-assets-status-model";
import type { TaskRecord } from "@/types/domain";

/** The way out of a blocked, unlinked Rsync task, shown under the problem it resolves. Nothing for any other task. */
export function TaskLinkBackupAction({ task, codes, canConnectTaskPreview, disabled = false, onLink, className }: {
  task: TaskRecord;
  codes: readonly BackupGaIssueCode[] | undefined;
  canConnectTaskPreview: boolean;
  disabled?: boolean;
  onLink: (task: TaskRecord, opener: EventTarget | null) => void;
  className?: string;
}) {
  const { t } = useTranslation();
  const state = taskBackupLinkState(task, codes, canConnectTaskPreview);
  if (state === null) {
    const risk = backupRisk(codes);
    if (!risk) return null;
    return (
      <p className={cn("break-words text-xs text-muted-foreground", className)}>
        {t(`tasks.storageReview.${risk}Help`)}{" "}
        <Link className="text-primary underline" to={BACKUP_ASSETS_STATUS_HREF}>{t("tasks.storageReview.check")}</Link>
      </p>
    );
  }
  if (state === "settling") {
    return <p className={cn("break-words text-xs text-muted-foreground", className)}>{t("tasks.linkBackupSettling")}</p>;
  }
  return (
    <div className={className}>
      <Button
        type="button"
        size="sm"
        variant="outline"
        className="h-auto min-h-8 max-w-full whitespace-normal px-2.5 py-1 text-left"
        // Once linked this button is gone; the shared key lets focus return to the task's own menu.
        data-task-actions-trigger={task.id}
        disabled={disabled}
        onClick={(event) => onLink(task, event.currentTarget)}
      >
        <span>
          {t("tasks.linkBackup")}
          <span className="sr-only">{t("tasks.linkBackupTaskSuffix", { name: task.name || task.policyName, id: task.id })}</span>
        </span>
      </Button>
    </div>
  );
}
