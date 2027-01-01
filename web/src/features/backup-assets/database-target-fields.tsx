import { useId } from "react";
import { useTranslation } from "react-i18next";

import { Input } from "@/components/ui/input";
import type { RecoveryDatabaseTarget } from "@/lib/api/backup-recovery-api";
import { guidedAbsoluteDestinationProblem } from "@/lib/api/guided-destination";

import type { RecoveryTargetNode } from "./use-recovery-target-options";

const SELECT_CLASS =
  "h-11 w-full min-w-0 rounded-md border border-input bg-background px-2 text-sm disabled:cursor-not-allowed disabled:opacity-70 sm:h-9";

export interface DatabaseTargetFieldsProps {
  value: RecoveryDatabaseTarget | undefined;
  onChange: (value: RecoveryDatabaseTarget | undefined) => void;
  applicationNodeId: number | null;
  nodes: readonly RecoveryTargetNode[];
  disabled: boolean;
  name: string;
}

/**
 * Inline toggle and fields for placing PostgreSQL on a different node than the application.
 * Held in memory only: never written to URLs, browser storage, or logs.
 */
export function DatabaseTargetFields({
  value,
  onChange,
  applicationNodeId,
  nodes,
  disabled,
  name,
}: DatabaseTargetFieldsProps) {
  const { t } = useTranslation();
  const baseId = useId();
  const toggleId = `${baseId}-toggle`;
  const panelId = `${baseId}-panel`;
  const nodeSelectId = `${baseId}-node`;
  const nodeErrorId = `${baseId}-node-error`;
  const pathId = `${baseId}-path`;
  const pathErrorId = `${baseId}-path-error`;
  const pathHintId = `${baseId}-path-hint`;

  const enabled = value !== undefined;
  const candidates = nodes.filter((node) => node.id !== applicationNodeId);
  const sameNodeSelected = enabled && value.targetNodeId > 0 && value.targetNodeId === applicationNodeId;
  const selectedNodeValue = enabled && value.targetNodeId > 0 && candidates.some((node) => node.id === value.targetNodeId)
    ? String(value.targetNodeId)
    : "";
  const pathIssue = enabled ? guidedAbsoluteDestinationProblem(value.absoluteDestination) : null;
  const pathIssueShown = pathIssue !== null && pathIssue !== "empty";

  return (
    <div className="grid min-w-0 gap-3 border-t border-border/70 pt-3">
      <label
        htmlFor={toggleId}
        className="flex min-h-11 cursor-pointer items-center gap-2.5 text-sm font-medium has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-70 sm:min-h-9"
      >
        <input
          id={toggleId}
          type="checkbox"
          name={name}
          data-database-target-toggle=""
          checked={enabled}
          disabled={disabled}
          aria-expanded={enabled}
          aria-controls={enabled ? panelId : undefined}
          onChange={(event) => {
            onChange(event.target.checked ? { targetNodeId: 0, absoluteDestination: "" } : undefined);
          }}
          className="size-4 shrink-0 accent-primary"
        />
        <span className="min-w-0">{t("backupAssets.guided.split.toggle")}</span>
      </label>

      {enabled ? (
        <div id={panelId} className="database-target-panel grid min-w-0 gap-3">
          <div className="grid min-w-0 gap-1">
            <label htmlFor={nodeSelectId} className="text-xs font-medium">
              {t("backupAssets.guided.split.databaseNode")}
            </label>
            <select
              id={nodeSelectId}
              data-database-target-node=""
              value={selectedNodeValue}
              disabled={disabled || candidates.length === 0}
              aria-invalid={sameNodeSelected}
              aria-describedby={sameNodeSelected ? nodeErrorId : undefined}
              onChange={(event) => {
                onChange({
                  ...value,
                  targetNodeId: event.target.value === "" ? 0 : Number(event.target.value),
                });
              }}
              className={SELECT_CLASS}
            >
              <option value="" disabled>
                {t("backupAssets.guided.split.databaseNodePlaceholder")}
              </option>
              {candidates.map((node) => (
                <option key={node.id} value={String(node.id)}>
                  {node.name}
                </option>
              ))}
            </select>
            {sameNodeSelected ? (
              <p id={nodeErrorId} className="text-xs text-[hsl(var(--destructive-text))]">
                {t("backupAssets.guided.split.sameNodeError")}
              </p>
            ) : candidates.length === 0 ? (
              <p className="text-xs text-muted-foreground">{t("backupAssets.guided.split.noOtherNode")}</p>
            ) : null}
          </div>

          <div className="grid min-w-0 gap-1">
            <label htmlFor={pathId} className="text-xs font-medium">
              {t("backupAssets.guided.split.databasePath")}
            </label>
            <Input
              id={pathId}
              value={value.absoluteDestination}
              disabled={disabled}
              placeholder={t("backupAssets.guided.split.databasePathPlaceholder")}
              spellCheck={false}
              autoCapitalize="off"
              autoComplete="off"
              className="min-h-11 font-mono sm:min-h-9"
              aria-invalid={pathIssueShown}
              aria-describedby={pathIssueShown ? `${pathErrorId} ${pathHintId}` : pathHintId}
              onChange={(event) => {
                onChange({
                  ...value,
                  absoluteDestination: event.target.value,
                });
              }}
            />
            {pathIssueShown ? (
              <p id={pathErrorId} className="text-xs text-[hsl(var(--destructive-text))]">
                {t(`backupAssets.guided.form.pathIssue.${pathIssue}`)}
              </p>
            ) : null}
            <p id={pathHintId} className="text-xs text-muted-foreground">
              {t("backupAssets.guided.split.databasePathHint")}
            </p>
          </div>

          <div className="grid min-w-0 gap-1 text-xs text-muted-foreground">
            <p>{t("backupAssets.guided.split.orderHint")}</p>
            <p>{t("backupAssets.guided.split.networkHint")}</p>
            <details>
              <summary className="cursor-pointer py-2 font-medium text-foreground">{t("backupAssets.guided.split.networkRequirementsTitle")}</summary>
              <p>{t("backupAssets.guided.split.networkRequirementsBody")}</p>
            </details>
          </div>
        </div>
      ) : null}
    </div>
  );
}

export interface DatabaseTargetSummaryProps {
  target: RecoveryDatabaseTarget;
  nodes: readonly RecoveryTargetNode[];
  checked: boolean;
}

/**
 * Compact summary of the selected PostgreSQL target machine, absolute path, check state, and fixed sequence.
 */
export function DatabaseTargetSummary({ target, nodes, checked }: DatabaseTargetSummaryProps) {
  const { t } = useTranslation();
  const nodeName = nodes.find((node) => node.id === target.targetNodeId)?.name
    ?? t("backupAssets.guided.split.summaryNodeFallback", { id: target.targetNodeId });
  const destination = target.absoluteDestination !== ""
    ? target.absoluteDestination
    : t("backupAssets.guided.split.summaryPathPending");

  return (
    <dl className="grid min-w-0 gap-2">
      <div className="grid min-w-0 gap-0.5 sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-3">
        <dt className="text-xs text-muted-foreground">{t("backupAssets.guided.split.summaryDatabase")}</dt>
        <dd className="min-w-0 break-all font-mono text-sm">
          {`${nodeName} · ${destination}`}
        </dd>
      </div>
      <div className="grid min-w-0 gap-0.5 sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-3">
        <dt className="text-xs text-muted-foreground">{t("backupAssets.guided.split.summaryCheck")}</dt>
        <dd className="min-w-0 break-words text-sm">
          {t(checked ? "backupAssets.guided.split.summaryCheckPassed" : "backupAssets.guided.split.summaryCheckPending")}
          <span className="mt-0.5 block text-xs text-muted-foreground">
            {t("backupAssets.guided.split.summaryNetworkNote")}
          </span>
        </dd>
      </div>
      <div className="grid min-w-0 gap-0.5 sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-3">
        <dt className="text-xs text-muted-foreground">{t("backupAssets.guided.split.summaryOrder")}</dt>
        <dd className="min-w-0 break-words text-sm">{t("backupAssets.guided.split.summaryOrderValue")}</dd>
      </div>
    </dl>
  );
}
