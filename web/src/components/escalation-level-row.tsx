import { useId } from "react";
import { useTranslation } from "react-i18next";
import { X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { TagChips } from "@/components/ui/tag-chips";
import type { EscalationLevel, IntegrationChannel } from "@/types/domain";

export type EscalationLevelRowErrors = {
  delay?: string;
  integrations?: string;
  tags?: string;
};

type Props = {
  level: EscalationLevel;
  index: number;
  isFirst: boolean;
  integrations: IntegrationChannel[];
  /** False while the channel inventory is loading or failed; the owner shows that state instead. */
  integrationsReady?: boolean;
  onChange: (next: EscalationLevel) => void;
  onRemove?: () => void;
  errors?: EscalationLevelRowErrors;
};

export function EscalationLevelRow({ level, index, isFirst, integrations, integrationsReady = true, onChange, onRemove, errors }: Props) {
  const { t } = useTranslation();
  const rowId = useId();
  const delayInputId = `${rowId}-delay`;
  const delayErrorId = `${rowId}-delay-error`;
  const delayHintId = `${rowId}-delay-hint`;
  const severityInputId = `${rowId}-severity`;
  const delayDescribedBy =
    [errors?.delay ? delayErrorId : null, isFirst ? delayHintId : null]
      .filter(Boolean)
      .join(" ") || undefined;

  const toggleIntegration = (intId: number) => {
    const ids = level.integrationIds.includes(intId)
      ? level.integrationIds.filter((id) => id !== intId)
      : [...level.integrationIds, intId];
    onChange({ ...level, integrationIds: ids });
  };

  // Extract numeric id from "int-N" or plain number
  const parseIntId = (id: string): number => {
    if (id.startsWith("int-")) return Number(id.slice(4));
    return Number(id);
  };

  return (
    <div className="rounded-lg border border-border bg-card p-4 space-y-3">
      {/* Header */}
      <div className="flex items-center justify-between">
        <span className="text-sm font-semibold">
          {t("escalation.levels.level", { n: index + 1 })}
        </span>
        {onRemove && (
          <Button
            type="button"
            size="sm"
            variant="ghost"
            onClick={onRemove}
            aria-label={t("escalation.levels.removeLevel")}
          >
            <X className="size-4 mr-1" aria-hidden="true" />
            {t("escalation.levels.removeLevel")}
          </Button>
        )}
      </div>

      {/* Delay */}
      <div className="space-y-1">
        <label htmlFor={delayInputId} className="text-sm font-medium">
          {t("escalation.levels.delaySeconds")}
        </label>
        <Input
          id={delayInputId}
          type="number"
          min={0}
          value={level.delaySeconds}
          disabled={isFirst}
          onChange={(e) => onChange({ ...level, delaySeconds: Number(e.target.value) })}
          aria-invalid={Boolean(errors?.delay) || undefined}
          aria-describedby={delayDescribedBy}
        />
        {errors?.delay && (
          <p id={delayErrorId} role="alert" className="text-xs text-[hsl(var(--destructive-text))]">
            {errors.delay}
          </p>
        )}
        {isFirst && (
          <p id={delayHintId} className="text-xs text-muted-foreground">
            {t("escalation.levels.delayHint")}
          </p>
        )}
      </div>

      {/* Integrations multi-select */}
      <div className="space-y-1">
        <label className="text-sm font-medium">{t("escalation.levels.integrations")}</label>
        {integrations.length === 0 ? (
          integrationsReady ? (
            <p className="text-xs text-muted-foreground">{t("escalation.levels.noIntegrations")}</p>
          ) : null
        ) : (
          <div className="flex flex-wrap gap-2">
            {integrations.map((intg) => {
              const numId = parseIntId(intg.id);
              const selected = level.integrationIds.includes(numId);
              return (
                <button
                  key={intg.id}
                  type="button"
                  onClick={() => toggleIntegration(numId)}
                  aria-pressed={selected}
                  className={[
                    "inline-flex items-center gap-1 rounded-full border px-3 py-1 text-xs font-medium transition-colors",
                    selected
                      ? "border-primary bg-primary/10 text-primary"
                      : "border-border bg-muted text-muted-foreground hover:border-primary/50",
                  ].join(" ")}
                >
                  {intg.name}
                </button>
              );
            })}
          </div>
        )}
        {errors?.integrations && (
          <p className="text-xs text-[hsl(var(--destructive-text))]">{errors.integrations}</p>
        )}
      </div>

      {/* Severity override */}
      <div className="space-y-1">
        <label htmlFor={severityInputId} className="text-sm font-medium">
          {t("escalation.levels.severityOverride")}
        </label>
        <Select
          id={severityInputId}
          value={level.severityOverride}
          onChange={(e) =>
            onChange({
              ...level,
              severityOverride: e.target.value as EscalationLevel["severityOverride"],
            })
          }
        >
          <option value="">{t("escalation.severityOverride.empty")}</option>
          <option value="info">{t("escalation.severity.info")}</option>
          <option value="warning">{t("escalation.severity.warning")}</option>
          <option value="critical">{t("escalation.severity.critical")}</option>
        </Select>
      </div>

      {/* Tags */}
      <div className="space-y-1">
        <label className="text-sm font-medium">{t("escalation.levels.tags")}</label>
        <TagChips
          value={level.tags}
          onChange={(tags) => onChange({ ...level, tags })}
          placeholder={t("escalation.levels.tagsHint")}
        />
        {errors?.tags && (
          <p className="text-xs text-[hsl(var(--destructive-text))]">{errors.tags}</p>
        )}
      </div>
    </div>
  );
}
