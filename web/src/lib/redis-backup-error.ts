import type { TFunction } from "i18next";

// Task errors may predate Redis diagnostics. Keep unrelated server evidence intact.
export function redisBackupError(message: string | undefined, t: TFunction): string | undefined {
  if (message?.startsWith("[XR-REDIS-001] ")) return t("tasks.redisBackupDenied");
  if (message?.startsWith("[XR-REDIS-002] ")) return t("tasks.redisBackupSaveFailed");
  if (message?.startsWith("[XR-REDIS-003] ")) return t("tasks.redisBackupUnknown");
  return message;
}
