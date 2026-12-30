import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { getLanguage, setLanguage, type SupportedLanguage } from "@/i18n";
import {
  buildCronExpression,
  cronToNatural,
  describeCron,
  formatInstantInZone,
  newTaskDailyCron,
  nextRunPreview,
  parseCronBuilderState,
  sameWallTime,
  scheduleDisplayZone,
  splitCronZone,
} from "./cron-utils";

const fallback = (cron: string) => `By expression ${cron}`;

describe("cronToNatural", () => {
  let previousLanguage: SupportedLanguage;

  beforeAll(async () => {
    previousLanguage = getLanguage();
    await setLanguage("en");
  });

  afterAll(async () => {
    await setLanguage(previousLanguage);
  });

  it.each([
    ["* * * * *", "Every minute"],
    ["*/15 * * * *", "Every 15 minutes"],
    ["*/1 * * * *", "Every 1 minutes"],
    ["*/59 * * * *", "Every 59 minutes"],
    ["7 * * * *", "Every hour at minute 7"],
    ["0 * * * *", "Every hour at minute 0"],
    ["0 */6 * * *", "Every 6 hours on the hour"],
    ["30 */2 * * *", "Every 2 hours at minute 30"],
    ["0 2 * * *", "Daily at 02:00"],
    ["59 23 * * *", "Daily at 23:59"],
    ["  0 2 * * *  ", "Daily at 02:00"],
    ["0 9 * * 1", "Mon at 09:00"],
    ["15 8 * * 1,3,5", "Mon, Wed, Fri at 08:15"],
    ["0 3 * * 0", "Sun at 03:00"],
    ["*/10 * * * 6,0", "Sat, Sun every 10 minutes"],
  ])("explains deterministic pattern %s", (cron, expected) => {
    expect(cronToNatural(cron)).toBe(expected);
  });

  it.each([
    // Day-of-month / month restrictions must never be read as daily or weekly.
    "0 2 1 * *",
    "0 2 * 1 *",
    "0 2 * 1 1",
    "0 2 1 * 1",
    // Ranges, names, steps and lists outside the supported subset.
    "0 2 * * 1-5",
    "0 2 * * MON",
    "0 2 * * 7",
    "0 2 * * 1,",
    "0,30 * * * *",
    "0 1,13 * * *",
    "0-10 * * * *",
    "*/5oops * * * *",
    "*/0 * * * *",
    "*/60 * * * *",
    "0 */24 * * *",
    "0 */0 * * *",
    "*/5 */2 * * *",
    "0 * * * 1",
    "5 */2 * * 1",
    // Out-of-range numbers.
    "60 * * * *",
    "0 24 * * *",
    "000 2 * * *",
    // Descriptors, unknown zones and field-count mismatches.
    "@daily",
    "@every 1h",
    "CRON_TZ=Asia/Shanghai @daily",
    "CRON_TZ=Mars/Olympus 0 2 * * *",
    "TZ=asia/shanghai 0 2 * * *",
    "TZ=Asia/Shanghai",
    "0 0 2 * * *",
    "0 2 * *",
  ])("shows the raw expression for undetermined pattern %s", (cron) => {
    expect(cronToNatural(cron)).toBe(fallback(cron));
    expect(describeCron(cron)).toBeNull();
  });

  it("explains the fields after an explicit zone and always names that zone", () => {
    expect(describeCron("CRON_TZ=Asia/Shanghai 0 2 * * *")).toBe("Daily at 02:00");
    expect(cronToNatural("CRON_TZ=Asia/Shanghai 0 2 * * *")).toBe("Daily at 02:00 (Asia/Shanghai)");
    expect(cronToNatural("TZ=UTC 0 9 * * 1")).toBe("Mon at 09:00 (UTC)");
  });

  it.each([undefined, null, "", "   "])("returns the not-configured label for %j", (cron) => {
    expect(cronToNatural(cron)).toBe("Not configured");
  });

  it("follows the active language for the same expression", async () => {
    expect(cronToNatural("0 2 * * *")).toBe("Daily at 02:00");
    await setLanguage("zh");
    expect(cronToNatural("0 2 * * *")).toBe("每天 02:00 执行");
    expect(cronToNatural("7 * * * *")).toBe("每小时第 7 分钟");
    expect(cronToNatural("0 9 * * 5")).toBe("每周五 09:00 执行");
    expect(cronToNatural("15 8 * * 1,3,5")).toBe("每周一、周三、周五 08:15 执行");
    expect(cronToNatural("*/10 * * * 6,0")).toBe("每周六、周日 每 10 分钟执行一次");
    await setLanguage("en");
    expect(cronToNatural("0 2 * * *")).toBe("Daily at 02:00");
  });
});

describe("parseCronBuilderState", () => {
  it.each([
    ["*/15 * * * *", { scheduleType: "minutes", minutesInterval: "15" }],
    ["30 */5 * * *", { scheduleType: "hours", hoursInterval: "5", hoursMinute: "30" }],
    ["0 2 * * *", { scheduleType: "daily", time: "02:00" }],
    ["15 8 * * 1,3,5", { scheduleType: "weekly", weekdays: ["1", "3", "5"], time: "08:15" }],
    ["0 2 15 * *", { scheduleType: "monthly", dayOfMonth: "15", time: "02:00" }],
  ])("parses deterministic %s into builder tab", (cron, expected) => {
    expect(parseCronBuilderState(cron)).toEqual(expected);
  });

  it.each([
    "* * * * *",
    "0-10 * * * *",
    "0,30 * * * *",
    "0 2 * * 1-5",
    "0 2 * * MON",
    "0 2 1-15 * *",
    "@daily",
    "TZ=UTC 0 2 * * *",
    "CRON_TZ=Asia/Shanghai 0 2 * * *",
    "0 0 2 * * *",
  ])("falls back %s to custom without altering expression", (cron) => {
    expect(parseCronBuilderState(cron)).toEqual({ scheduleType: "custom" });
  });
});

describe("schedule zones", () => {
  afterEach(() => { vi.restoreAllMocks(); });

  const browserZone = (timeZone: string) => {
    const options = new Intl.DateTimeFormat().resolvedOptions();
    vi.spyOn(Intl.DateTimeFormat.prototype, "resolvedOptions").mockReturnValue({ ...options, timeZone });
  };

  it.each([
    ["0 2 * * *", "UTC"],
    ["@daily", "UTC"],
    ["CRON_TZ=Asia/Shanghai 0 2 * * *", "Asia/Shanghai"],
    ["  TZ=America/New_York 0 2 * * *", "America/New_York"],
    ["TZ= 0 2 * * *", "UTC"],
  ])("names the zone %s runs in", (cron, expected) => {
    expect(scheduleDisplayZone(cron)).toBe(expected);
  });

  it("splits the prefix without touching the fields", () => {
    expect(splitCronZone(" TZ=Europe/Paris   0 2 * * 1-5 ")).toEqual({
      prefix: "TZ=Europe/Paris", zone: "Europe/Paris", expression: "0 2 * * 1-5",
    });
    expect(splitCronZone("CRON_TZ=Europe/Paris")).toEqual({
      prefix: "CRON_TZ=Europe/Paris", zone: "Europe/Paris", expression: "",
    });
    expect(splitCronZone("@daily")).toEqual({ prefix: "", zone: null, expression: "@daily" });
  });

  it.each([
    ["Asia/Shanghai", "CRON_TZ=Asia/Shanghai 0 2 * * *"],
    ["America/Argentina/Buenos_Aires", "CRON_TZ=America/Argentina/Buenos_Aires 0 2 * * *"],
    // Without a usable zone name the schedule falls back to plain UTC.
    ["UTC", "0 2 * * *"],
    ["Etc/UTC", "0 2 * * *"],
    ["Etc/Unknown", "0 2 * * *"],
    ["+08:00", "0 2 * * *"],
    ["", "0 2 * * *"],
  ])("starts a new task daily at 02:00 in browser zone %j", (zone, expected) => {
    browserZone(zone);
    expect(newTaskDailyCron()).toBe(expected);
  });

  it("formats one instant in different zones across the date line", () => {
    const instant = Date.parse("2026-12-30T18:00:00Z");
    expect(formatInstantInZone(instant, "Asia/Shanghai")).toBe("2026-12-31 02:00 (UTC+08:00)");
    expect(formatInstantInZone(instant, "America/New_York")).toBe("2026-12-30 13:00 (UTC-05:00)");
    expect(formatInstantInZone(instant, "Asia/Kolkata")).toBe("2026-12-30 23:30 (UTC+05:30)");
    expect(formatInstantInZone(instant, "UTC")).toBe("2026-12-30 18:00 (UTC)");
    expect(sameWallTime(instant, "Asia/Shanghai", "Asia/Singapore")).toBe(true);
    expect(sameWallTime(instant, "Asia/Shanghai", "UTC")).toBe(false);
  });
});

const at = (iso: string) => new Date(iso);
const estimated = (iso: string) => ({ status: "estimated", nextAt: Date.parse(iso) });

describe("nextRunPreview", () => {
  it.each([
    ["*/15 * * * *", "2026-10-15T10:07:42Z", "2026-10-15T10:15:00Z"],
    ["*/15 * * * *", "2026-10-15T10:15:00Z", "2026-10-15T10:30:00Z"],
    ["*/59 * * * *", "2026-10-15T10:59:30Z", "2026-10-15T11:00:00Z"],
    ["30 */5 * * *", "2026-10-15T22:40:00Z", "2026-10-16T00:30:00Z"],
    ["0 2 1 * *", "2026-10-15T10:00:00Z", "2026-11-01T02:00:00Z"],
    ["0 2 31 * *", "2026-04-30T10:00:00Z", "2026-05-31T02:00:00Z"],
    ["0 2 29 2 *", "2027-03-01T00:00:00Z", "2028-02-29T02:00:00Z"],
    // DOM and DOW both restricted: standard cron OR, so the next Monday wins.
    ["0 2 1 * 1", "2026-10-02T00:00:00Z", "2026-10-05T02:00:00Z"],
  ])("estimates %s after %s as %s (UTC)", (cron, now, expected) => {
    expect(nextRunPreview(cron, at(now))).toEqual(estimated(expected));
  });

  it("returns no_match when nothing matches within five years", () => {
    expect(nextRunPreview("0 2 30 2 *", at("2026-10-15T00:00:00Z"))).toEqual({ status: "no_match" });
    expect(nextRunPreview("0 0 31 4 *", at("2026-10-15T00:00:00Z"))).toEqual({ status: "no_match" });
  });

  it("bounds the search to five years after now, exclusive", () => {
    // 2100 is not a leap year, so Feb 29 skips from 2096 to 2104 (eight years).
    expect(nextRunPreview("0 2 29 2 *", at("2096-02-29T02:00:00Z"))).toEqual({ status: "no_match" });
    // Horizon 2104-02-28T02:00Z stops just before the 2104 occurrence.
    expect(nextRunPreview("0 2 29 2 *", at("2099-02-28T02:00:00Z"))).toEqual({ status: "no_match" });
    // Horizon 2104-03-01T02:00Z includes the 2104-02-29 occurrence.
    expect(nextRunPreview("0 2 29 2 *", at("2099-03-01T02:00:00Z"))).toEqual(estimated("2104-02-29T02:00:00Z"));
    expect(nextRunPreview("0 2 29 2 *", at("2023-02-28T02:00:00Z"))).toEqual(estimated("2024-02-29T02:00:00Z"));
    expect(nextRunPreview("0 2 1 3 *", at("2026-03-01T02:00:00Z"))).toEqual(estimated("2027-03-01T02:00:00Z"));
  });

  it("keeps years 0–99 intact instead of remapping them to 1900–1999", () => {
    expect(nextRunPreview("*/15 * * * *", at("0050-10-15T10:07:42Z"))).toEqual(estimated("0050-10-15T10:15:00Z"));
    expect(nextRunPreview("0 0 * * *", at("0000-06-01T12:00:00Z"))).toEqual(estimated("0000-06-02T00:00:00Z"));
    expect(nextRunPreview("0 0 1 1 *", at("0099-12-31T12:00:00Z"))).toEqual(estimated("0100-01-01T00:00:00Z"));
    // Year 100 is not a leap year: Feb 29 skips 0096 -> 0104, beyond the 0101-03-01 horizon.
    expect(nextRunPreview("0 2 29 2 *", at("0096-02-29T02:00:00Z"))).toEqual({ status: "no_match" });
    // Horizon 0104-03-01T02:00Z includes the 0104-02-29 occurrence.
    expect(nextRunPreview("0 2 29 2 *", at("0099-03-01T02:00:00Z"))).toEqual(estimated("0104-02-29T02:00:00Z"));
  });

  it.each([
    // 02:00 in Shanghai is 18:00Z on the previous UTC day.
    ["CRON_TZ=Asia/Shanghai 0 2 * * *", "2026-10-15T10:00:00Z", "2026-10-15T18:00:00Z"],
    ["CRON_TZ=Asia/Shanghai 0 2 * * *", "2026-10-15T18:00:00Z", "2026-10-16T18:00:00Z"],
    // Weekday and day of month belong to the zone's calendar, not to UTC's.
    ["CRON_TZ=Asia/Shanghai 0 2 * * 1", "2026-10-15T10:00:00Z", "2026-10-18T18:00:00Z"],
    ["CRON_TZ=Asia/Shanghai 0 2 1 * *", "2026-10-15T10:00:00Z", "2026-10-31T18:00:00Z"],
    ["TZ=America/New_York 30 22 * * 0", "2026-10-15T10:00:00Z", "2026-10-19T02:30:00Z"],
    ["TZ=UTC 0 2 * * *", "2026-10-15T10:00:00Z", "2026-10-16T02:00:00Z"],
  ])("estimates %s after %s in its own zone", (cron, now, expected) => {
    expect(nextRunPreview(cron, at(now))).toEqual(estimated(expected));
  });

  it("follows America/New_York daylight saving the way the scheduler does", () => {
    const daily = "CRON_TZ=America/New_York 0 2 * * *";
    // 02:00 does not exist on 2026-03-08, so that day is skipped and the UTC hour shifts afterwards.
    expect(nextRunPreview(daily, at("2026-03-06T12:00:00Z"))).toEqual(estimated("2026-03-07T07:00:00Z"));
    expect(nextRunPreview(daily, at("2026-03-07T07:00:00Z"))).toEqual(estimated("2026-03-09T06:00:00Z"));
    // 01:30 happens twice on 2026-11-01 and runs both times.
    const repeated = "CRON_TZ=America/New_York 30 1 * * *";
    expect(nextRunPreview(repeated, at("2026-11-01T00:00:00Z"))).toEqual(estimated("2026-11-01T05:30:00Z"));
    expect(nextRunPreview(repeated, at("2026-11-01T05:30:00Z"))).toEqual(estimated("2026-11-01T06:30:00Z"));
    expect(nextRunPreview(repeated, at("2026-11-01T06:30:00Z"))).toEqual(estimated("2026-11-02T06:30:00Z"));
  });

  it.each([
    "TZ=Asia/Shanghai",
    "TZ= 0 2 * * *",
    "CRON_TZ=Mars/Olympus 0 2 * * *",
    "CRON_TZ=Asia/Shanghai @daily",
    "CRON_TZ=Asia/Shanghai 0 2 * * 1-5",
  ])("does not guess %s", (cron) => {
    expect(nextRunPreview(cron, at("2026-10-15T00:00:00Z"))).toEqual({ status: "unsupported" });
  });

  it("is strictly after now and ignores sub-minute precision", () => {
    expect(nextRunPreview("* * * * *", at("2026-10-15T10:07:00Z"))).toEqual(estimated("2026-10-15T10:08:00Z"));
    expect(nextRunPreview("* * * * *", at("2026-10-15T10:07:59.999Z"))).toEqual(estimated("2026-10-15T10:08:00Z"));
    expect(nextRunPreview("0 0 * * *", at("2026-12-31T23:59:30Z"))).toEqual(estimated("2027-01-01T00:00:00Z"));
  });

  it("aligns steps to the field zero across hour and day boundaries", () => {
    expect(nextRunPreview("*/7 * * * *", at("2026-10-15T10:57:00Z"))).toEqual(estimated("2026-10-15T11:00:00Z"));
    expect(nextRunPreview("*/25 * * * *", at("2026-10-15T23:51:00Z"))).toEqual(estimated("2026-10-16T00:00:00Z"));
    expect(nextRunPreview("0 */7 * * *", at("2026-10-15T21:00:00Z"))).toEqual(estimated("2026-10-16T00:00:00Z"));
    expect(nextRunPreview("*/10 */6 * * *", at("2026-10-15T00:55:00Z"))).toEqual(estimated("2026-10-15T06:00:00Z"));
  });

  it("matches any of several weekdays", () => {
    // 2026-10-15 is a Thursday.
    expect(nextRunPreview("15 8 * * 1,3,5", at("2026-10-15T09:00:00Z"))).toEqual(estimated("2026-10-16T08:15:00Z"));
    expect(nextRunPreview("15 8 * * 1,3,5", at("2026-10-16T09:00:00Z"))).toEqual(estimated("2026-10-19T08:15:00Z"));
    expect(nextRunPreview("0 3 * * 6,0", at("2026-10-15T09:00:00Z"))).toEqual(estimated("2026-10-17T03:00:00Z"));
    expect(nextRunPreview("0 3 * * 0", at("2026-10-15T09:00:00Z"))).toEqual(estimated("2026-10-18T03:00:00Z"));
  });

  it("combines month restrictions with steps and day filters", () => {
    expect(nextRunPreview("*/30 * * 12 *", at("2026-10-15T10:00:00Z"))).toEqual(estimated("2026-12-01T00:00:00Z"));
    expect(nextRunPreview("*/30 * * 10 *", at("2026-10-15T10:10:00Z"))).toEqual(estimated("2026-10-15T10:30:00Z"));
    expect(nextRunPreview("0 */12 * 1 1", at("2026-10-15T10:00:00Z"))).toEqual(estimated("2027-01-04T00:00:00Z"));
    expect(nextRunPreview("0 9 15 * *", at("2026-10-15T09:00:00Z"))).toEqual(estimated("2026-11-15T09:00:00Z"));
    // DOM restricted with DOW *, and DOW restricted with DOM *: only the restricted field applies.
    expect(nextRunPreview("0 9 20 * *", at("2026-10-15T00:00:00Z"))).toEqual(estimated("2026-10-20T09:00:00Z"));
    expect(nextRunPreview("0 9 * 11 2", at("2026-10-15T00:00:00Z"))).toEqual(estimated("2026-11-03T09:00:00Z"));
  });

  it("never normalizes a missing calendar day into a match", () => {
    expect(nextRunPreview("0 0 31 * *", at("2026-09-01T00:00:00Z"))).toEqual(estimated("2026-10-31T00:00:00Z"));
    expect(nextRunPreview("0 0 31 6 *", at("2026-05-31T00:00:00Z"))).toEqual({ status: "no_match" });
    expect(nextRunPreview("0 0 29 2 *", at("2026-02-01T00:00:00Z"))).toEqual(estimated("2028-02-29T00:00:00Z"));
  });

  it.each([
    ["minutes", "*/5 * * * *", "2026-10-15T10:07:42Z", "2026-10-15T10:10:00Z"],
    ["minutes default", "*/1 * * * *", "2026-10-15T10:07:42Z", "2026-10-15T10:08:00Z"],
    ["hours", "15 */2 * * *", "2026-10-15T10:20:00Z", "2026-10-15T12:15:00Z"],
    ["daily", "30 2 * * *", "2026-10-15T10:00:00Z", "2026-10-16T02:30:00Z"],
    ["weekly", "0 9 * * 1,5", "2026-10-15T10:00:00Z", "2026-10-16T09:00:00Z"],
    ["weekly without days", "0 9 * * *", "2026-10-15T10:00:00Z", "2026-10-16T09:00:00Z"],
    ["monthly", "0 2 31 * *", "2026-10-15T10:00:00Z", "2026-10-31T02:00:00Z"],
    ["custom with padded zeros", "05 09 * * *", "2026-10-15T10:00:00Z", "2026-10-16T09:05:00Z"],
    ["custom with extra whitespace", "  0   2  * *  * ", "2026-10-15T10:00:00Z", "2026-10-16T02:00:00Z"],
  ])("estimates generator mode %s (%s)", (_mode, cron, now, expected) => {
    expect(nextRunPreview(cron, at(now))).toEqual(estimated(expected));
  });

  it.each(["", "   ", "\t\n"])("returns empty for blank input %j", (cron) => {
    expect(nextRunPreview(cron, at("2026-10-15T10:00:00Z"))).toEqual({ status: "empty" });
  });

  it("returns unsupported for an invalid Date", () => {
    expect(nextRunPreview("* * * * *", new Date(Number.NaN))).toEqual({ status: "unsupported" });
  });

  it.each([
    // Field counts and descriptors.
    "0 2 * *",
    "0 0 2 * * *",
    "@daily",
    "@every 1h",
    // Zero steps, out-of-range values and step bounds.
    "*/0 * * * *",
    "*/60 * * * *",
    "0 */0 * * *",
    "0 */24 * * *",
    "60 * * * *",
    "0 24 * * *",
    "0 2 0 * *",
    "0 2 32 * *",
    "0 2 * 0 *",
    "0 2 * 13 *",
    "0 2 * * 7",
    "000 2 * * *",
    "-1 2 * * *",
    // Trailing garbage, names, ranges, lists outside DOW, steps outside minute/hour.
    "*/5oops * * * *",
    "5x * * * *",
    "0 2 * * MON",
    "0 2 * JAN *",
    "0 2 * * 1-5",
    "0-10 * * * *",
    "0,30 * * * *",
    "0 1,13 * * *",
    "0 2 1,15 * *",
    "0 2 */2 * *",
    "0 2 * */3 *",
    "0 2 * * */2",
    "0 2 ? * *",
    "0 2 L * *",
    // Empty weekday list members.
    "0 2 * * 1,",
    "0 2 * * ,1",
    "0 2 * * 1,,3",
  ])("returns unsupported for %s", (cron) => {
    expect(nextRunPreview(cron, at("2026-10-15T10:00:00Z"))).toEqual({ status: "unsupported" });
  });

  it("yields the next UTC minute around America/New_York DST transitions", () => {
    // Spring forward: 2026-03-08 02:00 EST -> 03:00 EDT (07:00Z).
    expect(nextRunPreview("* * * * *", at("2026-03-08T06:59:30Z"))).toEqual(estimated("2026-03-08T07:00:00Z"));
    expect(nextRunPreview("* * * * *", at("2026-03-08T07:00:00Z"))).toEqual(estimated("2026-03-08T07:01:00Z"));
    // Fall back: 2026-11-01 02:00 EDT -> 01:00 EST (06:00Z).
    expect(nextRunPreview("* * * * *", at("2026-11-01T05:59:59Z"))).toEqual(estimated("2026-11-01T06:00:00Z"));
    expect(nextRunPreview("* * * * *", at("2026-11-01T06:00:00Z"))).toEqual(estimated("2026-11-01T06:01:00Z"));
    // A UTC-fixed daily time stays at the same instant regardless of local offset changes.
    expect(nextRunPreview("30 6 * * *", at("2026-03-08T00:00:00Z"))).toEqual(estimated("2026-03-08T06:30:00Z"));
    expect(nextRunPreview("30 6 * * *", at("2026-11-01T00:00:00Z"))).toEqual(estimated("2026-11-01T06:30:00Z"));
  });

  it("returns the same instant for equivalent Date objects regardless of construction", () => {
    const instant = Date.parse("2026-10-15T10:07:42Z");
    const fromLocalParts = new Date(instant);
    const viaLocal = new Date(
      fromLocalParts.getFullYear(),
      fromLocalParts.getMonth(),
      fromLocalParts.getDate(),
      fromLocalParts.getHours(),
      fromLocalParts.getMinutes(),
      fromLocalParts.getSeconds(),
    );
    expect(nextRunPreview("0 */5 * * *", viaLocal)).toEqual(nextRunPreview("0 */5 * * *", new Date(instant)));
    expect(nextRunPreview("0 */5 * * *", viaLocal)).toEqual(estimated("2026-10-15T15:00:00Z"));
  });

  it("never widens weekly schedule with empty weekdays to wildcard *", () => {
    expect(
      buildCronExpression({
        scheduleType: "weekly",
        minutesInterval: "30",
        hoursInterval: "2",
        hoursMinute: "0",
        time: "02:00",
        weekdays: [],
        dayOfMonth: "1",
      }),
    ).toBeNull();
  });
});
