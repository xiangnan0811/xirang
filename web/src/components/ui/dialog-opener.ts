import { useLayoutEffect, useRef } from "react";

export type DialogOpenAutoFocus = (event: Event) => void;
export type DialogCloseAutoFocus = (event: Event) => void;

export type CapturedDialogOpener = {
  element: HTMLElement | null;
  href: string;
  ancestors: HTMLElement[];
  scopeDialog: HTMLElement | null;
};

const FALLBACK_FOCUS_SELECTOR = [
  "button:not([disabled])",
  "a[href]",
  "input:not([disabled]):not([type='hidden'])",
  "select:not([disabled])",
  "textarea:not([disabled])",
  "[tabindex]:not([tabindex='-1'])",
].join(",");

export function isFocusLostToBody(doc: Document = document): boolean {
  const active = doc.activeElement;
  return !active || active === doc.body || active === doc.documentElement || !active.isConnected;
}

function collectStableAncestors(element: HTMLElement): {
  ancestors: HTMLElement[];
  scopeDialog: HTMLElement | null;
} {
  const ancestors: HTMLElement[] = [];
  const scopeDialog = element.closest<HTMLElement>('[role="dialog"], [role="alertdialog"]');
  let current = element.parentElement;
  while (
    current
    && current !== element.ownerDocument.body
    && current !== element.ownerDocument.documentElement
  ) {
    ancestors.push(current);
    if (current === scopeDialog || current.tagName === "MAIN") break;
    current = current.parentElement;
  }
  return { ancestors, scopeDialog };
}

/**
 * 在 Radix 执行自动聚焦前捕获真正的触发元素、当前 URL 以及同区块祖先链，
 * 以便关闭时在触发元素被移除、禁用或隐藏后仍能就近回焦。
 */
export function captureDialogOpener(
  active: Element | null = typeof document === "undefined" ? null : document.activeElement,
  excludeContainer?: HTMLElement | null,
): CapturedDialogOpener | null {
  if (!(active instanceof HTMLElement)) return null;
  const doc = active.ownerDocument;
  if (active === doc.body || active === doc.documentElement || !active.isConnected) return null;
  if (excludeContainer?.contains(active)) return null;
  const { ancestors, scopeDialog } = collectStableAncestors(active);
  return {
    element: active,
    href: typeof window === "undefined" ? "" : window.location.href,
    ancestors,
    scopeDialog,
  };
}

function isUsableFallbackCandidate(
  candidate: HTMLElement,
  exclude: HTMLElement | null,
  scopeDialog: HTMLElement | null,
): boolean {
  if (candidate === exclude) return false;
  if (candidate.tabIndex < 0) return false;
  if (candidate.hasAttribute("data-radix-focus-guard")) return false;
  if (candidate.closest("[aria-hidden='true']")) return false;
  if (candidate.closest('[role="dialog"], [role="alertdialog"]') !== scopeDialog) return false;
  return canRestoreFocusTo(candidate);
}

export function findNearbyDialogFallback(captured: CapturedDialogOpener | null): HTMLElement | null {
  if (!captured) return null;
  for (const ancestor of captured.ancestors) {
    if (!ancestor.isConnected || ancestor.closest("[inert]")) continue;
    for (const candidate of ancestor.querySelectorAll<HTMLElement>(FALLBACK_FOCUS_SELECTOR)) {
      if (isUsableFallbackCandidate(candidate, captured.element, captured.scopeDialog)) {
        return candidate;
      }
    }
  }
  return null;
}

/**
 * 关闭对话框时恢复 opener 焦点；opener 已卸载、禁用或隐藏时退回到同区块首个可用控件。
 * 若路由已变化、外部已接管焦点（包括后继对话框）、或显式跳过，则不抢占焦点。
 */
export function restoreCapturedDialogOpener(
  event: { preventDefault(): void },
  captured: CapturedDialogOpener | null,
  options?: {
    skip?: boolean;
    resolveFallback?: (captured: CapturedDialogOpener | null) => HTMLElement | null;
  },
): void {
  event.preventDefault();
  if (options?.skip || !captured) return;
  if (captured.href && typeof window !== "undefined" && window.location.href !== captured.href) return;
  const doc = captured.element?.ownerDocument ?? document;
  if (!isFocusLostToBody(doc)) return;

  const target = canRestoreFocusTo(captured.element)
    ? captured.element
    : (options?.resolveFallback?.(captured) ?? findNearbyDialogFallback(captured));

  if (canRestoreFocusTo(target)) {
    target.focus({ preventScroll: true });
  }
}

export function useDialogOpenerReturn(open: boolean) {
  const capturedRef = useRef<CapturedDialogOpener | null>(null);
  const openRef = useRef(open);

  useLayoutEffect(() => {
    openRef.current = open;
    return () => {
      openRef.current = false;
    };
  }, [open]);

  const onOpenAutoFocus: DialogOpenAutoFocus = (event) => {
    const container = event.currentTarget instanceof HTMLElement ? event.currentTarget : null;
    capturedRef.current = captureDialogOpener(document.activeElement, container);
  };

  const restore = (
    event: { preventDefault(): void },
    options?: {
      skip?: boolean;
      resolveFallback?: (captured: CapturedDialogOpener | null) => HTMLElement | null;
    },
  ) => {
    const captured = capturedRef.current;
    if (openRef.current) {
      event.preventDefault();
      return;
    }
    restoreCapturedDialogOpener(event, captured, options);
    if (capturedRef.current === captured) {
      capturedRef.current = null;
    }
  };

  const onCloseAutoFocus: DialogCloseAutoFocus = (event) => {
    restore(event);
  };

  const discard = () => {
    capturedRef.current = null;
  };

  return { onOpenAutoFocus, onCloseAutoFocus, restore, discard };
}

export function dialogOpenerFromTarget(target: EventTarget | null | undefined): HTMLElement | null {
  return target instanceof HTMLElement ? target : null;
}

export function restoreConnectedDialogOpener(
  event: { preventDefault(): void },
  opener: HTMLElement | null,
): void {
  if (!opener?.isConnected) return;
  event.preventDefault();
  opener.focus();
}

/**
 * 回焦目标此刻能否真正接住焦点：仍在文档中、未禁用、不在 inert 子树内，且自身与祖先
 * 未被 display:none / visibility:hidden 隐藏（响应式布局跨断点后旧布局的按钮仍在 DOM 中）。
 * 不支持 checkVisibility 的环境沿用“已连接即可”的语义。
 */
export function canRestoreFocusTo(element: HTMLElement | null | undefined): element is HTMLElement {
  if (!element?.isConnected) return false;
  if (element.matches(":disabled") || element.closest("[inert]")) return false;
  return typeof element.checkVisibility !== "function"
    || element.checkVisibility({ visibilityProperty: true });
}

/**
 * 在 root 内找与 opener 同一 attribute 值的首个可聚焦元素，用于响应式布局里同一实体
 * 在另一布局中的对应按钮。
 */
export function focusablePeerOf(
  opener: HTMLElement | null,
  attribute: string,
  root: ParentNode | null | undefined,
): HTMLElement | null {
  const value = opener?.getAttribute(attribute);
  if (value == null || !root) return null;
  for (const candidate of root.querySelectorAll<HTMLElement>(`[${attribute}]`)) {
    if (candidate.getAttribute(attribute) === value && canRestoreFocusTo(candidate)) {
      return candidate;
    }
  }
  return null;
}

/**
 * opt-in 版本：opener 无法接住焦点（隐藏、禁用或已卸载）时改为聚焦 resolveFallback 给出的
 * 目标；两者都不可用时保留 Radix 默认回焦。
 */
export function restoreDialogOpenerOrFallback(
  event: { preventDefault(): void },
  opener: HTMLElement | null,
  resolveFallback: (opener: HTMLElement | null) => HTMLElement | null,
): void {
  const target = canRestoreFocusTo(opener) ? opener : resolveFallback(opener);
  if (!canRestoreFocusTo(target)) return;
  event.preventDefault();
  target.focus();
}
