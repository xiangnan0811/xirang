import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { NodeEditorDialog } from "@/components/node-editor-dialog";
import { NodeHostKeyDialog } from "@/components/node-host-key-dialog";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogCloseButton,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { InlineAlert } from "@/components/ui/inline-alert";
import { useAuth } from "@/context/auth-context.hooks";
import { useNodesContext } from "@/context/nodes-context.hooks";
import { useSSHKeysContext } from "@/context/ssh-keys-context.hooks";
import { useReadScope } from "@/hooks/use-read-scope";
import { apiClient } from "@/lib/api/client";
import { getAuthSessionGeneration, isAuthTransitionActive } from "@/lib/api/core";
import { isNodeProbeStaleError } from "@/lib/api/nodes-api";
import { getErrorMessage } from "@/lib/utils";
import { isWriteOutcomeUnknown } from "@/lib/write-outcome";
import type { NewNodeInput, NodeConnectionProbeOutcome, NodeHostKeyInfo, NodeHostKeyIssueCode, NodeRecord, NodeSaveResult } from "@/types/domain";

export type NodeConnectDialogProps = {
  open: boolean;
  /** Closed without a verified server; a server saved on the way stays in the server list. */
  onCancel: () => void;
  /** Called at most once per opening, after a connection test of the server's saved settings passed. */
  onConnected: (nodeId: number) => void;
};

/**
 * Connects one server on top of another form without leaving it, so that form keeps its draft. It uses the regular
 * editor and test. Once saved, every retry edits and tests that same server.
 */
export function NodeConnectDialog({ open, onCancel, onConnected }: NodeConnectDialogProps) {
  const { t } = useTranslation();
  const { token, role } = useAuth();
  const { key, transitioning } = useReadScope(token);
  if (!open || transitioning) return null;
  if (role !== "admin" || !token) {
    return (
      <Dialog open onOpenChange={(next) => { if (!next) onCancel(); }}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>{t("nodeConnect.adminTitle")}</DialogTitle>
            <DialogDescription className="text-sm">{t("nodeConnect.adminDescription")}</DialogDescription>
            <DialogCloseButton />
          </DialogHeader>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onCancel}>{t("common.close")}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }
  // Drafts, secrets and pending results belong to one opening under one identity.
  return <ConnectSession key={key} token={token} onCancel={onCancel} onConnected={onConnected} />;
}

type HostKeyIssue = {
  code: NodeHostKeyIssueCode;
  hostKey: NodeHostKeyInfo;
  probeToken?: string;
};

type Feedback =
  | { kind: "failed"; message: string }
  | { kind: "review" | "hostKeyPending" | "hostKeyMismatch" | "stale" | "unknown" | "readFailed" };

function ConnectSession({ token, onCancel, onConnected }: {
  token: string;
  onCancel: () => void;
  onConnected: (nodeId: number) => void;
}) {
  const { t } = useTranslation();
  const { createNode, updateNode, testNodeConnection, refreshNodes } = useNodesContext();
  const { sshKeys, sshKeysLoaded, sshKeysLoading, sshKeysError, refreshSSHKeys } = useSSHKeysContext();
  /** The server this opening saved or adopted, as last read; every later save and test targets it. */
  const [node, setNode] = useState<NodeRecord | null>(null);
  // Saved, but its settings could not be read yet: nothing may be edited or tested until they are.
  const [unreadId, setUnreadId] = useState<number | null>(null);
  const [reading, setReading] = useState(false);
  const [testing, setTesting] = useState(false);
  const [feedback, setFeedback] = useState<Feedback | null>(null);
  const [hostKeyIssue, setHostKeyIssue] = useState<HostKeyIssue | null>(null);
  const [trusting, setTrusting] = useState(false);
  const [hostKeyError, setHostKeyError] = useState<string | null>(null);
  const [generation] = useState(getAuthSessionGeneration);
  const mountedRef = useRef(false);
  const connectedRef = useRef(false);
  const operationRef = useRef(0);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);
  useEffect(() => { void refreshSSHKeys(); }, [refreshSSHKeys]);

  const isCurrent = () => mountedRef.current
    && !connectedRef.current
    && !isAuthTransitionActive()
    && getAuthSessionGeneration() === generation;

  const readNode = async (nodeId: number): Promise<NodeRecord> => {
    const saved = await apiClient.getNode(token, nodeId);
    if (saved.id !== nodeId) throw new Error("node read returned another node");
    return saved;
  };

  const presentResult = async (tested: NodeRecord, result: NodeConnectionProbeOutcome) => {
    if (result.stale) {
      // Another write or test owns the server now, so continue from what is saved.
      const latest = await readNode(tested.id).catch(() => null);
      if (!isCurrent()) return;
      if (latest) setNode(latest);
      else setUnreadId(tested.id);
      setFeedback({ kind: latest ? "stale" : "readFailed" });
      return;
    }
    if (result.ok) {
      connectedRef.current = true;
      onConnected(tested.id);
      return;
    }
    if (result.errorCode && result.hostKey) {
      setFeedback({ kind: result.errorCode === "ssh_host_key_mismatch" ? "hostKeyMismatch" : "hostKeyPending" });
      setHostKeyError(null);
      setHostKeyIssue({
        code: result.errorCode,
        hostKey: result.hostKey,
        ...(result.probeToken ? { probeToken: result.probeToken } : {}),
      });
      return;
    }
    setFeedback({ kind: "failed", message: result.message });
  };

  /** Tests exactly the revision shown here; a server changed meanwhile answers stale instead of passing. */
  const test = async (target: NodeRecord) => {
    if (!isCurrent()) return;
    const operation = ++operationRef.current;
    setTesting(true);
    setFeedback(null);
    try {
      const result = target.revision
        ? await testNodeConnection(target.id, { expectedRevision: target.revision })
        : await testNodeConnection(target.id);
      if (isCurrent() && operationRef.current === operation) await presentResult(target, result);
    } catch (error) {
      if (isCurrent() && operationRef.current === operation) {
        setFeedback(isWriteOutcomeUnknown(error) ? { kind: "unknown" } : { kind: "failed", message: getErrorMessage(error) });
      }
    } finally {
      if (isCurrent() && operationRef.current === operation) setTesting(false);
    }
  };

  const openSaved = async ({ id, revision }: NodeSaveResult) => {
    let saved: NodeRecord;
    try {
      saved = await readNode(id);
    } catch {
      if (isCurrent()) {
        setUnreadId(id);
        setFeedback({ kind: "readFailed" });
      }
      return;
    }
    if (!isCurrent()) return;
    setUnreadId(null);
    setNode(saved);
    if (revision && saved.revision !== revision) {
      setFeedback({ kind: "stale" });
      return;
    }
    void test(saved);
  };

  const save = async (input: NewNodeInput, nodeId: number | undefined, onKeyCreated: (keyId: string) => void) => {
    setFeedback(null);
    const saved = nodeId
      ? await updateNode(nodeId, input, isCurrent, onKeyCreated)
      : await createNode(input, isCurrent, onKeyCreated);
    if (!isCurrent()) return;
    if (!saved || saved.id <= 0) {
      throw new Error(t("console.actionRequestFailed", { action: t("nodes.actions.createNode") }));
    }
    await openSaved(saved);
  };

  const trust = async () => {
    if (!node || !hostKeyIssue || trusting || !isCurrent()) return;
    setTrusting(true);
    setHostKeyError(null);
    try {
      await apiClient.trustNodeHostKey(token, node.id, hostKeyIssue.hostKey.fingerprintSha256, hostKeyIssue.probeToken);
    } catch (error) {
      if (!isCurrent()) return;
      setTrusting(false);
      if (isNodeProbeStaleError(error)) {
        setHostKeyIssue(null);
        await presentResult(node, { ok: false, message: "", stale: "retest" });
      } else {
        setHostKeyError(getErrorMessage(error));
      }
      return;
    }
    if (!isCurrent()) return;
    setTrusting(false);
    setHostKeyIssue(null);
    await test(node);
  };

  const savedId = node?.id ?? unreadId;
  const notice = savedId === null ? (
    <p className="text-sm text-muted-foreground">{t("nodeConnect.description")}</p>
  ) : (
    <InlineAlert tone={feedback ? "warning" : "info"} title={t("nodeConnect.savedTitle", { id: savedId })}>
      <p className="text-foreground">
        {feedback?.kind === "failed"
          ? t("nodeConnect.failed", { message: feedback.message })
          : t(`nodeConnect.${feedback?.kind ?? (testing ? "testing" : "review")}`)}
      </p>
      <p>{t("nodeConnect.savedHint")}</p>
    </InlineAlert>
  );

  // The server exists, so an empty create form must not come back while its settings are unknown.
  if (unreadId !== null) {
    return (
      <Dialog open onOpenChange={(next) => { if (!next) onCancel(); }}>
        <DialogContent size="md">
          <DialogHeader>
            <DialogTitle>{t("nodeEditor.titleCreate")}</DialogTitle>
            <DialogDescription>{t("nodeConnect.savedHint")}</DialogDescription>
            <DialogCloseButton />
          </DialogHeader>
          <div className="px-6 py-3">{notice}</div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onCancel}>{t("common.close")}</Button>
            <Button
              type="button"
              loading={reading}
              onClick={() => {
                setReading(true);
                void openSaved({ id: unreadId }).then(() => { if (isCurrent()) setReading(false); });
              }}
            >
              {t("nodeConnect.readAgain")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  }

  return (
    <>
      <NodeEditorDialog
        open
        onOpenChange={(next) => { if (!next) onCancel(); }}
        editingNode={node}
        sshKeys={sshKeys}
        sshKeysLoaded={sshKeysLoaded}
        sshKeysLoading={sshKeysLoading}
        sshKeysError={sshKeysError}
        onReloadKeys={() => { void refreshSSHKeys(); }}
        notice={notice}
        connecting={{ testing }}
        onSave={save}
        onReloadNode={async (nodeId) => {
          const saved = await readNode(nodeId);
          if (!isCurrent()) return null;
          // Later tests must name the reloaded revision, not the one this editor was opened with.
          setNode(saved);
          return saved;
        }}
        onListNodes={() => apiClient.getNodes(token)}
        onAdoptNode={(adopted) => {
          if (!isCurrent()) return;
          void refreshNodes();
          setNode(adopted);
          setFeedback({ kind: "review" });
        }}
        onTestConnection={async () => { if (node) await test(node); }}
      />
      <NodeHostKeyDialog
        open={hostKeyIssue !== null}
        issue={hostKeyIssue && node ? { ...hostKeyIssue, nodeName: node.name } : null}
        isAdmin
        trusting={trusting}
        error={hostKeyError}
        onTrust={() => { void trust(); }}
        onOpenChange={(next) => {
          if (next || trusting) return;
          setHostKeyIssue(null);
          setHostKeyError(null);
        }}
      />
    </>
  );
}
