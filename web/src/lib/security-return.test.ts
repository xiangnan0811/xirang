import { beforeEach, describe, expect, it } from "vitest";

import { bumpAuthSessionGeneration, clearAuthTransitionBarrier } from "@/lib/api/core";

import {
  carrySecurityReturn,
  claimSecurityReturn,
  clearSecurityReturn,
  rememberSecurityReturn,
  stepUpReturnLocation,
  takeSecurityReturn,
} from "./security-return";

const target = "/app/nodes?nodeId=7";
const returnTo = "/app/nodes";
const identity = { userId: 7, role: "admin" as const };

function rememberNode() {
  rememberSecurityReturn({ target, returnTo, ...identity });
}

/** What the auth provider runs for a successful activation of the same identity. */
function activate() {
  carrySecurityReturn(bumpAuthSessionGeneration);
  carrySecurityReturn(bumpAuthSessionGeneration, { id: identity.userId, role: identity.role });
}

describe("security return", () => {
  beforeEach(() => {
    clearAuthTransitionBarrier();
    clearSecurityReturn();
  });

  it("builds a location only for a valid id on its own page", () => {
    expect(stepUpReturnLocation("/app/nodes", { kind: "node", id: 7 })).toBe("/app/nodes?nodeId=7");
    expect(stepUpReturnLocation("/app/ssh-keys", { kind: "key", id: 4 })).toBe("/app/ssh-keys?keyId=4");
    expect(stepUpReturnLocation("/app/ssh-keys", { kind: "node", id: 7 })).toBeNull();
    expect(stepUpReturnLocation("/app/tasks", { kind: "node", id: 7 })).toBeNull();
    for (const id of [0, -1, 1.5, Number.NaN]) expect(stepUpReturnLocation("/app/nodes", { kind: "node", id })).toBeNull();
  });

  it("hands an activated location out once", () => {
    rememberNode();
    claimSecurityReturn(returnTo, "visit");
    activate();
    expect(takeSecurityReturn(7, "admin")).toBe(target);
    expect(takeSecurityReturn(7, "admin")).toBeNull();
  });

  it("gives nothing before an activation has succeeded, however often one was begun", () => {
    for (const attempts of [0, 1, 2]) {
      rememberNode();
      claimSecurityReturn(returnTo, "visit");
      for (let attempt = 0; attempt < attempts; attempt += 1) carrySecurityReturn(bumpAuthSessionGeneration);
      expect(takeSecurityReturn(7, "admin")).toBeNull();
    }
  });

  it("survives a rejected attempt followed by a successful one", () => {
    rememberNode();
    claimSecurityReturn(returnTo, "visit");
    carrySecurityReturn(bumpAuthSessionGeneration);
    activate();
    expect(takeSecurityReturn(7, "admin")).toBe(target);
  });

  it.each([
    ["another user", 8, "admin"],
    ["another role", 7, "operator"],
    ["no identity", null, null],
  ] as const)("gives nothing to %s, then nothing to the owner either", (_label, userId, role) => {
    rememberNode();
    claimSecurityReturn(returnTo, "visit");
    activate();
    expect(takeSecurityReturn(userId, role)).toBeNull();
    expect(takeSecurityReturn(7, "admin")).toBeNull();
  });

  it("drops the location when the session generation moves on", () => {
    rememberNode();
    claimSecurityReturn(returnTo, "visit");
    activate();
    bumpAuthSessionGeneration();
    expect(takeSecurityReturn(7, "admin")).toBeNull();
  });

  it("refuses a claim for another page or without a return path", () => {
    for (const path of ["/app/ssh-keys", undefined]) {
      rememberNode();
      claimSecurityReturn(path, "visit");
      activate();
      expect(takeSecurityReturn(7, "admin")).toBeNull();
    }
  });

  it("survives an immediate remount of the same visit", async () => {
    rememberNode();
    claimSecurityReturn(returnTo, "visit")();
    claimSecurityReturn(returnTo, "visit");
    await Promise.resolve();
    activate();
    expect(takeSecurityReturn(7, "admin")).toBe(target);
  });

  it("forgets the location once the visit is over", async () => {
    rememberNode();
    claimSecurityReturn(returnTo, "visit")();
    await Promise.resolve();
    claimSecurityReturn(returnTo, "visit");
    activate();
    expect(takeSecurityReturn(7, "admin")).toBeNull();
  });

  it("is not claimable by a second visit", () => {
    rememberNode();
    claimSecurityReturn(returnTo, "visit");
    claimSecurityReturn(returnTo, "later visit");
    activate();
    expect(takeSecurityReturn(7, "admin")).toBeNull();
  });

  it("drops the location when another identity is installed", () => {
    for (const installed of [{ id: 8, role: "admin" }, { id: 7, role: "operator" }] as const) {
      rememberNode();
      claimSecurityReturn(returnTo, "visit");
      carrySecurityReturn(bumpAuthSessionGeneration, installed);
      expect(takeSecurityReturn(7, "admin")).toBeNull();
    }
  });

  it("never carries a location no visit has claimed", () => {
    rememberNode();
    carrySecurityReturn(bumpAuthSessionGeneration);
    claimSecurityReturn(returnTo, "visit");
    activate();
    expect(takeSecurityReturn(7, "admin")).toBeNull();
  });
});
