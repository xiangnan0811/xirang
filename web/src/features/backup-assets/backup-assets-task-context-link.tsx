import { ExternalLink } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Link, useInRouterContext } from "react-router-dom";

import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

import { backupAssetsRecoveryPointHref, backupAssetsTaskContextHref } from "./backup-assets-route-state";

export interface BackupAssetsTaskContextLinkProps {
  taskId: number;
  recoveryPointId?: string;
  className?: string;
}

export function BackupAssetsTaskContextLink({ taskId, recoveryPointId, className }: BackupAssetsTaskContextLinkProps) {
  const { t } = useTranslation();
  const inRouter = useInRouterContext();
  const label = t(recoveryPointId ? "taskRunDetail.viewRunBackup" : "backupAssets.actions.openTaskContext");
  const href = recoveryPointId
    ? backupAssetsRecoveryPointHref(taskId, recoveryPointId)
    : backupAssetsTaskContextHref(taskId);

  return (
    <Button asChild variant="ghost" size="sm" className={cn("shrink-0", className)}>
      {inRouter ? (
        <Link to={href} aria-label={label}>
          <ExternalLink className="size-3.5" aria-hidden />
          {label}
        </Link>
      ) : (
        <a href={href} aria-label={label}>
          <ExternalLink className="size-3.5" aria-hidden />
          {label}
        </a>
      )}
    </Button>
  );
}
