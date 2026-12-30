// Mirrors the service's host name rule.
const HOSTNAME = /^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$/;
const IPV4 = /^(\d+)\.(\d+)\.(\d+)\.(\d+)$/;

type HostErrorKey =
  | "nodeEditor.validation.hostRequired"
  | "nodeEditor.validation.hostBrackets"
  | "nodeEditor.validation.hostInvalid"
  | "nodeEditor.validation.hostLoopback"
  | "nodeEditor.validation.hostReserved";

/** The address a URL parser resolves the literal to, so short, padded and IPv4-mapped spellings are judged alike. */
function canonicalAddress(host: string): string | null {
  const isIPv6 = host.includes(":");
  if (!URL.canParse(`http://${isIPv6 ? `[${host}]` : host}/`)) return null;
  const { hostname } = new URL(`http://${isIPv6 ? `[${host}]` : host}/`);
  if (!isIPv6) return hostname;
  const address = hostname.slice(1, -1);
  const mapped = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(address);
  if (!mapped) return address;
  const [high, low] = [parseInt(mapped[1], 16), parseInt(mapped[2], 16)];
  return `${high >> 8}.${high & 255}.${low >> 8}.${low & 255}`;
}

/** Why a node host cannot be used; null for a host name, IPv4 or bare IPv6 address the service accepts. */
export function nodeHostErrorKey(value: string): HostErrorKey | null {
  const host = value.trim();
  if (!host) return "nodeEditor.validation.hostRequired";
  if (/^\[.*\](:\d+)?$/.test(host)) return "nodeEditor.validation.hostBrackets";
  const lower = host.toLowerCase();
  if (lower === "localhost" || lower.startsWith("localhost.") || lower.endsWith(".localhost")) {
    return "nodeEditor.validation.hostLoopback";
  }
  if (!host.includes(":") && (host.length > 253 || !HOSTNAME.test(host))) return "nodeEditor.validation.hostInvalid";
  const address = canonicalAddress(host);
  if (address === null) return "nodeEditor.validation.hostInvalid";
  if (address === "::1") return "nodeEditor.validation.hostLoopback";
  if (address === "::" || /^(fe[89ab]|ff)[0-9a-f]*:/.test(address)) return "nodeEditor.validation.hostReserved";
  const octets = IPV4.exec(address)?.slice(1).map(Number);
  if (octets) {
    if (octets[0] === 127) return "nodeEditor.validation.hostLoopback";
    if (address === "0.0.0.0" || octets[0] >= 224 && octets[0] < 240 || octets[0] === 169 && octets[1] === 254) {
      return "nodeEditor.validation.hostReserved";
    }
  }
  return null;
}

/** `host:port` as one text, with IPv6 hosts bracketed. */
export function formatNodeEndpoint({ host, port }: { host: string; port: number }): string {
  return `${host.includes(":") ? `[${host}]` : host}:${port}`;
}

/**
 * Backup directory ID suggested for a new node. A name written entirely in the allowed characters keeps the plain
 * form; any other name gets a suffix derived from the whole name, so 相册-01 and 文档-01 do not end up sharing "01".
 * The same name always yields the same ID.
 */
export function suggestBackupDir(name: string): string {
  const normalized = name.trim().normalize("NFC");
  if (!normalized) return "";
  const plain = normalized
    .toLowerCase()
    .replace(/[^a-z0-9\-_.]/g, "-")
    .replace(/-{2,}/g, "-")
    .replace(/^-+|-+$/g, "");
  // eslint-disable-next-line no-control-regex -- intentional: detect characters the ID cannot carry
  if (plain.length >= 2 && !/[^\x00-\x7F]/.test(normalized)) return plain;
  let hash = 0x811c9dc5;
  for (const byte of new TextEncoder().encode(normalized)) {
    hash = Math.imul(hash ^ byte, 0x01000193) >>> 0;
  }
  // Ends well inside the 128-byte limit whatever the length of the name.
  return `${plain.length >= 2 ? plain.slice(0, 100) : "node"}-${hash.toString(16).padStart(8, "0")}`;
}
