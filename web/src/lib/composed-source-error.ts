import i18n from "@/i18n";

const COMPOSED_SOURCE_WRAPPER_PATTERN = /^composed source "(?:\\.|[^"\\])*": (\S[\s\S]*)$/;
const CLEANUP_UNCONFIRMED_SUFFIX_PATTERN = /^(?:.*: )?(?:remote|local) database cleanup unconfirmed$/;

function extractComposedSourceDetail(message: string): string | undefined {
  if (typeof message !== "string") {
    return undefined;
  }
  return COMPOSED_SOURCE_WRAPPER_PATTERN.exec(message)?.[1];
}

/**
 * Returns true only for wrapped `composed source %q: %w` errors whose detail
 * explicitly ends with `remote|local database cleanup unconfirmed`.
 */
export function composedSourceCleanupUnconfirmed(message: string): boolean {
  const detail = extractComposedSourceDetail(message);
  return detail !== undefined && CLEANUP_UNCONFIRMED_SUFFIX_PATTERN.test(detail);
}

/**
 * Classifies wrapped `composed source %q: %w` backend errors into safe localized
 * summaries without exposing source IDs, internal suffixes, or paths.
 */
export function composedSourceErrorSummary(message: string): string | undefined {
  const detail = extractComposedSourceDetail(message);
  if (detail === undefined) {
    return undefined;
  }
  if (CLEANUP_UNCONFIRMED_SUFFIX_PATTERN.test(detail)) {
    return i18n.t("notifications.composedSourceCleanupUnconfirmed");
  }
  return i18n.t("notifications.composedSourceFailure");
}
