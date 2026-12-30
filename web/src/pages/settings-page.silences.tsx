import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react"
import { useTranslation } from "react-i18next"
import type { TFunction } from "i18next"
import { BellRing, CalendarX2, Plus } from "lucide-react"
import { CreateSilenceDialog } from "@/components/create-silence-dialog"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { HorizontalScrollRegion } from "@/components/ui/horizontal-scroll-region"
import { toast } from "@/components/ui/toast-sonner"
import { useAuth } from "@/context/auth-context.hooks"
import { useConfirm } from "@/hooks/use-confirm"
import { usePhoneLayout } from "@/hooks/use-phone-layout"
import { apiClient } from "@/lib/api/client"
import {
  getAuthIdentitySnapshot,
  getAuthSessionGeneration,
  isAuthTransitionActive,
  subscribeAuthTransition,
} from "@/lib/api/core"
import {
  parseSilenceTags,
  type Silence,
} from "@/lib/api/silences"
import { SILENCE_CATEGORIES } from "@/lib/silence-categories"
import { getErrorMessage } from "@/lib/utils"

function describeMatch(s: Silence, t: TFunction): string {
  const parts: string[] = []
  if (s.matchNodeId) parts.push(`#${s.matchNodeId}`)
  if (s.matchCategory) {
    const type = SILENCE_CATEGORIES.find((item) => item.value === s.matchCategory)
    parts.push(type ? t(type.i18nKey) : s.matchCategory)
  }
  const tags = s.matchTags.length ? s.matchTags : parseSilenceTags(s)
  if (tags.length) parts.push(tags.join(","))
  return parts.length ? parts.join(" · ") : t("silences.nodeAll")
}

function formatMinute(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const pad = (n: number) => n.toString().padStart(2, "0")
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

type SilencePhase = "active" | "scheduled" | "expired"

/** Ending a rule only moves its end to now, so an ended rule reads as expired even when it never started. */
function silencePhase(s: Silence, now: number): SilencePhase {
  if (Date.parse(s.endsAt) <= now) return "expired"
  return Date.parse(s.startsAt) > now ? "scheduled" : "active"
}

const CLOCK_REFRESH_MS = 60_000

function remaining(endAt: string, now: number, t: TFunction): string {
  const diffMs = Date.parse(endAt) - now
  if (Number.isNaN(diffMs)) return "—"
  const hours = Math.floor(diffMs / 3_600_000)
  if (hours < 1) {
    const minutes = Math.floor(diffMs / 60_000)
    return t("silences.remaining.minutes", { minutes: Math.max(minutes, 1) })
  }
  return t("silences.remaining.hours", { hours })
}

type SilenceGroupProps = {
  phase: SilencePhase
  label: string
  items: Silence[]
  now: number
  revoking: number | null
  onRevoke: (s: Silence) => void
}

/** Time left while active, start while scheduled. An expired rule has neither, and nothing left to do to it. */
function SilenceGroup({ phase, label, items, now, revoking, onRevoke }: SilenceGroupProps) {
  const { t } = useTranslation()
  const isPhone = usePhoneLayout()
  const timing = (s: Silence) => phase === "active"
    ? remaining(s.endsAt, now, t)
    : t("silences.startsAtTime", { time: formatMinute(s.startsAt) })
  const timingLabel = t(phase === "active" ? "silences.columns.remaining" : "silences.columns.status")
  const revokeButton = (s: Silence) => (
    <Button
      size="sm"
      variant="outline"
      className="h-11 md:h-8"
      disabled={revoking !== null}
      onClick={() => onRevoke(s)}
    >
      {phase === "active" ? <BellRing className="size-4" aria-hidden="true" /> : <CalendarX2 className="size-4" aria-hidden="true" />}
      {revoking === s.id ? t("common.loading") : t(phase === "active" ? "silences.revoke" : "silences.cancelScheduled")}
      {/* 名称以可见文字开头，再补充目标规则，进行中同样保持可定位 */}
      <span className="sr-only"> {t(phase === "active" ? "silences.revokeTarget" : "silences.cancelScheduledTarget", { name: s.name })}</span>
    </Button>
  )

  return isPhone ? (
    <ul aria-label={label} className="space-y-3">
      {items.map((s) => (
        <li key={s.id} className="space-y-3 rounded-lg border border-border bg-card p-3.5 text-sm">
          <p className="min-w-0 break-words font-medium text-foreground [overflow-wrap:anywhere]">{s.name}</p>
          <dl className="grid grid-cols-1 gap-y-2 text-xs">
            {phase !== "expired" ? (
              <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
                <dt className="text-muted-foreground">{timingLabel}</dt>
                <dd className="tabular-nums text-foreground">{timing(s)}</dd>
              </div>
            ) : null}
            <div className="min-w-0 space-y-0.5">
              <dt className="text-muted-foreground">{t("silences.columns.match")}</dt>
              <dd className="min-w-0 break-words text-foreground [overflow-wrap:anywhere]">{describeMatch(s, t)}</dd>
            </div>
            <div className="min-w-0 space-y-0.5">
              <dt className="text-muted-foreground">{t("silences.columns.window")}</dt>
              <dd className="min-w-0 break-words tabular-nums text-muted-foreground">
                {formatMinute(s.startsAt)} → {formatMinute(s.endsAt)}
              </dd>
            </div>
          </dl>
          {phase !== "expired" ? (
            <div className="flex items-center justify-end border-t border-border/70 pt-2">{revokeButton(s)}</div>
          ) : null}
        </li>
      ))}
    </ul>
  ) : (
    <HorizontalScrollRegion
      aria-label={label}
      frameClassName="overflow-hidden rounded-md"
      className="rounded-md"
    >
      <table className="w-full text-sm">
        <thead>
          <tr className="border-b border-border text-left text-muted-foreground">
            <th scope="col" className="pb-2 pr-3 font-medium whitespace-nowrap">{t("silences.columns.name")}</th>
            <th scope="col" className="pb-2 pr-3 font-medium whitespace-nowrap">{t("silences.columns.match")}</th>
            <th scope="col" className="pb-2 pr-3 font-medium whitespace-nowrap">{t("silences.columns.window")}</th>
            {phase !== "expired" ? (
              <>
                <th scope="col" className="pb-2 pr-3 font-medium whitespace-nowrap">{timingLabel}</th>
                <th scope="col" className="pb-2 text-right font-medium whitespace-nowrap">{t("silences.columns.actions")}</th>
              </>
            ) : null}
          </tr>
        </thead>
        <tbody>
          {items.map((s) => (
            <tr key={s.id} className="border-b border-border/50 last:border-0">
              <td className="min-w-[8rem] max-w-[16rem] break-words py-2 pr-3 align-top font-medium [overflow-wrap:anywhere]">{s.name}</td>
              <td className="min-w-[8rem] max-w-[14rem] break-words py-2 pr-3 align-top text-muted-foreground [overflow-wrap:anywhere]">
                {describeMatch(s, t)}
              </td>
              <td className="py-2 pr-3 align-top tabular-nums text-muted-foreground">
                {formatMinute(s.startsAt)} → {formatMinute(s.endsAt)}
              </td>
              {phase !== "expired" ? (
                <>
                  <td className="whitespace-nowrap py-2 pr-3 align-top tabular-nums text-muted-foreground">{timing(s)}</td>
                  <td className="whitespace-nowrap py-2 align-top text-right">{revokeButton(s)}</td>
                </>
              ) : null}
            </tr>
          ))}
        </tbody>
      </table>
    </HorizontalScrollRegion>
  )
}

function isAbortError(error: unknown): boolean {
  if (error instanceof DOMException && error.name === "AbortError") return true
  return error instanceof Error && error.name === "AbortError"
}

type SilenceListOwner = {
  localGeneration: number
  authGeneration: number
  token: string
}

export function SilencesPanel() {
  const { token, role } = useAuth()
  return <SilencesPanelContent key={`${token ?? ""}\0${role ?? ""}`} />
}

function SilencesPanelContent() {
  const { t } = useTranslation()
  const { token, role } = useAuth()
  const { confirm, dialog, cancelPending } = useConfirm()
  const [silences, setSilences] = useState<Silence[]>([])
  const [now, setNow] = useState(() => Date.now())
  const [loaded, setLoaded] = useState(false)
  const [loading, setLoading] = useState(role === "admin" && Boolean(token))
  const [listFailed, setListFailed] = useState(false)
  const [listErrorDetail, setListErrorDetail] = useState<string | null>(null)
  const [createOpen, setCreateOpen] = useState(false)
  const [revoking, setRevoking] = useState<number | null>(null)
  const [listNonce, setListNonce] = useState(0)
  const mountedRef = useRef(false)
  const localGenerationRef = useRef(0)
  const listAttemptRef = useRef(0)
  const listAbortRef = useRef<AbortController | null>(null)
  const revokeAttemptRef = useRef(0)
  // Released only by the owned finally or layout/transition cleanup.
  const revokeLockRef = useRef(false)
  const loadedRef = useRef(false)
  const silencesRef = useRef<Silence[]>([])
  const titleRef = useRef<HTMLHeadingElement | null>(null)
  const identityRef = useRef({ token, role })

  const canManage = role === "admin" && typeof token === "string" && token.length > 0

  /**
   * listSilences receives a signal, but a settled response is applied only when
   * the attempt, this mount generation, and the admin identity still match the
   * values captured before the request. A late response can ignore cancellation.
   */
  const captureOwner = (): SilenceListOwner | null => {
    if (!mountedRef.current) return null
    if (isAuthTransitionActive()) return null
    const currentToken = identityRef.current.token
    const currentRole = identityRef.current.role
    if (currentRole !== "admin" || !currentToken) return null
    const snapshot = getAuthIdentitySnapshot()
    if (snapshot.token !== currentToken || snapshot.role !== "admin") return null
    return {
      localGeneration: localGenerationRef.current,
      authGeneration: getAuthSessionGeneration(),
      token: currentToken,
    }
  }

  const ownerCurrent = (owner: SilenceListOwner): boolean => {
    if (!mountedRef.current) return false
    if (localGenerationRef.current !== owner.localGeneration) return false
    if (isAuthTransitionActive()) return false
    if (getAuthSessionGeneration() !== owner.authGeneration) return false
    if (identityRef.current.token !== owner.token || identityRef.current.role !== "admin") return false
    const snapshot = getAuthIdentitySnapshot()
    return snapshot.token === owner.token && snapshot.role === "admin"
  }


  const requestList = useCallback(() => {
    if (!mountedRef.current || isAuthTransitionActive()) return
    const currentToken = identityRef.current.token
    const currentRole = identityRef.current.role
    if (currentRole !== "admin" || !currentToken) return
    const snapshot = getAuthIdentitySnapshot()
    if (snapshot.token !== currentToken || snapshot.role !== "admin") return
    setLoading(true)
    setListNonce((version) => version + 1)
  }, [])

  useLayoutEffect(() => {
    mountedRef.current = true
    identityRef.current = { token, role }
    localGenerationRef.current += 1
    return () => {
      mountedRef.current = false
      localGenerationRef.current += 1
      listAttemptRef.current += 1
      revokeAttemptRef.current += 1
      revokeLockRef.current = false
      listAbortRef.current?.abort()
      listAbortRef.current = null
    }
  }, [token, role])


  useLayoutEffect(() => {
    const retire = () => {
      localGenerationRef.current += 1
      listAttemptRef.current += 1
      revokeAttemptRef.current += 1
      revokeLockRef.current = false
      listAbortRef.current?.abort()
      listAbortRef.current = null
      cancelPending()
      setCreateOpen(false)
      setRevoking(null)
      setLoading(false)
      if (!loadedRef.current) setListFailed(true)
    }
    if (isAuthTransitionActive()) retire()
    return subscribeAuthTransition(() => {
      if (isAuthTransitionActive()) {
        retire()
        return
      }
      requestList()
    })
  }, [cancelPending, requestList])

  // Rules start and end while the page is open. Wake at the next change, and each minute for the time left.
  useEffect(() => {
    if (silences.length === 0) return
    const next = Math.min(
      now + CLOCK_REFRESH_MS,
      ...silences.flatMap((s) => [Date.parse(s.startsAt), Date.parse(s.endsAt)]).filter((at) => at > now),
    )
    const tick = () => setNow(Date.now())
    const timer = window.setTimeout(tick, Math.max(next - Date.now(), 0) + 1)
    // Browsers hold timers back in hidden tabs.
    document.addEventListener("visibilitychange", tick)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener("visibilitychange", tick)
    }
  }, [now, silences])

  useEffect(() => {
    if (role !== "admin" || !token) return
    const owner = captureOwner()
    if (!owner) return
    const attempt = ++listAttemptRef.current
    const controller = new AbortController()
    listAbortRef.current = controller
    void apiClient.listSilences(owner.token, false, { signal: controller.signal })
      .then((data) => {
        if (listAttemptRef.current !== attempt || !ownerCurrent(owner)) return
        loadedRef.current = true
        silencesRef.current = data
        setSilences(data)
        setNow(Date.now())
        setLoaded(true)
        setListFailed(false)
        setListErrorDetail(null)
      })
      .catch((error: unknown) => {
        if (listAttemptRef.current !== attempt || !ownerCurrent(owner)) return
        if (isAbortError(error)) return
        const message = getErrorMessage(error)
        if (listAttemptRef.current !== attempt || !ownerCurrent(owner)) return
        setListFailed(true)
        setListErrorDetail(message)
        if (listAttemptRef.current !== attempt || !ownerCurrent(owner)) return
        toast.error(message)
      })
      .finally(() => {
        if (listAttemptRef.current !== attempt) return
        if (!ownerCurrent(owner)) return
        setLoading(false)
      })
    return () => {
      controller.abort()
      if (listAbortRef.current === controller) listAbortRef.current = null
    }
    // Owner capture reads refs that the layout effects above maintain.
  }, [token, role, listNonce])

  const handleRevoke = async ({ id, name }: Silence) => {
    if (revokeLockRef.current) return
    const owner = captureOwner()
    if (!owner) return
    // The server ends a rule by moving its end to now, which would rewrite the end of one that already expired.
    // So the phase is read from the latest list and the current time, both here and after the confirmation.
    const asked = silencesRef.current.find((s) => s.id === id)
    const phase = asked && silencePhase(asked, Date.now())
    if (!asked || !phase || phase === "expired") {
      setNow(Date.now())
      toast.info(t(phase ? "silences.alreadyExpired" : "silences.targetMissing", { name }))
      return
    }
    revokeLockRef.current = true
    const attempt = ++revokeAttemptRef.current
    try {
      const match = describeMatch(asked, t)
      const confirmed = await confirm(phase === "active" ? {
        title: t("silences.endConfirmTitle"),
        description: t("silences.endConfirmDesc", { name, match }),
        confirmText: t("silences.revoke"),
        cancelText: t("silences.keep"),
      } : {
        title: t("silences.cancelConfirmTitle"),
        description: t("silences.cancelConfirmDesc", { name, match }),
        confirmText: t("silences.cancelScheduled"),
        cancelText: t("silences.keep"),
      })
      if (!confirmed || revokeAttemptRef.current !== attempt || !ownerCurrent(owner)) return
      const latest = silencesRef.current.find((s) => s.id === id)
      const latestPhase = latest && silencePhase(latest, Date.now())
      if (latestPhase !== phase) {
        setNow(Date.now())
        const reason = !latestPhase ? "targetMissing" : latestPhase === "expired" ? "alreadyExpired" : "stateChanged"
        toast.info(t(`silences.${reason}`, { name }))
        return
      }
      setRevoking(id)
      await apiClient.deleteSilence(owner.token, id)
      if (revokeAttemptRef.current !== attempt || !ownerCurrent(owner)) return
      toast.success(t(phase === "active" ? "silences.ended" : "silences.cancelled", { name }))
      // The rule's row is about to move into the collapsed group; do not drop focus with it.
      titleRef.current?.focus()
      requestList()
    } catch (error: unknown) {
      if (revokeAttemptRef.current !== attempt || !ownerCurrent(owner)) return
      toast.error(getErrorMessage(error))
    } finally {
      if (revokeAttemptRef.current === attempt && ownerCurrent(owner)) {
        revokeLockRef.current = false
        setRevoking((current) => (current === id ? null : current))
      }
    }
  }

  const showInitialLoading = canManage && !loaded && (loading || !listFailed)

  const byPhase: Record<SilencePhase, Silence[]> = { active: [], scheduled: [], expired: [] }
  for (const s of silences) byPhase[silencePhase(s, now)].push(s)

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
        <CardTitle ref={titleRef} tabIndex={-1} className="text-base focus:outline-none">{t("silences.title")}</CardTitle>
        {canManage ? (
          <Button
            size="sm"
            onClick={() => {
              if (!captureOwner()) return
              setCreateOpen(true)
            }}
          >
            <Plus className="mr-1 size-4" aria-hidden="true" />
            {t("silences.new")}
          </Button>
        ) : null}
      </CardHeader>
      <CardContent>
        {canManage ? (
          showInitialLoading ? (
            <p className="text-sm text-muted-foreground">{t("common.loading")}</p>
          ) : (
            <div className="space-y-3">
              {listFailed ? (
                <div
                  role="alert"
                  className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2 text-sm text-[hsl(var(--destructive-text))]"
                >
                  <div className="min-w-0 space-y-1">
                    <p>{t("silences.loadFailed")}</p>
                    {listErrorDetail ? <p className="break-words text-xs">{listErrorDetail}</p> : null}
                  </div>
                  <Button type="button" size="sm" variant="outline" onClick={requestList}>
                    {t("silences.loadRetry")}
                  </Button>
                </div>
              ) : null}
              {loading && loaded ? (
                <p className="text-xs text-muted-foreground">{t("common.loading")}</p>
              ) : null}
              {loaded && silences.length === 0 ? (
                <p className="text-sm text-muted-foreground">{t("silences.empty")}</p>
              ) : silences.length > 0 ? (
                <div className="space-y-5">
                  {byPhase.active.length + byPhase.scheduled.length === 0 ? (
                    <p className="text-sm text-muted-foreground">{t("silences.noCurrentRules")}</p>
                  ) : (["active", "scheduled"] as const).map((phase) => byPhase[phase].length > 0 ? (
                    <div key={phase} className="space-y-2">
                      <h4 className="text-sm font-medium">{t(`silences.sections.${phase}`)}</h4>
                      <SilenceGroup
                        phase={phase}
                        label={t(`silences.sections.${phase}`)}
                        items={byPhase[phase]}
                        now={now}
                        revoking={revoking}
                        onRevoke={(s) => void handleRevoke(s)}
                      />
                    </div>
                  ) : null)}
                  {byPhase.expired.length > 0 ? (
                    <details className="border-t border-border pt-1">
                      <summary className="cursor-pointer rounded-sm py-3 text-sm text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
                        {t("silences.sections.expired", { count: byPhase.expired.length })}
                      </summary>
                      <div className="pt-2">
                        <SilenceGroup
                          phase="expired"
                          label={t("silences.sections.expired", { count: byPhase.expired.length })}
                          items={byPhase.expired}
                          now={now}
                          revoking={revoking}
                          onRevoke={(s) => void handleRevoke(s)}
                        />
                      </div>
                    </details>
                  ) : null}
                </div>
              ) : null}
            </div>
          )
        ) : null}
      </CardContent>

      {canManage && token && createOpen ? (
        <CreateSilenceDialog
          open={createOpen}
          onOpenChange={setCreateOpen}
          onCreated={requestList}
          token={token}
        />
      ) : null}
      {dialog}
    </Card>
  )
}
