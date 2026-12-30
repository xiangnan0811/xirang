import { BACKUP_FILES_PATH, getExpandedNavItems } from "@/components/layout/navigation";
import type { AuthRole } from "@/context/auth-context.shared";
import { failedDeliveriesHref } from "@/lib/failed-deliveries";
import { CREATE_BACKUP_TASK_NAV_STATE } from "@/pages/tasks-page.utils";

export type PaletteEntry = {
  id: string;
  titleKey: string;
  path: string;
  /** Words people type for this entry, in both languages whatever the interface language is. */
  terms: string;
  state?: unknown;
};

/** An entry the signed-in role cannot open. It is only ever mentioned, never linked. */
export type RestrictedEntry = Pick<PaletteEntry, "titleKey" | "terms"> & { access: "admin" | "operator" };

const PAGE_TERMS: Record<string, string> = {
  "nav.overview": "概览 首页 总览 仪表盘 overview dashboard home",
  "nav.nodes": "节点 服务器 主机 机器 nodes servers hosts machines",
  "nav.sshKeys": "ssh 密钥 秘钥 公钥 keys",
  "nav.policies": "策略 备份策略 计划 定时 policies policy schedule",
  "nav.backupFiles": "备份文件 查找文件 浏览文件 下载 backup files find browse download",
  "nav.backupOverview": "备份概览 备份健康 可信度 存储 backup overview health confidence storage",
  "nav.backupRecovery": "恢复 还原 找回 备份恢复 recovery restore recover backup",
  "nav.tasks": "任务 备份任务 同步 tasks jobs backup sync",
  "nav.automationRules": "自动化 规则 automation rules",
  "nav.logs": "日志 实时日志 输出 live logs output",
  "nav.alertCenter": "告警中心 通知 告警 报警 消息 alert center alerts notifications",
  "nav.audit": "操作审计 审计 操作记录 operation audit history",
  "nav.credentialAudit": "凭据审计 凭证 审计 credential audit secrets",
  "nav.credentialGrants": "临时授权 审批 授权 temporary grants approval access",
  "nav.reports": "报告 报表 sla slo reports",
  "nav.credentials": "应用凭据 凭证 数据库 账号 密码 docker 容器 credentials database container mysql postgresql redis",
  "nav.settings": "设置 settings",
};

const SETTINGS_TABS: ReadonlyArray<{ tab: string; titleKey: string; terms: string; adminOnly?: true }> = [
  { tab: "personal", titleKey: "settings.tabs.personal", terms: "个人偏好 主题 语言 外观 preferences theme language appearance" },
  { tab: "account", titleKey: "settings.tabs.account", terms: "账户安全 密码 两步验证 恢复码 account security password 2fa totp recovery codes" },
  { tab: "channels", titleKey: "settings.tabs.channels", terms: "通知渠道 推送 邮件 钉钉 飞书 企业微信 notification channels email webhook telegram", adminOnly: true },
  { tab: "silences", titleKey: "settings.tabs.silences", terms: "静默规则 通知静默 免打扰 silences mute notifications", adminOnly: true },
  { tab: "escalation", titleKey: "escalation.tabTitle", terms: "升级策略 通知升级 值班 escalation notifications on-call", adminOnly: true },
  { tab: "users", titleKey: "settings.tabs.users", terms: "用户管理 账号 角色 权限 users accounts roles permissions", adminOnly: true },
  { tab: "system", titleKey: "settings.tabs.system", terms: "系统设置 参数 保留 system settings retention", adminOnly: true },
  { tab: "maintenance", titleKey: "settings.tabs.maintenance", terms: "系统维护 自备份 系统备份 配置导出 配置导入 maintenance self-backup snapshot export import", adminOnly: true },
];

export const DOCKER_VOLUME_TERMS = "docker 容器 数据卷 container volumes";
export const FAILED_TASK_TERMS = "失败任务 报错 出错 异常 failed tasks failures errors";

function navEntries(role: AuthRole | null): PaletteEntry[] {
  return getExpandedNavItems(role).map(({ titleKey, path }) => ({
    id: titleKey, titleKey, path, terms: PAGE_TERMS[titleKey] ?? "",
  }));
}

/** Everything the role can open, most general first. */
export function paletteEntries(role: AuthRole | null): PaletteEntry[] {
  return [
    ...navEntries(role),
    ...SETTINGS_TABS.filter((item) => !item.adminOnly || role === "admin").map(({ tab, titleKey, terms }) => ({
      id: `settings-${tab}`, titleKey, terms, path: `/app/settings?tab=${tab}`,
    })),
    ...(role === "admin" || role === "operator" ? [{
      id: "new-task",
      titleKey: "backups.newBackup",
      terms: "新建备份任务 创建 添加 new create add backup task",
      path: "/app/tasks",
      state: CREATE_BACKUP_TASK_NAV_STATE,
    }] : []),
    {
      id: "failed-deliveries",
      titleKey: "search.failedDeliveries",
      terms: "通知投递失败 失败的投递 failed notification deliveries",
      path: failedDeliveriesHref(24),
    },
  ];
}

/** What a signed-in operator or viewer may search for but not open. An unconfirmed role is told nothing. */
export function restrictedEntries(role: AuthRole | null): RestrictedEntry[] {
  if (role !== "operator" && role !== "viewer") return [];
  const open = new Set(navEntries(role).map((entry) => entry.path));
  return [
    ...navEntries("admin").filter((entry) => !open.has(entry.path)).map((entry) => ({
      titleKey: entry.titleKey,
      terms: entry.terms,
      access: entry.path === BACKUP_FILES_PATH ? "operator" as const : "admin" as const,
    })),
    ...SETTINGS_TABS.filter((item) => item.adminOnly).map(({ titleKey, terms }) => ({ titleKey, terms, access: "admin" as const })),
    ...(role === "viewer"
      ? [{ titleKey: "search.dockerVolumes", terms: DOCKER_VOLUME_TERMS, access: "operator" as const }]
      : []),
  ];
}

/** Every lowercase word must appear somewhere in the text, in any order. */
export function matchesTokens(tokens: readonly string[], ...text: Array<string | undefined>): boolean {
  const haystack = text.join(" ").toLowerCase();
  return tokens.every((token) => haystack.includes(token));
}
