import { describe, expect, it, vi } from "vitest";

import { createGuidedLaunchPreviewApi, mapGuidedLaunchPreview } from "./guided-launch-preview-api";

const planId = "1".repeat(32);
const unavailable = { status: "unavailable", reason: "invalid_product" };

describe("guided launch preview", () => {
  it("posts an empty body for the exact plan and maps every reported fact", async () => {
    const requester = vi.fn(async () => ({
      schema_version: 1, compose_available: true, ports_available: false, images_cached: true,
      available_bytes: 4096, services: ["kuma", "db"], added_later: { ignored: true },
    }));

    const product = await createGuidedLaunchPreviewApi(requester).getLaunchPreview("token", planId);

    expect(requester).toHaveBeenCalledWith(`/recovery-plans/${planId}/launch-preview`, {
      method: "POST", token: "token", signal: undefined, body: {},
    });
    expect(product).toEqual({
      status: "available",
      value: { composeAvailable: true, portsAvailable: false, imagesCached: true, availableBytes: 4096, services: ["kuma", "db"] },
    });
  });

  it("keeps facts the target did not establish unknown instead of guessing", () => {
    expect(mapGuidedLaunchPreview({ schema_version: 1, compose_available: false, ports_available: null })).toEqual({
      status: "available",
      value: { composeAvailable: false, portsAvailable: null, imagesCached: null, availableBytes: null, services: null },
    });
  });

  it.each([
    [
      "true values",
      { images_bundled: true, platform_compatible: true },
      { imagesBundled: true, platformCompatible: true },
    ],
    [
      "false values",
      { images_bundled: false, platform_compatible: false },
      { imagesBundled: false, platformCompatible: false },
    ],
    [
      "explicit null values",
      { images_bundled: null, platform_compatible: null },
      { imagesBundled: null, platformCompatible: null },
    ],
    [
      "only images_bundled present",
      { images_bundled: true },
      { imagesBundled: true },
    ],
    [
      "only platform_compatible present",
      { platform_compatible: false },
      { platformCompatible: false },
    ],
  ])("maps optional F22 fields for %s strictly", (_label, input, expected) => {
    expect(mapGuidedLaunchPreview({ schema_version: 1, compose_available: true, ...input })).toEqual({
      status: "available",
      value: {
        composeAvailable: true,
        portsAvailable: null,
        imagesCached: null,
        availableBytes: null,
        services: null,
        ...expected,
      },
    });
  });

  it.each([
    ["a missing Compose answer", { schema_version: 1 }],
    ["another schema", { schema_version: 2, compose_available: true }],
    ["a non-boolean port fact", { schema_version: 1, compose_available: true, ports_available: "yes" }],
    ["a non-boolean images_bundled", { schema_version: 1, compose_available: true, images_bundled: "true" }],
    ["a numeric images_bundled", { schema_version: 1, compose_available: true, images_bundled: 1 }],
    ["a non-boolean platform_compatible", { schema_version: 1, compose_available: true, platform_compatible: "false" }],
    ["a numeric platform_compatible", { schema_version: 1, compose_available: true, platform_compatible: 0 }],
    ["negative free space", { schema_version: 1, compose_available: true, available_bytes: -1 }],
    ["an unsafe service name", { schema_version: 1, compose_available: true, services: ["kuma\u001b[31m"] }],
    ["duplicate services", { schema_version: 1, compose_available: true, services: ["kuma", "kuma"] }],
    ["a non-object", null],
  ])("treats %s as unusable", (_label, raw) => {
    expect(mapGuidedLaunchPreview(raw)).toEqual(unavailable);
  });

  it("refuses to ask about anything but an opaque plan id", async () => {
    const requester = vi.fn();
    await expect(createGuidedLaunchPreviewApi(requester).getLaunchPreview("token", "../plans")).rejects.toThrow();
    expect(requester).not.toHaveBeenCalled();
  });

  it("rejects missing, expanded or ambiguous bridge ownership, including permissions without ports", () => {
    const base = { schema_version: 1, compose_available: true };
    const port = { service: "web", host_ip: "", host_port: 8080, container_port: 80, protocol: "tcp" };
    const preview = { ...base, application_ports: [port, { ...port, host_port: 8081 }, { ...port, service: "api", host_port: 8082 }] };
    expect(mapGuidedLaunchPreview({ ...preview, application_bridge_services: ["api", "web"] }).status).toBe("available");
    for (const services of [undefined, null, "web", [], ["web"], ["web", "api"], ["api", "api"], ["api", "db", "web"]]) {
      expect(mapGuidedLaunchPreview({ ...preview, application_bridge_services: services })).toEqual(unavailable);
    }
    expect(mapGuidedLaunchPreview(preview)).toEqual(unavailable);
    expect(mapGuidedLaunchPreview({ ...base, application_ports: [] })).toEqual(unavailable);
    expect(mapGuidedLaunchPreview({ ...base, application_bridge_services: [] })).toEqual(unavailable);
  });

  it("omits applicationPorts when absent and maps empty or valid split application_ports", () => {
    const absent = mapGuidedLaunchPreview({ schema_version: 1, compose_available: true });
    expect(absent.status).toBe("available");
    expect(absent.status === "available" && Object.hasOwn(absent.value, "applicationPorts")).toBe(false);

    expect(mapGuidedLaunchPreview({ schema_version: 1, compose_available: true, application_ports: [], application_bridge_services: [] })).toEqual({
      status: "available",
      value: {
        composeAvailable: true,
        portsAvailable: null,
        imagesCached: null,
        availableBytes: null,
        services: null,
        applicationPorts: [],
      },
    });

    const maxService = "a".repeat(255);
    const mapped = mapGuidedLaunchPreview({
      schema_version: 1,
      compose_available: true,
      application_bridge_services: [maxService, "api_v2", "edge-1", "embed", "fullv6", "gw.1", "mapped", "web"],
      application_ports: [
        { service: "web", host_ip: "", host_port: 8080, container_port: 80, protocol: "tcp" },
        { service: "api_v2", host_ip: "127.0.0.1", host_port: 18080, container_port: 8080, protocol: "udp" },
        { service: "gw.1", host_ip: "::1", host_port: 65535, container_port: 443, protocol: "tcp" },
        { service: "edge-1", host_ip: "2001:db8::1", host_port: 1, container_port: 8443, protocol: "tcp" },
        { service: "mapped", host_ip: "::ffff:192.0.2.128", host_port: 9000, container_port: 9000, protocol: "udp" },
        { service: "fullv6", host_ip: "2001:0db8:0000:0000:0000:0000:0000:0001", host_port: 7000, container_port: 7000, protocol: "tcp" },
        { service: "embed", host_ip: "1:2:3:4:5:6:192.0.2.1", host_port: 7001, container_port: 7001, protocol: "tcp" },
        { service: maxService, host_ip: "0.0.0.0", host_port: 3000, container_port: 3000, protocol: "tcp" },
      ],
    });
    expect(mapped).toEqual({
      status: "available",
      value: {
        composeAvailable: true,
        portsAvailable: null,
        imagesCached: null,
        availableBytes: null,
        services: null,
        applicationPorts: [
          { service: "web", hostIp: "", hostPort: 8080, containerPort: 80, protocol: "tcp" },
          { service: "api_v2", hostIp: "127.0.0.1", hostPort: 18080, containerPort: 8080, protocol: "udp" },
          { service: "gw.1", hostIp: "::1", hostPort: 65535, containerPort: 443, protocol: "tcp" },
          { service: "edge-1", hostIp: "2001:db8::1", hostPort: 1, containerPort: 8443, protocol: "tcp" },
          { service: "mapped", hostIp: "::ffff:192.0.2.128", hostPort: 9000, containerPort: 9000, protocol: "udp" },
          { service: "fullv6", hostIp: "2001:0db8:0000:0000:0000:0000:0000:0001", hostPort: 7000, containerPort: 7000, protocol: "tcp" },
          { service: "embed", hostIp: "1:2:3:4:5:6:192.0.2.1", hostPort: 7001, containerPort: 7001, protocol: "tcp" },
          { service: maxService, hostIp: "0.0.0.0", hostPort: 3000, containerPort: 3000, protocol: "tcp" },
        ],
      },
    });
  });

  const validPort = { service: "web", host_ip: "127.0.0.1", host_port: 8080, container_port: 80, protocol: "tcp" };

  it.each([
    ["null application_ports", null],
    ["undefined application_ports", undefined],
    ["non-array application_ports", {}],
    ["more than 256 ports", Array.from({ length: 257 }, () => validPort)],
    ["non-object entry", ["web:8080:80"]],
    ["unknown entry property", [{ ...validPort, extra: true }]],
    ["toString-keyed extra property", [{ ...validPort, toString: "x" }]],
    ["missing service", [{ host_ip: "", host_port: 80, container_port: 80, protocol: "tcp" }]],
    ["missing host_ip", [{ service: "web", host_port: 80, container_port: 80, protocol: "tcp" }]],
    ["missing host_port", [{ service: "web", host_ip: "", container_port: 80, protocol: "tcp" }]],
    ["missing container_port", [{ service: "web", host_ip: "", host_port: 80, protocol: "tcp" }]],
    ["missing protocol", [{ service: "web", host_ip: "", host_port: 80, container_port: 80 }]],
    ["empty service", [{ ...validPort, service: "" }]],
    ["invalid service", [{ ...validPort, service: "-web" }]],
    ["service with control char", [{ ...validPort, service: "web\n" }]],
    ["service longer than 255 chars", [{ ...validPort, service: "a".repeat(256) }]],
    ["null host_ip", [{ ...validPort, host_ip: null }]],
    ["hostname host_ip", [{ ...validPort, host_ip: "localhost" }]],
    ["bracketed IPv6 host_ip", [{ ...validPort, host_ip: "[::1]" }]],
    ["zoned IPv6 host_ip", [{ ...validPort, host_ip: "fe80::1%eth0" }]],
    ["IPv4 with leading zero", [{ ...validPort, host_ip: "01.02.03.04" }]],
    ["short IPv4", [{ ...validPort, host_ip: "127.1" }]],
    ["out-of-range IPv4", [{ ...validPort, host_ip: "256.0.0.1" }]],
    ["IPv4 with port", [{ ...validPort, host_ip: "127.0.0.1:80" }]],
    ["whitespace host_ip", [{ ...validPort, host_ip: " 127.0.0.1" }]],
    ["double compressed IPv6", [{ ...validPort, host_ip: "1::2::3" }]],
    ["too many IPv6 groups", [{ ...validPort, host_ip: "1:2:3:4:5:6:7:8::" }]],
    ["trailing IPv4 before ::", [{ ...validPort, host_ip: "1.2.3.4::" }]],
    ["invalid IPv6 triple colon", [{ ...validPort, host_ip: ":::" }]],
    ["zero host_port", [{ ...validPort, host_port: 0 }]],
    ["host_port over 65535", [{ ...validPort, host_port: 65536 }]],
    ["fractional host_port", [{ ...validPort, host_port: 80.5 }]],
    ["string host_port", [{ ...validPort, host_port: "8080" }]],
    ["zero container_port", [{ ...validPort, container_port: 0 }]],
    ["container_port over 65535", [{ ...validPort, container_port: 65536 }]],
    ["fractional container_port", [{ ...validPort, container_port: 80.5 }]],
    ["string container_port", [{ ...validPort, container_port: "80" }]],
    ["invalid protocol", [{ ...validPort, protocol: "sctp" }]],
    ["uppercase protocol", [{ ...validPort, protocol: "TCP" }]],
  ])("rejects %s", (_label, applicationPorts) => {
    expect(mapGuidedLaunchPreview({
      schema_version: 1,
      compose_available: true,
      application_ports: applicationPorts,
      application_bridge_services: [validPort.service],
    })).toEqual(unavailable);
  });
});
