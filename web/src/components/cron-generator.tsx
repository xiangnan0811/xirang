import { useEffect, useId, useState, type ReactNode } from "react";
import { CalendarDays, Clock, RefreshCw, Settings2 } from "lucide-react";
import { useTranslation } from "react-i18next";
import { CronBuilderFields } from "@/components/cron-generator.fields";
import { ScheduleCronGenerator } from "@/components/cron-generator.schedule";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import {
  buildCronExpression,
  DEFAULT_CRON_BUILDER_STATE,
  parseCronBuilderState,
  type CronBuilderScheduleType,
  type CronBuilderState,
} from "@/lib/cron-utils";

export type CronGeneratorBaseProps = {
  id?: string;
  value: string;
  onChange: (value: string) => void;
  disabled?: boolean;
  busy?: boolean;
  placeholder?: string;
  /** False while the visible settings cannot form a schedule; `value` then still holds the last valid one. */
  onBuilderValidityChange?: (isValid: boolean) => void;
};

type ReportCronGeneratorProps = CronGeneratorBaseProps & { preview: ReactNode };

type CronGeneratorProps =
  | (CronGeneratorBaseProps & { consumer: "task" | "policy" })
  | (ReportCronGeneratorProps & { consumer: "report" });

/** Tasks and policies take a time zone; reports match server-local time and reject a zone prefix. */
export function CronGenerator(props: CronGeneratorProps) {
  return props.consumer === "report" ? <ReportCronGenerator {...props} /> : <ScheduleCronGenerator {...props} />;
}

const CRON_PRESET_KEYS = [
  { key: "daily2am", value: "0 2 * * *" },
  { key: "every6h", value: "0 */6 * * *" },
  { key: "every12h", value: "0 */12 * * *" },
  { key: "sundayMorning", value: "0 3 * * 0" },
  { key: "monthly1st", value: "0 2 1 * *" },
];

function syncBuilderFromCron(rawCron: string): CronBuilderState {
  return { ...DEFAULT_CRON_BUILDER_STATE, ...parseCronBuilderState(rawCron) };
}

function ReportCronGenerator({
  id,
  value,
  onChange,
  disabled,
  busy,
  placeholder,
  onBuilderValidityChange,
  preview,
}: ReportCronGeneratorProps) {
  const { t } = useTranslation();
  const errorId = useId();
  const [isBuilderOpen, setIsBuilderOpen] = useState(false);
  const [builderState, setBuilderState] = useState<CronBuilderState>(DEFAULT_CRON_BUILDER_STATE);
  const [hasUnresolvedInvalidBuilder, setHasUnresolvedInvalidBuilder] = useState(false);
  const [previousValue, setPreviousValue] = useState(value);
  const [previousDisabled, setPreviousDisabled] = useState(Boolean(disabled));
  const [lastEmittedValue, setLastEmittedValue] = useState<string | null>(null);

  if (previousDisabled !== Boolean(disabled)) {
    setPreviousDisabled(Boolean(disabled));
    if (disabled) {
      setHasUnresolvedInvalidBuilder(false);
      setBuilderState(syncBuilderFromCron(value));
    }
  }

  if (previousValue !== value) {
    setPreviousValue(value);
    setLastEmittedValue(null);
    if (value !== lastEmittedValue) {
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

  const replaceExpression = (next: string) => {
    setLastEmittedValue(null);
    setHasUnresolvedInvalidBuilder(false);
    if (isBuilderOpen) {
      setBuilderState(syncBuilderFromCron(next));
    }
    onChange(next);
  };

  const handleToggleBuilder = () => {
    if (!isBuilderOpen && !hasUnresolvedInvalidBuilder) {
      setBuilderState(syncBuilderFromCron(value));
    }
    setIsBuilderOpen((prev) => !prev);
  };

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label={t("cron.presetsAriaLabel")}>
        {CRON_PRESET_KEYS.map((preset) => (
          <button
            key={preset.value}
            type="button"
            className={`rounded-md border px-2 py-1 text-xs transition-colors ${
              value === preset.value
                ? "border-primary bg-primary/10 text-primary"
                : "border-border/60 bg-muted/30 text-muted-foreground hover:bg-muted/60 hover:text-foreground"
            }`}
            onClick={() => replaceExpression(preset.value)}
            disabled={controlsDisabled}
          >
            {t(`cron.presets.${preset.key}`)}
          </button>
        ))}
      </div>

      <div className="flex gap-2">
        <div className="relative min-w-0 flex-1">
          <Input
            id={id}
            value={value}
            onChange={(e) => replaceExpression(e.target.value)}
            disabled={controlsDisabled}
            placeholder={placeholder ?? t("cron.placeholder")}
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
          {isBuilderOpen ? t("cron.collapseBuilder") : t("cron.toggleBuilder")}
        </Button>
      </div>

      {!isBuilderOpen && builderInvalid ? (
        <p role="alert" className="text-xs text-destructive">
          {t("cron.builderInvalidHint")}
        </p>
      ) : null}

      {isBuilderOpen && (
        <div className="rounded-md border bg-card p-4 shadow-sm animate-in slide-in-from-top-2 fade-in duration-200">
          <div className="mb-4 flex items-center gap-2 border-b pb-3">
            <span className="text-sm font-medium text-muted-foreground flex items-center gap-1.5">
              <RefreshCw className="size-4" aria-hidden />
              {t("cron.executionFrequency")}
            </span>
            <Select
              value={builderState.scheduleType}
              onChange={(e) => updateBuilder({ scheduleType: e.target.value as CronBuilderScheduleType })}
              aria-label={t("cron.executionFrequency")}
              className="w-[180px] h-8 text-sm"
              disabled={controlsDisabled}
            >
              <option value="minutes">{t("cron.byMinute")}</option>
              <option value="hours">{t("cron.byHour")}</option>
              <option value="daily">{t("cron.daily")}</option>
              <option value="weekly">{t("cron.weekly")}</option>
              <option value="monthly">{t("cron.monthly")}</option>
              <option value="custom">{t("cron.custom")}</option>
            </Select>
          </div>

          <div className="min-h-[60px]">
            <CronBuilderFields
              state={builderState}
              onChange={updateBuilder}
              disabled={controlsDisabled}
              invalid={builderInvalid}
              errorId={errorId}
            />
            {builderState.scheduleType === "custom" && (
              <div className="text-sm text-muted-foreground flex items-center gap-2 p-2 bg-muted/50 rounded-md">
                <Clock className="size-4" aria-hidden />
                <span>{t("cron.customHint")}</span>
              </div>
            )}
          </div>
          {builderInvalid ? (
            <p id={errorId} role="alert" className="mt-2 text-xs text-destructive">
              {t("cron.builderInvalidHint")}
            </p>
          ) : null}
        </div>
      )}

      {!builderInvalid && value.trim() && (
        <div className="rounded-md border bg-muted/30 p-3 text-sm break-words">
          <div className="flex items-center gap-1.5 text-xs text-muted-foreground mb-1">
            <CalendarDays className="size-3.5" aria-hidden />
            {t("cron.parseResult")}
          </div>
          <p className="font-medium">{t("cron.byCronExpression", { cron: value.trim() })}</p>
          {preview}
        </div>
      )}
    </div>
  );
}
