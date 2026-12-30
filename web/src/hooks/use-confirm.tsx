import { useCallback, useEffect, useRef, useState } from "react";
import i18n from "@/i18n";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle
} from "@/components/ui/confirm-dialog";
import {
  captureDialogOpener,
  restoreCapturedDialogOpener,
  type CapturedDialogOpener,
} from "@/components/ui/dialog-opener";

export type ConfirmOptions = {
  title: string;
  description: string;
  confirmText?: string;
  cancelText?: string;
  tone?: "destructive";
};

type ConfirmRequest = ConfirmOptions & {
  id: number;
  batchId: number;
  resolve: (value: boolean) => void;
};

export function useConfirm() {
  const [state, setState] = useState<ConfirmRequest | null>(null);
  const queueRef = useRef<ConfirmRequest[]>([]);
  const currentRef = useRef<ConfirmRequest | null>(null);
  const openersRef = useRef<Map<number, CapturedDialogOpener | null>>(new Map());
  const nextBatchIdRef = useRef(1);
  const contentRef = useRef<HTMLElement | null>(null);
  const lastBatchIdRef = useRef<number | null>(null);
  const lastContentRef = useRef<HTMLElement | null>(null);
  const idRef = useRef(1);

  const openNext = useCallback(() => {
    const next = queueRef.current.shift() ?? null;
    currentRef.current = next;
    setState(next);
  }, []);

  const confirm = useCallback(
    (options: ConfirmOptions): Promise<boolean> =>
      new Promise((resolve) => {
        if (!currentRef.current) {
          const active = typeof document === "undefined" ? null : document.activeElement;
          const previousBatchId = lastBatchIdRef.current;
          const inheritedOpener =
            active
            && lastContentRef.current?.contains(active)
            && previousBatchId !== null
            && openersRef.current.has(previousBatchId)
              ? openersRef.current.get(previousBatchId) ?? null
              : captureDialogOpener(active);
          if (previousBatchId !== null) {
            openersRef.current.delete(previousBatchId);
          }
          const batchId = nextBatchIdRef.current++;
          openersRef.current.set(batchId, inheritedOpener);
          const request: ConfirmRequest = {
            ...options,
            id: idRef.current++,
            batchId,
            resolve,
          };
          lastBatchIdRef.current = null;
          lastContentRef.current = null;
          currentRef.current = request;
          setState(request);
          return;
        }

        queueRef.current.push({
          ...options,
          id: idRef.current++,
          batchId: currentRef.current.batchId,
          resolve,
        });
      }),
    []
  );

  const handleClose = useCallback(
    (value: boolean, requestId: number) => {
      const active = currentRef.current;
      if (!active || active.id !== requestId) {
        return;
      }
      if (queueRef.current.length === 0) {
        lastBatchIdRef.current = active.batchId;
        lastContentRef.current = contentRef.current;
      }
      active.resolve(value);
      openNext();
    },
    [openNext]
  );

  const cancelPending = useCallback(() => {
    const active = currentRef.current;
    const pending = queueRef.current;
    openersRef.current.clear();
    lastBatchIdRef.current = null;
    lastContentRef.current = null;
    currentRef.current = null;
    queueRef.current = [];
    setState(null);
    active?.resolve(false);
    for (const request of pending) {
      request.resolve(false);
    }
  }, []);

  useEffect(() => {
    const openers = openersRef.current;
    return () => {
      openers.clear();
      lastBatchIdRef.current = null;
      lastContentRef.current = null;
      currentRef.current?.resolve(false);
      for (const pending of queueRef.current) {
        pending.resolve(false);
      }
      queueRef.current = [];
      currentRef.current = null;
    };
  }, []);

  const request = state;
  const dialog = request ? (
    <AlertDialog
      key={request.id}
      open
      onOpenChange={(open) => {
        if (!open) {
          handleClose(false, request.id);
        }
      }}
    >
      <AlertDialogContent
        ref={(node) => {
          if (node && currentRef.current?.id === request.id) {
            contentRef.current = node;
          }
        }}
        onOpenAutoFocus={(event) => {
          const container = event.currentTarget instanceof HTMLElement ? event.currentTarget : null;
          if (!openersRef.current.has(request.batchId)) return;
          if (!openersRef.current.get(request.batchId)?.element) {
            const captured = captureDialogOpener(document.activeElement, container);
            if (captured) openersRef.current.set(request.batchId, captured);
          }
        }}
        onCloseAutoFocus={(event) => {
          const hasBatch = openersRef.current.has(request.batchId);
          const opener = openersRef.current.get(request.batchId) ?? null;
          const isLastActive = lastBatchIdRef.current === request.batchId;
          const hasSuccessor = currentRef.current !== null;
          restoreCapturedDialogOpener(event, opener, {
            skip: !hasBatch || hasSuccessor,
          });
          if (!hasSuccessor) {
            openersRef.current.delete(request.batchId);
          }
          if (isLastActive) {
            lastBatchIdRef.current = null;
            lastContentRef.current = null;
          }
        }}
      >
        <AlertDialogHeader>
          <AlertDialogTitle>{request.title}</AlertDialogTitle>
          <AlertDialogDescription>{request.description}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel onClick={() => handleClose(false, request.id)}>
            {request.cancelText ?? i18n.t("common.cancel")}
          </AlertDialogCancel>
          <AlertDialogAction
            variant={request.tone === "destructive" ? "destructive" : "default"}
            onClick={() => handleClose(true, request.id)}
          >
            {request.confirmText ?? i18n.t("common.confirm")}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  ) : null;

  return { confirm, dialog, cancelPending };
}
