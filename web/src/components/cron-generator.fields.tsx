import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import type { CronBuilderState } from "@/lib/cron-utils";

type CronBuilderFieldsProps = {
  state: CronBuilderState;
  onChange: (patch: Partial<CronBuilderState>) => void;
  disabled: boolean;
  invalid: boolean;
  /** Element describing why the current fields cannot form a schedule. */
  errorId: string;
};

/** Interval, time, weekday and day inputs of the selected frequency; `custom` has none. */
export function CronBuilderFields({ state, onChange, disabled, invalid, errorId }: CronBuilderFieldsProps) {
  const { t } = useTranslation();
  const { scheduleType, minutesInterval, hoursInterval, hoursMinute, time, weekdays, dayOfMonth } = state;

  const toggleWeekday = (day: string) => {
    const isSelected = weekdays.includes(day);
    if (isSelected && weekdays.length <= 1) return;
    onChange({ weekdays: isSelected ? weekdays.filter((item) => item !== day) : [...weekdays, day] });
  };

  return (
    <>
      {scheduleType === "minutes" && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span>{t("cron.every")}</span>
          <Input
            type="number"
            min="1"
            max="59"
            value={minutesInterval}
            onChange={(e) => onChange({ minutesInterval: e.target.value })}
            className="h-10 w-20 sm:h-9"
            disabled={disabled}
            aria-invalid={invalid || undefined}
            aria-describedby={invalid ? errorId : undefined}
            aria-label={t("cron.minuteInterval")}
          />
          <span>{t("cron.minuteExec")}</span>
        </div>
      )}

      {scheduleType === "hours" && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span>{t("cron.every")}</span>
          <Input
            type="number"
            min="1"
            max="23"
            value={hoursInterval}
            onChange={(e) => onChange({ hoursInterval: e.target.value })}
            className="h-10 w-20 sm:h-9"
            disabled={disabled}
            aria-invalid={invalid || undefined}
            aria-describedby={invalid ? errorId : undefined}
            aria-label={t("cron.hourInterval")}
          />
          <span>{t("cron.hourAtMinute")}</span>
          <Input
            type="number"
            min="0"
            max="59"
            value={hoursMinute}
            onChange={(e) => onChange({ hoursMinute: e.target.value })}
            className="h-10 w-20 sm:h-9"
            disabled={disabled}
            aria-invalid={invalid || undefined}
            aria-describedby={invalid ? errorId : undefined}
            aria-label={t("cron.minute")}
          />
          <span>{t("cron.exec")}</span>
        </div>
      )}

      {scheduleType === "daily" && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span>{t("cron.dailyAt")}</span>
          <Input
            type="time"
            value={time}
            onChange={(e) => onChange({ time: e.target.value })}
            className="h-10 w-32 sm:h-9"
            disabled={disabled}
            aria-invalid={invalid || undefined}
            aria-describedby={invalid ? errorId : undefined}
            aria-label={t("cron.executionTime")}
          />
          <span>{t("cron.execute")}</span>
        </div>
      )}

      {scheduleType === "weekly" && (
        <div className="space-y-3">
          <div className="flex flex-wrap gap-1.5" role="group" aria-label={t("cron.selectWeekday")}>
            {[
              { val: "1", label: t("cron.weekdays.1") },
              { val: "2", label: t("cron.weekdays.2") },
              { val: "3", label: t("cron.weekdays.3") },
              { val: "4", label: t("cron.weekdays.4") },
              { val: "5", label: t("cron.weekdays.5") },
              { val: "6", label: t("cron.weekdays.6") },
              { val: "0", label: t("cron.weekdays.0") },
            ].map((day) => (
              <Button
                key={day.val}
                type="button"
                variant={weekdays.includes(day.val) ? "default" : "outline"}
                size="sm"
                className="h-10 min-w-10 px-2 sm:h-9"
                onClick={() => toggleWeekday(day.val)}
                disabled={disabled || (weekdays.length === 1 && weekdays.includes(day.val))}
                aria-pressed={weekdays.includes(day.val)}
                aria-label={t("cron.weekdayAriaLabel", { day: day.label })}
              >
                {day.label}
              </Button>
            ))}
          </div>
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <span>{t("cron.at")}</span>
            <Input
              type="time"
              value={time}
              onChange={(e) => onChange({ time: e.target.value })}
              className="h-10 w-32 sm:h-9"
              disabled={disabled}
              aria-invalid={invalid || undefined}
              aria-describedby={invalid ? errorId : undefined}
              aria-label={t("cron.executionTime")}
            />
            <span>{t("cron.execute")}</span>
          </div>
        </div>
      )}

      {scheduleType === "monthly" && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span>{t("cron.everyMonth")}</span>
          <Input
            type="number"
            min="1"
            max="31"
            value={dayOfMonth}
            onChange={(e) => onChange({ dayOfMonth: e.target.value })}
            className="h-10 w-20 sm:h-9"
            disabled={disabled}
            aria-invalid={invalid || undefined}
            aria-describedby={invalid ? errorId : undefined}
            aria-label={t("cron.date")}
          />
          <span>{t("cron.dayAt")}</span>
          <Input
            type="time"
            value={time}
            onChange={(e) => onChange({ time: e.target.value })}
            className="h-10 w-32 sm:h-9"
            disabled={disabled}
            aria-invalid={invalid || undefined}
            aria-describedby={invalid ? errorId : undefined}
            aria-label={t("cron.executionTime")}
          />
          <span>{t("cron.execute")}</span>
        </div>
      )}
    </>
  );
}
