import type { LogEvent } from "@/types/domain";

const SIZE = String.raw`\d+(?:\.\d+)? (?:B|KiB|MiB|GiB|TiB)`;
const ELAPSED = String.raw`(?:\d+h)?(?:\d+m)?\d+(?:\.\d+)?s`;
const FINAL = "(?:任务最终失败: )?";

/**
 * Messages the task runner is known to write. Text after an open-ended prefix can hold paths,
 * file names or server replies and is never captured; named groups accept numbers and units only.
 * Order matters: specific failures come before the generic ones that share a prefix.
 */
const EVENT_TEMPLATES = [
  ["run_started", /^任务开始执行，触发来源: /],
  ["pre_hook_started", /^执行 pre-hook$/],
  ["pre_hook_succeeded", /^pre-hook 执行成功$/],
  ["pre_hook_failed", /^pre-hook 执行失败: /],
  ["database_export_included", /^本次备份将纳入并核验数据库导出物 /],
  ["custom_hook_used", /^自定义前置钩子覆盖内置导出，/],
  ["prepare_failed", /^准备应用感知备份失败: /],
  ["capture_started", /^开始生成 Rsync 备份捕获副本$/],
  ["incremental_basis_started", /^正在从上次备份准备本地增量基准$/],
  ["incremental_basis_failed", /^增量基准准备失败，本次改为全量捕获: /],
  ["capture_comparing", new RegExp(`^Rsync 备份捕获正在比对源文件清单，尚未写入数据（已用时 (?<elapsed>${ELAPSED})）$`)],
  ["capture_progress", new RegExp(`^Rsync 备份捕获副本传输中：已接收 (?<size>${SIZE})，已用时 (?<elapsed>${ELAPSED})$`)],
  ["capture_stalled", new RegExp(`^Rsync 备份捕获副本在最近 ${ELAPSED} 内未接收到新数据（已接收 (?<size>${SIZE})，已用时 (?<elapsed>${ELAPSED})）$`)],
  ["capture_received", new RegExp(`^Rsync 备份捕获副本传输完成（(?<size>${SIZE})），正在校验捕获内容$`)],
  ["export_directory_required", new RegExp(`^${FINAL}数据库导出物未能纳入备份，已停止传输。.*rsync export requires a directory source$`)],
  ["export_capture_failed", new RegExp(`^${FINAL}数据库导出物未能纳入备份，已停止传输。`)],
  ["capture_unavailable", /^备份捕获证据不可用，/],
  ["target_transfer_started", /^从本次 Rsync 捕获副本执行备份传输$/],
  ["write_protection_blocked", new RegExp(`^${FINAL}(?:.*: )?backup asset operation forbidden: legacy_fallback_blocked$`)],
  ["database_export_verified", /^已核验本次数据库导出物入备：/],
  ["verification_started", /^开始备份完整性校验$/],
  ["verification_failed", /^(?:备份捕获证据校验未通过|备份校验未通过): /],
  ["retry_scheduled", /^任务失败，计划重试 #(?<attempt>\d+)，/],
  ["timed_out", /^任务执行超时（/],
  ["run_succeeded", /^任务执行成功$/],
  ["run_failed", /^任务最终失败: /],
  ["retention_refused", /^旧版可变备份树没有版本年龄证据，已拒绝破坏性保留清理$/],
] as const satisfies ReadonlyArray<readonly [code: string, pattern: RegExp]>;

export interface LogsDiagnosticEvent {
  code: (typeof EVENT_TEMPLATES)[number][0];
  level: LogEvent["level"];
  /** Null when the log has no usable time. */
  atMs: number | null;
  params: Readonly<Record<string, string>>;
}

/** Returns the known event behind a log message, or null when its text must be left out. */
export function matchLogsDiagnosticEvent(log: LogEvent, atMs: number | null): LogsDiagnosticEvent | null {
  for (const [code, pattern] of EVENT_TEMPLATES) {
    const match = pattern.exec(log.message);
    if (match) return { code, level: log.level, atMs, params: { ...match.groups } };
  }
  return null;
}
