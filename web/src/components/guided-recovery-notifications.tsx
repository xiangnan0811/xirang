import { useId, useState } from "react";
import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router-dom";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useGuidedNoticeText, type GuidedRecoveryNotificationsState } from "@/hooks/use-guided-recovery-notifications";
import { guidedRecoveryNotificationHref } from "@/lib/api/guided-recovery-notifications-api";

type CardProps = { state: GuidedRecoveryNotificationsState };

/** Notification-center list of the current admin's unread guided restore results. */
export function GuidedRecoveryNotificationsCard({ state }: CardProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const noticeText = useGuidedNoticeText();
  const titleId = useId();
  const [pending, setPending] = useState<string | null>(null);
  const [failed, setFailed] = useState<string | null>(null);
  const { status, items, markRead } = state;

  const handleMarkRead = async (jobId: string) => {
    setPending(jobId);
    setFailed(null);
    const recorded = await markRead(jobId);
    setPending(null);
    if (!recorded) setFailed(jobId);
  };

  return (
    <Card role="region" className="rounded-lg border border-border bg-card" aria-labelledby={titleId}>
      <CardHeader>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <CardTitle id={titleId} className="text-base">
            {t("guidedNotifications.title")}
          </CardTitle>
          {status === "success" && items.length > 0 ? (
            <Badge tone="info">{t("guidedNotifications.unreadMeta", { count: items.length })}</Badge>
          ) : null}
        </div>
      </CardHeader>
      <CardContent>
        {status === "loading" ? (
          <p className="text-sm text-muted-foreground">{t("common.loading")}</p>
        ) : status === "error" ? (
          <div className="flex flex-col items-start gap-2">
            <InlineAlert tone="warning">{t("guidedNotifications.loadFailed")}</InlineAlert>
            <Button type="button" size="sm" variant="outline" aria-label={t("guidedNotifications.retry")} onClick={state.reload}>
              {t("common.retry")}
            </Button>
          </div>
        ) : items.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t("guidedNotifications.empty")}</p>
        ) : (
          <ul className="divide-y divide-border">
            {items.map((item) => {
              const text = noticeText(item);
              return (
                <li key={item.jobId} className="flex flex-col gap-2 py-3 first:pt-0 last:pb-0 sm:flex-row sm:items-center sm:justify-between">
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge tone={text.tone}>{text.outcome}</Badge>
                      <span className="font-mono text-xs text-muted-foreground">{text.job}</span>
                    </div>
                    <time className="block text-xs text-muted-foreground" dateTime={new Date(item.createdAt).toISOString()}>
                      {text.time}
                    </time>
                    {failed === item.jobId ? (
                      <p role="alert" className="text-xs text-destructive">{t("guidedNotifications.markReadFailed")}</p>
                    ) : null}
                  </div>
                  <div className="flex shrink-0 gap-2">
                    <Button
                      type="button"
                      size="sm"
                      className="flex-1 sm:flex-none"
                      aria-label={t("guidedNotifications.openLabel", text)}
                      onClick={() => {
                        void markRead(item.jobId);
                        void navigate(guidedRecoveryNotificationHref(item));
                      }}
                    >
                      {t("guidedNotifications.open")}
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="flex-1 sm:flex-none"
                      disabled={pending === item.jobId}
                      aria-label={t("guidedNotifications.markReadLabel", text)}
                      onClick={() => { void handleMarkRead(item.jobId); }}
                    >
                      {t("guidedNotifications.markRead")}
                    </Button>
                  </div>
                </li>
              );
            })}
          </ul>
        )}
      </CardContent>
    </Card>
  );
}
