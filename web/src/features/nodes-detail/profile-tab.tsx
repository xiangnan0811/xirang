import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { NodeConnectionEvidenceNote } from "@/components/node-connection-evidence";
import { Button } from "@/components/ui/button";
import { formatTime } from "@/lib/date-utils";
import { formatNodeEndpoint } from "@/lib/node-form";
import {
  describeNodeConnectionEvidence,
  formatNodeConnectionLatency,
  getNodeLastTestStatus,
  getNodeStatusMeta,
} from "@/lib/status";
import type { NodeRecord } from "@/types/domain";

type ProfileTabProps = {
  /** Exact-id record from the page-level `useNodeRecord`; archived nodes included. */
  node: NodeRecord | null;
  isLoading: boolean;
  /** Record request failed for a reason other than 404. */
  loadFailed: boolean;
  onRetry?: () => void;
  /** Where this role can work on the node; omitted for roles that can only read it. */
  manage?: { href: string; canEdit: boolean };
};

function formatRecordedTime(value: string): string {
  if (!value || value === "-") {
    return "-";
  }
  return formatTime(value);
}

export default function ProfileTab({ node, isLoading, loadFailed, onRetry, manage }: ProfileTabProps) {
  const { t } = useTranslation();

  if (isLoading) {
    return <p className="text-sm text-muted-foreground">{t("nodes.nodeDetail.loading")}</p>;
  }
  if (loadFailed) {
    return (
      <div className="flex flex-wrap items-center gap-3">
        <p className="text-sm text-destructive" role="alert">
          {t("nodes.nodeDetail.profileError")}
        </p>
        {onRetry ? <Button size="sm" variant="outline" onClick={onRetry}>{t("common.retry")}</Button> : null}
      </div>
    );
  }
  if (node == null) {
    return <p className="text-sm text-muted-foreground">{t("nodes.nodeDetail.profileNotFound")}</p>;
  }
  const evidence = describeNodeConnectionEvidence(node);

  return (
    <div className="grid grid-cols-1 gap-6 md:grid-cols-2" data-testid="profile-tab">
      {manage ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 text-sm md:col-span-2">
          <Button asChild size="sm" variant="outline">
            <Link to={manage.href}>{t(manage.canEdit ? "nodes.nodeDetail.manageAdmin" : "nodes.nodeDetail.manageOperator")}</Link>
          </Button>
          <span className="text-muted-foreground">{t("nodes.nodeDetail.manageHint")}</span>
        </div>
      ) : null}
      <section className="min-w-0 rounded-md border border-border bg-card p-4 [overflow-wrap:anywhere]">
        <h3 className="text-base font-medium">{t("nodes.nodeDetail.profileBasic")}</h3>
        <dl className="mt-3 grid grid-cols-[120px_1fr] gap-x-3 gap-y-2 text-sm">
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileName")}</dt>
          <dd>{node.name}</dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileAddress")}</dt>
          <dd>{formatNodeEndpoint(node)}</dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileUsername")}</dt>
          <dd>{node.username}</dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileTags")}</dt>
          <dd className="min-w-0 [overflow-wrap:anywhere]">{node.tags.length > 0 ? node.tags.join(", ") : "-"}</dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileBackupDir")}</dt>
          <dd>{node.backupDir || "-"}</dd>
        </dl>
      </section>

      <section className="min-w-0 rounded-md border border-border bg-card p-4 [overflow-wrap:anywhere]">
        <h3 className="text-base font-medium">{t("nodes.nodeDetail.profileTimeMaint")}</h3>
        <dl className="mt-3 grid grid-cols-[140px_1fr] gap-x-3 gap-y-2 text-sm">
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileLastTestResult")}</dt>
          <dd className="min-w-0">
            <span>{getNodeStatusMeta(getNodeLastTestStatus(node)).label}</span>
            <NodeConnectionEvidenceNote evidence={evidence} className="mt-0.5" />
          </dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileLastSeen")}</dt>
          <dd>{formatRecordedTime(evidence.testedAt ?? "")}</dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileLatency")}</dt>
          <dd>{formatNodeConnectionLatency(evidence)}</dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileLastBackup")}</dt>
          <dd>{formatRecordedTime(node.lastBackupAt)}</dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileMaintWindow")}</dt>
          <dd>
            {node.maintenanceStart || node.maintenanceEnd
              ? `${node.maintenanceStart ?? "?"} → ${node.maintenanceEnd ?? "?"}`
              : t("nodes.nodeDetail.profileMaintUnset")}
          </dd>
          <dt className="text-muted-foreground">{t("nodes.nodeDetail.profileArchived")}</dt>
          <dd>{node.archived ? t("nodes.nodeDetail.yes") : t("nodes.nodeDetail.no")}</dd>
        </dl>
      </section>
    </div>
  );
}
