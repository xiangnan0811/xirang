import { formatTime, formatUtcOffset } from "@/lib/date-utils";

/** Backup and file times in the reader's own zone, always naming that zone's offset at that moment. */
export function formatBackupTime(value: string | null): string {
  const text = formatTime(value);
  const date = new Date(value ?? NaN);
  return Number.isNaN(date.getTime()) ? text : `${text} ${formatUtcOffset(date)}`;
}
