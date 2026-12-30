import { useEffect, useRef, useState } from "react";
import { Loader2, HardDrive, FolderInput } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { apiClient } from "@/lib/api/client";
import type { DockerVolume } from "@/lib/api/docker-api";

type Props = {
  nodeId: number;
  token: string;
  /** Receives a mount point only after the user confirmed what backing it up covers. */
  onSelectPath?: (path: string) => void;
};

export function DockerVolumesPanel({ nodeId, token, onSelectPath }: Props) {
  const { t } = useTranslation();
  const [volumes, setVolumes] = useState<DockerVolume[]>([]);
  const [warning, setWarning] = useState<string>();
  const [partial, setPartial] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string>();
  const [attempt, setAttempt] = useState(0);
  const [selected, setSelected] = useState<DockerVolume | null>(null);
  const confirmRef = useRef<HTMLDivElement>(null);
  useEffect(() => { if (selected) confirmRef.current?.focus(); }, [selected]);

  useEffect(() => {
    const controller = new AbortController();
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setLoading(true);

    setError(undefined);

    setWarning(undefined);

    apiClient
      .listDockerVolumes(token, nodeId, controller.signal)
      .then((res) => {
        if (controller.signal.aborted) return;
        setVolumes(res.volumes);
        setWarning(res.warning);
        setPartial(res.partial);
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        setError(err instanceof Error ? err.message : t('dockerVolumes.loadFailed'));
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });

    return () => {
      controller.abort();
    };
  }, [nodeId, token, t, attempt]);

  if (loading) {
    return (
      <div className="flex items-center justify-center py-6">
        <Loader2 className="size-4 animate-spin text-muted-foreground" aria-hidden="true" />
        <span className="ml-2 text-sm text-muted-foreground">
          {t('dockerVolumes.scanning')}
        </span>
      </div>
    );
  }

  if (error) {
    return (
      <InlineAlert tone="warning" title={error}>
        <Button type="button" size="sm" variant="outline" onClick={() => setAttempt((value) => value + 1)}>
          {t("common.retry")}
        </Button>
      </InlineAlert>
    );
  }

  if (volumes.length === 0) {
    return (
      <div className="py-4 text-center text-sm text-muted-foreground">
        <HardDrive className="mx-auto mb-2 size-5 opacity-40" aria-hidden="true" />
        {!partial && <p>{t("dockerVolumes.noVolumes")}</p>}
        {warning && (
          <p className="mt-1 text-xs text-[hsl(var(--warning-text))]">{warning}</p>
        )}
      </div>
    );
  }

  return (
    <div className="space-y-2">
      {onSelectPath && <p className="text-xs text-muted-foreground">{t("dockerVolumes.scope")}</p>}
      {selected && onSelectPath ? (
        <div ref={confirmRef} tabIndex={-1} className="outline-none">
          <InlineAlert tone="info" title={t("dockerVolumes.confirmTitle", { name: selected.name })}>
            <code className="block font-mono text-xs [overflow-wrap:anywhere]">{selected.mountpoint}</code>
            <p className="mt-1">{t("dockerVolumes.confirmHint")}</p>
            <div className="mt-2 flex flex-wrap gap-2">
              <Button type="button" size="sm" onClick={() => onSelectPath(selected.mountpoint)}>{t("dockerVolumes.confirm")}</Button>
              <Button type="button" size="sm" variant="outline" onClick={() => setSelected(null)}>{t("common.cancel")}</Button>
            </div>
          </InlineAlert>
        </div>
      ) : null}
      {warning && (
        <p className="text-xs text-[hsl(var(--warning-text))]">{warning}</p>
      )}
      {/* A list rather than a table: long paths wrap, so the action never leaves a narrow screen. */}
      <ul aria-label={t("nodes.tabDockerVolumes")} className="divide-y divide-border/60 rounded-md border border-border/60">
        {volumes.map((vol) => (
          <li key={vol.name} className="flex items-center gap-3 px-3 py-2">
            <div className="min-w-0 flex-1 space-y-0.5 text-xs text-muted-foreground [overflow-wrap:anywhere]">
              <p className="font-mono text-foreground">{vol.name}</p>
              <p>{t("dockerVolumes.colDriver")} <span>{vol.driver}</span></p>
              <p>{t("dockerVolumes.colMountpoint")} <code className="font-mono">{vol.mountpoint || "-"}</code></p>
            </div>
            {onSelectPath ? (
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-11 shrink-0 sm:h-8"
                onClick={() => setSelected(vol)}
                disabled={!vol.mountpoint.startsWith("/")}
                aria-label={t('dockerVolumes.usePathAriaLabel', { name: vol.name })}
                title={t('dockerVolumes.useAsSource')}
              >
                <FolderInput className="size-3.5" aria-hidden="true" />
                {t('dockerVolumes.usePath')}
              </Button>
            ) : null}
          </li>
        ))}
      </ul>
    </div>
  );
}
