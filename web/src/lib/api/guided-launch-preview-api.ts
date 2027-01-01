import { request, type RequestOptions } from "./core";
import type { RecoveryProduct } from "./backup-recovery-api";

export interface GuidedApplicationPort {
  service: string;
  hostIp: string;
  hostPort: number;
  containerPort: number;
  protocol: "tcp" | "udp";
}

/**
 * Read-only launch preview of one checked guided plan (`POST /recovery-plans/:id/launch-preview`, schema_version 1):
 * what the target reports about starting the restored application there. Every optional fact is absent when the
 * target could not establish it; an absent fact is unknown, never true or false.
 */
export interface GuidedLaunchPreview {
  /** The target offers a native Docker Compose v2 to manage the restored project. */
  composeAvailable: boolean;
  /** No host port the application publishes is already taken; null when not established. */
  portsAvailable: boolean | null;
  /** Every image the application uses is already present on the target (matched by identity); null when not established. */
  imagesCached: boolean | null;
  /** Every image has a bundled copy in the recovery point; null when null on wire, omitted on older servers. */
  imagesBundled?: boolean | null;
  /** Target architecture matches every service image; null when null on wire, omitted on older servers. */
  platformCompatible?: boolean | null;
  /** Free bytes at the target location; null when not reported. */
  availableBytes: number | null;
  /** Services that would be started; null when not reported. */
  services: string[] | null;
  /** Published application ports frozen for a split restore; omitted when absent on wire. */
  applicationPorts?: GuidedApplicationPort[];
}

type RawObject = Record<string, unknown>;
type PreviewRequester = (path: string, options?: RequestOptions) => Promise<unknown>;

const corePreviewRequester: PreviewRequester = (path, options) => request<unknown>(path, options);

const MAX_SERVICES = 256;
const MAX_APPLICATION_PORTS = 256;
const APPLICATION_PORT_KEY_COUNT = 5;
const ALLOWED_APPLICATION_PORT_KEY: Record<string, true> = {
  service: true,
  host_ip: true,
  host_port: true,
  container_port: true,
  protocol: true,
};
/** Compose project service names; anything else is not a name this preview can have produced. */
const SERVICE_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/;
/** Mirrors backend `recoverylaunch.SplitPort.Valid` (`len <= 255` and `serviceName`). */
const APPLICATION_PORT_SERVICE_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$/;
const IPV4_PART = /^(?:0|[1-9]\d{0,2})$/;
const IPV6_GROUP = /^[0-9A-Fa-f]{1,4}$/;
const IPV6_CHARS = /^[0-9A-Fa-f:.]+$/;

function isRawObject(value: unknown): value is RawObject {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

/** Absent or null is unknown (null); a present value of the wrong type makes the whole preview unusable. */
function optionalBoolean(value: RawObject, key: string): boolean | null | undefined {
  const raw = value[key];
  if (raw === undefined || raw === null) return null;
  return typeof raw === "boolean" ? raw : undefined;
}

function optionalBytes(value: RawObject): number | null | undefined {
  const raw = value.available_bytes;
  if (raw === undefined || raw === null) return null;
  return typeof raw === "number" && Number.isSafeInteger(raw) && raw >= 0 ? raw : undefined;
}

function optionalServices(value: RawObject): string[] | null | undefined {
  const raw = value.services;
  if (raw === undefined || raw === null) return null;
  if (!Array.isArray(raw) || raw.length > MAX_SERVICES) return undefined;
  const names: string[] = [];
  for (const name of raw) {
    if (typeof name !== "string" || !SERVICE_NAME.test(name)) return undefined;
    names.push(name);
  }
  return new Set(names).size === names.length ? names : undefined;
}

function isValidPort(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 1 && value <= 65_535;
}

function isBareIPv4(value: string): boolean {
  const octets = value.split(".");
  return octets.length === 4 && octets.every((octet) => IPV4_PART.test(octet) && Number(octet) <= 255);
}

function isBareIPv6(value: string): boolean {
  if (!IPV6_CHARS.test(value)) return false;
  const halves = value.split("::");
  if (halves.length > 2) return false;
  const left = halves[0] === "" ? [] : halves[0].split(":");
  const right = halves.length === 2 && halves[1] !== "" ? halves[1].split(":") : [];
  if (halves.length === 2 && right.length === 0 && left.some((group) => group.includes("."))) return false;
  const groups = halves.length === 2 ? [...left, ...right] : left;
  if (groups.some((group, index) => group.includes(".") && index !== groups.length - 1)) return false;
  let count = 0;
  for (let i = 0; i < groups.length; i++) {
    const group = groups[i];
    if (i === groups.length - 1 && group.includes(".")) {
      if (!isBareIPv4(group)) return false;
      count += 2;
    } else if (IPV6_GROUP.test(group)) {
      count += 1;
    } else {
      return false;
    }
  }
  return halves.length === 2 ? count < 8 : count === 8;
}

function isValidHostIp(value: unknown): value is string {
  if (typeof value !== "string") return false;
  if (value === "") return true;
  if (value.length > 45) return false;
  return value.includes(":") ? isBareIPv6(value) : isBareIPv4(value);
}

function mapApplicationPort(value: unknown): GuidedApplicationPort | null {
  if (!isRawObject(value)) return null;
  const keys = Object.keys(value);
  if (keys.length !== APPLICATION_PORT_KEY_COUNT ||
    !keys.every((key) => Object.hasOwn(ALLOWED_APPLICATION_PORT_KEY, key))) {
    return null;
  }
  const { service, host_ip: hostIp, host_port: hostPort, container_port: containerPort, protocol } = value;
  if (typeof service !== "string" || !APPLICATION_PORT_SERVICE_NAME.test(service) ||
    !isValidHostIp(hostIp) || !isValidPort(hostPort) || !isValidPort(containerPort) ||
    (protocol !== "tcp" && protocol !== "udp")) {
    return null;
  }
  return { service, hostIp, hostPort, containerPort, protocol };
}

function optionalApplicationPorts(raw: unknown): GuidedApplicationPort[] | null {
  if (!Array.isArray(raw) || raw.length > MAX_APPLICATION_PORTS) return null;
  const ports: GuidedApplicationPort[] = [];
  for (const entry of raw) {
    const mapped = mapApplicationPort(entry);
    if (mapped === null) return null;
    ports.push(mapped);
  }
  return ports;
}

// The approved bridge list is exactly the sorted set of services with published business ports.
// Validate once so the confirmation can use the same service groups without retaining a second list.
function matchesBridgeServices(ports: readonly GuidedApplicationPort[], services: unknown) {
  if (!Array.isArray(services) || services.length > ports.length) return false;
  const names = [...new Set(ports.map((port) => port.service))].sort();
  return names.length === services.length && names.every((name, index) => services[index] === name);
}
export function mapGuidedLaunchPreview(value: unknown): RecoveryProduct<GuidedLaunchPreview> {
  if (!isRawObject(value) || value.schema_version !== 1 || typeof value.compose_available !== "boolean") {
    return { status: "unavailable", reason: "invalid_product" };
  }
  const portsAvailable = optionalBoolean(value, "ports_available");
  const imagesCached = optionalBoolean(value, "images_cached");
  const hasImagesBundled = Object.hasOwn(value, "images_bundled");
  const imagesBundled = hasImagesBundled ? optionalBoolean(value, "images_bundled") : undefined;
  const hasPlatformCompatible = Object.hasOwn(value, "platform_compatible");
  const platformCompatible = hasPlatformCompatible ? optionalBoolean(value, "platform_compatible") : undefined;
  const availableBytes = optionalBytes(value);
  const services = optionalServices(value);
  const hasApplicationPorts = Object.hasOwn(value, "application_ports");
  const applicationPorts = hasApplicationPorts ? optionalApplicationPorts(value.application_ports) : undefined;
  if (portsAvailable === undefined || imagesCached === undefined ||
    (hasImagesBundled && imagesBundled === undefined) ||
    (hasPlatformCompatible && platformCompatible === undefined) ||
    availableBytes === undefined || services === undefined ||
    (hasApplicationPorts !== Object.hasOwn(value, "application_bridge_services")) ||
    (hasApplicationPorts && (!applicationPorts || !matchesBridgeServices(applicationPorts, value.application_bridge_services)))) {
    return { status: "unavailable", reason: "invalid_product" };
  }
  return {
    status: "available",
    value: {
      composeAvailable: value.compose_available,
      portsAvailable,
      imagesCached,
      ...(hasImagesBundled ? { imagesBundled } : {}),
      ...(hasPlatformCompatible ? { platformCompatible } : {}),
      availableBytes,
      services,
      ...(hasApplicationPorts && applicationPorts !== undefined && applicationPorts !== null ? { applicationPorts } : {}),
    },
  };
}

export interface GuidedLaunchPreviewApi {
  /** Read-only; never writes to the target. Throws on transport or HTTP failure. */
  getLaunchPreview(token: string, planId: string, signal?: AbortSignal): Promise<RecoveryProduct<GuidedLaunchPreview>>;
}

/** Load it only from the recovery route; it is not part of the startup `apiClient`. */
export function createGuidedLaunchPreviewApi(requester: PreviewRequester = corePreviewRequester): GuidedLaunchPreviewApi {
  return {
    async getLaunchPreview(token, planId, signal) {
      if (!/^[0-9a-f]{32}$/.test(planId)) throw new Error("invalid guided launch preview request");
      return mapGuidedLaunchPreview(await requester(`/recovery-plans/${planId}/launch-preview`, {
        method: "POST", token, signal, body: {},
      }));
    },
  };
}
