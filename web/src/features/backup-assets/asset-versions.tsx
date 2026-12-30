import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { History } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration } from "@/lib/api/core";
import { mapBackupAssetsError, type BackupAssetsUIError } from "@/lib/api/backup-assets-error";
import { formatBytes } from "@/lib/utils";
import type { BackupAsset, BackupAssetVersion, BackupRecoveryPoint } from "@/types/domain";

import { formatBackupTime } from "./backup-time";

export interface AssetVersionsProps {
  token: string | null;
  asset: BackupAsset;
  recoveryPoint: BackupRecoveryPoint;
  ownerKey?: string;
  onOpenVersion: (asset: BackupAsset) => void;
}

export function AssetVersions({ token, asset, recoveryPoint, ownerKey = "", onOpenVersion }: AssetVersionsProps) {
  const { t } = useTranslation();
  const requestKey = token ? `${token}:${asset.ref.recoveryPointId}:${asset.ref.entryId}` : null;
  const [loaded, setLoaded] = useState<{ key: string; items: BackupAssetVersion[] } | null>(null);
  const [failedKey, setFailedKey] = useState<string | null>(null);
  const [error, setError] = useState<BackupAssetsUIError>();
  const [openingOwner, setOpeningOwner] = useState<{ owner: string; signal: AbortSignal } | null>(null);
  const [openErrorOwner, setOpenErrorOwner] = useState<string | null>(null);
  const openController = useRef<AbortController | null>(null);
  const owner = `${requestKey}:${ownerKey}`;
  const currentOwner = useRef<string | null>(owner);
  useLayoutEffect(() => {
    currentOwner.current = owner;
    return () => {
      currentOwner.current = null;
      openController.current?.abort();
      openController.current = null;
    };
  }, [owner]);

  const openVersion = (item: BackupAssetVersion) => {
    if (!token || openController.current) return;
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    openController.current = controller;
    setOpeningOwner({ owner, signal: controller.signal });
    setOpenErrorOwner(null);
    void apiClient.getBackupAsset(token, item.ref, controller.signal).then((projection) => {
      if (controller.signal.aborted || currentOwner.current !== owner || generation !== getAuthSessionGeneration()) return;
      if (projection.status !== "available" || projection.value.ref.recoveryPointId !== item.ref.recoveryPointId ||
          projection.value.ref.entryId !== item.ref.entryId) {
        setOpenErrorOwner(owner);
        return;
      }
      onOpenVersion(projection.value);
    }).catch(() => {
      if (!controller.signal.aborted && currentOwner.current === owner && generation === getAuthSessionGeneration()) setOpenErrorOwner(owner);
    }).finally(() => {
      if (openController.current === controller) {
        openController.current = null;
        setOpeningOwner(null);
      }
    });
  };

  useEffect(() => {
    if (!token || requestKey === null) return;
    const controller = new AbortController();
    void apiClient
      .listAssetVersions(token, asset.ref, controller.signal)
      .then((projection) => {
        if (controller.signal.aborted) return;
        if (projection.status !== "available") {
          setLoaded(null);
          setFailedKey(requestKey);
          setError(undefined);
          return;
        }
        setLoaded({ key: requestKey, items: projection.value.items });
        setFailedKey(null);
        setError(undefined);
      })
      .catch((cause: unknown) => {
        if (controller.signal.aborted) return;
        setLoaded(null);
        setFailedKey(requestKey);
        setError(mapBackupAssetsError(cause, "entry"));
      });
    return () => controller.abort();
  }, [asset.ref, requestKey, token]);

  const items = loaded?.key === requestKey ? loaded.items : null;
  const status = requestKey === null || failedKey === requestKey
    ? "error"
    : items === null
      ? "loading"
      : "ready";

  return (
    <div className="space-y-4 p-3">
      <div className="min-w-0 border-b border-border pb-3">
        <div className="flex min-w-0 items-center gap-2">
          <History className="size-4 shrink-0 text-primary" aria-hidden />
          <span className="truncate text-sm font-medium" title={recoveryPoint.producingTaskName}>
            {recoveryPoint.producingTaskName}
          </span>
        </div>
        {/* Each value drops below its label when the pane is too narrow for both. */}
        <dl className="mt-2 grid gap-y-1 text-xs">
          <div className="flex min-w-0 flex-wrap justify-between gap-x-3">
            <dt className="text-muted-foreground">{t("backupAssets.versions.producedAt")}</dt>
            <dd className="min-w-0 tabular-nums">{formatBackupTime(recoveryPoint.capturedAt)}</dd>
          </div>
          <div className="flex min-w-0 flex-wrap justify-between gap-x-3">
            <dt className="text-muted-foreground">{t("backupAssets.versions.recoveryPoint")}</dt>
            <dd className="min-w-0 max-w-44 truncate font-mono text-muted-foreground" title={recoveryPoint.id}>
              {recoveryPoint.id}
            </dd>
          </div>
        </dl>
      </div>

      {status === "loading" ? <LoadingState title={t("backupAssets.versions.loading")} rows={3} /> : null}
      {status === "error" ? (
        <InlineAlert tone="warning">
          {t(error?.translationKey ?? "backupAssets.versions.unavailable")}
        </InlineAlert>
      ) : null}
      {openErrorOwner === owner ? <InlineAlert tone="warning">{t("backupAssets.versions.openUnavailable")}</InlineAlert> : null}
      {status === "ready" && items ? (
        <ul className="space-y-2" aria-label={t("backupAssets.versions.list")}>
          {items.map((item) => {
            const current =
              item.ref.recoveryPointId === asset.ref.recoveryPointId &&
              item.ref.entryId === asset.ref.entryId;
            return (
              <li key={`${item.ref.recoveryPointId}:${item.ref.entryId}`}>
                <Button
                  type="button"
                  variant={current ? "secondary" : "outline"}
                  className="h-auto min-h-11 w-full flex-col items-stretch gap-0.5 whitespace-normal px-3 py-2 text-left"
                  aria-current={current ? "true" : undefined}
                  disabled={openingOwner?.owner === owner && !openingOwner.signal.aborted}
                  onClick={() => openVersion(item)}
                >
                  <span className="flex flex-wrap items-baseline justify-between gap-x-3 text-sm tabular-nums">
                    <span className="font-medium">{formatBackupTime(item.capturedAt)}</span>
                    {item.entryType === "file" ? <span>{formatBytes(item.size)}</span> : null}
                  </span>
                  <span className="flex min-w-0 items-baseline justify-between gap-3 text-[11px] font-normal text-muted-foreground">
                    <span className="truncate font-mono" title={item.ref.recoveryPointId}>
                      {item.ref.recoveryPointId}
                    </span>
                    {current ? <span className="shrink-0">{t("backupAssets.versions.current")}</span> : null}
                  </span>
                </Button>
              </li>
            );
          })}
        </ul>
      ) : null}
    </div>
  );
}
