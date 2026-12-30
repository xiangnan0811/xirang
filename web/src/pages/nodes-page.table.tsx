import React from "react";
import { useTranslation } from "react-i18next";
import { ServerCog } from "lucide-react";
import { Link } from "react-router-dom";
import { ExpiryCountdownBadge } from "@/components/expiry-countdown-badge";
import { FilteredEmptyState } from "@/components/ui/filtered-empty-state";
import { Badge } from "@/components/ui/badge";
import { NodeConnectionEvidenceNote } from "@/components/node-connection-evidence";
import { NodeEndpoint } from "@/components/node-endpoint";
import {
  describeNodeConnectionEvidence,
  formatNodeConnectionLatency,
  getNodeLastTestStatus,
  getNodeStatusMeta,
} from "@/lib/status";
import { NodeActionsMenu } from "@/pages/nodes-page.actions-menu";
import type { NodesViewProps } from "@/pages/nodes-page.utils";

export const NodesTable = React.memo(function NodesTable({
  loading,
  requestFailed,
  inventoryEmpty,
  sortedNodes,
  sshKeys,
  selectedNodeSet,
  allVisibleSelected,
  pendingTests,
  doctorNodeId,
  emergencyNodeId,
  toggleNodeSelection,
  toggleSelectAllVisible,
  resetFilters,
  openCreateDialog,
  openEditDialog,
  onTestNode,
  onOpenDoctor,
  onDeleteNode,
  onCreateBackup,
  onEmergencyBackup,
  onOpenTerminal,
  onMigrate,
  onOpenFileBrowser,
  isAdmin,
  canOperateNodes,
  canBrowseNodeFiles,
}: NodesViewProps) {
  const { t } = useTranslation();
  // The page already shows the load error with a retry; an empty table below it would read as "no nodes".
  if (requestFailed) return null;

  return (
    <div
      role="region"
      aria-label={t("nodes.tableAriaLabel")}
      // Keyboard focus enables native horizontal scrolling.
      // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
      tabIndex={0}
      className="hidden overflow-x-auto rounded-lg border border-border bg-card md:block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
    >
      <table className="w-full border-separate border-spacing-0 text-left text-sm [&_td]:border-b [&_td]:border-border [&_th]:border-b [&_th]:border-border">
        <thead>
          <tr className="bg-secondary text-mini uppercase tracking-wide text-muted-foreground">
            {canOperateNodes ? (
              <th scope="col" className="w-10 px-3 py-2.5">
                <input
                  type="checkbox"
                  aria-label={t("nodes.selectAllVisible")}
                  className="size-4 accent-primary rounded-sm"
                  checked={allVisibleSelected}
                  disabled={!sortedNodes.length}
                  onChange={(event) => toggleSelectAllVisible(event.target.checked)}
                />
              </th>
            ) : null}
            <th scope="col" className="px-3 py-2.5 whitespace-nowrap">{t("nodes.colNode")}</th>
            <th scope="col" className="px-3 py-2.5">{t("nodes.colAddress")}</th>
            <th scope="col" className="px-3 py-2.5 whitespace-nowrap">{t("nodes.colStatus")}</th>
            <th scope="col" className="px-3 py-2.5 whitespace-nowrap">{t("nodes.colLastBackup")}</th>
            <th scope="col" className="sticky right-0 z-10 border-l bg-secondary px-3 py-2.5 text-right whitespace-nowrap">{t("nodes.colActions")}</th>
          </tr>
        </thead>
        <tbody>
          {loading ? (
            <tr>
              <td colSpan={canOperateNodes ? 6 : 5} className="px-3 py-4 text-muted-foreground">
                {t("nodes.tableLoading")}
              </td>
            </tr>
          ) : !sortedNodes.length ? (
            <tr>
              <td colSpan={canOperateNodes ? 6 : 5} className="px-3 py-6">
                {inventoryEmpty ? (
                  <FilteredEmptyState
                    className="py-8"
                    title={t("nodes.inventoryEmptyTitle")}
                    description={t("nodes.inventoryEmptyDesc")}
                    onCreate={isAdmin ? openCreateDialog : undefined}
                    createLabel={t("nodes.emptyCreateLabel")}
                    createIcon={ServerCog}
                  />
                ) : (
                  <FilteredEmptyState
                    className="py-8"
                    title={t("nodes.emptyTitle")}
                    description={t("nodes.emptyDesc")}
                    onReset={resetFilters}
                    onCreate={isAdmin ? openCreateDialog : undefined}
                    createLabel={t("nodes.emptyCreateLabel")}
                    createIcon={ServerCog}
                  />
                )}
              </td>
            </tr>
          ) : (
            sortedNodes.map((node) => {
              const status = getNodeStatusMeta(getNodeLastTestStatus(node));
              const keyLabel = node.keyId
                ? sshKeys.find((key) => key.id === node.keyId)?.name || t("common.keyBound")
                : t("common.keyUnbound");
              const checked = selectedNodeSet.has(node.id);
              const evidence = describeNodeConnectionEvidence(node);

              return (
                <tr
                  key={node.id}
                  data-selected={checked ? "true" : undefined}
                  className="group transition-colors duration-200 ease-out hover:bg-accent data-[selected=true]:bg-primary/5"
                >
                  {canOperateNodes ? (
                    <td className="w-10 px-3 py-2.5">
                      <input
                        type="checkbox"
                        aria-label={t("nodes.selectNodeAriaLabel", { name: node.name })}
                        className="size-4 accent-primary rounded-sm"
                        checked={checked}
                        onChange={(event) => toggleNodeSelection(node.id, event.target.checked)}
                      />
                    </td>
                  ) : null}
                  <td className="px-3 py-2.5">
                    <Link
                      to={`/app/nodes/${node.id}`}
                      data-testid={`nodes-list-link-${node.id}`}
                      className="block min-w-28 font-medium [overflow-wrap:anywhere] hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      {node.name}
                    </Link>
                    {node.tags.length > 0 ? (
                      <div className="mt-1 flex flex-wrap items-start gap-1">
                        {node.tags.map((tag) => (
                          <Badge key={tag} tone="neutral" className="max-w-48 rounded-md">
                            <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{tag}</span>
                          </Badge>
                        ))}
                      </div>
                    ) : null}
                  </td>
                  <td className="px-3 py-2.5 text-muted-foreground">
                    <p className="min-w-32"><NodeEndpoint host={node.host} port={node.port} /></p>
                    <p className="text-xs [overflow-wrap:anywhere]">{node.username}</p>
                    <p className="text-xs [overflow-wrap:anywhere]">
                      {node.authType === "key" ? t("nodes.authKeyWithLabel", { label: keyLabel }) : t("nodes.authPassword")}
                    </p>
                  </td>
                  <td className="px-3 py-2.5">
                    <div className="flex min-w-32 flex-wrap items-center gap-1.5 [&>*]:whitespace-nowrap">
                      <Badge tone={status.variant}>{status.label}</Badge>
                      <ExpiryCountdownBadge expiryDate={node.expiryDate} archived={node.archived} />
                    </div>
                    <NodeConnectionEvidenceNote evidence={evidence} className="mt-1 max-w-48" />
                    <p className="mt-1 text-xs text-muted-foreground">{evidence.testedAt ?? t("nodes.lastConnectionNever")}</p>
                    {evidence.latencyMs != null ? (
                      <p className="text-xs text-muted-foreground">
                        {t("nodes.connectionLatency", { latency: formatNodeConnectionLatency(evidence) })}
                      </p>
                    ) : null}
                  </td>
                  <td className="px-3 py-2.5 tabular-nums text-muted-foreground">
                    {/* Breaks only between date and time. */}
                    <p className="min-w-20">{node.lastBackupAt}</p>
                  </td>
                  <td className="sticky right-0 border-l bg-card px-3 py-2.5 text-right group-hover:bg-accent">
                    <NodeActionsMenu
                      layout="row"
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
                  </td>
                </tr>
              );
            })
          )}
        </tbody>
      </table>
    </div>
  );
});
