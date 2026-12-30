import { afterEach, describe, expect, it } from "vitest";
import i18n, { setLanguage } from "@/i18n";
import type { TaskRunRecord } from "@/types/domain";
import { taskErrorAction, taskErrorSummary, taskRunErrorSummary } from "./task-error-summary";

const failedRun: TaskRunRecord = {
  id: 24,
  taskId: 2,
  triggerType: "manual",
  status: "failed",
  durationMs: 0,
  verifyStatus: "none",
  throughputMbps: 0,
  progress: 0,
  createdAt: "2026-12-24 10:00:00",
};

describe("task error summary", () => {
  afterEach(() => setLanguage("zh"));

  it.each(["zh", "en"] as const)("never exposes unrecognised text in %s", async (language) => {
    await setLanguage(language);
    const fallback = i18n.t("taskErrors.unknown");
    for (const error of [
      undefined,
      "",
      "constructor",
      "open /private/path: permission denied",
      "wrapper: SSH 连接失败: dial tcp 10.0.0.1",
      "/private legacy_fallback_blocked",
    ]) {
      expect(taskErrorSummary(error)).toBe(fallback);
    }
  });

  it("explains the old single-file export in both languages", async () => {
    const error = "数据库导出物未能纳入备份，已停止传输。Rsync 捕获证据生成失败: rsync export requires a directory source";
    await setLanguage("zh");
    expect(taskErrorSummary(error)).toContain("需要独立目录");
    await setLanguage("en");
    expect(taskErrorSummary(error)).toContain("need their own directory");
  });

  it("drops the variable part of a recognised error", async () => {
    await setLanguage("zh");
    expect(taskErrorSummary("任务执行超时（>2h0m0s），已强制中止")).toBe("执行超时");
    expect(taskErrorSummary("SSH 连接失败: dial tcp 10.0.0.1:22")).not.toContain("10.0.0.1");
  });

  it("prefers the recorded protection reason over the stored error", async () => {
    await setLanguage("zh");
    expect(taskRunErrorSummary({
      ...failedRun,
      lastError: "backup asset operation forbidden: legacy_fallback_blocked",
      diagnostic: { reason: "legacy_fallback_blocked", protectionReason: "managed_link" },
    })).toBe("为保护已有备份，本次写入被阻止：此任务已关联多版本仓库，不能改为覆盖写入");
  });

  it("uses the recorded reason when the error is unrecognised, and adds nothing to a normal outcome", async () => {
    await setLanguage("zh");
    expect(taskRunErrorSummary({ ...failedRun, lastError: "/private", diagnostic: { reason: "transfer_failed" } })).toBe("传输失败");
    expect(taskRunErrorSummary({ ...failedRun, lastError: "/private", diagnostic: { reason: "publication_unconfirmed" } })).toBe("恢复点发布未确认");
    expect(taskRunErrorSummary({ ...failedRun, status: "canceled", lastError: "任务已取消" })).toBeUndefined();
    expect(taskRunErrorSummary({ ...failedRun, status: "success" })).toBeUndefined();
  });

  it("classifies follow-up actions for connection, unknown, and recognised errors", () => {
    for (const error of [
      "SSH 连接失败: dial tcp 10.0.0.1:22",
      "创建 SSH 会话失败: EOF",
      "SSH 认证失败: permission denied",
      "密钥认证未配置",
      "私钥校验失败: invalid key",
    ]) {
      expect(taskErrorAction(error)).toBe("node");
    }

    for (const error of [
      undefined,
      "",
      "constructor",
      "open /private/sqlite.db: no such file",
      "wrapper: SSH 连接失败: dial tcp 10.0.0.1",
    ]) {
      expect(taskErrorAction(error)).toBe("history");
    }

    for (const error of [
      "目标目录可用空间不足: 10MB",
      "任务执行超时（>1h）",
      "任务执行超时（>15m0s），远端数据库进程及暂存清理未确认",
      "任务已取消，远端数据库进程及暂存清理未确认",
      "任务执行失败，退出码=1",
      "backup asset operation forbidden: legacy_fallback_blocked",
      "[XR-REDIS-001] permission denied",
      'composed source "db": database source SSH action failed: remote database cleanup unconfirmed',
      'composed source "db": local database cleanup unconfirmed',
    ]) {
      expect(taskErrorAction(error)).toBeNull();
    }
  });

  it.each(["zh", "en"] as const)("preserves cleanup uncertainty for composed and timeout/cancel errors in %s", async (language) => {
    await setLanguage(language);
    const composedCleanup = i18n.t("notifications.composedSourceCleanupUnconfirmed");
    for (const error of [
      'composed source "secret-db": database source SSH action failed: remote database cleanup unconfirmed',
      'composed source "secret-db": local database cleanup unconfirmed',
      'composed source "secret-db": context deadline exceeded: remote database cleanup unconfirmed',
    ]) {
      expect(taskErrorSummary(error)).toBe(composedCleanup);
      expect(taskErrorSummary(error)).not.toContain("secret-db");
      expect(taskErrorAction(error)).toBeNull();
    }

    // Ordinary composed errors and non-suffix mentions stay unknown with history action.
    for (const error of [
      'composed source "secret-db": open /secret/sqlite.db: no such file',
      'composed source "secret-db": remote database cleanup unconfirmed: trailing',
    ]) {
      expect(taskErrorSummary(error)).toBe(i18n.t("taskErrors.unknown"));
      expect(taskErrorSummary(error)).not.toContain("secret-db");
      expect(taskErrorSummary(error)).not.toContain("/secret/sqlite.db");
      expect(taskErrorAction(error)).toBe("history");
    }

    const timeoutUnconfirmed = "任务执行超时（>15m0s），远端数据库进程及暂存清理未确认";
    expect(taskErrorSummary(timeoutUnconfirmed)).toBe(i18n.t("taskErrors.timeoutUnconfirmed"));
    expect(taskErrorSummary(timeoutUnconfirmed)).not.toBe(i18n.t("taskErrors.timeout"));
    expect(taskErrorAction(timeoutUnconfirmed)).toBeNull();

    const canceledUnconfirmed = "任务已取消，远端数据库进程及暂存清理未确认";
    expect(taskErrorSummary(canceledUnconfirmed)).toBe(i18n.t("taskErrors.canceledUnconfirmed"));
    expect(taskRunErrorSummary({ ...failedRun, status: "canceled", lastError: canceledUnconfirmed }))
      .toBe(i18n.t("taskErrors.canceledUnconfirmed"));
    expect(taskErrorAction(canceledUnconfirmed)).toBeNull();
  });
});
