import { createContext, type RefObject } from "react";

export interface CommandPaletteContextValue {
  open: boolean;
  setOpen: (open: boolean) => void;
  toggle: () => void;
  /** Control that had focus when search opened; closing returns there. */
  openerRef: RefObject<HTMLElement | null>;
}

export const CommandPaletteContext = createContext<CommandPaletteContextValue | null>(null);

/** Modifier name printed on the visitor's keyboard. Both combinations work everywhere. */
export function commandPaletteShortcut(): string {
  return /mac|iphone|ipad/i.test(navigator.platform) ? "⌘K" : "Ctrl K";
}
