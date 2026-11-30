import { ExternalLink } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Link, useInRouterContext } from "react-router-dom";

import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

import { backupAssetsTaskContextHref } from "./backup-assets-route-state";

export interface BackupAssetsTaskContextLinkProps {
  taskId: number;
  className?: string;
}

export function BackupAssetsTaskContextLink({ taskId, className }: BackupAssetsTaskContextLinkProps) {
  const { t } = useTranslation();
  const inRouter = useInRouterContext();
  const label = t("backupAssets.actions.openTaskContext");
  const href = backupAssetsTaskContextHref(taskId);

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
