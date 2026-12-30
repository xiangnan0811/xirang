import "@testing-library/jest-dom/vitest";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nextProvider } from "react-i18next";
import i18n from "@/i18n";
import { apiClient } from "@/lib/api/client";
import { TOTPDisableDialog } from "./totp-disable-dialog";

describe("TOTPDisableDialog focus restoration", () => {
  beforeEach(() => {
    vi.spyOn(apiClient, "totpDisable").mockResolvedValue({ message: "ok" } as never);
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  function renderControlled() {
    function Harness() {
      const [open, setOpen] = useState(false);
      const [enabled, setEnabled] = useState(true);
      return (
        <I18nextProvider i18n={i18n}>
          <section>
            <div className="flex items-center gap-3">
              {enabled ? (
                <button type="button" onClick={() => setOpen(true)}>
                  Disable 2FA
                </button>
              ) : (
                <button type="button">Enable 2FA</button>
              )}
            </div>
            <TOTPDisableDialog
              open={open}
              onOpenChange={setOpen}
              token="test-token"
              onSuccess={() => setEnabled(false)}
            />
          </section>
        </I18nextProvider>
      );
    }

    return render(<Harness />);
  }

  it.each(["escape", "cancel"] as const)("restores focus to the opener button on %s", async (dismiss) => {
    const user = userEvent.setup();
    renderControlled();

    const trigger = screen.getByRole("button", { name: "Disable 2FA" });
    trigger.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("dialog")).toBeInTheDocument();

    if (dismiss === "escape") {
      await user.keyboard("{Escape}");
    } else {
      await user.click(screen.getByRole("button", { name: /^取消$|^Cancel$/ }));
    }

    await waitFor(() => expect(trigger).toHaveFocus());
  });

  it("moves focus to the replacement Enable 2FA button after disable succeeds and removes the opener", async () => {
    const user = userEvent.setup();
    renderControlled();

    const trigger = screen.getByRole("button", { name: "Disable 2FA" });
    trigger.focus();
    await user.keyboard("{Enter}");
    const dialog = await screen.findByRole("dialog");

    await user.type(within(dialog).getByLabelText(/账号密码|Account password/i), "secret-password");
    await user.type(within(dialog).getByLabelText(/验证码|Verification code/i), "123456");
    await user.click(within(dialog).getByRole("button", { name: /禁用两步验证|Disable 2FA/i }));

    await waitFor(() => expect(screen.queryByRole("button", { name: "Disable 2FA" })).not.toBeInTheDocument());
    await waitFor(() => expect(screen.getByRole("button", { name: "Enable 2FA" })).toHaveFocus());
  });
});
