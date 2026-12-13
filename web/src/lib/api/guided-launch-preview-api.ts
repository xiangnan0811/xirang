import { request, type RequestOptions } from "./core";
import type { RecoveryProduct } from "./backup-recovery-api";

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
  /** Every image the application uses is already present on the target; null when not established. */
  imagesCached: boolean | null;
  /** Free bytes at the target location; null when not reported. */
  availableBytes: number | null;
  /** Services that would be started; null when not reported. */
  services: string[] | null;
}

type RawObject = Record<string, unknown>;
type PreviewRequester = (path: string, options?: RequestOptions) => Promise<unknown>;

const corePreviewRequester: PreviewRequester = (path, options) => request<unknown>(path, options);

const MAX_SERVICES = 256;
/** Compose project service names; anything else is not a name this preview can have produced. */
const SERVICE_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/;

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

/**
 * Keys added by newer servers are ignored (the preview is display-only); a malformed known field makes the whole
 * preview unavailable so nothing is guessed from it.
 */
export function mapGuidedLaunchPreview(value: unknown): RecoveryProduct<GuidedLaunchPreview> {
  if (!isRawObject(value) || value.schema_version !== 1 || typeof value.compose_available !== "boolean") {
    return { status: "unavailable", reason: "invalid_product" };
  }
  const portsAvailable = optionalBoolean(value, "ports_available");
  const imagesCached = optionalBoolean(value, "images_cached");
  const availableBytes = optionalBytes(value);
  const services = optionalServices(value);
  if (portsAvailable === undefined || imagesCached === undefined || availableBytes === undefined ||
    services === undefined) {
    return { status: "unavailable", reason: "invalid_product" };
  }
  return {
    status: "available",
    value: { composeAvailable: value.compose_available, portsAvailable, imagesCached, availableBytes, services },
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
