import { mapBackupGaReadiness, type BackupGaReadiness } from "@/lib/api/backup-ga-api";

import { rawBackupGaReadiness } from "./mocks/backup-ga-readiness";

/** The shared wire payload as the client reads it. */
export function backupGaReadiness(overrides: Record<string, unknown> = {}): BackupGaReadiness {
  return mapBackupGaReadiness(rawBackupGaReadiness(overrides));
}
