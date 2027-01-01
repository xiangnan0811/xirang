import { useId } from "react";
import { useTranslation } from "react-i18next";
import type { GuidedDatabaseScope } from "@/lib/api/guided-recovery-api";

export function LegacyClusterSelection({ disabled, value, onChange }: {
  disabled: boolean;
  value: boolean;
  onChange: (importCluster: boolean) => void;
}) {
  const { t } = useTranslation();
  const id = useId();
  const prefix = "backupAssets.batch.legacyCluster";
  return (
    <fieldset className="grid min-w-0 gap-2" disabled={disabled}>
      <legend className="text-sm font-semibold">{t(`${prefix}.title`)}</legend>
      <p className="text-xs text-muted-foreground">{t(`${prefix}.hint`)}</p>
      {(["files", "import"] as const).map((mode) => (
        <label key={mode} className="flex min-h-11 items-center gap-2 rounded-md border bg-background p-3 text-sm">
          <input name={id} type="radio" value={mode} checked={value === (mode === "import")} onChange={() => onChange(mode === "import")} />
          {t(`${prefix}.${mode}`)}
        </label>
      ))}
    </fieldset>
  );
}

interface Props {
  disabled: boolean;
  value: GuidedDatabaseScope | null;
  onChange: (scope: GuidedDatabaseScope | null) => void;
}

export function GuidedDatabaseScopeSelection({ disabled, value, onChange }: Props) {
  const { t } = useTranslation();
  const id = useId();
  const prefix = "backupAssets.batch.databaseScope";
  return (
    <fieldset className="grid min-w-0 gap-2" disabled={disabled}>
      <legend className="mb-1 text-sm font-semibold">{t(`${prefix}.legend`)}</legend>
      <p className="text-xs text-muted-foreground">{t(`${prefix}.intro`)}</p>
      {(["none", "database", "cluster"] as const).map((key) => {
        const choice = key === "none" ? null : key;
        const label = t(`${prefix}.${key}`);
        return (
          <label key={key} htmlFor={`${id}-${key}`} className="flex min-w-0 cursor-pointer items-start gap-2.5 rounded-md border border-border/70 bg-background p-3 has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5 has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-80">
            <input
              id={`${id}-${key}`}
              type="radio"
              name={id}
              value={key}
              checked={value === choice}
              onChange={() => onChange(choice)}
              aria-label={label}
              aria-describedby={`${id}-${key}-hint`}
              className="mt-0.5 shrink-0"
            />
            <span className="grid min-w-0 gap-0.5">
              <span className="text-sm font-medium">{label}</span>
              <span id={`${id}-${key}-hint`} className="text-xs text-muted-foreground">{t(`${prefix}.${key}Hint`)}</span>
            </span>
          </label>
        );
      })}
    </fieldset>
  );
}
