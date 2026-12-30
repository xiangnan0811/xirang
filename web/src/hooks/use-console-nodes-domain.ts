import { useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction } from "react";
import i18n from "@/i18n";
import { getErrorMessage } from "@/lib/utils";
import { idleInventoryRequestState, isAbortError, type InventoryRequestState } from "@/hooks/inventory-request-state";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { useNodeOperations } from "@/hooks/use-console-node-operations";
import { useReadScope } from "@/hooks/use-read-scope";
import type {
  AlertRecord,
  NodeRecord,
  SSHKeyRecord,
  TaskRecord,
} from "@/types/domain";

export type UseNodesDomainParams = {
  token: string | null;
  demoModeEnabled: boolean;
  nodes: NodeRecord[];
  setNodes: Dispatch<SetStateAction<NodeRecord[]>>;
  setTasks: Dispatch<SetStateAction<TaskRecord[]>>;
  setAlerts: Dispatch<SetStateAction<AlertRecord[]>>;
  setSSHKeys: Dispatch<SetStateAction<SSHKeyRecord[]>>;
  setWarning: Dispatch<SetStateAction<string | null>>;
  inventoryVersionRef: { current: number };
  markInventoryMutated: () => void;
  markTasksMutated: () => void;
  ensureDemoWriteAllowed: (action: string) => void;
  handleWriteApiError: (action: string, error: unknown) => void;
};

// 节点 + SSH 密钥域：自持 refreshNodes/refreshSSHKeys 与 abort 控制，
// 接线 useNodeOperations（其跨域只读仍走透传值，未引入 ref 环）。
export function useNodesDomain({
  token,
  demoModeEnabled,
  nodes,
  setNodes,
  setTasks,
  setAlerts,
  setSSHKeys,
  setWarning,
  inventoryVersionRef,
  markInventoryMutated,
  markTasksMutated,
  ensureDemoWriteAllowed,
  handleWriteApiError,
}: UseNodesDomainParams) {
  const refreshNodesAbortRef = useRef<AbortController | null>(null);
  const refreshSSHKeysAbortRef = useRef<AbortController | null>(null);
  const { key: readScope, generation, transitioning } = useReadScope(token);
  const [sshKeysRequest, setSSHKeysRequest] = useState<InventoryRequestState>(idleInventoryRequestState);
  // Keys belong to the identity that read them. Demo keys are published by the shared demo load instead.
  const [sshKeysScope, setSSHKeysScope] = useState(readScope);
  if (sshKeysScope !== readScope) {
    setSSHKeysScope(readScope);
    setSSHKeysRequest(idleInventoryRequestState);
    setSSHKeys([]);
  }
  const [nodesRequest, setNodesRequest] = useState<InventoryRequestState>(idleInventoryRequestState);
  const nodesRequestGenRef = useRef(0);
  // Generation of the newest list request once it has settled; differs from nodesRequestGenRef
  // exactly while that request is in flight.
  const nodesSettledGenRef = useRef(0);
  const latestNodesRefreshRef = useRef<Promise<void>>(Promise.resolve());

  const refreshNodes = useCallback((_options?: { limit?: number; offset?: number }): Promise<void> => {
    if (!token) {
      setNodesRequest({ loading: false, error: null, loaded: true });
      return Promise.resolve();
    }
    refreshNodesAbortRef.current?.abort();
    const controller = new AbortController();
    refreshNodesAbortRef.current = controller;
    const requestGen = ++nodesRequestGenRef.current;
    const inventoryVersionAtStart = inventoryVersionRef.current;
    const sessionGeneration = getAuthSessionGeneration();
    setNodesRequest((prev) => ({ ...prev, loading: true }));
    // Only the newest request may settle. A superseded one hands its callers to the newest refresh
    // (which may itself be superseded), so awaiting any refresh resolves only once a list read that
    // was the newest when it returned has settled. Generations only grow and only token-bearing
    // refreshes register, so the hand-off always ends in a request that settles (signout included).
    const run = async (): Promise<void> => {
      try {
        const result = await apiClient.getNodes(token, { signal: controller.signal });
        if (requestGen !== nodesRequestGenRef.current) {
          return latestNodesRefreshRef.current;
        }
        nodesSettledGenRef.current = requestGen;
        // A list read under an earlier session (including a later return to the same token) or
        // before a local mutation describes inventory that is no longer this view's to publish.
        if (getAuthSessionGeneration() !== sessionGeneration) {
          setNodesRequest((prev) => ({ ...prev, loading: false }));
          return;
        }
        if (inventoryVersionAtStart === inventoryVersionRef.current) {
          setNodes(result);
        }
        setNodesRequest({ loading: false, error: null, loaded: true });
      } catch (error) {
        if (requestGen !== nodesRequestGenRef.current) {
          return latestNodesRefreshRef.current;
        }
        nodesSettledGenRef.current = requestGen;
        if (isAbortError(error)) {
          return;
        }
        if (getAuthSessionGeneration() !== sessionGeneration) {
          setNodesRequest((prev) => ({ ...prev, loading: false }));
          return;
        }
        setNodesRequest((prev) => ({
          loading: false,
          error: getErrorMessage(error, i18n.t("nodes.loadFailed")),
          loaded: prev.loaded,
        }));
      }
    };
    const refresh = run();
    latestNodesRefreshRef.current = refresh;
    return refresh;
  }, [token, inventoryVersionRef, setNodes]);

  // The settled newest list generation, or null while a list read is in flight. A probe compares it
  // across its authoritative detail read: any change means a newer list started or published.
  const settledNodesListGeneration = useCallback(
    () => (nodesSettledGenRef.current === nodesRequestGenRef.current ? nodesSettledGenRef.current : null),
    [],
  );

  const refreshSSHKeys = useCallback(async () => {
    if (transitioning) return;
    refreshSSHKeysAbortRef.current?.abort();
    if (!token) {
      setSSHKeysRequest({ loading: false, error: null, loaded: true });
      return;
    }
    const controller = new AbortController();
    refreshSSHKeysAbortRef.current = controller;
    // Only the newest read of the identity that started it may publish or settle.
    const owns = () => refreshSSHKeysAbortRef.current === controller
      && !controller.signal.aborted
      && getAuthSessionGeneration() === generation
      && !isAuthTransitionActive();
    setSSHKeysRequest((prev) => ({ ...prev, loading: true }));
    try {
      let result: SSHKeyRecord[];
      let inventoryVersionAtStart: number;
      do {
        // A local write during the read makes the list older than the store: read again.
        inventoryVersionAtStart = inventoryVersionRef.current;
        result = await apiClient.getSSHKeys(token, { signal: controller.signal });
        if (!owns()) return;
      } while (inventoryVersionAtStart !== inventoryVersionRef.current);
      setSSHKeys(result);
      setSSHKeysRequest({ loading: false, error: null, loaded: true });
    } catch (error) {
      if (!owns()) return;
      setSSHKeysRequest((prev) => ({
        loading: false,
        error: getErrorMessage(error, i18n.t("sshKeys.loadFailed")),
        loaded: prev.loaded,
      }));
    }
  }, [token, generation, transitioning, inventoryVersionRef, setSSHKeys]);

  useEffect(() => () => refreshSSHKeysAbortRef.current?.abort(), [readScope]);

  const {
    createSSHKey,
    updateSSHKey,
    deleteSSHKey,
    createNode,
    updateNode,
    deleteNode,
    deleteNodes,
    testNodeConnection,
  } = useNodeOperations({
    token,
    demoModeEnabled,
    nodes,
    setNodes,
    setTasks,
    setAlerts,
    setSSHKeys,
    setWarning,
    markInventoryMutated,
    refreshNodes,
    settledNodesListGeneration,
    markTasksMutated,
    ensureDemoWriteAllowed,
    handleWriteApiError,
  });

  return {
    nodes,
    nodesLoading: nodesRequest.loading,
    nodesError: nodesRequest.error,
    nodesLoaded: nodesRequest.loaded,
    refreshNodes,
    sshKeysLoading: sshKeysRequest.loading,
    sshKeysError: sshKeysRequest.error,
    sshKeysLoaded: sshKeysRequest.loaded,
    refreshSSHKeys,
    createNode,
    updateNode,
    deleteNode,
    deleteNodes,
    testNodeConnection,
    createSSHKey,
    updateSSHKey,
    deleteSSHKey,
  };
}
