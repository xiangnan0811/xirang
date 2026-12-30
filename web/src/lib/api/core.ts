import type { AuthRole } from "@/context/auth-context.shared";
import i18n from "@/i18n";
import { clearStepUpProof } from "@/lib/step-up-storage";

const API_BASE_URL = import.meta.env.VITE_API_BASE_URL ?? "/api/v1";
// Session-storage auth identity, in clearing order; the auth provider writes these same keys.
export const AUTH_TOKEN_KEY = "xirang-auth-token";
export const AUTH_USERNAME_KEY = "xirang-username";
export const AUTH_ROLE_KEY = "xirang-role";
export const AUTH_USER_ID_KEY = "xirang-user-id";
export const AUTH_TOTP_ENABLED_KEY = "xirang-totp-enabled";
export const AUTH_SESSION_KEYS = [AUTH_TOKEN_KEY, AUTH_USERNAME_KEY, AUTH_ROLE_KEY, AUTH_USER_ID_KEY, AUTH_TOTP_ENABLED_KEY];

// A reload keeps this tab's receipt handles. Every auth replacement invalidates them,
// even when the lazy backup workspace has not mounted in the new document.
export const RECOVERY_PLAN_REQUESTS_KEY = "xirang-recovery-requests-v1";

let authSessionGeneration = 0;
const authSessionGenerationListeners = new Set<() => void>();

export function getAuthSessionGeneration(): number {
  return authSessionGeneration;
}

export function bumpAuthSessionGeneration(): number {
  authSessionGeneration += 1;
  try {
    sessionStorage.removeItem(RECOVERY_PLAN_REQUESTS_KEY);
  } catch {
    // Storage may be disabled. In-memory subscribers still invalidate their handles.
  }
  clearSessionExpiredNotice();
  for (const listener of authSessionGenerationListeners) {
    listener();
  }
  return authSessionGeneration;
}

/**
 * Notifies on every identity generation bump (login, logout, activation, invalidation), including
 * A→B→A changes a snapshot comparison would miss. Distinct from subscribeAuthTransition, which only
 * reports activation barrier changes.
 */
export function subscribeAuthSessionGeneration(listener: () => void): () => void {
  authSessionGenerationListeners.add(listener);
  return () => {
    authSessionGenerationListeners.delete(listener);
  };
}

export type AuthIdentitySnapshot = {
  token: string | null;
  role: AuthRole | null;
};

let authIdentitySnapshot: AuthIdentitySnapshot = { token: null, role: null };

export function getAuthIdentitySnapshot(): AuthIdentitySnapshot {
  return authIdentitySnapshot;
}

export function rememberAuthIdentity(token: string | null, role: AuthRole | null): void {
  authIdentitySnapshot = { token, role };
}

let authTransitionId: number | null = null;
let nextAuthTransitionId = 0;
const authTransitionListeners = new Set<() => void>();

export class AuthTransitionRejectedError extends Error {
  readonly code = "AUTH_TRANSITION" as const;

  constructor() {
    super("auth transition in progress");
    this.name = "AuthTransitionRejectedError";
  }
}

function emitAuthTransition(): void {
  for (const listener of authTransitionListeners) {
    listener();
  }
}

export function subscribeAuthTransition(listener: () => void): () => void {
  authTransitionListeners.add(listener);
  return () => {
    authTransitionListeners.delete(listener);
  };
}

export function isAuthTransitionActive(): boolean {
  return authTransitionId !== null;
}

export function beginAuthTransitionBarrier(): number {
  if (authTransitionId !== null) {
    throw new AuthTransitionRejectedError();
  }
  nextAuthTransitionId += 1;
  authTransitionId = nextAuthTransitionId;
  emitAuthTransition();
  return authTransitionId;
}

export function releaseAuthTransitionBarrier(id: number): void {
  if (authTransitionId !== id) {
    return;
  }
  authTransitionId = null;
  emitAuthTransition();
}

export function clearAuthTransitionBarrier(): void {
  if (authTransitionId === null) {
    return;
  }
  authTransitionId = null;
  emitAuthTransition();
}

export type TOTPActivationFailureNotice = "uncertain" | "install-failed";

let activationFailureNotice: TOTPActivationFailureNotice | null = null;
const activationFailureListeners = new Set<() => void>();

function emitActivationFailure(): void {
  for (const listener of activationFailureListeners) {
    listener();
  }
}

export function subscribeTOTPActivationFailure(listener: () => void): () => void {
  activationFailureListeners.add(listener);
  return () => {
    activationFailureListeners.delete(listener);
  };
}

const ACTIVATION_FAILURE_NOTICE_KEY = "xirang-totp-activation-notice";
const SESSION_EXPIRED_NOTICE_KEY = "xirang-session-expired-notice";
const SESSION_EXPIRED_NOTICE_VALUE = "1";

function getSafeSessionStorage(): Storage | null {
  try {
    return typeof window !== "undefined" ? window.sessionStorage : null;
  } catch {
    return null;
  }
}

function publishSessionExpiredNotice(): void {
  try {
    getSafeSessionStorage()?.setItem(SESSION_EXPIRED_NOTICE_KEY, SESSION_EXPIRED_NOTICE_VALUE);
  } catch {
    // Ignore unavailable/full storage; the redirect itself still completes.
  }
}

export function readSessionExpiredNotice(): boolean {
  try {
    return getSafeSessionStorage()?.getItem(SESSION_EXPIRED_NOTICE_KEY) === SESSION_EXPIRED_NOTICE_VALUE;
  } catch {
    return false;
  }
}

export function clearSessionExpiredNotice(): void {
  try {
    getSafeSessionStorage()?.removeItem(SESSION_EXPIRED_NOTICE_KEY);
  } catch {
    // Ignore unavailable storage.
  }
}

function readStoredActivationFailure(): TOTPActivationFailureNotice | null {
  try {
    const stored = sessionStorage.getItem(ACTIVATION_FAILURE_NOTICE_KEY);
    return stored === "uncertain" || stored === "install-failed" ? stored : null;
  } catch {
    return null;
  }
}

export function readTOTPActivationFailure(): TOTPActivationFailureNotice | null {
  return activationFailureNotice ?? readStoredActivationFailure();
}

export function publishTOTPActivationFailure(notice: TOTPActivationFailureNotice): void {
  activationFailureNotice = notice;
  clearSessionExpiredNotice();
  try {
    sessionStorage.setItem(ACTIVATION_FAILURE_NOTICE_KEY, notice);
  } catch {
    // Keep the in-memory notice when storage is unavailable.
  }
  emitActivationFailure();
}

export function dismissTOTPActivationFailure(): void {
  if (activationFailureNotice === null && readStoredActivationFailure() === null) {
    return;
  }
  activationFailureNotice = null;
  try {
    sessionStorage.removeItem(ACTIVATION_FAILURE_NOTICE_KEY);
  } catch {
    // The memory flag is already cleared.
  }
  emitActivationFailure();
}

function assertAuthTransitionAllowed(authTransitionIdOption: number | undefined): void {
  if (authTransitionId === null || authTransitionIdOption === authTransitionId) {
    return;
  }
  throw new AuthTransitionRejectedError();
}

export class ApiError extends Error {
  status: number;
  detail?: unknown;
  retryAfter?: number;
  // Only the complete middleware contract, not a generic proxy status or a fallback delay.
  middlewareRateLimit?: true;
  // Real HTTP status recorded by core.request. `status` remains the envelope or HTTP code step-up already checks.
  httpStatus?: number;

  constructor(status: number, message: string, detail?: unknown, retryAfter?: number) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.detail = detail;
    this.retryAfter = retryAfter;
  }
}

/**
 * Login return for a session expiry while the browser still shows `at` (pathname + search + hash): a
 * caller that replaced its history entry right before sending can name the app route it replaced, `path`.
 * Any other location, or a `path` that is not a safe app route, falls back to the current location.
 */
export type SessionExpiryReturn = { at: string; path: string };

export type RequestOptions = {
  method?: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
  body?: unknown;
  token?: string;
  stepUpProof?: string;
  idempotencyKey?: string;
  signal?: AbortSignal;
  authTransitionId?: number;
  /** Never sent; only read when this request's 401 expires the still-current session. */
  sessionExpiryReturn?: SessionExpiryReturn;
};

export type Envelope<T> = {
  code: number;
  message: string;
  data: T;
};

type LocationLike = {
  pathname: string;
  search?: string;
  hash?: string;
};

const DEFAULT_REDIRECT_TARGET = "/app/overview";

function configuredDevDirectApiUrl(): string | null {
  if (import.meta.env.DEV !== true) {
    return null;
  }
  const configured = import.meta.env.VITE_DEV_API_DIRECT_URL;
  if (typeof configured !== "string") {
    return null;
  }
  const trimmed = configured.trim();
  return trimmed === "" ? null : trimmed;
}

function canUseDevDirectFallback(baseUrl: string): boolean {
  if (typeof window === "undefined") {
    return false;
  }
  return configuredDevDirectApiUrl() !== null && baseUrl.startsWith("/");
}

function hasFetchAuthMaterial(headers: HeadersInit | undefined): boolean {
  if (!headers) {
    return false;
  }
  const normalized = headers instanceof Headers ? headers : new Headers(headers);
  return Boolean(normalized.get("Authorization") || normalized.get("X-Xirang-Step-Up"));
}

function withoutFetchAuthHeaders(options: RequestInit): RequestInit {
  if (!options.headers) {
    return options;
  }
  const headers = new Headers(options.headers);
  headers.delete("Authorization");
  headers.delete("X-Xirang-Step-Up");
  return { ...options, headers };
}

function readStoredAuthToken(): string | null {
  try {
    return sessionStorage.getItem(AUTH_TOKEN_KEY);
  } catch {
    return null;
  }
}

function isCurrentAuthSession(requestToken: string | undefined, requestGeneration: number): boolean {
  if (getAuthSessionGeneration() !== requestGeneration) {
    return false;
  }
  const storedToken = readStoredAuthToken();
  if (storedToken !== null && storedToken !== (requestToken ?? null)) {
    return false;
  }
  return true;
}

function invalidateCurrentAuthSession(expiryReturn: SessionExpiryReturn | undefined): void {
  clearAuthTransitionBarrier();
  bumpAuthSessionGeneration();
  try {
    for (const key of AUTH_SESSION_KEYS) {
      sessionStorage.removeItem(key);
    }
    clearStepUpProof();
  } catch { /* ignore */ }
  if (typeof window !== "undefined") {
    if (readTOTPActivationFailure() === null) {
      publishSessionExpiredNotice();
    }
    window.location.href = buildLoginRedirectPath(sessionExpiryLocation(window.location, expiryReturn));
  }
}

/** The location a session-expiry login returns to: `path` only while the browser still shows exactly `at`. */
function sessionExpiryLocation(current: LocationLike, expiryReturn: SessionExpiryReturn | undefined): LocationLike {
  if (expiryReturn === undefined) {
    return current;
  }
  const { at, path } = expiryReturn;
  const shown = `${current.pathname || ""}${current.search || ""}${current.hash || ""}`;
  if (shown !== at || normalizeRedirectTarget(path) !== path) {
    return current;
  }
  // Same split as a URL: pathname up to the first `?` or `#`, search up to the first `#`, then the hash.
  const [, pathname, search, hash] = /^([^?#]*)([^#]*)(.*)$/s.exec(path)!;
  return { pathname, search, hash };
}

function requestHeaders(options: RequestOptions): Record<string, string> {
  const headers: Record<string, string> = {};
  if (options.body) {
    headers["Content-Type"] = "application/json";
  }
  if (options.token) {
    headers["Authorization"] = `Bearer ${options.token}`;
  }
  if (options.stepUpProof) {
    headers["X-Xirang-Step-Up"] = options.stepUpProof;
  }
  if (options.idempotencyKey) {
    headers["Idempotency-Key"] = options.idempotencyKey;
  }
  return headers;
}

async function doFetch(baseUrl: string, path: string, options: RequestOptions): Promise<Response> {
  const method = options.method ?? "GET";
  return fetch(`${baseUrl}${path}`, {
    method,
    headers: requestHeaders(options),
    body: options.body ? JSON.stringify(options.body) : undefined,
    signal: options.signal,
    cache: method === "GET" ? "no-cache" : undefined
  });
}

export function buildReturnPath(locationLike: LocationLike): string {
  const pathname = locationLike.pathname || "";
  const search = locationLike.search || "";
  const hash = locationLike.hash || "";
  const path = `${pathname}${search}${hash}`;

  if (!path || pathname === "/login") {
    return "";
  }
  return path;
}

function withoutQueryParameter(search: string, parameter: string): string {
  const query = search.startsWith("?") ? search.slice(1) : search;
  let removed = false;
  const remaining = query.split("&").filter((field) => {
    const valueSeparator = field.indexOf("=");
    const rawName = valueSeparator === -1 ? field : field.slice(0, valueSeparator);
    const decodedName = new URLSearchParams(`name=${rawName}`).get("name");
    if (decodedName !== parameter) {
      return true;
    }
    removed = true;
    return false;
  });
  if (!removed) {
    return search;
  }
  const remainingSearch = remaining.join("&");
  return remainingSearch ? `?${remainingSearch}` : "";
}

export function buildLoginRedirectPath(locationLike: LocationLike): string {
  const returnPath = buildReturnPath({
    ...locationLike,
    search: withoutQueryParameter(locationLike.search || "", "exportJobId"),
  });
  if (!returnPath) {
    return "/login";
  }
  return `/login?redirect=${encodeURIComponent(returnPath)}`;
}

export function normalizeRedirectTarget(raw: string | null | undefined): string {
  const value = typeof raw === "string" ? raw.trim() : "";
  const isAppRoute = value === "/app" || value.startsWith("/app/");
  if (!value || !value.startsWith("/") || value.startsWith("//") || value.includes("\\") || !isAppRoute) {
    return DEFAULT_REDIRECT_TARGET;
  }
  return value;
}

function parseRetryAfter(response: Response, payload: unknown): number | undefined {
  const headerValue = Number(response.headers.get("Retry-After"));
  if (Number.isFinite(headerValue) && headerValue > 0) {
    return headerValue;
  }

  if (payload && typeof payload === "object") {
    const data = (payload as { data?: unknown }).data;
    if (data && typeof data === "object") {
      const retryAfter = Number((data as { retry_after?: unknown }).retry_after);
      if (Number.isFinite(retryAfter) && retryAfter > 0) {
        return retryAfter;
      }
    }
  }

  return undefined;
}

function matchesRateLimitResponse(response: Response, body: unknown, seconds?: number): boolean {
  if (response.status !== 429 || response.redirected || !seconds || !Number.isSafeInteger(seconds) ||
    response.headers.get("Retry-After") !== String(seconds) ||
    response.headers.get("Content-Type")?.split(";", 1)[0]?.trim().toLowerCase() !== "application/json" ||
    !isEnvelopePayload(body) || body.code !== 429 || Object.keys(body).length !== 3 ||
    typeof body.message !== "string" || !body.message.trim()) return false;
  const data = body.data;
  return !!data && typeof data === "object" && Object.keys(data).length === 1 &&
    "retry_after" in data && data.retry_after === seconds;
}

function isSuccessEnvelopeCode(code: number, responseStatus: number): boolean {
  return code === 0 || code === responseStatus;
}

function requestError(
  status: unknown,
  message: unknown,
  detail: unknown,
  httpStatus: number,
  retryAfter?: number,
): ApiError {
  const text = typeof message === "string" ? message : message == null ? "" : String(message);
  const error = new ApiError(typeof status === "number" ? status : 0, text, detail, retryAfter);
  error.httpStatus = httpStatus;
  if (typeof status !== "number") {
    // Keep a null or string envelope code on status. Step-up still reads that field, not httpStatus.
    Object.defineProperty(error, "status", {
      value: status,
      writable: true,
      enumerable: true,
      configurable: true,
    });
  }
  return error;
}

// Recovery verify carries its own restricted Bearer, never the stored session: its 401 is a
// classified RECOVERY_ENROLLMENT_INVALID result, not an ordinary session expiry.
const AUTH_PUBLIC_PATHS = ["/auth/login", "/auth/captcha", "/auth/2fa/login", "/auth/recovery/enrollment/verify"];

type RequestSession = {
  token: string | undefined;
  generation: number;
  expiryReturn: SessionExpiryReturn | undefined;
};

function beginRequestSession(options: RequestOptions): RequestSession {
  assertAuthTransitionAllowed(options.authTransitionId);
  return { token: options.token, generation: getAuthSessionGeneration(), expiryReturn: options.sessionExpiryReturn };
}

function parseResponsePayload(text: string): unknown {
  if (!text) {
    return null;
  }
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

/** Throws for 401 (invalidating only the still-current originating session) and any non-2xx status. */
function assertResponseStatus(path: string, response: Response, payload: unknown, session: RequestSession): void {
  if (response.status === 401 && !AUTH_PUBLIC_PATHS.includes(path)) {
    // Logout clears local state before calling the server; a 401 there is not a session expiry.
    if (path !== "/auth/logout" && isCurrentAuthSession(session.token, session.generation)) {
      invalidateCurrentAuthSession(session.expiryReturn);
    }
    throw requestError(401, "session expired", payload, response.status);
  }

  if (!response.ok) {
    const retryAfter = parseRetryAfter(response, payload);
    const fallback = i18n.t("common.requestFailed", { status: response.status });
    let message: unknown = fallback;
    if (payload && typeof payload === "object" && "code" in payload && "message" in payload) {
      const envelopeMessage = payload.message;
      if (typeof envelopeMessage === "string") {
        message = envelopeMessage || fallback;
      } else if (envelopeMessage != null) {
        message = String(envelopeMessage) || fallback;
      }
    }
    const error = requestError(response.status, message, payload, response.status, retryAfter);
    if (matchesRateLimitResponse(response, payload, retryAfter)) error.middlewareRateLimit = true;
    throw error;
  }
}

function isEnvelopePayload(payload: unknown): payload is { code: unknown; message?: unknown; data?: unknown; total?: unknown } {
  return Boolean(payload && typeof payload === "object" && "code" in payload);
}

function assertEnvelopeSuccess(payload: unknown, responseStatus: number): void {
  if (!isEnvelopePayload(payload)) {
    return;
  }
  const code = payload.code;
  if (typeof code === "number" && isSuccessEnvelopeCode(code, responseStatus)) {
    return;
  }
  throw requestError(code, "message" in payload ? payload.message : undefined, payload, responseStatus);
}

export async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const session = beginRequestSession(options);
  const method = options.method ?? "GET";
  const isWriteOperation = method !== "GET";
  const directApiBaseUrl = !isWriteOperation && !options.token && !options.stepUpProof && canUseDevDirectFallback(API_BASE_URL)
    ? configuredDevDirectApiUrl()
    : null;
  let response: Response;

  try {
    response = await doFetch(API_BASE_URL, path, options);
  } catch (error) {
    if (!directApiBaseUrl) {
      throw error;
    }
    response = await doFetch(directApiBaseUrl, path, { ...options, token: undefined, stepUpProof: undefined });
  }

  if (response.status === 404 && directApiBaseUrl) {
    try {
      response = await doFetch(directApiBaseUrl, path, { ...options, token: undefined, stepUpProof: undefined });
    } catch {
      // 保留原始 404 响应，避免吞掉错误上下文。
    }
  }

  const payload = parseResponsePayload(await response.text());
  assertResponseStatus(path, response, payload, session);

  // Auto-unwrap unified {code, message, data} envelope
  assertEnvelopeSuccess(payload, response.status);
  if (isEnvelopePayload(payload)) {
    // For paginated responses, return the full envelope (unwrapPaginated needs total/page/page_size)
    if ("total" in payload) {
      return payload as T;
    }
    return ("data" in payload ? payload.data : undefined) as T;
  }

  return payload as T;
}

export type StreamRequestOptions = RequestOptions & { ifMatch?: string };

const STREAM_MEDIA_TYPE = "application/x-tar";
const STREAM_ERROR_BODY_LIMIT = 64 * 1024;

/** Reads at most `limit` bytes of an error/non-stream body, then cancels the remainder. */
async function readBoundedText(response: Response, limit: number): Promise<string> {
  const body = response.body;
  if (!body) {
    return "";
  }
  const reader = body.getReader();
  const bytes = new Uint8Array(limit);
  let received = 0;
  let finished = false;
  try {
    while (received < limit) {
      const { done, value } = await reader.read();
      if (done) {
        finished = true;
        break;
      }
      const take = Math.min(value.byteLength, limit - received);
      bytes.set(value.subarray(0, take), received);
      received += take;
    }
  } finally {
    if (!finished) {
      // Drop the unread remainder (or a failed body) instead of buffering it.
      void reader.cancel().catch(() => undefined);
    }
  }
  return new TextDecoder().decode(bytes.subarray(0, received));
}

/**
 * Authenticated binary GET for the backup tar stream. Never retried, never sent to the dev direct
 * fallback, never cached and never redirected. A 200 `application/x-tar` response is returned with its
 * body unread; the caller owns reading or cancelling it. Every other response is read for at most
 * 64 KiB and raised as ApiError with the same 401/status/envelope rules as `request`.
 */
export async function requestStream(path: string, options: StreamRequestOptions = {}): Promise<Response> {
  const session = beginRequestSession(options);
  const headers = requestHeaders(options);
  if (options.ifMatch !== undefined) {
    headers["If-Match"] = options.ifMatch;
  }
  const response = await fetch(`${API_BASE_URL}${path}`, {
    method: options.method ?? "GET",
    headers,
    body: options.body ? JSON.stringify(options.body) : undefined,
    signal: options.signal,
    cache: "no-store",
    redirect: "error",
  });

  const mediaType = (response.headers.get("Content-Type") ?? "").split(";", 1)[0].trim().toLowerCase();
  if (response.status === 200 && mediaType === STREAM_MEDIA_TYPE) {
    return response;
  }

  const payload = parseResponsePayload(await readBoundedText(response, STREAM_ERROR_BODY_LIMIT));
  assertResponseStatus(path, response, payload, session);
  assertEnvelopeSuccess(payload, response.status);
  // A successful status that is neither the expected stream nor an error envelope is a protocol error.
  throw requestError(502, i18n.t("common.requestFailed", { status: 502 }), undefined, response.status);
}

function hasEnvelopeErrorCode(error: unknown, code: string): error is ApiError {
  if (!(error instanceof ApiError) || error.status !== 403) {
    return false;
  }
  const detail = error.detail;
  if (!detail || typeof detail !== "object") {
    return false;
  }
  const data = (detail as { data?: unknown }).data;
  return Boolean(data && typeof data === "object" && (data as { error_code?: unknown }).error_code === code);
}

export function isStepUpRequiredError(error: unknown): error is ApiError {
  return hasEnvelopeErrorCode(error, "STEP_UP_REQUIRED");
}

export function isCredentialGrantRequiredError(error: unknown): error is ApiError {
  return hasEnvelopeErrorCode(error, "CREDENTIAL_GRANT_REQUIRED");
}

export async function fetchWithFallback(url: string, options: RequestInit): Promise<Response> {
  assertAuthTransitionAllowed(undefined);
  const method = (options.method ?? "GET").toUpperCase();
  const directApiBaseUrl = method === "GET" && !hasFetchAuthMaterial(options.headers) && canUseDevDirectFallback(API_BASE_URL)
    ? configuredDevDirectApiUrl()
    : null;
  let response: Response;
  try {
    response = await fetch(`${API_BASE_URL}${url}`, options);
  } catch (error) {
    if (!directApiBaseUrl) {
      throw error;
    }
    response = await fetch(`${directApiBaseUrl}${url}`, withoutFetchAuthHeaders(options));
  }

  if (response.status === 404 && directApiBaseUrl) {
    try {
      response = await fetch(`${directApiBaseUrl}${url}`, withoutFetchAuthHeaders(options));
    } catch {
      // 保留原始 404 响应
    }
  }

  return response;
}

export type PaginatedEnvelope<T> = {
  code: number;
  message: string;
  data: T;
  total: number;
  page: number;
  page_size: number;
};

export function unwrapPaginated<T>(payload: PaginatedEnvelope<T[]>): {
  items: T[];
  total: number;
  page: number;
  pageSize: number;
} {
  return {
    items: payload.data ?? ([] as T[]),
    total: Number(payload.total ?? 0),
    page: Number(payload.page ?? 1),
    pageSize: Number(payload.page_size ?? 20),
  };
}

export function parseNumericId(rawId: string, prefix: string): number {
  const value = rawId.trim();
  if (!value) {
    throw new Error(i18n.t("common.invalidIdEmpty", { prefix }));
  }

  if (value.startsWith(`${prefix}-`)) {
    const suffix = value.slice(prefix.length + 1);
    if (/^\d+$/.test(suffix)) {
      const parsed = Number.parseInt(suffix, 10);
      if (parsed > 0) {
        return parsed;
      }
    }
  } else if (/^\d+$/.test(value)) {
    const parsed = Number.parseInt(value, 10);
    if (parsed > 0) {
      return parsed;
    }
  }

  throw new Error(i18n.t("common.invalidIdFormat", { prefix, rawId }));
}

// 日期格式化函数已迁移到 lib/date-utils.ts；此处 re-export 保留向后兼容
// 既有 import 不变，新代码请直接从 @/lib/date-utils 引入。
export { formatTime, formatDateOnly, formatTimeOnly } from "@/lib/date-utils";

export function extractErrorCode(message?: string): string | undefined {
  if (!message) {
    return undefined;
  }
  const matched = message.match(/XR-[A-Z]+-\d+/);
  return matched?.[0];
}
