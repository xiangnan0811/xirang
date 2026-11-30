import { useState, useEffect, useCallback, type ReactNode } from "react";
import { Clock, CalendarDays, Settings2, RefreshCw } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import {
  buildCronExpression,
  cronToNatural,
  nextRunPreview,
  parseCronBuilderState,
  type CronBuilderScheduleType,
  type CronBuilderState,
} from "@/lib/cron-utils";
import { useVisibilityPolling } from "@/hooks/use-visibility-polling";

type BaseProps = {
  id?: string;
  value: string;
  onChange: (value: string) => void;
  disabled?: boolean;
  busy?: boolean;
  placeholder?: string;
  onBuilderValidityChange?: (isValid: boolean) => void;
};

type CronGeneratorProps = BaseProps & (
  | { consumer: "task" | "policy" }
  | { consumer: "report"; preview: ReactNode }
);

const CRON_PRESET_KEYS = [
  { key: "daily2am", value: "0 2 * * *" },
  { key: "every6h", value: "0 */6 * * *" },
  { key: "every12h", value: "0 */12 * * *" },
  { key: "sundayMorning", value: "0 3 * * 0" },
  { key: "monthly1st", value: "0 2 1 * *" },
];

const DEFAULT_BUILDER_STATE: CronBuilderState = {
  scheduleType: "daily",
  minutesInterval: "30",
  hoursInterval: "2",
  hoursMinute: "0",
  time: "02:00",
  weekdays: ["0"],
  dayOfMonth: "1",
};

function syncBuilderFromCron(rawCron: string): CronBuilderState {
  return { ...DEFAULT_BUILDER_STATE, ...parseCronBuilderState(rawCron) };
}

export function CronGenerator(props: CronGeneratorProps) {
  const { id, value, onChange, disabled, busy, placeholder, consumer, onBuilderValidityChange } = props;
  const { t } = useTranslation();
  const resolvedPlaceholder = placeholder ?? t('cron.placeholder');
  const [isBuilderOpen, setIsBuilderOpen] = useState(false);
  const [builderState, setBuilderState] = useState<CronBuilderState>(DEFAULT_BUILDER_STATE);
  const [hasUnresolvedInvalidBuilder, setHasUnresolvedInvalidBuilder] = useState(false);
  const [previousValue, setPreviousValue] = useState(value);
  const [previousDisabled, setPreviousDisabled] = useState(Boolean(disabled));
  const [lastEmittedValue, setLastEmittedValue] = useState<string | null>(null);
  const [, setClock] = useState(() => ({ minute: Math.floor(Date.now() / 60000) }));

  if (previousDisabled !== Boolean(disabled)) {
    setPreviousDisabled(Boolean(disabled));
    if (disabled) {
      setHasUnresolvedInvalidBuilder(false);
      setBuilderState(syncBuilderFromCron(value));
    }
  }

  if (previousValue !== value) {
    setPreviousValue(value);
    if (value === lastEmittedValue) {
      setLastEmittedValue(null);
    } else {
      setLastEmittedValue(null);
      setHasUnresolvedInvalidBuilder(false);
      setBuilderState(syncBuilderFromCron(value));
    }
  }
  const controlsDisabled = Boolean(disabled || busy);
  const builderInvalid = !disabled && (
    hasUnresolvedInvalidBuilder
    || (isBuilderOpen && builderState.scheduleType !== "custom" && buildCronExpression(builderState) === null)
  );
  const builderValid = !builderInvalid;
  useEffect(() => {
    onBuilderValidityChange?.(builderValid);
  }, [builderValid, onBuilderValidityChange]);
  const localPreviewEnabled = consumer !== "report" && !builderInvalid && Boolean(value.trim());
  const sampleClock = useCallback(() => {
    if (document.hidden) return;
    const minute = Math.floor(Date.now() / 60000);
    setClock((previous) => previous.minute === minute ? previous : { minute });
  }, []);
  useVisibilityPolling(sampleClock, 1000, { enabled: localPreviewEnabled, immediate: false });
  useEffect(() => {
    if (!localPreviewEnabled) return;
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
  }, [localPreviewEnabled]);

  const updateBuilder = (patch: Partial<CronBuilderState>) => {
    const nextState: CronBuilderState = { ...builderState, ...patch };
    setBuilderState(nextState);
    if (nextState.scheduleType === "custom") {
      setHasUnresolvedInvalidBuilder(false);
      return;
    }
    const nextCron = buildCronExpression(nextState);
    if (nextCron === null) {
      setHasUnresolvedInvalidBuilder(true);
      return;
    }
    setHasUnresolvedInvalidBuilder(false);
    if (nextCron !== value) {
      setLastEmittedValue(nextCron);
      onChange(nextCron);
    }
  };

  const handleToggleBuilder = () => {
    if (!isBuilderOpen && !hasUnresolvedInvalidBuilder) {
      setBuilderState(syncBuilderFromCron(value));
    }
    setIsBuilderOpen((prev) => !prev);
  };

  const toggleWeekday = (day: string) => {
    const isSelected = builderState.weekdays.includes(day);
    if (isSelected && builderState.weekdays.length <= 1) {
      return;
    }
    const nextWeekdays = isSelected
      ? builderState.weekdays.filter((d) => d !== day)
      : [...builderState.weekdays, day];
    updateBuilder({ weekdays: nextWeekdays });
  };

  const { scheduleType, minutesInterval, hoursInterval, hoursMinute, time, weekdays, dayOfMonth } = builderState;
  const presetKeyPrefix = consumer === "report" ? "cron.presets" : "cron.presetsUtc";

  // Translation and clock are render inputs, never cached translated results.
  const naturalDescription = consumer === "report"
    ? t("cron.byCronExpression", { cron: value.trim() })
    : cronToNatural(value);
  const nextRun = localPreviewEnabled && !document.hidden ? nextRunPreview(value, new Date()) : null;
  const nextRunText = nextRun?.status === "estimated"
    ? t("cron.estimatedNext", { time: `${new Date(nextRun.nextAt).toISOString().slice(0, 19).replace("T", " ")} UTC` })
    : nextRun?.status === "no_match"
      ? t("cron.previewNoMatch")
      : nextRun?.status === "unsupported" ? t("cron.cannotEstimate") : null;

  return (
    <div className="space-y-3">
      {/* Preset buttons */}
      <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label={t('cron.presetsAriaLabel')}>
        {consumer !== "report" ? (
          <Badge tone="info" className="text-[10px] px-1.5 py-0.5">UTC</Badge>
        ) : null}
        {CRON_PRESET_KEYS.map((preset) => (
          <button
            key={preset.value}
            type="button"
            className={`rounded-md border px-2 py-1 text-xs transition-colors ${
              value === preset.value
                ? "border-primary bg-primary/10 text-primary"
                : "border-border/60 bg-muted/30 text-muted-foreground hover:bg-muted/60 hover:text-foreground"
            }`}
            onClick={() => {
              setLastEmittedValue(null);
              setHasUnresolvedInvalidBuilder(false);
              if (isBuilderOpen) {
                setBuilderState(syncBuilderFromCron(preset.value));
              }
              onChange(preset.value);
            }}
            disabled={controlsDisabled}
          >
            {t(`${presetKeyPrefix}.${preset.key}`)}
          </button>
        ))}
      </div>

      <div className="flex gap-2">
        <div className="relative min-w-0 flex-1">
          <Input
            id={id}
            value={value}
            onChange={(e) => {
              setLastEmittedValue(null);
              setHasUnresolvedInvalidBuilder(false);
              if (isBuilderOpen) {
                setBuilderState(syncBuilderFromCron(e.target.value));
              }
              onChange(e.target.value);
            }}
            disabled={controlsDisabled}
            placeholder={resolvedPlaceholder}
            className="font-mono"
          />
        </div>
        <Button
          type="button"
          variant="outline"
          onClick={handleToggleBuilder}
          disabled={controlsDisabled}
          aria-expanded={isBuilderOpen}
          className="shrink-0 whitespace-nowrap"
        >
          <Settings2 className="size-4" aria-hidden />
          {isBuilderOpen ? t('cron.collapseBuilder') : t('cron.toggleBuilder')}
        </Button>
      </div>

      {!isBuilderOpen && builderInvalid ? (
        <p role="alert" className="text-xs text-destructive">
          {t('cron.builderInvalidHint')}
        </p>
      ) : null}

      {isBuilderOpen && (
        <div className="rounded-md border bg-card p-4 shadow-sm animate-in slide-in-from-top-2 fade-in duration-200">
          <div className="mb-4 flex items-center gap-2 border-b pb-3">
            <span className="text-sm font-medium text-muted-foreground flex items-center gap-1.5">
              <RefreshCw className="size-4" aria-hidden />
              {t('cron.executionFrequency')}
            </span>
            <Select
              value={scheduleType}
              onChange={(e) => updateBuilder({ scheduleType: e.target.value as CronBuilderScheduleType })}
              aria-label={t('cron.executionFrequency')}
              className="w-[180px] h-8 text-sm"
              disabled={controlsDisabled}
            >
              <option value="minutes">{t('cron.byMinute')}</option>
              <option value="hours">{t('cron.byHour')}</option>
              <option value="daily">{t('cron.daily')}</option>
              <option value="weekly">{t('cron.weekly')}</option>
              <option value="monthly">{t('cron.monthly')}</option>
              <option value="custom">{t('cron.custom')}</option>
            </Select>
          </div>

          <div className="min-h-[60px]">
            {scheduleType === "minutes" && (
              <div className="flex items-center gap-2 text-sm">
                <span>{t('cron.every')}</span>
                <Input
                  type="number"
                  min="1"
                  max="59"
                  value={minutesInterval}
                  onChange={(e) => updateBuilder({ minutesInterval: e.target.value })}
                  className="w-20 h-8"
                  disabled={controlsDisabled}
                  aria-invalid={builderInvalid}
                  aria-label={t('cron.minuteInterval')}
                />
                <span>{t('cron.minuteExec')}</span>
              </div>
            )}

            {scheduleType === "hours" && (
              <div className="flex items-center gap-2 text-sm flex-wrap">
                <span>{t('cron.every')}</span>
                <Input
                  type="number"
                  min="1"
                  max="23"
                  value={hoursInterval}
                  onChange={(e) => updateBuilder({ hoursInterval: e.target.value })}
                  className="w-20 h-8"
                  disabled={controlsDisabled}
                  aria-invalid={builderInvalid}
                  aria-label={t('cron.hourInterval')}
                />
                <span>{t('cron.hourAtMinute')}</span>
                <Input
                  type="number"
                  min="0"
                  max="59"
                  value={hoursMinute}
                  onChange={(e) => updateBuilder({ hoursMinute: e.target.value })}
                  className="w-20 h-8"
                  disabled={controlsDisabled}
                  aria-invalid={builderInvalid}
                  aria-label={t('cron.minute')}
                />
                <span>{t('cron.exec')}</span>
              </div>
            )}

            {scheduleType === "daily" && (
              <div className="flex items-center gap-2 text-sm">
                <span>{t('cron.dailyAt')}</span>
                <Input
                  type="time"
                  value={time}
                  onChange={(e) => updateBuilder({ time: e.target.value })}
                  className="w-32 h-8"
                  disabled={controlsDisabled}
                  aria-invalid={builderInvalid}
                  aria-label={t('cron.executionTime')}
                />
                <span>{t('cron.execute')}</span>
              </div>
            )}

            {scheduleType === "weekly" && (
              <div className="space-y-3">
                <div className="flex flex-wrap gap-1.5" role="group" aria-label={t('cron.selectWeekday')}>
                  {[
                    { val: "1", label: t('cron.weekdays.1') },
                    { val: "2", label: t('cron.weekdays.2') },
                    { val: "3", label: t('cron.weekdays.3') },
                    { val: "4", label: t('cron.weekdays.4') },
                    { val: "5", label: t('cron.weekdays.5') },
                    { val: "6", label: t('cron.weekdays.6') },
                    { val: "0", label: t('cron.weekdays.0') },
                  ].map((day) => (
                    <Button
                      key={day.val}
                      type="button"
                      variant={weekdays.includes(day.val) ? "default" : "outline"}
                      size="sm"
                      className="h-8 w-10 p-0"
                      onClick={() => toggleWeekday(day.val)}
                      disabled={controlsDisabled || (weekdays.length === 1 && weekdays.includes(day.val))}
                      aria-pressed={weekdays.includes(day.val)}
                      aria-label={t('cron.weekdayAriaLabel', { day: day.label })}
                    >
                      {day.label}
                    </Button>
                  ))}
                </div>
                <div className="flex items-center gap-2 text-sm mt-3">
                  <span>{t('cron.at')}</span>
                  <Input
                    type="time"
                    value={time}
                    onChange={(e) => updateBuilder({ time: e.target.value })}
                    className="w-32 h-8"
                    disabled={controlsDisabled}
                    aria-invalid={builderInvalid}
                    aria-label={t('cron.executionTime')}
                  />
                  <span>{t('cron.execute')}</span>
                </div>
              </div>
            )}

            {scheduleType === "monthly" && (
              <div className="flex items-center gap-2 text-sm flex-wrap">
                <span>{t('cron.everyMonth')}</span>
                <Input
                  type="number"
                  min="1"
                  max="31"
                  value={dayOfMonth}
                  onChange={(e) => updateBuilder({ dayOfMonth: e.target.value })}
                  className="w-20 h-8"
                  disabled={controlsDisabled}
                  aria-invalid={builderInvalid}
                  aria-label={t('cron.date')}
                />
                <span>{t('cron.dayAt')}</span>
                <Input
                  type="time"
                  value={time}
                  onChange={(e) => updateBuilder({ time: e.target.value })}
                  className="w-32 h-8"
                  disabled={controlsDisabled}
                  aria-invalid={builderInvalid}
                  aria-label={t('cron.executionTime')}
                />
                <span>{t('cron.execute')}</span>
              </div>
            )}

            {scheduleType === "custom" && (
              <div className="text-sm text-muted-foreground flex items-center gap-2 p-2 bg-muted/50 rounded-md">
                <Clock className="size-4" aria-hidden />
                <span>{t('cron.customHint')}</span>
              </div>
            )}
          </div>
          {builderInvalid ? (
            <p role="alert" className="mt-2 text-xs text-destructive">
              {t('cron.builderInvalidHint')}
            </p>
          ) : null}
        </div>
      )}

      {/* Preview Section */}
      {!builderInvalid && value.trim() && (
        <div className="rounded-md border bg-muted/30 p-3 text-sm break-words">
          <div className="flex items-center gap-1.5 text-xs text-muted-foreground mb-1">
            <CalendarDays className="size-3.5" aria-hidden />
            {t('cron.parseResult')}
          </div>
          <p className="font-medium">{naturalDescription}</p>
          {props.consumer === "report" ? props.preview : (
            <>
              {nextRunText ? (
                <p className="mt-1 text-xs text-[hsl(var(--info-text))]">{nextRunText}</p>
              ) : null}
              <p className="mt-1 text-xs text-muted-foreground">{t("cron.previewAuthority")}</p>
            </>
          )}
        </div>
      )}
    </div>
  );
}
