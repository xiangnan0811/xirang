import { useEffect, useId, useState } from "react";
import { Loader2 } from "lucide-react";
import { Link } from "react-router-dom";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useAuth } from "@/context/auth-context.hooks";
import { getAuthSessionGeneration } from "@/lib/api/core";
import {
  classifyRecoveryBatchError,
  createRecoveryBatchApi,
  type RecoveryBatchErrorKind,
  type RecoveryFollowupResult,
} from "@/lib/api/recovery-batch-api";
import { isGuidedOpaqueId } from "./guided-recovery-model";

const B = "backupAssets.batch";
const CHECK_BUTTON_CLASS = "touch-target mt-2 min-h-11 lg:min-h-8";

function isSchedulePending(
  result: RecoveryFollowupResult | null,
): result is Extract<RecoveryFollowupResult, { action: "migrate" }> & { schedulePending: true } {
  return result !== null && result.action === "migrate" && result.schedulePending === true;
}

function isAbortError(error: unknown): boolean {
  return (error instanceof DOMException && error.name === "AbortError")
    || (error instanceof Error && error.name === "AbortError");
}

export interface RecoveryFollowupReceiptAlertProps {
  status: "confirmed" | "unconfirmed" | "conflict" | "checking";
  result: RecoveryFollowupResult | null;
  error: RecoveryBatchErrorKind | null;
  checking?: boolean;
  /** Uses neutral history wording when no receipt exists yet (restore-only is not persisted). */
  historyMode?: boolean;
  onCheck: () => void;
}

/**
 * Shared read-only display for follow-up backup receipts. Never reports success when
 * `schedulePending` is true, and always keeps read-only GET available for unconfirmed,
 * schedule-pending, and conflict states without offering a resend action.
 */
export function RecoveryFollowupReceiptAlert({
  status,
  result,
  error,
  checking = false,
  historyMode = false,
  onCheck,
}: RecoveryFollowupReceiptAlertProps) {
  const { t } = useTranslation();
  const isChecking = checking || status === "checking";

  if (isSchedulePending(result)) {
    return (
      <InlineAlert tone="warning" live={false}>
        <span className="flex flex-wrap items-center gap-2">
          <span>{t(`${B}.followup.schedulePendingMigrate`, { taskId: result.taskId })}</span>
          <Link className="underline" to={`/app/tasks?taskIds=${result.taskId}`}>
            {t(`${B}.followup.openTask`, { taskId: result.taskId })}
          </Link>
        </span>
        {error !== null ? (
          <span className="mt-1 block">{t(`${B}.followup.checkErrorNotice`)}</span>
        ) : null}
        <Button
          type="button"
          size="sm"
          variant="outline"
          className={CHECK_BUTTON_CLASS}
          loading={isChecking}
          onClick={onCheck}
        >
          {t(`${B}.followup.checkReceipt`)}
        </Button>
      </InlineAlert>
    );
  }

  if (status === "confirmed" && result !== null && result.action !== "unconfirmed") {
    return (
      <InlineAlert tone="success" live={false}>
        {result.action === "create" ? (
          <span className="flex flex-wrap items-center gap-2">
            <span>{t(`${B}.followup.confirmedCreate`, { taskId: result.taskId })}</span>
            <Link className="underline" to={`/app/tasks?taskIds=${result.taskId}`}>
              {t(`${B}.followup.openTask`, { taskId: result.taskId })}
            </Link>
          </span>
        ) : result.action === "migrate" ? (
          <span className="flex flex-wrap items-center gap-2">
            <span>{t(`${B}.followup.confirmedMigrate`, { taskId: result.taskId })}</span>
            <Link className="underline" to={`/app/tasks?taskIds=${result.taskId}`}>
              {t(`${B}.followup.openTask`, { taskId: result.taskId })}
            </Link>
          </span>
        ) : (
          <span>{t(`${B}.followup.confirmedRestoreOnly`)}</span>
        )}
      </InlineAlert>
    );
  }

  if (status === "conflict") {
    return (
      <InlineAlert tone="critical" live={false}>
        <span className="block">
          {t(error === "scope_unverified" ? `${B}.followup.scopeUnverified` : `${B}.followup.conflictNotice`)}
        </span>
        <Button
          type="button"
          size="sm"
          variant="outline"
          className={CHECK_BUTTON_CLASS}
          loading={isChecking}
          onClick={onCheck}
        >
          {t(`${B}.followup.checkReceipt`)}
        </Button>
      </InlineAlert>
    );
  }

  if (historyMode && isChecking && result === null && error === null) {
    return (
      <p role="status" className="flex items-center gap-2 text-xs text-muted-foreground">
        <Loader2 aria-hidden className="size-4 shrink-0 animate-spin motion-reduce:animate-none" />
        {t(`${B}.followup.checkingReceipt`)}
      </p>
    );
  }

  const hardError = historyMode && (error === "forbidden" || error === "invalid" || error === "not_found");
  return (
    <InlineAlert tone={hardError ? "critical" : "warning"} live={false}>
      <span className="block">
        {historyMode && error !== null
          ? t(`${B}.followup.checkErrorNotice`)
          : historyMode
            ? t(`${B}.followup.historyUnconfirmedNotice`)
            : t(`${B}.followup.unconfirmedNotice`)}
      </span>
      {!historyMode && error !== null ? (
        <span className="mt-1 block">{t(`${B}.followup.checkErrorNotice`)}</span>
      ) : null}
      <Button
        type="button"
        size="sm"
        variant="outline"
        className={CHECK_BUTTON_CLASS}
        loading={isChecking}
        onClick={onCheck}
      >
        {t(`${B}.followup.checkReceipt`)}
      </Button>
    </InlineAlert>
  );
}

interface ReceiptPanelState {
  scope: string;
  status: "checking" | "confirmed" | "unconfirmed";
  result: RecoveryFollowupResult | null;
  error: RecoveryBatchErrorKind | null;
}

function initialReceiptState(scope: string): ReceiptPanelState {
  return { scope, status: "checking", result: null, error: null };
}

/**
 * Standalone read-only follow-up receipt lookup for historical guided recovery job detail.
 * Relies solely on `GET /recovery-jobs/:id/followup`, never reads local wizard state, and never sends POST.
 */
export function RecoveryFollowupReceiptPanel({ jobId }: { jobId: string }) {
  const { t } = useTranslation();
  const titleId = useId();
  const { token, role, userId, authTransitioning } = useAuth();
  const generation = getAuthSessionGeneration();
  const enabled = token !== null && role === "admin" && !authTransitioning && isGuidedOpaqueId(jobId);
  const scope = JSON.stringify([jobId, enabled ? token : null, userId, generation]);

  const [state, setState] = useState<ReceiptPanelState>(() => initialReceiptState(scope));
  const [attempt, setAttempt] = useState(0);
  const visible = state.scope === scope ? state : initialReceiptState(scope);

  useEffect(() => {
    if (!enabled || token === null) return;
    const controller = new AbortController();
    const { signal } = controller;
    const live = () => !signal.aborted && generation === getAuthSessionGeneration();
    void createRecoveryBatchApi()
      .getFollowup(token, jobId, signal)
      .then((product) => {
        if (!live()) return;
        if (product.status === "available") {
          const pending = product.value.action === "unconfirmed" || isSchedulePending(product.value);
          setState({
            scope,
            status: pending ? "unconfirmed" : "confirmed",
            result: product.value,
            error: null,
          });
          return;
        }
        setState((current) => ({
          scope,
          status: "unconfirmed",
          result: current.scope === scope ? current.result : null,
          error: "unknown",
        }));
      })
      .catch((error: unknown) => {
        if (!live() || isAbortError(error)) return;
        setState((current) => ({
          scope,
          status: "unconfirmed",
          result: current.scope === scope ? current.result : null,
          error: classifyRecoveryBatchError(error),
        }));
      });
    return () => controller.abort();
  }, [attempt, enabled, generation, jobId, scope, token]);

  if (!enabled) return null;
  const handleCheck = () => {
    if (visible.status === "checking") return;
    setState({ ...visible, status: "checking", error: null });
    setAttempt((value) => value + 1);
  };

  return (
    <section
      aria-labelledby={titleId}
      className="space-y-3 rounded-lg border border-border bg-muted/25 p-3"
    >
      <div className="space-y-1">
        <h4 id={titleId} className="text-sm font-semibold text-foreground">
          {t(`${B}.followup.title`)}
        </h4>
        <p className="text-xs text-muted-foreground">{t(`${B}.followup.historySubtitle`)}</p>
      </div>
      <RecoveryFollowupReceiptAlert
        status={visible.status}
        result={visible.result}
        error={visible.error}
        checking={visible.status === "checking"}
        historyMode
        onCheck={handleCheck}
      />
    </section>
  );
}
