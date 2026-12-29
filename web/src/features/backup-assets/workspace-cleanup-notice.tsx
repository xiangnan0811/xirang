import { useTranslation } from "react-i18next";

import { InlineAlert } from "@/components/ui/inline-alert";
import type { RecoveryJob } from "@/lib/api/backup-recovery-api";
import { getLocale } from "@/lib/utils";

const prefix = "backupAssets.recovery.job.workspace";

export function WorkspaceCleanupNotice({ cleanup }: { cleanup: RecoveryJob["workspaceCleanup"] }) {
  const { t } = useTranslation();
  if (!cleanup) return null;
  if (cleanup.status !== "retry") {
    return <p className="text-sm text-muted-foreground">{t(`${prefix}.${cleanup.status}`)}</p>;
  }
  return (
    <InlineAlert tone="warning" title={t(`${prefix}.title`)} live={false}>
      <p>{t(`${prefix}.${cleanup.reason}`)}</p>
      <p>{t(`${prefix}.retry`, { time: new Date(cleanup.retryAt).toLocaleString(getLocale()) })}</p>
    </InlineAlert>
  );
}
