import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router-dom";
import userEvent from "@testing-library/user-event";
import { setLanguage } from "@/i18n";
import { OverviewHero } from "./overview-page.hero";

const authRef: {
  current: {
    token: string | null;
    role: "admin" | "operator" | "viewer" | null;
    authTransitioning?: boolean;
  };
} = {
  current: { token: "test-token", role: "admin", authTransitioning: false },
};

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => authRef.current,
}));

function LocationProbe() {
  const location = useLocation();
  return (
    <div data-testid="location-probe">
      {location.pathname}|{JSON.stringify(location.state)}
    </div>
  );
}

describe("OverviewHero", () => {
  beforeEach(async () => {
    authRef.current = { token: "test-token", role: "admin", authTransitioning: false };
    await setLanguage("zh");
  });

  afterEach(async () => {
    cleanup();
    await setLanguage("zh");
  });

  it.each(["admin", "operator"] as const)("shows primary create link and secondary health link for %s", async (role) => {
    authRef.current = { token: `${role}-token`, role, authTransitioning: false };
    const user = userEvent.setup();

    render(
      <MemoryRouter initialEntries={["/app/overview"]}>
        <OverviewHero username="alice" />
        <LocationProbe />
      </MemoryRouter>,
    );

    const createLink = screen.getByRole("link", { name: "新建备份任务" });
    const healthLink = screen.getByRole("link", { name: "备份健康" });
    expect(createLink).toHaveAttribute("href", "/app/tasks");
    expect(healthLink).toHaveAttribute("href", "/app/backups/overview");
    expect(createLink.compareDocumentPosition(healthLink) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByRole("link", { name: "查找备份文件" })).toHaveAttribute("href", "/app/backups/data");

    await user.click(createLink);
    expect(screen.getByTestId("location-probe")).toHaveTextContent('/app/tasks|{"openCreateTask":true}');
  });

  it("uses New backup task label in English", async () => {
    await setLanguage("en");

    render(
      <MemoryRouter initialEntries={["/app/overview"]}>
        <OverviewHero username="alice" />
      </MemoryRouter>,
    );

    expect(screen.getByRole("link", { name: "New backup task" })).toHaveAttribute("href", "/app/tasks");
    expect(screen.getByRole("link", { name: "Backup Health" })).toHaveAttribute("href", "/app/backups/overview");
  });

  it.each([
    ["viewer", { token: "viewer-token", role: "viewer" as const, authTransitioning: false }],
    ["missing token", { token: null, role: "admin" as const, authTransitioning: false }],
    ["null role", { token: "test-token", role: null, authTransitioning: false }],
    ["transitioning session", { token: "test-token", role: "admin" as const, authTransitioning: true }],
  ])("hides create link for %s while keeping Backup Health", (_label, auth) => {
    authRef.current = auth;

    render(
      <MemoryRouter initialEntries={["/app/overview"]}>
        <OverviewHero username="alice" />
      </MemoryRouter>,
    );

    expect(screen.queryByRole("link", { name: /新建备份任务|New backup task/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "查找备份文件" })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "备份健康" })).toHaveAttribute("href", "/app/backups/overview");
  });
});
