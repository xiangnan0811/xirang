import React, { lazy, Suspense } from "react";
import { useTranslation } from "react-i18next";
import { useSearchParams } from "react-router-dom";
import { accessId } from "@/lib/access-links";
import { BatchCommandDialog } from "@/components/batch-command-dialog";
import { BatchResultDialog } from "@/components/batch-result-dialog";
import { ErrorBoundary } from "@/components/error-boundary";

const NodeEditorDialog = React.lazy(() =>
  import("@/components/node-editor-dialog").then(m => ({ default: m.NodeEditorDialog }))
);
const NodeMigrateWizard = React.lazy(() =>
  import("@/components/node-migrate-wizard").then(m => ({ default: m.NodeMigrateWizard }))
);
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { DockerVolumesPanel } from "@/components/docker-volumes-panel";
import { FileBrowser } from "@/components/file-browser";
import { NodeDoctorDialog } from "@/components/node-doctor-dialog";
import { NodeHostKeyDialog } from "@/components/node-host-key-dialog";
import { apiClient } from "@/lib/api/client";
import { createFilesApi } from "@/lib/api/files-api";
import { cn } from "@/lib/utils";
import type { NodesPageState } from "@/pages/nodes-page.state";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";

const filesApi = createFilesApi();

const WebTerminal = lazy(() => import("@/components/web-terminal"));

export type NodesPageDialogsProps = Pick<
  NodesPageState,
  | "token"
  | "nodes"
  | "sshKeys"
  | "sshKeysLoaded"
  | "sshKeysLoading"
  | "sshKeysError"
  | "refreshSSHKeys"
  | "adoptCreatedNode"
  | "openBackupTask"
  | "editorOpen"
  | "handleEditorOpenChange"
  | "editingNode"
  | "terminalNode"
  | "setTerminalNode"
  | "terminalKey"
  | "doctorNode"
  | "doctorResult"
  | "doctorLoading"
  | "doctorError"
  | "handleDoctorOpenChange"
  | "runDoctorForNode"
  | "fileBrowserNode"
  | "setFileBrowserNode"
  | "fileBrowserTab"
  | "canBrowseNodeFiles"
  | "setFileBrowserTab"
  | "batchCmdOpen"
  | "setBatchCmdOpen"
  | "batchResultId"
  | "setBatchResultId"
  | "batchRetain"
  | "setBatchRetain"
  | "migrateSourceNode"
  | "setMigrateSourceNode"
  | "selectedNodeIds"
  | "dialog"
  | "refreshNodes"
  | "handleSaveNode"
  | "reloadEditingNode"
  | "handleTestConnection"
  | "isAdmin"
  | "canOperateNodes"
  | "hostKeyIssue"
  | "hostKeyTrusting"
  | "hostKeyError"
  | "trustHostKey"
  | "openHostKeySettings"
  | "handleHostKeyOpenChange"
> & {
  doctorConnectionNavigationAvailable: boolean;
  onDoctorNavigateConnection: () => boolean;
  nodeEditorOnCloseAutoFocus: DialogCloseAutoFocus;
  fileBrowserOnCloseAutoFocus: DialogCloseAutoFocus;
  doctorOnCloseAutoFocus?: DialogCloseAutoFocus;
  terminalOnCloseAutoFocus?: DialogCloseAutoFocus;
};

export function NodesPageDialogs({
  token,
  nodes,
  sshKeys,
  sshKeysLoaded,
  sshKeysLoading,
  sshKeysError,
  refreshSSHKeys,
  adoptCreatedNode,
  openBackupTask,
  editorOpen,
  handleEditorOpenChange,
  nodeEditorOnCloseAutoFocus,
  editingNode,
  terminalNode,
  setTerminalNode,
  terminalKey,
  doctorNode,
  doctorResult,
  doctorLoading,
  doctorError,
  handleDoctorOpenChange,
  runDoctorForNode,
  doctorConnectionNavigationAvailable,
  onDoctorNavigateConnection,
  doctorOnCloseAutoFocus,
  terminalOnCloseAutoFocus,
  fileBrowserNode,
  setFileBrowserNode,
  fileBrowserOnCloseAutoFocus,
  fileBrowserTab,
  canBrowseNodeFiles,
  setFileBrowserTab,
  batchCmdOpen,
  setBatchCmdOpen,
  batchResultId,
  setBatchResultId,
  batchRetain,
  setBatchRetain,
  migrateSourceNode,
  setMigrateSourceNode,
  selectedNodeIds,
  dialog,
  refreshNodes,
  handleSaveNode,
  reloadEditingNode,
  handleTestConnection,
  isAdmin,
  canOperateNodes,
  hostKeyIssue,
  hostKeyTrusting,
  hostKeyError,
  trustHostKey,
  openHostKeySettings,
  handleHostKeyOpenChange,
}: NodesPageDialogsProps) {
  const { t } = useTranslation();
  const [params] = useSearchParams();

  return (
    <>
      {isAdmin && (
        <Suspense fallback={null}>
          <NodeEditorDialog
            open={editorOpen}
            onOpenChange={handleEditorOpenChange}
            onCloseAutoFocus={nodeEditorOnCloseAutoFocus}
            editingNode={editingNode}
            returnTask={accessId(params, "returnTask")}
            sshKeys={sshKeys}
            sshKeysLoaded={sshKeysLoaded}
            sshKeysLoading={sshKeysLoading}
            sshKeysError={sshKeysError}
            onReloadKeys={() => { void refreshSSHKeys(); }}
            onListNodes={token ? () => apiClient.getNodes(token) : undefined}
            onAdoptNode={adoptCreatedNode}
            onSave={handleSaveNode}
            onReloadNode={reloadEditingNode}
            onTestConnection={handleTestConnection}
          />
        </Suspense>
      )}

      <Dialog
        open={isAdmin && terminalNode !== null}
        onOpenChange={(open) => { if (!open) setTerminalNode(null); }}
      >
        <DialogContent
          className="w-full max-w-[95vw] md:max-w-[90vw] h-[85vh] flex flex-col gap-0 p-0 resize overflow-hidden"
          onPointerDownOutside={(e) => e.preventDefault()}
          onInteractOutside={(e) => e.preventDefault()}
          onCloseAutoFocus={terminalOnCloseAutoFocus}
        >
          <DialogHeader className="px-4 pt-4 pb-2 shrink-0">
            <DialogTitle className="flex items-center justify-between">
              <span>{t("nodes.terminalTitle", { name: terminalNode?.name ?? "" })}</span>
              <DialogCloseButton />
            </DialogTitle>
            <DialogDescription className="sr-only">
              {t("nodes.terminalDesc")}
            </DialogDescription>
          </DialogHeader>
          <div className="flex-1 overflow-hidden px-4 pb-4">
            {isAdmin && terminalNode !== null && token !== null && (
              <Suspense fallback={<div className="flex h-full items-center justify-center text-sm text-muted-foreground">{t("nodes.terminalLoading")}</div>}>
                <ErrorBoundary>
                  <WebTerminal
                    key={terminalKey}
                    nodeId={terminalNode.id}
                    token={token}
                  />
                </ErrorBoundary>
              </Suspense>
            )}
          </div>
        </DialogContent>
      </Dialog>

      <NodeDoctorDialog
        open={canOperateNodes && doctorNode !== null}
        node={doctorNode}
        result={doctorResult}
        loading={doctorLoading}
        error={doctorError}
        onOpenChange={handleDoctorOpenChange}
        onRun={runDoctorForNode}
        canOperateNodes={canOperateNodes}
        connectionNavigationAvailable={doctorConnectionNavigationAvailable}
        onNavigateConnection={onDoctorNavigateConnection}
        onCloseAutoFocus={doctorOnCloseAutoFocus}
      />

      <NodeHostKeyDialog
        open={hostKeyIssue !== null}
        issue={hostKeyIssue}
        isAdmin={isAdmin}
        trusting={hostKeyTrusting}
        error={hostKeyError}
        onTrust={() => { void trustHostKey(); }}
        onOpenSettings={openHostKeySettings}
        onOpenChange={handleHostKeyOpenChange}
      />

      {token && canBrowseNodeFiles && fileBrowserNode && (
        <Dialog
          open={fileBrowserNode !== null}
          onOpenChange={(open) => { if (!open) { setFileBrowserNode(null); setFileBrowserTab("files"); } }}
        >
          <DialogContent
            className="flex w-full max-w-[95vw] flex-col md:max-w-[80vw]"
            size="lg"
            onCloseAutoFocus={fileBrowserOnCloseAutoFocus}
          >
            <DialogHeader>
              <DialogTitle>{t("nodes.fileBrowserTitle", { name: fileBrowserNode.name })}</DialogTitle>
              <DialogDescription className="sr-only">
                {t("nodes.fileBrowserDesc", { name: fileBrowserNode.name })}
              </DialogDescription>
              <DialogCloseButton />
            </DialogHeader>
            <div className="flex gap-2 px-6">
              <Button
                variant="outline"
                size="sm"
                className={cn(fileBrowserTab === "files" && "bg-accent font-medium text-foreground")}
                aria-pressed={fileBrowserTab === "files"}
                onClick={() => setFileBrowserTab("files")}
              >
                {t("nodes.tabFiles")}
              </Button>
              <Button
                variant="outline"
                size="sm"
                className={cn(fileBrowserTab === "docker" && "bg-accent font-medium text-foreground")}
                aria-pressed={fileBrowserTab === "docker"}
                onClick={() => setFileBrowserTab("docker")}
              >
                {t("nodes.tabDockerVolumes")}
              </Button>
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto px-6 pb-6 thin-scrollbar">
              <ErrorBoundary>
                {fileBrowserTab === "files" ? (
                  <FileBrowser
                    // A new node is a new browsing session; never carry entries or root across nodes.
                    key={fileBrowserNode.id}
                    fetchInitialDir={(signal) =>
                      filesApi.listNodeInitialFiles(token, fileBrowserNode.id, { signal })
                    }
                    fetchDir={(path, signal) =>
                      filesApi.listNodeFiles(token, fileBrowserNode.id, path, { signal })
                    }
                    fetchContent={(path, signal) =>
                      filesApi.getNodeFileContent(token, fileBrowserNode.id, path, { signal })
                    }
                  />
                ) : (
                  <DockerVolumesPanel
                    key={fileBrowserNode.id}
                    nodeId={fileBrowserNode.id}
                    token={token}
                    onSelectPath={canOperateNodes ? (path) => openBackupTask(fileBrowserNode.id, path, "files", "docker") : undefined}
                  />
                )}
              </ErrorBoundary>
            </div>
          </DialogContent>
        </Dialog>
      )}

      {token && canOperateNodes && (
        <ErrorBoundary>
          <BatchCommandDialog
            open={batchCmdOpen}
            onOpenChange={setBatchCmdOpen}
            nodes={nodes}
            token={token}
            defaultNodeIds={selectedNodeIds}
            onSuccess={(result) => {
              setBatchResultId(result.batchId);
              setBatchRetain(result.retain);
            }}
          />
        </ErrorBoundary>
      )}

      {token && (
        <ErrorBoundary>
          <BatchResultDialog
            open={batchResultId !== null}
            onOpenChange={(open) => { if (!open) setBatchResultId(null); }}
            batchId={batchResultId}
            retain={batchRetain}
            token={token}
          />
        </ErrorBoundary>
      )}

      {/* 迁移节点向导 */}
      {isAdmin && token && migrateSourceNode !== null && (
        <Suspense fallback={null}>
          <ErrorBoundary>
            <NodeMigrateWizard
              open
              onOpenChange={(open) => { if (!open) setMigrateSourceNode(null); }}
            sourceNode={migrateSourceNode}
            nodes={nodes}
            token={token}
            onSuccess={() => { setMigrateSourceNode(null); void refreshNodes(); }}
          />
          </ErrorBoundary>
        </Suspense>
      )}

      {dialog}
    </>
  );
}
