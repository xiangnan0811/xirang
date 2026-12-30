import { useCallback, useEffect, useId, useState } from "react";
import { CalendarClock } from "lucide-react";
import { useTranslation } from "react-i18next";
import { CronBuilderFields } from "@/components/cron-generator.fields";
import type { CronGeneratorBaseProps } from "@/components/cron-generator";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { useVisibilityPolling } from "@/hooks/use-visibility-polling";
import {
  browserTimeZone,
  buildCronExpression,
  DEFAULT_CRON_BUILDER_STATE,
  describeCron,
  formatInstantInZone,
  isKnownTimeZone,
  nextRunPreview,
  parseCronBuilderState,
  sameWallTime,
  scheduleDisplayZone,
  splitCronZone,
  type CronBuilderScheduleType,
  type CronBuilderState,
} from "@/lib/cron-utils";

/** `prefix` is written back verbatim, so an existing `TZ=` schedule keeps its own spelling. */
type ZoneChoice = { prefix: string; zone: string };

type ScheduleState = {
  builder: CronBuilderState;
  zone: ZoneChoice;
  /** Zone of the schedule as it was handed in; stays selectable after switching away. */
  original: ZoneChoice;
  /** Zone to return to when a calendar frequency, which picked the browser zone by itself, is left again. */
  automaticFrom: ZoneChoice | null;
  /** Last builder settings that formed a schedule, restored when the frequency changes. */
  validBuilder: CronBuilderState;
  /** Last custom expression, restored when returning to the custom frequency. */
  customDraft: string | null;
};

const UTC_ZONE: ZoneChoice = { prefix: "", zone: "UTC" };

function isCalendar(type: CronBuilderScheduleType): boolean {
  return type === "daily" || type === "weekly" || type === "monthly";
}

/** Reads a spec without changing it; anything the fields cannot represent opens as a custom expression. */
function readSpec(spec: string): { builder: CronBuilderState; zone: ZoneChoice } {
  const { prefix, zone, expression } = splitCronZone(spec);
  const known = zone === null || isKnownTimeZone(zone);
  const parsed = known && expression ? parseCronBuilderState(expression) : { scheduleType: "custom" as const };
  return {
    builder: { ...DEFAULT_CRON_BUILDER_STATE, ...parsed },
    zone: known && zone !== null ? { prefix, zone } : UTC_ZONE,
  };
}

function initialState(spec: string): ScheduleState {
  const { builder, zone } = readSpec(spec);
  return {
    builder,
    zone,
    original: zone,
    automaticFrom: null,
    validBuilder: builder,
    customDraft: builder.scheduleType === "custom" && spec.trim() ? spec : null,
  };
}

export function ScheduleCronGenerator({
  id,
  value,
  onChange,
  disabled,
  busy,
  placeholder,
  onBuilderValidityChange,
}: CronGeneratorBaseProps) {
  const { t } = useTranslation();
  const generatedId = useId();
  const frequencyId = id ?? generatedId;
  const errorId = `${frequencyId}-error`;
  const hintId = `${frequencyId}-hint`;
  const [state, setState] = useState<ScheduleState>(() => initialState(value));
  const [previousValue, setPreviousValue] = useState(value);
  const [previousDisabled, setPreviousDisabled] = useState(Boolean(disabled));
  const [lastEmittedValue, setLastEmittedValue] = useState<string | null>(null);
  const [, setClock] = useState(() => ({ minute: Math.floor(Date.now() / 60000) }));

  if (previousDisabled !== Boolean(disabled)) {
    setPreviousDisabled(Boolean(disabled));
    if (disabled) setState(initialState(value));
  }
  if (previousValue !== value) {
    setPreviousValue(value);
    setLastEmittedValue(null);
    // Our own edits keep the chosen frequency and zone; anything else reopens the incoming schedule.
    if (value !== lastEmittedValue) setState(initialState(value));
  }

  const { builder, zone, original } = state;
  const custom = builder.scheduleType === "custom";
  const controlsDisabled = Boolean(disabled || busy);
  const spec = splitCronZone(value);
  const fieldsInvalid = !disabled && !custom && buildCronExpression(builder) === null;
  // The scheduler cannot parse a zone without fields, so never let one through.
  const zoneOnly = !disabled && custom && spec.zone !== null && spec.expression === "";
  const valid = !fieldsInvalid && !zoneOnly;
  useEffect(() => {
    onBuilderValidityChange?.(valid);
  }, [valid, onBuilderValidityChange]);

  const previewEnabled = valid && Boolean(value.trim());
  const sampleClock = useCallback(() => {
    if (document.hidden) return;
    const minute = Math.floor(Date.now() / 60000);
    setClock((previous) => previous.minute === minute ? previous : { minute });
  }, []);
  useVisibilityPolling(sampleClock, 1000, { enabled: previewEnabled, immediate: false });
  useEffect(() => {
    if (!previewEnabled) return;
    // A hidden parent render may omit the estimate. Restore it even if the
    // minute has not changed; ordinary polling still only updates each minute.
    const restoreVisiblePreview = () => {
      if (!document.hidden) setClock({ minute: Math.floor(Date.now() / 60000) });
    };
    window.addEventListener("focus", restoreVisiblePreview);
    document.addEventListener("visibilitychange", restoreVisiblePreview);
    return () => {
      window.removeEventListener("focus", restoreVisiblePreview);
      document.removeEventListener("visibilitychange", restoreVisiblePreview);
    };
  }, [previewEnabled]);

  const emit = (next: string) => {
    if (next === value) return;
    setLastEmittedValue(next);
    onChange(next);
  };

  const commit = (next: ScheduleState) => {
    const expression = buildCronExpression(next.builder);
    setState(expression === null ? next : { ...next, validBuilder: next.builder });
    if (expression !== null) emit(next.zone.prefix ? `${next.zone.prefix} ${expression}` : expression);
  };

  const local = browserTimeZone();

  const changeFrequency = (scheduleType: CronBuilderScheduleType) => {
    if (scheduleType === builder.scheduleType) return;
    if (scheduleType === "custom") {
      setState({ ...state, builder: { ...state.validBuilder, scheduleType } });
      if (state.customDraft !== null) emit(state.customDraft);
      return;
    }
    const typed = custom ? readSpec(value).builder : null;
    const next: ScheduleState = {
      ...state,
      builder: typed?.scheduleType === scheduleType ? typed : { ...state.validBuilder, scheduleType },
    };
    if (isCalendar(scheduleType)) {
      // A clock time is only meaningful in a zone. Coming from an interval or an empty schedule, use the
      // user's own and show it in the selector; an existing UTC time of day never moves by itself.
      const undecided = custom ? !value.trim() : !isCalendar(builder.scheduleType);
      if (undecided && !zone.prefix && local && local !== "UTC") {
        next.automaticFrom = zone;
        next.zone = { prefix: `CRON_TZ=${local}`, zone: local };
      }
    } else if (state.automaticFrom) {
      next.zone = state.automaticFrom;
      next.automaticFrom = null;
    }
    commit(next);
  };

  const changeZone = (name: string) => {
    const known = [original, zone].find((choice) => choice.zone === name);
    commit({
      ...state,
      automaticFrom: null,
      zone: known ?? (name === "UTC" ? UTC_ZONE : { prefix: `CRON_TZ=${name}`, zone: name }),
    });
  };

  const changeExpression = (next: string) => {
    setState({ ...state, zone: readSpec(next).zone, automaticFrom: null, customDraft: next });
    emit(next);
  };

  const zoneNames = [...new Set([...(local ? [local] : []), "UTC", original.zone, zone.zone])];
  const zoneLabel = (name: string) => name === local
    ? t("cron.zoneLocal", { zone: name })
    : name === original.zone && name !== "UTC" ? t("cron.zoneOriginal", { zone: name }) : name;

  const interval = Number(builder.scheduleType === "minutes" ? builder.minutesInterval : builder.hoursInterval);
  const note = fieldsInvalid ? null
    : builder.scheduleType === "minutes" && 60 % interval !== 0 ? t("cron.unevenMinutes")
      : builder.scheduleType === "hours" && 24 % interval !== 0 ? t("cron.unevenHours")
        : builder.scheduleType === "monthly" && Number(builder.dayOfMonth) > 28
          ? t("cron.missingDays", { day: Number(builder.dayOfMonth) }) : null;

  return (
    <div className="space-y-3">
      <div className="grid gap-3 sm:grid-cols-2">
        <div className="min-w-0">
          <label htmlFor={frequencyId} className="mb-1 block text-xs font-medium">{t("cron.executionFrequency")}</label>
          <Select
            id={frequencyId}
            value={builder.scheduleType}
            onChange={(e) => changeFrequency(e.target.value as CronBuilderScheduleType)}
            className="h-10 sm:h-9"
            disabled={controlsDisabled}
          >
            <option value="daily">{t("cron.daily")}</option>
            <option value="weekly">{t("cron.weekly")}</option>
            <option value="monthly">{t("cron.monthly")}</option>
            <option value="hours">{t("cron.byHour")}</option>
            <option value="minutes">{t("cron.byMinute")}</option>
            <option value="custom">{t("cron.customExpression")}</option>
          </Select>
        </div>
        {!custom ? (
          <div className="min-w-0">
            <label htmlFor={`${frequencyId}-zone`} className="mb-1 block text-xs font-medium">{t("cron.zoneLabel")}</label>
            <Select
              id={`${frequencyId}-zone`}
              value={zone.zone}
              onChange={(e) => changeZone(e.target.value)}
              className="h-10 sm:h-9"
              disabled={controlsDisabled}
            >
              {zoneNames.map((name) => <option key={name} value={name}>{zoneLabel(name)}</option>)}
            </Select>
          </div>
        ) : null}
      </div>

      {custom ? (
        <div>
          <label htmlFor={`${frequencyId}-expression`} className="mb-1 block text-xs font-medium">{t("cron.expression")}</label>
          <Input
            id={`${frequencyId}-expression`}
            value={value}
            onChange={(e) => changeExpression(e.target.value)}
            disabled={controlsDisabled}
            placeholder={placeholder ?? t("cron.placeholder")}
            className="h-10 font-mono sm:h-9"
            autoComplete="off"
            spellCheck={false}
            aria-invalid={zoneOnly || undefined}
            aria-describedby={zoneOnly ? `${hintId} ${errorId}` : hintId}
          />
          <p id={hintId} className="mt-1 text-xs text-muted-foreground">{t("cron.expressionHint")}</p>
        </div>
      ) : (
        <CronBuilderFields
          state={builder}
          onChange={(patch) => commit({ ...state, builder: { ...builder, ...patch } })}
          disabled={controlsDisabled}
          invalid={fieldsInvalid}
          errorId={errorId}
        />
      )}

      {!valid ? (
        <p id={errorId} role="alert" className="text-xs text-destructive">
          {t(zoneOnly ? "cron.zoneOnlyInvalid" : "cron.builderInvalidHint")}
        </p>
      ) : null}
      {note ? <p className="text-xs text-muted-foreground">{note}</p> : null}

      {previewEnabled ? <SchedulePreview value={value} local={local} /> : null}
    </div>
  );
}

function SchedulePreview({ value, local }: { value: string; local: string | null }) {
  const { t } = useTranslation();
  const zone = scheduleDisplayZone(value);
  const { expression } = splitCronZone(value);
  const next = document.hidden ? null : nextRunPreview(value, new Date());

  return (
    <div className="rounded-md border border-border/60 bg-muted/30 p-3 text-sm [overflow-wrap:anywhere]">
      <p className="flex items-start gap-2 font-medium">
        <CalendarClock className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
        <span>
          {t("cron.inZone", { schedule: describeCron(value) ?? t("cron.byCronExpression", { cron: expression }), zone })}
        </span>
      </p>
      <div className="mt-1 space-y-0.5 pl-6 text-xs tabular-nums">
        {next?.status === "estimated" ? (
          <>
            <p>{t("cron.estimatedNext", { time: formatInstantInZone(next.nextAt, zone) })}</p>
            {local && !sameWallTime(next.nextAt, zone, local) ? (
              <p>{t("cron.estimatedLocal", { time: formatInstantInZone(next.nextAt, local) })}</p>
            ) : null}
          </>
        ) : null}
        {next?.status === "no_match" ? <p>{t("cron.previewNoMatch")}</p> : null}
        <p className="text-muted-foreground">
          {t(next?.status === "unsupported" ? "cron.cannotEstimate" : "cron.previewAuthority")}
        </p>
      </div>
    </div>
  );
}
