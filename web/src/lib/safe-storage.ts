// Dependency leaf shared by the auth provider and step-up proof storage: Web Storage access that
// treats a missing window or a throwing storage (private mode, quota, disabled) as absent.

export function getSessionStorage(): Storage | null {
  if (typeof window === "undefined") {
    return null;
  }
  return window.sessionStorage;
}

export function safeGetItem(storage: Storage | null, key: string): string | null {
  try {
    return storage?.getItem(key) ?? null;
  } catch {
    return null;
  }
}

export function safeSetItem(storage: Storage | null, key: string, value: string): void {
  try {
    storage?.setItem(key, value);
  } catch {
    // ignore storage failures
  }
}

export function safeRemoveItem(storage: Storage | null, key: string): void {
  try {
    storage?.removeItem(key);
  } catch {
    // ignore storage failures
  }
}
