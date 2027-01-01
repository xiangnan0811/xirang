import { ChevronRight, Copy, ExternalLink, Loader2, RefreshCw } from "lucide-react";
import { Fragment, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { toast } from "@/components/ui/toast-sonner";
import type {
  GuidedCheckResult,
  GuidedDeliveryProgress,
  GuidedManagementInfo,
  GuidedOperation,
  GuidedProgressStage,
  GuidedStageEvent,
} from "@/lib/api/guided-recovery-api";
import { cn, formatBytes, getLocale } from "@/lib/utils";

import {
  formatGuidedInstant,
  guidedAppAccess,
  guidedDurationParts,
  guidedManagementCommands,
  guidedSplitManagementCommands,
  type GuidedEvidenceItem,
  type GuidedEvidenceStatus,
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

/** Secondary detail, closed by default so the first screen keeps only status, progress and actions. */
function Disclosure({ title, children }: { title: string; children: ReactNode }) {
  return (
    <details className="group min-w-0 rounded-lg border border-border">
      <summary
        className={cn(
          "flex min-h-11 cursor-pointer list-none items-center gap-2 rounded-lg px-3 text-xs font-semibold lg:min-h-8",
          "hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring [&::-webkit-details-marker]:hidden",
        )}
      >
        <ChevronRight aria-hidden className="size-4 shrink-0 text-muted-foreground group-open:rotate-90 !transition-none" />
        {title}
      </summary>
      <div className="grid min-w-0 gap-3 px-3 pb-3">{children}</div>
    </details>
  );
}

/** Label/value list layout shared by the facts and the detail sections. */
export const GUIDED_DL = "grid min-w-0 gap-x-4 gap-y-1 text-xs sm:grid-cols-[auto_minmax(0,1fr)] sm:gap-y-1.5";

const GUIDED_EVIDENCE_TONE: Record<GuidedEvidenceStatus, "info" | "success" | "warning" | "destructive" | "neutral"> = {
  delivered: "success",
  imported: "success",
  started: "success",
  ready: "success",
  pending: "info",
  failed: "destructive",
  unknown: "warning",
  not_ready: "warning",
  unverified: "warning",
  not_requested: "neutral",
  not_started: "neutral",
  canceled: "neutral",
  not_reported: "neutral",
};

export function GuidedEvidenceBadge({ status }: { status: GuidedEvidenceStatus }) {
  const { t } = useTranslation();
  return <Badge tone={GUIDED_EVIDENCE_TONE[status]}>{t(`${P}.evidence.status.${status}`)}</Badge>;
}

/** Five independent proof rows; never collapses file delivery, database, startup, readiness and business verification. */
export function GuidedEvidenceSection({ items }: { items: readonly GuidedEvidenceItem[] }) {
  const { t } = useTranslation();
  return (
    <div data-testid="guided-evidence" className="grid min-w-0 gap-2 rounded-lg border border-border p-3">
      <h4 className="text-xs font-semibold">{t(`${P}.evidence.title`)}</h4>
      <dl className={GUIDED_DL}>
        {items.map(({ key, status }) => (
          <Fragment key={key}>
            <dt className="text-muted-foreground sm:self-center">{t(`${P}.evidence.${key}`)}</dt>
            <dd className="min-w-0">
              <GuidedEvidenceBadge status={status} />
            </dd>
          </Fragment>
        ))}
      </dl>
    </div>
  );
}

function Row({ label, hint, children, mono = false }: {
  label: string; hint?: string; children: ReactNode; mono?: boolean;
}) {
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

/** Elapsed time while running; the total to the recorded finish (or a lower bound) once stopped. */
export function GuidedElapsedRow({ timing }: { timing: GuidedTiming }) {
  const { t } = useTranslation();
  if (timing.elapsedMs === null) return null;
  return (
    <Row label={t(timing.elapsedKind === "running" ? `${P}.timing.elapsed` : `${P}.timing.total`)} mono>
      {timing.elapsedKind === "observed"
        ? t(`${P}.timing.observed`, { duration: formatGuidedDuration(t, timing.elapsedMs) })
        : formatGuidedDuration(t, timing.elapsedMs)}
    </Row>
  );
}

export interface GuidedDetailsProps {
  timing: GuidedTiming;
  progress: GuidedDeliveryProgress | null;
  finishedAt: number | null;
  /** While running, the stage in progress with its entry time; once stopped, only a stopping stage worth showing. */
  stage: GuidedProgressStage | null;
  stageSince: number | null;
  /** The reported operation, already checked against the stage. */
  operation: GuidedOperation | null;
  /** A fresh read of a running job: the values describe now rather than the last observation. */
  current: boolean;
  /** Browser time of the last successful read. */
  observedAt: number | null;
  /** Best estimate of the server's current time. */
  now: number;
  terminal: boolean;
  log: GuidedActivityLogProps;
}

/**
 * Diagnostics and the execution record, closed by default. Heartbeat (alive), data progress (moved) and stage
 * entry (where) stay separate clocks; missing ones are said to be unreported, never guessed. Cumulative
 * verification reads are not shown: they exceed the item size and are not progress.
 */
export function GuidedDetails({
  timing, progress, finishedAt, stage, stageSince, operation, current, observedAt, now, terminal, log,
}: GuidedDetailsProps) {
  const { t } = useTranslation();
  const at = (epoch: number) => formatGuidedInstant(epoch, now);
  // While running, the age of a liveness or progress clock is the useful part.
  const aged = (epoch: number) => (terminal
    ? at(epoch)
    : t(`${P}.timing.ago`, { time: at(epoch), ago: formatGuidedDuration(t, Math.max(0, now - epoch)) }));
  const deadlineAt = progress?.deadlineAt ?? null;
  const number = new Intl.NumberFormat(getLocale());

  return (
    <Disclosure title={t(`${P}.details.title`)}>
      <dl className={GUIDED_DL}>
        {stage !== null && terminal ? (
          <Row label={t(`${P}.timing.stopped`)}>{t(`${P}.live.stages.${stage}`)}</Row>
        ) : stage !== null ? (
          <Row label={t(`${P}.timing.stageSince`)}>
            {stageSince !== null
              ? t(`${P}.timing.stageSinceValue`, { stage: t(`${P}.live.stages.${stage}`), time: at(stageSince) })
              : t(`${P}.live.stages.${stage}`)}
          </Row>
        ) : null}
        {operation !== null ? (
          <Row label={t(current ? `${P}.live.operation` : `${P}.live.lastOperation`)}>
            {t(`${P}.live.operations.${operation}`)}
          </Row>
        ) : null}
        {progress?.bytesPerSecond != null && progress.stage === "uploading" ? (
          <Row label={t(current ? `${P}.live.rate` : `${P}.live.lastRate`)} mono>
            {t(`${P}.live.rateValue`, { rate: formatBytes(progress.bytesPerSecond) })}
          </Row>
        ) : null}
        {progress?.checks != null && (progress.stage === "checking" || stage === "checking") ? (
          <Row label={t(`${P}.live.checks`)} mono>{number.format(progress.checks)}</Row>
        ) : null}
        {progress?.sshConnectMs != null ? (
          <Row label={t(`${P}.live.ssh`)} mono>
            {t(`${P}.live.sshValue`, { ms: number.format(progress.sshConnectMs) })}
          </Row>
        ) : null}
        {progress !== null ? (
          <>
            <Row label={t(`${P}.timing.heartbeat`)}>
              {progress.heartbeatAt !== null ? aged(progress.heartbeatAt) : t(`${P}.timing.notReported`)}
            </Row>
            <Row label={t(`${P}.timing.dataProgress`)}>{aged(progress.updatedAt)}</Row>
          </>
        ) : null}
        <Row label={t(`${P}.timing.accepted`)} mono>{at(timing.acceptedAt)}</Row>
        {terminal ? (
          <Row label={t(`${P}.timing.finished`)} mono={finishedAt !== null}>
            {finishedAt !== null ? at(finishedAt) : t(`${P}.timing.finishedUnknown`)}
          </Row>
        ) : null}
        {/* Once stopped, the limit matters only when the job ran past it. */}
        {deadlineAt !== null && (!terminal || timing.overrunMs !== null) ? (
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
        {observedAt !== null ? (
          <Row label={t(`${P}.timing.refreshed`)} mono>{formatGuidedInstant(observedAt, observedAt)}</Row>
        ) : null}
      </dl>
      <GuidedActivityLog {...log} />
    </Disclosure>
  );
}

export interface GuidedActivityLogProps {
  acceptedAt: number;
  events: readonly GuidedStageEvent[];
  /** Present only once the server recorded the finish; `outcome` is the original result, never a later check. */
  finished: { at: number; outcome: string } | null;
  /** The latest readiness check, listed at its own time after the original finish. */
  check: GuidedCheckResult | null;
  now: number;
}

/** What the server recorded, oldest first. Nothing is filled in for an older restore without stage events. */
function GuidedActivityLog({ acceptedAt, events, finished, check, now }: GuidedActivityLogProps) {
  const { t } = useTranslation();
  const entries = [
    { at: acceptedAt, label: t(`${P}.log.accepted`) },
    ...events.map((event) => ({ at: event.at, label: t(`${P}.live.stages.${event.stage}`) })),
    ...(finished !== null ? [{ at: finished.at, label: t(`${P}.log.finished`, { outcome: finished.outcome }) }] : []),
    ...(check !== null
      ? [{ at: check.checkedAt, label: t(`${P}.log.recheck`, { status: t(`${P}.recheck.status.${check.status}`) }) }]
      : []),
  ];
  return (
    <div className="grid gap-1">
      <h4 className="text-xs font-semibold">{t(`${P}.log.title`)}</h4>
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
    </div>
  );
}

export interface GuidedRecheckProps {
  /** Offered only for a finished restore with delivered files and an exact start receipt. */
  available: boolean;
  /** The newest readiness check known to this page. */
  latest: GuidedCheckResult | null;
  recheck: GuidedRecheckState;
  onRecheck: () => void;
  now: number;
}

export function GuidedRecheck({ available, latest, recheck, onRecheck, now }: GuidedRecheckProps) {
  const { t } = useTranslation();
  const sending = recheck.status === "sending";
  return (
    <div className="grid min-w-0 gap-2">
      {latest !== null ? (
        <p role={recheck.status === "done" ? "status" : undefined} className="text-sm">
          {t(`${P}.recheck.last`, {
            status: t(`${P}.recheck.status.${latest.status}`), time: formatGuidedInstant(latest.checkedAt, now),
          })}
        </p>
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
    </div>
  );
}

export interface GuidedAccessRowsProps {
  info: GuidedManagementInfo;
  /** The node's registered address, validated before any link is built from it; null when not read. */
  nodeHost: string | null;
  /** The app is confirmed ready now. */
  ready: boolean;
}

/** One description-list row per known web port of the started app: a link only once it is confirmed ready. */
export function GuidedAccessRows({ info, nodeHost, ready }: GuidedAccessRowsProps) {
  const { t } = useTranslation();
  return info.services.flatMap((service) => service.ports.flatMap((port) => {
    const access = guidedAppAccess(service.image, port, nodeHost, ready);
    if (access === null) return [];
    return [(
      <Row key={`${service.containerId}-${port.hostPort}-${port.containerPort}`} label={t(`${P}.manage.open`)}>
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
    )];
  }));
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

export interface GuidedManagementSplitOptions {
  appNodeLabel: string;
  databaseNodeLabel: string;
  appPublished: boolean;
  appStartConfirmed: boolean;
}

export interface GuidedManagementSectionProps {
  jobId: string;
  info: GuidedManagementInfo | null;
  /** Confirmed imported PostgreSQL container IDs; switches management commands strictly to container IDs. */
  databaseContainerIds?: readonly string[];
  /** Where the files were delivered, as shown above. */
  folder: string;
  /** The delivered folder's absolute path when the restore was planned by path. */
  absoluteFolder: string | null;
  /** When set, keeps X service commands and Y database container-ID commands in separate node groups. */
  split?: GuidedManagementSplitOptions;
}

function ServiceList({ services }: { services: GuidedManagementInfo["services"] }) {
  const { t } = useTranslation();
  return (
    <div className="grid gap-2">
      <h5 className="text-xs font-medium">{t(`${P}.manage.services`)}</h5>
      <ul className="grid gap-2">
        {services.map((service) => (
          <li key={service.containerId} className="grid min-w-0 gap-1 rounded-md bg-muted/40 p-2">
            <span className="font-mono text-xs font-medium [overflow-wrap:anywhere]">{service.name}</span>
            <dl className={GUIDED_DL}>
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
  );
}

/** Management detail recorded by the start, with copyable commands, closed by default; nothing here acts on the target. */
export function GuidedManagementSection({
  jobId,
  info,
  databaseContainerIds = [],
  folder,
  absoluteFolder,
  split,
}: GuidedManagementSectionProps) {
  const { t } = useTranslation();
  const hasDatabaseContainers = databaseContainerIds.length > 0;
  if (split !== undefined) {
    const splitCommands = guidedSplitManagementCommands(
      jobId, info, absoluteFolder, databaseContainerIds, split.appStartConfirmed,
    );
    const dbSet = new Set(databaseContainerIds);
    const appServices = info?.services.filter((service) => !dbSet.has(service.containerId)) ?? [];
    const showApp = split.appPublished && info !== null && splitCommands.app !== null;
    if (!showApp && !hasDatabaseContainers) return null;
    const appHint = info?.management === "compose"
      ? t(absoluteFolder !== null ? `${P}.manage.splitAppHintCompose` : `${P}.manage.splitAppHintComposeRel`, {
        node: split.appNodeLabel, folder, manifest: `.xirang-compose-${jobId}.json`,
      })
      : t(`${P}.manage.splitAppHintEngine`, { node: split.appNodeLabel });
    return (
      <Disclosure title={t(`${P}.manage.title`)}>
        {showApp ? (
          <section data-testid="guided-manage-app" className="grid min-w-0 gap-2 rounded-md border border-border p-2.5">
            <h5 className="text-xs font-semibold [overflow-wrap:anywhere]">
              {t(`${P}.split.appCardTitle`, { node: split.appNodeLabel })}
            </h5>
            {splitCommands.app !== null ? (
              <div className="grid gap-2">
                <p className="text-xs text-muted-foreground">{appHint}</p>
                <ul className="grid gap-2">
                  {splitCommands.app.map(({ key, command }) => (
                    <CommandLine key={key} label={t(`${P}.manage.command.${key}`)} command={command} />
                  ))}
                </ul>
              </div>
            ) : null}
            <dl className={GUIDED_DL}>
              {info.management !== null ? (
                <Row label={t(`${P}.manage.method`)}>{t(`${P}.manage.methods.${info.management}`)}</Row>
              ) : null}
              {info.projectName !== null ? (
                <Row label={t(`${P}.manage.project`)} mono>{info.projectName}</Row>
              ) : null}
            </dl>
            {appServices.length > 0 ? <ServiceList services={appServices} /> : null}
          </section>
        ) : null}
        {hasDatabaseContainers ? (
          <section data-testid="guided-manage-database" className="grid min-w-0 gap-2 rounded-md border border-border p-2.5">
            <h5 className="text-xs font-semibold [overflow-wrap:anywhere]">
              {t(`${P}.split.databaseCardTitle`, { node: split.databaseNodeLabel })}
            </h5>
            {splitCommands.database !== null ? (
              <div className="grid gap-2">
                <p className="text-xs text-muted-foreground">
                  {t(`${P}.manage.splitDatabaseHint`, { node: split.databaseNodeLabel })}
                </p>
                <ul className="grid gap-2">
                  {splitCommands.database.map(({ key, command }) => (
                    <CommandLine key={key} label={t(`${P}.manage.command.${key}`)} command={command} />
                  ))}
                </ul>
              </div>
            ) : null}
            <dl className={GUIDED_DL}>
              <Row label={t(`${P}.manage.databaseContainers`)} mono>
                <span className="grid">
                  {databaseContainerIds.map((id) => (
                    <span key={id} title={id} className="select-all">{id.slice(0, 12)}</span>
                  ))}
                </span>
              </Row>
            </dl>
          </section>
        ) : null}
      </Disclosure>
    );
  }
  const commands = guidedManagementCommands(jobId, info, absoluteFolder, databaseContainerIds);
  const managementHint = hasDatabaseContainers
    ? t(`${P}.manage.commandsDatabaseContainers`)
    : info?.management === "compose"
      ? t(absoluteFolder !== null ? `${P}.manage.commandsComposePath` : `${P}.manage.commandsCompose`, {
        folder, manifest: `.xirang-compose-${jobId}.json`,
      })
      : t(`${P}.manage.commandsEngine`);
  return (
    <Disclosure title={t(`${P}.manage.title`)}>
      {commands !== null ? (
        <div className="grid gap-2">
          <p className="text-xs text-muted-foreground">{managementHint}</p>
          <ul className="grid gap-2">
            {commands.map(({ key, command }) => (
              <CommandLine key={key} label={t(`${P}.manage.command.${key}`)} command={command} />
            ))}
          </ul>
        </div>
      ) : null}
      {info !== null || hasDatabaseContainers ? (
        <dl className={GUIDED_DL}>
          {info?.management !== null && info?.management !== undefined ? (
            <Row label={t(`${P}.manage.method`)}>{t(`${P}.manage.methods.${info.management}`)}</Row>
          ) : null}
          {info?.projectName !== null && info?.projectName !== undefined ? (
            <Row label={t(`${P}.manage.project`)} mono>{info.projectName}</Row>
          ) : null}
          {hasDatabaseContainers ? (
            <Row label={t(`${P}.manage.databaseContainers`)} mono>
              <span className="grid">
                {databaseContainerIds.map((id) => (
                  <span key={id} title={id} className="select-all">{id.slice(0, 12)}</span>
                ))}
              </span>
            </Row>
          ) : null}
        </dl>
      ) : null}
      {info !== null && info.services.length > 0 ? <ServiceList services={info.services} /> : null}
    </Disclosure>
  );
}
