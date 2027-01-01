import { useTranslation } from "react-i18next";
import { CheckCircle2, CircleAlert, HelpCircle } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { InlineAlert } from "@/components/ui/inline-alert";
import type { ComposedRequestFailure } from "@/components/task-create-dialog.composed.utils";
import { formatBytes } from "@/lib/utils";
import type { BackupSourceKind, ComposeDiscoverySummary, ComposedPreflightSourceResult } from "@/types/domain";

export type ComposedSourcePauseStatus = "reconfirm" | "no_candidates";

type ComposedSourceCheckProps = {
  result: ComposedPreflightSourceResult;
  id?: string;
  /** Enables explicit unconfirmed Compose notice when a v2 files source returns no Compose summary. */
  sourceKind?: BackupSourceKind;
  showComposeEvidence?: boolean;
  /** Overrides green ready badges when a v2 files source still needs pause target confirmation. */
  pauseStatus?: ComposedSourcePauseStatus;
};

function ComposeSummaryDetails({
  compose,
  pauseStatus,
}: {
  compose: ComposeDiscoverySummary;
  pauseStatus?: ComposedSourcePauseStatus;
}) {
  const { t } = useTranslation();
  const unconfirmed = t("composedSources.compose.unconfirmed");
  const encryptionProbeText = compose.encryptionAvailable === true
    ? t("composedSources.compose.encryptionProbeAvailable")
    : compose.encryptionAvailable === false
      ? t("composedSources.compose.encryptionProbeUnavailable")
      : unconfirmed;
  const pauseBlockedReady = compose.ready && pauseStatus !== undefined;

  return (
    <div className="min-w-0 space-y-2 rounded-md border border-border/70 bg-background/60 p-2.5 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <span className="font-medium text-foreground">{t("composedSources.compose.heading")}</span>
        <Badge tone={pauseBlockedReady || !compose.ready ? "warning" : "success"} dot={false} className="gap-1">
          {pauseBlockedReady || !compose.ready
            ? <CircleAlert className="size-3" aria-hidden />
            : <CheckCircle2 className="size-3" aria-hidden />}
          {t(
            pauseBlockedReady
              ? pauseStatus === "reconfirm"
                ? "composedSources.compose.pauseReconfirmBadge"
                : "composedSources.compose.pauseNoCandidatesBadge"
              : compose.ready
                ? "composedSources.compose.ready"
                : "composedSources.compose.incomplete",
          )}
        </Badge>
      </div>

      <dl className="grid grid-cols-1 gap-x-4 gap-y-1.5 sm:grid-cols-2">
        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2">
          <dt className="text-muted-foreground">{t("composedSources.compose.projects")}</dt>
          <dd className="shrink-0 tabular-nums font-medium">{compose.projects}</dd>
        </div>
        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2">
          <dt className="text-muted-foreground">{t("composedSources.compose.services")}</dt>
          <dd className="shrink-0 tabular-nums font-medium">{compose.services}</dd>
        </div>
        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2">
          <dt className="text-muted-foreground">{t("composedSources.compose.namedVolumes")}</dt>
          <dd className="shrink-0 tabular-nums font-medium">{compose.namedVolumes}</dd>
        </div>
        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2">
          <dt className="text-muted-foreground">{t("composedSources.compose.images")}</dt>
          <dd className="shrink-0 tabular-nums font-medium">{compose.images}</dd>
        </div>
        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2">
          <dt className="text-muted-foreground">{t("composedSources.compose.configFiles")}</dt>
          <dd className="min-w-0 shrink-0 tabular-nums [overflow-wrap:anywhere]">
            {compose.configFiles !== undefined ? compose.configFiles : unconfirmed}
          </dd>
        </div>
        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2">
          <dt className="min-w-0 text-muted-foreground [overflow-wrap:anywhere]">{t("composedSources.compose.secretFiles")}</dt>
          <dd className="min-w-0 shrink-0 tabular-nums [overflow-wrap:anywhere]">
            {compose.secretFiles !== undefined ? compose.secretFiles : unconfirmed}
          </dd>
        </div>
        <div className="min-w-0 sm:col-span-2">
          <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5">
            <dt className="text-muted-foreground">{t("composedSources.compose.imageBytes")}</dt>
            <dd className="min-w-0 tabular-nums [overflow-wrap:anywhere]">
              {compose.imageBytes !== undefined ? formatBytes(compose.imageBytes) : unconfirmed}
            </dd>
          </div>
          {compose.imageBytes !== undefined ? (
            <p className="mt-0.5 text-[11px] leading-relaxed text-muted-foreground [overflow-wrap:anywhere]">
              {t(compose.imageBytesScope === "project_images"
                ? "composedSources.compose.imageBytesScopeProject"
                : "composedSources.compose.imageBytesScopeUnconfirmed")}
            </p>
          ) : null}
        </div>
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-2 gap-y-1 sm:col-span-2">
          <dt className="text-muted-foreground">{t("composedSources.compose.imageStatus")}</dt>
          <dd className="min-w-0 max-w-full [overflow-wrap:anywhere]">
            {compose.imageStatus === "copy_planned" ? (
              <Badge tone="info" dot={false} className="max-w-full [overflow-wrap:anywhere]">
                {t("composedSources.compose.imageStatusValue.copy_planned")}
              </Badge>
            ) : compose.imageStatus === "download_required" ? (
              <Badge tone="warning" dot={false} className="max-w-full gap-1 [overflow-wrap:anywhere]">
                <CircleAlert className="size-3 shrink-0" aria-hidden />
                {t("composedSources.compose.imageStatusValue.download_required")}
              </Badge>
            ) : compose.imageStatus === "unknown" ? (
              <span className="inline-flex min-w-0 items-center gap-1 text-muted-foreground">
                <HelpCircle className="size-3.5 shrink-0" aria-hidden />
                <span>{t("composedSources.compose.imageStatusValue.unknown")}</span>
              </span>
            ) : (
              unconfirmed
            )}
          </dd>
        </div>
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-2 gap-y-1 sm:col-span-2">
          <dt className="text-muted-foreground">{t("composedSources.compose.configStatus")}</dt>
          <dd className="min-w-0 max-w-full [overflow-wrap:anywhere]">
            {compose.configStatus === "seal_planned" ? (
              <Badge tone="info" dot={false} className="max-w-full [overflow-wrap:anywhere]">
                {t("composedSources.compose.configStatusValue.seal_planned")}
              </Badge>
            ) : compose.configStatus === "unavailable" ? (
              <Badge tone="warning" dot={false} className="max-w-full gap-1 [overflow-wrap:anywhere]">
                <CircleAlert className="size-3 shrink-0" aria-hidden />
                {t("composedSources.compose.configStatusValue.unavailable")}
              </Badge>
            ) : compose.configStatus === "unknown" ? (
              <span className="inline-flex min-w-0 items-center gap-1 text-muted-foreground">
                <HelpCircle className="size-3.5 shrink-0" aria-hidden />
                <span>{t("composedSources.compose.configStatusValue.unknown")}</span>
              </span>
            ) : (
              unconfirmed
            )}
          </dd>
        </div>
        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5 sm:col-span-2">
          <dt className="text-muted-foreground">{t("composedSources.compose.encryptionAvailable")}</dt>
          <dd className="min-w-0 [overflow-wrap:anywhere]">
            {compose.encryptionAvailable === false ? (
              <span className="inline-flex min-w-0 items-center gap-1 text-[hsl(var(--warning-text))]">
                <CircleAlert className="size-3.5 shrink-0" aria-hidden />
                <span className="[overflow-wrap:anywhere]">{encryptionProbeText}</span>
              </span>
            ) : (
              encryptionProbeText
            )}
          </dd>
        </div>
      </dl>

      <div className="space-y-1 border-t border-border/60 pt-2 text-[11px] leading-relaxed text-muted-foreground">
        {compose.secretFiles !== undefined ? (
          <p className="[overflow-wrap:anywhere]">{t("composedSources.compose.secretFilesHint")}</p>
        ) : null}
        <p className="[overflow-wrap:anywhere]">{t("composedSources.compose.planOnlyNotice")}</p>
      </div>

      <div className="min-w-0 space-y-1 border-t border-border/60 pt-2">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-muted-foreground">{t("composedSources.compose.missingHeading")}</span>
          {compose.missing === undefined ? (
            <span className="inline-flex min-w-0 items-center gap-1 text-muted-foreground">
              <HelpCircle className="size-3.5 shrink-0" aria-hidden />
              <span className="[overflow-wrap:anywhere]">{t("composedSources.compose.missingUnconfirmed")}</span>
            </span>
          ) : compose.missing.length === 0 ? (
            <span className="text-foreground">{t("composedSources.compose.missingNone")}</span>
          ) : null}
        </div>
        {compose.missing && compose.missing.length > 0 ? (
          <ul className="flex flex-wrap gap-1.5" aria-label={t("composedSources.compose.missingHeading")}>
            {compose.missing.map((item) => (
              <li key={item}>
                <Badge tone="warning" dot={false}>
                  {t(`composedSources.compose.missingItem.${item}`)}
                </Badge>
              </li>
            ))}
          </ul>
        ) : null}
      </div>
    </div>
  );
}

/** Per-source preflight outcome: status in text and icon, blocking reason, and Compose evidence. */
export function ComposedSourceCheck({
  result,
  id,
  sourceKind,
  showComposeEvidence = false,
  pauseStatus,
}: ComposedSourceCheckProps) {
  const { t } = useTranslation();
  const showMissingSummary = showComposeEvidence && sourceKind === "files" && !result.compose;
  return (
    <div id={id} className="min-w-0 space-y-2 text-xs">
      {result.status === "ready" ? (
        pauseStatus ? (
          <p className="flex flex-wrap items-center gap-1.5">
            <Badge tone="warning" dot={false} className="gap-1">
              <CircleAlert className="size-3.5" aria-hidden />
              {t(
                pauseStatus === "reconfirm"
                  ? "composedSources.check.pauseReconfirmBadge"
                  : "composedSources.check.pauseNoCandidatesBadge",
              )}
            </Badge>
          </p>
        ) : (
          <p className="flex flex-wrap items-center gap-1.5">
            <Badge tone="success" dot={false} className="gap-1">
              <CheckCircle2 className="size-3.5" aria-hidden />
              {t("composedSources.check.ready")}
            </Badge>
          </p>
        )
      ) : (
        <div className="flex flex-wrap items-start gap-1.5">
          <Badge tone="destructive" dot={false} className="shrink-0 gap-1">
            <CircleAlert className="size-3.5" aria-hidden />
            {t("composedSources.check.blocked")}
          </Badge>
          <span className="min-w-0 flex-1 text-foreground/85 [overflow-wrap:anywhere]">
            {t(`composedSources.code.${result.code}`)}
          </span>
        </div>
      )}
      {result.compose ? <ComposeSummaryDetails compose={result.compose} pauseStatus={pauseStatus} /> : null}
      {showMissingSummary ? (
        <p className="flex items-start gap-1.5 rounded-md border border-dashed border-border/70 px-2.5 py-2 text-muted-foreground">
          <HelpCircle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0 [overflow-wrap:anywhere]">{t("composedSources.compose.summaryUnconfirmed")}</span>
        </p>
      ) : null}
    </div>
  );
}

type ComposedRequestFailureAlertProps = {
  failure: ComposedRequestFailure;
  /** Which request failed; activation unavailability keeps the saved task paused. */
  action: "check" | "activate";
};

export function ComposedRequestFailureAlert({ failure, action }: ComposedRequestFailureAlertProps) {
  const { t } = useTranslation();
  switch (failure.kind) {
    case "unavailable":
      return (
        <InlineAlert
          tone="warning"
          title={t(action === "check" ? "composedSources.failure.unavailableTitle" : "composedSources.failure.unavailableActivateTitle")}
        >
          {t(action === "check" ? "composedSources.failure.unavailableCheck" : "composedSources.failure.unavailableActivate")}
        </InlineAlert>
      );
    case "conflict":
      return (
        <InlineAlert tone="warning" title={t("composedSources.failure.conflictTitle")}>
          {t("composedSources.failure.conflict")}
        </InlineAlert>
      );
    case "invalid_response":
      return (
        <InlineAlert tone="critical" title={t("composedSources.failure.invalidResponseTitle")}>
          {t("composedSources.failure.invalidResponse")}
        </InlineAlert>
      );
    case "rejected":
      return (
        <InlineAlert tone="critical" title={t("composedSources.failure.rejectedTitle")}>
          {failure.message}
        </InlineAlert>
      );
    case "failed":
      return (
        <InlineAlert tone="critical" title={t(action === "check" ? "composedSources.failure.checkFailedTitle" : "composedSources.failure.activateFailedTitle")}>
          {failure.message}
        </InlineAlert>
      );
  }
}
