import { useTranslation } from "react-i18next";
import { Link, useSearchParams } from "react-router-dom";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DataSurface, DataSurfaceHeader } from "@/components/ui/data-surface";
import { useSharedContext } from "@/context/shared-context.hooks";
import { BACKUP_ASSETS_STATUS_HREF, backupAssetsTasksHref, indexBackupAssetsTaskIssues } from "@/features/backup-assets/backup-assets-status-model";
import { useBackupAssetsStatus } from "@/features/backup-assets/use-backup-assets-status";
import type { BackupGaReadiness } from "@/lib/api/backup-ga-api";
import { formatTime } from "@/lib/date-utils";
import type { HealthImpact, HealthIncidentTimelineData } from "@/types/domain";

const linkStyle = "font-medium text-primary hover:underline focus-visible:ring-2 focus-visible:ring-ring";

function TaskScope({ ids }: { ids: number[] }) {
  const { t } = useTranslation();
  if (!ids.length) return null;
  return <Link className={linkStyle} to={backupAssetsTasksHref(ids)}>{t("overview.impact.tasks", { count: ids.length })}</Link>;
}

function ResourceImpact({ impact, focused }: { impact: HealthImpact; focused: boolean }) {
  const { t } = useTranslation();
  const { setGlobalSearch } = useSharedContext();
  const ids = impact.nodes.flatMap((node) => node.taskIds);
  return (
    <article className="space-y-2 px-4 py-3 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <Badge tone="warning">{t(`overview.impact.${impact.code}`)}</Badge>
        {impact.code !== "connection_failed" && (
          !focused ? <Link className={`${linkStyle} break-all`} to={`/app/overview?sshKeyId=${impact.keyId}`}>SSH #{impact.keyId} · {impact.keyName}</Link> : <>
          <strong className="break-all">SSH #{impact.keyId} · {impact.keyName}</strong>
          <Link to="/app/ssh-keys" className={linkStyle} onClick={(event) => {
            if (event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
              setGlobalSearch(impact.keyName);
            }
          }}>{t("overview.impact.searchKey")}</Link>
          <span className="text-muted-foreground">{t("overview.impact.savedFilters")}</span>
          </>
        )}
        <span>{t("overview.impact.nodes", { count: impact.nodes.length })}</span>
        <TaskScope ids={ids} />
      </div>
      <div className="flex flex-wrap gap-x-4 gap-y-1">
        {impact.nodes.map((node) => (
          <span key={node.id} className="min-w-0 break-all">
            <Link className={linkStyle} to={`/app/nodes/${node.id}`}>{node.name || `#${node.id}`}</Link>
            {node.testedAt && <span className="text-muted-foreground"> · {t("overview.impact.tested", { time: formatTime(node.testedAt) })}</span>}
          </span>
        ))}
      </div>
      <p className="leading-relaxed text-muted-foreground">{t(impact.code === "connection_failed" ? "overview.impact.connectionHelp" : "overview.impact.keyHelp")}</p>
    </article>
  );
}

// One task can have several issue codes. Keep the exact combination so an unlinked
// task alone is never described as blocked, and each task has one destination.
function backupScopes(value: BackupGaReadiness | null) {
  const scopes = new Map<string, { ids: number[]; codes: string[] }>();
  for (const [id, issues] of indexBackupAssetsTaskIssues(value)) {
    const codes = issues.filter((code) => code === "backup_blocked" || code === "legacy_backup_at_risk" || code === "repository_mismatch" || code === "unlinked");
    if (!codes.length) continue;
    const key = codes.join("/");
    const scope = scopes.get(key);
    if (scope) scope.ids.push(id);
    else scopes.set(key, { ids: [id], codes });
  }
  return scopes;
}

interface OverviewImpactsProps {
  adminToken: string | null;
  timeline: HealthIncidentTimelineData | null;
  loading: boolean;
  onRefresh: () => void;
}

export function OverviewImpacts({ adminToken, timeline, loading, onRefresh }: OverviewImpactsProps) {
  const { t } = useTranslation();
  const assets = useBackupAssetsStatus(adminToken);
  const [params] = useSearchParams();
  const keyId = params.get("sshKeyId");
  const allImpacts = timeline?.impacts ?? [];
  const impacts = keyId === null ? allImpacts : allImpacts.filter((impact) => impact.code !== "connection_failed" && String(impact.keyId) === keyId);
  const value = assets.failed ? null : assets.value;
  const scopes = backupScopes(value);
  const serviceIssues = value?.issues.filter(({ code }) => code === "configuration_invalid" || code === "keys_unavailable" || code === "inventory_failed" || code === "activation_failed");
  const showBackup = assets.failed || value?.state === "checking" || value?.retrying || serviceIssues?.length || scopes.size > 0 || (assets.loading && !value);
  if (!impacts.length && !showBackup && !timeline?.impactsTruncated && keyId === null) {
    return loading && !timeline ? <p role="status" className="text-xs text-muted-foreground">{t("overview.impact.loading")}</p> : null;
  }
  return (
    <DataSurface>
      <DataSurfaceHeader title={t("overview.impact.title")} actions={
        <>
        {keyId !== null && <Link className={`${linkStyle} text-xs`} to="/app/overview">{t("overview.impact.allResources")}</Link>}
        <Button variant="outline" size="sm" disabled={loading && (!adminToken || assets.loading)} onClick={() => {
          if (!loading) onRefresh();
          if (adminToken && !assets.loading) assets.refresh();
        }}>{t("overview.impact.refresh")}</Button>
        </>
      } />
      <div className="divide-y divide-border">
        {showBackup && (
          <div className="space-y-2 px-4 py-3 text-xs">
            <div className="flex flex-wrap items-center gap-2">
              <Link className={linkStyle} to={BACKUP_ASSETS_STATUS_HREF}>{t("backupAssets.service.title")}</Link>
              {value?.lastCheckedAt && <span className="text-muted-foreground">{t("backupAssets.service.lastChecked", { time: formatTime(value.lastCheckedAt) })}</span>}
              {assets.loading && <span role="status">{t(value ? "overview.impact.previous" : "backupAssets.service.loading")}</span>}
            </div>
            {assets.failed && <p role="alert">{t("overview.impact.backupError")}</p>}
            {value?.state === "checking" ? <p role="status">{t("overview.impact.wait")}</p> : value?.retrying && <p role="status">{t("overview.impact.serviceRetry")}</p>}
            {serviceIssues?.map(({ code }) => (
              <p key={code} className="leading-relaxed"><strong>{t(`backupAssets.service.issue.${code}.title`)}</strong> {t(`backupAssets.service.issue.${code}.description`)}</p>
            ))}
            {Array.from(scopes, ([key, { ids, codes }]) => (
              <div key={key} className="space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  {codes.map((code) => <Badge key={code} tone={code === "unlinked" ? "neutral" : "warning"}>{t(`backupAssets.service.issue.${code}.title`)}</Badge>)}
                  <TaskScope ids={ids} />
                </div>
                <p className="leading-relaxed text-muted-foreground">{t(codes.includes("repository_mismatch") ? "overview.impact.mismatch" : codes.length === 1 && codes[0] === "unlinked" ? "overview.impact.browse" : "overview.impact.risk")}</p>
              </div>
            ))}
          </div>
        )}
        {(impacts.length > 0 || timeline?.impactsTruncated || keyId !== null) && (
          <div>
            <p className="px-4 pt-3 text-xs text-muted-foreground">
              {loading && timeline && <span role="status">{t("overview.impact.previous")} </span>}
              {timeline?.generatedAt && t("overview.impact.asOf", { time: formatTime(timeline.generatedAt) })} {t("overview.impact.associations")}
              {timeline?.impactsTruncated && <strong> {t("overview.impact.partial")}</strong>}
            </p>
            <div className="divide-y divide-border">
              {keyId !== null && !impacts.length && <p className="px-4 py-3 text-sm">{t(loading ? "overview.impact.loading" : timeline ? "overview.impact.keyUnknown" : "overview.impact.timelineError")}</p>}
              {impacts.map((impact) => <ResourceImpact key={impact.code === "connection_failed" ? `node-${impact.nodes[0].id}` : `key-${impact.keyId}`} impact={impact} focused={keyId !== null} />)}
            </div>
          </div>
        )}
      </div>
    </DataSurface>
  );
}
