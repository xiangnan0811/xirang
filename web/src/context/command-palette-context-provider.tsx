import * as React from "react";
import { CommandPaletteContext } from "@/context/command-palette-context.shared";

/** An open dialog may hold an unsaved draft, so search must not stack over it. Popovers share the role but hold none. */
function hasOpenDialog(): boolean {
  return Array.from(document.querySelectorAll(
    '[role="dialog"][data-state="open"], [role="alertdialog"][data-state="open"], [role="dialog"][aria-modal="true"]',
  )).some((dialog) => !dialog.closest("[data-radix-popper-content-wrapper]"));
}

export function CommandPaletteProvider({ children }: { children: React.ReactNode }) {
  const [open, setOpenState] = React.useState(false);
  const openerRef = React.useRef<HTMLElement | null>(null);
  const openRef = React.useRef(open);
  React.useLayoutEffect(() => {
    openRef.current = open;
  }, [open]);

  const setOpen = React.useCallback((next: boolean) => {
    if (next && !openRef.current) {
      openerRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
    setOpenState(next);
  }, []);
  const toggle = React.useCallback(() => setOpen(!openRef.current), [setOpen]);

  React.useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        if (openRef.current || !hasOpenDialog()) toggle();
      }
    }
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [toggle]);

  const value = React.useMemo(() => ({ open, setOpen, toggle, openerRef }), [open, setOpen, toggle]);
  return (
    <CommandPaletteContext.Provider value={value}>
      {children}
    </CommandPaletteContext.Provider>
  );
}
