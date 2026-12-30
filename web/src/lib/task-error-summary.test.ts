import { afterEach, describe, expect, it } from "vitest";
import i18n, { setLanguage } from "@/i18n";
import type { TaskRunRecord } from "@/types/domain";
import { taskErrorSummary, taskRunErrorSummary } from "./task-error-summary";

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
});
