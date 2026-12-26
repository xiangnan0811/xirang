import { AlertTriangle, Info, ShieldAlert } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";

import { Button } from "@/components/ui/button";
import { useTasksContextOptional } from "@/context/tasks-context.hooks";
import type { BackupGaIssue } from "@/lib/api/backup-ga-api";
import { cn } from "@/lib/utils";

import {
  BACKUP_ASSETS_ISSUE_TONE,
  BACKUP_ASSETS_SETTINGS_HREF,
  backupAssetsTasksHref,
  sortBackupAssetsIssues,
} from "./backup-assets-status-model";

const TONE_ICON = { critical: ShieldAlert, warning: AlertTriangle, neutral: Info } as const;
const TONE_CLASS = {
  critical: "text-destructive",
  warning: "text-warning",
  neutral: "text-muted-foreground",
} as const;
const MAX_NAMED_TASKS = 5;

/** What needs attention, who is affected and where to act. `retry` has no link: the owner of the list offers it once. */
export function BackupAssetsIssueList({ issues, label, className }: {
  issues: readonly BackupGaIssue[];
  label: string;
  className?: string;
}) {
  const { t } = useTranslation();
  const tasks = useTasksContextOptional()?.tasks ?? [];
  if (issues.length === 0) return null;
  const taskLabel = (id: number) => {
    const task = tasks.find((candidate) => candidate.id === id);
    const name = task?.name || task?.policyName;
    return name ? `${name} (#${id})` : `#${id}`;
  };

  return (
    <ul aria-label={label} className={cn("divide-y divide-border", className)}>
      {sortBackupAssetsIssues(issues).map((issue, index) => {
        const tone = BACKUP_ASSETS_ISSUE_TONE[issue.code];
        const Icon = TONE_ICON[tone];
        const target = issue.action === "tasks"
          ? { to: backupAssetsTasksHref(issue.taskIds), key: "backupAssets.service.openTasks" }
          : issue.action === "repositories"
            ? { to: "/app/backups/data?view=repositories", key: "backupAssets.service.openRepositories" }
            : issue.action === "settings"
              ? { to: BACKUP_ASSETS_SETTINGS_HREF, key: "backupAssets.service.openSettings" }
              : null;
        const title = t(`backupAssets.service.issue.${issue.code}.title`);
        const hidden = issue.taskIds.length - MAX_NAMED_TASKS;
        return (
          <li
            key={`${issue.code}-${index}`}
            data-issue={issue.code}
            className="flex flex-col gap-2 py-3 first:pt-0 last:pb-0 sm:flex-row sm:items-start sm:justify-between sm:gap-4"
          >
            <div className="flex min-w-0 items-start gap-2.5">
              <Icon className={cn("mt-0.5 size-4 shrink-0", TONE_CLASS[tone])} aria-hidden />
              <div className="min-w-0 text-sm">
                <p className="font-medium text-foreground">{title}</p>
                <p className="mt-0.5 max-w-3xl leading-6 text-muted-foreground">
                  {t(`backupAssets.service.issue.${issue.code}.description`)}
                </p>
                {issue.taskIds.length > 0 ? (
                  <p className="mt-0.5 break-words text-muted-foreground">
                    {t("backupAssets.service.affectedTasks", {
                      tasks: issue.taskIds.slice(0, MAX_NAMED_TASKS).map(taskLabel).join(t("backupAssets.service.listSeparator")),
                    })}
                    {hidden > 0 ? t("backupAssets.service.moreTasks", { count: hidden }) : null}
                  </p>
                ) : null}
              </div>
            </div>
            {target ? (
              <Button size="sm" variant="outline" className="touch-target min-h-11 shrink-0 self-start lg:min-h-8" asChild>
                <Link to={target.to}>
                  {t(target.key)}
                  <span className="sr-only">{title}</span>
                </Link>
              </Button>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}
