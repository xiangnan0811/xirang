import { Copy, ExternalLink, Loader2, RefreshCw } from "lucide-react";
import { useId, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { toast } from "@/components/ui/toast-sonner";
import type {
  GuidedCheckResult,
  GuidedDeliveryProgress,
  GuidedManagementInfo,
  GuidedProgressStage,
  GuidedStageEvent,
} from "@/lib/api/guided-recovery-api";
import { cn } from "@/lib/utils";

import {
  formatGuidedInstant,
  guidedAppAccess,
  guidedDurationParts,
  guidedManagementCommands,
  type GuidedTiming,
} from "./guided-recovery-model";
import type { GuidedRecheckState } from "./use-guided-recovery-progress";

const P = "backupAssets.guided.progress";

function formatGuidedDuration(t: TFunction, ms: number): string {
  const { hours, minutes, seconds } = guidedDurationParts(ms);
  if (hours > 0) return t(`${P}.live.duration.hours`, { hours, minutes, seconds });
  if (minutes > 0) return t(`${P}.live.duration.minutes`, { minutes, seconds });
  return t(`${P}.live.duration.seconds`, { seconds });
}

function Section({ title, note, children, className }: {
  title: string; note?: string; children: ReactNode; className?: string;
}) {
  const headingId = useId();
  return (
    <section aria-labelledby={headingId} className={cn("grid min-w-0 gap-2 rounded-lg border border-border p-3", className)}>
      <div className="grid gap-0.5">
        <h4 id={headingId} className="text-xs font-semibold">{title}</h4>
        {note !== undefined ? <p className="text-xs text-muted-foreground">{note}</p> : null}
      </div>
      {children}
    </section>
  );
}

const DL = "grid min-w-0 gap-x-4 gap-y-1 text-xs sm:grid-cols-[auto_minmax(0,1fr)] sm:gap-y-1.5";

function Row({ label, hint, children, mono = false }: { label: string; hint?: string; children: ReactNode; mono?: boolean }) {
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0 break-words">
        <span className={cn(mono && "font-mono tabular-nums")}>{children}</span>
        {hint !== undefined ? <span className="block text-muted-foreground">{hint}</span> : null}
      </dd>
    </>
  );
}

export interface GuidedTimingSectionProps {
  timing: GuidedTiming;
  progress: GuidedDeliveryProgress | null;
  finishedAt: number | null;
  /** The stage in progress or stopped in, for its entry time. */
  stage: GuidedProgressStage | null;
  stageSince: number | null;
  /** Browser time of the last successful read. */
  observedAt: number | null;
  /** Best estimate of the server's current time. */
  now: number;
  terminal: boolean;
}

/**
 * Four separate clocks, never merged: worker heartbeat (alive), data progress (moved), stage entry (where),
 * and this page's last read (how fresh the view is). Missing ones are said to be unreported, never guessed.
 */
export function GuidedTimingSection({
  timing, progress, finishedAt, stage, stageSince, observedAt, now, terminal,
}: GuidedTimingSectionProps) {
  const { t } = useTranslation();
  const at = (epoch: number) => formatGuidedInstant(epoch, now);
  // While running, the age of a liveness or progress clock is the useful part.
  const aged = (epoch: number) => (terminal
    ? at(epoch)
    : t(`${P}.timing.ago`, { time: at(epoch), ago: formatGuidedDuration(t, Math.max(0, now - epoch)) }));
  const deadlineAt = progress?.deadlineAt ?? null;

  return (
    <Section title={t(`${P}.timing.title`)} note={t(`${P}.timing.note`)}>
      <dl className={DL}>
        <Row label={t(`${P}.timing.accepted`)} mono>{at(timing.acceptedAt)}</Row>
        {terminal ? (
          <Row label={t(`${P}.timing.finished`)} mono={finishedAt !== null}>
            {finishedAt !== null ? at(finishedAt) : t(`${P}.timing.finishedUnknown`)}
          </Row>
        ) : null}
        {timing.elapsedMs !== null ? (
          <Row
            label={t(timing.elapsedKind === "running" ? `${P}.timing.elapsed` : `${P}.timing.total`)}
            hint={timing.elapsedKind === "observed" ? t(`${P}.timing.observedHint`) : undefined}
            mono
          >
            {timing.elapsedKind === "observed"
              ? t(`${P}.timing.observed`, { duration: formatGuidedDuration(t, timing.elapsedMs) })
              : formatGuidedDuration(t, timing.elapsedMs)}
          </Row>
        ) : null}
        {deadlineAt !== null ? (
          <Row
            label={t(`${P}.timing.timeLimit`)}
            hint={timing.overrunMs !== null
              ? t(`${P}.timing.overrun`, { duration: formatGuidedDuration(t, timing.overrunMs) })
              : undefined}
          >
            {terminal
              ? t(`${P}.timing.limitAt`, { time: at(deadlineAt) })
              : timing.deadlinePassed
                ? t(`${P}.timing.limitReached`, { time: at(deadlineAt) })
                : t(`${P}.timing.limitLeft`, {
                  time: at(deadlineAt), left: formatGuidedDuration(t, timing.remainingMs ?? 0),
                })}
          </Row>
        ) : null}
        {progress !== null ? (
          <>
            <Row label={t(`${P}.timing.heartbeat`)} hint={t(`${P}.timing.heartbeatHint`)}>
              {progress.heartbeatAt !== null ? aged(progress.heartbeatAt) : t(`${P}.timing.notReported`)}
            </Row>
            <Row label={t(`${P}.timing.dataProgress`)} hint={t(`${P}.timing.dataProgressHint`)}>
              {aged(progress.updatedAt)}
            </Row>
            {stage !== null ? (
              <Row label={t(`${P}.timing.stageSince`)}>
                {stageSince !== null
                  ? t(`${P}.timing.stageSinceValue`, { stage: t(`${P}.live.stages.${stage}`), time: at(stageSince) })
                  : t(`${P}.timing.notReported`)}
              </Row>
            ) : null}
          </>
        ) : null}
        {observedAt !== null ? (
          <Row label={t(`${P}.timing.refreshed`)} hint={t(`${P}.timing.refreshedHint`)} mono>
            {formatGuidedInstant(observedAt, observedAt)}
          </Row>
        ) : null}
      </dl>
    </Section>
  );
}

export interface GuidedActivityLogProps {
  acceptedAt: number;
  events: readonly GuidedStageEvent[];
  /** Present only once the server recorded the finish; the outcome text is the confirmed summary. */
  finished: { at: number; summary: string } | null;
  now: number;
}

/** What the server recorded, oldest first. Nothing is filled in for an older restore without stage events. */
export function GuidedActivityLog({ acceptedAt, events, finished, now }: GuidedActivityLogProps) {
  const { t } = useTranslation();
  const entries = [
    { at: acceptedAt, label: t(`${P}.log.accepted`) },
    ...events.map((event) => ({ at: event.at, label: t(`${P}.live.stages.${event.stage}`) })),
    ...(finished !== null ? [{ at: finished.at, label: t(`${P}.log.finished`, { summary: finished.summary }) }] : []),
  ];
  return (
    <Section title={t(`${P}.log.title`)}>
      <ol className="grid gap-1 text-xs">
        {entries.map((entry, index) => (
          <li key={index} className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-x-3">
            <time dateTime={new Date(entry.at).toISOString()} className="font-mono tabular-nums text-muted-foreground">
              {formatGuidedInstant(entry.at, now)}
            </time>
            <span className="min-w-0 break-words">{entry.label}</span>
          </li>
        ))}
      </ol>
      {events.length === 0 ? <p className="text-xs text-muted-foreground">{t(`${P}.log.empty`)}</p> : null}
    </Section>
  );
}

export interface GuidedRecheckSectionProps {
  /** Offered only for a finished restore with delivered files and an exact start receipt. */
  available: boolean;
  lastCheck: GuidedCheckResult | null;
  recheck: GuidedRecheckState;
  onRecheck: () => void;
  now: number;
}

export function GuidedRecheckSection({ available, lastCheck, recheck, onRecheck, now }: GuidedRecheckSectionProps) {
  const { t } = useTranslation();
  const sending = recheck.status === "sending";
  const describe = (result: GuidedCheckResult) => ({
    status: t(`${P}.recheck.status.${result.status}`), time: formatGuidedInstant(result.checkedAt, now),
  });
  // The answer to this page's request is newest; a persisted result from the same check reads the same.
  const answered = recheck.status === "done" ? recheck.result : null;
  const persisted = lastCheck !== null && (answered === null || lastCheck.checkedAt > answered.checkedAt) ? lastCheck : null;
  return (
    <Section title={t(`${P}.recheck.title`)} note={t(`${P}.recheck.hint`)}>
      {answered !== null ? (
        <p role="status" className="text-sm">{t(`${P}.recheck.result`, describe(answered))}</p>
      ) : null}
      {persisted !== null ? (
        <p className="text-xs text-muted-foreground">{t(`${P}.recheck.last`, describe(persisted))}</p>
      ) : null}
      {recheck.status !== "idle" && recheck.status !== "sending" && recheck.status !== "done" ? (
        <InlineAlert tone={recheck.status === "unconfirmed" || recheck.status === "rate_limited" ? "warning" : "info"}>
          {t(`${P}.recheck.${recheck.status}`)}
        </InlineAlert>
      ) : null}
      {available ? (
        <div>
          {/* Stays focusable while sending so a keyboard user keeps their place. */}
          <Button
            type="button"
            size="sm"
            variant="outline"
            className={cn("touch-target min-h-11 lg:min-h-8", sending && "cursor-not-allowed opacity-50")}
            aria-disabled={sending}
            onClick={() => {
              if (!sending) onRecheck();
            }}
          >
            {sending
              ? <Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />
              : <RefreshCw aria-hidden className="size-4" />}
            {t(sending ? `${P}.recheck.sending` : `${P}.recheck.action`)}
          </Button>
        </div>
      ) : null}
    </Section>
  );
}

const LOOPBACK = /^(?:127\.|::1$)/;

function CommandLine({ label, command }: { label: string; command: string }) {
  const { t } = useTranslation();
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(command);
      toast.success(t(`${P}.manage.commandCopied`));
    } catch {
      toast.error(t(`${P}.manage.commandCopyFailed`));
    }
  };
  return (
    <li className="grid min-w-0 gap-1">
      <span className="text-xs text-muted-foreground">{label}</span>
      <div className="flex min-w-0 items-start gap-2">
        <code className="min-w-0 flex-1 select-all rounded-md bg-muted px-2 py-1.5 font-mono text-xs [overflow-wrap:anywhere]">
          {command}
        </code>
        <Button
          type="button"
          size="icon"
          variant="ghost"
          className="touch-target size-11 shrink-0 lg:size-8"
          aria-label={t(`${P}.manage.copyCommand`, { label })}
          onClick={() => void copy()}
        >
          <Copy aria-hidden className="size-4" />
        </Button>
      </div>
    </li>
  );
}

export interface GuidedManagementSectionProps {
  jobId: string;
  info: GuidedManagementInfo;
  /** Where the files were delivered, as shown above. */
  folder: string;
  /** The delivered folder's absolute path when the restore was planned by path. */
  absoluteFolder: string | null;
  /** The node's registered address, validated before any link is built from it; null when not read. */
  nodeHost: string | null;
  /** The app is confirmed ready by the newest check or a succeeded delivery. */
  ready: boolean;
}

/** Management detail recorded by the start, with copyable commands; nothing here acts on the target. */
export function GuidedManagementSection({
  jobId, info, folder, absoluteFolder, nodeHost, ready,
}: GuidedManagementSectionProps) {
  const { t } = useTranslation();
  const commands = guidedManagementCommands(jobId, info, absoluteFolder);
  return (
    <Section title={t(`${P}.manage.title`)} note={t(`${P}.manage.note`)}>
      {commands !== null ? (
        <div className="grid gap-2">
          <h5 className="text-xs font-medium">{t(`${P}.manage.commands`)}</h5>
          <p className="text-xs text-muted-foreground">
            {info.management === "compose"
              ? t(absoluteFolder !== null ? `${P}.manage.commandsComposePath` : `${P}.manage.commandsCompose`, {
                folder, manifest: `.xirang-compose-${jobId}.json`,
              })
              : t(`${P}.manage.commandsEngine`)}
          </p>
          <ul className="grid gap-2">
            {commands.map(({ key, command }) => (
              <CommandLine key={key} label={t(`${P}.manage.command.${key}`)} command={command} />
            ))}
          </ul>
        </div>
      ) : null}
      <dl className={DL}>
        {info.management !== null ? (
          <Row label={t(`${P}.manage.method`)}>{t(`${P}.manage.methods.${info.management}`)}</Row>
        ) : null}
        {info.projectName !== null ? (
          <Row label={t(`${P}.manage.project`)} mono>{info.projectName}</Row>
        ) : null}
      </dl>
      {info.services.length > 0 ? (
        <div className="grid gap-2">
          <h5 className="text-xs font-medium">{t(`${P}.manage.services`)}</h5>
          <ul className="grid gap-2">
            {info.services.map((service) => (
              <li key={service.containerId} className="grid min-w-0 gap-1 rounded-md bg-muted/40 p-2">
                <span className="font-mono text-xs font-medium [overflow-wrap:anywhere]">{service.name}</span>
                <dl className={DL}>
                  <Row label={t(`${P}.manage.container`)} mono>
                    <span title={service.containerId} className="select-all">{service.containerId.slice(0, 12)}</span>
                  </Row>
                  {service.image !== null ? (
                    <Row label={t(`${P}.manage.image`)} mono>
                      <span className="[overflow-wrap:anywhere]">{service.image}</span>
                    </Row>
                  ) : null}
                  <Row label={t(`${P}.manage.ports`)} mono>
                    {service.ports.length === 0 ? t(`${P}.manage.none`) : (
                      <span className="grid">
                        {service.ports.map((port) => {
                          const host = port.hostIp !== null
                            ? `${port.hostIp.includes(":") ? `[${port.hostIp}]` : port.hostIp}:${port.hostPort}`
                            : String(port.hostPort);
                          const local = port.hostIp !== null && LOOPBACK.test(port.hostIp);
                          return (
                            <span key={`${host}-${port.containerPort}`}>
                              {t(local ? `${P}.manage.portLocal` : `${P}.manage.port`, { host, container: port.containerPort })}
                            </span>
                          );
                        })}
                      </span>
                    )}
                  </Row>
                  {service.ports.map((port) => {
                    const access = guidedAppAccess(service.image, port, nodeHost, ready);
                    if (access === null) return null;
                    return (
                      <Row
                        key={`access-${port.hostPort}-${port.containerPort}`}
                        label={t(`${P}.manage.open`)}
                        hint={access.kind === "link" ? t(`${P}.manage.openHint`) : undefined}
                      >
                        {access.kind === "link" ? (
                          <a
                            href={access.url}
                            target="_blank"
                            rel="noopener noreferrer"
                            className="inline-flex items-center gap-1 font-mono text-info underline underline-offset-2 [overflow-wrap:anywhere]"
                          >
                            {access.url}
                            <ExternalLink aria-hidden className="size-3.5 shrink-0" />
                          </a>
                        ) : t(`${P}.manage.access.${access.kind}`, { port: access.port })}
                      </Row>
                    );
                  })}
                  {service.restart !== null ? (
                    <Row label={t(`${P}.manage.restart`)} mono>{service.restart}</Row>
                  ) : null}
                  {service.mounts.length > 0 ? (
                    <Row label={t(`${P}.manage.mounts`)} mono>
                      <span className="grid">
                        {service.mounts.map((mount) => (
                          <span key={`${mount.source}-${mount.target}`} className="[overflow-wrap:anywhere]">
                            {t(`${P}.manage.mount`, { source: mount.source, target: mount.target })}
                          </span>
                        ))}
                      </span>
                    </Row>
                  ) : null}
                </dl>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </Section>
  );
}
