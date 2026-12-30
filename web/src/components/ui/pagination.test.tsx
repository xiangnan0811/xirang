import "@testing-library/jest-dom/vitest";
import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nextProvider } from "react-i18next";
import i18n, { setLanguage } from "@/i18n";
import { Pagination } from "./pagination";

describe("Pagination", () => {
  afterEach(async () => {
    await setLanguage("zh");
  });

  it("renders nothing when total is 0", () => {
    const { container } = render(
      <I18nextProvider i18n={i18n}>
        <Pagination page={1} pageSize={20} total={0} onPageChange={vi.fn()} />
      </I18nextProvider>
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("hides prev/next buttons on a single page while keeping total and page-size selector", async () => {
    await setLanguage("zh");
    const onPageSizeChange = vi.fn();
    render(
      <I18nextProvider i18n={i18n}>
        <Pagination
          page={1}
          pageSize={20}
          total={12}
          onPageChange={vi.fn()}
          onPageSizeChange={onPageSizeChange}
        />
      </I18nextProvider>
    );

    expect(screen.getByRole("navigation", { name: "分页导航" })).toBeInTheDocument();
    expect(screen.getByText("第 1 页 · 共 12 条")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "每页 20 条" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "首页" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "上一页" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "下一页" })).not.toBeInTheDocument();
  });

  it("omits the first-page button on page 1 and jumps directly to page 1 from later pages", async () => {
    const user = userEvent.setup();
    const onPageChange = vi.fn();
    await setLanguage("zh");
    const { rerender } = render(
      <I18nextProvider i18n={i18n}>
        <Pagination page={1} pageSize={20} total={65} onPageChange={onPageChange} />
      </I18nextProvider>
    );

    expect(screen.queryByRole("button", { name: "首页" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "上一页" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "下一页" })).toBeEnabled();

    rerender(
      <I18nextProvider i18n={i18n}>
        <Pagination page={3} pageSize={20} total={65} onPageChange={onPageChange} />
      </I18nextProvider>
    );

    const first = screen.getByRole("button", { name: "首页" });
    const prev = screen.getByRole("button", { name: "上一页" });
    const next = screen.getByRole("button", { name: "下一页" });
    expect(first).toBeEnabled();
    expect(prev).toBeEnabled();
    expect(next).toBeEnabled();

    await user.click(first);
    await user.click(prev);
    await user.click(next);
    expect(onPageChange).toHaveBeenNthCalledWith(1, 1);
    expect(onPageChange).toHaveBeenNthCalledWith(2, 2);
    expect(onPageChange).toHaveBeenNthCalledWith(3, 4);

    rerender(
      <I18nextProvider i18n={i18n}>
        <Pagination page={3} pageSize={20} total={65} loading onPageChange={onPageChange} />
      </I18nextProvider>
    );
    expect(screen.getByRole("button", { name: "首页" })).toBeDisabled();
  });

  it("renders localized landmark label and working page buttons across multiple pages", async () => {
    const user = userEvent.setup();
    const onPageChange = vi.fn();
    await setLanguage("en");
    render(
      <I18nextProvider i18n={i18n}>
        <Pagination page={2} pageSize={20} total={45} onPageChange={onPageChange} />
      </I18nextProvider>
    );

    expect(screen.getByRole("navigation", { name: "Pagination" })).toBeInTheDocument();
    const first = screen.getByRole("button", { name: "First page" });
    const prev = screen.getByRole("button", { name: "Previous page" });
    const next = screen.getByRole("button", { name: "Next page" });
    expect(first).toBeEnabled();
    expect(prev).toBeEnabled();
    expect(next).toBeEnabled();

    await user.click(first);
    await user.click(prev);
    await user.click(next);
    expect(onPageChange).toHaveBeenNthCalledWith(1, 1);
    expect(onPageChange).toHaveBeenNthCalledWith(2, 1);
    expect(onPageChange).toHaveBeenNthCalledWith(3, 3);
  });
});
