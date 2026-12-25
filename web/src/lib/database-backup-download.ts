import type { DatabaseOldCopyTicket } from "@/lib/api/database-repair";

/**
 * Fixed failure categories. Messages are developer-facing; the UI maps `code` to localized text.
 * Aborting rejects with the signal's reason, and a failed ownership check rejects with its own error.
 */
export type DatabaseBackupDownloadErrorCode =
  /** The file does not fit this ticket's byte or request limits. */
  | "too_large"
  /** The server no longer describes the file the ticket was issued for. */
  | "changed"
  /** The ticket expired or access was withdrawn. */
  | "denied"
  | "unavailable"
  | "transfer_failed"
  | "invalid_response";

export class DatabaseBackupDownloadError extends Error {
  readonly code: DatabaseBackupDownloadErrorCode;

  constructor(code: DatabaseBackupDownloadErrorCode) {
    super(`Database backup download failed: ${code}`);
    this.name = "DatabaseBackupDownloadError";
    this.code = code;
  }
}

export type DatabaseBackupDownloadOptions = {
  signal: AbortSignal;
  /** Throws once the session that obtained the ticket no longer owns this download. */
  assertCurrent: () => void;
  onProgress: (received: number, total: number) => void;
};

// Received chunks move into a Blob at this size, so at most this much exists both as arrays and as a Blob.
const STAGE_BYTES = 8 * 1024 * 1024;
// The browser reads the Blob after click(); revoking the URL in the same task cancels the save in some engines.
const OBJECT_URL_REVOKE_DELAY_MS = 10_000;

function statusError(status: number): DatabaseBackupDownloadError {
  switch (status) {
    case 401:
    case 403:
    case 404:
      return new DatabaseBackupDownloadError("denied");
    case 412:
    case 416:
      return new DatabaseBackupDownloadError("changed");
    case 413:
      return new DatabaseBackupDownloadError("too_large");
    case 429:
    case 503:
      return new DatabaseBackupDownloadError("unavailable");
    default:
      return new DatabaseBackupDownloadError("invalid_response");
  }
}

function assertPartHeaders(response: Response, ticket: DatabaseOldCopyTicket["ticket"], start: number, end: number): void {
  if (response.status !== 206) throw statusError(response.status);
  const { headers } = response;
  if (headers.get("etag") !== ticket.etag) throw new DatabaseBackupDownloadError("changed");
  const encoding = headers.get("content-encoding");
  if (
    headers.get("content-range") !== `bytes ${start}-${end}/${ticket.contentLength}`
    || headers.get("content-length") !== String(end - start + 1)
    || headers.get("content-type") !== ticket.contentType
    || (encoding !== null && encoding !== "identity")
  ) {
    throw new DatabaseBackupDownloadError("invalid_response");
  }
}

/**
 * Downloads the original with one bounded Range request at a time and hands the complete file to the browser.
 * Nothing is saved unless every part matches the ticket exactly. A failed part is not retried: each request
 * spends the ticket's budget, so another attempt needs a new ticket.
 */
export async function downloadDatabaseBackup(
  { ticket, limits, filename }: DatabaseOldCopyTicket,
  { signal, assertCurrent, onProgress }: DatabaseBackupDownloadOptions,
): Promise<void> {
  const total = ticket.contentLength;
  if (ticket.range !== "single" || total === 0) throw new DatabaseBackupDownloadError("invalid_response");
  if (total > limits.maxCumulativeBytes || Math.ceil(total / limits.maxRequestBytes) > limits.maxRequests) {
    throw new DatabaseBackupDownloadError("too_large");
  }

  const assertActive = () => {
    signal.throwIfAborted();
    assertCurrent();
  };
  const blobs: Blob[] = [];
  let staged: Uint8Array<ArrayBuffer>[] = [];
  let stagedBytes = 0;
  let received = 0;

  while (received < total) {
    assertActive();
    const start = received;
    const end = Math.min(start + limits.maxRequestBytes, total) - 1;
    let body: ReadableStreamDefaultReader<Uint8Array<ArrayBuffer>> | undefined;
    try {
      // The gateway authorizes this route by its HttpOnly cookie and refuses an Authorization header.
      const response = await fetch(ticket.contentUrl, {
        headers: { Range: `bytes=${start}-${end}` },
        mode: "same-origin",
        credentials: "same-origin",
        cache: "no-store",
        redirect: "error",
        referrerPolicy: "no-referrer",
        signal,
      });
      body = (response.body as ReadableStream<Uint8Array<ArrayBuffer>> | null)?.getReader();
      assertPartHeaders(response, ticket, start, end);
      if (!body) throw new DatabaseBackupDownloadError("invalid_response");
      for (;;) {
        const chunk = await body.read();
        assertActive();
        if (chunk.done) break;
        if (chunk.value.byteLength > end + 1 - received) throw new DatabaseBackupDownloadError("invalid_response");
        staged.push(chunk.value);
        stagedBytes += chunk.value.byteLength;
        received += chunk.value.byteLength;
        if (stagedBytes >= STAGE_BYTES) {
          blobs.push(new Blob(staged));
          staged = [];
          stagedBytes = 0;
        }
        onProgress(received, total);
      }
      if (received !== end + 1) throw new DatabaseBackupDownloadError("transfer_failed");
    } catch (error) {
      void body?.cancel().catch(() => undefined);
      // An abort or a lost session explains the failure better than the network error it causes.
      assertActive();
      throw error instanceof DatabaseBackupDownloadError ? error : new DatabaseBackupDownloadError("transfer_failed");
    }
  }

  assertActive();
  const url = URL.createObjectURL(new Blob([...blobs, ...staged], { type: ticket.contentType }));
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  anchor.rel = "noopener";
  anchor.click();
  setTimeout(() => URL.revokeObjectURL(url), OBJECT_URL_REVOKE_DELAY_MS);
}
