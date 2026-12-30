import { cn } from "@/lib/utils";

export const pageTabListClass =
  "flex items-center gap-1 overflow-x-auto overflow-y-hidden border-b border-border thin-scrollbar";

export function pageTabClass(active: boolean, className?: string): string {
  return cn(
    "inline-flex min-h-11 shrink-0 items-center justify-center gap-1.5 whitespace-nowrap border-b-2 -mb-px px-3.5 py-2 text-sm font-medium transition-colors sm:min-h-10",
    "focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background",
    active
      ? "border-primary text-foreground"
      : "border-transparent text-muted-foreground hover:border-border hover:text-foreground",
    className,
  );
}
