import type { TFunction } from "i18next";
import type { AutomationRule } from "@/types/domain";

/** Fields the server puts in each event. Filters and {{.field}} templates can only use these. */
export const EVENT_FIELDS: Record<string, readonly string[]> = {
  anomaly_detected: ["detector", "metric", "severity", "node_id"],
  backup_failed: ["policy_id", "node_id", "task_id", "task_run_id", "executor_type", "status"],
  backup_succeeded: ["policy_id", "node_id", "task_id", "task_run_id", "executor_type", "status"],
  drill_failed: ["policy_id", "task_run_id"],
};

/** The one parameter each action reads; the server ignores any other. */
export const ACTION_PARAMETER: Record<string, string> = {
  pause_policy: "policy_id",
  disable_policy: "policy_id",
  trigger_task: "task_id",
  send_notification: "message",
};

export type RuleDefinition = Pick<
  AutomationRule,
  "eventType" | "eventFilter" | "eventFilterRaw" | "actionType" | "actionConfig" | "actionConfigRaw"
>;

/** Display names by id. Missing names fall back to the id alone. */
export type TargetNames = { policies: ReadonlyMap<number, string>; tasks: ReadonlyMap<number, string> };

export type RuleDescription = {
  /** Which events reach the action. */
  scope: string;
  /** What the action does, and to what. */
  outcome: string;
  /** Reasons the rule will not trigger, its action will fail, or its scope cannot be confirmed. */
  warnings: string[];
};

function withName(id: number, names: ReadonlyMap<number, string>): string {
  const name = names.get(id)?.trim();
  return name ? `#${id} (${name})` : `#${id}`;
}

/** Mirrors the server's dispatcher: every condition must match, and an action resolves its
 * target from a fixed id or from the triggering event's own fields. */
export function describeRule(rule: RuleDefinition, t: TFunction, names: TargetNames): RuleDescription {
  const warnings: string[] = [];
  const event = t(`automation.eventTypes.${rule.eventType}`, { defaultValue: rule.eventType });
  const fields = EVENT_FIELDS[rule.eventType];
  const conditions = Object.entries(rule.eventFilter);

  let scope: string;
  if (rule.eventFilterRaw !== undefined) {
    scope = t("automation.effect.scopeUnreadable");
    // Not "never triggers": the server still accepts some of these, such as repeated fields.
    warnings.push(t("automation.effect.scopeUnconfirmed"));
  } else if (conditions.length === 0) {
    scope = t("automation.effect.scopeAll", { event });
  } else {
    scope = t("automation.effect.scopeMatching", {
      event,
      conditions: conditions.map(([key, value]) => {
        const label = t(`automation.filterFields.${key}`, { defaultValue: key });
        const named = key === "policy_id" ? names.policies : key === "task_id" ? names.tasks : null;
        return `${label} = ${named && /^[1-9]\d*$/.test(value) ? withName(Number(value), named) : value}`;
      }).join(t("automation.effect.and")),
    });
    for (const [key] of conditions) {
      if (fields && !fields.includes(key)) warnings.push(t("automation.effect.unknownFilterField", { field: key, event }));
    }
  }

  if (rule.actionConfigRaw !== undefined) {
    return { scope, outcome: t("automation.effect.configUnreadable"), warnings };
  }
  if (rule.actionType === "send_notification") {
    return { scope, outcome: t("automation.effect.notificationRecorded"), warnings };
  }
  const parameter = ACTION_PARAMETER[rule.actionType];
  if (!parameter) return { scope, outcome: rule.actionType, warnings };

  const value = rule.actionConfig[parameter] ?? "";
  const templates = Array.from(value.matchAll(/\{\{\.(\w+)\}\}/g), match => match[1]);
  const consequence = t(`automation.effect.actions.${rule.actionType}`);
  if (templates.length > 0) {
    const missing = templates.find(field => fields && !fields.includes(field));
    if (missing) warnings.push(t("automation.effect.unknownTemplateField", { field: missing, event }));
    const target = t("automation.effect.eventTarget", { fields: templates.join(", ") });
    return {
      scope,
      outcome: `${consequence}${t("automation.effect.target", { target })} ${t("automation.effect.manyTargets")}`,
      warnings,
    };
  }
  if (!/^\d+$/.test(value) || !Number.isSafeInteger(Number(value)) || Number(value) === 0) {
    warnings.push(t("automation.effect.missingTarget", { field: t(`automation.configFields.${parameter}`) }));
    return { scope, outcome: consequence, warnings };
  }
  const id = Number(value);
  const isPolicy = parameter === "policy_id";
  const target = t(isPolicy ? "automation.effect.fixedPolicy" : "automation.effect.fixedTask", {
    target: withName(id, isPolicy ? names.policies : names.tasks),
  });
  // Only a condition on the source policy keeps other policies' events away from a fixed target.
  const source = rule.eventFilterRaw === undefined ? rule.eventFilter.policy_id : undefined;
  const crossPolicy = isPolicy ? source !== String(id) : source === undefined;
  return {
    scope,
    outcome: `${consequence}${t("automation.effect.target", { target })}${crossPolicy ? ` ${t("automation.effect.crossPolicy")}` : ""}`,
    warnings,
  };
}
