import { Link } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { useAuth } from "@/context/auth-context.hooks";
import { getExpandedNavItems, groupNavItems, type NavItem } from "@/components/layout/navigation";
import { PageHero } from "@/components/ui/page-hero";

function MoreNavCard({ item }: { item: NavItem }) {
  const { t } = useTranslation();
  const Icon = item.icon;
  return (
    <Link
      to={item.path}
      className="card-lift flex min-h-14 items-center gap-3 rounded-lg border border-border bg-card p-3.5 shadow-sm hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/35"
    >
      <div className="flex size-10 shrink-0 items-center justify-center rounded-md bg-primary/10 text-primary">
        <Icon className="size-5" aria-hidden />
      </div>
      <div className="min-w-0">
        <div className="text-sm font-medium text-foreground">{t(item.titleKey)}</div>
        {item.descriptionKey ? (
          <div className="mt-0.5 text-xs text-muted-foreground">{t(item.descriptionKey)}</div>
        ) : null}
      </div>
    </Link>
  );
}

export function MorePage() {
  const { t } = useTranslation();
  const { role } = useAuth();
  const { groups, pinned } = groupNavItems(
    getExpandedNavItems(role).filter((item) => item.mobileTab !== true)
  );

  return (
    <div className="space-y-5">
      <PageHero title={t("nav.more")} />

      <div className="space-y-5">
        {groups.map((group) => {
          const headingId = `more-nav-group-${group.key}`;
          return (
            <section key={group.key} aria-labelledby={headingId} className="space-y-2">
              <h2
                id={headingId}
                className="text-xs font-medium uppercase tracking-[0.08em] text-muted-foreground"
              >
                {t(group.labelKey)}
              </h2>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                {group.items.map((item) => <MoreNavCard key={item.path} item={item} />)}
              </div>
            </section>
          );
        })}

        {pinned.length > 0 ? (
          <div className="border-t border-border pt-4">
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
              {pinned.map((item) => <MoreNavCard key={item.path} item={item} />)}
            </div>
          </div>
        ) : null}
      </div>
    </div>
  );
}
