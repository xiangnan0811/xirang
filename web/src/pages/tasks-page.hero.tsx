import type { MouseEvent, Ref } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { Plus } from "lucide-react";
import { PageHero } from "@/components/ui/page-hero";
import { Button } from "@/components/ui/button";
import { CREATE_BACKUP_TASK_NAV_STATE } from "@/pages/tasks-page.utils";

export type NewBackupTaskLinkProps = {
  variant?: "default" | "outline";
  size?: "sm" | "default";
  className?: string;
  showIcon?: boolean;
};

export function NewBackupTaskLink({
  variant = "default",
  size = "sm",
  className,
  showIcon = false,
}: NewBackupTaskLinkProps) {
  const { t } = useTranslation();

  return (
    <Button asChild variant={variant} size={size} className={className}>
      <Link to="/app/tasks" state={CREATE_BACKUP_TASK_NAV_STATE}>
        {showIcon ? <Plus className="size-3.5" aria-hidden="true" /> : null}
        {t("backups.newBackup")}
      </Link>
    </Button>
  );
}

export type TasksHeroProps = {
  selectedCount: number;
  onCreate: (event: MouseEvent<HTMLButtonElement>) => void;
  canWriteTasks: boolean;
  createButtonRef?: Ref<HTMLButtonElement>;
};

export function TasksHero({
  selectedCount,
  onCreate,
  canWriteTasks,
  createButtonRef,
}: TasksHeroProps) {
  const { t } = useTranslation();

  return (
    <PageHero
      title={t("tasks.pageTitle")}
      meta={canWriteTasks && selectedCount > 0 ? (
        <span className="tabular-nums">{t("tasks.heroMetaSelected", { count: selectedCount })}</span>
      ) : undefined}
      actions={canWriteTasks ? (
        <Button ref={createButtonRef} size="sm" onClick={onCreate}>
          <Plus className="size-4" aria-hidden="true" />
          {t("tasks.createTask")}
        </Button>
      ) : null}
    />
  );
}
