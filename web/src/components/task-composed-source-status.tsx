import { useTranslation } from "react-i18next";
import { CheckCircle2, CircleAlert } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { InlineAlert } from "@/components/ui/inline-alert";
import type { ComposedRequestFailure } from "@/components/task-create-dialog.composed.utils";
import type { ComposedPreflightSourceResult } from "@/types/domain";

type ComposedSourceCheckProps = {
  result: ComposedPreflightSourceResult;
  id?: string;
};

/** Per-source preflight outcome: status in text and icon, plus the specific blocking reason. */
export function ComposedSourceCheck({ result, id }: ComposedSourceCheckProps) {
  const { t } = useTranslation();
  if (result.status === "ready") {
    return (
      <p id={id} className="flex items-center gap-1.5 text-xs">
        <Badge tone="success" dot={false} className="gap-1">
          <CheckCircle2 className="size-3.5" aria-hidden />
          {t("composedSources.check.ready")}
        </Badge>
      </p>
    );
  }
  return (
    <div id={id} className="flex flex-wrap items-start gap-1.5 text-xs">
      <Badge tone="destructive" dot={false} className="shrink-0 gap-1">
        <CircleAlert className="size-3.5" aria-hidden />
        {t("composedSources.check.blocked")}
      </Badge>
      <span className="min-w-0 flex-1 text-foreground/85">{t(`composedSources.code.${result.code}`)}</span>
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
