import { request } from "./core"
import type {
  SLOComplianceResult,
  SLODefinition,
  SLOMetricType,
  SLOStatus,
  SLOSummary,
} from "@/types/domain"

export type SLOInput = {
  name: string
  metricType: SLOMetricType
  matchTags: string[]
  threshold: number
  windowDays: number
  enabled: boolean
  escalationPolicyId?: number | null
}

type RawSLODefinition = {
  id: number
  name: string
  metric_type?: string
  match_tags?: string | string[] | null
  threshold?: number
  window_days?: number
  enabled?: boolean
  created_by?: number
  created_at?: string
  updated_at?: string
  escalation_policy_id?: number | null
}

type RawSLOComplianceResult = {
  slo_id?: unknown
  name?: string
  metric_type?: string
  window_start?: string
  window_end?: string
  threshold?: unknown
  observed?: unknown
  sample_count?: unknown
  error_budget_remaining_pct?: unknown
  burn_rate_1h?: unknown
  status?: unknown
}

function mapMetricType(raw?: string): SLOMetricType | null {
  return raw === "success_rate" ? "success_rate" : null
}

const SLO_STATUSES: readonly SLOStatus[] = ["healthy", "warning", "breached", "insufficient_data"]

function isWithin(value: unknown, max: number): value is number {
  return typeof value === "number" && value >= 0 && value <= max
}

function mapSLO(row: RawSLODefinition): SLODefinition | null {
  const metricType = mapMetricType(row.metric_type)
  if (!metricType) return null
  return {
    id: row.id,
    name: row.name,
    metricType,
    matchTags: row.match_tags ?? null,
    threshold: Number(row.threshold) || 0,
    windowDays: Number(row.window_days) || 0,
    enabled: Boolean(row.enabled),
    createdBy: Number(row.created_by) || 0,
    createdAt: String(row.created_at ?? ""),
    updatedAt: String(row.updated_at ?? ""),
    escalationPolicyId: row.escalation_policy_id ?? null,
  }
}

/** A required figure that is missing or out of range fails the read; as 0 or "insufficient" it would pass for a result. */
function mapCompliance(row: RawSLOComplianceResult | null, id: number): SLOComplianceResult {
  const metricType = mapMetricType(row?.metric_type)
  const status = SLO_STATUSES.find((value) => value === row?.status)
  if (!row || !metricType || !status || row.slo_id !== id
    || !isWithin(row.threshold, 1) || !isWithin(row.observed, 1) || !isWithin(row.error_budget_remaining_pct, 100)
    || !isWithin(row.sample_count, Number.MAX_SAFE_INTEGER) || !Number.isInteger(row.sample_count)) {
    throw new Error("Invalid SLO compliance response")
  }
  return {
    sloId: id,
    name: String(row.name ?? ""),
    metricType,
    windowStart: String(row.window_start ?? ""),
    windowEnd: String(row.window_end ?? ""),
    threshold: row.threshold,
    observed: row.observed,
    sampleCount: row.sample_count,
    errorBudgetRemainingPct: row.error_budget_remaining_pct,
    // The hourly rate is supplementary: when it is unknown, the long-window result still stands.
    burnRate1h: isWithin(row.burn_rate_1h, Number.MAX_VALUE) ? row.burn_rate_1h : null,
    status,
  }
}

function toSLOWire(input: SLOInput) {
  return {
    name: input.name,
    metric_type: input.metricType,
    match_tags: input.matchTags,
    threshold: input.threshold,
    window_days: input.windowDays,
    enabled: input.enabled,
    escalation_policy_id: input.escalationPolicyId,
  }
}

export function parseSLOTags(s: Pick<SLODefinition, "matchTags">): string[] {
  if (!s.matchTags || (typeof s.matchTags === "string" && s.matchTags.trim() === "")) return []
  if (Array.isArray(s.matchTags)) return s.matchTags
  try {
    const parsed = JSON.parse(s.matchTags)
    return Array.isArray(parsed) ? parsed : []
  } catch {
    return []
  }
}

export function createSLOApi() {
  return {
    async listSLOs(token: string, options?: { signal?: AbortSignal }): Promise<SLODefinition[]> {
      const rows = await request<RawSLODefinition[]>("/slos", { token, signal: options?.signal })
      return (rows ?? []).map(mapSLO).filter((row): row is SLODefinition => row != null)
    },

    async createSLO(token: string, input: SLOInput): Promise<SLODefinition> {
      const row = await request<RawSLODefinition>("/slos", { method: "POST", token, body: toSLOWire(input) })
      const mapped = mapSLO(row)
      if (!mapped) throw new Error("")
      return mapped
    },

    async updateSLO(token: string, id: number, input: SLOInput): Promise<SLODefinition> {
      const row = await request<RawSLODefinition>(`/slos/${id}`, { method: "PATCH", token, body: toSLOWire(input) })
      const mapped = mapSLO(row)
      if (!mapped) throw new Error("")
      return mapped
    },

    async deleteSLO(token: string, id: number): Promise<void> {
      return request<void>(`/slos/${id}`, { method: "DELETE", token })
    },

    async getSLOCompliance(token: string, id: number, options?: { signal?: AbortSignal }): Promise<SLOComplianceResult> {
      const row = await request<RawSLOComplianceResult>(`/slos/${id}/compliance`, { token, signal: options?.signal })
      return mapCompliance(row, id)
    },

    async getSLOSummary(token: string, options?: { signal?: AbortSignal }): Promise<SLOSummary> {
      return request<SLOSummary>("/slos/compliance-summary", { token, signal: options?.signal })
    },
  }
}
