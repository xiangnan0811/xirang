import { clsx, type ClassValue } from "clsx";
import { twMerge } from "tailwind-merge";
import i18n from "@/i18n";

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}

export function formatBytes(bytes: number): string {
  if (bytes === 0) return "0 B";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(1)} GB`;
}

export function getLocale(): string {
  const localeMap: Record<string, string> = { en: "en-US", zh: "zh-CN" };
  return localeMap[i18n.language] ?? "en-US";
}

const FETCH_TRANSPORT_ERROR_MESSAGES: Record<string, true> = {
  "failed to fetch": true,
  "networkerror when attempting to fetch resource.": true,
  "load failed": true,
  "fetch failed": true,
};

export function getErrorMessage(error: unknown, fallback = i18n.t("common.operationFailed")): string {
  if (typeof error === "string") {
    const trimmed = error.trim();
    return trimmed || fallback;
  }
  if (error instanceof Error) {
    // ApiError 的 detail 中包含后端返回的实际错误信息
    if ("detail" in error) {
      const detail = (error as Error & { detail: unknown }).detail;
      if (detail && typeof detail === "object" && "error" in detail) {
        const msg = (detail as { error: unknown }).error;
        if (typeof msg === "string" && msg.trim()) {
          return msg.trim();
        }
      }
    }
    if (
      error instanceof TypeError
      && !("status" in error)
      && !("httpStatus" in error)
      && !("detail" in error)
      && Object.hasOwn(FETCH_TRANSPORT_ERROR_MESSAGES, error.message.trim().toLowerCase())
    ) {
      const offline = typeof navigator !== "undefined" && navigator.onLine === false;
      return i18n.t(offline ? "common.networkOffline" : "common.serviceUnreachable");
    }
    const trimmed = error.message.trim();
    return trimmed || fallback;
  }
  return fallback;
}

/**
 * Production-safe console logger.
 * In production builds, only logs the message string (not raw error objects)
 * to avoid leaking sensitive data through console.error/warn.
 * In development, logs normally for debugging.
 */
function safeConsole(level: 'error' | 'warn', message: string, ...args: unknown[]): void {
  if (import.meta.env.PROD) {
    console[level](message);
    return;
  }
  console[level](message, ...args);
}

export { safeConsole as safeLog };
