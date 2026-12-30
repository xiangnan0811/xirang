import {
  ArchiveRestore,
  Bell,
  ClipboardList,
  FileSearch,
  FileText,
  Gauge,
  HardDrive,
  KeyRound,
  LayoutDashboard,
  ListChecks,
  LockKeyhole,
  Monitor,
  Server,
  Settings,
  ShieldCheck,
  Timer,
  Zap,
  type LucideIcon
} from "lucide-react";

import type { UserRecord } from "@/types/domain";
import {
  BACKUP_FILES_PATH,
  backupEntryPath,
  backupFilesHref,
  canAccessBackupData,
  isNavPathActive,
  normalizeAppPathname,
} from "@/lib/backup-navigation";

export type NavGroup = "backup" | "operate" | "automate" | "observe" | "pinned";

export type NavItem = {
  titleKey: string;
  /** One line telling this entry apart from similarly named ones where there is room for it. */
  descriptionKey?: string;
  path: string;
  icon: LucideIcon;
  group: NavGroup;
  mobileTab?: boolean;
  adminOnly?: boolean;
};

export const navGroups: { key: Exclude<NavGroup, "pinned">; labelKey: string }[] = [
  { key: "backup", labelKey: "nav.group.backup" },
  { key: "operate", labelKey: "nav.group.operate" },
  { key: "automate", labelKey: "nav.group.automate" },
  { key: "observe", labelKey: "nav.group.observe" },
];

export const navItems: NavItem[] = [
  {
    titleKey: "nav.overview",
    path: "/app/overview",
    icon: LayoutDashboard,
    group: "operate",
    mobileTab: true
  },
  {
    titleKey: "nav.nodes",
    path: "/app/nodes",
    icon: Server,
    group: "operate",
    mobileTab: true
  },
  {
    titleKey: "nav.sshKeys",
    path: "/app/ssh-keys",
    icon: KeyRound,
    group: "operate",
    mobileTab: false
  },
  {
    titleKey: "nav.policies",
    path: "/app/policies",
    icon: ListChecks,
    group: "automate",
    mobileTab: false
  },
  {
    titleKey: "nav.backups",
    path: BACKUP_FILES_PATH,
    icon: HardDrive,
    group: "automate",
    mobileTab: false
  },
  {
    titleKey: "nav.tasks",
    path: "/app/tasks",
    icon: ClipboardList,
    group: "automate",
    mobileTab: true
  },
  {
    titleKey: "nav.automationRules",
    path: "/app/automation-rules",
    icon: Zap,
    group: "automate",
    mobileTab: false,
    adminOnly: true
  },
  {
    titleKey: "nav.logs",
    path: "/app/logs",
    icon: Monitor,
    group: "observe",
    mobileTab: true
  },
  {
    titleKey: "nav.alertCenter",
    path: "/app/notifications",
    icon: Bell,
    group: "observe",
    mobileTab: false
  },
  {
    titleKey: "nav.audit",
    descriptionKey: "nav.auditDesc",
    path: "/app/audit",
    icon: FileSearch,
    group: "observe",
    mobileTab: false,
    adminOnly: true
  },
  {
    titleKey: "nav.credentialAudit",
    descriptionKey: "nav.credentialAuditDesc",
    path: "/app/credential-audit",
    icon: ShieldCheck,
    group: "observe",
    mobileTab: false,
    adminOnly: true
  },
  {
    titleKey: "nav.credentialGrants",
    descriptionKey: "nav.credentialGrantsDesc",
    path: "/app/credential-access-grants",
    icon: Timer,
    group: "observe",
    mobileTab: false,
    adminOnly: true
  },
  {
    titleKey: "nav.reports",
    path: "/app/reports",
    icon: FileText,
    group: "observe",
    mobileTab: false
  },
  {
    titleKey: "nav.credentials",
    path: "/app/credentials",
    icon: LockKeyhole,
    group: "automate",
    mobileTab: false,
    adminOnly: true
  },
  {
    titleKey: "nav.settings",
    path: "/app/settings",
    icon: Settings,
    group: "pinned",
    mobileTab: false
  },
];

export type NavGroupSection = {
  key: Exclude<NavGroup, "pinned">;
  labelKey: string;
  items: NavItem[];
};

export function getVisibleNavItems(role: UserRecord["role"] | null): NavItem[] {
  return navItems
    .filter((item) => !item.adminOnly || role === "admin")
    .map((item) => item.path === BACKUP_FILES_PATH ? { ...item, path: backupEntryPath(role) } : item);
}

const BACKUP_SECTION_ITEMS: readonly NavItem[] = [
  { titleKey: "nav.backupFiles", path: BACKUP_FILES_PATH, icon: HardDrive, group: "backup" },
  { titleKey: "nav.backupOverview", path: "/app/backups/overview", icon: Gauge, group: "backup" },
  { titleKey: "nav.backupRecovery", path: "/app/backups/recovery", icon: ArchiveRestore, group: "backup" },
];

/**
 * Visible entries with the single backup entry replaced by its pages, for places that have no page tabs to
 * switch between them. A role that cannot browse backup files is not offered that page.
 */
export function getExpandedNavItems(role: UserRecord["role"] | null): NavItem[] {
  return getVisibleNavItems(role).flatMap((item) => item.titleKey === "nav.backups"
    ? BACKUP_SECTION_ITEMS.filter((page) => page.path !== BACKUP_FILES_PATH || canAccessBackupData(role))
    : [item]);
}

/** Expanded backup pages are siblings, so only the open one is current. */
export function isExpandedNavItemActive(item: NavItem, pathname: string): boolean {
  return BACKUP_SECTION_ITEMS.includes(item)
    ? normalizeAppPathname(pathname) === item.path
    : isNavPathActive(item.path, pathname);
}

export function groupNavItems(items: readonly NavItem[]): {
  groups: NavGroupSection[];
  pinned: NavItem[];
} {
  const groups = navGroups
    .map((group) => ({
      ...group,
      items: items.filter((item) => item.group === group.key),
    }))
    .filter((group) => group.items.length > 0);
  const pinned = items.filter((item) => item.group === "pinned");
  return { groups, pinned };
}

export { BACKUP_FILES_PATH, backupFilesHref, isNavPathActive, normalizeAppPathname };
