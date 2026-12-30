import { useEffect, useMemo, useState } from "react";
import { useIntegrationsContext } from "@/context/integrations-context.hooks";
import { useSharedContext } from "@/context/shared-context.hooks";
import { useNotificationContextOwner } from "@/hooks/use-notification-context-owner";
import type { IntegrationChannel } from "@/types/domain";

export type ChannelInventory = {
  status: "loading" | "success" | "error";
  /** Empty unless status is "success". */
  integrations: IntegrationChannel[];
  retry: () => void;
};

/** The channel collection lives above route changes. Only expose it after
 * this view's read succeeds, even when a previous view had populated it. */
export function useChannelInventory(): ChannelInventory {
  const { integrations, refreshIntegrations } = useIntegrationsContext();
  const { refreshVersion } = useSharedContext();
  const { active, epoch, role, token, capture } = useNotificationContextOwner();
  const [attempt, setAttempt] = useState(0);
  const key = useMemo(() => ({ active, epoch, role, token, attempt, refreshVersion }),
    [active, epoch, role, token, attempt, refreshVersion]);
  const [result, setResult] = useState<{ key: typeof key; status: "success" | "error" } | null>(null);

  useEffect(() => {
    if (!key.active) return;
    const owns = capture();
    let current = true;
    void refreshIntegrations().then(
      () => { if (current && owns()) setResult({ key, status: "success" }); },
      () => { if (current && owns()) setResult({ key, status: "error" }); },
    );
    return () => { current = false; };
  }, [capture, key, refreshIntegrations]);

  const status = result?.key === key ? result.status : "loading";
  return {
    status,
    integrations: status === "success" ? integrations : [],
    retry: () => setAttempt(value => value + 1),
  };
}
