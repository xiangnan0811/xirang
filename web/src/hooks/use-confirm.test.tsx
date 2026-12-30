import "@testing-library/jest-dom/vitest";
import { useState } from "react";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { useConfirm, type ConfirmOptions } from "./use-confirm";

function ConfirmHarness({
  options,
  onResult,
}: {
  options: ConfirmOptions;
  onResult?: (value: boolean) => void;
}) {
  const { confirm, dialog } = useConfirm();
  return (
    <>
      <button
        type="button"
        onClick={() => {
          void confirm(options).then((value) => onResult?.(value));
        }}
      >
        Trigger
      </button>
      {dialog}
    </>
  );
}

describe("useConfirm cancellation", () => {
  it("rejects active and queued confirmations without reviving them on the next request", async () => {
    const { result } = renderHook(() => useConfirm());
    let active!: Promise<boolean>;
    let queued!: Promise<boolean>;
    act(() => {
      active = result.current.confirm({ title: "Delete first", description: "First request" });
      queued = result.current.confirm({ title: "Delete second", description: "Queued request" });
    });
    act(() => result.current.cancelPending());
    await expect(active).resolves.toBe(false);
    await expect(queued).resolves.toBe(false);
    expect(result.current.dialog).toBeNull();
    let fresh!: Promise<boolean>;
    act(() => {
      fresh = result.current.confirm({ title: "Fresh request", description: "New identity" });
    });
    expect(result.current.dialog).not.toBeNull();
    act(() => result.current.cancelPending());
    await expect(fresh).resolves.toBe(false);
  });
});

describe("useConfirm tones and dialog styling", () => {
  it("uses primary confirm button by default and omits inset gray footer background", async () => {
    const user = userEvent.setup();
    render(
      <ConfirmHarness
        options={{
          title: "Restart worker",
          description: "Confirm restarting the worker.",
          confirmText: "Restart",
        }}
      />
    );

    await user.click(screen.getByRole("button", { name: "Trigger" }));
    const confirmButton = screen.getByRole("button", { name: "Restart" });
    expect(confirmButton).toHaveClass("bg-primary");
    expect(confirmButton).not.toHaveClass("bg-destructive");
    expect(confirmButton.parentElement).not.toHaveClass("bg-secondary/50");
  });

  it("renders destructive confirm styling when tone is destructive", async () => {
    const user = userEvent.setup();
    let confirmed: boolean | null = null;
    render(
      <ConfirmHarness
        options={{
          title: "Delete node",
          description: "This cannot be undone.",
          confirmText: "Delete",
          tone: "destructive",
        }}
        onResult={(value) => {
          confirmed = value;
        }}
      />
    );

    await user.click(screen.getByRole("button", { name: "Trigger" }));
    const confirmButton = screen.getByRole("button", { name: "Delete" });
    expect(confirmButton).toHaveClass("bg-destructive");
    expect(confirmButton).not.toHaveClass("bg-primary");

    await user.click(confirmButton);
    expect(confirmed).toBe(true);
  });
});

describe("useConfirm focus restoration", () => {
  it.each(["escape", "cancel"] as const)("restores focus to the keyboard opener on %s", async (dismiss) => {
    const user = userEvent.setup();
    render(
      <section>
        <button type="button">Nearby</button>
        <ConfirmHarness
          options={{
            title: "Delete policy",
            description: "Confirm deleting the policy.",
            cancelText: "Cancel",
            confirmText: "Delete",
            tone: "destructive",
          }}
        />
      </section>,
    );

    const trigger = screen.getByRole("button", { name: "Trigger" });
    trigger.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("alertdialog")).toBeInTheDocument();

    if (dismiss === "escape") {
      await user.keyboard("{Escape}");
    } else {
      await user.click(screen.getByRole("button", { name: "Cancel" }));
    }

    await waitFor(() => expect(trigger).toHaveFocus());
  });

  it("falls back to a nearby same-section control when the opener is removed before restore", async () => {
    const user = userEvent.setup();

    function RemovedOpenerHarness() {
      const [showTrigger, setShowTrigger] = useState(true);
      const { confirm, dialog } = useConfirm();
      return (
        <section>
          <button type="button">Add item</button>
          <div>
            {showTrigger ? (
              <button
                type="button"
                onClick={() => {
                  void confirm({
                    title: "Delete item",
                    description: "Removes the item.",
                    confirmText: "Delete",
                    cancelText: "Cancel",
                    tone: "destructive",
                  }).then((ok) => {
                    if (ok) setShowTrigger(false);
                  });
                }}
              >
                Delete item
              </button>
            ) : null}
          </div>
          {dialog}
        </section>
      );
    }

    render(<RemovedOpenerHarness />);
    const trigger = screen.getByRole("button", { name: "Delete item" });
    trigger.focus();
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("button", { name: "Delete" }));

    expect(screen.queryByRole("button", { name: "Delete item" })).not.toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "Add item" })).toHaveFocus());
  });

  it("falls back to a nearby control when the opener becomes disabled before restore", async () => {
    const user = userEvent.setup();

    function DisabledOpenerHarness() {
      const [disabled, setDisabled] = useState(false);
      const { confirm, dialog } = useConfirm();
      return (
        <section>
          <button type="button">Refresh</button>
          <button
            type="button"
            disabled={disabled}
            onClick={() => {
              void confirm({
                title: "Delete item",
                description: "Disables opener.",
                confirmText: "Confirm",
                cancelText: "Cancel",
              }).then(() => setDisabled(true));
            }}
          >
            Trigger
          </button>
          {dialog}
        </section>
      );
    }

    render(<DisabledOpenerHarness />);
    const trigger = screen.getByRole("button", { name: "Trigger" });
    trigger.focus();
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("button", { name: "Confirm" }));

    await waitFor(() => expect(screen.getByRole("button", { name: "Refresh" })).toHaveFocus());
  });

  it("keeps focus in the queued confirm dialog and restores the original opener after the last one closes", async () => {
    const user = userEvent.setup();

    function QueuedHarness() {
      const { confirm, dialog } = useConfirm();
      return (
        <section>
          <button
            type="button"
            onClick={() => {
              void confirm({ title: "First confirm", description: "Step 1", cancelText: "Cancel 1" });
              void confirm({ title: "Second confirm", description: "Step 2", cancelText: "Cancel 2" });
            }}
          >
            Start queue
          </button>
          {dialog}
        </section>
      );
    }

    render(<QueuedHarness />);
    const trigger = screen.getByRole("button", { name: "Start queue" });
    trigger.focus();
    await user.keyboard("{Enter}");

    expect(await screen.findByRole("alertdialog", { name: "First confirm" })).toBeInTheDocument();
    await user.keyboard("{Escape}");

    const secondDialog = await screen.findByRole("alertdialog", { name: "Second confirm" });
    await waitFor(() => expect(secondDialog).toContainElement(document.activeElement as HTMLElement));

    await user.click(screen.getByRole("button", { name: "Cancel 2" }));
    await waitFor(() => expect(trigger).toHaveFocus());
  });

  it("does not steal focus from a successor dialog opened when confirm resolves", async () => {
    const user = userEvent.setup();

    function SuccessorHarness() {
      const { confirm, dialog } = useConfirm();
      const [nextOpen, setNextOpen] = useState(false);
      return (
        <section>
          <button
            type="button"
            onClick={() => {
              void confirm({
                title: "Confirm open",
                description: "Open next dialog",
                confirmText: "Continue",
                cancelText: "Cancel",
              }).then((ok) => {
                if (ok) setNextOpen(true);
              });
            }}
          >
            Trigger
          </button>
          {dialog}
          <Dialog open={nextOpen} onOpenChange={setNextOpen}>
            <DialogContent>
              <DialogTitle>Successor dialog</DialogTitle>
              <DialogDescription>Follow-up step</DialogDescription>
              <button type="button">Next action</button>
            </DialogContent>
          </Dialog>
        </section>
      );
    }

    render(<SuccessorHarness />);
    const trigger = screen.getByRole("button", { name: "Trigger" });
    trigger.focus();
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("button", { name: "Continue" }));

    const successor = await screen.findByRole("dialog", { name: "Successor dialog" });
    await waitFor(() => expect(successor).toContainElement(document.activeElement as HTMLElement));
    expect(trigger).not.toHaveFocus();
  });

  it("respects focus already moved by the caller and skips restore after a route change", async () => {
    const user = userEvent.setup();
    const originalUrl = window.location.href;

    function ExplicitAndRouteHarness() {
      const { confirm, dialog } = useConfirm();
      return (
        <section>
          <button type="button" id="explicit-target">Target</button>
          <button
            type="button"
            onClick={() => {
              void confirm({
                title: "Move focus",
                description: "Explicit focus target",
                confirmText: "Move",
                cancelText: "Cancel",
              }).then((ok) => {
                if (ok) document.getElementById("explicit-target")?.focus();
              });
            }}
          >
            Open move
          </button>
          <button
            type="button"
            onClick={() => {
              void confirm({
                title: "Route change",
                description: "URL changes before close",
                confirmText: "Go",
                cancelText: "Cancel",
              });
            }}
          >
            Open route
          </button>
          {dialog}
        </section>
      );
    }

    render(<ExplicitAndRouteHarness />);
    const moveTrigger = screen.getByRole("button", { name: "Open move" });
    moveTrigger.focus();
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("button", { name: "Move" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Target" })).toHaveFocus());

    const routeTrigger = screen.getByRole("button", { name: "Open route" });
    routeTrigger.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("alertdialog", { name: "Route change" })).toBeInTheDocument();
    try {
      window.history.pushState({}, "", "/other-route");
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
      await new Promise((resolve) => setTimeout(resolve, 20));
      expect(routeTrigger).not.toHaveFocus();
    } finally {
      window.history.replaceState({}, "", originalUrl);
    }
  });

  it("restores focus to the opener inside a parent dialog for nested confirmations", async () => {
    const user = userEvent.setup();

    function NestedHarness() {
      const { confirm, dialog } = useConfirm();
      return (
        <Dialog open onOpenChange={() => {}}>
          <DialogContent>
            <DialogTitle>Parent dialog</DialogTitle>
            <DialogDescription>Contains nested confirm trigger</DialogDescription>
            <button
              type="button"
              onClick={() => {
                void confirm({
                  title: "Discard draft",
                  description: "Confirm discard",
                  cancelText: "Keep editing",
                  confirmText: "Discard",
                });
              }}
            >
              Discard button
            </button>
            {dialog}
          </DialogContent>
        </Dialog>
      );
    }

    render(<NestedHarness />);
    const nestedTrigger = screen.getByRole("button", { name: "Discard button" });
    nestedTrigger.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("alertdialog", { name: "Discard draft" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Keep editing" }));
    await waitFor(() => expect(nestedTrigger).toHaveFocus());
  });
});
