import { useTranslation } from "react-i18next";

import { InlineAlert } from "@/components/ui/inline-alert";
import type { RecoveryJob } from "@/lib/api/backup-recovery-api";
import { formatTime } from "@/lib/date-utils";

const prefix = "backupAssets.recovery.job.workspace";

export function WorkspaceCleanupNotice({ cleanup }: { cleanup: RecoveryJob["workspaceCleanup"] }) {
  const { t } = useTranslation();
  if (!cleanup) return null;
  if (cleanup.status === "stopped") {
    return (
      <InlineAlert tone="warning" title={t(`${prefix}.title`)} live={false}>
        <p>{t("backupAssets.guided.progress.workspaceStopped")}</p>
      </InlineAlert>
    );
  }
  if (cleanup.status !== "retry") {
    return <p className="text-sm text-muted-foreground">{t(`${prefix}.${cleanup.status}`)}</p>;
  }
  return (
    <InlineAlert tone="warning" title={t(`${prefix}.title`)} live={false}>
      <p>{t(`${prefix}.${cleanup.reason}`)}</p>
      <p>{t(`${prefix}.retry`, { time: formatTime(cleanup.retryAt) })}</p>
    </InlineAlert>
  );
}
