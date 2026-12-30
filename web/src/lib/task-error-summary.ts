import i18n from "@/i18n";
import { composedSourceCleanupUnconfirmed, composedSourceErrorSummary } from "@/lib/composed-source-error";
import { redisBackupError } from "@/lib/redis-backup-error";
import type { TaskRunRecord } from "@/types/domain";

/** Complete stored errors written by the server. */
const EXACT_ERRORS: Record<string, string> = {
  "backup asset operation forbidden: legacy_fallback_blocked": "writeProtected",
  legacy_fallback_blocked: "writeProtected",
  legacy_operation_blocked: "writeProtected",
  "rsync export requires a directory source": "directoryRequired",
  "Rsync 捕获证据生成失败: rsync export requires a directory source": "directoryRequired",
  "数据库导出物未能纳入备份，已停止传输。Rsync 捕获证据生成失败: rsync export requires a directory source": "directoryRequired",
  "该任务正在执行中，请勿重复触发": "alreadyRunning",
  "任务已暂停，请先恢复后再触发": "paused",
  "任务不存在": "missingTask",
  "无权操作该任务": "noAccess",
  "关联节点不存在": "nodeMissing",
  "节点已归档": "nodeArchived",
  "节点处于维护窗口": "maintenance",
  "策略已禁用，排队执行已取消": "policyDisabled",
  "任务已暂停": "paused",
  "任务已暂停，链式执行跳过": "paused",
  "目标节点未安装 rclone，请先在节点上安装": "rcloneMissing",
  "任务已取消": "canceled",
  "恢复任务已取消": "canceled",
};

/** Fixed openings of server messages that continue with variable detail. */
const ERROR_PREFIXES: ReadonlyArray<readonly [prefix: string, key: string]> = [
  ["任务执行超时", "timeout"],
  ["任务已取消，", "canceledUnconfirmed"],
  ["任务执行失败，退出码=", "commandFailed"],
  ["SSH 连接失败", "connection"],
  ["创建 SSH 会话失败", "connection"],
  ["SSH 认证失败", "authentication"],
  ["密钥认证未配置", "authentication"],
  ["私钥校验失败", "authentication"],
  ["目标目录可用空间不足", "diskSpace"],
  ["目标目录不可写", "targetReadOnly"],
  ["目标目录不可用", "targetUnavailable"],
  ["目标路径不可用", "targetUnavailable"],
  ["pre-hook 执行失败", "preHook"],
  ["准备应用感知备份失败", "databasePreparation"],
  ["数据库导出物未能纳入备份", "databaseCapture"],
  ["数据库备份目标校验失败", "verification"],
  ["Rsync 捕获目标校验失败", "verification"],
];

function knownErrorKey(error: string): string | undefined {
  // Stored errors are arbitrary text, so only the table's own keys may match.
  if (Object.prototype.hasOwnProperty.call(EXACT_ERRORS, error)) return EXACT_ERRORS[error];
  if (error.startsWith("任务执行超时（") && error.endsWith("），远端数据库进程及暂存清理未确认")) {
    return "timeoutUnconfirmed";
  }
  return ERROR_PREFIXES.find(([prefix]) => error.startsWith(prefix))?.[1];
}

export function wasWriteProtected(error?: string): boolean {
  return Boolean(error && knownErrorKey(error) === "writeProtected");
}

function knownErrorSummary(error: string | undefined): string | undefined {
  if (!error) return undefined;
  const redis = redisBackupError(error, i18n.t);
  if (redis !== error) return redis;
  if (composedSourceCleanupUnconfirmed(error)) return composedSourceErrorSummary(error);
  const key = knownErrorKey(error);
  return key && i18n.t(`taskErrors.${key}`);
}

/** A refusal has no run log, so it needs a separate fallback. */
export function taskRefusalSummary(error: string): string {
  return knownErrorSummary(error) ?? i18n.t("taskErrors.refused");
}

export function taskErrorSummary(error: string | undefined): string {
  return knownErrorSummary(error) ?? i18n.t("taskErrors.unknown");
}

/** Follow-up link suited to a classified failure: node check, run history for unknown text, or none. */
export function taskErrorAction(error: string | undefined): "node" | "history" | null {
  if (!error) return "history";
  if (redisBackupError(error, i18n.t) !== error) return null;
  if (composedSourceCleanupUnconfirmed(error)) return null;
  const key = knownErrorKey(error);
  if (key === "connection" || key === "authentication") return "node";
  return key ? null : "history";
}

/** Why this run did not complete normally, from its own record only. Undefined when its status says it all. */
export function taskRunErrorSummary(run: TaskRunRecord): string | undefined {
  if (run.status !== "failed" && run.status !== "canceled" && run.status !== "warning" && run.status !== "skipped") {
    return undefined;
  }
  const { diagnostic, legacyReason, lastError } = run;
  if (diagnostic?.protectionReason) {
    return i18n.t("taskErrors.protected", {
      reason: i18n.t(`databaseRepair.diagnostic.protection.${diagnostic.protectionReason}`),
    });
  }
  if (legacyReason) return i18n.t(`databaseRepair.diagnostic.legacy.${legacyReason}`);
  if (run.status === "canceled" && lastError && knownErrorKey(lastError) === "canceled") return undefined;

  const known = knownErrorSummary(lastError);
  if (known) return known;
  const reason = diagnostic?.reason;
  if (reason && reason !== "success" && reason !== "warning" && reason !== "canceled") {
    return i18n.t(`databaseRepair.diagnostic.reason.${reason}`);
  }
  return run.status === "failed" || lastError ? i18n.t("taskErrors.unknown") : undefined;
}
