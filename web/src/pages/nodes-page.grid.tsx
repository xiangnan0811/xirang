import React, { useId } from "react";
import { useTranslation } from "react-i18next";
import { ServerCog } from "lucide-react";
import { Link } from "react-router-dom";
import { ExpiryCountdownBadge } from "@/components/expiry-countdown-badge";
import { FilteredEmptyState } from "@/components/ui/filtered-empty-state";
import { LoadingState } from "@/components/ui/loading-state";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { NodeConnectionEvidenceNote } from "@/components/node-connection-evidence";
import { NodeEndpoint } from "@/components/node-endpoint";
import {
  describeNodeConnectionEvidence,
  formatNodeConnectionLatency,
  getNodeLastTestStatus,
  getNodeStatusMeta,
} from "@/lib/status";
import { cn } from "@/lib/utils";
import { NodeActionsMenu } from "@/pages/nodes-page.actions-menu";
import type { NodesViewProps } from "@/pages/nodes-page.utils";
import type { NodeRecord } from "@/types/domain";

type NodeCardProps = Omit<
  NodesViewProps,
  | "loading"
  | "requestFailed"
  | "inventoryEmpty"
  | "sortedNodes"
  | "selectedNodeSet"
  | "selectedNodeIds"
  | "allVisibleSelected"
  | "toggleSelectAllVisible"
  | "handleBulkDelete"
  | "resetFilters"
  | "openCreateDialog"
> & {
  node: NodeRecord;
  checked: boolean;
  /** 桌面卡片沿用既有可见名称；移动卡片以节点名链接命名，避免同名重复。 */
  labelledByName: boolean;
};

const NodeCard = React.memo(function NodeCard({
  node,
  checked,
  labelledByName,
  sshKeys,
  pendingTests,
  doctorNodeId,
  emergencyNodeId,
  toggleNodeSelection,
  openEditDialog,
  onTestNode,
  onOpenDoctor,
  onDeleteNode,
  onCreateBackup,
  onOpenTerminal,
  onOpenFileBrowser,
  onEmergencyBackup,
  onMigrate,
  isAdmin,
  canOperateNodes,
  canBrowseNodeFiles,
}: NodeCardProps) {
  const { t } = useTranslation();
  const nameId = useId();
  const status = getNodeStatusMeta(getNodeLastTestStatus(node));
  const keyLabel = node.keyId
    ? sshKeys.find((key) => key.id === node.keyId)?.name || t("common.keyBound")
    : t("common.keyUnbound");
  const evidence = describeNodeConnectionEvidence(node);

  return (
    <article
      aria-label={labelledByName ? undefined : t("nodes.nodeCardAriaLabel", { name: node.name })}
      aria-labelledby={labelledByName ? nameId : undefined}
      className={cn(
        "rounded-lg border border-border bg-card p-3 shadow-sm transition-shadow max-md:p-2.5",
        checked && "border-primary/45 ring-1 ring-primary/40",
      )}
    >
      <div className={cn("flex items-start gap-2", canOperateNodes ? "justify-between" : "justify-end")}>
        {canOperateNodes ? (
          <label className="inline-flex items-center gap-2 text-xs text-muted-foreground">
            <input
              type="checkbox"
              aria-label={t("nodes.selectNodeAriaLabel", { name: node.name })}
              className="size-4 accent-primary rounded-sm"
              checked={checked}
              onChange={(event) => toggleNodeSelection(node.id, event.target.checked)}
            />
            {t("nodes.selectLabel")}
          </label>
        ) : null}
        <div className="flex min-w-0 flex-col items-end gap-1">
          <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
            <Badge tone={status.variant}>{status.label}</Badge>
            <ExpiryCountdownBadge expiryDate={node.expiryDate} archived={node.archived} />
          </div>
          <NodeConnectionEvidenceNote evidence={evidence} className="max-w-48 justify-end text-right" />
        </div>
      </div>

      <div className="mt-2 min-w-0">
        <Link
          id={nameId}
          to={`/app/nodes/${node.id}`}
          data-testid={`nodes-list-link-${node.id}`}
          className="break-all font-medium hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          {node.name}
        </Link>
        <p className="text-xs text-muted-foreground">
          <NodeEndpoint host={node.host} port={node.port} /> · <span className="[overflow-wrap:anywhere]">{node.username}</span>
        </p>
      </div>

      <div className="mt-2 space-y-1 text-xs text-muted-foreground">
        <p>
          {t("nodes.authLabel")}
          {node.authType === "key"
            ? t("nodes.authKeyWithLabel", { label: keyLabel })
            : t("nodes.authPassword")}
        </p>
        <p>
          {evidence.testedAt
            ? t("nodes.lastConnectionLabel", { time: evidence.testedAt })
            : t("nodes.lastConnectionNever")}
        </p>
        <p>{t("nodes.connectionLatency", { latency: formatNodeConnectionLatency(evidence) })}</p>
        <p>{t("nodes.lastBackupLabel", { time: node.lastBackupAt })}</p>
        <p className="break-words">
          {t("nodes.tagsLabel", { tags: node.tags.length ? node.tags.join(" / ") : "-" })}
        </p>
      </div>

      <div className="mt-3 border-t border-border pt-2.5 max-md:mt-2.5 max-md:pt-2">
        <NodeActionsMenu
          layout="card"
          node={node}
          testing={pendingTests.has(node.id)}
          doctorRunning={doctorNodeId === node.id}
          emergencyRunning={emergencyNodeId === node.id}
          isAdmin={isAdmin}
          canOperateNodes={canOperateNodes}
          canBrowseNodeFiles={canBrowseNodeFiles}
          onTestNode={onTestNode}
          onOpenDoctor={onOpenDoctor}
          onCreateBackup={onCreateBackup}
          onEmergencyBackup={onEmergencyBackup}
          onOpenTerminal={onOpenTerminal}
          onOpenFileBrowser={onOpenFileBrowser}
          openEditDialog={openEditDialog}
          onMigrate={onMigrate}
          onDeleteNode={onDeleteNode}
        />
      </div>
    </article>
  );
});

export const NodesGrid = React.memo(function NodesGrid({
  loading,
  requestFailed,
  inventoryEmpty,
  sortedNodes,
  selectedNodeSet,
  selectedNodeIds,
  allVisibleSelected,
  toggleSelectAllVisible,
  handleBulkDelete,
  resetFilters,
  openCreateDialog,
  ...cardProps
}: NodesViewProps) {
  const { t } = useTranslation();
  const { isAdmin, canOperateNodes } = cardProps;

  const renderEmpty = (className?: string) => {
    if (loading || requestFailed || sortedNodes.length) {
      return null;
    }
    return inventoryEmpty ? (
      <FilteredEmptyState
        className={className}
        title={t("nodes.inventoryEmptyTitle")}
        description={t("nodes.inventoryEmptyDesc")}
        onCreate={isAdmin ? openCreateDialog : undefined}
        createLabel={t("nodes.emptyCreateLabel")}
        createIcon={ServerCog}
      />
    ) : (
      <FilteredEmptyState
        className={className}
        title={t("nodes.emptyTitle")}
        description={t("nodes.emptyDesc")}
        onReset={resetFilters}
        onCreate={isAdmin ? openCreateDialog : undefined}
        createLabel={t("nodes.emptyCreateLabel")}
        createIcon={ServerCog}
      />
    );
  };

  return (
    <>
      <div data-mobile-nodes-grid="" className="space-y-2.5 md:hidden">
        {canOperateNodes ? (
          <div className="flex items-center justify-between gap-2 rounded-md border border-border/70 bg-secondary/60 px-2.5 py-1.5 text-xs text-muted-foreground">
            <label className="inline-flex items-center gap-2">
              <input
                type="checkbox"
                aria-label={t("nodes.selectAllVisible")}
                className="size-4 accent-primary rounded-sm"
                checked={allVisibleSelected}
                disabled={!sortedNodes.length}
                onChange={(event) => toggleSelectAllVisible(event.target.checked)}
              />
              <span>{t("common.selectAll")}</span>
            </label>
            {isAdmin && selectedNodeIds.length > 0 ? (
              <Button
                size="sm"
                variant="outline"
                className="border-destructive/40 text-xs text-[hsl(var(--destructive-text))] hover:bg-destructive/10"
                onClick={() => void handleBulkDelete()}
              >
                {t("nodes.deleteCount", { count: selectedNodeIds.length })}
              </Button>
            ) : null}
          </div>
        ) : null}

        {loading ? (
          <LoadingState
            title={t("nodes.loadingTitle")}
            description={t("nodes.loadingDesc")}
            rows={3}
          />
        ) : null}
        {renderEmpty()}

        {sortedNodes.map((node) => (
          <NodeCard
            key={node.id}
            node={node}
            checked={selectedNodeSet.has(node.id)}
            labelledByName
            {...cardProps}
          />
        ))}
      </div>

      <div className="hidden gap-3 md:grid md:grid-cols-2 xl:grid-cols-3">
        {loading ? (
          <LoadingState
            className="md:col-span-2 xl:col-span-3"
            title={t("nodes.loadingTitle")}
            description={t("nodes.loadingDesc")}
            rows={4}
          />
        ) : null}
        {renderEmpty("md:col-span-2 xl:col-span-3")}

        {sortedNodes.map((node) => (
          <NodeCard
            key={node.id}
            node={node}
            checked={selectedNodeSet.has(node.id)}
            labelledByName={false}
            {...cardProps}
          />
        ))}
      </div>
    </>
  );
});
