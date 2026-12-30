import { ApiError } from "@/lib/api/core";
import { getErrorMessage } from "@/lib/utils";

// Answers the service gives only before anything is stored.
const DETERMINATE_REFUSALS = [400, 401, 403, 404, 409, 413, 415, 422];

/**
 * True when a failed write may still have been stored: a network failure, timeout, 5xx, throttling, an HTTP 2xx
 * carrying a failure envelope, or an unusable receipt. Such a write is checked, never sent again.
 */
export function isWriteOutcomeUnknown(error: unknown): boolean {
  return !(error instanceof ApiError) || !DETERMINATE_REFUSALS.includes(error.httpStatus ?? error.status);
}

/** The key sent together with a node may or may not have been created; the node itself was never submitted. */
export class InlineKeyOutcomeUnknownError extends Error {
  constructor(cause: unknown) {
    super(getErrorMessage(cause), { cause });
    this.name = "InlineKeyOutcomeUnknownError";
  }
}
