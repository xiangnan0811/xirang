import type { MouseEvent } from "react";
import { useTranslation } from "react-i18next";
import { Plus } from "lucide-react";
import { PageHero } from "@/components/ui/page-hero";
import { Button } from "@/components/ui/button";

export type TasksHeroProps = {
  totalCount: number;
  runningCount: number;
  pausedCount: number;
  selectedCount: number;
  statsUnavailable?: boolean;
  onCreate: (event: MouseEvent<HTMLButtonElement>) => void;
  canWriteTasks: boolean;
};

export function TasksHero({
  totalCount,
  runningCount,
  pausedCount,
  selectedCount,
  statsUnavailable = false,
  onCreate,
  canWriteTasks,
}: TasksHeroProps) {
  const { t } = useTranslation();
  const totalDisplay = statsUnavailable ? "—" : totalCount;
  const runningDisplay = statsUnavailable ? "—" : runningCount;
  const pausedDisplay = statsUnavailable ? "—" : pausedCount;

  return (
    <PageHero
      title={t("tasks.pageTitle")}
      subtitle={t("tasks.pageSubtitleDesc")}
      meta={
        <>
          <span className="tabular-nums">{t("tasks.heroMetaTotal", { count: totalDisplay })}</span>
          <span className="tabular-nums">{t("tasks.heroMetaRunning", { count: runningDisplay })}</span>
          <span className="tabular-nums">{t("tasks.heroMetaPaused", { count: pausedDisplay })}</span>
          {canWriteTasks ? (
            <span className="tabular-nums">{t("tasks.heroMetaSelected", { count: selectedCount })}</span>
          ) : null}
        </>
      }
      actions={canWriteTasks ? (
        <Button size="sm" onClick={onCreate}>
          <Plus className="size-4" aria-hidden="true" />
          {t("tasks.createTask")}
        </Button>
      ) : null}
    />
  );
}
