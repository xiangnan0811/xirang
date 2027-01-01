import { useId, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import type { GuidedDeliveryPhase, GuidedManagementInfo } from "@/lib/api/guided-recovery-api";

import { GUIDED_DL, GuidedAccessRows } from "./guided-recovery-detail";
import type { GuidedEvidenceStatus, GuidedSplitConnectionStatus, GuidedSplitView } from "./guided-recovery-model";

const P = "backupAssets.guided.progress";

const EVIDENCE_TONE: Record<GuidedEvidenceStatus, "info" | "success" | "warning" | "destructive" | "neutral"> = {
  delivered: "success",
  imported: "success",
  started: "success",
  ready: "success",
  pending: "info",
  failed: "destructive",
  unknown: "warning",
  not_ready: "warning",
  unverified: "warning",
  not_requested: "neutral",
  not_started: "neutral",
  canceled: "neutral",
  not_reported: "neutral",
};

const CONNECTION_TONE: Record<GuidedSplitConnectionStatus, "info" | "success" | "warning" | "neutral"> = {
  verified: "success",
  unverified: "warning",
  pending: "info",
  not_reported: "neutral",
};

const PHASE_TONE: Record<GuidedDeliveryPhase, "info" | "success" | "warning" | "destructive" | "neutral"> = {
  awaiting_files: "neutral",
  publishing: "info",
  published: "info",
  starting: "info",
  checking: "info",
  succeeded: "success",
  failed: "destructive",
  unknown: "warning",
};

function PathValue({ path }: { path: string }) {
  return (
    <>
      {path.split("/").flatMap((segment, index) => (
        index === 0 ? [segment] : ["/", <wbr key={index} />, segment]
      ))}
    </>
  );
}

function CardRow({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt className="text-muted-foreground sm:self-center">{label}</dt>
      <dd className="min-w-0 break-words">{children}</dd>
    </>
  );
}

export interface GuidedSplitResultsProps {
  split: GuidedSplitView;
  appNodeLabel: string;
  appLocationPrefix: string;
  appFolderPath: string;
  appAbsolute: boolean;
  databaseNodeLabel: string;
  databasePath: string | null;
  management: GuidedManagementInfo | null;
  appFilesPublished: boolean;
  appNodeHost: string | null;
  appReady: boolean;
}

/**
 * Two-column split-target result cards (single column on mobile, application first).
 * Keeps X (application) and Y (database) locations and proof states strictly separate,
 * and shows business data verification independently below both cards.
 */
export function GuidedSplitResults({
  split,
  appNodeLabel,
  appLocationPrefix,
  appFolderPath,
  appAbsolute,
  databaseNodeLabel,
  databasePath,
  management,
  appFilesPublished,
  appNodeHost,
  appReady,
}: GuidedSplitResultsProps) {
  const { t } = useTranslation();
  const appHeadingId = useId();
  const dbHeadingId = useId();
  const appSeparator = appAbsolute ? " · " : " / ";

  return (
    <div data-testid="guided-split-results" className="grid min-w-0 gap-3">
      <div className="grid min-w-0 gap-3 md:grid-cols-2">
        <section
          aria-labelledby={appHeadingId}
          data-testid="guided-split-card-app"
          className="grid min-w-0 content-start gap-2 rounded-lg border border-border p-3"
        >
          <h4 id={appHeadingId} className="text-xs font-semibold [overflow-wrap:anywhere]">
            {t(`${P}.split.appCardTitle`, { node: appNodeLabel })}
          </h4>
          <p className="min-w-0 font-mono text-xs text-muted-foreground [overflow-wrap:anywhere]">
            {appLocationPrefix !== "" ? `${appLocationPrefix}${appSeparator}` : null}
            <PathValue path={appFolderPath} />
          </p>
          <dl className={GUIDED_DL}>
            <CardRow label={t(`${P}.split.labels.files`)}>
              <Badge tone={EVIDENCE_TONE[split.appFiles]}>{t(`${P}.evidence.status.${split.appFiles}`)}</Badge>
            </CardRow>
            <CardRow label={t(`${P}.split.labels.connection`)}>
              <Badge tone={CONNECTION_TONE[split.connection]}>{t(`${P}.split.status.${split.connection}`)}</Badge>
            </CardRow>
            <CardRow label={t(`${P}.split.labels.start`)}>
              <Badge tone={EVIDENCE_TONE[split.appStart]}>{t(`${P}.evidence.status.${split.appStart}`)}</Badge>
            </CardRow>
            <CardRow label={t(`${P}.split.labels.readiness`)}>
              <Badge tone={EVIDENCE_TONE[split.appReadiness]}>{t(`${P}.evidence.status.${split.appReadiness}`)}</Badge>
            </CardRow>
            {management !== null && appFilesPublished && split.appStart === "started" ? (
              <GuidedAccessRows info={management} nodeHost={appNodeHost} ready={appReady} />
            ) : null}
          </dl>
        </section>

        <section
          aria-labelledby={dbHeadingId}
          data-testid="guided-split-card-database"
          className="grid min-w-0 content-start gap-2 rounded-lg border border-border p-3"
        >
          <h4 id={dbHeadingId} className="text-xs font-semibold [overflow-wrap:anywhere]">
            {t(`${P}.split.databaseCardTitle`, { node: databaseNodeLabel })}
          </h4>
          <p className="min-w-0 font-mono text-xs text-muted-foreground [overflow-wrap:anywhere]">
            {databasePath !== null ? <PathValue path={databasePath} /> : t(`${P}.split.status.not_reported`)}
          </p>
          <dl className={GUIDED_DL}>
            <CardRow label={t(`${P}.split.labels.databasePhase`)}>
              {split.databasePhase !== null ? (
                <Badge tone={PHASE_TONE[split.databasePhase]}>{t(`${P}.split.phase.${split.databasePhase}`)}</Badge>
              ) : (
                <Badge tone="neutral">{t(`${P}.split.status.not_reported`)}</Badge>
              )}
            </CardRow>
            <CardRow label={t(`${P}.split.labels.files`)}>
              <Badge tone={EVIDENCE_TONE[split.databaseFiles]}>{t(`${P}.evidence.status.${split.databaseFiles}`)}</Badge>
            </CardRow>
            <CardRow label={t(`${P}.split.labels.databaseImport`)}>
              <Badge tone={EVIDENCE_TONE[split.database]}>{t(`${P}.evidence.status.${split.database}`)}</Badge>
            </CardRow>
          </dl>
        </section>
      </div>

      <div
        data-testid="guided-split-business"
        className="flex flex-wrap items-center gap-2 rounded-lg border border-border px-3 py-2 text-xs"
      >
        <span className="text-muted-foreground">{t(`${P}.split.labels.business`)}</span>
        <Badge tone={EVIDENCE_TONE[split.business]}>{t(`${P}.evidence.status.${split.business}`)}</Badge>
      </div>
    </div>
  );
}
