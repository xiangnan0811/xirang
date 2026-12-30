import { Link, useSearchParams } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { InlineAlert } from "@/components/ui/inline-alert";
import { accessId, keyAccessLink } from "@/lib/access-links";
import type { NodesPageState } from "./nodes-page.state";

export function NodeRecovery({ state }: { state: NodesPageState }) {
  const { t } = useTranslation();
  const [params, setParams] = useSearchParams();
  const target = accessId(params, "nodeId");
  const { probeFeedback, nodes, pendingTests, isAdmin, canOperateNodes } = state;
  const requested = params.has("nodeId");
  if (!requested && !probeFeedback.size) return null;
  const nodeId = requested ? target : Array.from(probeFeedback.keys()).pop();
  if (!nodeId) return (
    <InlineAlert tone="warning">
      {t("accessRecovery.invalidNode")} <Button size="sm" variant="outline" onClick={() => {
        const next = new URLSearchParams(params);
        next.delete("nodeId");
        setParams(next, { replace: true });
      }}>{t("accessRecovery.clearNode")}</Button>
    </InlineAlert>
  );
  if (state.loading || state.nodesError) return null;
  const node = nodes.find((item) => item.id === nodeId);
  if (!node) return requested ? <p role="status">{t("accessRecovery.missingNode", { id: nodeId })}</p> : null;
  const keyLink = node.authType === "key" && node.keyId && keyAccessLink(node.keyId, node.id, accessId(params, "returnTask"));
  const feedback = probeFeedback.get(nodeId);
  const test = node.connectionTest;
  return (
    <section className="space-y-2 rounded-lg border bg-card p-4 text-sm" aria-labelledby="node-recovery-heading">
      <h2 className="font-medium [overflow-wrap:anywhere]" id="node-recovery-heading">
        {t("accessRecovery.node", { name: node.name, id: node.id })}
      </h2>
      <p role="status">
        {pendingTests.has(nodeId) ? t("nodeEditor.testingConnection")
          : feedback === "unknown" ? t("accessRecovery.unknownTest")
          : feedback === "stale" ? t("accessRecovery.retest")
          : test?.current ? t(test.status === "online" ? "accessRecovery.passed" : "accessRecovery.failed")
          : t("accessRecovery.retest")}
      </p>
      <p className="text-muted-foreground">{t("accessRecovery.external")}</p>
      {!isAdmin && <p>{t(canOperateNodes ? "accessRecovery.operator" : "accessRecovery.viewer")}</p>}
      {(canOperateNodes || isAdmin || keyLink) && <div className="flex flex-wrap items-center gap-2">
        {canOperateNodes && <Button type="button" size="sm" disabled={pendingTests.has(node.id)} onClick={() => void state.onTestNode(node)}>
          {t("accessRecovery.test")}
        </Button>}
        {canOperateNodes && <Button type="button" variant="outline" size="sm" disabled={state.doctorNodeId === node.id} onClick={() => state.openDoctor(node)}>
          {t("nodes.doctor")}
        </Button>}
        {isAdmin && <Button type="button" variant="outline" size="sm" onClick={(event) => state.openEditDialog(node, event.currentTarget)}>
          {t("accessRecovery.edit")}
        </Button>}
        {keyLink && <Link className="text-primary underline underline-offset-4" to={keyLink}>{t("accessRecovery.key")}</Link>}
      </div>}
    </section>
  );
}
