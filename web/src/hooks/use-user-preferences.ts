import { useSyncExternalStore } from "react";

const REFRESH_INTERVAL_KEY = "xirang.settings.refresh-interval";

function getStorageValue(key: string, defaultValue: string): string {
  try {
    return localStorage.getItem(key) ?? defaultValue;
  } catch {
    return defaultValue;
  }
}

function createStorageHook(key: string, defaultValue: string) {
  const listeners = new Set<() => void>();
  let snapshot = getStorageValue(key, defaultValue);

  function subscribe(listener: () => void) {
    listeners.add(listener);
    return () => { listeners.delete(listener); };
  }

  function getSnapshot() {
    return snapshot;
  }

  function setValue(value: string) {
    try {
      localStorage.setItem(key, value);
    } catch { /* ignore */ }
    snapshot = value;
    listeners.forEach((l) => l());
  }

  return { subscribe, getSnapshot, setValue };
}

const refreshIntervalStore = createStorageHook(REFRESH_INTERVAL_KEY, "60");

const DEFAULT_REFRESH_INTERVAL_SECONDS = 60;
// setInterval clamps delays above 2^31-1 ms to 1 ms, so longer intervals are invalid.
const MAX_REFRESH_INTERVAL_SECONDS = Math.floor((2 ** 31 - 1) / 1000);

/** Only a whole non-negative decimal integer is a valid interval; 0 disables refresh. */
function parseRefreshInterval(raw: string): number {
  if (!/^\d+$/.test(raw)) return DEFAULT_REFRESH_INTERVAL_SECONDS;
  const seconds = Number(raw);
  return seconds <= MAX_REFRESH_INTERVAL_SECONDS ? seconds : DEFAULT_REFRESH_INTERVAL_SECONDS;
}

export function useRefreshInterval(): [number, (v: string) => void] {
  const raw = useSyncExternalStore(refreshIntervalStore.subscribe, refreshIntervalStore.getSnapshot);
  return [parseRefreshInterval(raw), refreshIntervalStore.setValue];
}
