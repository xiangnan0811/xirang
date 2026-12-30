import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Edit2, Plus, Trash2 } from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Switch } from "@/components/ui/switch";
import { toast } from "@/components/ui/toast-sonner";
import { EscalationPolicyEditor } from "@/components/escalation-policy-editor";
import {
  dialogOpenerFromTarget,
  focusablePeerOf,
  restoreDialogOpenerOrFallback,
} from "@/components/ui/dialog-opener";
import type { DialogCloseAutoFocus } from "@/components/ui/form-dialog";
import { createEscalationApi, type EscalationPolicyInput } from "@/lib/api/escalation";
import { formatDateOnly } from "@/lib/date-utils";
import { getSeverityMeta } from "@/lib/status";
import { getErrorMessage } from "@/lib/utils";
import { useAuth } from "@/context/auth-context.hooks";
import { useConfirm } from "@/hooks/use-confirm";
import { useNotificationContextOwner } from "@/hooks/use-notification-context-owner";
import type { EscalationPolicy } from "@/types/domain";

const escalationApi = createEscalationApi();

function severityBadgeMeta(sev: string): { label: string; variant: "destructive" | "warning" | "neutral" } {
  if (sev === "info" || sev === "warning" || sev === "critical") {
    return getSeverityMeta(sev);
  }
  return { label: sev, variant: "neutral" };
}

export function SettingsPageEscalation() {
  const owner = useNotificationContextOwner();
  return owner.active && owner.role === "admin"
    ? <SettingsPageEscalationContent key={JSON.stringify([owner.epoch, owner.token, owner.role])} /> : null;
}

function SettingsPageEscalationContent() {
  const { t } = useTranslation();
  const { token } = useAuth();
  const { capture } = useNotificationContextOwner();
  const { confirm, dialog } = useConfirm();

  const [policies, setPolicies] = useState<EscalationPolicy[]>([]);
  const [loading, setLoading] = useState(Boolean(token));
  const [editorOpen, setEditorOpen] = useState(false);
  const editorAttemptRef = useRef(0);
  const [editorOwner, setEditorOwner] = useState<(() => boolean) | null>(null);
  const listRootRef = useRef<HTMLDivElement | null>(null);
  const newButtonRef = useRef<HTMLButtonElement | null>(null);
  const editorOpenerRef = useRef<HTMLElement | null>(null);
  const editorOnCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restoreDialogOpenerOrFallback(
      event,
      editorOpenerRef.current,
      (opener) =>
        focusablePeerOf(opener, "data-escalation-edit-id", listRootRef.current)
        ?? newButtonRef.current,
    );
  };
  const [editingPolicy, setEditingPolicy] = useState<EscalationPolicy | undefined>(undefined);
  const [deletingId, setDeletingId] = useState<number | null>(null);
  const [togglingId, setTogglingId] = useState<number | null>(null);

  useEffect(() => {
    if (!token) return;
    const controller = new AbortController();
    const owns = capture();
    escalationApi.listEscalationPolicies(token, { signal: controller.signal })
      .then((data) => {
        if (!controller.signal.aborted && owns()) setPolicies(data);
      })
      .catch((error: unknown) => {
        if (!controller.signal.aborted && owns()) toast.error(getErrorMessage(error));
      })
      .finally(() => {
        if (!controller.signal.aborted && owns()) setLoading(false);
      });
    return () => controller.abort();
  }, [token, capture]);

  const handleOpenNew = (event?: { currentTarget: EventTarget | null }) => {
    const owns = capture();
    if (!owns()) return;
    const attempt = ++editorAttemptRef.current;
    setEditorOwner(() => () => owns() && editorAttemptRef.current === attempt);
    editorOpenerRef.current = dialogOpenerFromTarget(event?.currentTarget);
    setEditingPolicy(undefined);
    setEditorOpen(true);
  };

  const handleOpenEdit = (policy: EscalationPolicy, opener?: EventTarget | null) => {
    const owns = capture();
    if (!owns()) return;
    const attempt = ++editorAttemptRef.current;
    setEditorOwner(() => () => owns() && editorAttemptRef.current === attempt);
    editorOpenerRef.current = dialogOpenerFromTarget(opener);
    setEditingPolicy(policy);
    setEditorOpen(true);
  };

  const handleSaved = (saved: EscalationPolicy) => {
    if (!editorOwner?.()) return;
    setPolicies((prev) => {
      if (!editorOwner()) return prev;
      const idx = prev.findIndex((p) => p.id === saved.id);
      if (idx >= 0) {
        const next = [...prev];
        next[idx] = saved;
        return next;
      }
      return [...prev, saved];
    });
  };

  const handleToggle = async (policy: EscalationPolicy, checked: boolean) => {
    const owns = capture();
    if (!token || !owns()) return;
    // Optimistic update
    setPolicies((prev) =>
      prev.map((p) => (p.id === policy.id ? { ...p, enabled: checked } : p))
    );
    setTogglingId(policy.id);
    try {
      const input: EscalationPolicyInput = {
        name: policy.name,
        description: policy.description,
        minSeverity: policy.minSeverity,
        enabled: checked,
        levels: policy.levels,
      };
      const updated = await escalationApi.updateEscalationPolicy(token, policy.id, input);
      if (!owns()) return;
      setPolicies((prev) =>
        prev.map((p) => (p.id === updated.id ? updated : p))
      );
    } catch (err) {
      if (!owns()) return;
      // Revert
      setPolicies((prev) =>
        prev.map((p) => (p.id === policy.id ? { ...p, enabled: !checked } : p))
      );
      toast.error(getErrorMessage(err));
    } finally {
      if (owns()) setTogglingId(null);
    }
  };

  const handleDelete = async (policy: EscalationPolicy) => {
    const owns = capture();
    if (!token || !owns()) return;
    const confirmed = await confirm({
      title: t("escalation.deleteConfirm", { name: policy.name }),
      description: t("common.irreversible"),
      tone: "destructive",
    });
    if (!confirmed || !owns()) return;
    setDeletingId(policy.id);
    try {
      await escalationApi.deleteEscalationPolicy(token, policy.id);
      if (!owns()) return;
      setPolicies((prev) => prev.filter((p) => p.id !== policy.id));
    } catch (err) {
      if (!owns()) return;
      toast.error(getErrorMessage(err));
    } finally {
      if (owns()) setDeletingId(null);
    }
  };

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
        <CardTitle className="text-base">{t("escalation.tabTitle")}</CardTitle>
        <Button ref={newButtonRef} size="sm" onClick={handleOpenNew}>
          <Plus className="mr-1 size-4" aria-hidden="true" />
          {t("escalation.newButton")}
        </Button>
      </CardHeader>

      <CardContent ref={listRootRef}>
        {loading ? (
          <p className="text-sm text-muted-foreground">{t("common.loading")}</p>
        ) : policies.length === 0 ? (
          <div className="flex flex-col items-center gap-3 py-12 text-center">
            <p className="text-sm font-medium">{t("escalation.empty.title")}</p>
            <p className="text-xs text-muted-foreground">{t("escalation.empty.hint")}</p>
            <Button size="sm" onClick={handleOpenNew}>
              <Plus className="mr-1 size-4" aria-hidden="true" />
              {t("escalation.newButton")}
            </Button>
          </div>
        ) : (
          <>
            <ul aria-label={t("escalation.tabTitle")} className="space-y-3 md:hidden">
              {policies.map((policy) => {
                const severity = severityBadgeMeta(policy.minSeverity);
                return (
                <li
                  key={policy.id}
                  className="space-y-3 rounded-lg border border-border bg-card p-3.5 text-sm"
                >
                  <div className="flex items-start justify-between gap-3">
                    <p className="min-w-0 flex-1 break-words font-medium text-foreground">
                      {policy.name}
                    </p>
                    <Switch
                      checked={policy.enabled}
                      disabled={togglingId === policy.id}
                      onCheckedChange={(checked) => void handleToggle(policy, checked)}
                      aria-label={`${t("common.enable")} ${policy.name}`}
                    />
                  </div>

                  <dl className="grid grid-cols-2 gap-x-3 gap-y-2 text-xs">
                    <div className="min-w-0">
                      <dt className="text-muted-foreground">{t("escalation.fields.minSeverity")}</dt>
                      <dd className="mt-1">
                        <Badge tone={severity.variant}>
                          {severity.label}
                        </Badge>
                      </dd>
                    </div>
                    <div className="min-w-0">
                      <dt className="text-muted-foreground">{t("escalation.fields.levels")}</dt>
                      <dd className="mt-1 font-medium tabular-nums text-foreground">
                        {policy.levels.length}
                      </dd>
                    </div>
                    <div className="col-span-2 flex items-center justify-between gap-2">
                      <dt className="text-muted-foreground">{t("common.updatedAt")}</dt>
                      <dd className="whitespace-nowrap tabular-nums text-muted-foreground">
                        {formatDateOnly(policy.updatedAt)}
                      </dd>
                    </div>
                  </dl>

                  <div className="flex items-center justify-end gap-1 border-t border-border/70 pt-2">
                    <Button
                      size="icon"
                      variant="ghost"
                      className="size-8 text-muted-foreground hover:text-foreground"
                      data-escalation-edit-id={policy.id}
                      onClick={(event) => handleOpenEdit(policy, event.currentTarget)}
                      aria-label={`${t("common.edit")} ${policy.name}`}
                    >
                      <Edit2 className="size-4" aria-hidden="true" />
                    </Button>
                    <Button
                      size="icon"
                      variant="ghost"
                      className="size-8 text-destructive/80 hover:text-destructive"
                      onClick={() => void handleDelete(policy)}
                      disabled={deletingId === policy.id}
                      aria-label={`${t("common.delete")} ${policy.name}`}
                    >
                      <Trash2 className="size-4" aria-hidden="true" />
                    </Button>
                  </div>
                </li>
                );
              })}
            </ul>

            <div
              role="region"
              aria-label={t("escalation.tabTitle")}
              // Keyboard focus enables native horizontal scrolling, as on the audit tables.
              // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex
              tabIndex={0}
              className="hidden overflow-x-auto rounded-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring md:block"
            >
              <table className="w-full min-w-[680px] text-sm">
                <thead>
                  <tr className="border-b border-border bg-muted/35 text-mini uppercase tracking-wide text-muted-foreground">
                    <th scope="col" className="min-w-[12rem] px-3 py-2.5 text-left font-medium">
                      {t("escalation.fields.name")}
                    </th>
                    <th scope="col" className="whitespace-nowrap px-3 py-2.5 text-left font-medium">
                      {t("escalation.fields.minSeverity")}
                    </th>
                    <th scope="col" className="whitespace-nowrap px-3 py-2.5 text-right font-medium">
                      {t("escalation.fields.levels")}
                    </th>
                    <th scope="col" className="whitespace-nowrap px-3 py-2.5 text-center font-medium">
                      {t("escalation.fields.enabled")}
                    </th>
                    <th scope="col" className="whitespace-nowrap px-3 py-2.5 text-left font-medium">
                      {t("common.updatedAt")}
                    </th>
                    <th scope="col" className="whitespace-nowrap px-3 py-2.5 text-right font-medium">
                      {t("common.actions")}
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {policies.map((policy) => {
                    const severity = severityBadgeMeta(policy.minSeverity);
                    return (
                    <tr
                      key={policy.id}
                      className="border-b border-border transition-colors hover:bg-muted/30 last:border-0"
                    >
                      <td className="min-w-[12rem] px-3 py-2.5 text-left font-medium text-foreground">
                        {policy.name}
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5 text-left">
                        <Badge tone={severity.variant}>
                          {severity.label}
                        </Badge>
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5 text-right tabular-nums text-muted-foreground">
                        {policy.levels.length}
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5 text-center">
                        <Switch
                          checked={policy.enabled}
                          disabled={togglingId === policy.id}
                          onCheckedChange={(checked) => void handleToggle(policy, checked)}
                          aria-label={`${t("common.enable")} ${policy.name}`}
                        />
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5 text-left tabular-nums text-muted-foreground">
                        {formatDateOnly(policy.updatedAt)}
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5 text-right">
                        <div className="inline-flex items-center justify-end gap-1">
                          <Button
                            size="icon"
                            variant="ghost"
                            className="size-8 text-muted-foreground hover:text-foreground"
                            data-escalation-edit-id={policy.id}
                            onClick={(event) => handleOpenEdit(policy, event.currentTarget)}
                            aria-label={`${t("common.edit")} ${policy.name}`}
                          >
                            <Edit2 className="size-4" aria-hidden="true" />
                          </Button>
                          <Button
                            size="icon"
                            variant="ghost"
                            className="size-8 text-destructive/80 hover:text-destructive"
                            onClick={() => void handleDelete(policy)}
                            disabled={deletingId === policy.id}
                            aria-label={`${t("common.delete")} ${policy.name}`}
                          >
                            <Trash2 className="size-4" aria-hidden="true" />
                          </Button>
                        </div>
                      </td>
                    </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </>
        )}
      </CardContent>

      <EscalationPolicyEditor
        open={editorOpen}
        onOpenChange={(open) => {
          if (!open) editorAttemptRef.current += 1;
          setEditorOpen(open);
        }}
        onCloseAutoFocus={editorOnCloseAutoFocus}
        policy={editingPolicy}
        onSaved={handleSaved}
      />
      {dialog}
    </Card>
  );
}
