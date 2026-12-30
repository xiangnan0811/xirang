import { Download } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { HorizontalScrollRegion } from "@/components/ui/horizontal-scroll-region";
import { usePhoneLayout } from "@/hooks/use-phone-layout";
import { formatTime } from "@/lib/api/core";
import type { BackupEntry } from "@/lib/api/system-api";
import { formatBytes } from "@/lib/utils";

// Must match the panel's focus-return lookup: `${source}:${filename}`.
function backupDownloadKey(entry: Pick<BackupEntry, "source" | "filename">): string {
  return `${entry.source}:${entry.filename}`;
}

export function BackupTable({
  entries,
  downloadDisabled,
  onDownload,
  label,
}: {
  entries: BackupEntry[];
  downloadDisabled: boolean;
  onDownload: (entry: BackupEntry) => void;
  label?: string;
}) {
  const { t } = useTranslation();
  // One layout at a time, so each backup has a single download button for the dialog to give focus back to.
  const isPhone = usePhoneLayout();

  if (isPhone) {
    return (
      <ul aria-label={label ?? t("selfBackup.title")} className="space-y-2.5">
        {entries.map((entry) => {
          const key = backupDownloadKey(entry);
          return (
            <li
              key={key}
              data-backup-row={entry.filename}
              className="space-y-2.5 rounded-md border border-border/60 bg-background p-3 text-xs"
            >
              <p className="font-mono text-foreground [overflow-wrap:anywhere]">{entry.filename}</p>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground tabular-nums">
                <span>{formatTime(entry.createdAt)}</span>
                <span>{formatBytes(entry.size)}</span>
              </div>
              {entry.downloadable ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-11 w-full"
                  data-backup-download-key={key}
                  aria-label={t("selfBackup.download.rowAction", { filename: entry.filename })}
                  disabled={downloadDisabled}
                  onClick={() => onDownload(entry)}
                >
                  <Download className="mr-1.5 size-4" aria-hidden="true" />
                  {t("selfBackup.download.action")}
                </Button>
              ) : (
                <p className="rounded-md border border-border/50 bg-muted/30 px-3 py-2 text-xs leading-snug text-muted-foreground">
                  {/* A non-downloadable row without a recognised reason reads as unsafe, never as available. */}
                  {t(`selfBackup.download.unavailable.${entry.unavailableReason || "unsafe"}`)}
                </p>
              )}
              <details className="text-muted-foreground">
                <summary className="cursor-pointer select-none rounded-sm py-3.5 font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
                  {t("selfBackup.checksumDetails")}
                  <span className="sr-only"> {entry.filename}</span>
                </summary>
                <p className="break-all pb-1 font-mono text-foreground">{entry.sha256 || "-"}</p>
              </details>
            </li>
          );
        })}
      </ul>
    );
  }

  return (
    <HorizontalScrollRegion
      role="group"
      aria-label={label ?? t("selfBackup.title")}
      frameClassName="overflow-hidden rounded-md"
      className="rounded-md"
    >
      <table className="w-full min-w-[640px] text-left text-xs">
        <thead className="border-b border-border/50 text-muted-foreground">
          <tr>
            <th scope="col" className="min-w-[14rem] pb-1.5 pr-4 font-medium whitespace-nowrap">{t("selfBackup.colFilename")}</th>
            <th scope="col" className="pb-1.5 pr-4 font-medium whitespace-nowrap">{t("selfBackup.colSize")}</th>
            <th scope="col" className="pb-1.5 pr-4 font-medium whitespace-nowrap">{t("selfBackup.colCreatedAt")}</th>
            <th scope="col" className="pb-1.5 pr-4 font-medium whitespace-nowrap">{t("selfBackup.colSha256")}</th>
            <th scope="col" className="pb-1.5 font-medium text-right whitespace-nowrap">{t("selfBackup.colDownload")}</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-border/30">
          {entries.map((entry) => {
            const key = backupDownloadKey(entry);
            return (
              <tr key={key} data-backup-row={entry.filename} className="text-muted-foreground">
                <td className="min-w-[14rem] py-1.5 pr-4 font-mono text-foreground [overflow-wrap:anywhere]">{entry.filename}</td>
                <td className="py-1.5 pr-4 whitespace-nowrap tabular-nums">{formatBytes(entry.size)}</td>
                <td className="py-1.5 pr-4 whitespace-nowrap tabular-nums">{formatTime(entry.createdAt)}</td>
                <td className="py-1.5 pr-4 font-mono whitespace-nowrap" title={entry.sha256 || undefined}>
                  {entry.sha256 ? entry.sha256.slice(0, 16) + "..." : "-"}
                </td>
                <td className="py-1 text-right whitespace-nowrap">
                  {entry.downloadable ? (
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      className="h-7 px-2"
                      data-backup-download-key={key}
                      aria-label={t("selfBackup.download.rowAction", { filename: entry.filename })}
                      disabled={downloadDisabled}
                      onClick={() => onDownload(entry)}
                    >
                      <Download className="mr-1 size-3.5" aria-hidden="true" />
                      {t("selfBackup.download.action")}
                    </Button>
                  ) : (
                    <span className="inline-block max-w-56 whitespace-normal text-left text-[11px] leading-snug text-muted-foreground">
                      {/* A non-downloadable row without a recognised reason reads as unsafe, never as available. */}
                      {t(`selfBackup.download.unavailable.${entry.unavailableReason || "unsafe"}`)}
                    </span>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </HorizontalScrollRegion>
  );
}
