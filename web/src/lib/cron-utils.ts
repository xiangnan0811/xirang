import i18n from "@/i18n";

function getWeekdayName(d: string): string {
  return i18n.t(`cron.weekdayNames.${d}`, { defaultValue: d });
}

const ANY = "*";
const UTC = "UTC";

export type CronZoneParts = {
  /** 原样保留的前缀，如 `CRON_TZ=Asia/Shanghai`；没有前缀时为空串。 */
  prefix: string;
  /** 前缀指定的时区原文；没有前缀时为 null。 */
  zone: string | null;
  expression: string;
};

/** 拆出后端调度库识别的 `TZ=` / `CRON_TZ=` 前缀，不校验也不改写内容。 */
export function splitCronZone(spec: string): CronZoneParts {
  const trimmed = spec.trim();
  const match = /^((?:CRON_)?TZ=(\S*))(?:\s+([\s\S]*))?$/.exec(trimmed);
  if (!match) return { prefix: "", zone: null, expression: trimmed };
  return { prefix: match[1], zone: match[2], expression: (match[3] ?? "").trim() };
}

// 后端时区库区分大小写且不接受 "+08:00" 之类的偏移；Intl 更宽松，因此先按 IANA 名称形状过滤。
const IANA_ZONE = /^[A-Z][A-Za-z0-9_+-]*(?:\/[A-Z][A-Za-z0-9_+-]*)*$/;
const zoneFormatters = new Map<string, Intl.DateTimeFormat | null>();

function zoneFormatter(zone: string): Intl.DateTimeFormat | null {
  const cached = zoneFormatters.get(zone);
  if (cached !== undefined) return cached;
  let formatter: Intl.DateTimeFormat | null = null;
  if (IANA_ZONE.test(zone) && zone !== "Etc/Unknown") {
    try {
      formatter = new Intl.DateTimeFormat("en-US", {
        timeZone: zone, hourCycle: "h23",
        year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "numeric", second: "numeric",
      });
    } catch {
      // 浏览器不认识的时区：不预估，由服务端判断。
    }
  }
  zoneFormatters.set(zone, formatter);
  return formatter;
}

function isUtcZone(zone: string): boolean {
  return zone === UTC || zone === "Etc/UTC";
}

export function isKnownTimeZone(zone: string): boolean {
  return isUtcZone(zone) || zoneFormatter(zone) !== null;
}

/** 浏览器的 IANA 时区；UTC 别名统一为 `UTC`，浏览器给不出有效名称时返回 null。 */
export function browserTimeZone(): string | null {
  const zone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
  if (!zone) return null;
  if (isUtcZone(zone)) return UTC;
  return isKnownTimeZone(zone) ? zone : null;
}

/** 该时刻 `zone` 的墙上时间与 UTC 的差值（毫秒）。只用于 `isKnownTimeZone` 为真的时区。 */
function zoneOffsetMs(zone: string, instant: number): number {
  const formatter = isUtcZone(zone) ? null : zoneFormatter(zone);
  if (!formatter) return 0;
  const parts: Partial<Record<Intl.DateTimeFormatPartTypes, number>> = {};
  for (const part of formatter.formatToParts(instant)) parts[part.type] = Number(part.value);
  const wall = Date.UTC(parts.year ?? 0, (parts.month ?? 1) - 1, parts.day, parts.hour, parts.minute, parts.second);
  return wall - Math.floor(instant / 1000) * 1000;
}

/** 某一时刻在指定时区的墙上时间与偏移，例如 `2026-12-31 02:00 (UTC+08:00)`。 */
export function formatInstantInZone(instant: number, zone: string): string {
  const offset = zoneOffsetMs(zone, instant);
  const wall = new Date(instant + offset).toISOString().slice(0, 16).replace("T", " ");
  if (offset === 0) return `${wall} (UTC)`;
  const minutes = Math.abs(offset) / 60_000;
  return `${wall} (UTC${offset > 0 ? "+" : "-"}${formatTime(Math.floor(minutes / 60), Math.floor(minutes % 60))})`;
}

/** 两个时区在该时刻的墙上时间是否相同。 */
export function sameWallTime(instant: number, left: string, right: string): boolean {
  return zoneOffsetMs(left, instant) === zoneOffsetMs(right, instant);
}

/** 新任务首次选“定时”时的计划：浏览器当地每天 02:00；拿不到有效时区时明确使用 UTC。 */
export function newTaskDailyCron(): string {
  const zone = browserTimeZone();
  return zone && zone !== UTC ? `CRON_TZ=${zone} 0 2 * * *` : "0 2 * * *";
}

/** 计划所用时区：前缀指定的时区，否则为后端默认的 UTC。 */
export function scheduleDisplayZone(spec: string): string {
  return splitCronZone(spec).zone || UTC;
}

// 仅接受完整十进制数字 token，并限制在 [min, max] 闭区间内；
// "*/5oops"、"1-5"、"MON"、混合列表等都不视为数字。
function parseBoundedInt(token: string, min: number, max: number): number | null {
  if (!/^\d{1,2}$/.test(token)) return null;
  const value = Number(token);
  return value >= min && value <= max ? value : null;
}

function parseStep(token: string, min: number, max: number): number | null {
  if (!token.startsWith("*/")) return null;
  return parseBoundedInt(token.slice(2), min, max);
}

function parseWeekdayList(token: string): string[] | null {
  const days = token.split(",");
  if (days.some((day) => parseBoundedInt(day, 0, 6) === null)) return null;
  return days.map((day) => String(Number(day)));
}

function formatTime(hour: number, minute: number): string {
  return `${String(hour).padStart(2, "0")}:${String(minute).padStart(2, "0")}`;
}

/**
 * cron 表达式的自然语言说明。只解释能确定语义的有限模式，
 * 其余（日期/月份限制、范围、名称、列表、descriptor、无法识别的时区、六段、越界等）
 * 返回 null，由调用方展示原表达式，避免把后端可解析的表达式误读成别的调度。
 * 说明里的钟点属于 `scheduleDisplayZone(cron)`，调用方须同时展示该时区。
 */
export function describeCron(cron: string): string | null {
  const { zone, expression } = splitCronZone(cron);
  if (zone !== null && !isKnownTimeZone(zone)) return null;
  const parts = expression.split(/\s+/);
  if (parts.length !== 5) return null;
  const [minute, hour, dayOfMonth, month, dayOfWeek] = parts;
  if (dayOfMonth !== ANY || month !== ANY) return null;

  if (dayOfWeek === ANY) {
    if (minute === ANY && hour === ANY) return i18n.t("cron.everyMinute");
    if (hour === ANY) {
      const step = parseStep(minute, 1, 59);
      if (step !== null) return i18n.t("cron.everyNMinutes", { n: step });
      const fixedMinute = parseBoundedInt(minute, 0, 59);
      if (fixedMinute !== null) return i18n.t("cron.hourlyAtMinute", { minute: fixedMinute });
      return null;
    }
    const fixedMinute = parseBoundedInt(minute, 0, 59);
    if (fixedMinute === null) return null;
    const hourStep = parseStep(hour, 1, 23);
    if (hourStep !== null) {
      return fixedMinute === 0
        ? i18n.t("cron.everyNHoursOnTheHour", { n: hourStep })
        : i18n.t("cron.everyNHoursAtMinute", { n: hourStep, minute: fixedMinute });
    }
    const fixedHour = parseBoundedInt(hour, 0, 23);
    if (fixedHour === null) return null;
    return i18n.t("cron.dailyAtTime", { time: formatTime(fixedHour, fixedMinute) });
  }

  const weekdays = parseWeekdayList(dayOfWeek);
  if (weekdays === null) return null;
  const days = weekdays.map((d) => getWeekdayName(d)).join(i18n.t("cron.weekdaySeparator"));
  if (hour === ANY) {
    const step = parseStep(minute, 1, 59);
    if (step === null) return null;
    return i18n.t("cron.weeklyDaysEveryNMinutes", { days, n: step });
  }
  const fixedMinute = parseBoundedInt(minute, 0, 59);
  const fixedHour = parseBoundedInt(hour, 0, 23);
  if (fixedMinute === null || fixedHour === null) return null;
  return i18n.t("cron.weeklyDaysAtTime", { days, time: formatTime(fixedHour, fixedMinute) });
}

/** 单独展示时使用的说明：未配置有固定文案，无法解释的表达式原样嵌入文案，明确指定的时区一并写出。 */
export function cronToNatural(cron: string | null | undefined): string {
  if (typeof cron !== "string" || cron.trim() === "") return i18n.t("cron.notConfigured");
  const schedule = describeCron(cron);
  if (schedule === null) return i18n.t("cron.byCronExpression", { cron: cron.trim() });
  const { zone } = splitCronZone(cron);
  return zone === null ? schedule : i18n.t("cron.inZone", { schedule, zone });
}

export type CronPreviewResult =
  | { status: "estimated"; nextAt: number }
  | { status: "empty" | "unsupported" | "no_match" };

const MINUTE_MS = 60_000;
const DAY_MS = 86_400_000;
const PREVIEW_HORIZON_YEARS = 5;

function range(min: number, max: number, step = 1): number[] {
  const values: number[] = [];
  for (let value = min; value <= max; value += step) values.push(value);
  return values;
}

// minute/hour：`*`、单个整数或从字段 0 开始对齐的 `*/N`。
function parseTimeField(token: string, max: number): number[] | null {
  if (token === ANY) return range(0, max);
  const step = parseStep(token, 1, max);
  if (step !== null) return range(0, max, step);
  const value = parseBoundedInt(token, 0, max);
  return value === null ? null : [value];
}

// DOM/month：`*`（返回 null 表示不限制）或单个整数；undefined 表示不支持。
function parseDateField(token: string, min: number, max: number): number | null | undefined {
  if (token === ANY) return null;
  const value = parseBoundedInt(token, min, max);
  return value === null ? undefined : value;
}

/**
 * 任务/策略编辑用的浏览器时钟预估，只覆盖有限五段语法：
 * minute/hour 为 `*`、整数或步长 `*&#47;N`（从字段 0 对齐），DOM 与 month 为 `*` 或整数，DOW 为 `*` 或 0–6 列表。
 * 无前缀按 UTC，`TZ=`/`CRON_TZ=` 按其 IANA 时区；descriptor、范围、名称、六段、越界、无法识别的时区
 * 一律 unsupported（不代表后端拒绝）。夏令时与后端调度库一致：跳过的钟点当天不运行，重复的钟点运行两次。
 * 日/周都受限时按标准 cron 取 OR；仅搜索 now 起五年（不含上界），找不到返回 no_match。
 * 结果不是调度事实，服务端 nextRunAt 为准。
 */
export function nextRunPreview(cron: string, now: Date): CronPreviewResult {
  if (cron.trim() === "") return { status: "empty" };
  const { zone: explicitZone, expression } = splitCronZone(cron);
  const zone = explicitZone ?? UTC;
  const nowMs = now.getTime();
  if (!Number.isFinite(nowMs) || !isKnownTimeZone(zone)) return { status: "unsupported" };

  const parts = expression.split(/\s+/);
  if (parts.length !== 5) return { status: "unsupported" };
  const [minuteToken, hourToken, domToken, monthToken, dowToken] = parts;
  const minutes = parseTimeField(minuteToken, 59);
  const hours = parseTimeField(hourToken, 23);
  const dayOfMonth = parseDateField(domToken, 1, 31);
  const month = parseDateField(monthToken, 1, 12);
  const weekdays = dowToken === ANY ? null : parseWeekdayList(dowToken)?.map(Number);
  if (minutes === null || hours === null || dayOfMonth === undefined || month === undefined || weekdays === undefined) {
    return { status: "unsupported" };
  }
  const weekdaySet = weekdays === null ? null : new Set(weekdays);

  // 用克隆 + setUTC* 而非 Date.UTC：Date.UTC 会把 0–99 年映射到 1900–1999。
  // setUTCFullYear 保留日期归一化（2 月 29 日 + 5 年 → 3 月 1 日），上界不含。
  const horizon = new Date(nowMs);
  horizon.setUTCFullYear(horizon.getUTCFullYear() + PREVIEW_HORIZON_YEARS);
  const horizonMs = horizon.getTime();
  // 日历在计划时区内推进：把墙上时间当作 UTC 字段处理，命中后再换算成真实时刻。
  const dayStart = new Date(nowMs + zoneOffsetMs(zone, nowMs));
  dayStart.setUTCHours(0, 0, 0, 0);

  // 逐个真实存在的日历日筛选日期，再按升序枚举日内 hour/minute。末尾多看一天以覆盖时区偏移。
  for (let dayMs = dayStart.getTime(); dayMs < horizonMs + DAY_MS; dayMs += DAY_MS) {
    const day = new Date(dayMs);
    if (month !== null && day.getUTCMonth() + 1 !== month) continue;
    const domMatches = dayOfMonth === null || day.getUTCDate() === dayOfMonth;
    const dowMatches = weekdaySet === null || weekdaySet.has(day.getUTCDay());
    const dateMatches =
      dayOfMonth !== null && weekdaySet !== null ? domMatches || dowMatches : domMatches && dowMatches;
    if (!dateMatches) continue;
    const nextAt = firstInstantOfDay(zone, dayMs, hours, minutes, nowMs);
    if (nextAt === null) continue;
    return nextAt >= horizonMs ? { status: "no_match" } : { status: "estimated", nextAt };
  }
  return { status: "no_match" };
}

/** 计划时区某个日历日内严格晚于 `after` 的最早时刻；当天没有（含被夏令时跳过）时返回 null。 */
function firstInstantOfDay(zone: string, dayMs: number, hours: number[], minutes: number[], after: number): number | null {
  // 当天前后各取一个偏移：相同则全天只有一种换算，不同则当天附近发生切换，逐个候选核对。
  const before = zoneOffsetMs(zone, dayMs - DAY_MS);
  const following = zoneOffsetMs(zone, dayMs + 2 * DAY_MS);
  const offsets = before === following ? [before] : [before, following];
  let best: number | null = null;
  for (const hour of hours) {
    for (const minute of minutes) {
      const wall = dayMs + hour * 60 * MINUTE_MS + minute * MINUTE_MS;
      for (const offset of offsets) {
        const candidate = wall - offset;
        if (candidate <= after || (best !== null && candidate >= best)) continue;
        if (offsets.length > 1 && zoneOffsetMs(zone, candidate) !== offset) continue;
        best = candidate;
      }
      if (best !== null && offsets.length === 1) return best;
    }
  }
  return best;
}

export type CronBuilderScheduleType = "minutes" | "hours" | "daily" | "weekly" | "monthly" | "custom";

export type CronBuilderState = {
  scheduleType: CronBuilderScheduleType;
  minutesInterval: string;
  hoursInterval: string;
  hoursMinute: string;
  time: string;
  weekdays: string[];
  dayOfMonth: string;
};

export const DEFAULT_CRON_BUILDER_STATE: CronBuilderState = {
  scheduleType: "daily",
  minutesInterval: "30",
  hoursInterval: "2",
  hoursMinute: "0",
  time: "02:00",
  weekdays: ["0"],
  dayOfMonth: "1",
};

/**
 * Parses a raw cron expression into visual builder state without mutating the input.
 * Only strict bounded decimal integers or step syntax enter builder tabs;
 * `* * * * *`, ranges, lists (outside DOW), descriptors, TZ=/CRON_TZ= prefixes, or 6-field crons fall back to `custom`;
 * strip the prefix with `splitCronZone` first when the zone is handled separately.
 */
export function parseCronBuilderState(rawCron: string): Partial<CronBuilderState> & { scheduleType: CronBuilderScheduleType } {
  const trimmed = rawCron.trim();
  if (!trimmed) {
    return { scheduleType: "daily" };
  }
  const parts = trimmed.split(/\s+/);
  if (parts.length !== 5) {
    return { scheduleType: "custom" };
  }
  const [min, hr, dom, mon, dow] = parts;

  if (hr === ANY && dom === ANY && mon === ANY && dow === ANY) {
    const minStep = parseStep(min, 1, 59);
    if (minStep !== null) {
      return { scheduleType: "minutes", minutesInterval: String(minStep) };
    }
    return { scheduleType: "custom" };
  }

  if (dom === ANY && mon === ANY && dow === ANY) {
    const hrStep = parseStep(hr, 1, 23);
    const fixedMin = parseBoundedInt(min, 0, 59);
    if (hrStep !== null && fixedMin !== null) {
      return { scheduleType: "hours", hoursInterval: String(hrStep), hoursMinute: String(fixedMin) };
    }
    const fixedHr = parseBoundedInt(hr, 0, 23);
    if (fixedHr !== null && fixedMin !== null) {
      return { scheduleType: "daily", time: formatTime(fixedHr, fixedMin) };
    }
    return { scheduleType: "custom" };
  }

  if (dom === ANY && mon === ANY && dow !== ANY) {
    const fixedMin = parseBoundedInt(min, 0, 59);
    const fixedHr = parseBoundedInt(hr, 0, 23);
    const weekdays = parseWeekdayList(dow);
    if (fixedMin !== null && fixedHr !== null && weekdays !== null) {
      return { scheduleType: "weekly", weekdays, time: formatTime(fixedHr, fixedMin) };
    }
    return { scheduleType: "custom" };
  }

  if (dom !== ANY && mon === ANY && dow === ANY) {
    const fixedMin = parseBoundedInt(min, 0, 59);
    const fixedHr = parseBoundedInt(hr, 0, 23);
    const fixedDom = parseBoundedInt(dom, 1, 31);
    if (fixedMin !== null && fixedHr !== null && fixedDom !== null) {
      return { scheduleType: "monthly", dayOfMonth: String(fixedDom), time: formatTime(fixedHr, fixedMin) };
    }
    return { scheduleType: "custom" };
  }

  return { scheduleType: "custom" };
}

function parseTimeString(time: string): { hour: number; minute: number } | null {
  const parts = time.split(":");
  if (parts.length !== 2) return null;
  const hour = parseBoundedInt(parts[0] ?? "", 0, 23);
  const minute = parseBoundedInt(parts[1] ?? "", 0, 59);
  if (hour === null || minute === null) return null;
  return { hour, minute };
}

export function buildCronExpression(state: CronBuilderState): string | null {
  switch (state.scheduleType) {
    case "minutes": {
      const interval = parseBoundedInt(state.minutesInterval.trim(), 1, 59);
      return interval === null ? null : `*/${interval} * * * *`;
    }
    case "hours": {
      const interval = parseBoundedInt(state.hoursInterval.trim(), 1, 23);
      const minute = parseBoundedInt(state.hoursMinute.trim(), 0, 59);
      return interval === null || minute === null ? null : `${minute} */${interval} * * *`;
    }
    case "daily": {
      const parsed = parseTimeString(state.time);
      return parsed === null ? null : `${parsed.minute} ${parsed.hour} * * *`;
    }
    case "weekly": {
      const parsed = parseTimeString(state.time);
      if (parsed === null) return null;
      const validWeekdays = [...new Set(state.weekdays)].filter((d) => parseBoundedInt(d, 0, 6) !== null).sort();
      if (validWeekdays.length === 0) return null;
      return `${parsed.minute} ${parsed.hour} * * ${validWeekdays.join(",")}`;
    }
    case "monthly": {
      const parsed = parseTimeString(state.time);
      const dom = parseBoundedInt(state.dayOfMonth.trim(), 1, 31);
      return parsed === null || dom === null ? null : `${parsed.minute} ${parsed.hour} ${dom} * *`;
    }
    case "custom":
      return null;
  }
}
