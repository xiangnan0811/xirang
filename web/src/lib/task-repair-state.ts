import type { TaskRecord } from "@/types/domain";

/** 'ready' alone says nothing about whether a later backup failed. */
export function awaitingBackupAfterRepair(task: Pick<TaskRecord, "databaseRepair" | "status" | "hasActiveRun">): boolean {
  return task.databaseRepair?.state === "ready"
    && task.databaseRepair.lastFinishedRelation === "before_repair"
    && !task.hasActiveRun && task.status !== "running" && task.status !== "retrying";
}
