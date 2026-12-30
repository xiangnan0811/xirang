import React, { Suspense, useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { AccessReturn } from "@/components/access-return";
import { accessId } from "@/lib/access-links";
import { scopeBadges } from "./ssh-keys-page.utils";
import { useTranslation } from "react-i18next";
import { KeyRound } from "lucide-react";
import { useSSHKeysPageState } from "@/pages/ssh-keys-page.state";
import { SSHKeysToolbar } from "@/pages/ssh-keys-page.toolbar";
import { SSHKeysTable } from "@/pages/ssh-keys-page.table";
import { SSHKeysGrid } from "@/pages/ssh-keys-page.grid";
import { SSHKeyEditorDialog, type SSHKeyDraft } from "@/components/ssh-key-editor-dialog";
import type { SSHKeyReplacementOptions } from "@/lib/ssh-key-replacement";
import { SSHKeyTestConnectionDialog } from "@/components/ssh-key-test-connection-dialog";
import { SSHKeyAssociatedNodesSheet } from "@/components/ssh-key-associated-nodes-sheet";
import { SSHKeyExportDialog } from "@/components/ssh-key-export-dialog";

const SSHKeyBatchImportDialog = React.lazy(() =>
  import("@/components/ssh-key-batch-import-dialog").then(m => ({ default: m.SSHKeyBatchImportDialog }))
);
const SSHKeyRotationWizard = React.lazy(() =>
  import("@/components/ssh-key-rotation/ssh-key-rotation-wizard").then(m => ({ default: m.SSHKeyRotationWizard }))
);
import { Button } from "@/components/ui/button";
import { DataSurface, DataSurfaceContent, DataSurfaceToolbar } from "@/components/ui/data-surface";
import { EmptyState } from "@/components/ui/empty-state";
import { InventoryRetryAlert } from "@/components/ui/inventory-retry-alert";
import { LoadingState } from "@/components/ui/loading-state";
import { Select } from "@/components/ui/select";
import { FilterPanel, FilterSummary } from "@/components/ui/filter-panel";
import { PageHero } from "@/components/ui/page-hero";
import { Pagination } from "@/components/ui/pagination";
import { SearchInput } from "@/components/ui/search-input";
import { StatCardsSection } from "@/components/ui/stat-cards-section";
import { toast } from "@/components/ui/toast-sonner";
import { useAuth } from "@/context/auth-context.hooks";
import { createSSHKeysApi } from "@/lib/api/ssh-keys-api";
import { getErrorMessage } from "@/lib/utils";
import { InlineAlert } from "@/components/ui/inline-alert";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import type { SSHKeyRecord } from "@/types/domain";

function SSHKeyTarget({ id, token, canManage, onEdit, onNodes, onTest, listed }: {
  listed?: SSHKeyRecord;
  onTest: (key: SSHKeyRecord) => void;
  id: number; token: string; canManage: boolean;
  onEdit: (key: SSHKeyRecord) => void; onNodes: (key: SSHKeyRecord) => void;
}) {
  const { t } = useTranslation();
  const [attempt, setAttempt] = useState(0);
  const [source, setSource] = useState(listed);
  const [result, setResult] = useState<{ key?: SSHKeyRecord; error?: boolean }>(() => token ? {} : { error: true });
  // A refreshed inventory may have rotated, renamed or removed this key. Retire the
  // previous detail before an edit can start and verify the replacement by ID.
  if (listed !== source) {
    setSource(listed);
    setResult(token ? {} : { error: true });
  }
  useEffect(() => {
    const controller = new AbortController();
    const generation = getAuthSessionGeneration();
    const current = () => !controller.signal.aborted && generation === getAuthSessionGeneration() && !isAuthTransitionActive();
    if (token) {
      void createSSHKeysApi().getSSHKey(token, `key-${id}`, { signal: controller.signal }).then((key) => {
        if (current()) setResult(key.id === `key-${id}` ? { key } : { error: true });
      }).catch(() => { if (current()) setResult({ error: true }); });
    }
    return () => controller.abort();
  }, [id, token, attempt, listed]);
  if (result.error) return <InlineAlert tone="warning">{t("sshRecovery.targetUnavailable")} {token && <Button variant="secondary" size="sm" onClick={() => { setResult({}); setAttempt((n) => n + 1); }}>{t("sshRecovery.reloadKey")}</Button>}</InlineAlert>;
  if (!result.key) return <InlineAlert tone="info">{t("sshRecovery.loadingKey")}</InlineAlert>;
  const key = result.key;
  return <InlineAlert tone="info" title={t("sshRecovery.targetTitle", { name: key.name })}>
    <p className="font-medium">#{id} · {scopeBadges(key, t).map(({ label }) => label).join(" · ")}</p>
    {key.expiresAtMs !== undefined && (
      <p>{t("sshKeys.scopeExpiresAt")} · {new Date(key.expiresAtMs).toISOString().replace("T", " ").replace("Z", " UTC")}</p>
    )}
    <p>{canManage ? t("sshRecovery.targetAdmin") : t("sshRecovery.targetReadOnly")}</p>
    <div className="mt-2 flex flex-wrap gap-2">
      {canManage && <Button size="sm" onClick={() => onEdit(key)}>{t("sshRecovery.editKey")}</Button>}
      <Button size="sm" variant="secondary" onClick={() => onNodes(key)}>{t("sshRecovery.viewNodes")}</Button>
      {canManage && <Button size="sm" variant="secondary" onClick={() => onTest(key)}>{t("sshKeys.testConnection")}</Button>}
      <Button size="sm" variant="secondary" onClick={() => { setResult({}); setAttempt((n) => n + 1); }}>{t("sshRecovery.reloadKey")}</Button>
    </div>
  </InlineAlert>;
}

export function SSHKeysPage() {
  const { t } = useTranslation();
  const { token, authTransitioning } = useAuth();
  const state = useSSHKeysPageState();
  const [searchParams, setSearchParams] = useSearchParams();
  const [targetRevision, setTargetRevision] = useState(0);
  const targetKeyId = accessId(searchParams, "keyId");

  const {
    // 数据
    sshKeys,
    nodes,
    nodesInventoryReliable,
    loading,
    sshKeysLoaded,
    sshKeysError,
    canManageSSHKeys,
    captureSessionGeneration,
    isCurrentSession,
    // 筛选
    keyword,
    setKeyword,
    keyTypeFilter,
    setKeyTypeFilter,
    usageStatusFilter,
    setUsageStatusFilter,
    sortBy,
    setSortBy,
    resetFilters,
    // 视图
    viewMode,
    // 选中
    selectedIds,
    toggleSelection,
    // 计算数据
    keyUsageMap,
    stats,
    filteredKeys,
    // 分页
    pagination,
    // 对话框
    editorOpen,
    handleEditorOpenChange,
    editorOnCloseAutoFocus,
    editingKey,
    testConnectionKey,
    setTestConnectionKey,
    associatedNodesKey,
    setAssociatedNodesKey,
    rotationOpen,
    setRotationOpen,
    rotationOnCloseAutoFocus,
    rotationKey,
    batchImportOpen,
    setBatchImportOpen,
    exportOpen,
    setExportOpen,
    // 确认对话框
    dialog,
    // 刷新
    refreshSSHKeys,
    // handlers
    openCreateDialog,
    openEditDialog,
    handleSave,
    handleDelete,
    openRotationWizard,
  } = state;

  const { pagedItems, page, pageSize, total, setPage, setPageSize } = pagination;

  // 分页后全选仅作用于当前页
  const pagedAllVisibleSelected =
    pagedItems.length > 0 && pagedItems.every((k) => selectedIds.has(k.id));
  const pagedToggleSelectAllVisible = (checked: boolean) => {
    if (checked) {
      for (const k of pagedItems) {
        if (!selectedIds.has(k.id)) toggleSelection(k.id, true);
      }
    } else {
      for (const k of pagedItems) {
        if (selectedIds.has(k.id)) toggleSelection(k.id, false);
      }
    }
  };

  // 编辑器保存适配：(draft: SSHKeyDraft, options: SSHKeyReplacementOptions) => handleSave(input, id, options)
  const handleEditorSave = async (draft: SSHKeyDraft, options: SSHKeyReplacementOptions) => {
    const { id, ...input } = draft;
    await handleSave(input, id, options);
    if (options.isCurrent()) setTargetRevision((revision) => revision + 1);
  };

  // 批量删除
  const handleBulkDelete = async () => {
    if (!canManageSSHKeys || !token || selectedIds.size === 0) return;
    const generation = captureSessionGeneration();
    const activeToken = token;
    const ids = Array.from(selectedIds);
    const ok = await state.confirm({
      title: t("sshKeys.confirmDeleteTitle"),
      description: t("sshKeys.batchDeleteConfirm", { count: ids.length }),
      tone: "destructive",
    });
    if (!ok || !isCurrentSession(generation)) return;
    try {
      const api = createSSHKeysApi();
      const result = await api.deleteSSHKeys(activeToken, ids);
      if (!isCurrentSession(generation)) return;
      if (result.skippedInUse.length > 0) {
        toast.warning(
          t("sshKeys.bulkDeletePartial", {
            deleted: result.deleted,
            skipped: result.skippedInUse.length,
          }),
        );
      } else {
        toast.success(t("sshKeys.bulkDeleteSuccess", { count: result.deleted }));
      }
      state.clearSelection();
      setTargetRevision((revision) => revision + 1);
      void refreshSSHKeys();
    } catch (error) {
      if (!isCurrentSession(generation)) return;
      toast.error(getErrorMessage(error));
    }
  };

  // 共享的视图 props
  const viewProps = {
    pagedItems,
    keyUsageMap,
    selectedIds,
    allVisibleSelected: pagedAllVisibleSelected,
    toggleSelection,
    toggleSelectAllVisible: pagedToggleSelectAllVisible,
    resetFilters,
    openCreateDialog,
    openEditDialog,
    handleDelete: async (key: SSHKeyRecord) => {
      await handleDelete(key);
      if (targetKeyId && key.id === `key-${targetKeyId}`) setTargetRevision((revision) => revision + 1);
    },
    setTestConnectionKey,
    setAssociatedNodesKey,
    openRotationWizard,
    canManageSSHKeys,
  };

  // 测试连接对话框所需的关联节点
  const testConnectionNodes = testConnectionKey
    ? keyUsageMap.get(testConnectionKey.id) ?? []
    : [];

  // Zero is a fact only after a successful read; usage also needs the server list.
  const keysKnown = sshKeysLoaded || sshKeys.length > 0;
  const usageKnown = keysKnown && nodesInventoryReliable;

  return (
    <div className="animate-fade-in space-y-5">
      <AccessReturn />
      {!authTransitioning && searchParams.has("keyId") && (targetKeyId === null ?
        <InlineAlert tone="warning">{t("sshRecovery.invalidKeyId")} <Button size="sm" variant="secondary" onClick={() => {
          const next = new URLSearchParams(searchParams);
          next.delete("keyId");
          setSearchParams(next, { replace: true });
        }}>{t("sshRecovery.clearTarget")}</Button></InlineAlert> :
        <SSHKeyTarget key={`${targetKeyId}:${token ?? ""}:${targetRevision}`} id={targetKeyId} token={token ?? ""} canManage={canManageSSHKeys} onEdit={openEditDialog} onNodes={setAssociatedNodesKey} onTest={setTestConnectionKey} listed={sshKeys.find((key) => key.id === `key-${targetKeyId}`)} />)}
      <PageHero
        title={t("nav.sshKeys")}
        actions={
          canManageSSHKeys ? (
            <Button size="sm" onClick={openCreateDialog}>
              <KeyRound className="size-4" aria-hidden />
              {t("sshKeys.addKey")}
            </Button>
          ) : null
        }
      />

      {/* ── 统计卡片 ── */}
      <StatCardsSection
        compact
        className="animate-slide-up [animation-delay:150ms]"
        items={[
          {
            title: t("sshKeys.statsTotal"),
            value: keysKnown ? stats.total : "—",
            tone: "info",
          },
          {
            title: t("sshKeys.statsInUse"),
            value: usageKnown ? stats.inUse : "—",
            description: usageKnown && stats.total > 0
              ? t("sshKeys.statsInUseDesc", {
                rate: Math.round((stats.inUse / stats.total) * 100),
              })
              : undefined,
            tone: "success",
          },
          {
            title: t("sshKeys.statsUnused"),
            value: usageKnown ? stats.unused : "—",
            tone: usageKnown && stats.unused > 0 ? "warning" : undefined,
          },
          {
            title: t("sshKeys.statsNodes"),
            value: usageKnown ? stats.totalNodes : "—",
            tone: "primary",
          },
        ]}
      />

      {/* ── 主内容区 ── */}
      <DataSurface>
        <DataSurfaceToolbar className="space-y-3">
          {/* 工具栏 */}
          <SSHKeysToolbar
            viewMode={state.viewMode}
            setViewMode={state.setViewMode}
            selectedIds={state.selectedIds}
            allVisibleSelected={pagedAllVisibleSelected}
            toggleSelectAllVisible={pagedToggleSelectAllVisible}
            clearSelection={state.clearSelection}
            setBatchImportOpen={state.setBatchImportOpen}
            setExportOpen={state.setExportOpen}
            openRotationWizard={state.openRotationWizard}
            canManageSSHKeys={canManageSSHKeys}
            onBulkDelete={handleBulkDelete}
          />

          {/* 筛选面板 */}
          <FilterPanel
            sticky={false}
            className="grid grid-cols-2 items-center gap-3 border-0 bg-transparent p-0 md:grid-cols-4"
          >
            <SearchInput
              containerClassName="w-full col-span-2 md:col-span-1"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
              placeholder={t("sshKeys.searchPlaceholder")}
              aria-label={t("sshKeys.searchAriaLabel")}
            />
            <Select
              containerClassName="w-full"
              aria-label={t("sshKeys.keyTypeAriaLabel")}
              value={keyTypeFilter}
              onChange={(e) => setKeyTypeFilter(e.target.value)}
            >
              <option value="all">{t("sshKeys.allKeyTypes")}</option>
              <option value="rsa">RSA</option>
              <option value="ed25519">ED25519</option>
              <option value="ecdsa">ECDSA</option>
            </Select>
            <Select
              containerClassName="w-full"
              aria-label={t("sshKeys.usageStatusAriaLabel")}
              value={usageStatusFilter}
              onChange={(e) => setUsageStatusFilter(e.target.value)}
            >
              <option value="all">{t("sshKeys.allUsageStatus")}</option>
              <option value="in-use">{t("sshKeys.filterInUse")}</option>
              <option value="unused">{t("sshKeys.filterUnused")}</option>
            </Select>
            <Select
              containerClassName="w-full"
              aria-label={t("sshKeys.sortAriaLabel")}
              value={sortBy}
              onChange={(e) => setSortBy(e.target.value)}
            >
              <option value="name-asc">{t("sshKeys.sortNameAsc")}</option>
              <option value="name-desc">{t("sshKeys.sortNameDesc")}</option>
              <option value="created">{t("sshKeys.sortCreated")}</option>
              <option value="last-used">{t("sshKeys.sortLastUsed")}</option>
            </Select>
          </FilterPanel>

          {keysKnown ? (
            <FilterSummary
              filtered={filteredKeys.length}
              total={sshKeys.length}
              unit={t("sshKeys.keyUnit")}
            />
          ) : null}
        </DataSurfaceToolbar>

        <DataSurfaceContent className="space-y-4">
          {sshKeysError ? (
            <InventoryRetryAlert error={sshKeysError} onRetry={() => void refreshSSHKeys()} />
          ) : null}
          {loading ? (
            <LoadingState title={t("sshKeys.loadingTitle")} description={t("sshKeys.loadingDesc")} rows={3} />
          ) : sshKeys.length === 0 ? (
            sshKeysError ? null : (
              <EmptyState
                icon={KeyRound}
                title={t("sshKeys.emptyTitle")}
                description={t("sshKeys.emptyDesc")}
                action={canManageSSHKeys ? (
                  <Button size="sm" onClick={openCreateDialog}>{t("sshKeys.addKey")}</Button>
                ) : undefined}
              />
            )
          ) : (
            <>
              {/* 卡片视图：移动端始终显示，桌面端按 viewMode 切换 */}
              <div className={viewMode === "table" ? "md:hidden" : undefined}>
                <SSHKeysGrid {...viewProps} />
              </div>

              {/* 表格视图：仅桌面端 viewMode=table 时显示 */}
              {viewMode === "table" && <SSHKeysTable {...viewProps} />}

              {/* 分页 */}
              <Pagination
                page={page}
                pageSize={pageSize}
                total={total}
                onPageChange={setPage}
                onPageSizeChange={setPageSize}
              />
            </>
          )}
        </DataSurfaceContent>
      </DataSurface>

      {/* ── 对话框 ── */}
      {canManageSSHKeys ? (
        <SSHKeyEditorDialog
          open={editorOpen}
          onOpenChange={handleEditorOpenChange}
          onCloseAutoFocus={editorOnCloseAutoFocus}
          editingKey={editingKey}
          confirming={Boolean(dialog)}
          onSave={handleEditorSave}
        />
      ) : null}

      {canManageSSHKeys ? (
        <SSHKeyTestConnectionDialog
          open={!!testConnectionKey}
          onOpenChange={(open) => {
            if (!open) setTestConnectionKey(null);
          }}
          sshKey={testConnectionKey}
          associatedNodes={testConnectionNodes}
          onRefresh={() => void state.refreshNodes()}
          inventoryReliable={nodesInventoryReliable}
          token={token ?? ""}
        />
      ) : null}

      <SSHKeyAssociatedNodesSheet
        open={!!associatedNodesKey}
        onOpenChange={(open) => {
          if (!open) setAssociatedNodesKey(null);
        }}
        sshKey={associatedNodesKey}
        nodes={nodes}
        inventoryReliable={nodesInventoryReliable}
        onRefresh={() => void state.refreshNodes()}
      />

      {canManageSSHKeys ? (
        <Suspense fallback={null}>
          <SSHKeyBatchImportDialog
            open={batchImportOpen}
            onOpenChange={setBatchImportOpen}
            existingKeyNames={sshKeys.map((k) => k.name)}
            token={token ?? ""}
            onImportComplete={() => void refreshSSHKeys()}
          />
        </Suspense>
      ) : null}

      <SSHKeyExportDialog
        open={exportOpen}
        onOpenChange={setExportOpen}
        sshKeys={sshKeys}
        selectedKeyIds={Array.from(selectedIds)}
        stats={{ total: stats.total, inUse: stats.inUse }}
        token={token ?? ""}
      />

      {canManageSSHKeys ? (
        <Suspense fallback={null}>
          <SSHKeyRotationWizard
            open={rotationOpen}
            onOpenChange={setRotationOpen}
            onCloseAutoFocus={rotationOnCloseAutoFocus}
            sshKeys={sshKeys}
            keyUsageMap={keyUsageMap}
            preselectedKey={rotationKey}
            token={token ?? ""}
            onComplete={() => {
              setTargetRevision((revision) => revision + 1);
              void refreshSSHKeys();
            }}
          />
        </Suspense>
      ) : null}

      {/* 确认对话框（useConfirm） */}
      {dialog}
    </div>
  );
}
