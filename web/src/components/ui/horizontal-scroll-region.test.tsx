import "@testing-library/jest-dom/vitest";
import { createRef } from "react";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n, { setLanguage } from "@/i18n";
import { runAxe } from "@/test/a11y-helpers";
import { HorizontalScrollRegion } from "./horizontal-scroll-region";

type BoxMetrics = {
  scrollWidth: number;
  clientWidth: number;
  scrollLeft: number;
};

type SavedDescriptor = {
  target: object;
  key: keyof BoxMetrics;
  descriptor: PropertyDescriptor | undefined;
};

class MockResizeObserver {
  static instances: MockResizeObserver[] = [];
  observed: Element[] = [];
  disconnect = vi.fn(() => {
    this.observed = [];
  });
  observe = vi.fn((target: Element) => {
    this.observed.push(target);
  });
  unobserve = vi.fn((target: Element) => {
    this.observed = this.observed.filter((item) => item !== target);
  });
  private readonly callback: ResizeObserverCallback;

  constructor(callback: ResizeObserverCallback) {
    this.callback = callback;
    MockResizeObserver.instances.push(this);
  }

  trigger() {
    this.callback([], this as unknown as ResizeObserver);
  }
}

class MockMutationObserver {
  static instances: MockMutationObserver[] = [];
  observe = vi.fn();
  disconnect = vi.fn();
  takeRecords = vi.fn(() => []);
  private readonly callback: MutationCallback;

  constructor(callback: MutationCallback) {
    this.callback = callback;
    MockMutationObserver.instances.push(this);
  }

  trigger(records: Array<Partial<MutationRecord>>) {
    this.callback(records as MutationRecord[], this as unknown as MutationObserver);
  }
}

const savedDescriptors: SavedDescriptor[] = [];

function stubScrollMetrics(metrics: BoxMetrics) {
  const keys: Array<keyof BoxMetrics> = ["scrollWidth", "clientWidth", "scrollLeft"];
  for (const key of keys) {
    const descriptor = Object.getOwnPropertyDescriptor(Element.prototype, key);
    savedDescriptors.push({ target: Element.prototype, key, descriptor });
    Object.defineProperty(Element.prototype, key, {
      configurable: true,
      get() {
        const role = this.getAttribute?.("role");
        if (role === "region" || role === "group") {
          return metrics[key];
        }
        return descriptor?.get ? descriptor.get.call(this) : 0;
      },
      set(value: number) {
        const role = this.getAttribute?.("role");
        if (role === "region" || role === "group") {
          metrics[key] = value;
          return;
        }
        descriptor?.set?.call(this, value);
      },
    });
  }
}

function restoreScrollMetrics() {
  while (savedDescriptors.length > 0) {
    const { target, key, descriptor } = savedDescriptors.pop()!;
    if (descriptor) {
      Object.defineProperty(target, key, descriptor);
    } else {
      delete (target as Record<string, unknown>)[key];
    }
  }
}

describe("HorizontalScrollRegion", () => {
  beforeEach(async () => {
    MockResizeObserver.instances = [];
    MockMutationObserver.instances = [];
    vi.stubGlobal("ResizeObserver", MockResizeObserver);
    vi.stubGlobal("MutationObserver", MockMutationObserver);
    await setLanguage("zh");
  });

  afterEach(async () => {
    cleanup();
    restoreScrollMetrics();
    vi.unstubAllGlobals();
    await setLanguage("zh");
  });

  it("hides edge gradients and mobile hint when content fits", async () => {
    stubScrollMetrics({ scrollWidth: 320, clientWidth: 320, scrollLeft: 0 });

    const { container } = render(
      <HorizontalScrollRegion aria-label="宽表">
        <table>
          <tbody>
            <tr>
              <td>ok</td>
            </tr>
          </tbody>
        </table>
      </HorizontalScrollRegion>,
    );

    const region = screen.getByRole("region", { name: "宽表" });
    expect(region).toHaveAttribute("tabindex", "0");
    expect(container.querySelector('[data-scroll-edge="left"]')).not.toBeInTheDocument();
    expect(container.querySelector('[data-scroll-edge="right"]')).not.toBeInTheDocument();
    expect(container.querySelector("[data-scroll-hint]")).not.toBeInTheDocument();
    expect(await runAxe(container)).toHaveNoViolations();
  });

  it("updates directional edge gradients and mobile hint across scroll positions", async () => {
    const metrics: BoxMetrics = { scrollWidth: 640, clientWidth: 320, scrollLeft: 0 };
    stubScrollMetrics(metrics);

    const { container } = render(
      <HorizontalScrollRegion aria-label="最近任务" surface="background">
        <table>
          <tbody>
            <tr>
              <td>row</td>
            </tr>
          </tbody>
        </table>
      </HorizontalScrollRegion>,
    );

    const region = screen.getByRole("region", { name: "最近任务" });
    expect(container.querySelector('[data-scroll-edge="left"]')).not.toBeInTheDocument();
    const rightEdge = container.querySelector('[data-scroll-edge="right"]');
    expect(rightEdge).toBeInTheDocument();
    expect(rightEdge).toHaveClass("from-background");
    expect(region).toHaveAttribute("data-overflow-right", "true");
    expect(region).not.toHaveAttribute("data-overflow-left");

    const hint = container.querySelector("[data-scroll-hint]");
    expect(hint).toHaveTextContent(i18n.t("common.scrollHorizontallyHint"));
    expect(hint).toHaveClass("md:hidden");
    expect(await runAxe(container)).toHaveNoViolations();

    // Scroll to the middle: both sides overflow.
    act(() => {
      metrics.scrollLeft = 160;
      fireEvent.scroll(region);
    });
    expect(container.querySelector('[data-scroll-edge="left"]')).toHaveClass("from-background");
    expect(container.querySelector('[data-scroll-edge="right"]')).toHaveClass("from-background");
    expect(region).toHaveAttribute("data-overflow-left", "true");
    expect(region).toHaveAttribute("data-overflow-right", "true");

    // Scroll to the right end (within 1px sub-pixel epsilon): only left side overflows.
    act(() => {
      metrics.scrollLeft = 319.5;
      fireEvent.scroll(region);
    });
    expect(container.querySelector('[data-scroll-edge="left"]')).toBeInTheDocument();
    expect(container.querySelector('[data-scroll-edge="right"]')).not.toBeInTheDocument();
    expect(region).toHaveAttribute("data-overflow-left", "true");
    expect(region).not.toHaveAttribute("data-overflow-right");

    // Language switch updates the mobile hint copy.
    await act(async () => setLanguage("en"));
    expect(container.querySelector("[data-scroll-hint]")).toHaveTextContent(
      "Swipe left or right to see more",
    );
  });

  it("reacts to resize and direct-child mutations, and cleans up observers and listeners on unmount", () => {
    const metrics: BoxMetrics = { scrollWidth: 300, clientWidth: 300, scrollLeft: 0 };
    stubScrollMetrics(metrics);

    const ref = createRef<HTMLDivElement>();
    const addWindowListener = vi.spyOn(window, "addEventListener");
    const removeWindowListener = vi.spyOn(window, "removeEventListener");

    const { container, unmount } = render(
      <HorizontalScrollRegion ref={ref} role="group" aria-label="备份列表">
        <table>
          <tbody>
            <tr>
              <td>initial</td>
            </tr>
          </tbody>
        </table>
      </HorizontalScrollRegion>,
    );

    const group = screen.getByRole("group", { name: "备份列表" });
    expect(ref.current).toBe(group);
    expect(container.querySelector('[data-scroll-edge="right"]')).not.toBeInTheDocument();

    const resizeObserver = MockResizeObserver.instances[0];
    const mutationObserver = MockMutationObserver.instances[0];
    expect(resizeObserver.observed).toContain(group);
    expect(resizeObserver.observed).toContain(group.firstElementChild!);

    const removeElListener = vi.spyOn(group, "removeEventListener");

    // Content widens: right edge and mobile hint appear.
    act(() => {
      metrics.scrollWidth = 560;
      resizeObserver.trigger();
    });
    expect(container.querySelector('[data-scroll-edge="right"]')).toBeInTheDocument();
    expect(container.querySelector("[data-scroll-hint]")).toBeInTheDocument();

    // Direct child replacement re-syncs ResizeObserver targets and re-measures.
    resizeObserver.disconnect.mockClear();
    act(() => {
      metrics.scrollWidth = 300;
      mutationObserver.trigger([{ type: "childList", target: group }]);
    });
    expect(resizeObserver.disconnect).toHaveBeenCalledTimes(1);
    expect(container.querySelector('[data-scroll-edge="right"]')).not.toBeInTheDocument();
    expect(container.querySelector("[data-scroll-hint]")).not.toBeInTheDocument();

    // Window resize also updates overflow state.
    act(() => {
      metrics.scrollWidth = 600;
      fireEvent(window, new Event("resize"));
    });
    expect(container.querySelector('[data-scroll-edge="right"]')).toBeInTheDocument();

    expect(addWindowListener).toHaveBeenCalledWith("resize", expect.any(Function));

    resizeObserver.disconnect.mockClear();
    unmount();
    expect(resizeObserver.disconnect).toHaveBeenCalledTimes(1);
    expect(mutationObserver.disconnect).toHaveBeenCalledTimes(1);
    expect(removeElListener).toHaveBeenCalledWith("scroll", expect.any(Function));
    expect(removeWindowListener).toHaveBeenCalledWith("resize", expect.any(Function));

    addWindowListener.mockRestore();
    removeWindowListener.mockRestore();
  });

  it("retains keyboard focusability and leaves native arrow-key scrolling unblocked", async () => {
    const user = userEvent.setup();
    render(
      <HorizontalScrollRegion aria-label="静默规则">
        <table>
          <tbody>
            <tr>
              <td>rule</td>
            </tr>
          </tbody>
        </table>
      </HorizontalScrollRegion>,
    );

    const region = screen.getByRole("region", { name: "静默规则" });
    await user.tab();
    expect(region).toHaveFocus();

    const rightEvent = new KeyboardEvent("keydown", { key: "ArrowRight", cancelable: true, bubbles: true });
    const leftEvent = new KeyboardEvent("keydown", { key: "ArrowLeft", cancelable: true, bubbles: true });
    expect(region.dispatchEvent(rightEvent)).toBe(true);
    expect(region.dispatchEvent(leftEvent)).toBe(true);
  });
});
