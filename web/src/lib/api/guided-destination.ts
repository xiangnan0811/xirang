const MAX_DESTINATION_BYTES = 4096;
const WORKSPACE_DIRECTORY = "jobs";
/** Same-parent workspace the server reserves for restores planned by path. */
const PATH_WORKSPACE_DIRECTORY = ".xirang-guided-jobs";
const MAX_COMPONENT_BYTES = 255;
const utf8 = new TextEncoder();

function isWellFormedText(value: string): boolean {
  try {
    encodeURIComponent(value);
    return true;
  } catch {
    return false;
  }
}

/**
 * Mirrors the server's canonical approved-root-relative locator and additionally rejects control
 * characters so the label is always safe to display. The workspace directory is server-reserved.
 */
export function isGuidedDestination(value: unknown): value is string {
  if (typeof value !== "string" || value.length === 0 || !isWellFormedText(value) ||
    utf8.encode(value).byteLength > MAX_DESTINATION_BYTES ||
    value.startsWith("/") || value.endsWith("/") || value.includes("\\") ||
    /\p{Cc}/u.test(value) || /^[A-Za-z]:/.test(value)) {
    return false;
  }
  const components = value.split("/");
  return components[0] !== WORKSPACE_DIRECTORY &&
    components.every((component) => component !== "" && component !== "." && component !== "..");
}

/**
 * Why a value is not a strict, already-normalized POSIX absolute folder below an existing non-root parent;
 * null when it is one. Nothing is trimmed or cleaned. The last component is the folder the restore creates
 * and must itself be a valid guided destination outside the server's reserved workspace names. No folder
 * on the path may be the server's private restore workspace, whose contents another job's cleanup removes.
 */
export type GuidedAbsoluteDestinationProblem =
  | "empty" | "relative" | "characters" | "trailing" | "segments" | "too_long" | "top_level" | "workspace"
  | "reserved" | "invalid";

export function guidedAbsoluteDestinationProblem(value: string): GuidedAbsoluteDestinationProblem | null {
  if (value.length === 0) return "empty";
  if (!value.startsWith("/")) return "relative";
  if (!isWellFormedText(value) || value.includes("\\") || /\p{Cc}/u.test(value)) return "characters";
  if (value === "/") return "top_level";
  if (value.endsWith("/")) return "trailing";
  const components = value.slice(1).split("/");
  if (components.some((component) => component === "" || component === "." || component === "..")) return "segments";
  if (utf8.encode(value).byteLength > MAX_DESTINATION_BYTES ||
    components.some((component) => utf8.encode(component).byteLength > MAX_COMPONENT_BYTES)) {
    return "too_long";
  }
  if (components.length < 2) return "top_level";
  const leaf = components.at(-1)!;
  if (components.slice(0, -1).includes(PATH_WORKSPACE_DIRECTORY)) return "workspace";
  if (leaf === WORKSPACE_DIRECTORY || leaf === PATH_WORKSPACE_DIRECTORY) return "reserved";
  return isGuidedDestination(leaf) ? null : "invalid";
}

export function isGuidedAbsoluteDestination(value: unknown): value is string {
  return typeof value === "string" && guidedAbsoluteDestinationProblem(value) === null;
}

/** The folder an absolute destination creates; call only with a valid absolute destination. */
export function guidedAbsoluteLeaf(value: string): string {
  return value.slice(value.lastIndexOf("/") + 1);
}
