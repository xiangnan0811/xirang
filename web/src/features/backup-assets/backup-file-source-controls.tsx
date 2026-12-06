import { useMemo } from "react";
import { ChevronRight, Layers3, Server, TimerReset } from "lucide-react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { InlineAlert } from "@/components/ui/inline-alert";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/select";
import { cn } from "@/lib/utils";
import type {
  BackupFileSourceNode,
  BackupFileSourceSet,
  BackupFileSourceVersion,
  CatalogCapabilityReason,
} from "@/types/domain";

export interface BackupFileSourceControlsProps {
  status: "loading" | "ready" | "empty" | "partial" | "blocked" | "permission_denied";
  nodes: readonly BackupFileSourceNode[];
  sets: readonly BackupFileSourceSet[];
  versions: readonly BackupFileSourceVersion[];
  selectedNodeId?: number;
  selectedBackupSetId?: string;
  selectedRecoveryPointId?: string;
  onSelectNode: (nodeId: number | undefined) => void;
  onSelectSet: (backupSetId: string | undefined) => void;
  onSelectVersion: (version: BackupFileSourceVersion, backupSetId: string) => void;
  hasMoreNodes: boolean;
  hasMoreSets: boolean;
  hasMoreVersions: boolean;
  loadingMoreNodes: boolean;
  loadingMoreSets: boolean;
  loadingMoreVersions: boolean;
  onLoadMoreNodes: () => void | Promise<void>;
  onLoadMoreSets: () => void | Promise<void>;
  onLoadMoreVersions: () => void | Promise<void>;
  paginationError?: boolean;
  paginationPermissionDenied?: boolean;
  canRetry?: boolean;
  onRetry?: () => void;
  /** Rendered under the version picker, e.g. the recovery point comparison entry. */
  versionAction?: React.ReactNode;
}

export function BackupFileSourceControls({
  status, nodes, sets, versions, selectedNodeId, selectedBackupSetId, selectedRecoveryPointId,
  onSelectNode, onSelectSet, onSelectVersion,
  hasMoreNodes, hasMoreSets, hasMoreVersions, loadingMoreNodes, loadingMoreSets, loadingMoreVersions,
  onLoadMoreNodes, onLoadMoreSets, onLoadMoreVersions,
  paginationError = false, paginationPermissionDenied = false, canRetry = false, onRetry, versionAction,
}: BackupFileSourceControlsProps) {
  const { t, i18n } = useTranslation();
  const selectedSet = selectedBackupSetId === undefined && !hasMoreSets && sets.length === 1
    ? sets[0]
    : sets.find((item) => item.backupSetId === selectedBackupSetId) ?? null;
  const controlsBlocked = status === "loading" || status === "blocked" || status === "permission_denied";
  const stateLabel = (state: BackupFileSourceNode["browseState"]) => t(`backupAssets.sources.states.${state}`);
  const dateFormat = useMemo(
    () => new Intl.DateTimeFormat(i18n.language, { dateStyle: "medium", timeStyle: "short" }),
    [i18n.language],
  );
  const describeVersion = (item: BackupFileSourceVersion) => {
    const dateTime = item.capturedAt ?? item.committedAt ?? item.createdAt;
    const reason = item.browseState === "unavailable"
      ? specificUnavailableReason(t, item.unavailableReason) ?? t("backupAssets.sources.reasons.filesInaccessible")
      : null;
    return {
      dateTime,
      date: dateFormat.format(new Date(dateTime)),
      detail: `${stateLabel(item.browseState)}${reason ? ` · ${reason}` : ""}`,
    };
  };
  // Native selects skip disabled options, so loaded non-browsable versions are also explained outside the picker.
  const unbrowsableVersions = (status === "ready" || status === "partial") && selectedSet !== null
    ? versions.filter((item) => item.browseState !== "browsable")
    : [];
  // A generic or mixed aggregate stays source-scoped; only a specific shared reason names the storage state.
  const unavailableSetDetail = selectedSet?.browseState === "unavailable"
    ? specificUnavailableReason(t, selectedSet.unavailableReason)
      ?? (unbrowsableVersions.some((item) => item.browseState === "unavailable") ? t("backupAssets.sources.unavailableSeeVersions") : null)
    : null;

  return (
    <section aria-label={t("backupAssets.sources.title")} className="border-y border-border bg-card/45 px-3 py-3">
      <div className="grid gap-3 lg:grid-cols-[minmax(12rem,1fr)_minmax(12rem,1fr)_minmax(15rem,1.35fr)]">
        <SourceSelect icon={Server} label={t("backupAssets.sources.node")}>
          <Select
            aria-label={t("backupAssets.sources.node")}
            className="touch-target h-11 lg:h-9"
            value={selectedNodeId === undefined ? "" : String(selectedNodeId)}
            disabled={controlsBlocked}
            onChange={(event) => onSelectNode(event.target.value === "" ? undefined : Number(event.target.value))}
          >
            <option value="">{t("backupAssets.sources.selectNode")}</option>
            {nodes.map((node) => <option key={node.nodeId} value={node.nodeId}>{node.displayName} · {stateLabel(node.browseState)}</option>)}
          </Select>
          <SourcePaginationButton
            visible={hasMoreNodes}
            loading={loadingMoreNodes}
            label={t("backupAssets.sources.loadMoreNodes")}
            loadingLabel={t("backupAssets.sources.loadingMore")}
            onLoadMore={onLoadMoreNodes}
          />
        </SourceSelect>

        {sets.length > 1 || hasMoreSets ? (
          <SourceSelect icon={Layers3} label={t("backupAssets.sources.set")}>
            <Select
              aria-label={t("backupAssets.sources.set")}
              className="touch-target h-11 lg:h-9"
              value={selectedBackupSetId ?? ""}
              disabled={controlsBlocked || selectedNodeId === undefined}
              onChange={(event) => onSelectSet(event.target.value || undefined)}
            >
              <option value="">{t("backupAssets.sources.selectSet")}</option>
              {sets.map((set) => <option key={set.backupSetId} value={set.backupSetId}>{set.displayLabel} · {stateLabel(set.browseState)}</option>)}
            </Select>
            <SourcePaginationButton
              visible={hasMoreSets}
              loading={loadingMoreSets}
              label={t("backupAssets.sources.loadMoreSets")}
              loadingLabel={t("backupAssets.sources.loadingMore")}
              onLoadMore={onLoadMoreSets}
            />
          </SourceSelect>
        ) : (
          <div className="min-w-0 border-l-2 border-primary/40 pl-3">
            <div className="text-[11px] font-medium uppercase tracking-[0.12em] text-muted-foreground">{t("backupAssets.sources.set")}</div>
            <div className="mt-1 truncate text-sm font-medium">
              {selectedSet ? `${selectedSet.displayLabel} · ${stateLabel(selectedSet.browseState)}` : t("backupAssets.sources.noSet")}
            </div>
          </div>
        )}

        <SourceSelect icon={TimerReset} label={t("backupAssets.sources.version")}>
          <Select
            aria-label={t("backupAssets.sources.version")}
            className="touch-target h-11 lg:h-9"
            value={selectedRecoveryPointId ?? ""}
            disabled={controlsBlocked || selectedSet === null || versions.length === 0}
            onChange={(event) => {
              const selected = versions.find((item) => item.recoveryPointId === event.target.value);
              if (selected?.browseState === "browsable" && selectedSet) onSelectVersion(selected, selectedSet.backupSetId);
            }}
          >
            <option value="">{t("backupAssets.sources.selectVersion")}</option>
            {versions.map((version) => {
              const { date, detail } = describeVersion(version);
              return (
                <option key={version.recoveryPointId} value={version.recoveryPointId} disabled={version.browseState !== "browsable"}>
                  {`${date} · ${detail}`}
                </option>
              );
            })}
          </Select>
          {unbrowsableVersions.length > 0 && selectedSet !== null ? (
            <details key={selectedSet.backupSetId} className="group min-w-0">
              <summary
                className={cn(
                  "touch-target inline-flex min-h-11 cursor-pointer list-none items-center gap-1 rounded-sm text-xs font-medium text-muted-foreground lg:min-h-8",
                  "hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring [&::-webkit-details-marker]:hidden",
                )}
              >
                <ChevronRight className="size-3.5 shrink-0 transition-transform group-open:rotate-90 motion-reduce:transition-none" aria-hidden />
                {t("backupAssets.sources.unbrowsableVersions", { count: unbrowsableVersions.length })}
              </summary>
              <ul className="mt-1 space-y-1 border-l border-border pl-2 text-xs">
                {unbrowsableVersions.map((version) => {
                  const { dateTime, date, detail } = describeVersion(version);
                  return (
                    <li key={version.recoveryPointId} className="break-words">
                      <time dateTime={dateTime} className="font-medium tabular-nums">{date}</time>
                      <span className="text-muted-foreground">{` · ${detail}`}</span>
                    </li>
                  );
                })}
              </ul>
            </details>
          ) : null}
          <SourcePaginationButton
            visible={hasMoreVersions}
            loading={loadingMoreVersions}
            label={t("backupAssets.sources.loadMoreVersions")}
            loadingLabel={t("backupAssets.sources.loadingMore")}
            onLoadMore={onLoadMoreVersions}
          />
          {versionAction}
        </SourceSelect>
      </div>
      {status === "loading" ? <p role="status" className="mt-2 text-xs text-muted-foreground">{t("backupAssets.sources.loading")}</p> : null}
      {status === "empty" ? <p role="status" className="mt-2 text-xs text-muted-foreground">{t("backupAssets.sources.emptyNodes")}</p> : null}
      {status === "ready" && selectedNodeId !== undefined && sets.length === 0 && !hasMoreSets ? (
        <p role="status" className="mt-2 text-xs text-muted-foreground">{t("backupAssets.sources.emptySets")}</p>
      ) : null}
      {status === "ready" && selectedSet !== null && versions.length === 0 && !hasMoreVersions ? (
        <p role="status" className="mt-2 text-xs text-muted-foreground">{t("backupAssets.sources.emptyVersions")}</p>
      ) : null}
      {selectedSet?.browseState === "indexing" ? <p role="status" className="mt-2 text-xs text-muted-foreground">{t("backupAssets.sources.indexing")}</p> : null}
      {selectedSet?.browseState === "unavailable" ? (
        <InlineAlert tone="warning" className="mt-2">
          <p>{t("backupAssets.sources.unavailable")}</p>
          {unavailableSetDetail !== null ? <p className="mt-0.5">{unavailableSetDetail}</p> : null}
        </InlineAlert>
      ) : null}
      {status === "partial" ? <p role="status" className="mt-2 text-xs text-warning">{t("backupAssets.sources.partial")}</p> : null}
      {status === "permission_denied" ? <InlineAlert tone="warning" className="mt-2">{t("backupAssets.sources.permissionDenied")}</InlineAlert> : null}
      {status === "blocked" ? (
        <InlineAlert tone="warning" className="mt-2">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>{t("backupAssets.sources.blocked")}</span>
            {canRetry && onRetry ? (
              <Button type="button" variant="outline" size="sm" className="touch-target min-h-11 lg:min-h-8" onClick={onRetry}>
                {t("common.retry")}
              </Button>
            ) : null}
          </div>
        </InlineAlert>
      ) : null}
      {paginationError ? <InlineAlert tone="warning" className="mt-2">{t("backupAssets.sources.paginationFailed")}</InlineAlert> : null}
      {paginationPermissionDenied ? <InlineAlert tone="warning" className="mt-2">{t("backupAssets.sources.permissionDenied")}</InlineAlert> : null}
    </section>
  );
}

function SourceSelect({ icon: Icon, label, children }: { icon: typeof Server; label: string; children: React.ReactNode }) {
  return (
    <div className="min-w-0 space-y-1.5">
      <span className="flex items-center gap-1.5 text-[11px] font-medium uppercase tracking-[0.12em] text-muted-foreground">
        <Icon className="size-3.5" aria-hidden />{label}
      </span>
      {children}
    </div>
  );
}

/** Plain-language text for the known specific reasons; generic or unknown codes return null. */
function specificUnavailableReason(t: TFunction, reason: CatalogCapabilityReason | null): string | null {
  switch (reason?.code) {
    case "repository_offline":
      return t("rsyncVersioning.notice.repository_offline");
    case "repository_disconnected":
      return t("rsyncVersioning.notice.repository_disconnected");
    case "sequential_read_unavailable":
      return t("backupAssets.sources.reasons.sequentialRead");
    default:
      return null;
  }
}

function SourcePaginationButton({
  visible,
  loading,
  label,
  loadingLabel,
  onLoadMore,
}: {
  visible: boolean;
  loading: boolean;
  label: string;
  loadingLabel: string;
  onLoadMore: () => void | Promise<void>;
}) {
  if (!visible) return null;
  return (
    <Button
      type="button"
      variant="ghost"
      size="sm"
      className="touch-target min-h-11 w-full lg:min-h-8"
      disabled={loading}
      onClick={() => { void onLoadMore(); }}
    >
      {loading ? loadingLabel : label}
    </Button>
  );
}
