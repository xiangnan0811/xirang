import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";

export type PoliciesFiltersProps = {
  keyword: string;
  setKeyword: (value: string) => void;
  resetFilters: () => void;
};

export function PoliciesFilters({
  keyword,
  setKeyword,
  resetFilters,
}: PoliciesFiltersProps) {
  const { t } = useTranslation();

  return (
    <div className="filter-panel grid gap-2 md:grid-cols-[1fr_auto]">
      <Input
        placeholder={t('policies.searchPlaceholder')}
        aria-label={t('policies.searchAriaLabel')}
        value={keyword}
        onChange={(event) => setKeyword(event.target.value)}
      />
      <Button size="sm" variant="outline" onClick={resetFilters}>
        {t('common.resetFilter')}
      </Button>
    </div>
  );
}
