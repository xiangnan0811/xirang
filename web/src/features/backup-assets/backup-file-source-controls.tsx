import { useEffect, useRef, useState } from "react";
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

import { formatBackupTime } from "./backup-time";

export interface BackupFileSourceControlsProps {
  status: "loading" | "ready" | "empty" | "partial" | "blocked" | "permission_denied";
  /** Why `status` is blocked when the backup file service itself is not running. */
  unavailableReason?: "service" | "service_ask_admin";
  nodes: readonly BackupFileSourceNode[];
  sets: readonly BackupFileSourceSet[];
  versions: readonly BackupFileSourceVersion[];
  selectedNodeId?: number;
  selectedBackupSetId?: string;
  selectedRecoveryPointId?: string;
  /** The selected version was requested by a link but is gone or not visible to this user. */
  requestedPointUnavailable?: boolean;
  onLeaveRequestedPoint?: () => void;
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
  onRecheck?: () => void;
  /** Rendered at the end of the source row, e.g. the recovery point comparison entry. */
  versionAction?: React.ReactNode;
}

export function BackupFileSourceControls({
  status, unavailableReason, nodes, sets, versions, selectedNodeId, selectedBackupSetId, selectedRecoveryPointId,
  requestedPointUnavailable = false, onLeaveRequestedPoint,
  onSelectNode, onSelectSet, onSelectVersion,
  hasMoreNodes, hasMoreSets, hasMoreVersions, loadingMoreNodes, loadingMoreSets, loadingMoreVersions,
  onLoadMoreNodes, onLoadMoreSets, onLoadMoreVersions,
  paginationError = false, paginationPermissionDenied = false, canRetry = false, onRetry, onRecheck, versionAction,
}: BackupFileSourceControlsProps) {
  const { t } = useTranslation();
  const selectedSet = selectedBackupSetId === undefined && !hasMoreSets && sets.length === 1
    ? sets[0]
    : sets.find((item) => item.backupSetId === selectedBackupSetId) ?? null;
  const controlsBlocked = status === "loading" || status === "blocked" || status === "permission_denied";
  const stateLabel = (state: BackupFileSourceNode["browseState"]) => t(`backupAssets.sources.states.${state}`);
  const describeVersion = (item: BackupFileSourceVersion) => {
    const dateTime = item.capturedAt ?? item.committedAt ?? item.createdAt;
    const reason = item.browseState === "unavailable"
      ? specificUnavailableReason(t, item.unavailableReason) ?? t("backupAssets.sources.reasons.filesInaccessible")
      : null;
    return {
      dateTime,
      date: formatBackupTime(dateTime),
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
  const selectedVersion = versions.find((item) => item.recoveryPointId === selectedRecoveryPointId);
  const selectedNode = nodes.find((item) => item.nodeId === selectedNodeId);
  const needsRecheck = status !== "loading" && status !== "blocked" && status !== "permission_denied" &&
    (status === "partial" || (selectedNode !== undefined && selectedNode.browseState !== "browsable") ||
      (selectedSet !== null && selectedSet.browseState !== "browsable") || unbrowsableVersions.length > 0);
  const storageOffline = [selectedNode, selectedSet, selectedVersion].some((item) =>
    item?.unavailableReason?.code === "repository_offline" || item?.unavailableReason?.code === "repository_disconnected");
  // The set notice already covers a version that shares its state.
  const selectedVersionNotice = selectedVersion && selectedVersion.browseState !== "browsable" &&
    selectedVersion.browseState !== selectedSet?.browseState
    ? describeVersion(selectedVersion)
    : null;
  const versionSelectRef = useRef<HTMLSelectElement | null>(null);
  const changeSourceButtonRef = useRef<HTMLButtonElement | null>(null);
  const pendingFocusRef = useRef<"version" | "change-explicit" | "change-auto" | null>(null);
  const [expandedForKey, setExpandedForKey] = useState<string | null>(null);
  const hasNodeSelection =
    selectedNodeId !== undefined ||
    selectedBackupSetId !== undefined ||
    selectedRecoveryPointId !== undefined ||
    requestedPointUnavailable;
  const highlightNodeSelection =
    !hasNodeSelection && (status === "ready" || status === "partial") && nodes.length > 0;
  const needsVersionSelection =
    !controlsBlocked &&
    hasNodeSelection &&
    selectedSet !== null &&
    versions.some((item) => item.browseState === "browsable") &&
    selectedRecoveryPointId === undefined &&
    !requestedPointUnavailable;
  const selectedVersionSummary = selectedVersion ? describeVersion(selectedVersion) : null;
  const hasSelectedUsableVersion =
    status === "ready" &&
    selectedNode !== undefined &&
    selectedSet !== null &&
    selectedVersion !== undefined &&
    selectedNode.browseState === "browsable" &&
    selectedSet.browseState === "browsable" &&
    selectedVersion.browseState === "browsable" &&
    !requestedPointUnavailable &&
    !paginationError &&
    !paginationPermissionDenied;
  const selectionKey = hasSelectedUsableVersion
    ? `${selectedNode.nodeId}:${selectedSet.backupSetId}:${selectedVersion.recoveryPointId}`
    : "";
  const mobileCollapsed = hasSelectedUsableVersion && expandedForKey !== selectionKey;

  useEffect(() => {
    if (status === "blocked" || status === "permission_denied") {
      pendingFocusRef.current = null;
      return;
    }
    const target = pendingFocusRef.current;
    if (target === null) return;
    if (target === "version" && !mobileCollapsed) {
      pendingFocusRef.current = null;
      versionSelectRef.current?.focus();
      return;
    }
    if ((target === "change-explicit" || target === "change-auto") && mobileCollapsed) {
      pendingFocusRef.current = null;
      const button = changeSourceButtonRef.current;
      if (!button) return;
      if (target === "change-auto") {
        const active = document.activeElement;
        const focusWasHere = active === null || active === document.body || active === versionSelectRef.current;
        if (!focusWasHere || !isMobileSummaryViewport(button)) return;
      }
      button.focus();
    }
  }, [mobileCollapsed, selectionKey, status]);

  // Visual path step between source levels; hidden when the levels stack on narrow screens.
  const sourceStep = <ChevronRight className="mt-3.5 hidden size-3.5 shrink-0 text-muted-foreground opacity-60 sm:block lg:mt-2.5" aria-hidden />;

  return (
    <section
      aria-label={t("backupAssets.sources.title")}
      className={cn(
        "border-b border-border px-3 py-2 transition-colors",
        mobileCollapsed && "max-sm:py-1",
        highlightNodeSelection || needsVersionSelection ? "bg-primary/5" : "bg-card/45",
      )}
    >
      {mobileCollapsed && selectedNode && selectedSet && selectedVersionSummary ? (
        <div
          data-testid="backup-source-summary"
          className="flex min-h-11 items-center gap-2 sm:hidden"
        >
          <div className="min-w-0 flex-1 text-sm leading-tight">
            <div className="truncate" title={`${selectedNode.displayName} · ${selectedSet.displayLabel}`}>
              <span className="font-medium text-foreground">{selectedNode.displayName}</span>
              <span className="mx-1.5 text-muted-foreground" aria-hidden>·</span>
              <span className="text-muted-foreground">{selectedSet.displayLabel}</span>
            </div>
            <time dateTime={selectedVersionSummary.dateTime} className="block truncate text-xs tabular-nums text-muted-foreground">
              {selectedVersionSummary.date}
            </time>
          </div>
          <Button
            ref={changeSourceButtonRef}
            type="button"
            variant="outline"
            size="sm"
            className="touch-target min-h-11 shrink-0"
            onClick={() => {
              pendingFocusRef.current = "version";
              setExpandedForKey(selectionKey);
            }}
          >
            {t("backupAssets.sources.changeSource")}
          </Button>
        </div>
      ) : null}
      <div className="flex flex-wrap items-start gap-x-2 gap-y-2">
        <div
          className={cn(
            "min-w-0 flex-1 flex-wrap items-start gap-x-2 gap-y-2",
            mobileCollapsed ? "hidden sm:flex" : "flex",
          )}
        >
        <SourceSelect
          icon={Server}
          label={t("backupAssets.sources.node")}
          control={(
            <Select
              aria-label={t("backupAssets.sources.node")}
              className={cn("touch-target h-11 truncate lg:h-9", highlightNodeSelection && "border-primary/50")}
              containerClassName={SELECT_CONTAINER}
              value={selectedNodeId === undefined ? "" : String(selectedNodeId)}
              disabled={controlsBlocked}
              onChange={(event) => onSelectNode(event.target.value === "" ? undefined : Number(event.target.value))}
            >
              <option value="">{t("backupAssets.sources.selectNode")}</option>
              {nodes.map((node) => <option key={node.nodeId} value={node.nodeId}>{node.displayName} · {stateLabel(node.browseState)}</option>)}
            </Select>
          )}
        >
          <SourcePaginationButton
            visible={hasMoreNodes}
            loading={loadingMoreNodes}
            label={t("backupAssets.sources.loadMoreNodes")}
            loadingLabel={t("backupAssets.sources.loadingMore")}
            onLoadMore={onLoadMoreNodes}
          />
        </SourceSelect>

        {hasNodeSelection ? (
          <>
            {sourceStep}
            {sets.length > 1 || hasMoreSets ? (
              <SourceSelect
                icon={Layers3}
                label={t("backupAssets.sources.set")}
                control={(
                  <Select
                    aria-label={t("backupAssets.sources.set")}
                    className="touch-target h-11 truncate lg:h-9"
                    containerClassName={SELECT_CONTAINER}
                    value={selectedBackupSetId ?? ""}
                    disabled={controlsBlocked || selectedNodeId === undefined}
                    onChange={(event) => onSelectSet(event.target.value || undefined)}
                  >
                    <option value="">{t("backupAssets.sources.selectSet")}</option>
                    {sets.map((set) => <option key={set.backupSetId} value={set.backupSetId}>{set.displayLabel} · {stateLabel(set.browseState)}</option>)}
                  </Select>
                )}
              >
                <SourcePaginationButton
                  visible={hasMoreSets}
                  loading={loadingMoreSets}
                  label={t("backupAssets.sources.loadMoreSets")}
                  loadingLabel={t("backupAssets.sources.loadingMore")}
                  onLoadMore={onLoadMoreSets}
                />
              </SourceSelect>
            ) : (
              <SourceSelect
                icon={Layers3}
                label={t("backupAssets.sources.set")}
                control={(
                  <span
                    className="flex min-h-11 min-w-0 flex-1 items-center text-sm font-medium sm:max-w-[16rem] lg:min-h-9"
                    title={selectedSet ? selectedSet.displayLabel : undefined}
                  >
                    {/* Ellipsis needs a non-flex box: text-overflow is ignored on the flex container itself. */}
                    <span className="min-w-0 truncate">
                      {selectedSet ? `${selectedSet.displayLabel} · ${stateLabel(selectedSet.browseState)}` : t("backupAssets.sources.noSet")}
                    </span>
                  </span>
                )}
              />
            )}

            {sourceStep}
            <SourceSelect
              icon={TimerReset}
              label={t("backupAssets.sources.version")}
              control={(
                <Select
                  ref={versionSelectRef}
                  aria-label={t("backupAssets.sources.version")}
                  className={cn("touch-target h-11 truncate lg:h-9", needsVersionSelection && "border-primary/50")}
                  containerClassName={cn(SELECT_CONTAINER, "sm:w-72")}
                  value={selectedRecoveryPointId ?? ""}
                  disabled={controlsBlocked || selectedSet === null || versions.length === 0}
                  onChange={(event) => {
                    const selected = versions.find((item) => item.recoveryPointId === event.target.value);
                    if (selected?.browseState === "browsable" && selectedSet) {
                      pendingFocusRef.current = "change-auto";
                      setExpandedForKey(null);
                      onSelectVersion(selected, selectedSet.backupSetId);
                    }
                  }}
                >
                  <option value="">{t("backupAssets.sources.selectVersion")}</option>
                  {requestedPointUnavailable && selectedRecoveryPointId !== undefined ? (
                    <option value={selectedRecoveryPointId} disabled>
                      {t("backupAssets.sources.requestedVersion", { id: selectedRecoveryPointId.slice(0, 8) })}
                    </option>
                  ) : null}
                  {versions.map((version) => {
                    const { date, detail } = describeVersion(version);
                    return (
                      <option key={version.recoveryPointId} value={version.recoveryPointId} disabled={version.browseState !== "browsable"}>
                        {`${date} · ${detail}`}
                      </option>
                    );
                  })}
                </Select>
              )}
            >
              {needsVersionSelection ? (
                <p role="status" className="text-xs font-medium text-primary">
                  {t("backupAssets.sources.versionPrompt")}
                </p>
              ) : null}
              {unbrowsableVersions.length > 0 && selectedSet !== null ? (
                <details key={selectedSet.backupSetId} className="group min-w-0 sm:max-w-[22rem]">
                  <summary
                    className={cn(
                      "touch-target inline-flex min-h-11 cursor-pointer list-none items-center gap-1 rounded-sm text-xs font-medium text-muted-foreground lg:min-h-8",
                      "hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring [&::-webkit-details-marker]:hidden",
                    )}
                  >
                    <ChevronRight className="size-3.5 shrink-0 group-open:rotate-90 !transition-none" aria-hidden />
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
            </SourceSelect>
            {hasSelectedUsableVersion && !mobileCollapsed ? (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="touch-target min-h-11 shrink-0 sm:hidden"
                onClick={() => {
                  pendingFocusRef.current = "change-explicit";
                  setExpandedForKey(null);
                }}
              >
                {t("backupAssets.sources.collapseSource")}
              </Button>
            ) : null}
          </>
        ) : null}
        </div>
        {hasNodeSelection && versionAction ? (
          <div className={cn("w-full sm:ml-auto sm:w-auto", mobileCollapsed && "max-sm:hidden")}>
            {versionAction}
          </div>
        ) : null}
      </div>
      {requestedPointUnavailable && selectedRecoveryPointId !== undefined ? (
        <InlineAlert tone="warning" className="mt-2">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>{t("backupAssets.sources.requestedVersionUnavailable", { id: selectedRecoveryPointId.slice(0, 8) })}</span>
            {onLeaveRequestedPoint ? (
              <Button type="button" variant="outline" size="sm" className="touch-target min-h-11 lg:min-h-8" onClick={onLeaveRequestedPoint}>
                {t("backupAssets.sources.chooseAnotherVersion")}
              </Button>
            ) : null}
          </div>
        </InlineAlert>
      ) : null}
      {selectedVersionNotice ? (
        <InlineAlert tone="warning" className="mt-2">
          {t("backupAssets.sources.selectedVersionUnavailable", { date: selectedVersionNotice.date, detail: selectedVersionNotice.detail })}
        </InlineAlert>
      ) : null}
      {status === "loading" ? <p role="status" className="mt-1.5 text-xs text-muted-foreground">{t("backupAssets.sources.loading")}</p> : null}
      {status === "empty" ? <p role="status" className="mt-1.5 text-xs text-muted-foreground">{t("backupAssets.sources.emptyNodes")}</p> : null}
      {status === "ready" && selectedNodeId !== undefined && sets.length === 0 && !hasMoreSets ? (
        <p role="status" className="mt-1.5 text-xs text-muted-foreground">{t("backupAssets.sources.emptySets")}</p>
      ) : null}
      {status === "ready" && selectedSet !== null && versions.length === 0 && !hasMoreVersions ? (
        <p role="status" className="mt-1.5 text-xs text-muted-foreground">{t("backupAssets.sources.emptyVersions")}</p>
      ) : null}
      {selectedSet?.browseState === "indexing" ? <p role="status" className="mt-1.5 text-xs text-muted-foreground">{t("backupAssets.sources.indexing")}</p> : null}
      {selectedSet?.browseState === "unavailable" ? (
        <InlineAlert tone="warning" className="mt-2">
          <p>{t("backupAssets.sources.unavailable")}</p>
          {unavailableSetDetail !== null ? <p className="mt-0.5">{unavailableSetDetail}</p> : null}
        </InlineAlert>
      ) : null}
      {status === "partial" ? <p role="status" className="mt-1.5 text-xs text-[hsl(var(--warning-text))]">{t("backupAssets.sources.partial")}</p> : null}
      {needsRecheck && onRecheck ? (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          {storageOffline ? <p className="text-xs text-muted-foreground">{t("backupAssets.sources.offlineGuidance")}</p> : null}
          <Button type="button" variant="outline" size="sm" onClick={onRecheck}>{t("backupAssets.sources.recheck")}</Button>
        </div>
      ) : null}
      {status === "permission_denied" ? <InlineAlert tone="warning" className="mt-2">{t("backupAssets.sources.permissionDenied")}</InlineAlert> : null}
      {status === "blocked" ? (
        <InlineAlert tone="warning" className="mt-2">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>
              {t(unavailableReason === undefined
                ? "backupAssets.sources.blocked"
                : unavailableReason === "service"
                  ? "backupAssets.sources.serviceUnavailable"
                  : "backupAssets.sources.serviceUnavailableAskAdmin")}
            </span>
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

const SELECT_CONTAINER = "min-w-0 flex-1 sm:w-60 sm:flex-none";

/** One labelled source level; its inline label keeps the row compact while extras stack under the control. */
function SourceSelect({ icon: Icon, label, control, children }: {
  icon: typeof Server;
  label: string;
  control: React.ReactNode;
  children?: React.ReactNode;
}) {
  return (
    <div className="flex w-full min-w-0 flex-col gap-1 sm:w-auto">
      <div className="flex min-w-0 items-center gap-2">
        <span className="flex w-24 shrink-0 items-center gap-1.5 text-mini font-medium uppercase tracking-wide text-muted-foreground sm:w-auto">
          <Icon className="size-3.5" aria-hidden />{label}
        </span>
        {control}
      </div>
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

function isMobileSummaryViewport(button?: HTMLElement | null): boolean {
  if (button && typeof button.getClientRects === "function" && button.getClientRects().length > 0) {
    return true;
  }
  if (typeof window === "undefined") return false;
  if (window.innerWidth < 640) return true;
  return typeof window.matchMedia === "function" && window.matchMedia("(max-width: 639px)").matches;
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
