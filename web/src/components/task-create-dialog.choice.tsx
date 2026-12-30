import { useId } from "react";
import { cn } from "@/lib/utils";

export type ChoiceOption<T extends string> = {
  value: T;
  label: string;
  hint?: string;
  disabled?: boolean;
};

type ChoiceGroupProps<T extends string> = {
  legend: string;
  /** Null when none of the options describes the current state. */
  value: T | null;
  options: ReadonlyArray<ChoiceOption<T>>;
  onChange: (value: T) => void;
  disabled?: boolean;
  className?: string;
};

/** One choice among a few, as native radios: arrow keys move, and focus stays on the chosen option. */
export function ChoiceGroup<T extends string>({ legend, value, options, onChange, disabled, className }: ChoiceGroupProps<T>) {
  const id = useId();
  return (
    <fieldset className="min-w-0" disabled={disabled}>
      <legend className="mb-2 text-sm font-semibold">{legend}</legend>
      <div className={cn("grid gap-2", className)}>
        {options.map((option) => (
          <label
            key={option.value}
            className="flex min-h-11 min-w-0 cursor-pointer items-start gap-2.5 rounded-md border border-border/70 bg-background px-3 py-2.5 transition-colors hover:bg-muted/40 has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5 has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-ring has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-70"
          >
            <input
              type="radio"
              name={id}
              value={option.value}
              checked={option.value === value}
              disabled={option.disabled}
              onChange={() => onChange(option.value)}
              aria-label={option.label}
              aria-describedby={option.hint ? `${id}-${option.value}` : undefined}
              className="mt-0.5 size-4 shrink-0 accent-primary dark:[color-scheme:dark]"
            />
            <span className="min-w-0 [overflow-wrap:anywhere]">
              <span className="block text-sm font-medium">{option.label}</span>
              {option.hint ? (
                <span id={`${id}-${option.value}`} className="block text-xs text-muted-foreground">{option.hint}</span>
              ) : null}
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  );
}
