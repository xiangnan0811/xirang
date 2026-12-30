import "@testing-library/jest-dom/vitest";
import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { createMemoryRouter, MemoryRouter, RouterProvider } from "react-router-dom";
import { I18nextProvider } from "react-i18next";
import i18n from "@/i18n";
import { AppRouter } from "@/router";
import { NotFoundPage } from "./not-found-page";

describe("NotFoundPage", () => {
  it("gives the route outside the app shell its own main landmark", async () => {
    const router = createMemoryRouter(AppRouter.routes, { initialEntries: ["/this-does-not-exist"] });
    render(<RouterProvider router={router} />);

    const heading = await screen.findByRole("heading", { level: 1 });
    expect(screen.getAllByRole("main")).toHaveLength(1);
    expect(screen.getByRole("main")).toContainElement(heading);
    expect(router.state.location.pathname).toBe("/this-does-not-exist");
  });

  it("renders one heading and a home link without redirecting", () => {
    render(
      <I18nextProvider i18n={i18n}>
        <MemoryRouter initialEntries={["/this-does-not-exist"]}>
          <NotFoundPage />
        </MemoryRouter>
      </I18nextProvider>,
    );

    // The app shell already provides the main landmark for its own 404 route.
    expect(screen.queryByRole("main")).not.toBeInTheDocument();
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent(/Page not found|页面不存在/);
    expect(screen.getByRole("link", { name: /Back to Overview|返回概览/ })).toHaveAttribute(
      "href",
      "/app/overview",
    );
  });
});
