import { useRef } from "react";
import { useTranslation } from "react-i18next";
import {
  Activity,
  ArrowRightLeft,
  FolderOpen,
  HardDrive,
  Loader2,
  MonitorPlay,
  MoreHorizontal,
  ShieldAlert,
  Stethoscope,
  Terminal,
  Trash2,
  Wrench,
} from "lucide-react";
import { Link } from "react-router-dom";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { cn } from "@/lib/utils";
import type { NodeRecord } from "@/types/domain";

export type NodeActionsMenuProps = {
  node: NodeRecord;
  testing: boolean;
  doctorRunning: boolean;
  emergencyRunning: boolean;
  isAdmin: boolean;
  canOperateNodes: boolean;
  canBrowseNodeFiles: boolean;
  onTestNode: (node: NodeRecord) => void;
  onOpenDoctor?: (node: NodeRecord) => void;
  onCreateBackup: (nodeId: number) => void;
  onEmergencyBackup?: (nodeId: number, nodeName: string) => void;
  onOpenTerminal?: (node: NodeRecord) => void;
  onOpenFileBrowser?: (node: NodeRecord, opener?: EventTarget | null, tab?: "files" | "docker") => void;
  openEditDialog: (node: NodeRecord, opener?: EventTarget | null) => void;
  onMigrate?: (node: NodeRecord) => void;
  onDeleteNode: (node: NodeRecord) => void;
  /** 列表行将文字主操作与图标次操作分组并允许换行；卡片保留双行文字布局。 */
  layout: "card" | "row";
};

/**
 * 节点卡片与列表行共用的操作区。卡片首行放连接测试、查看日志、管理员编辑与更多菜单，
 * 次行放备份区；列表行将文字操作（测试连接、创建备份任务、紧急备份）与图标操作
 * （查看日志、编辑、更多）分成两组并允许换行。直出编辑带 data-node-edit-trigger；菜单触发
 * 按钮带 data-node-actions-trigger，页面据此回焦。连接测试按钮保留
 * data-node-test-connection，供 Doctor 定位。
 */
export function NodeActionsMenu({
  node,
  testing,
  doctorRunning,
  emergencyRunning,
  isAdmin,
  canOperateNodes,
  canBrowseNodeFiles,
  onTestNode,
  onOpenDoctor,
  onCreateBackup,
  onEmergencyBackup,
  onOpenTerminal,
  onOpenFileBrowser,
  openEditDialog,
  onMigrate,
  onDeleteNode,
  layout,
}: NodeActionsMenuProps) {
  const { t } = useTranslation();
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const showFileBrowser = canBrowseNodeFiles && Boolean(onOpenFileBrowser);
  const showOverflowMenu = canOperateNodes || isAdmin || showFileBrowser;
  const iconButtonClass = "size-8 text-muted-foreground hover:bg-accent hover:text-foreground";
  const actionButtonClass = "h-8 gap-1 px-2 text-xs whitespace-nowrap";

  const overflowMenu = showOverflowMenu ? (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          ref={triggerRef}
          data-node-actions-trigger={node.id}
          variant="ghost"
          size="icon"
          className={iconButtonClass}
          aria-label={t("nodes.moreActionsAriaLabel", { name: node.name })}
          title={t("common.more")}
        >
          <MoreHorizontal className="size-4" aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-48">
        {canOperateNodes ? (
          <DropdownMenuItem disabled={doctorRunning} onClick={() => onOpenDoctor?.(node)}>
            {doctorRunning
              ? <Loader2 className="mr-2 size-4 animate-spin" aria-hidden />
              : <Stethoscope className="mr-2 size-4" aria-hidden />}
            {t("nodes.doctor")}
          </DropdownMenuItem>
        ) : null}
        {isAdmin ? (
          <DropdownMenuItem onClick={() => onOpenTerminal?.(node)}>
            <MonitorPlay className="mr-2 size-4" aria-hidden />
            {t("nodes.webTerminal")}
          </DropdownMenuItem>
        ) : null}
        {showFileBrowser ? (
          <DropdownMenuItem onClick={() => onOpenFileBrowser?.(node, triggerRef.current)}>
            <FolderOpen className="mr-2 size-4" aria-hidden />
            {t("nodes.fileBrowser")}
          </DropdownMenuItem>
        ) : null}
        {showFileBrowser ? (
          <DropdownMenuItem onClick={() => onOpenFileBrowser?.(node, triggerRef.current, "docker")}>
            <HardDrive className="mr-2 size-4" aria-hidden />
            {t("nodes.tabDockerVolumes")}
          </DropdownMenuItem>
        ) : null}
        {isAdmin ? (
          <DropdownMenuItem onClick={() => openEditDialog(node, triggerRef.current)}>
            <Wrench className="mr-2 size-4" aria-hidden />
            {t("nodes.editNode")}
          </DropdownMenuItem>
        ) : null}
        {isAdmin && onMigrate ? (
          <DropdownMenuItem onClick={() => onMigrate(node)}>
            <ArrowRightLeft className="mr-2 size-4" aria-hidden />
            {t("nodes.migrateShort")}
          </DropdownMenuItem>
        ) : null}
        {isAdmin ? <DropdownMenuSeparator /> : null}
        {isAdmin ? (
          <DropdownMenuItem
            className="text-destructive focus:text-destructive"
            onClick={() => onDeleteNode(node)}
          >
            <Trash2 className="mr-2 size-4" aria-hidden />
            {t("nodes.deleteNode")}
          </DropdownMenuItem>
        ) : null}
      </DropdownMenuContent>
    </DropdownMenu>
  ) : null;

  if (layout === "row") {
    return (
      <div
        className={cn(
          "flex flex-wrap items-center justify-end gap-1.5",
          canOperateNodes && "min-w-[17.75rem]",
        )}
      >
        {canOperateNodes ? (
          <div className="flex min-w-0 flex-wrap items-center justify-end gap-1">
            <Button
              variant="outline"
              size="sm"
              className={actionButtonClass}
              aria-label={t("nodes.testConnectionAriaLabel", { name: node.name })}
              title={t("nodes.testConnection")}
              data-node-test-connection={node.id}
              onClick={() => void onTestNode(node)}
              disabled={testing}
            >
              {testing
                ? <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden />
                : <Activity className="size-3.5 shrink-0" aria-hidden />}
              {t("nodes.testConnection")}
            </Button>
            <Button
              size="sm"
              variant="outline"
              className={actionButtonClass}
              aria-label={t("nodes.createBackupAriaLabel", { name: node.name })}
              onClick={() => onCreateBackup(node.id)}
            >
              {t("nodes.createBackup")}
            </Button>
            <Button
              size="sm"
              variant="outline"
              className={cn(
                actionButtonClass,
                "border-warning/50 text-[hsl(var(--warning-text))] hover:bg-warning/10",
              )}
              disabled={emergencyRunning}
              onClick={() => onEmergencyBackup?.(node.id, node.name)}
              aria-label={t("nodes.emergencyBackup")}
              title={t("nodes.emergencyBackupTooltip")}
            >
              {emergencyRunning
                ? <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden />
                : <ShieldAlert className="size-3.5 shrink-0" aria-hidden />}
              {t("nodes.emergencyBackupShort")}
            </Button>
          </div>
        ) : null}

        <div className="flex shrink-0 items-center gap-1">
          <Button
            variant="ghost"
            size="icon"
            className={iconButtonClass}
            aria-label={t("nodes.viewLogsAriaLabel", { name: node.name })}
            title={t("nodes.viewLogs")}
            asChild
          >
            <Link to={`/app/logs?node=${encodeURIComponent(node.name)}`}>
              <Terminal className="size-4" aria-hidden />
            </Link>
          </Button>
          {isAdmin ? (
            <Button
              variant="ghost"
              size="icon"
              className={iconButtonClass}
              aria-label={t("nodes.editNodeAriaLabel", { name: node.name })}
              title={t("nodes.editNode")}
              data-node-edit-trigger={node.id}
              onClick={(event) => openEditDialog(node, event.currentTarget)}
            >
              <Wrench className="size-4" aria-hidden />
            </Button>
          ) : null}
          {overflowMenu}
        </div>
      </div>
    );
  }

  return (
    <div className="flex min-w-0 flex-col items-stretch gap-1.5">
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-1.5">
        <div className="flex min-w-0 flex-wrap items-center gap-1">
          {canOperateNodes ? (
            <Button
              variant="outline"
              size="sm"
              className={actionButtonClass}
              aria-label={t("nodes.testConnectionAriaLabel", { name: node.name })}
              title={t("nodes.testConnection")}
              data-node-test-connection={node.id}
              onClick={() => void onTestNode(node)}
              disabled={testing}
            >
              {testing
                ? <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden />
                : <Activity className="size-3.5 shrink-0" aria-hidden />}
              {t("nodes.testConnection")}
            </Button>
          ) : null}
          <Button
            variant="ghost"
            size="sm"
            className={cn(actionButtonClass, "text-muted-foreground hover:bg-accent hover:text-foreground")}
            aria-label={t("nodes.viewLogsAriaLabel", { name: node.name })}
            title={t("nodes.viewLogs")}
            asChild
          >
            <Link to={`/app/logs?node=${encodeURIComponent(node.name)}`}>
              <Terminal className="size-3.5 shrink-0" aria-hidden />
              {t("nodes.viewLogs")}
            </Link>
          </Button>
          {isAdmin ? (
            <Button
              variant="ghost"
              size="sm"
              className={cn(actionButtonClass, "text-muted-foreground hover:bg-accent hover:text-foreground")}
              aria-label={t("nodes.editNodeAriaLabel", { name: node.name })}
              title={t("nodes.editNode")}
              data-node-edit-trigger={node.id}
              onClick={(event) => openEditDialog(node, event.currentTarget)}
            >
              <Wrench className="size-3.5 shrink-0" aria-hidden />
              {t("nodes.editNode")}
            </Button>
          ) : null}
        </div>

        {overflowMenu}
      </div>

      {canOperateNodes ? (
        <div className="flex min-w-0 flex-wrap items-center gap-1.5 border-t border-border/60 pt-1.5">
          <Button
            size="sm"
            variant="outline"
            className={cn(actionButtonClass, "px-2.5")}
            aria-label={t("nodes.createBackupAriaLabel", { name: node.name })}
            onClick={() => onCreateBackup(node.id)}
          >
            {t("nodes.createBackup")}
          </Button>
          <Button
            size="sm"
            variant="outline"
            className="min-h-8 h-auto gap-1 border-warning/50 px-2.5 py-1 text-left text-xs leading-tight text-[hsl(var(--warning-text))] hover:bg-warning/10"
            disabled={emergencyRunning}
            onClick={() => onEmergencyBackup?.(node.id, node.name)}
            title={t("nodes.emergencyBackupTooltip")}
          >
            {emergencyRunning
              ? <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden />
              : <ShieldAlert className="size-3.5 shrink-0" aria-hidden />}
            {t("nodes.emergencyBackup")}
          </Button>
        </div>
      ) : null}
    </div>
  );
}
