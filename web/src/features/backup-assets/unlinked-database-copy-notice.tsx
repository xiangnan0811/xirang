import { useEffect, useRef, useState } from "react";
import { DatabaseBackup } from "lucide-react";
import { useTranslation } from "react-i18next";

import { DatabaseRepairDialog } from "@/components/database-repair-dialog";
import { Button } from "@/components/ui/button";
import { restoreConnectedDialogOpener } from "@/components/ui/dialog-opener";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useTasksContextOptional } from "@/context/tasks-context.hooks";
import { databaseRepairTargets, useDatabaseRepairPreviews } from "@/hooks/use-database-repair-previews";

export interface UnlinkedDatabaseCopyNoticeProps {
  token: string | null;
  /** Limits the notice to one node. Omit it when no backup source exists at all. */
  nodeId?: number;
}

/**
 * Explains old database backup files that the source pickers cannot list because they were never
 * linked to a recovery point. Renders nothing until the server reports such a file.
 */
export function UnlinkedDatabaseCopyNotice({ token, nodeId }: UnlinkedDatabaseCopyNoticeProps) {
  const { t } = useTranslation();
  const context = useTasksContextOptional();
  const [openTaskId, setOpenTaskId] = useState<number | null>(null);
  const openerRef = useRef<HTMLElement | null>(null);
  const tasksLoaded = context?.tasksLoaded;
  const refreshTasks = context?.refreshTasks;

  // The Files page can be the first page of a session, before any other page has loaded the tasks.
  useEffect(() => {
    if (tasksLoaded === false) void refreshTasks?.();
  }, [refreshTasks, tasksLoaded]);

  const tasks = (context?.tasks ?? []).filter((task) => nodeId === undefined || task.nodeId === nodeId);
  const { previews, applyPreview } = useDatabaseRepairPreviews(token, databaseRepairTargets(tasks));
  const copies = tasks.flatMap((task) => {
    const preview = previews.get(task.id);
    return typeof preview === "object" && preview.oldCopy
      ? [{ id: task.id, name: task.name || task.policyName, status: preview.oldCopy.status }]
      : [];
  });
  const openCopy = copies.find((copy) => copy.id === openTaskId);

  if (copies.length === 0) return null;
  return (
    <>
      <InlineAlert tone="info" title={t("databaseRepair.files.title")} className="m-3">
        <p>{t("databaseRepair.files.description")}</p>
        <ul className="mt-2 space-y-2">
          {copies.map((copy) => (
            <li key={copy.id} className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="min-w-0 break-words text-foreground">
                {t("databaseRepair.files.item", {
                  name: copy.name,
                  status: t(`databaseRepair.oldCopy.status.${copy.status}`),
                })}
              </span>
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="touch-target min-h-11 lg:min-h-8"
                onClick={(event) => {
                  openerRef.current = event.currentTarget;
                  setOpenTaskId(copy.id);
                }}
              >
                <DatabaseBackup className="mr-1 size-3.5" aria-hidden />
                {t("databaseRepair.action.oldCopy")}
                <span className="sr-only">{copy.name}</span>
              </Button>
            </li>
          ))}
        </ul>
      </InlineAlert>
      {openCopy ? (
        <DatabaseRepairDialog
          open
          onOpenChange={(open) => {
            if (!open) setOpenTaskId(null);
          }}
          taskId={openCopy.id}
          taskName={openCopy.name}
          token={token}
          onUpdated={(preview, relatedTaskIds) => {
            applyPreview(preview, relatedTaskIds);
            void refreshTasks?.();
          }}
          onCloseAutoFocus={(event) => restoreConnectedDialogOpener(event, openerRef.current)}
        />
      ) : null}
    </>
  );
}
