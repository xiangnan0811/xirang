import { useTranslation } from "react-i18next";
import { Copy, ShieldCheck, Trash2, Wrench } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import { cronToNatural, describeCron } from "@/lib/cron-utils";
import { PolicySource } from "@/pages/policies-page.source";
import type { NodeRecord, PolicyRecord } from "@/types/domain";

function policyCronDescription(policy: Pick<PolicyRecord, "cron" | "naturalLanguage">): string | null {
  const cron = policy.cron.trim();
  const raw = policy.naturalLanguage?.trim() ?? "";
  if (raw && (!cron || !raw.includes(cron))) return raw;
  return cron && describeCron(cron) !== null ? cronToNatural(cron) : null;
}

function formatDuration(ms: number): string {
  if (ms <= 0) return "-";
  if (ms < 1000) return `${ms}ms`;
  const seconds = Math.floor(ms / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  const remainSec = seconds % 60;
  if (minutes < 60) return `${minutes}m${remainSec}s`;
  const hours = Math.floor(minutes / 60);
  const remainMin = minutes % 60;
  return `${hours}h${remainMin}m`;
}

function drillTone(status?: string): "success" | "destructive" | "warning" | "neutral" {
  if (status === "success") return "success";
  if (status === "failed") return "destructive";
  if (status === "running" || status === "pending") return "warning";
  return "neutral";
}

export type PolicyCardProps = {
  policy: PolicyRecord;
  nodes: NodeRecord[];
  canManagePolicies: boolean;
  selected: boolean;
  headingLevel?: "h2" | "h3";
  onToggleSelect: (id: number, checked: boolean) => void;
  onEdit: (policy: PolicyRecord, opener?: EventTarget | null) => void;
  onDelete: (policy: PolicyRecord) => void;
  onToggle: (policy: PolicyRecord) => void;
  onCloneFromTemplate: (policy: PolicyRecord) => void;
};

export function PolicyCard({
  policy,
  nodes,
  canManagePolicies,
  selected,
  headingLevel = "h2",
  onToggleSelect,
  onEdit,
  onDelete,
  onToggle,
  onCloneFromTemplate,
}: PolicyCardProps) {
  const { t } = useTranslation();
  const cronDescription = policyCronDescription(policy);
  const Heading = headingLevel;

  return (
    <div className="rounded-lg border border-border bg-card shadow-sm hover:shadow-md transition-shadow p-4 flex flex-col">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          {canManagePolicies ? (
            <input
              type="checkbox"
              className="size-4 accent-primary rounded-sm"
              checked={selected}
              onChange={(e) => onToggleSelect(policy.id, e.target.checked)}
              aria-label={t('policies.selectAriaLabel', { name: policy.name })}
            />
          ) : null}
          <div>
            <Heading className="font-medium">{policy.name}</Heading>
            {cronDescription ? (
              <p className="text-xs text-muted-foreground">{cronDescription}</p>
            ) : null}
          </div>
        </div>
        <div className="flex items-center gap-1.5">
          {policy.isTemplate && <Badge tone="neutral">{t('policies.template')}</Badge>}
          <Badge tone={policy.enabled ? "success" : "neutral"}>
            {policy.enabled ? t('common.enabled') : t('common.disabled')}
          </Badge>
        </div>
      </div>

      <div className="mt-3 grid gap-2 text-sm text-muted-foreground flex-1">
        <PolicySource policy={policy} pathText={t('policies.sourcePath', { path: policy.sourcePath })} />
        <p className="break-all">{t('policies.targetPath', { path: policy.targetPath })}</p>
      </div>

      <div className="mt-3 flex flex-wrap gap-2">
        <Badge tone="neutral">Cron: {policy.cron}</Badge>
        <Badge tone="neutral">{t('policies.failureThreshold', { value: policy.criticalThreshold })}</Badge>
        <Badge tone="neutral">{t('policies.nodeCount', { selected: policy.nodeIds?.length ?? 0, total: nodes?.length ?? 0 })}</Badge>
      </div>

      <div className="mt-3 rounded-md border border-border/70 bg-secondary/40 p-3 text-xs">
        <div className="flex items-center justify-between gap-2">
          <span className="font-medium text-foreground">{t('policies.columnLatestDrill')}</span>
          {policy.latestDrill ? (
            <Badge tone={drillTone(policy.latestDrill.status)}>
              <ShieldCheck className="size-3" aria-hidden="true" />
              {t(`policies.drillStatus.${policy.latestDrill.status}`)}
            </Badge>
          ) : (
            <Badge tone="neutral">{t('policies.latestDrillNever')}</Badge>
          )}
        </div>
        {policy.latestDrill ? (
          <div className="mt-2 space-y-1 text-muted-foreground">
            <p>{t('policies.latestDrillTime', { time: policy.latestDrill.finishedAt || policy.latestDrill.startedAt || '-' })}</p>
            <p>{t('policies.latestDrillDuration', { duration: formatDuration(policy.latestDrill.durationMs) })}</p>
            {policy.latestDrill.failedStep ? (
              <p className="text-destructive">
                {t('policies.latestDrillFailedStep', { step: t(`policies.drillFailedStep.${policy.latestDrill.failedStep}`, { defaultValue: policy.latestDrill.failedStep }) })}
              </p>
            ) : null}
          </div>
        ) : null}
      </div>

      {canManagePolicies ? (
        <div className="mt-4 flex flex-wrap items-center justify-between gap-2 border-t border-border pt-3">
          <Switch
            checked={policy.enabled}
            aria-label={t('policies.toggleAriaLabel', { action: policy.enabled ? t('common.disable') : t('common.enable'), name: policy.name })}
            onCheckedChange={() => void onToggle(policy)}
          />
          <div className="flex items-center gap-1">
            {policy.isTemplate && (
              <Button
                variant="ghost"
                size="icon"
                className="size-8 text-muted-foreground hover:bg-accent hover:text-foreground"
                onClick={() => void onCloneFromTemplate(policy)}
                aria-label={t('policies.cloneAriaLabel', { name: policy.name })}
              >
                <Copy className="size-4" aria-hidden="true" />
              </Button>
            )}
            <Button
              variant="ghost"
              size="icon"
              className="size-8 text-muted-foreground hover:bg-accent hover:text-foreground"
              onClick={(event) => onEdit(policy, event.currentTarget)}
              aria-label={t('policies.editAriaLabel')}
            >
              <Wrench className="size-4" aria-hidden="true" />
            </Button>
            <Button
              variant="ghost"
              size="icon"
              className="size-8 text-destructive/80 hover:bg-destructive/10 hover:text-destructive"
              aria-label={t('policies.deleteAriaLabel', { name: policy.name })}
              onClick={() => void onDelete(policy)}
            >
              <Trash2 className="size-4" aria-hidden="true" />
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}
