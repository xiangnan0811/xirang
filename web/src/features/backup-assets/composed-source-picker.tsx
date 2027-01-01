import { useId } from "react";
import { Boxes } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { InlineAlert } from "@/components/ui/inline-alert";
import { Select } from "@/components/ui/select";
import type { ComposedRecoveryPointSource } from "@/types/domain";

import { formatBackupTime } from "./backup-time";
import type { ComposedSourceFilter } from "./use-composed-source-filter";

export interface ComposedSourcePickerProps {
  filter: Pick<ComposedSourceFilter, "status" | "sources" | "selectedSource" | "select">;
  /** Whether the viewer can start a recovery, so the whole-folder note is relevant. */
  canRecover: boolean;
}

/** Files-only picker that scopes browsing to one verified source of a composed recovery point. */
export function ComposedSourcePicker({ filter, canRecover }: ComposedSourcePickerProps) {
  const { t } = useTranslation();
  const selectId = useId();
  const { status, sources, selectedSource } = filter;
  const kindLabel = (source: ComposedRecoveryPointSource) => t(`composedSources.kind.${source.kind}`);

  return (
    <div className="shrink-0 space-y-2 border-b border-border bg-muted/10 px-3 py-2">
      <div className="grid gap-2 md:grid-cols-2 md:items-start">
        <div className="min-w-0 space-y-1">
          <label
            htmlFor={selectId}
            className="flex items-center gap-1.5 text-[11px] font-medium uppercase tracking-[0.12em] text-muted-foreground"
          >
            <Boxes className="size-3.5" aria-hidden />
            {t("backupAssets.composedSources.picker")}
          </label>
          <Select
            id={selectId}
            className="touch-target h-11 scroll-mt-16 lg:h-9"
            value={selectedSource?.id ?? ""}
            disabled={status !== "ready"}
            aria-describedby={`${selectId}-status`}
            onChange={(event) => filter.select(event.target.value === "" ? null : event.target.value)}
          >
            <option value="">{t("backupAssets.composedSources.allFiles")}</option>
            {sources.map((source) => (
              <option key={source.id} value={source.id}>
                {t("backupAssets.composedSources.option", { id: source.id, kind: kindLabel(source), output: source.output })}
              </option>
            ))}
          </Select>
          {status === "loading" ? (
            <p id={`${selectId}-status`} role="status" className="text-xs text-muted-foreground">
              {t("backupAssets.composedSources.loading")}
            </p>
          ) : status === "ready" ? (
            <p id={`${selectId}-status`} className="text-xs text-muted-foreground">
              {t("backupAssets.composedSources.browseScope")}
            </p>
          ) : null}
        </div>
        {selectedSource ? (
          <details className="min-w-0">
            <summary className="touch-target min-h-11 cursor-pointer py-2 text-xs text-muted-foreground">
              {t("backupAssets.composedSources.details")}
            </summary>
            <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-xs">
              <dt className="text-muted-foreground">{t("backupAssets.composedSources.fields.id")}</dt>
              <dd className="min-w-0 break-all font-mono">{selectedSource.id}</dd>
              <dt className="text-muted-foreground">{t("backupAssets.composedSources.fields.kind")}</dt>
              <dd className="min-w-0">{kindLabel(selectedSource)}</dd>
              <dt className="text-muted-foreground">{t("backupAssets.composedSources.fields.output")}</dt>
              <dd className="min-w-0 break-all font-mono">{selectedSource.output}</dd>
              <dt className="text-muted-foreground">
                {t(selectedSource.startedAt ? "composedSources.captureWindow" : "backupAssets.composedSources.fields.capturedAt")}
              </dt>
              <dd className="min-w-0 [overflow-wrap:anywhere]">
                {selectedSource.startedAt ? (
                  <>
                    <time dateTime={selectedSource.startedAt}>{formatBackupTime(selectedSource.startedAt)}</time>
                    {" → "}
                    <time dateTime={selectedSource.capturedAt}>{formatBackupTime(selectedSource.capturedAt)}</time>
                  </>
                ) : (
                  <time dateTime={selectedSource.capturedAt}>{formatBackupTime(selectedSource.capturedAt)}</time>
                )}
              </dd>
              <dt className="text-muted-foreground">{t("backupAssets.composedSources.fields.verification")}</dt>
              <dd className="min-w-0">
                <Badge tone="success" dot={false}>{t("backupAssets.composedSources.verified")}</Badge>
              </dd>
            </dl>
            {selectedSource.outputType === "directory" && canRecover ? (
              <p className="mt-2 text-xs text-muted-foreground">{t("backupAssets.composedSources.directoryRecovery")}</p>
            ) : null}
          </details>
        ) : null}
      </div>
      {status === "unavailable" ? (
        <div id={`${selectId}-status`}>
          <InlineAlert tone="warning">{t("backupAssets.composedSources.unavailable")}</InlineAlert>
        </div>
      ) : null}
    </div>
  );
}
