import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { History } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration } from "@/lib/api/core";
import { mapBackupAssetsError, type BackupAssetsUIError } from "@/lib/api/backup-assets-error";
import type { BackupAsset, BackupAssetVersion, BackupRecoveryPoint } from "@/types/domain";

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
        <dl className="mt-2 grid grid-cols-[minmax(0,1fr)_auto] gap-x-3 gap-y-1 text-xs">
          <dt className="text-muted-foreground">{t("backupAssets.versions.recoveryPoint")}</dt>
          <dd className="max-w-44 truncate font-mono" title={recoveryPoint.id}>
            {recoveryPoint.id}
          </dd>
          <dt className="text-muted-foreground">{t("backupAssets.versions.producedAt")}</dt>
          <dd>{formatTimestamp(recoveryPoint.capturedAt)}</dd>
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
                  className="h-auto w-full justify-between px-3 py-2 text-left"
                  disabled={openingOwner?.owner === owner && !openingOwner.signal.aborted}
                  onClick={() => openVersion(item)}
                >
                  <span className="truncate font-mono text-xs" title={item.ref.recoveryPointId}>
                    {item.ref.recoveryPointId}
                  </span>
                  <span className="shrink-0 text-xs text-muted-foreground">
                    {formatTimestamp(item.capturedAt)}
                    {current ? ` · ${t("backupAssets.versions.current")}` : ""}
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

function formatTimestamp(value: string | null): string {
  return value ? value.slice(0, 16).replace("T", " ") : "-";
}
