import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { ArrowRight, FolderSearch } from "lucide-react";
import { useAuth } from "@/context/auth-context.hooks";
import { isAuthTransitionActive } from "@/lib/api/core";
import { BACKUP_FILES_PATH } from "@/lib/backup-navigation";
import { formatTime, getTimeOfDay } from "@/lib/date-utils";
import { PageHero } from "@/components/ui/page-hero";
import { Button } from "@/components/ui/button";
import { NewBackupTaskLink } from "@/pages/tasks-page.hero";

export type OverviewHeroProps = {
  username?: string | null;
  scopeLabel?: string;
  updatedAt?: string;
  /** A current failure owns the page's one primary button, so creating a task steps back. */
  hasFailures?: boolean;
};

export function OverviewHero({ username, scopeLabel, updatedAt, hasFailures = false }: OverviewHeroProps) {
  const { t } = useTranslation();
  const { token, role, authTransitioning } = useAuth();
  const canOperateBackups = Boolean(token)
    && !authTransitioning
    && !isAuthTransitionActive()
    && (role === "admin" || role === "operator");
  const timeOfDay = getTimeOfDay();
  const firstName = (username ?? "").split(/[.\s@]/)[0] || (username ?? "");
  const greeting = t(`overview.greeting.${timeOfDay}`);
  const title = firstName
    ? t("overview.greetingWithName", { greeting, name: firstName })
    : t("overview.greetingNoName", { greeting });

  return (
    <PageHero
      title={title}
      meta={
        scopeLabel || updatedAt ? (
          <>
            {scopeLabel ? <span>{scopeLabel}</span> : null}
            {scopeLabel && updatedAt ? <span aria-hidden>·</span> : null}
            {updatedAt ? (
              <span>
                {t("overview.generatedAtLabel")}
                <time dateTime={updatedAt} title={formatTime(updatedAt)} className="tabular-nums">
                  {formatTime(updatedAt)}
                </time>
              </span>
            ) : null}
          </>
        ) : undefined
      }
      actions={
        <>
          {canOperateBackups ? (
            <>
              <NewBackupTaskLink showIcon variant={hasFailures ? "outline" : "default"} className="h-11 sm:h-8" />
              <Button asChild variant="outline" size="sm" className="h-11 sm:h-8">
                <Link to={BACKUP_FILES_PATH}>
                  <FolderSearch className="size-3.5" aria-hidden />
                  {t("overview.findBackupFiles")}
                </Link>
              </Button>
            </>
          ) : null}
          <Button asChild variant="outline" size="sm" className="h-11 sm:h-8">
            <Link to="/app/backups/overview">
              {t("overview.viewBackupHealth")}
              <ArrowRight className="size-3.5" aria-hidden />
            </Link>
          </Button>
        </>
      }
    />
  );
}
