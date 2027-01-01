import { useCallback, useId } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import type { GuidedDelivery } from "@/lib/api/guided-recovery-api";
import type { RecoveryFollowupAction } from "@/lib/api/recovery-batch-api";
import { GuidedRecoveryProgress } from "./guided-recovery-progress";
import { RecoveryFollowupReceiptAlert } from "./recovery-followup-receipt";
import {
  batchResultStatus,
  followupActionsForRow,
  isRowFollowupEligible,
  type RecoveryBatchRow,
} from "./recovery-batch-model";
import type { RowDeliverySnapshot } from "./use-recovery-batch";

const B = "backupAssets.batch";

const EXEC_TONE = {
  pending: "neutral",
  waiting_node: "warning",
  waiting_job: "info",
  blocked_dependency: "destructive",
  verifying: "info",
  starting: "info",
  accepted: "info",
  completed: "success",
  failed: "destructive",
  unknown: "warning",
  rejected: "destructive",
  skipped: "neutral",
} as const;


export interface RecoveryBatchResultRowProps {
  row: RecoveryBatchRow;
  nodeNames?: ReadonlyMap<number, string>;
  onCheckOutcome: (taskId: number) => void;
  onDeliveryState: (taskId: number, snapshot: RowDeliverySnapshot) => void;
  onFollowupChoiceChange: (taskId: number, action: RecoveryFollowupAction) => void;
  onSubmitFollowup: (taskId: number, action: RecoveryFollowupAction) => void;
  onCheckFollowup: (taskId: number) => void;
}

/**
 * Displays one item's execution result by reusing GuidedRecoveryProgress verbatim, observes
 * `phase`/`filesPublished`/`finishedAt` read-only to gate follow-up choices strictly on reliable
 * success, and keeps `restore_only` as the zero-request default.
 */
export function RecoveryBatchResultRow({
  row,
  nodeNames,
  onCheckOutcome,
  onDeliveryState,
  onFollowupChoiceChange,
  onSubmitFollowup,
  onCheckFollowup,
}: RecoveryBatchResultRowProps) {
  const { t } = useTranslation();
  const fieldId = useId();
  const reportDelivery = useCallback((delivery: GuidedDelivery) => {
    onDeliveryState(row.taskId, delivery);
  }, [onDeliveryState, row.taskId]);

  const status = batchResultStatus(row);
  const followupActions = followupActionsForRow(row);
  const isSplit = row.databaseTarget !== undefined;
  const effectiveFollowupChoice = isSplit && row.followupChoice === "create"
    ? "restore_only"
    : row.followupChoice;
  const followupEligible = isRowFollowupEligible(row);
  const followupLocked =
    row.followupStatus === "submitting" ||
    row.followupStatus === "confirmed" ||
    row.followupStatus === "unconfirmed" ||
    row.followupStatus === "conflict" ||
    row.followupStatus === "checking";

  const canSubmitFollowup =
    followupEligible &&
    !followupLocked &&
    effectiveFollowupChoice !== "restore_only";

  return (
    <article
      aria-labelledby={`${fieldId}-heading`}
      className="space-y-4 rounded-lg border border-border bg-card p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border pb-2">
        <div className="min-w-0">
          <h3 id={`${fieldId}-heading`} className="break-words text-sm font-semibold text-foreground">
            {row.taskName} <span className="font-mono text-xs text-muted-foreground">#{row.taskId}</span>
          </h3>
          <p className="break-all font-mono text-xs text-muted-foreground">
            {isSplit && row.targetNodeId !== null ? `${t("backupAssets.guided.split.summaryApp")} · ${nodeNames?.get(row.targetNodeId) ?? `#${row.targetNodeId}`} · ` : ""}
            {row.byPath ? row.absoluteDestination : `${row.targetRootId} / ${row.destination}`}
          </p>
          {row.databaseTarget !== undefined ? (
            <p className="font-mono text-xs text-muted-foreground [overflow-wrap:anywhere]">
              {t(`${B}.split.summaryLine`, {
                target: `${nodeNames?.get(row.databaseTarget.targetNodeId) ?? `#${row.databaseTarget.targetNodeId}`} · ${row.databaseTarget.absoluteDestination}`,
              })}
            </p>
          ) : null}
        </div>
        <Badge tone={EXEC_TONE[status]}>
          {t(`${B}.result.execStatus.${status}`)}
        </Badge>
      </div>

      {row.execStatus === "waiting_node" ? (
        <InlineAlert tone="warning" live={false}>{t(`${B}.result.waitingNodeNotice`)}</InlineAlert>
      ) : null}

      {row.execStatus === "blocked_dependency" ? (
        <InlineAlert tone="critical" live={false}>{t(`${B}.result.blockedDependencyNotice`)}</InlineAlert>
      ) : null}

      {row.execStatus === "unknown" ? (
        <InlineAlert tone="warning" live={false}>
          <span className="block">
            {t(row.noJobYet ? "backupAssets.guided.unknown.noJobYet" : `${B}.result.unknownNotice`)}
          </span>
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="mt-2"
            loading={row.checkingOutcome}
            onClick={() => onCheckOutcome(row.taskId)}
          >
            {t(`${B}.result.checkOutcome`)}
          </Button>
        </InlineAlert>
      ) : null}

      {row.execStatus === "rejected" && row.execError !== null ? (
        <InlineAlert tone="critical" live={false}>
          {t(`backupAssets.guided.error.${row.execError}`, {
            defaultValue: t("backupAssets.guided.error.unavailable"),
          })}
        </InlineAlert>
      ) : null}

      {row.planId !== null && row.execStatus === "accepted" && row.jobId !== null ? (
        <GuidedRecoveryProgress
          key={row.jobId}
          onDelivery={reportDelivery}
          planId={row.planId}
          jobId={row.jobId}
          expectedDatabaseTarget={row.databaseTarget}
        />
      ) : null}

      {row.execStatus === "accepted" && row.launchKind === "postgres_cluster" ? (
        <p className="text-sm text-muted-foreground">{t(`${B}.legacyCluster.directoryExcluded`)}</p>
      ) : row.execStatus === "accepted" && row.jobId !== null ? (
        <section
          aria-labelledby={`${fieldId}-followup-title`}
          className="space-y-3 rounded-lg border border-border bg-muted/25 p-3"
        >
          <div className="space-y-1">
            <h4 id={`${fieldId}-followup-title`} className="text-sm font-semibold text-foreground">
              {t(`${B}.followup.title`)}
            </h4>
            <p className="text-xs font-medium text-foreground">{t(isSplit ? `${B}.split.scheduleNote` : `${B}.followup.disclosure`)}</p>
            <p className="text-xs text-muted-foreground">
              {isSplit && status === "completed" && row.deliveryFidelityLimited !== false
                ? t(`${B}.split.fidelityRequired`)
                : t(!followupEligible ? `${B}.followup.waitingDelivery` : isSplit ? `${B}.split.followupNote` : `${B}.followup.defaultNote`)}
            </p>
          </div>

          {row.followupStatus === "confirmed" ||
          row.followupStatus === "unconfirmed" ||
          row.followupStatus === "conflict" ||
          row.followupStatus === "checking" ? (
            <RecoveryFollowupReceiptAlert
              status={row.followupStatus}
              result={row.followupResult}
              error={row.followupError}
              checking={row.followupStatus === "checking"}
              onCheck={() => onCheckFollowup(row.taskId)}
            />
          ) : (
            <>
              {row.followupStatus === "error" && row.followupError !== null ? (
                <InlineAlert tone="critical" live={false}>
                  {t(`${B}.followup.errorNotice`, { error: t(`${B}.check.batchError.${row.followupError}`) })}
                </InlineAlert>
              ) : null}
              {followupEligible && row.taskRevision.trim() === "" ? (
                <InlineAlert tone="warning" live={false}>{t(`${B}.followup.missingRevision`)}</InlineAlert>
              ) : null}
              <fieldset
                className="grid min-w-0 gap-2"
                disabled={!followupEligible || followupLocked}
              >
                <legend className="sr-only">{t(`${B}.followup.title`)}</legend>
                {followupActions.map((option) => (
                  <label
                    key={option}
                    htmlFor={`${fieldId}-followup-input-${option}`}
                    aria-label={t(`${B}.followup.options.${option}`)}
                    className="flex min-w-0 cursor-pointer items-start gap-2.5 rounded-md border border-border/70 bg-background p-2.5 transition-colors has-[:checked]:border-primary/50 has-[:checked]:bg-primary/5 has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-70"
                  >
                    <input
                      id={`${fieldId}-followup-input-${option}`}
                      type="radio"
                      name={`${fieldId}-followup`}
                      value={option}
                      checked={effectiveFollowupChoice === option}
                      onChange={() => onFollowupChoiceChange(row.taskId, option)}
                      aria-describedby={`${fieldId}-followup-${option}`}
                      className="mt-0.5 shrink-0"
                    />
                    <span className="grid min-w-0 gap-0.5">
                      <span className="text-sm font-medium">{t(`${B}.followup.options.${option}`)}</span>
                      <span id={`${fieldId}-followup-${option}`} className="text-xs text-muted-foreground">
                        {isSplit && option === "migrate"
                          ? t(`${B}.split.migrateHint`)
                          : t(`${B}.followup.options.${option}Hint`)}
                      </span>
                    </span>
                  </label>
                ))}
              </fieldset>
              {effectiveFollowupChoice !== "restore_only" ? (
                <div className="flex justify-end">
                  <Button
                    type="button"
                    size="sm"
                    loading={row.followupStatus === "submitting"}
                    disabled={!canSubmitFollowup}
                    onClick={() => onSubmitFollowup(row.taskId, effectiveFollowupChoice)}
                  >
                    {t(`${B}.followup.submitButton`)}
                  </Button>
                </div>
              ) : null}
            </>
          )}
        </section>
      ) : null}
    </article>
  );
}
