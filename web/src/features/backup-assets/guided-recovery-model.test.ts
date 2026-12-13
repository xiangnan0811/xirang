import { describe, expect, it } from "vitest";

import { guidedAppAccess } from "./guided-recovery-model";

const kuma = "louislam/uptime-kuma:1";
const port = (hostIp: string | null, hostPort = 3001, containerPort = 3001) => ({ hostIp, hostPort, containerPort });

describe("guidedAppAccess", () => {
  it.each([
    ["the node address for a wildcard bind", port("0.0.0.0"), "nas.example.lan", "http://nas.example.lan:3001/"],
    ["the node address for an unrecorded bind", port(null, 8080), "10.0.0.9", "http://10.0.0.9:8080/"],
    ["a specific bind address over the node address", port("192.168.1.20"), "10.0.0.9", "http://192.168.1.20:3001/"],
    ["a bracketed IPv6 bind", port("2001:db8::7"), null, "http://[2001:db8::7]:3001/"],
  ])("links %s", (_label, binding, nodeHost, url) => {
    expect(guidedAppAccess(`docker.io/${kuma}`, binding, nodeHost, true)).toEqual({ kind: "link", url });
  });

  it.each([
    ["a bare node name", "nas-east"],
    ["localhost", "localhost"],
    ["a link-local address", "169.254.1.1"],
    ["a numeric-looking name", "10.0.9"],
    ["a scheme or credentials", "http://evil@10.0.0.9"],
    ["an address with a port", "10.0.0.9:22"],
    ["an IPv6 wildcard", "::"],
  ])("refuses %s as the node address", (_label, nodeHost) => {
    expect(guidedAppAccess(kuma, port("0.0.0.0"), nodeHost, true)).toEqual({ kind: "no_address", port: 3001 });
  });

  it("never links before readiness is confirmed, nor a port bound to the node itself", () => {
    expect(guidedAppAccess(kuma, port("0.0.0.0"), "10.0.0.9", false)).toEqual({ kind: "pending", port: 3001 });
    expect(guidedAppAccess(kuma, port("127.0.0.1"), "10.0.0.9", true)).toEqual({ kind: "local", port: 3001 });
    expect(guidedAppAccess(kuma, port("::1"), "10.0.0.9", true)).toEqual({ kind: "local", port: 3001 });
  });

  it("suggests nothing for ports or images not known to serve plain HTTP", () => {
    expect(guidedAppAccess("postgres:16", port("0.0.0.0", 5432, 5432), "10.0.0.9", true)).toBeNull();
    expect(guidedAppAccess(kuma, port("0.0.0.0", 9000, 9000), "10.0.0.9", true)).toBeNull();
    expect(guidedAppAccess("evil/louislam/uptime-kuma:1", port("0.0.0.0"), "10.0.0.9", true)).toBeNull();
    expect(guidedAppAccess(null, port("0.0.0.0"), "10.0.0.9", true)).toBeNull();
  });
});
