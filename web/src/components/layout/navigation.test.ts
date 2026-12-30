import { describe, expect, it } from "vitest";
import {
  getExpandedNavItems,
  getVisibleNavItems,
  groupNavItems,
  isExpandedNavItemActive,
  navItems,
} from "./navigation";

  it.each([
    ["admin", ["/app/backups/data", "/app/backups/overview", "/app/backups/recovery"]],
    ["operator", ["/app/backups/data", "/app/backups/overview", "/app/backups/recovery"]],
    ["viewer", ["/app/backups/overview", "/app/backups/recovery"]],
    [null, ["/app/backups/overview", "/app/backups/recovery"]],
  ] as const)("expands the backup pages open to %s and marks only the current one", (role, paths) => {
    const pages = getExpandedNavItems(role).filter((item) => item.path.startsWith("/app/backups"));
    expect(pages.map((item) => item.path)).toEqual(paths);
    expect(pages.filter((item) => isExpandedNavItemActive(item, "/app/backups/recovery/")).map((item) => item.path))
      .toEqual(["/app/backups/recovery"]);
    expect(getExpandedNavItems(role).some((item) => item.path === "/app/audit")).toBe(role === "admin");
  });

  it.each(["operator", "viewer", null] as const)("hides audit for %s", (role) => {
    expect(getVisibleNavItems(role).some((item) => item.path === "/app/audit")).toBe(false);
  });

  it.each([
    ["admin", "/app/backups/data"],
    ["operator", "/app/backups/data"],
    ["viewer", "/app/backups/overview"],
    [null, "/app/backups/overview"],
  ] as const)("routes %s to its permitted backup entry", (role, path) => {
    expect(getVisibleNavItems(role).find((item) => item.titleKey === "nav.backups")?.path).toBe(path);
    expect(navItems.find((item) => item.titleKey === "nav.backups")?.path).toBe("/app/backups/data");
  });

describe("getVisibleNavItems", () => {
  it("does not keep a dashboards navigation entry", () => {
    expect(navItems.some((item) => item.path === "/app/dashboards")).toBe(false);
    expect(getVisibleNavItems("admin").some((item) => item.path === "/app/dashboards")).toBe(false);
  });

  it("keeps exactly one Backups navigation entry", () => {
    const backupItems = navItems.filter((item) => item.path.startsWith("/app/backups"));
    expect(backupItems).toHaveLength(1);
    expect(backupItems[0]?.path).toBe("/app/backups/data");
  });

  it("keeps app credential management admin-only", () => {
    expect(getVisibleNavItems("admin").some((item) => item.path === "/app/credentials")).toBe(true);
    expect(getVisibleNavItems("operator").some((item) => item.path === "/app/credentials")).toBe(false);
    expect(getVisibleNavItems("viewer").some((item) => item.path === "/app/credentials")).toBe(false);
  });

  it("keeps automation rule management admin-only", () => {
    expect(getVisibleNavItems("admin").some((item) => item.path === "/app/automation-rules")).toBe(true);
    expect(getVisibleNavItems("operator").some((item) => item.path === "/app/automation-rules")).toBe(false);
    expect(getVisibleNavItems("viewer").some((item) => item.path === "/app/automation-rules")).toBe(false);
  });

  it("keeps credential audit navigation admin-only", () => {
    expect(getVisibleNavItems("admin").some((item) => item.path === "/app/credential-audit")).toBe(true);
    expect(getVisibleNavItems("operator").some((item) => item.path === "/app/credential-audit")).toBe(false);
    expect(getVisibleNavItems("viewer").some((item) => item.path === "/app/credential-audit")).toBe(false);
  });

  it("keeps credential access grant navigation admin-only", () => {
    expect(getVisibleNavItems("admin").some((item) => item.path === "/app/credential-access-grants")).toBe(true);
    expect(getVisibleNavItems("operator").some((item) => item.path === "/app/credential-access-grants")).toBe(false);
    expect(getVisibleNavItems("viewer").some((item) => item.path === "/app/credential-access-grants")).toBe(false);
  });

  it("assigns a distinct icon to every navigation entry including credential views", () => {
    const icons = navItems.map((item) => item.icon);
    expect(new Set(icons).size).toBe(navItems.length);
  });

  it("groups navigation items in canonical order and separates pinned items", () => {
    const { groups, pinned } = groupNavItems(getVisibleNavItems("admin").filter((item) => item.mobileTab !== true));
    expect(groups.map((group) => group.key)).toEqual(["operate", "automate", "observe"]);
    expect(groups.find((group) => group.key === "automate")?.items.some((item) => item.titleKey === "nav.backups")).toBe(true);
    expect(pinned.map((item) => item.path)).toEqual(["/app/settings"]);
    expect(navItems.filter((item) => item.mobileTab === true).map((item) => item.path)).toEqual([
      "/app/overview",
      "/app/nodes",
      "/app/tasks",
      "/app/logs",
    ]);
  });

  it.each([
    ["admin", ["/app/backups/data", "/app/backups/overview", "/app/backups/recovery"]],
    ["operator", ["/app/backups/data", "/app/backups/overview", "/app/backups/recovery"]],
    ["viewer", ["/app/backups/overview", "/app/backups/recovery"]],
    [null, ["/app/backups/overview", "/app/backups/recovery"]],
  ] as const)("places expanded backup entries in the first group for %s", (role, expectedPaths) => {
    const { groups, pinned } = groupNavItems(getExpandedNavItems(role).filter((item) => item.mobileTab !== true));
    expect(groups.map((group) => group.key)).toEqual(["backup", "operate", "automate", "observe"]);
    expect(groups[0]?.items.map((item) => item.path)).toEqual(expectedPaths);
    expect(groups.find((group) => group.key === "automate")?.items.some((item) => item.path.startsWith("/app/backups"))).toBe(false);
    expect(pinned.map((item) => item.path)).toEqual(["/app/settings"]);
  });
});
