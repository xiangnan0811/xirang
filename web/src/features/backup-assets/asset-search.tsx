import { Search, SlidersHorizontal, X } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { SearchInput } from "@/components/ui/search-input";
import { Select } from "@/components/ui/select";
import { cn } from "@/lib/utils";

import type { BackupAssetsScope } from "./backup-assets-route-state";

export interface AssetSearchProps {
  draft: string;
  submittedQuery?: string | null;
  scope: BackupAssetsScope;
  allowCurrentScope?: boolean;
  disabled: boolean;
  locked?: boolean;
  searchActive?: boolean;
  /** On a phone, scope and the secondary tools stay folded away until asked for. */
  toolsOpen?: boolean;
  onToolsToggle?: () => void;
  onDraftChange: (value: string) => void;
  onSearch: (query: string, scope: BackupAssetsScope) => void;
}

export function AssetSearch({
  draft,
  submittedQuery = null,
  scope,
  allowCurrentScope = true,
  disabled,
  locked = false,
  searchActive = false,
  toolsOpen = false,
  onToolsToggle,
  onDraftChange,
  onSearch,
}: AssetSearchProps) {
  const { t } = useTranslation();
  const resolvedScope: BackupAssetsScope = allowCurrentScope ? scope : "all_retained";
  const [draftScope, setDraftScope] = useState(resolvedScope);
  const [previousScope, setPreviousScope] = useState(resolvedScope);
  const [previousLocked, setPreviousLocked] = useState(locked);
  if (previousScope !== resolvedScope || previousLocked !== locked) {
    setPreviousScope(resolvedScope);
    setPreviousLocked(locked);
    setDraftScope(resolvedScope);
  }
  const activeScope: BackupAssetsScope = allowCurrentScope ? draftScope : "all_retained";
  const editingLocked = disabled || locked;
  const query = draft.trim();
  const canClear = query !== "" || submittedQuery !== null || searchActive;
  return (
    <form
      role="search"
      className="col-span-full flex min-w-0 flex-wrap items-center gap-2 @container"
      onSubmit={(event) => {
        event.preventDefault();
        if (editingLocked || query === "") return;
        onSearch(query, activeScope);
      }}
    >
      <SearchInput
        type="search"
        value={draft}
        disabled={locked}
        readOnly={disabled}
        aria-label={t("backupAssets.search.label")}
        placeholder={t("backupAssets.search.placeholder")}
        maxLength={512}
        autoComplete="off"
        spellCheck={false}
        containerClassName="min-w-0 w-full flex-1 basis-full max-sm:min-w-32 max-sm:basis-0 @3xl:basis-0"
        className="touch-target min-h-11 lg:min-h-9 [&::-webkit-search-cancel-button]:appearance-none"
        onChange={(event) => onDraftChange(event.target.value)}
      />
      {!locked ? (
        <Select
          value={activeScope}
          disabled={disabled}
          aria-label={t("backupAssets.search.scope")}
          className="touch-target min-h-11 lg:min-h-9"
          containerClassName={cn(
            "min-w-0 flex-1 max-sm:order-last max-sm:basis-full @3xl:w-64 @3xl:flex-none",
            // A search across every retained version always says so.
            onToolsToggle && !toolsOpen && activeScope === "current" && "max-sm:hidden",
          )}
          onChange={(event) => setDraftScope(event.target.value as BackupAssetsScope)}
        >
          <option value="current" disabled={!allowCurrentScope}>{t("backupAssets.search.current")}</option>
          <option value="all_retained">{t("backupAssets.search.allRetained")}</option>
        </Select>
      ) : null}
      {canClear ? (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="touch-target min-h-11 shrink-0 max-sm:w-11 max-sm:px-0 lg:min-h-8"
          aria-label={t("backupAssets.search.clear")}
          onClick={() => {
            onDraftChange("");
            onSearch("", locked ? scope : activeScope);
          }}
        >
          <X className="size-4" aria-hidden />
          <span className="max-sm:sr-only">{t("backupAssets.search.clear")}</span>
        </Button>
      ) : null}
      <Button
        type="submit"
        size="sm"
        className={cn("touch-target min-h-11 shrink-0 max-sm:w-11 max-sm:px-0 lg:min-h-8", disabled && "opacity-50")}
        disabled={locked || query === ""}
        aria-disabled={disabled || undefined}
      >
        <Search className="size-4" aria-hidden />
        <span className="max-sm:sr-only">{t("backupAssets.actions.search")}</span>
      </Button>
      {onToolsToggle ? (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="touch-target min-h-11 w-11 shrink-0 px-0 sm:hidden"
          aria-label={t("backupAssets.search.moreTools")}
          title={t("backupAssets.search.moreTools")}
          aria-expanded={toolsOpen}
          onClick={onToolsToggle}
        >
          <SlidersHorizontal className="size-4" aria-hidden />
        </Button>
      ) : null}
    </form>
  );
}
