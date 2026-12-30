import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { I18nextProvider } from "react-i18next";
import i18n, { setLanguage } from "@/i18n";
import { runAxe } from "@/test/a11y-helpers";
import { MorePage } from "./more-page";
import type { UserRecord } from "@/types/domain";

const { useAuthMock } = vi.hoisted(() => ({
  useAuthMock: vi.fn<() => { role: UserRecord["role"] | null }>(() => ({ role: "admin" })),
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => useAuthMock(),
}));

function renderMorePage() {
  return render(
    <I18nextProvider i18n={i18n}>
      <MemoryRouter initialEntries={["/app/more"]}>
        <MorePage />
      </MemoryRouter>
    </I18nextProvider>
  );
}

describe("MorePage", () => {
  beforeEach(() => {
    useAuthMock.mockReturnValue({ role: "admin" });
  });

  afterEach(async () => {
    cleanup();
    await setLanguage("zh");
  });

  it("renders the translated nav.more title, grouped sections, and pinned settings", async () => {
    await setLanguage("zh");
    const { container } = renderMorePage();

    const heading = screen.getByRole("heading", { level: 1 });
    expect(heading).toHaveTextContent("更多");
    expect(heading).not.toHaveTextContent("nav.more");

    const backupSection = screen.getByRole("region", { name: i18n.t("nav.group.backup") });
    const operateSection = screen.getByRole("region", { name: i18n.t("nav.group.operate") });
    const automateSection = screen.getByRole("region", { name: i18n.t("nav.group.automate") });
    const observeSection = screen.getByRole("region", { name: i18n.t("nav.group.observe") });

    expect(screen.getAllByRole("region")).toEqual([
      backupSection,
      operateSection,
      automateSection,
      observeSection,
    ]);
    expect(within(backupSection).getByRole("link", { name: "备份文件" })).toHaveAttribute("href", "/app/backups/data");
    expect(within(backupSection).getByRole("link", { name: "备份概览" })).toHaveAttribute("href", "/app/backups/overview");
    expect(within(backupSection).getByRole("link", { name: "恢复" })).toHaveAttribute("href", "/app/backups/recovery");
    expect(within(operateSection).getByRole("link", { name: i18n.t("nav.sshKeys") })).toHaveAttribute("href", "/app/ssh-keys");
    expect(within(automateSection).getByRole("link", { name: i18n.t("nav.credentials") })).toHaveAttribute("href", "/app/credentials");
    expect(within(automateSection).queryByRole("link", { name: "备份文件" })).not.toBeInTheDocument();
    expect(within(observeSection).getByRole("link", { name: /^操作审计\s*控制台收到的操作请求$/ })).toHaveAttribute("href", "/app/audit");
    expect(within(observeSection).getByRole("link", { name: /^凭据审计\s*凭据何时被使用$/ })).toHaveAttribute("href", "/app/credential-audit");
    expect(within(observeSection).getByRole("link", { name: /^临时授权\s*限时批准的敏感操作$/ })).toHaveAttribute("href", "/app/credential-access-grants");
    expect(screen.getByRole("link", { name: i18n.t("nav.settings") })).toHaveAttribute("href", "/app/settings");
    expect(screen.queryByRole("link", { name: i18n.t("nav.overview") })).not.toBeInTheDocument();

    expect(await runAxe(container)).toHaveNoViolations();
  });

  it("renders translated headings in English and respects viewer visibility", async () => {
    await setLanguage("en");
    useAuthMock.mockReturnValue({ role: "viewer" });
    renderMorePage();

    const heading = screen.getByRole("heading", { level: 1 });
    expect(heading).toHaveTextContent("More");
    expect(heading).not.toHaveTextContent("nav.more");

    const backupSection = screen.getByRole("region", { name: "Backups" });
    expect(screen.getAllByRole("region")).toEqual([
      backupSection,
      screen.getByRole("region", { name: "Operate" }),
      screen.getByRole("region", { name: "Automate" }),
      screen.getByRole("region", { name: "Observe" }),
    ]);
    expect(within(backupSection).getByRole("link", { name: "Backup Overview" })).toHaveAttribute("href", "/app/backups/overview");
    expect(within(backupSection).getByRole("link", { name: "Recovery" })).toHaveAttribute("href", "/app/backups/recovery");
    expect(within(backupSection).queryByRole("link", { name: "Backup Files" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Credentials" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Audit/ })).not.toBeInTheDocument();
  });
});