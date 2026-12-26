import type { TFunction } from "i18next";
import { extractErrorCode, formatTime } from "@/lib/api/core";
import { formatTaskDuration, formatUtcOffset } from "@/lib/date-utils";
import { redisBackupError } from "@/lib/redis-backup-error";
import { getTaskStatusMeta } from "@/lib/status";
import type { DatabaseRepairPreview, LogEvent, TaskRecord, TaskRunRecord, TaskStatus } from "@/types/domain";
import { parseToMillis } from "../logs-page.utils";
import { matchLogsDiagnosticEvent, type LogsDiagnosticEvent } from "./logs-diagnostic.events";

export const DIAGNOSTIC_RUN_LIMIT = 100;

const FORMATTED_TIME_RE = /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/;
const REPORT_STATUSES: readonly TaskStatus[] = [
  "success", "warning", "failed", "canceled", "skipped", "running", "retrying", "pending",
];

type LevelCounts = Record<LogEvent["level"], number>;

interface LogGroup {
  levels: LevelCounts;
  /** Recognised events, oldest first. */
  events: LogsDiagnosticEvent[];
  /** Logs whose text matches no known template and is therefore left out. */
  unrecognised: number;
}

/** Counts, times, error codes and known events only: log messages and names never enter a capture. */
interface LogFacts {
  all: LogGroup;
  byRun: Map<number, LogGroup>;
  withoutRun: LogGroup;
  firstMs: number | null;
  lastMs: number | null;
  errorCodes: Array<[code: string, count: number]>;
}

export interface LogsDiagnosticCapture {
  capturedAt: Date;
  taskId: number;
  /** Set only for an exact-run view: the detail record already paired with this task. */
  run: { record: TaskRunRecord; readAt: Date } | null;
  currentTask: {
    status: TaskStatus;
    enabled: boolean;
    archived: boolean;
    executorType?: TaskRecord["executorType"];
    errorCode?: string;
  } | null;
  taskListReady: boolean;
  loadedCount: number;
  matched: LogFacts;
  olderLogs: "available" | "exhausted" | "unread";
  nodeFiltered: boolean;
  keywordFiltered: boolean;
}

export interface LogsDiagnosticReads {
  items: TaskRunRecord[];
  total: number;
  runsReadAt: Date;
  /** Null when the current backup check could not be read. */
  repair: DatabaseRepairPreview | null;
}

function emptyLogGroup(): LogGroup {
  return { levels: { info: 0, warn: 0, error: 0 }, events: [], unrecognised: 0 };
}

/** Expects the page order, newest first. */
function summarizeLogs(logs: readonly LogEvent[]): LogFacts {
  const facts: LogFacts = {
    all: emptyLogGroup(),
    byRun: new Map(),
    withoutRun: emptyLogGroup(),
    firstMs: null,
    lastMs: null,
    errorCodes: [],
  };
  const codes = new Map<string, number>();
  for (let index = logs.length - 1; index >= 0; index -= 1) {
    const log = logs[index];
    const ms = parseToMillis(log);
    if (ms > 0) {
      facts.firstMs = facts.firstMs === null ? ms : Math.min(facts.firstMs, ms);
      facts.lastMs = facts.lastMs === null ? ms : Math.max(facts.lastMs, ms);
    }
    const code = extractErrorCode(log.message);
    if (code) codes.set(code, (codes.get(code) ?? 0) + 1);

    let group = facts.withoutRun;
    if (log.taskRunId) {
      group = facts.byRun.get(log.taskRunId) ?? emptyLogGroup();
      facts.byRun.set(log.taskRunId, group);
    }
    const event = matchLogsDiagnosticEvent(log, ms > 0 ? ms : null);
    for (const target of [facts.all, group]) {
      target.levels[log.level] += 1;
      if (event) target.events.push(event);
      else target.unrecognised += 1;
    }
  }
  facts.errorCodes = [...codes].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]));
  return facts;
}

/** What the page shows at the moment a report is requested. */
export interface LogsDiagnosticInput {
  taskId: number;
  run: LogsDiagnosticCapture["run"];
  task: TaskRecord | null;
  taskListReady: boolean;
  loadedCount: number;
  matchedLogs: readonly LogEvent[];
  olderLogs: LogsDiagnosticCapture["olderLogs"];
  nodeFiltered: boolean;
  keywordFiltered: boolean;
}

export function captureLogsDiagnostic(input: LogsDiagnosticInput): LogsDiagnosticCapture {
  const { task, matchedLogs, ...rest } = input;
  return {
    ...rest,
    capturedAt: new Date(),
    currentTask: task && {
      status: task.status,
      enabled: task.enabled,
      archived: task.archived === true,
      executorType: task.executorType,
      errorCode: extractErrorCode(task.errorCode) ?? extractErrorCode(task.lastError),
    },
    matched: summarizeLogs(matchedLogs),
  };
}

export function logsDiagnosticFilename(capture: LogsDiagnosticCapture): string {
  const run = capture.run ? `-run-${capture.run.record.id}` : "";
  const suffix = capture.capturedAt.toISOString().replace(/[:.]/g, "-");
  return `xirang-diagnostic-task-${capture.taskId}${run}-${suffix}.txt`;
}

function runStatusLabel(status: TaskStatus, t: TFunction): string {
  return status === "warning" ? t("taskRunHistory.statusCompletedWithWarnings") : getTaskStatusMeta(status).label;
}

function explainRun(run: TaskRunRecord, t: TFunction): { explanation: string; next: string } {
  const diagnostic = run.diagnostic;
  const active = run.status === "running" || run.status === "retrying" || run.status === "pending";
  let key: string;
  if (active) {
    key = "logs.diagnostic.outcome.active";
  } else if (diagnostic?.reason === "legacy_fallback_blocked") {
    key = `logs.diagnostic.protection.${diagnostic.protectionReason ?? "unspecified"}`;
  } else if (diagnostic?.reason) {
    key = `logs.diagnostic.outcome.${diagnostic.reason}`;
  } else if (run.legacyReason) {
    key = `logs.diagnostic.legacy.${run.legacyReason}`;
  } else {
    // Without a recorded reason only the recorded status is explained; causes are never inferred from logs.
    key = `logs.diagnostic.outcome.${run.status === "failed" ? "failed_unrecorded" : run.status}`;
  }
  return { explanation: t(`${key}.explanation`), next: t(`${key}.next`) };
}

/** Builds the whole report once; preview, copy and download all reuse the returned string. */
export function buildLogsDiagnosticText(
  capture: LogsDiagnosticCapture,
  reads: LogsDiagnosticReads,
  t: TFunction,
): string {
  const { matched, currentTask } = capture;
  const missing = t("logs.diagnostic.notRecorded");
  const fact = (key: string, value: string) =>
    t("logs.diagnostic.factLine", { label: t(`logs.diagnostic.label.${key}`), value });
  const coded = (group: string, code: string | undefined) =>
    code ? `${t(`logs.diagnostic.${group}.${code}`)} (${code})` : missing;
  const yesNo = (value: boolean | undefined) =>
    value === undefined ? missing : t(value ? "logs.diagnostic.yes" : "logs.diagnostic.no");
  // Unparseable server values pass through formatTime unchanged, so only the canonical form is printed.
  const time = (value?: string) => (value && FORMATTED_TIME_RE.test(value) ? value : missing);
  const instant = (value: Date) => formatTime(value.toISOString());
  const levelCounts = (levels: LevelCounts) =>
    t("logs.diagnostic.levelCounts", { ...levels, total: levels.info + levels.warn + levels.error });
  const section = (key: string, lines: string[]) => [`== ${t(`logs.diagnostic.section.${key}`)} ==`, ...lines].join("\n");
  const eventLines = (group: LogGroup) => [
    ...(group.events.length > 0 ? [t("logs.diagnostic.eventsHeading")] : []),
    ...group.events.map(({ code, level, atMs, params }) =>
      `- ${atMs === null ? missing : instant(new Date(atMs))} [${level.toUpperCase()}] ${t(`logs.diagnostic.event.${code}`, params)}`),
    ...(group.unrecognised > 0 ? [t("logs.diagnostic.unrecognisedLogs", { total: group.unrecognised })] : []),
  ];

  const header = [
    t("logs.diagnostic.reportTitle"),
    fact("scope", capture.run
      ? t("logs.runIdentity", { taskId: capture.taskId, runId: capture.run.record.id })
      : t("logs.taskIdLabel", { id: capture.taskId })),
    fact("capturedAt", instant(capture.capturedAt)),
    fact("runsReadAt", instant(reads.runsReadAt)),
    fact("timeZone", `${Intl.DateTimeFormat().resolvedOptions().timeZone} (${formatUtcOffset(capture.capturedAt)})`),
    t("logs.diagnostic.omissionNote"),
  ].join("\n");

  const statusCounts = REPORT_STATUSES.flatMap((status) => {
    const count = reads.items.filter((run) => run.status === status).length;
    return count > 0 ? [`${runStatusLabel(status, t)} ${count}`] : [];
  });
  const latest = reads.items[0];
  const overview = section("overview", latest
    ? [
        fact("runRange", capture.run
          ? t("logs.diagnostic.exactRunOnly")
          : t("logs.diagnostic.runRange", { shown: reads.items.length, total: reads.total, limit: DIAGNOSTIC_RUN_LIMIT })),
        fact("statusCounts", statusCounts.join(" / ")),
        fact(capture.run ? "explanation" : "latestRun", capture.run
          ? explainRun(latest, t).explanation
          : t("logs.diagnostic.latestRunSummary", {
              id: latest.id,
              status: runStatusLabel(latest.status, t),
              explanation: explainRun(latest, t).explanation,
            })),
      ]
    : [t("logs.diagnostic.noRuns")]);

  const describeRun = (run: TaskRunRecord) => {
    const { diagnostic, lastError } = run;
    const { explanation, next } = explainRun(run, t);
    const errorCode = extractErrorCode(lastError);
    const knownError = redisBackupError(lastError, t);
    const finishedAt = time(run.finishedAt);
    // Rows read through the exact-run endpoint belong to this run even when they carry no run id.
    const logGroup = capture.run ? matched.all : matched.byRun.get(run.id) ?? emptyLogGroup();
    return [
      `[${t("logs.diagnostic.runHeading", { id: run.id })}] ${runStatusLabel(run.status, t)}`,
      fact("explanation", explanation),
      ...(knownError && knownError !== lastError ? [fact("knownError", knownError)] : []),
      fact("next", next),
      fact("status", run.status),
      fact("trigger", `${t(`tasks.triggerType.${run.triggerType}`)} (${run.triggerType})`),
      fact("createdAt", time(run.createdAt)),
      fact("startedAt", time(run.startedAt)),
      fact("finishedAt", finishedAt),
      fact("duration", finishedAt === missing || run.durationMs === undefined ? missing : formatTaskDuration(run.durationMs)),
      fact("verifyStatus", coded("verify", run.verifyStatus)),
      fact("errorCode", errorCode ?? (lastError ? t("logs.diagnostic.errorOmitted") : missing)),
      ...(diagnostic
        ? [
            fact("stage", coded("stage", diagnostic.stage)),
            fact("reason", coded("reason", diagnostic.reason)),
            ...(diagnostic.reason === "legacy_fallback_blocked"
              ? [fact("protectionReason", diagnostic.protectionReason ?? missing)]
              : []),
            fact("backupScope", coded("backupScope", diagnostic.backupScope)),
            fact("sourceType", diagnostic.sourceType ?? missing),
            fact("targetType", diagnostic.targetType ?? missing),
            fact("appProfile", diagnostic.appProfile ?? missing),
            fact("writeStarted", yesNo(diagnostic.writeStarted)),
            fact("verified", yesNo(diagnostic.verified)),
          ]
        : [
            fact("legacyReason", coded("legacyReason", run.legacyReason)),
            t("logs.diagnostic.noSnapshot"),
          ]),
      fact("matchedLogs", levelCounts(logGroup.levels)),
      ...eventLines(logGroup),
    ].join("\n");
  };
  const history = [
    section("history", [t("logs.diagnostic.historyNote")]),
    ...reads.items.map(describeRun),
  ].join("\n\n");

  let currentLines: string[];
  if (capture.run) {
    currentLines = [t("logs.diagnostic.currentNotRead")];
  } else if (currentTask) {
    currentLines = [
      t("logs.diagnostic.currentNote"),
      fact("status", `${getTaskStatusMeta(currentTask.status).label} (${currentTask.status})`),
      fact("enabled", yesNo(currentTask.enabled)),
      fact("archived", yesNo(currentTask.archived)),
      fact("executor", currentTask.executorType ?? missing),
      fact("errorCode", currentTask.errorCode ?? missing),
    ];
  } else {
    currentLines = [t(capture.taskListReady ? "logs.diagnostic.currentMissing" : "logs.diagnostic.currentUnread")];
  }

  const { repair } = reads;
  let repairLines: string[];
  if (!repair) {
    repairLines = [t("logs.diagnostic.repairUnavailable")];
  } else if (repair.state === "not_applicable") {
    repairLines = [t("databaseRepair.state.not_applicable")];
  } else {
    const { oldCopy } = repair;
    // binding_required means "directory exists, not linked yet" only while preparing; when blocked, the service is not ready.
    const serviceNotReady = repair.state === "blocked" && repair.reason === "binding_required";
    const reasonKey = serviceNotReady ? "databaseRepair.serviceNotReady" : `databaseRepair.reason.${repair.reason}`;
    repairLines = [
      t("logs.diagnostic.repairNote"),
      fact("status", `${t(`databaseRepair.state.${repair.state}`)} (${repair.state})`),
      ...(repair.reason ? [fact("repairReason", `${t(reasonKey)} (${repair.reason})`)] : []),
      ...(serviceNotReady ? [] : [fact("next", t(`databaseRepair.stateHelp.${repair.state}`))]),
      fact("backupScope", coded("backupScope", repair.backupScope)),
      fact("affectedTasks", String(repair.affectedTaskIds.length)),
      // Only a detected difference is evidence; its absence can also mean the old record was unusable.
      ...(repair.configurationChanged ? [fact("configurationChanged", t("logs.diagnostic.configurationChanged"))] : []),
      ...(oldCopy
        ? [
            fact("oldCopy", `${t(`databaseRepair.oldCopy.status.${oldCopy.status}`)} (${oldCopy.status})`),
            fact("oldCopyLookedUpAt", time(formatTime(oldCopy.checkedAt))),
            fact("oldCopyIntegrity", `${t(`databaseRepair.oldCopy.integrityStatus.${oldCopy.integrity}`)} (${oldCopy.integrity})`),
            fact("oldCopyRun", oldCopy.runId ? `#${oldCopy.runId}` : missing),
          ]
        : []),
    ];
  }

  const logRange = matched.firstMs === null || matched.lastMs === null
    ? missing
    : `${instant(new Date(matched.firstMs))} - ${instant(new Date(matched.lastMs))}`;
  const shownRunIds = new Set(reads.items.map((run) => run.id));
  const outsideRuns = [...matched.byRun]
    .filter(([runId]) => !shownRunIds.has(runId))
    .reduce((sum, [, group]) => sum + group.events.length + group.unrecognised, 0);
  const logs = section("logs", [
    fact("loadedLogs", String(capture.loadedCount)),
    fact("matchedLogs", levelCounts(matched.all.levels)),
    fact("logRange", logRange),
    fact("olderLogs", t(`logs.diagnostic.olderLogs.${capture.olderLogs}`)),
    ...(capture.run ? [] : [
      fact("logsWithoutRun", String(matched.withoutRun.events.length + matched.withoutRun.unrecognised)),
      fact("logsOutsideRuns", String(outsideRuns)),
      fact("nodeFilter", t(capture.nodeFiltered ? "logs.diagnostic.filterApplied" : "logs.diagnostic.filterNone")),
    ]),
    fact("keywordFilter", t(capture.keywordFiltered ? "logs.diagnostic.filterApplied" : "logs.diagnostic.filterNone")),
    fact("errorCodes", matched.errorCodes.map(([code, count]) => `${code} x${count}`).join(", ") || missing),
    t("logs.diagnostic.logsNote"),
    ...(capture.run ? [] : eventLines(matched.withoutRun)),
  ]);

  return `${[
    header,
    overview,
    history,
    section("current", currentLines),
    section("repair", repairLines),
    logs,
  ].join("\n\n")}\n`;
}
