import { useCallback } from "react";
import { Bell } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router-dom";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { useAlertBell } from "@/hooks/use-alert-bell";
import { useGuidedNoticeText, useGuidedRecoveryNotifications } from "@/hooks/use-guided-recovery-notifications";
import { useAuth } from "@/context/auth-context.hooks";
import { guidedRecoveryNotificationHref } from "@/lib/api/guided-recovery-notifications-api";
import { getSeverityMeta } from "@/lib/status";
import { formatRelativeTime } from "@/lib/date-utils";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";

type NotificationBellProps = {
  token: string | null;
};

export function NotificationBell({ token }: NotificationBellProps) {
  const { t, i18n } = useTranslation();
  const locale = (i18n.language.startsWith("zh") ? "zh" : "en") as "zh" | "en";
  const navigate = useNavigate();
  const { unreadCount, countLoading, countError, recentAlerts, recentError, loading, fetchRecent, refresh } = useAlertBell(token);
  const { role } = useAuth();
  const recovery = useGuidedRecoveryNotifications(token, role);
  const reloadRecovery = recovery.reload;
  const noticeText = useGuidedNoticeText();

  const handleOpenChange = useCallback(
    (open: boolean) => {
      if (open) {
        void refresh();
        void fetchRecent();
        reloadRecovery();
      }
    },
    [fetchRecent, refresh, reloadRecovery]
  );
  // A retry row disappears once its read starts. Hand focus to the menu itself
  // so arrow keys keep working instead of dropping to the page body.
  const retryInMenu = (read: () => Promise<void>) => (event: Event) => {
    event.preventDefault();
    if (event.currentTarget instanceof HTMLElement) {
      event.currentTarget.closest<HTMLElement>('[role="menu"]')?.focus({ preventScroll: true });
    }
    void read();
  };

  const handleViewAll = useCallback(() => {
    navigate("/app/notifications");
  }, [navigate]);

  // 名称把徽章上可见的数字放在括号外，便于按可见标签定位；括号内补充真实总数与严重度。
  const badgeCapped = unreadCount !== null && unreadCount.total > 99;
  const countLabel = badgeCapped ? "99+" : String(unreadCount?.total);

  const alertLabel = unreadCount !== null && unreadCount.total > 0
    ? t(badgeCapped ? 'notificationBell.labelWithCappedCountSeverity' : 'notificationBell.labelWithCountSeverity', {
        badge: countLabel,
        count: unreadCount.total,
        critical: unreadCount.critical,
        warning: unreadCount.warning,
      })
    : t(countError
        ? 'notificationBell.labelCountFailed'
        : countLoading ? 'notificationBell.labelCountLoading' : 'notificationBell.label');
  // Restore results are counted apart from alerts so the alert badge and severity totals keep their meaning.
  const ariaLabel = recovery.unreadCount > 0
    ? alertLabel + t('guidedNotifications.bellSuffix', { count: recovery.unreadCount })
    : alertLabel;

  return (
    <DropdownMenu onOpenChange={handleOpenChange}>
      <DropdownMenuTrigger asChild>
        <Button
          variant="ghost"
          size="icon"
          className="relative size-11 md:size-8 text-muted-foreground hover:text-foreground !transition-none"
          aria-label={ariaLabel}
        >
          <Bell className="size-4" />
          {unreadCount !== null && unreadCount.total > 0 ? (
            <span className="absolute right-1 top-1 md:-right-0.5 md:-top-0.5 flex h-4 min-w-4 items-center justify-center rounded-full bg-destructive px-1 text-micro font-semibold leading-none text-destructive-foreground">
              {countLabel}
            </span>
          ) : countError ? (
            <span
              aria-hidden="true"
              data-testid="alert-count-unknown"
              className="absolute right-1 top-1 md:-right-0.5 md:-top-0.5 flex size-4 items-center justify-center rounded-full border border-warning bg-background text-micro font-semibold leading-none text-[hsl(var(--warning-text))]"
            >
              ?
            </span>
          ) : countLoading ? (
            <span
              aria-hidden="true"
              data-testid="alert-count-loading"
              className="absolute right-1 top-1 md:-right-0.5 md:-top-0.5 flex size-4 items-center justify-center rounded-full border border-border bg-background text-micro font-semibold leading-none text-muted-foreground"
            >
              …
            </span>
          ) : null}
          {recovery.unreadCount > 0 ? (
            <span
              data-testid="guided-recovery-unread-dot"
              className="absolute bottom-1.5 right-1.5 md:-bottom-0.5 md:-right-0.5 size-2.5 rounded-full border-2 border-background bg-primary"
            />
          ) : null}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-80 max-w-[calc(100vw-1rem)]">
        <div className="flex items-center justify-between px-2 py-1.5">
          <DropdownMenuLabel className="p-0 text-sm font-semibold">{t('notificationBell.label')}</DropdownMenuLabel>
          <div className="flex items-center gap-1.5">
            {countLoading ? (
              <span className="text-micro text-muted-foreground">{t('notificationBell.countLoading')}</span>
            ) : null}
            {unreadCount !== null && unreadCount.critical > 0 ? (
              <Badge tone="destructive" className="h-5 px-1.5 text-micro">
                {t('notificationBell.critical')} {unreadCount.critical}
              </Badge>
            ) : null}
            {unreadCount !== null && unreadCount.warning > 0 ? (
              <Badge tone="warning" className="h-5 px-1.5 text-micro">
                {t('notificationBell.warning')} {unreadCount.warning}
              </Badge>
            ) : null}
          </div>
        </div>
        <DropdownMenuSeparator />

        {countError ? (
          <>
            <DropdownMenuItem
              className="flex cursor-pointer items-center justify-between gap-2 px-3 py-2 text-xs"
              aria-label={t('notificationBell.retryCount')}
              onSelect={retryInMenu(refresh)}
            >
              <span className="min-w-0 text-[hsl(var(--warning-text))]">{t('notificationBell.countFailed')}</span>
              <span className="shrink-0 text-primary">{t('common.retry')}</span>
            </DropdownMenuItem>
            <DropdownMenuSeparator />
          </>
        ) : null}

        {recovery.status === "error" || recovery.items.length > 0 ? (
          <>
            <DropdownMenuLabel className="px-3 pb-0.5 pt-1.5 text-micro font-medium uppercase tracking-wide text-muted-foreground">
              {t('guidedNotifications.title')}
            </DropdownMenuLabel>
            {recovery.status === "error" ? (
              <DropdownMenuItem
                className="flex cursor-pointer items-center justify-between gap-2 px-3 py-2 text-xs"
                aria-label={t('guidedNotifications.retry')}
                onSelect={(event) => {
                  event.preventDefault();
                  reloadRecovery();
                }}
              >
                <span className="text-warning">{t('guidedNotifications.loadFailed')}</span>
                <span className="shrink-0 text-primary">{t('common.retry')}</span>
              </DropdownMenuItem>
            ) : (
              <div className="max-h-48 overflow-y-auto">
                {recovery.items.map((item) => {
                  const text = noticeText(item);
                  return (
                    <DropdownMenuItem
                      key={item.jobId}
                      className="flex cursor-pointer items-center gap-2 px-3 py-2"
                      aria-label={t('guidedNotifications.openLabel', text)}
                      onSelect={() => {
                        void recovery.markRead(item.jobId);
                        navigate(guidedRecoveryNotificationHref(item));
                      }}
                    >
                      <Badge tone={text.tone} className="h-5 min-w-0 shrink px-1.5 text-micro">
                        <span className="truncate">{text.outcome}</span>
                      </Badge>
                      <span className="shrink-0 font-mono text-micro text-muted-foreground">{text.job}</span>
                      <span className="ml-auto shrink-0 text-micro text-muted-foreground">{text.time}</span>
                    </DropdownMenuItem>
                  );
                })}
              </div>
            )}
            <DropdownMenuSeparator />
          </>
        ) : null}

        {loading ? (
          <div className="px-3 py-6 text-center text-xs text-muted-foreground">
            {t('common.loading')}
          </div>
        ) : recentError ? (
          <DropdownMenuItem
            className="flex cursor-pointer items-center justify-between gap-2 px-3 py-3 text-xs"
            aria-label={t('notificationBell.retryRecent')}
            onSelect={retryInMenu(fetchRecent)}
          >
            <span className="min-w-0 text-[hsl(var(--warning-text))]">{t('notificationBell.recentFailed')}</span>
            <span className="shrink-0 text-primary">{t('common.retry')}</span>
          </DropdownMenuItem>
        ) : recentAlerts.length === 0 ? (
          <div className="px-3 py-6 text-center text-xs text-muted-foreground">
            {t('notificationBell.noUnread')}
          </div>
        ) : (
          <div className="max-h-72 overflow-y-auto">
            {recentAlerts.map((alert) => {
              const severityMeta = getSeverityMeta(alert.severity);
              return (
                <DropdownMenuItem
                  key={alert.id}
                  className="flex cursor-pointer flex-col items-start gap-1 px-3 py-2"
                  onSelect={() => navigate(`/app/notifications?alert=${alert.id}`)}
                >
                  <div className="flex w-full items-center gap-2">
                    <Badge
                      tone={severityMeta.variant}
                      className="h-5 shrink-0 px-1.5 text-micro"
                    >
                      {severityMeta.label}
                    </Badge>
                    <span className="truncate text-xs font-medium">
                      {alert.nodeName}
                    </span>
                    <span className="ml-auto shrink-0 text-micro text-muted-foreground">
                      {alert.triggeredAt && alert.triggeredAt !== "-"
                        ? formatRelativeTime(alert.triggeredAt, locale)
                        : ""}
                    </span>
                  </div>
                  <p className="line-clamp-2 w-full text-xs text-muted-foreground">
                    {alert.message}
                  </p>
                </DropdownMenuItem>
              );
            })}
          </div>
        )}

        <DropdownMenuSeparator />
        <DropdownMenuItem
          className="justify-center text-xs text-primary"
          onSelect={handleViewAll}
        >
          {t('notificationBell.viewAll')}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
