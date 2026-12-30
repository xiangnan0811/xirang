import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { Copy } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { LoadingState } from "@/components/ui/loading-state";
import { Pagination } from "@/components/ui/pagination";
import { Select } from "@/components/ui/select";
import { toast } from "@/components/ui/toast-sonner";
import { createAutomationRulesApi, type AutomationRuleLog, type AutomationRuleLogQuery, type AutomationRuleLogPage } from "@/lib/api/automation-rules";
import { getAuthIdentitySnapshot, getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { formatTime } from "@/lib/date-utils";
import type { AutomationRule } from "@/types/domain";

const pageSize = 30;
type Props = { token: string; rules: AutomationRule[] };
type LoadState = { status: "loading" } | { status: "error" } | { status: "ready"; data: AutomationRuleLogPage };

function isHistoryId(value: number | null): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function historyCopyLines(row: AutomationRuleLog): string[] {
  const lines: string[] = [];
  if (isHistoryId(row.id)) lines.push(`log_id=${row.id}`);
  if (isHistoryId(row.ruleId)) lines.push(`rule_id=${row.ruleId}`);
  if (row.actionType === "trigger_task" && isHistoryId(row.targetTaskId) && isHistoryId(row.targetTaskRunId)) {
    lines.push(`task_id=${row.targetTaskId}`);
    lines.push(`task_run_id=${row.targetTaskRunId}`);
  }
  if (isHistoryId(row.targetPolicyId)) lines.push(`target_policy_id=${row.targetPolicyId}`);
  if (isHistoryId(row.sourceNodeId)) lines.push(`source_node_id=${row.sourceNodeId}`);
  if (isHistoryId(row.sourcePolicyId)) lines.push(`source_policy_id=${row.sourcePolicyId}`);
  if (isHistoryId(row.sourceTaskId) && isHistoryId(row.sourceTaskRunId)) {
    lines.push(`source_task_id=${row.sourceTaskId}`);
    lines.push(`source_task_run_id=${row.sourceTaskRunId}`);
  }
  return lines;
}

export function AutomationRuleHistory({ token, rules }: Props) {
  const { t } = useTranslation();
  const titleId = useId();
  const [ruleId, setRuleId] = useState<number | undefined>();
  const [result, setResult] = useState<"success" | "error" | undefined>();
  const [page, setPage] = useState(1);
  const [revision, setRevision] = useState(0);
  const retry = () => setRevision((value) => value + 1);
  return (
    <section aria-labelledby={titleId} className="space-y-3">
      <h2 id={titleId} className="text-lg font-semibold">{t("automation.history.title")}</h2>
      <p className="text-sm text-muted-foreground">{t("automation.history.description")}</p>
      <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]">
        <Select aria-label={t("automation.history.ruleFilter")} value={ruleId ?? "all"} onChange={(event) => {
          setRuleId(event.target.value === "all" ? undefined : Number(event.target.value));
          setPage(1);
        }}>
          <option value="all">{t("automation.history.allRules")}</option>
          {rules.map((rule) => <option key={rule.id} value={rule.id}>{rule.name} (#{rule.id})</option>)}
          {ruleId !== undefined && !rules.some((rule) => rule.id === ruleId) && (
            <option value={ruleId}>{t("automation.history.unavailableRule", { id: ruleId })}</option>
          )}
        </Select>
        <Select aria-label={t("automation.history.resultFilter")} value={result ?? "all"} onChange={(event) => {
          const value = event.target.value;
          setResult(value === "success" || value === "error" ? value : undefined);
          setPage(1);
        }}>
          <option value="all">{t("automation.history.allResults")}</option>
          <option value="success">{t("automation.history.recorded")}</option>
          <option value="error">{t("automation.history.failed")}</option>
        </Select>
        <Button variant="outline" onClick={retry}>{t("common.refresh")}</Button>
      </div>
      {/* A new query owns a new result state: old rows disappear synchronously. */}
      <HistoryResults key={`${token}:${ruleId}:${result}:${page}:${revision}`} token={token} rules={rules}
        query={{ ruleId, result, page, pageSize }} onPageChange={setPage} onRetry={retry} />
    </section>
  );
}

function HistoryLogId({ id }: { id: number }) {
  const { t } = useTranslation();
  return <>{isHistoryId(id) ? t("automation.history.logId", { id }) : t("automation.history.unknown")}</>;
}

function HistoryRule({ row, rules, emphasize = false }: { row: AutomationRuleLog; rules: AutomationRule[]; emphasize?: boolean }) {
  const { t } = useTranslation();
  const primary = emphasize ? "break-words font-medium" : "break-words";
  if (!isHistoryId(row.ruleId)) return <p className={primary}>{t("automation.history.unknown")}</p>;
  const current = rules.find((item) => item.id === row.ruleId);
  if (!current) return <p className={primary}>{t("automation.history.unavailableRule", { id: row.ruleId })}</p>;
  return (
    <div className="space-y-1">
      <p className={primary}>{t("automation.history.ruleId", { id: row.ruleId })}</p>
      <p className="break-words text-xs text-muted-foreground">{t("automation.history.currentRuleName", { name: current.name })}</p>
    </div>
  );
}

function HistoryEvent({ row }: { row: AutomationRuleLog }) {
  const { t } = useTranslation();
  const eventName = row.eventType === "unknown" ? t("automation.history.unknown") : t(`automation.eventTypes.${row.eventType}`);
  const hasNode = isHistoryId(row.sourceNodeId);
  const hasPolicy = isHistoryId(row.sourcePolicyId);
  const hasTaskRun = isHistoryId(row.sourceTaskId) && isHistoryId(row.sourceTaskRunId);
  const hasAny = hasNode || hasPolicy || hasTaskRun;

  return (
    <div className="space-y-1">
      <p>{eventName}</p>
      {row.eventType !== "unknown" && (
        <div className="space-y-0.5 text-xs text-muted-foreground">
          <p className="font-medium text-foreground/80">{t("automation.history.sourceResources")}</p>
          {!hasAny ? (
            <p>{t("automation.history.missingAssociations")}</p>
          ) : (
            <>
              {hasNode && <p>{t("automation.history.sourceNode", { id: row.sourceNodeId })}</p>}
              {hasPolicy && (
                <p>{t("automation.history.sourcePolicyId", { id: row.sourcePolicyId })}</p>
              )}
              {hasTaskRun && (
                <p>{t("automation.history.sourceTaskRun", { taskId: row.sourceTaskId, runId: row.sourceTaskRunId })}</p>
              )}
            </>
          )}
        </div>
      )}
    </div>
  );
}

function HistoryOutcome({ row }: { row: AutomationRuleLog }) {
  const { t } = useTranslation();
  return (
    <div className="space-y-1">
      <Badge dot={false} tone={row.result === "success" ? "success" : row.result === "error" ? "destructive" : "neutral"}>
        {t(`automation.history.${row.result === "success" ? "recorded" : row.result === "error" ? "failed" : "unknown"}`)}
      </Badge>
      <p className="text-xs text-muted-foreground">
        <span className="font-medium">{t("automation.history.stageLabel")}: </span>
        {row.executionStage === "unknown"
          ? t("automation.history.stageUnknown")
          : t(`automation.history.stages.${row.executionStage}`)}
      </p>
      {row.result === "error" && (
        <>
          {row.reasonCode && (
            <p className="text-xs text-muted-foreground">
              {t(`automation.history.reasons.${row.reasonCode}`)}
            </p>
          )}
          {row.executionStage === "action_execution" && (
            <p className="text-xs text-[hsl(var(--warning-text))]">
              {t("automation.history.partialEffectHint")}
            </p>
          )}
          <p className="max-w-sm text-xs text-muted-foreground">{t("automation.history.safeError")}</p>
        </>
      )}
    </div>
  );
}

function HistoryAction({ row }: { row: AutomationRuleLog }) {
  const { t } = useTranslation();
  const paired = row.actionType === "trigger_task" && isHistoryId(row.targetTaskId) && isHistoryId(row.targetTaskRunId);
  const isPolicyAction = row.actionType === "pause_policy" || row.actionType === "disable_policy";
  const hasTargetPolicy = isHistoryId(row.targetPolicyId);

  return (
    <div className="space-y-1">
      <p>{row.actionType === "unknown" ? t("automation.history.unknown") : t(`automation.actionTypes.${row.actionType}`)}</p>
      {row.result === "success" && row.actionType === "trigger_task" && (
        <p className="max-w-sm text-xs text-muted-foreground">{t("automation.history.dispatched")}</p>
      )}
      {row.result === "success" && row.actionType === "send_notification" && (
        <p className="max-w-sm text-xs text-muted-foreground">{t("automation.history.notificationRecorded")}</p>
      )}
      {row.actionType === "trigger_task" && (
        <div className="space-y-0.5 text-xs text-muted-foreground">
          <p className="font-medium text-foreground/80">{t("automation.history.actionTargets")}</p>
          {paired ? (
            <p>{t("automation.history.targets", { taskId: row.targetTaskId, runId: row.targetTaskRunId })}</p>
          ) : (
            <p className="max-w-sm">{t("automation.history.missingTargets")}</p>
          )}
        </div>
      )}
      {isPolicyAction && (
        <div className="space-y-0.5 text-xs text-muted-foreground">
          <p className="font-medium text-foreground/80">{t("automation.history.actionTargets")}</p>
          {hasTargetPolicy ? (
            <p>{t("automation.history.targetPolicyId", { id: row.targetPolicyId })}</p>
          ) : (
            <p>{t("automation.history.missingAssociations")}</p>
          )}
        </div>
      )}
    </div>
  );
}

function HistoryRecordActions({ row, copyDisabled, onCopy }: {
  row: AutomationRuleLog;
  copyDisabled: boolean;
  onCopy: (row: AutomationRuleLog) => void;
}) {
  const { t } = useTranslation();
  const targetHintId = useId();
  const sourceHintId = useId();
  const idLabel = isHistoryId(row.id) ? row.id : t("automation.history.unknown");

  const hasSourcePolicy = isHistoryId(row.sourcePolicyId);
  const hasSourceRun = isHistoryId(row.sourceTaskId) && isHistoryId(row.sourceTaskRunId);
  const hasSourceLinks = hasSourcePolicy || hasSourceRun;

  const hasTargetPolicy = isHistoryId(row.targetPolicyId);
  const hasTargetRun = row.actionType === "trigger_task" && isHistoryId(row.targetTaskId) && isHistoryId(row.targetTaskRunId);
  const hasTargetLinks = hasTargetPolicy || hasTargetRun;

  return (
    <div className="flex flex-col items-start gap-2">
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={copyDisabled || historyCopyLines(row).length === 0}
        aria-label={t("automation.history.copyIdsLabel", { id: idLabel })}
        onClick={() => { onCopy(row); }}
      >
        <Copy className="size-3.5" aria-hidden="true" />
        {t("automation.history.copyIds")}
      </Button>
      {hasSourceLinks && (
        <div className="flex flex-col items-start gap-1">
          {hasSourcePolicy && (
            <Button asChild variant="outline" size="sm">
              <Link to={`/app/policies?policyId=${row.sourcePolicyId}`}>
                {t("automation.history.sourcePolicy")}
              </Link>
            </Button>
          )}
          {hasSourceRun && (
            <>
              <Button asChild variant="outline" size="sm">
                <Link to={`/app/logs?task=${row.sourceTaskId}&run=${row.sourceTaskRunId}`} aria-describedby={sourceHintId}>
                  {t("automation.history.sourceRunLogs")}
                </Link>
              </Button>
              <p id={sourceHintId} className="max-w-56 text-xs text-muted-foreground">
                {t("automation.history.runLogsHint")}
              </p>
            </>
          )}
        </div>
      )}
      {hasTargetLinks && (
        <div className="flex flex-col items-start gap-1">
          {hasTargetPolicy && (
            <Button asChild variant="outline" size="sm">
              <Link to={`/app/policies?policyId=${row.targetPolicyId}`}>
                {t("automation.history.targetPolicy")}
              </Link>
            </Button>
          )}
          {hasTargetRun && (
            <>
              <Button asChild variant="outline" size="sm">
                <Link to={`/app/logs?task=${row.targetTaskId}&run=${row.targetTaskRunId}`} aria-describedby={targetHintId}>
                  {t("automation.history.runLogs")}
                </Link>
              </Button>
              <p id={targetHintId} className="max-w-56 text-xs text-muted-foreground">
                {t("automation.history.runLogsHint")}
              </p>
            </>
          )}
        </div>
      )}
    </div>
  );
}

function HistoryResults({ token, rules, query, onPageChange, onRetry }: Props & {
  query: AutomationRuleLogQuery; onPageChange: (page: number) => void; onRetry: () => void;
}) {
  const { t } = useTranslation();
  const [state, setState] = useState<LoadState>({ status: "loading" });
  const [copyPending, setCopyPending] = useState(false);
  const copyPendingRef = useRef(false);
  const epochRef = useRef(0);
  const mountedRef = useRef(false);
  const sessionGenerationRef = useRef(0);
  const { ruleId, result, page } = query;

  useLayoutEffect(() => {
    // Both passes move the epoch so a StrictMode remount cannot finish a discarded copy.
    mountedRef.current = true;
    epochRef.current += 1;
    sessionGenerationRef.current = getAuthSessionGeneration();
    return () => {
      mountedRef.current = false;
      epochRef.current += 1;
    };
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const valid = () => {
      const identity = getAuthIdentitySnapshot();
      return !controller.signal.aborted && identity.token === token && identity.role === "admin"
        && getAuthSessionGeneration() === generation && !isAuthTransitionActive();
    };
    void createAutomationRulesApi().listLogs(token, { ruleId, result, page, pageSize }, { signal: controller.signal })
      .then((data) => { if (valid()) setState({ status: "ready", data }); })
      .catch(() => { if (valid()) setState({ status: "error" }); });
    return () => controller.abort();
  }, [token, ruleId, result, page]);

  function copyStillValid(epoch: number): boolean {
    const identity = getAuthIdentitySnapshot();
    return mountedRef.current && epochRef.current === epoch
      && identity.token === token
      && identity.role === "admin"
      && getAuthSessionGeneration() === sessionGenerationRef.current
      && !isAuthTransitionActive();
  }

  function releaseCopyPending(epoch: number) {
    if (!mountedRef.current || epochRef.current !== epoch) return;
    copyPendingRef.current = false;
    setCopyPending(false);
  }

  async function copyRow(row: AutomationRuleLog): Promise<void> {
    const epoch = epochRef.current;
    if (copyPendingRef.current || !copyStillValid(epoch)) return;
    const text = historyCopyLines(row).join("\n");
    if (!text) return;
    copyPendingRef.current = true;
    setCopyPending(true);
    try {
      await navigator.clipboard.writeText(text);
      if (copyStillValid(epoch)) toast.success(t("common.copiedToClipboard"));
    } catch {
      if (copyStillValid(epoch)) toast.error(t("common.copyFailed"));
    } finally {
      releaseCopyPending(epoch);
    }
  }

  if (state.status === "loading") return <LoadingState title={t("common.loading")} />;
  if (state.status === "error") return (
    <div className="space-y-3 rounded-lg border border-border p-4">
      <p role="alert">{t("automation.history.loadFailed")}</p>
      <Button variant="outline" onClick={onRetry}>{t("common.retry")}</Button>
    </div>
  );
  const { items, total } = state.data;
  const copyRecord = (row: AutomationRuleLog) => { void copyRow(row); };
  return (
    <Card>
      <CardContent className="space-y-3 p-4">
        {items.length === 0 ? <p role="status" className="py-6 text-center text-muted-foreground">{t("automation.history.empty")}</p> : <>
          <div role="region" aria-label={t("automation.history.table")}
            // Keyboard focus enables native horizontal scrolling, as on the audit tables.
            // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
            tabIndex={0}
            className="hidden overflow-x-auto rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring md:block">
            <table className="w-full min-w-[960px] text-sm">
              <thead><tr className="border-b border-border text-left text-muted-foreground">
                {["time", "rule", "event", "action", "result", "details"].map((column) => <th key={column} scope="col" className="px-3 py-2">{t(`automation.history.${column}`)}</th>)}
              </tr></thead>
              <tbody>{items.map((row) => <tr key={row.id} className="border-b border-border align-top last:border-0">
                <td className="whitespace-nowrap px-3 py-3"><time dateTime={row.createdAt}>{formatTime(row.createdAt)}</time><p className="text-xs text-muted-foreground"><HistoryLogId id={row.id} /></p></td>
                <td className="min-w-[150px] max-w-64 px-3 py-3"><HistoryRule row={row} rules={rules} /></td>
                <td className="px-3 py-3"><HistoryEvent row={row} /></td>
                <td className="px-3 py-3"><HistoryAction row={row} /></td>
                <td className="px-3 py-3"><HistoryOutcome row={row} /></td>
                <td className="px-3 py-3"><HistoryRecordActions row={row} copyDisabled={copyPending} onCopy={copyRecord} /></td>
              </tr>)}</tbody>
            </table>
          </div>
          <ul aria-label={t("automation.history.title")} className="space-y-3 md:hidden">
            {items.map((row) => <li key={row.id} className="space-y-2 rounded-lg border border-border p-3 text-sm">
              <HistoryRule row={row} rules={rules} emphasize />
              <p className="text-xs text-muted-foreground"><time dateTime={row.createdAt}>{formatTime(row.createdAt)}</time>{" · "}<HistoryLogId id={row.id} /></p>
              <HistoryEvent row={row} /><HistoryAction row={row} /><HistoryOutcome row={row} />
              <HistoryRecordActions row={row} copyDisabled={copyPending} onCopy={copyRecord} />
            </li>)}
          </ul>
        </>}
        <Pagination page={state.data.page} pageSize={state.data.pageSize} total={total} onPageChange={onPageChange} />
      </CardContent>
    </Card>
  );
}
