import { Link, useSearchParams } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { accessId, nodeAccessLink } from "@/lib/access-links";

export function AccessReturn() {
  const { t } = useTranslation();
  const [params] = useSearchParams();
  const task = accessId(params, "returnTask");
  const node = accessId(params, "returnNode");
  if (!task && !node) return null;
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2 text-sm">
      {node && <Link className="text-primary underline underline-offset-4" to={nodeAccessLink(node, task)}>
        {t("accessRecovery.returnNode", { id: node })}
      </Link>}
      {task && <Link className="text-primary underline underline-offset-4" to={`/app/tasks?taskIds=${task}`}>
        {t("accessRecovery.returnTask", { id: task })}
      </Link>}
      <span className="text-muted-foreground">{t("accessRecovery.noRun")}</span>
    </div>
  );
}
