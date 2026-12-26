import { useId, type ReactNode } from "react";

import { Switch } from "@/components/ui/switch";

/** One labelled setting switch. Its 44px hit area extends past the drawn track without changing the row height. */
export function ServiceSettingSwitch({ label, hint, checked, disabled, onCheckedChange }: {
  label: string;
  hint: ReactNode;
  checked: boolean;
  disabled: boolean;
  onCheckedChange(checked: boolean): void;
}) {
  const id = useId();
  return (
    <div className="flex items-center justify-between gap-4 rounded-md border border-border p-3">
      <div className="min-w-0">
        <label htmlFor={id} className="block text-sm font-medium">{label}</label>
        <p id={`${id}-hint`} className="text-xs text-muted-foreground">{hint}</p>
      </div>
      <Switch
        id={id}
        aria-describedby={`${id}-hint`}
        className="relative p-0 before:absolute before:-inset-[13px]"
        checked={checked}
        disabled={disabled}
        onCheckedChange={onCheckedChange}
      />
    </div>
  );
}
