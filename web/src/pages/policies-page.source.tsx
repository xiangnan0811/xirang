import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { policyRelatedTasksHref } from "@/lib/policy-related-tasks";
import type { PolicyRecord } from "@/types/domain";

type PolicySourceProps = {
  policy: PolicyRecord;
  /** Text shown when the policy copies files from a source path. */
  pathText: string;
};

export function PolicySource({ policy, pathText }: PolicySourceProps) {
  const { t } = useTranslation();

  return (
    <div className="min-w-0 space-y-1">
      <p className="break-all">
        {policy.backupScope === "database_only" ? t("policies.sourceDatabaseOnly") : pathText}
      </p>
      {policy.backupScope === "database_and_files" ? (
        <p className="text-xs">{t("policies.sourceDatabaseAndFiles")}</p>
      ) : null}
      {policy.legacyExportSource ? (
        <p className="text-xs text-[hsl(var(--warning-text))]">
          {t("policies.legacySource")}{" "}
          <Link
            to={policyRelatedTasksHref(policy.id)}
            aria-label={`${t("policies.legacySourceAction")} ${policy.name}`}
            className="font-medium text-primary underline underline-offset-2"
          >
            {t("policies.legacySourceAction")}
          </Link>
        </p>
      ) : null}
    </div>
  );
}
