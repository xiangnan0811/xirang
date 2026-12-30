import { afterEach, describe, expect, it } from "vitest";
import i18n, { setLanguage } from "@/i18n";
import type { DatabaseRepairPreview, LogEvent, TaskRecord, TaskRunRecord } from "@/types/domain";
import {
  buildLogsDiagnosticText,
  captureLogsDiagnostic,
  logsDiagnosticFilename,
  type LogsDiagnosticInput,
} from "./logs-diagnostic.utils";

const TASK_ID = 1001;

function run(overrides: Partial<TaskRunRecord> = {}): TaskRunRecord {
  return {
    id: 77,
    taskId: TASK_ID,
    triggerType: "manual",
    status: "failed",
    startedAt: "2026-02-24 10:00:01",
    finishedAt: "2026-02-24 10:00:03",
    durationMs: 2000,
    verifyStatus: "none",
    throughputMbps: 0,
    progress: 0,
    createdAt: "2026-02-24 10:00:00",
    ...overrides,
  };
}

function log(overrides: Partial<LogEvent> = {}): LogEvent {
  return {
    id: "log",
    timestamp: "2026-02-24 10:00:02",
    level: "error",
    message: "plain",
    taskId: TASK_ID,
    taskRunId: 77,
    ...overrides,
  };
}

const task: TaskRecord = {
  id: TASK_ID,
  name: "SECRET-TASK-NAME",
  policyName: "SECRET-POLICY",
  nodeName: "SECRET-NODE",
  nodeId: 1,
  status: "success",
  progress: 100,
  startedAt: "2026-02-24 11:00:00",
  lastError: "[XR-EXEC-9] /secret/current",
  rsyncSource: "/secret/source",
  rsyncTarget: "secretuser@secret.example:/data",
  executorType: "rsync",
  speedMbps: 0,
  enabled: true,
};

function capture(overrides: Partial<LogsDiagnosticInput> = {}) {
  return captureLogsDiagnostic({
    taskId: TASK_ID,
    run: null,
    task,
    taskListReady: true,
    loadedCount: 3,
    matchedLogs: [log()],
    olderLogs: "available",
    nodeFiltered: false,
    keywordFiltered: false,
    ...overrides,
  });
}

function build(
  items: TaskRunRecord[],
  input = capture(),
  total = items.length,
  repair: DatabaseRepairPreview | null = null,
) {
  return buildLogsDiagnosticText(input, { items, total, runsReadAt: new Date(), repair }, i18n.t);
}

function runBlock(text: string, id: number) {
  const heading = `[${i18n.t("logs.diagnostic.runHeading", { id })}]`;
  const block = text.split("\n\n").find((part) => part.startsWith(heading));
  if (!block) throw new Error(`run ${id} missing from report`);
  return block;
}

function fact(key: string, value: string) {
  return i18n.t("logs.diagnostic.factLine", { label: i18n.t(`logs.diagnostic.label.${key}`), value });
}

describe("logs diagnostic report", () => {
  afterEach(() => setLanguage("zh"));

  it.each(["zh", "en"] as const)("directs an unconfirmed write to recovery point review in %s", async (language) => {
    await setLanguage(language);
    const text = build([run({ diagnostic: { stage: "verification", reason: "publication_unconfirmed" } })]);
    expect(text).toContain(language === "zh" ? "请先核对本次运行的恢复点状态" : "Check this run’s recovery point");
    expect(text).not.toContain(i18n.t("logs.diagnostic.outcome.transfer_failed.next"));
  });

  it("reports a missing duration as not recorded and keeps a finished 0 ms run", () => {
    const text = build([run({ id: 78, durationMs: undefined }), run({ id: 77, durationMs: 0 })]);
    expect(runBlock(text, 78)).toContain(fact("duration", i18n.t("logs.diagnostic.notRecorded")));
    expect(runBlock(text, 77)).toContain(fact("duration", "0ms"));
  });

  it("只写入错误码和统计，不写入日志正文、错误原文、名称、路径、账号或地址", () => {
    const text = build(
      [run({ lastError: "[XR-SSH-12] secretuser@secret.example /secret/run token=SECRET", createdAt: "SECRET-TIME" })],
      capture({
        matchedLogs: [
          log({ message: "XR-SSH-12 https://secret.example/?k=SECRET /secret/log", nodeName: "SECRET-NODE" }),
          log({ id: "second", message: "password=SECRET", level: "warn" }),
        ],
        nodeFiltered: true,
        keywordFiltered: true,
      }),
    );

    expect(text).not.toMatch(/secret/i);
    expect(text).toContain("XR-SSH-12 x1");
    expect(runBlock(text, 77)).toContain(fact("errorCode", "XR-SSH-12"));
    expect(text).toContain(fact("nodeFilter", i18n.t("logs.diagnostic.filterApplied")));
    expect(text).toContain(fact("keywordFilter", i18n.t("logs.diagnostic.filterApplied")));
  });

  it.each(["zh", "en"] as const)("用 %s 解释写入保护并保留结构化事实", async (language) => {
    await setLanguage(language);
    const block = runBlock(build([run({
      triggerType: "retry",
      diagnostic: {
        stage: "admission",
        reason: "legacy_fallback_blocked",
        protectionReason: "installation_managed_history",
        backupScope: "database_only",
        sourceType: "ssh",
        targetType: "local",
        appProfile: "docker-postgres",
        writeStarted: false,
      },
    })]), 77);

    expect(block).toContain(i18n.t("logs.diagnostic.protection.installation_managed_history.explanation"));
    expect(block).toContain(i18n.t("logs.diagnostic.protection.installation_managed_history.next"));
    expect(block).toContain("(legacy_fallback_blocked)");
    expect(block).toContain("installation_managed_history");
    expect(block).toContain("(database_only)");
    expect(block).toContain("(retry)");
    expect(block).toContain(fact("writeStarted", i18n.t("logs.diagnostic.no")));
    // An unrecorded check must not read as a negative result.
    expect(block).toContain(fact("verified", i18n.t("logs.diagnostic.notRecorded")));
    expect(block).not.toContain("logs.diagnostic.");
  });

  it("没有快照的历史运行不借用当前任务或其他运行的事实", () => {
    const text = build([
      run({ id: 78, diagnostic: { stage: "transfer", reason: "transfer_failed", writeStarted: true } }),
      run({ id: 77, finishedAt: "-", durationMs: 0 }),
    ], capture(), 250);
    const old = runBlock(text, 77);

    expect(old).toContain(i18n.t("logs.diagnostic.outcome.failed_unrecorded.explanation"));
    expect(old).toContain(i18n.t("logs.diagnostic.noSnapshot"));
    expect(old).toContain(fact("duration", i18n.t("logs.diagnostic.notRecorded")));
    expect(old).not.toContain("transfer");
    expect(old).not.toContain("XR-EXEC-9");
    expect(old).not.toContain("rsync");

    const history = text.indexOf(`== ${i18n.t("logs.diagnostic.section.history")} ==`);
    const current = text.indexOf(`== ${i18n.t("logs.diagnostic.section.current")} ==`);
    expect(text.indexOf(old)).toBeGreaterThan(history);
    expect(text.indexOf(old)).toBeLessThan(current);
    expect(text.slice(current)).toContain("XR-EXEC-9");
    expect(text).toContain(i18n.t("logs.diagnostic.runRange", { shown: 2, total: 250, limit: 100 }));
  });

  it("0.81.2 旧记录区分两种已知原因，按运行列出安全事件，不补造保护原因", () => {
    const rows = (runId: number, day: string, messages: Array<[string, LogEvent["level"], string]>) =>
      messages.map(([time, level, message], index) =>
        log({ id: `${runId}-${index}`, taskRunId: runId, level, message, timestamp: `${day} ${time}`, nodeName: "SECRET-NODE" }));
    const oldestFirst = [
      ...rows(16, "2026-12-08", [
        ["23:36:07", "info", "任务开始执行，触发来源: retry"],
        ["23:36:50", "warn", "任务失败，计划重试 #2，计划时间: 2026-12-08 23:37:57 +08:00"],
      ]),
      ...rows(23, "2026-12-23", [
        ["14:15:22", "info", "执行 pre-hook"],
        ["14:20:35", "info", "Rsync 备份捕获副本传输中：已接收 86.2 MiB，已用时 5m0s"],
        ["14:20:36", "info", "Rsync 备份捕获副本传输完成（86.5 MiB），正在校验捕获内容"],
        ["14:20:36", "info", "sending SECRET.sql from /secret/path"],
        ["14:20:37", "error", "任务最终失败: backup asset operation forbidden: legacy_fallback_blocked"],
      ]),
      ...rows(24, "2026-12-24", [
        ["20:33:51", "info", "本次备份将纳入并核验数据库导出物 .SECRET.sql"],
        ["20:33:56", "error", "数据库导出物未能纳入备份，已停止传输。Rsync 捕获证据生成失败: rsync export requires a directory source"],
      ]),
    ];
    const text = build([
      run({
        id: 24,
        lastError: "数据库导出物未能纳入备份，已停止传输。Rsync 捕获证据生成失败: rsync export requires a directory source",
        legacyReason: "rsync_export_requires_directory",
      }),
      run({ id: 23, lastError: "backup asset operation forbidden: legacy_fallback_blocked", legacyReason: "legacy_fallback_blocked" }),
      run({ id: 16, triggerType: "retry", lastError: "/secret/unknown" }),
    ], capture({ matchedLogs: oldestFirst.reverse() }));

    const blocked = runBlock(text, 23);
    expect(blocked).toContain(i18n.t("logs.diagnostic.legacy.legacy_fallback_blocked.explanation"));
    expect(blocked).toContain("(legacy_fallback_blocked)");
    expect(blocked).toContain(i18n.t("logs.diagnostic.noSnapshot"));
    expect(blocked).toContain(
      `- 2026-12-23 14:20:35 [INFO] ${i18n.t("logs.diagnostic.event.capture_progress", { size: "86.2 MiB", elapsed: "5m0s" })}`,
    );
    expect(blocked).toContain(`- 2026-12-23 14:20:37 [ERROR] ${i18n.t("logs.diagnostic.event.write_protection_blocked")}`);
    expect(blocked.indexOf("14:15:22")).toBeLessThan(blocked.indexOf("14:20:37"));
    expect(blocked).toContain(i18n.t("logs.diagnostic.unrecognisedLogs", { total: 1 }));
    for (const reason of ["active_publication_lease", "installation_managed_history", "repository_managed_history",
      "ambiguous_binding", "binding_mismatch", "managed_link"]) {
      expect(text).not.toContain(reason);
      expect(text).not.toContain(i18n.t(`logs.diagnostic.protection.${reason}.explanation`));
    }

    const directory = runBlock(text, 24);
    expect(directory).toContain(i18n.t("logs.diagnostic.legacy.rsync_export_requires_directory.explanation"));
    expect(directory).toContain(i18n.t("logs.diagnostic.event.export_directory_required"));
    expect(directory).not.toContain("legacy_fallback_blocked");

    const unknown = runBlock(text, 16);
    expect(unknown).toContain(i18n.t("logs.diagnostic.outcome.failed_unrecorded.explanation"));
    expect(unknown).toContain(fact("legacyReason", i18n.t("logs.diagnostic.notRecorded")));
    expect(unknown).toContain(i18n.t("logs.diagnostic.event.retry_scheduled", { attempt: "2" }));

    expect(text).not.toMatch(/secret|rsync export requires|operation forbidden|2026-12-08 23:37:57/i);
  });

  it("只有完整匹配的模板才转成事件，数字位置的其他内容不会写入", () => {
    const text = build([run()], capture({
      matchedLogs: [
        log({ message: "Rsync 备份捕获副本传输中：已接收 /secret MiB，已用时 5m0s" }),
        log({ id: "b", message: "user said: 任务执行成功" }),
      ],
    }));
    expect(runBlock(text, 77)).toContain(i18n.t("logs.diagnostic.unrecognisedLogs", { total: 2 }));
    expect(runBlock(text, 77)).not.toContain(i18n.t("logs.diagnostic.eventsHeading"));
    expect(text).not.toContain("secret");
  });

  it("当前备份检查单独成节且不写入位置；不可用时如实说明", () => {
    const text = build([run({ legacyReason: "legacy_fallback_blocked" })], capture(), 1, {
      taskId: TASK_ID,
      revision: "SECRET-REVISION",
      state: "available",
      reason: "legacy_export_source",
      backupScope: "database_only",
      oldCopy: {
        status: "present", size: 10, runId: 9, location: "/secret/old.sql", integrity: "passed", configurationChanged: true,
      },
      affectedTaskIds: [TASK_ID],
      newLocation: "/secret/new",
      configurationChanged: true,
      canRepair: true,
      canResume: false,
    });
    const repairStart = text.indexOf(`== ${i18n.t("logs.diagnostic.section.repair")} ==`);
    expect(text.slice(repairStart)).toContain(i18n.t("databaseRepair.reason.legacy_export_source"));
    expect(text.slice(repairStart)).toContain(fact("oldCopyRun", "#9"));
    expect(text.slice(repairStart)).toContain(fact("configurationChanged", i18n.t("logs.diagnostic.configurationChanged")));
    expect(text.slice(0, repairStart)).not.toContain("legacy_export_source");
    expect(runBlock(text, 77)).not.toContain("database_only");
    expect(text).not.toMatch(/secret/i);

    expect(build([run()])).toContain(i18n.t("logs.diagnostic.repairUnavailable"));
  });

  it.each([
    { state: "blocked", shown: "databaseRepair.serviceNotReady", hidden: "databaseRepair.reason.binding_required" },
    { state: "preparing", shown: "databaseRepair.reason.binding_required", hidden: "databaseRepair.serviceNotReady" },
  ] as const)("binding_required 在 $state 状态下使用对应说明", ({ state, shown, hidden }) => {
    const text = build([run()], capture(), 1, {
      taskId: TASK_ID,
      revision: "1",
      state,
      reason: "binding_required",
      affectedTaskIds: [TASK_ID],
      configurationChanged: false,
      canRepair: false,
      canResume: false,
    });
    expect(text).toContain(i18n.t(shown));
    expect(text).not.toContain(i18n.t(hidden));
    expect(text).not.toContain(i18n.t("logs.diagnostic.label.configurationChanged"));
  });

  it("未结束的运行不按已记录原因下结论", () => {
    const block = runBlock(build([run({
      status: "running",
      finishedAt: "-",
      diagnostic: { stage: "transfer", reason: "success" },
    })]), 77);
    expect(block).toContain(i18n.t("logs.diagnostic.outcome.active.explanation"));
    expect(block).not.toContain(i18n.t("logs.diagnostic.outcome.success.explanation"));
  });

  it("按运行 ID 分配日志，未标注运行的日志单独计数", () => {
    const text = build([run({ id: 78 }), run({ id: 77 })], capture({
      matchedLogs: [log(), log({ id: "b", level: "info" }), log({ id: "c", taskRunId: undefined })],
    }));
    const count = (info: number, error: number) => fact("matchedLogs", i18n.t("logs.diagnostic.levelCounts", {
      total: info + error, info, warn: 0, error,
    }));

    expect(runBlock(text, 77)).toContain(count(1, 1));
    expect(runBlock(text, 78)).toContain(count(0, 0));
    expect(text).toContain(fact("logsWithoutRun", "1"));
  });

  it("标明时区和日志时间范围，时间不可解析时不补造", () => {
    const text = build([run()], capture({
      matchedLogs: [log({ timestamp: "2026-02-24 10:00:09" }), log({ id: "b" }), log({ id: "c", timestamp: "bad" })],
    }));
    expect(text).toContain(Intl.DateTimeFormat().resolvedOptions().timeZone);
    expect(text).toMatch(/UTC[+-]\d{2}:\d{2}/);
    expect(text).toContain(fact("logRange", "2026-02-24 10:00:02 - 2026-02-24 10:00:09"));

    expect(build([run()], capture({ matchedLogs: [log({ timestamp: "bad" })] })))
      .toContain(fact("logRange", i18n.t("logs.diagnostic.notRecorded")));
  });

  it("精确运行报告不含任务当前状态，文件名只含 ID 和时间", () => {
    const input = capture({ run: { record: run(), readAt: new Date() }, task: null });
    const text = build([run()], input, 1);
    expect(text).toContain(i18n.t("logs.diagnostic.currentNotRead"));
    expect(text).toContain(i18n.t("logs.diagnostic.exactRunOnly"));
    expect(logsDiagnosticFilename(input)).toMatch(/^xirang-diagnostic-task-1001-run-77-[\dTZ-]+\.txt$/);
  });

  it("没有运行记录时如实说明，不生成运行条目", () => {
    const text = build([], capture({ task: null }));
    expect(text).toContain(i18n.t("logs.diagnostic.noRuns"));
    expect(text).toContain(i18n.t("logs.diagnostic.currentMissing"));
  });
});
