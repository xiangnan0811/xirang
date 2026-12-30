import type { TFunction } from "i18next";
import type { TaskRecord } from "@/types/domain";

/** Names of the downstream tasks a successful run of each task may start, following enabled chains without cycles. */
export function followersByTask(tasks: readonly TaskRecord[]): ReadonlyMap<number, readonly string[]> {
  const direct = new Map<number, TaskRecord[]>();
  for (const task of tasks) {
    if (!task.dependsOnTaskId || task.archived || task.enabled === false || task.policyEnabled === false) continue;
    const children = direct.get(task.dependsOnTaskId);
    if (children) children.push(task);
    else direct.set(task.dependsOnTaskId, [task]);
  }
  const followers = new Map<number, string[]>();
  for (const task of tasks) {
    const start = direct.get(task.id);
    if (!start?.length) continue;
    const visited = new Set<number>([task.id]);
    const queue = [...start];
    const names: string[] = [];
    while (queue.length > 0) {
      const current = queue.shift()!;
      if (visited.has(current.id)) continue;
      visited.add(current.id);
      names.push(`${current.name || current.policyName} (#${current.id})`);
      const next = direct.get(current.id);
      if (next?.length) queue.push(...next);
    }
    if (names.length > 0) followers.set(task.id, names);
  }
  return followers;
}

/** What one new run covers. A run always repeats the whole task; it never resumes the failed one. */
export function describeRunScope(t: TFunction, task: TaskRecord, followers: readonly string[] = []): string {
  const parts = [t("tasks.runScope.whole", { node: task.nodeName })];
  if (task.executorType === "composed" && task.backupSources) {
    parts.push(t("tasks.runScope.composed", { total: task.backupSources.sources.length }));
  } else if (task.executorType === "command") {
    parts.push(t("tasks.runScope.command"));
  } else if ((task.rsyncPublication ?? task.rclonePublication)?.mode === "legacy_mutable") {
    parts.push(t("tasks.runScope.latest"));
  }
  if (followers.length > 0) parts.push(t("tasks.runScope.followers", { names: followers.join(t("tasks.nameSeparator")) }));
  return parts.join(" ");
}
