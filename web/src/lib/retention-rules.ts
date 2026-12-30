import type { RetentionPolicyRules } from "@/types/domain";

type Translate = (key: string, options?: Record<string, unknown>) => string;

/**
 * Formats a policy's saved rules according to backend retention semantics (union within one policy:
 * overlaps are not summed; calendar rules keep the latest 1 backup per last K populated UTC periods).
 */
export function formatRetentionRules(
  rules: RetentionPolicyRules,
  t: Translate,
  options?: { includePrefix?: boolean },
): string {
  const parts: string[] = [];
  if (rules.age?.keepDays != null) {
    parts.push(t("retentionRules.age", { days: rules.age.keepDays }));
  }
  if (rules.count?.keepLatest != null) {
    parts.push(t("retentionRules.count", { count: rules.count.keepLatest }));
  }
  if (rules.calendar && rules.calendar.length > 0) {
    for (const rule of rules.calendar) {
      parts.push(t(`retentionRules.calendar.${rule.unit}`, { count: rule.keep }));
    }
  }
  const separator = t("retentionRules.separator");
  const body = parts.length > 0 ? parts.join(separator) : t("retentionRules.none");
  if (!options?.includePrefix) return body;
  return `${t("retentionRules.savedPrefix")}${separator}${body}`;
}
