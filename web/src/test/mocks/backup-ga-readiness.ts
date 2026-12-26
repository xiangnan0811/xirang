// Loaded by the shared MSW handlers before a test configures language or module mocks, so it imports no app code.

/** Schema 2 wire payload of a healthy service. */
export function rawBackupGaReadiness(overrides: Record<string, unknown> = {}) {
  return {
    schema_version: 2,
    requested: true,
    source: "default",
    state: "running",
    capabilities: {
      browse: true, search: true, content: true, publication: true, recovery: true, export: true, retention: true,
    },
    optional_disabled: [],
    issues: [],
    last_checked_at: "2026-12-26T08:00:00Z",
    retrying: false,
    actions: ["disable", "retry"],
    class: "existing",
    status: "ready",
    inventory_complete: true,
    inventory_digest: "0123456789abcdef".repeat(4),
    export_root_valid: true,
    key_domains_ready: true,
    worker_optional: true,
    counts: { candidates: 2, conflicts: 0, unsupported: 0, capability_gaps: 0 },
    conflicts: [],
    ...overrides,
  };
}

export const NO_CAPABILITIES = {
  browse: false, search: false, content: false, publication: false, recovery: false, export: false, retention: false,
};
