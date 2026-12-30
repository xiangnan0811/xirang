import "@testing-library/jest-dom/vitest";
import { useRef } from "react";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";

import { AuthProvider } from "@/context/auth-context";
import { useAuth } from "@/context/auth-context.hooks";
import type { AuthRole } from "@/context/auth-context.shared";
import i18n from "@/i18n";
import {
  AUTH_ROLE_KEY,
  AUTH_TOKEN_KEY,
  AUTH_TOTP_ENABLED_KEY,
  AUTH_USER_ID_KEY,
  AUTH_USERNAME_KEY,
  bumpAuthSessionGeneration,
  clearAuthTransitionBarrier,
} from "@/lib/api/core";
import { clearSecurityReturn, type StepUpReturnTarget } from "@/lib/security-return";
import { AccountTab } from "@/pages/settings-page.account";

import { StepUpPrerequisiteNotice } from "./step-up-prerequisite-notice";

vi.mock("@/lib/api/client", () => ({
  apiClient: { recoveryCodesRemaining: vi.fn().mockResolvedValue({ remaining: 8 }) },
}));

vi.mock("@/components/totp-disable-dialog", () => ({ TOTPDisableDialog: () => null }));

// Drives the real provider the way the setup dialog does, without its enrollment requests.
vi.mock("@/components/totp-setup-dialog", () => ({
  TOTPSetupDialog: function ActivationStub() {
    const { beginTOTPActivation, abortTOTPActivation, completeTOTPActivation, login } = useAuth();
    const owner = useRef(0);
    const complete = (id: number, role: AuthRole, token = "new-token") =>
      completeTOTPActivation(owner.current, token, { id, username: "ada", role, totpEnabled: true });
    return (
      <>
        <button type="button" onClick={() => { owner.current = beginTOTPActivation(); }}>begin</button>
        <button type="button" onClick={() => abortTOTPActivation(owner.current)}>invalid code</button>
        <button type="button" onClick={() => complete(7, "admin")}>complete</button>
        <button type="button" onClick={() => complete(7, "admin", "")}>fail to install</button>
        <button type="button" onClick={() => complete(8, "admin")}>complete as another user</button>
        <button type="button" onClick={() => complete(7, "operator")}>complete with another role</button>
        <button type="button" onClick={() => login("other-token", "ada", "admin", 7, false)}>sign in again</button>
        <button type="button" onClick={() => bumpAuthSessionGeneration()}>expire</button>
      </>
    );
  },
}));

const entryId = "d".repeat(64);
const source = `repositoryId=${"a".repeat(32)}&recoveryPointId=${"b".repeat(32)}&entryId=${entryId}`;
const filesHref = `/app/backups/data?${source}&exportJobId=${"f".repeat(32)}`;
const exactHref = `/app/backups/data?${source}&inspectorTab=metadata`;

function Probe() {
  const { pathname, search, state } = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output data-testid="href">{`${pathname}${search}`}</output>
      <output data-testid="state">{JSON.stringify(state)}</output>
      <button type="button" onClick={() => navigate("/app/elsewhere")}>leave</button>
      <button type="button" onClick={() => navigate(-1)}>back</button>
      <button
        type="button"
        onClick={() => navigate("/app/settings?tab=account", { state: { securityReturnTo: "/app/backups/data" } })}
      >
        open account
      </button>
    </>
  );
}

function renderApp(entry = filesHref, returnTarget?: StepUpReturnTarget) {
  sessionStorage.setItem(AUTH_TOKEN_KEY, "old-token");
  sessionStorage.setItem(AUTH_USERNAME_KEY, "ada");
  sessionStorage.setItem(AUTH_ROLE_KEY, "admin");
  sessionStorage.setItem(AUTH_USER_ID_KEY, "7");
  sessionStorage.setItem(AUTH_TOTP_ENABLED_KEY, "false");
  return render(
    <MemoryRouter initialEntries={[entry]}>
      <AuthProvider>
        <Probe />
        <Routes>
          <Route path="/app/settings" element={<AccountTab />} />
          <Route path="*" element={<StepUpPrerequisiteNotice returnTarget={returnTarget} />} />
        </Routes>
      </AuthProvider>
    </MemoryRouter>,
  );
}

const href = () => screen.getByTestId("href").textContent;
const enableLink = () => screen.getByRole("link", { name: i18n.t("stepUp.enableTOTP") });
const returnButton = () => screen.getByRole("button", { name: i18n.t("stepUp.returnToOperation") });

async function clickAll(user: UserEvent, names: readonly string[]) {
  for (const name of names) await user.click(screen.getByRole("button", { name }));
}

describe("StepUpPrerequisiteNotice return", () => {
  beforeEach(() => {
    sessionStorage.clear();
    clearAuthTransitionBarrier();
    clearSecurityReturn();
  });

  afterEach(() => {
    sessionStorage.clear();
    clearAuthTransitionBarrier();
  });

  it("returns once to the exact file after a rejected code and a successful activation, replaying nothing", async () => {
    const user = userEvent.setup();
    renderApp();
    await user.click(enableLink());

    expect(href()).toBe("/app/settings?tab=account");
    expect(screen.getByTestId("state").textContent).toBe(JSON.stringify({ securityReturnTo: "/app/backups/data" }));
    expect(JSON.stringify([{ ...sessionStorage }, { ...localStorage }])).not.toContain(entryId);

    await user.click(screen.getByRole("button", { name: "begin" }));
    expect(returnButton()).toBeDisabled();
    await clickAll(user, ["invalid code", "begin", "complete"]);
    // Success alone never leaves the account page, where the recovery codes are shown.
    expect(href()).toBe("/app/settings?tab=account");

    await user.click(returnButton());
    expect(href()).toBe(exactHref);
    expect(screen.queryByRole("link", { name: i18n.t("stepUp.enableTOTP") })).not.toBeInTheDocument();

    // The account visit was replaced, and a later one has nothing left to return to.
    await clickAll(user, ["back"]);
    expect(href()).toBe(filesHref);
    await clickAll(user, ["open account"]);
    await user.click(returnButton());
    expect(href()).toBe("/app/backups/data");
  });

  it.each([
    ["no activation", []],
    ["a rejected code", ["begin", "invalid code"]],
    ["another user", ["begin", "complete as another user"]],
    ["another role", ["begin", "complete with another role"]],
    ["a new sign-in", ["sign in again", "begin", "complete"]],
    ["an expired session", ["expire", "begin", "complete"]],
    ["an activation interrupted by an expired session", ["begin", "expire", "complete"]],
    ["a session that expired after activation", ["begin", "complete", "expire"]],
    ["a visit that was left", ["leave", "back", "begin", "complete"]],
  ])("offers only the plain page after %s", async (_label, steps) => {
    const user = userEvent.setup();
    renderApp();
    await user.click(enableLink());
    await clickAll(user, steps);

    await user.click(returnButton());
    expect(href()).toBe("/app/backups/data");
  });

  it("offers only the plain page when the activated session could not be installed", async () => {
    const user = userEvent.setup();
    renderApp();
    await user.click(enableLink());
    await clickAll(user, ["begin", "fail to install", i18n.t("common.close")]);

    await user.click(returnButton());
    expect(href()).toBe("/app/backups/data");
  });

  it("remembers nothing for a link opened in another tab", async () => {
    const user = userEvent.setup();
    renderApp();
    // jsdom has no tabs to open; React has handled the click before it reaches the document.
    document.addEventListener("click", (event) => event.preventDefault(), { once: true });
    fireEvent.click(enableLink(), { ctrlKey: true });
    expect(href()).toBe(filesHref);

    await clickAll(user, ["open account", "begin", "complete"]);
    await user.click(returnButton());
    expect(href()).toBe("/app/backups/data");
  });

  it.each([
    ["a named node", "/app/nodes?keyword=nas", { kind: "node", id: 9 }, "/app/nodes?nodeId=9"],
    ["a named SSH key", "/app/ssh-keys?keyword=nas", { kind: "key", id: 4 }, "/app/ssh-keys?keyId=4"],
    ["a page that names nothing", "/app/nodes?keyword=nas", undefined, "/app/nodes"],
  ] as const)("returns to %s after activation", async (_label, entry, returnTarget, expected) => {
    const user = userEvent.setup();
    renderApp(entry, returnTarget);
    await user.click(enableLink());
    await clickAll(user, ["begin", "complete"]);
    await user.click(returnButton());
    expect(href()).toBe(expected);
  });
});
