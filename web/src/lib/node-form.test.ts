import { describe, expect, it } from "vitest";
import { nodeHostErrorKey, suggestBackupDir } from "./node-form";

describe("nodeHostErrorKey", () => {
  it.each(["10.0.0.8", "nas.local", "2001:db8::10", "2001:DB8:0:0:0:0:0:10", "fd00::5", " 192.0.2.4 "])(
    "accepts %s",
    (host) => expect(nodeHostErrorKey(host)).toBeNull(),
  );

  it.each([
    "localhost", "LOCALHOST", "localhost.localdomain", "nas.localhost",
    "127.0.0.1", "127.8.9.1", "127.1", "::1", "0:0:0:0:0:0:0:1", "::ffff:127.0.0.1",
  ])("refuses the service's own address %s", (host) => {
    expect(nodeHostErrorKey(host)).toBe("nodeEditor.validation.hostLoopback");
  });

  it.each([
    ["", "nodeEditor.validation.hostRequired"],
    ["[2001:db8::10]", "nodeEditor.validation.hostBrackets"],
    ["[2001:db8::10]:22", "nodeEditor.validation.hostBrackets"],
    ["10.0.0.8:22", "nodeEditor.validation.hostInvalid"],
    ["nas local", "nodeEditor.validation.hostInvalid"],
    ["ssh://nas", "nodeEditor.validation.hostInvalid"],
    ["2001:db8::zz", "nodeEditor.validation.hostInvalid"],
    ["0.0.0.0", "nodeEditor.validation.hostReserved"],
    ["::", "nodeEditor.validation.hostReserved"],
    ["169.254.1.1", "nodeEditor.validation.hostReserved"],
    ["fe80::1", "nodeEditor.validation.hostReserved"],
    ["224.0.0.1", "nodeEditor.validation.hostReserved"],
    ["ff02::1", "nodeEditor.validation.hostReserved"],
  ])("explains why %s cannot be used", (host, key) => {
    expect(nodeHostErrorKey(host)).toBe(key);
  });
});

describe("suggestBackupDir", () => {
  it("keeps the established ID of an ASCII name", () => {
    expect(suggestBackupDir("Edge 01")).toBe("edge-01");
  });

  it("gives a Chinese name a stable ID of its own", () => {
    const album = suggestBackupDir("相册-01");
    expect(album).toMatch(/^01-[0-9a-f]{8}$/);
    expect(suggestBackupDir("相册-01")).toBe(album);
    expect(suggestBackupDir("文档-01")).not.toBe(album);
    expect(suggestBackupDir("家庭相册")).toMatch(/^node-[0-9a-f]{8}$/);
  });

  it("suggests nothing for a blank name", () => {
    expect(suggestBackupDir("  ")).toBe("");
  });
});
