import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { SlidersHorizontal } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/select";
import type { TimeRange } from "@/lib/time-range";

export type PhoneFilterBarProps = {
  search: ReactNode;
  timeRange: TimeRange;
  timeRanges: ReadonlyArray<{ label: string; value: TimeRange }>;
  onTimeRangeChange: (value: TimeRange) => void;
  /** Filters set inside the collapsed area, where they cannot be seen. */
  hiddenCount: number;
  open: boolean;
  onToggle: () => void;
  /** Id of the collapsed area. */
  controls: string;
  summary: string | null;
};

/** What the audit pages keep on screen on phones, so the first record fits below it. */
export function PhoneFilterBar({
  search,
  timeRange,
  timeRanges,
  onTimeRangeChange,
  hiddenCount,
  open,
  onToggle,
  controls,
  summary,
}: PhoneFilterBarProps) {
  const { t } = useTranslation();
  return (
    <div className="space-y-2">
      {search}
      <div className="flex gap-2">
        <Select
          containerClassName="min-w-0 flex-1"
          className="h-11"
          aria-label={t("audit.timeRangeFilter")}
          value={timeRange}
          onChange={(event) => {
            const next = timeRanges.find((item) => item.value === event.target.value);
            if (next) onTimeRangeChange(next.value);
          }}
        >
          {timeRanges.map((item) => <option key={item.value} value={item.value}>{item.label}</option>)}
        </Select>
        <Button type="button" variant="outline" className="h-11 shrink-0" aria-expanded={open} aria-controls={controls} onClick={onToggle}>
          <SlidersHorizontal className="size-4" aria-hidden />
          {open ? t("audit.closeFilters") : hiddenCount > 0 ? t("audit.filterButtonCount", { count: hiddenCount }) : t("audit.filterButton")}
        </Button>
      </div>
      {summary ? <p className="text-xs tabular-nums text-muted-foreground">{summary}</p> : null}
    </div>
  );
}
