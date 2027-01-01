import { useEffect, useId, useMemo, useRef, useState } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";

import type { GuidedApplicationPort } from "@/lib/api/guided-launch-preview-api";

export interface ApplicationPortGroup {
  label: string;
  ports: readonly GuidedApplicationPort[];
}

export interface ApplicationPortListProps {
  groups: readonly ApplicationPortGroup[];
  id: string;
  batch?: boolean;
}

type HostScope = "wildcard" | "loopback" | "explicit";

function classifyPortHost(hostIp: string): HostScope {
  if (hostIp === "" || hostIp === "0.0.0.0") return "wildcard";
  if (hostIp.startsWith("127.")) return "loopback";
  if (hostIp.includes(":")) {
    let hostname: string;
    try {
      hostname = new URL(`http://[${hostIp}]/`).hostname;
    } catch {
      return "explicit";
    }
    if (hostname === "[::]") return "wildcard";
    if (hostname === "[::1]") return "loopback";
  }
  return "explicit";
}

function formatPortMapping(port: GuidedApplicationPort, t: TFunction): string {
  const scope = classifyPortHost(port.hostIp);
  const displayIp = port.hostIp === "" ? "" : port.hostIp.includes(":") ? `[${port.hostIp}]` : port.hostIp;
  const mapping = `${displayIp}:${port.hostPort} → ${port.containerPort}/${port.protocol.toUpperCase()}`;
  if (scope === "wildcard") {
    const label = t("backupAssets.guided.split.ports.allInterfaces");
    return displayIp === "" ? `${label}${mapping}` : `${label} ${mapping}`;
  }
  if (scope === "loopback") {
    return `${t("backupAssets.guided.split.ports.loopbackOnly")} ${mapping}`;
  }
  return mapping;
}

function groupPortsByService(ports: readonly GuidedApplicationPort[]): Array<{ service: string; ports: GuidedApplicationPort[] }> {
  const byService = new Map<string, GuidedApplicationPort[]>();
  for (const port of ports) {
    const existing = byService.get(port.service);
    if (existing) existing.push(port);
    else byService.set(port.service, [port]);
  }
  return Array.from(byService, ([service, servicePorts]) => ({ service, ports: servicePorts }));
}

/**
 * Read-only summary of published application ports that will be exposed on X for a split restore.
 * `id` wraps only the total-count heading and optional wildcard explanation so a confirm button's
 * `aria-describedby` announces the summary without reading the whole mapping list.
 */
export function ApplicationPortList({ groups, id, batch = false }: ApplicationPortListProps) {
  const { t } = useTranslation();
  const headingId = useId();
  const scrollRef = useRef<HTMLDivElement>(null);
  const [scrollable, setScrollable] = useState(false);

  const visibleGroups = useMemo(
    () => groups
      .filter((group) => group.ports.length > 0)
      .map((group) => ({
        label: group.label,
        services: groupPortsByService(group.ports),
      })),
    [groups],
  );

  const totalPorts = useMemo(
    () => groups.reduce((sum, group) => sum + group.ports.length, 0),
    [groups],
  );

  const hasWildcard = useMemo(
    () => groups.some((group) => group.ports.some((port) => classifyPortHost(port.hostIp) === "wildcard")),
    [groups],
  );

  useEffect(() => {
    if (batch || totalPorts === 0) return;
    const element = scrollRef.current;
    if (!element) return;
    const measure = () => setScrollable(element.scrollHeight > element.clientHeight + 1);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [batch, totalPorts, visibleGroups]);

  if (totalPorts === 0) return null;

  const listBody = (
    <div className="grid min-w-0 gap-3">
      {visibleGroups.map((group, groupIndex) => (
        <div key={`${group.label}-${groupIndex}`} className="grid min-w-0 gap-1.5">
          {batch ? (
            <h5 className="min-w-0 break-words text-xs font-medium text-foreground">
              {group.label}
            </h5>
          ) : null}
          <ul className={batch ? "grid min-w-0 gap-1.5 pl-3" : "grid min-w-0 gap-1.5"}>
            {group.services.map(({ service, ports }) => (
              <li
                key={service}
                className="application-port-row grid min-w-0 gap-0.5 sm:gap-2"
              >
                <span className="min-w-0 break-all font-mono text-xs font-medium text-foreground">
                  {service}
                  <span className="block break-normal font-sans font-normal text-muted-foreground">{t("backupAssets.guided.split.ports.bridge")}</span>
                </span>
                <div className="grid min-w-0 gap-0.5">
                  {ports.map((port, portIndex) => (
                    <span
                      key={`${port.hostIp}:${port.hostPort}:${port.containerPort}:${port.protocol}:${portIndex}`}
                      className="min-w-0 [overflow-wrap:anywhere] font-mono text-xs text-muted-foreground"
                    >
                      {formatPortMapping(port, t)}
                    </span>
                  ))}
                </div>
              </li>
            ))}
          </ul>
        </div>
      ))}
    </div>
  );

  return (
    <div className="grid min-w-0 gap-2 text-left">
      <div id={id} className="grid min-w-0 gap-0.5">
        <h4 id={headingId} className="text-xs font-semibold text-foreground">
          {batch
            ? t("backupAssets.guided.split.ports.batchTitle")
            : t("backupAssets.guided.split.ports.singleTitle", {
                node: visibleGroups[0]!.label,
                count: totalPorts,
              })}
        </h4>
        {hasWildcard ? (
          <p className="text-xs text-muted-foreground">
            {t("backupAssets.guided.split.ports.allInterfacesNote")}
          </p>
        ) : null}
      </div>
      {batch ? (
        listBody
      ) : (
        <div
          ref={scrollRef}
          role={scrollable ? "region" : undefined}
          aria-labelledby={scrollable ? headingId : undefined}
          // Match the recovery table: keyboard users need focus to scroll an overflowing region.
          // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
          tabIndex={scrollable ? 0 : undefined}
          className="max-h-[30dvh] min-w-0 overflow-y-auto rounded-md border border-border/70 bg-background/60 p-2 outline-none focus-visible:ring-[3px] focus-visible:ring-ring/35"
        >
          {listBody}
        </div>
      )}
    </div>
  );
}
