import { useEffect, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link, useNavigate } from "react-router-dom";
import { Container, Database, FolderOpen, type LucideIcon } from "lucide-react";
import { DockerVolumesPanel } from "@/components/docker-volumes-panel";
import { NodeConnectDialog } from "@/components/node-connect-dialog";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogBody,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Select } from "@/components/ui/select";
import { useAuth } from "@/context/auth-context.hooks";
import type { AuthRole } from "@/context/auth-context.shared";
import { useNodesContext } from "@/context/nodes-context.hooks";
import { useTasksContext } from "@/context/tasks-context.hooks";
import { useReadScope } from "@/hooks/use-read-scope";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { backupEntryPath } from "@/lib/backup-navigation";
import { createNodeBackupIntent } from "@/lib/node-backup-intent";
import { describeNodeConnectionEvidence, getNodeLastTestStatus } from "@/lib/status";
import { cn } from "@/lib/utils";
import type { NodeRecord, TaskRecord } from "@/types/domain";

type BackupKind = "files" | "database" | "container";
type DatabaseKind = "sqlite" | "postgres";

const KINDS: { id: BackupKind; icon: LucideIcon }[] = [
  { id: "files", icon: FolderOpen },
  { id: "database", icon: Database },
  { id: "container", icon: Container },
];
const NEW_NODE = "__new__";
const LISTED_NODES = 5;

// "Later" keeps the card folded until the next sign-in or reload; only the explicit choice below is stored.
let laterGeneration: number | null = null;

/**
 * Overview entry to backup setup. It opens by itself only while no server has a verified backup record, and stays a
 * single line otherwise. What it says about each server's tasks comes from saved tasks and their finished runs, never
 * from clicks, connection tests or command tasks.
 */
export function SetupWizard() {
  const { token, role } = useAuth();
  const { key, transitioning } = useReadScope(token);
  if (!token || !role || transitioning) return null;
  return <SetupCard key={key} token={token} role={role} />;
}

type NodeResult = "running" | "failed" | "notSuccessful" | "beforeRepair" | "neverRun" | "neverRunUnverified" | "success"
  | "recordOnly" | "noTask" | "noTaskSeen";

type NodeSetup = {
  node: NodeRecord;
  tasks: TaskRecord[];
  /** The task the result is about: the one most in need of attention. */
  task?: TaskRecord;
  result: NodeResult;
};

// What needs attention first; servers whose latest backup succeeded come last.
const RESULT_ORDER: NodeResult[] = [
  "failed", "notSuccessful", "beforeRepair", "noTask", "noTaskSeen", "recordOnly", "neverRun", "neverRunUnverified", "running", "success",
];

function taskResult(task: TaskRecord, verified: boolean): NodeResult {
  if (task.hasActiveRun) return "running";
  if (task.lastFinishedStatus === undefined) return verified ? "neverRun" : "neverRunUnverified";
  if (task.lastFinishedStatus === "failed") return "failed";
  if (task.lastFinishedStatus !== "success") return "notSuccessful";
  // That run wrote to the target a repair has since replaced.
  return task.databaseRepair?.state === "ready" && task.databaseRepair.lastFinishedRelation === "before_repair"
    ? "beforeRepair"
    : "success";
}

function describeNodes(nodes: NodeRecord[], backupTasks: TaskRecord[], tasksVerified: boolean): NodeSetup[] {
  return nodes.map((node): NodeSetup => {
    const tasks = backupTasks.filter((task) => task.nodeId === node.id);
    if (tasks.length === 0) {
      return { node, tasks, result: node.lastBackupInstant ? "recordOnly" : tasksVerified ? "noTask" : "noTaskSeen" };
    }
    const [first] = tasks
      .map((task) => ({ task, result: taskResult(task, tasksVerified) }))
      .sort((a, b) => RESULT_ORDER.indexOf(a.result) - RESULT_ORDER.indexOf(b.result));
    return { node, tasks, ...first };
  }).sort((a, b) => RESULT_ORDER.indexOf(a.result) - RESULT_ORDER.indexOf(b.result));
}

function SetupCard({ token, role }: { token: string; role: AuthRole }) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const headingId = useId();
  const chooserId = useId();
  const { nodes, nodesLoaded, nodesError, refreshNodes } = useNodesContext();
  const { tasks, tasksLoaded, tasksError, tasksInventoryComplete, refreshTasks } = useTasksContext();
  const [generation] = useState(getAuthSessionGeneration);
  const [onboarded, setOnboarded] = useState<boolean | "failed" | null>(null);
  const [attempt, setAttempt] = useState(0);
  // What the user last did with the card; until then it opens or stays folded by the evidence.
  const [opened, setOpened] = useState<boolean | null>(laterGeneration === generation ? false : null);
  const [hiding, setHiding] = useState<"saving" | "failed" | null>(null);
  // Held here, with the dialogs below, so a background refresh that changes the card cannot drop them.
  const [kind, setKind] = useState<BackupKind | null>(null);
  const [database, setDatabase] = useState<DatabaseKind>("postgres");
  const [choice, setChoice] = useState<string | null>(null);
  const [connecting, setConnecting] = useState(false);
  const [volumesNode, setVolumesNode] = useState<{ id: number; name?: string } | null>(null);

  useEffect(() => { void refreshNodes(); }, [refreshNodes]);
  useEffect(() => {
    const controller = new AbortController();
    const settle = (value: boolean | "failed") => {
      if (!controller.signal.aborted && getAuthSessionGeneration() === generation && !isAuthTransitionActive()) {
        setOnboarded(value);
      }
    };
    apiClient.getOnboarded(token, { signal: controller.signal }).then(settle, () => settle("failed"));
    return () => controller.abort();
  }, [token, generation, attempt]);

  // Rows kept from an earlier read, or from a list that may lack some tasks, prove what they contain and nothing else.
  const nodesVerified = nodesLoaded && !nodesError;
  const tasksVerified = tasksLoaded && !tasksError && tasksInventoryComplete !== false;
  const usableNodes = nodes.filter((node) => !node.archived);
  const backupTasks = tasks.filter((task) => task.executorType !== undefined && task.executorType !== "command" && !task.archived);
  const setups = describeNodes(usableNodes, backupTasks, tasksVerified);
  // Only the verified node projection advances setup completion; task runs are shown separately.
  const verifiedCount = setups.filter(({ node }) => node.lastBackupInstant !== undefined).length;
  const settled = onboarded === true || verifiedCount > 0;
  const expanded = opened ?? (onboarded === false && nodesVerified && tasksVerified && verifiedCount === 0);

  const hide = async () => {
    setHiding("saving");
    try {
      await apiClient.completeOnboarding(token);
      if (getAuthSessionGeneration() !== generation) return;
      setOnboarded(true);
      setOpened(false);
      setHiding(null);
    } catch {
      if (getAuthSessionGeneration() === generation) setHiding("failed");
    }
  };
  const fold = () => {
    laterGeneration = generation;
    setOpened(false);
  };
  const unfold = () => {
    laterGeneration = null;
    setOpened(true);
  };

  const proceed = (nodeId: number) => {
    if (kind === "container") {
      setVolumesNode({ id: nodeId, name: nodes.find((node) => node.id === nodeId)?.name });
      return;
    }
    navigate("/app/tasks", {
      state: createNodeBackupIntent(nodeId, undefined, kind === "database" ? database : "files"),
    });
  };

  const unread = !nodesLoaded || !tasksLoaded;
  const readFailed = Boolean(nodesError || tasksError);
  const evidence = unread
    ? !readFailed ? "checking"
      : nodesLoaded ? "tasksFailed"
      : tasksLoaded ? "nodesFailed"
      : "inventoryFailed"
    : readFailed ? "outdated"
    : tasksInventoryComplete === false ? "incomplete"
    : null;
  const showList = expanded && tasksLoaded && setups.length > 0;
  const summary = usableNodes.length > 0
    ? t(
        !tasksLoaded
          ? "setupWizard.summaryNodes"
          : showList
            ? "setupWizard.summaryWithTasks"
            : "setupWizard.summary",
        { count: usableNodes.length, done: verifiedCount },
      )
    : nodesVerified ? t(role === "admin" ? "setupWizard.noNodes" : "setupWizard.noVisibleNodes") : null;
  const retry = readFailed ? (
    <Button
      size="sm"
      variant="outline"
      onClick={() => {
        if (nodesError) void refreshNodes();
        if (tasksError) void refreshTasks();
      }}
    >
      {t("common.retry")}
    </Button>
  ) : null;
  const neverShow = onboarded === false ? (
    <Button size="sm" variant="ghost" loading={hiding === "saving"} onClick={() => void hide()}>
      {t("setupWizard.neverShow")}
    </Button>
  ) : null;
  const preference = onboarded === "failed" ? (
    <span className="inline-flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
      {t("setupWizard.preferenceFailed")}
      <Button size="sm" variant="ghost" onClick={() => { setOnboarded(null); setAttempt((value) => value + 1); }}>
        {t("setupWizard.preferenceRetry")}
      </Button>
    </span>
  ) : null;
  const hideFailed = hiding === "failed"
    ? <span role="alert" className="text-sm text-destructive">{t("setupWizard.hideFailed")}</span>
    : null;

  return (
    <>
      {expanded ? (
        <section aria-labelledby={headingId} className="rounded-lg border border-border bg-card p-4 shadow-sm md:p-5">
          <h2 id={headingId} className="text-base font-semibold">
            {t(settled ? "setupWizard.settledTitle" : "setupWizard.title")}
          </h2>
          {summary ? <p className="mt-1 text-sm text-muted-foreground">{summary}</p> : null}
          {evidence ? (
            <div role="status" className="mt-2 flex flex-wrap items-center gap-2 text-sm">
              <span className="min-w-0 [overflow-wrap:anywhere]">{t(`setupWizard.${evidence}`)}</span>
              {retry}
            </div>
          ) : null}
          {showList ? (
            <NodeSetupList
              setups={setups}
              onSetUp={role === "viewer" ? undefined : (nodeId) => {
                setOpened(true);
                setChoice(String(nodeId));
                document.getElementById(chooserId)?.querySelector<HTMLInputElement>("input:enabled")?.focus();
              }}
            />
          ) : null}
          {role === "viewer" ? (
            <p className="mt-3 text-sm">{t("setupWizard.viewer")}</p>
          ) : role === "operator" && usableNodes.length === 0 ? (
            nodesVerified ? <p className="mt-3 text-sm">{t("setupWizard.operatorNoNodes")}</p> : null
          ) : (
            <BackupChooser
              id={chooserId}
              isAdmin={role === "admin"}
              nodes={usableNodes}
              nodesVerified={nodesVerified}
              kind={kind}
              database={database}
              choice={choice}
              onKind={(next) => {
                // Once in use, the card must not fold because a refresh brought other evidence.
                setOpened(true);
                setKind(next);
                if (choice === null && usableNodes.length === 1) setChoice(String(usableNodes[0].id));
              }}
              onDatabase={setDatabase}
              onChoice={setChoice}
              onConnect={() => setConnecting(true)}
              onProceed={proceed}
            />
          )}
          <div className="mt-4 flex flex-wrap items-center gap-2 border-t border-border pt-3">
            <Link className="mr-auto text-sm text-primary underline underline-offset-4" to={backupEntryPath(role)}>
              {t("setupWizard.findHistory")}
            </Link>
            {preference}
            {hideFailed}
            <Button size="sm" variant="ghost" onClick={fold}>{t(settled ? "setupWizard.fold" : "setupWizard.later")}</Button>
            {neverShow}
          </div>
        </section>
      ) : (
        <div className="flex flex-wrap items-center gap-2 rounded-lg border border-border bg-card px-4 py-2 text-sm">
          <span role="status" className="mr-auto min-w-0 text-muted-foreground [overflow-wrap:anywhere]">
            {summary}{summary && evidence ? " " : null}{evidence ? t(`setupWizard.${evidence}`) : null}
          </span>
          {retry}
          {preference}
          {hideFailed}
          <Button size="sm" variant="outline" onClick={unfold}>
            {t(settled ? "setupWizard.open" : "setupWizard.resume")}
          </Button>
          {settled ? null : neverShow}
        </div>
      )}

      {role === "admin" ? (
        <NodeConnectDialog
          open={connecting}
          onCancel={() => setConnecting(false)}
          onConnected={(nodeId) => {
            setConnecting(false);
            setChoice(String(nodeId));
            proceed(nodeId);
          }}
        />
      ) : null}
      <Dialog open={volumesNode !== null} onOpenChange={(open) => { if (!open) setVolumesNode(null); }}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle>{t("nodes.tabDockerVolumes")}</DialogTitle>
            <DialogDescription>
              {volumesNode?.name ?? t("common.nodeDefault", { id: volumesNode?.id ?? "" })}
            </DialogDescription>
            <DialogCloseButton />
          </DialogHeader>
          <DialogBody>
            {volumesNode ? (
              <DockerVolumesPanel
                key={volumesNode.id}
                nodeId={volumesNode.id}
                token={token}
                onSelectPath={(path) => navigate("/app/tasks", { state: createNodeBackupIntent(volumesNode.id, path, "files", "docker") })}
              />
            ) : null}
          </DialogBody>
        </DialogContent>
      </Dialog>
    </>
  );
}

function NodeSetupList({ setups, onSetUp }: { setups: NodeSetup[]; onSetUp?: (nodeId: number) => void }) {
  const { t } = useTranslation();
  return (
    <>
      <ul aria-label={t("setupWizard.nodeList")} className="mt-3 divide-y divide-border rounded-md border border-border">
        {setups.slice(0, LISTED_NODES).map((setup) => {
          const { node, tasks, task, result } = setup;
          const paused = tasks.filter((item) => !item.enabled || item.policyEnabled === false).length;
          // Being paused outweighs the plan: a paused task runs neither on schedule nor by hand.
          const plan = !task ? null
            : !task.enabled || task.policyEnabled === false ? "paused"
            : task.cronSpec ? "scheduled"
            : task.dependsOnTaskId ? "chained"
            : "manual";
          return (
            <li key={node.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-sm">
              <div className="mr-auto min-w-0">
                <p className="font-medium [overflow-wrap:anywhere]">{node.name}</p>
                <p className={cn(
                  "text-xs text-muted-foreground [overflow-wrap:anywhere]",
                  (result === "failed" || result === "notSuccessful") && "text-[hsl(var(--destructive-text))]",
                )}>
                  {t(`setupWizard.result.${result}`, {
                    name: task?.name || task?.policyName,
                    time: task ? task.lastFinishedAt ?? t("setupWizard.timeUnknown") : node.lastBackupAt,
                  })}
                </p>
                {plan ? (
                  <p className="text-xs text-muted-foreground">
                    {t(`setupWizard.plan.${plan}`)}
                    {tasks.length > 1 ? ` ${t("setupWizard.moreTasks", { count: tasks.length, paused })}` : null}
                  </p>
                ) : null}
              </div>
              {task ? (
                <Button asChild size="sm" variant="ghost">
                  <Link
                    to={`/app/tasks?taskIds=${tasks.map((item) => item.id).join(",")}`}
                    aria-label={t("setupWizard.openTasksOf", { name: node.name })}
                  >
                    {t("setupWizard.openTask")}
                  </Link>
                </Button>
              ) : onSetUp ? (
                <Button
                  size="sm"
                  variant="ghost"
                  aria-label={t("setupWizard.setUpNode", { name: node.name })}
                  onClick={() => onSetUp(node.id)}
                >
                  {t("setupWizard.setUp")}
                </Button>
              ) : null}
              {task?.lastFinishedRunId && (result === "failed" || result === "notSuccessful") ? (
                <Button asChild size="sm" variant="ghost">
                  <Link
                    to={`/app/logs?task=${task.id}&run=${task.lastFinishedRunId}`}
                    aria-label={t("setupWizard.openRunOf", { name: node.name })}
                  >
                    {t("setupWizard.openRun")}
                  </Link>
                </Button>
              ) : null}
            </li>
          );
        })}
      </ul>
      {setups.length > LISTED_NODES ? (
        <Link className="mt-2 inline-block text-sm text-primary underline underline-offset-4" to="/app/nodes">
          {t("setupWizard.moreNodes", { count: setups.length - LISTED_NODES })}
        </Link>
      ) : null}
    </>
  );
}

function BackupChooser({ id: formId, isAdmin, nodes, nodesVerified, kind, database, choice, onKind, onDatabase, onChoice, onConnect, onProceed }: {
  id: string;
  isAdmin: boolean;
  nodes: NodeRecord[];
  nodesVerified: boolean;
  kind: BackupKind | null;
  database: DatabaseKind;
  /** The server the user picked; it stays picked even after it left the list. */
  choice: string | null;
  onKind: (kind: BackupKind) => void;
  onDatabase: (database: DatabaseKind) => void;
  onChoice: (choice: string | null) => void;
  onConnect: () => void;
  onProceed: (nodeId: number) => void;
}) {
  const { t } = useTranslation();
  const selectRef = useRef<HTMLSelectElement>(null);
  const [refused, setRefused] = useState(false);
  const firstServer = isAdmin && nodesVerified && nodes.length === 0 && choice === null;
  const node = nodes.find((item) => String(item.id) === choice);
  // Another server must never take the place of one that is gone: it would back up the wrong source.
  const missing = choice !== null && choice !== NEW_NODE && !node;
  const selected = firstServer || (isAdmin && choice === NEW_NODE) ? NEW_NODE : node ? String(node.id) : "";
  const error = missing ? "setupWizard.serverMissing" : refused && selected === "" ? "setupWizard.serverRequired" : null;

  return (
    <form
      id={formId}
      className="mt-4 space-y-4"
      noValidate
      onSubmit={(event) => {
        event.preventDefault();
        if (!kind) return;
        if (selected === NEW_NODE) onConnect();
        else if (node) onProceed(node.id);
        else {
          setRefused(true);
          selectRef.current?.focus();
        }
      }}
    >
      <fieldset className="min-w-0">
        <legend className="text-sm font-medium">{t("setupWizard.chooseKind")}</legend>
        <div className="mt-2 grid gap-2 md:grid-cols-3">
          {KINDS.map(({ id, icon: Icon }) => {
            // Database sources are configured by administrators only.
            const disabled = id === "database" && !isAdmin;
            return (
              <label
                key={id}
                className={cn(
                  "flex cursor-pointer items-start gap-3 rounded-md border border-border p-3 has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-ring",
                  kind === id && "border-primary bg-primary/5",
                  disabled && "cursor-not-allowed opacity-60",
                )}
              >
                <input
                  type="radio"
                  name={`${formId}-kind`}
                  className="mt-1 size-4 shrink-0 accent-primary dark:[color-scheme:dark]"
                  checked={kind === id}
                  disabled={disabled}
                  aria-describedby={`${formId}-${id}`}
                  onChange={() => onKind(id)}
                />
                <Icon className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
                <span className="min-w-0 text-sm font-medium">
                  {t(`setupWizard.kind.${id}.title`)}
                  <span id={`${formId}-${id}`} className="mt-0.5 block text-xs font-normal text-muted-foreground">
                    {t(disabled ? "setupWizard.databaseAdminOnly" : `setupWizard.kind.${id}.description`)}
                  </span>
                </span>
              </label>
            );
          })}
        </div>
      </fieldset>

      {kind || choice !== null ? (
        <div className="flex flex-wrap items-start gap-3">
          {kind === "database" ? (
            <div className="w-full sm:w-52">
              <label htmlFor={`${formId}-database`} className="mb-1 block text-sm font-medium">{t("setupWizard.databaseKind")}</label>
              <Select
                id={`${formId}-database`}
                value={database}
                onChange={(event) => onDatabase(event.target.value === "sqlite" ? "sqlite" : "postgres")}
              >
                <option value="postgres">PostgreSQL</option>
                <option value="sqlite">SQLite</option>
              </Select>
            </div>
          ) : null}
          {firstServer ? null : (
            <div className="w-full min-w-0 sm:w-80">
              <label htmlFor={`${formId}-node`} className="mb-1 block text-sm font-medium">{t("setupWizard.server")}</label>
              <Select
                ref={selectRef}
                id={`${formId}-node`}
                value={selected}
                aria-invalid={error ? true : undefined}
                aria-describedby={error || node ? `${formId}-node-note` : undefined}
                onChange={(event) => onChoice(event.target.value || null)}
              >
                <option value="">{t("setupWizard.serverPlaceholder")}</option>
                {nodes.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
                {isAdmin ? <option value={NEW_NODE}>{t("setupWizard.newServer")}</option> : null}
              </Select>
              {error ? (
                <p id={`${formId}-node-note`} role="alert" className="mt-1 text-xs text-destructive">{t(error)}</p>
              ) : node ? (
                <ConnectionNote id={`${formId}-node-note`} node={node} />
              ) : null}
            </div>
          )}
          <Button type="submit" disabled={!kind} className={cn("w-full sm:w-auto", !firstServer && "sm:mt-6")}>
            {t(selected === NEW_NODE
              ? "setupWizard.connect"
              : kind === "container" ? "setupWizard.chooseVolume" : "setupWizard.createTask")}
          </Button>
        </div>
      ) : null}
    </form>
  );
}

/** What the latest connection test proves about the settings that would be used now. */
function ConnectionNote({ id, node }: { id: string; node: NodeRecord }) {
  const { t } = useTranslation();
  const { kind, testedAt } = describeNodeConnectionEvidence(node);
  const status = getNodeLastTestStatus(node);
  const state = kind !== "current" ? kind
    : status === "online" ? "passed"
    : status === "offline" ? "failed"
    : "unavailable";
  return (
    <p id={id} className="mt-1 text-xs text-muted-foreground">
      {t(`setupWizard.connection.${state}`, { time: testedAt ?? t("setupWizard.timeUnknown") })}{" "}
      {state === "passed" ? null : (
        <Link className="text-primary underline underline-offset-4" to={`/app/nodes?nodeId=${node.id}`}>
          {t("setupWizard.checkConnection")}
        </Link>
      )}
    </p>
  );
}
