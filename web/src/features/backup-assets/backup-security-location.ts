import {
  defaultBackupAssetsRouteState,
  parseBackupAssetsRoute,
  serializeBackupAssetsRoute,
} from "./backup-assets-route-state";

/**
 * Exact backup location to come back to after enabling two-factor authentication, or null when the current one
 * names no source, point, file or restore. It keeps validated opaque handles only: search terms, filters,
 * selections, layout and export jobs (whose dialog would reopen) are left behind, and a file opens on its
 * metadata, so returning neither loads a preview nor repeats the interrupted operation. A plan reopens the
 * controlled recovery wizard, so only the read-only progress of a guided restore with a confirmed job is kept.
 * A hash addresses something this location cannot vouch for, so it gets the plain page instead.
 */
export function backupSecurityLocation(pathname: string, search: string, hash: string): string | null {
  if (hash !== "") return null;
  const route = parseBackupAssetsRoute(pathname, search);
  if (route.status !== "valid" || route.state.page === "overview") return null;
  const { state } = route;
  const base = defaultBackupAssetsRouteState(state.page);
  const guidedJob = state.guided === true && state.jobId !== undefined;
  const href = serializeBackupAssetsRoute(
    state.page === "recovery"
      ? {
          ...base,
          taskId: state.taskId,
          recoveryPointId: state.recoveryPointId,
          ...(guidedJob ? { planId: state.planId, jobId: state.jobId, guided: true as const } : {}),
        }
      : state.view === "repositories"
        ? { ...base, view: "repositories", repositoryId: state.repositoryId }
        : {
            ...base,
            nodeId: state.nodeId,
            backupSetId: state.backupSetId,
            repositoryId: state.repositoryId,
            taskId: state.taskId,
            recoveryPointId: state.recoveryPointId,
            parentEntryId: state.parentEntryId,
            entryId: state.entryId,
            inspectorTab: state.entryId === undefined ? base.inspectorTab : "metadata",
          },
  );
  return href === pathname ? null : href;
}
