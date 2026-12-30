import * as React from "react";
import { useTranslation } from "react-i18next";
import { useLocation, useNavigate } from "react-router-dom";
import { Command } from "cmdk";
import { X } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  DOCKER_VOLUME_TERMS,
  FAILED_TASK_TERMS,
  matchesTokens,
  paletteEntries,
  restrictedEntries,
} from "@/components/ui/command-palette.entries";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { restoreConnectedDialogOpener } from "@/components/ui/dialog-opener";
import { useCommandPalette } from "@/context/command-palette-context.hooks";
import { commandPaletteShortcut } from "@/context/command-palette-context.shared";
import { useNodesContextOptional } from "@/context/nodes-context.hooks";
import { useTasksContextOptional } from "@/context/tasks-context.hooks";
import { useAuth } from "@/context/auth-context.hooks";
import { backupAssetsTasksHref } from "@/features/backup-assets/backup-assets-status-model";
import { useReadScope } from "@/hooks/use-read-scope";
import { BACKUP_FILES_PATH, backupFilesHref } from "@/lib/backup-navigation";
import { selectCurrentFailedTasks } from "@/pages/overview-page.failures.utils";
import type { NodeRecord, TaskRecord } from "@/types/domain";

const RESULT_LIMIT = 5;
const RESTRICTED_LIMIT = 3;
const NO_NODES: NodeRecord[] = [];
const NO_TASKS: TaskRecord[] = [];

type SearchInventory<T> = {
  items: T[];
  loaded: boolean;
  loading: boolean;
  error: string | null;
  refresh: (() => Promise<void>) | undefined;
};

/**
 * Reads a list when search opens and it was never read, or was read for an earlier session. Lists already on
 * screen are reused, and a failed read waits for a manual retry. A list held over from an earlier session stays
 * hidden until a new one replaces it.
 */
function useSearchInventory<T>(active: boolean, scope: string, { items, loaded, loading, error, refresh }: SearchInventory<T>, empty: T[]) {
  const [owner, setOwner] = React.useState<{ scope: string; stale: T[] | null }>({ scope, stale: null });
  if (owner.scope !== scope) setOwner({ scope, stale: items });
  const foreign = owner.scope !== scope || owner.stale === items;
  const requestedScope = React.useRef<string | null>(null);

  React.useEffect(() => {
    if (!active || !refresh) {
      requestedScope.current = null;
      return;
    }
    if (foreign ? requestedScope.current === scope : loaded || loading || error) return;
    requestedScope.current = scope;
    void refresh();
  }, [active, error, foreign, loaded, loading, refresh, scope]);

  const usable = Boolean(refresh) && !foreign;
  return {
    items: usable ? items : empty,
    ready: usable && loaded && !error,
    pending: Boolean(refresh) && !error && (foreign || !loaded),
    failed: Boolean(error),
    retrying: loading,
    retry: () => { void refresh?.(); },
  };
}

function PaletteItem({ value, label, hint, onSelect }: {
  value: string;
  label: React.ReactNode;
  hint?: React.ReactNode;
  onSelect: () => void;
}) {
  return (
    <Command.Item
      value={value}
      onSelect={onSelect}
      className="flex min-h-11 cursor-pointer flex-col justify-center rounded-md px-3 py-1.5 text-sm hover:bg-accent data-[selected=true]:bg-accent md:min-h-0"
    >
      <span className="[overflow-wrap:anywhere]">{label}</span>
      {hint ? <span className="text-xs text-muted-foreground [overflow-wrap:anywhere]">{hint}</span> : null}
    </Command.Item>
  );
}

export function CommandPalette() {
  const { t } = useTranslation();
  const { open, setOpen, openerRef } = useCommandPalette();
  const [query, setQuery] = React.useState("");
  const inputRef = React.useRef<HTMLInputElement | null>(null);
  const navigate = useNavigate();
  const { pathname, search } = useLocation();
  const nodesCtx = useNodesContextOptional();
  const tasksCtx = useTasksContextOptional();
  const { token, role } = useAuth();
  const { key: sessionKey, transitioning } = useReadScope(token);
  const signedIn = Boolean(token) || import.meta.env.VITE_ENABLE_DEMO_MODE === "true";
  const mayRead = signedIn && !transitioning;
  const scope = `${sessionKey}:${role ?? ""}:${mayRead}`;
  const nodes = useSearchInventory(open && mayRead, scope, {
    items: nodesCtx?.nodes ?? NO_NODES,
    loaded: nodesCtx?.nodesLoaded ?? false,
    loading: nodesCtx?.nodesLoading ?? false,
    error: nodesCtx?.nodesError ?? null,
    refresh: mayRead ? nodesCtx?.refreshNodes : undefined,
  }, NO_NODES);
  const tasks = useSearchInventory(open && mayRead, scope, {
    items: tasksCtx?.tasks ?? NO_TASKS,
    loaded: tasksCtx?.tasksLoaded ?? false,
    loading: tasksCtx?.tasksLoading ?? false,
    error: tasksCtx?.tasksError ?? null,
    refresh: mayRead ? tasksCtx?.refreshTasks : undefined,
  }, NO_TASKS);

  // Clear the previous search before rendering a closed session, including
  // closes driven by the provider shortcut rather than Dialog.onOpenChange.
  if (!open && query !== "") setQuery("");

  React.useEffect(() => {
    if (!open) return;
    const frame = requestAnimationFrame(() => {
      inputRef.current?.focus({ preventScroll: true });
    });
    return () => cancelAnimationFrame(frame);
  }, [open]);

  const goTo = (path: string, state?: unknown) => {
    // The backup files page keeps its node, version and folder in the address; choosing it again must not reset them.
    const target = path === BACKUP_FILES_PATH ? backupFilesHref(pathname, search) : path;
    if (state !== undefined || target !== `${pathname}${search}`) navigate(target, { state });
    setOpen(false);
  };

  const trimmed = query.trim();
  const tokens = trimmed.toLowerCase().split(/\s+/).filter(Boolean);
  const searching = tokens.length > 0;

  const pages = paletteEntries(role)
    // Without a query this is a list of pages; actions and settings sections would only push them down.
    .filter((entry) => searching ? matchesTokens(tokens, t(entry.titleKey), entry.terms) : entry.titleKey.startsWith("nav."));
  const matchedNodes = searching
    ? nodes.items.filter((node) => matchesTokens(tokens, node.name, node.host, node.ip, ...node.tags, `#${node.id}`))
    : NO_NODES;
  const matchedTasks = searching
    ? tasks.items.filter((task) => matchesTokens(tokens, task.name, task.policyName, task.nodeName, `#${task.id}`))
    : NO_TASKS;

  const canOpenVolumes = role === "admin" || role === "operator";
  const wantsVolumes = canOpenVolumes && searching && matchesTokens(tokens, t("search.dockerVolumes"), DOCKER_VOLUME_TERMS);
  // "docker guangzhou" names a node as well, so lead to that node instead of the whole list.
  const volumeNodes = canOpenVolumes && tokens.length > 1 && tokens.some((token) => matchesTokens([token], DOCKER_VOLUME_TERMS))
    ? nodes.items.filter((node) => matchesTokens(tokens, DOCKER_VOLUME_TERMS, node.name, node.host, node.ip)).slice(0, RESULT_LIMIT)
    : NO_NODES;

  const wantsFailures = searching && matchesTokens(tokens, t("search.failedTasks"), FAILED_TASK_TERMS);
  // Only a complete, current list can say how many tasks are failing.
  const failedTasks = wantsFailures && tasks.ready && tasksCtx?.tasksInventoryComplete !== false
    ? selectCurrentFailedTasks(tasks.items)
    : null;

  // A letter or two matches almost every page, which is no sign of wanting one that this role cannot open.
  const restricted = trimmed.length >= (/^[a-z\s]*$/i.test(trimmed) ? 3 : 2)
    ? restrictedEntries(role).filter((entry) => matchesTokens(tokens, t(entry.titleKey), entry.terms)).slice(0, RESTRICTED_LIMIT)
    : [];
  const restrictedNames = { admin: [] as string[], operator: [] as string[] };
  for (const entry of restricted) restrictedNames[entry.access].push(t(entry.titleKey));
  const adminOnly = restrictedNames.admin.join(t("search.separator"));
  const operatorOnly = restrictedNames.operator.join(t("search.separator"));

  const pending = nodes.pending || tasks.pending;
  const failed = nodes.failed || tasks.failed;
  const hasResults = pages.length + matchedNodes.length + matchedTasks.length + volumeNodes.length > 0
    || wantsVolumes || wantsFailures;
  const nothingFound = searching && !hasResults && !pending && !failed && restricted.length === 0;
  const truncated = matchedNodes.length > RESULT_LIMIT || matchedTasks.length > RESULT_LIMIT;

  const pageGroup = pages.length > 0 ? (
    <Command.Group key="pages" heading={t("search.pages")}>
      {pages.map((entry) => (
        <PaletteItem key={entry.id} value={entry.id} label={t(entry.titleKey)} onSelect={() => goTo(entry.path, entry.state)} />
      ))}
    </Command.Group>
  ) : null;
  // Typing a page's own name means the page, not the nodes and tasks whose names contain it.
  const namesPage = pages.some((entry) => t(entry.titleKey).toLowerCase() === trimmed.toLowerCase());

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent
        size="md"
        className="top-4 flex max-h-[calc(100dvh-2rem)] translate-y-0 flex-col overflow-hidden p-0 md:top-1/2 md:-translate-y-1/2"
        onCloseAutoFocus={(event) => restoreConnectedDialogOpener(event, openerRef.current)}
      >
        <DialogTitle className="sr-only">{t("search.title")}</DialogTitle>
        <DialogDescription className="sr-only">{t("search.description")}</DialogDescription>
        <Command
          shouldFilter={false}
          label={t("search.placeholder")}
          className="flex min-h-0 flex-col [&_[cmdk-group-heading]]:px-3 [&_[cmdk-group-heading]]:py-1.5 [&_[cmdk-group-heading]]:text-mini [&_[cmdk-group-heading]]:font-medium [&_[cmdk-group-heading]]:text-muted-foreground"
        >
          <div className="flex items-center gap-3 border-b border-border py-3 pl-4 pr-14 md:pr-4">
            <Command.Input
              ref={inputRef}
              value={query}
              onValueChange={setQuery}
              placeholder={t("search.placeholder")}
              className="h-8 min-w-0 flex-1 border-0 bg-transparent text-base outline-none placeholder:text-muted-foreground focus:ring-0 md:text-sm"
            />
            <kbd className="hidden rounded border border-border bg-background px-1.5 py-[2px] font-mono text-micro text-muted-foreground md:inline-block">
              {commandPaletteShortcut()}
            </kbd>
          </div>

          <Command.List label={t("search.results")} className="max-h-[min(400px,55dvh)] overflow-y-auto px-2 py-2">
            {namesPage ? pageGroup : null}

            {wantsFailures || wantsVolumes || volumeNodes.length > 0 ? (
              <Command.Group heading={t("search.shortcuts")}>
                {wantsFailures ? (
                  failedTasks && failedTasks.length > 0 ? (
                    <PaletteItem
                      value="failed-tasks"
                      label={t("search.failedTasksCount", { count: failedTasks.length })}
                      onSelect={() => goTo(backupAssetsTasksHref(failedTasks.map((task) => task.id)))}
                    />
                  ) : (
                    <PaletteItem
                      value="failed-tasks"
                      label={t("search.openTasks")}
                      hint={tasks.pending ? undefined : t(failedTasks ? "search.noFailedTasks" : "search.failedTasksUnknown")}
                      onSelect={() => goTo("/app/tasks")}
                    />
                  )
                ) : null}
                {wantsVolumes ? (
                  <PaletteItem
                    value="docker-volumes"
                    label={t("search.dockerVolumes")}
                    hint={t("search.dockerVolumesHint")}
                    onSelect={() => goTo("/app/nodes")}
                  />
                ) : volumeNodes.map((node) => (
                  <PaletteItem
                    key={node.id}
                    value={`docker-volumes-${node.id}`}
                    label={t("search.dockerVolumesOnNode", { name: node.name })}
                    hint={t("search.dockerVolumesHint")}
                    onSelect={() => goTo(`/app/nodes?volumeNodeId=${encodeURIComponent(String(node.id))}`)}
                  />
                ))}
              </Command.Group>
            ) : null}

            {matchedNodes.length > 0 ? (
              <Command.Group heading={t("nav.nodes")}>
                {matchedNodes.slice(0, RESULT_LIMIT).map((node) => (
                  <PaletteItem
                    key={node.id}
                    value={`node-${node.id}`}
                    label={node.name}
                    hint={node.ip}
                    onSelect={() => goTo(`/app/nodes/${node.id}`)}
                  />
                ))}
              </Command.Group>
            ) : null}

            {matchedTasks.length > 0 ? (
              <Command.Group heading={t("nav.tasks")}>
                {matchedTasks.slice(0, RESULT_LIMIT).map((task) => (
                  <PaletteItem
                    key={task.id}
                    value={`task-${task.id}`}
                    label={task.name || task.policyName}
                    hint={task.nodeName}
                    onSelect={() => goTo(backupAssetsTasksHref([task.id]))}
                  />
                ))}
              </Command.Group>
            ) : null}

            {namesPage ? null : pageGroup}
          </Command.List>
        </Command>

        <DialogClose asChild>
          <Button variant="ghost" size="icon" className="absolute right-1.5 top-1.5 size-11 md:hidden" aria-label={t("common.close")}>
            <X className="size-5" aria-hidden />
          </Button>
        </DialogClose>

        {/* Outside the listbox: notices are not results, and Enter on Retry must not open the selected result. */}
        <div className="shrink-0 space-y-1 px-5 text-xs text-muted-foreground [&:has(p)]:border-t [&:has(p)]:border-border [&:has(p)]:py-3">
          <div role="status" className="space-y-1">
            {pending ? <p>{t("search.loading")}</p> : null}
            {nothingFound ? <p>{t("search.emptyResults", { query: trimmed })}</p> : null}
            {truncated ? <p>{t("search.moreMatches", { count: RESULT_LIMIT })}</p> : null}
            {adminOnly ? <p>{t("search.adminOnly", { pages: adminOnly })}</p> : null}
            {operatorOnly ? <p>{t("search.operatorOnly", { pages: operatorOnly })}</p> : null}
          </div>
          {([["nodes", nodes], ["tasks", tasks]] as const).map(([name, inventory]) => inventory.failed ? (
            <p key={name} role="alert" className="flex flex-wrap items-center gap-2 text-[hsl(var(--warning-text))]">
              {t(name === "nodes" ? "search.nodesFailed" : "search.tasksFailed")}
              <Button variant="outline" size="sm" className="min-h-11 text-foreground md:min-h-0" disabled={inventory.retrying} onClick={inventory.retry}>
                {t("common.retry")}
              </Button>
            </p>
          ) : null)}
        </div>
      </DialogContent>
    </Dialog>
  );
}
