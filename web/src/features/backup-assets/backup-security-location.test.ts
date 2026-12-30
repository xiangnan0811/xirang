import { describe, expect, it } from "vitest";

import { parseBackupAssetsRoute } from "./backup-assets-route-state";
import { backupSecurityLocation } from "./backup-security-location";

const DATA = "/app/backups/data";
const RECOVERY = "/app/backups/recovery";
const repositoryId = "a".repeat(32);
const recoveryPointId = "b".repeat(32);
const parentEntryId = "c".repeat(64);
const entryId = "d".repeat(64);
const planId = "e".repeat(32);
const jobId = "f".repeat(32);
const point = `recoveryPointId=${recoveryPointId}`;

/** Query of the location, which must itself be a valid route of the same page. */
function returnQuery(pathname: string, query: string, hash = "") {
  const href = backupSecurityLocation(pathname, `?${query}`, hash);
  if (href === null) return null;
  const url = new URL(href, "https://xirang.test");
  expect(url.pathname).toBe(pathname);
  expect(parseBackupAssetsRoute(url.pathname, url.search).status).toBe("valid");
  return Object.fromEntries(url.searchParams);
}

describe("backupSecurityLocation", () => {
  it("returns an open file to its metadata, without its preview, export dialog or list settings", () => {
    expect(returnQuery(
      DATA,
      `repositoryId=${repositoryId}&${point}&parentEntryId=${parentEntryId}&entryId=${entryId}&exportJobId=${jobId}&layout=grid&sort=size&direction=desc`,
    )).toEqual({ repositoryId, recoveryPointId, parentEntryId, entryId, inspectorTab: "metadata" });
  });

  it("leaves a search behind and keeps only the source it was run on", () => {
    expect(returnQuery(DATA, `view=search&repositoryId=${repositoryId}&${point}`)).toEqual({ repositoryId, recoveryPointId });
    expect(returnQuery(DATA, "view=search&scope=all_retained")).toBeNull();
  });

  it("keeps the read-only progress of a guided restore with a confirmed job", () => {
    expect(returnQuery(RECOVERY, `${point}&planId=${planId}&jobId=${jobId}&guided=1`))
      .toEqual({ recoveryPointId, planId, jobId, guided: "1" });
  });

  it.each([
    ["a controlled plan", `planId=${planId}`],
    ["a controlled plan with a job", `planId=${planId}&jobId=${jobId}`],
    ["a guided plan without a confirmed job", `planId=${planId}&guided=1`],
  ])("drops %s but keeps its task and point", (_label, handles) => {
    expect(returnQuery(RECOVERY, `taskId=7&${point}&${handles}`)).toEqual({ taskId: "7", recoveryPointId });
  });

  it.each([
    ["a hash", DATA, `${point}`, "#entry"],
    ["an invalid handle", DATA, "recoveryPointId=../secret", ""],
    ["a bare page", DATA, "layout=grid", ""],
    ["the overview", "/app/backups/overview", "", ""],
    ["another page", "/app/tasks", "", ""],
  ])("has no precise location for %s", (_label, pathname, query, hash) => {
    expect(backupSecurityLocation(pathname, query === "" ? "" : `?${query}`, hash)).toBeNull();
  });
});
