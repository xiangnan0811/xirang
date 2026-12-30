import * as React from "react";
import { MoveHorizontal } from "lucide-react";
import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";

const OVERFLOW_EPSILON = 1;

export interface HorizontalScrollRegionProps
  extends Omit<React.HTMLAttributes<HTMLDivElement>, "role"> {
  /** Landmark role for the scrollable container. Use "group" when already nested inside a named region. */
  role?: "region" | "group";
  /** Surface color behind the table so directional edge gradients blend smoothly in light and dark themes. */
  surface?: "card" | "background";
  /** Classes applied to the outer wrapper containing the optional mobile hint and framed scroller. */
  wrapperClassName?: string;
  /** Classes applied to the relative frame wrapping the scroller and edge gradients (e.g. borders, radius). */
  frameClassName?: string;
  /** Classes applied to the mobile-only swipe hint shown when content overflows horizontally. */
  hintClassName?: string;
}

type OverflowState = {
  left: boolean;
  right: boolean;
};

const NO_OVERFLOW: OverflowState = { left: false, right: false };

function measureOverflow(element: HTMLDivElement): OverflowState {
  const maxScroll = element.scrollWidth - element.clientWidth;
  if (maxScroll <= OVERFLOW_EPSILON) {
    return NO_OVERFLOW;
  }
  return {
    left: element.scrollLeft > OVERFLOW_EPSILON,
    right: element.scrollLeft < maxScroll - OVERFLOW_EPSILON,
  };
}

/**
 * Keyboard-focusable horizontal scroll container for wide tables.
 * Shows directional edge fade gradients only on sides with hidden overflow,
 * and shows a mobile-only swipe hint when the content actually overflows.
 */
export const HorizontalScrollRegion = React.forwardRef<
  HTMLDivElement,
  HorizontalScrollRegionProps
>(function HorizontalScrollRegion(
  {
    role = "region",
    surface = "card",
    tabIndex = 0,
    className,
    wrapperClassName,
    frameClassName,
    hintClassName,
    children,
    ...props
  },
  forwardedRef,
) {
  const { t } = useTranslation();
  const [scrollEl, setScrollEl] = React.useState<HTMLDivElement | null>(null);
  const [overflow, setOverflow] = React.useState<OverflowState>(NO_OVERFLOW);

  const setRefs = React.useCallback(
    (node: HTMLDivElement | null) => {
      setScrollEl(node);
      if (typeof forwardedRef === "function") {
        forwardedRef(node);
      } else if (forwardedRef) {
        forwardedRef.current = node;
      }
    },
    [forwardedRef],
  );

  React.useLayoutEffect(() => {
    if (!scrollEl) return undefined;

    const update = () => {
      const next = measureOverflow(scrollEl);
      setOverflow((current) =>
        current.left === next.left && current.right === next.right ? current : next,
      );
    };

    update();

    scrollEl.addEventListener("scroll", update, { passive: true });
    window.addEventListener("resize", update);

    const resizeObserver =
      typeof ResizeObserver === "undefined" ? null : new ResizeObserver(update);

    const observeContent = () => {
      if (!resizeObserver) return;
      resizeObserver.disconnect();
      resizeObserver.observe(scrollEl);
      for (const child of scrollEl.children) {
        resizeObserver.observe(child);
      }
    };

    observeContent();

    const mutationObserver =
      typeof MutationObserver === "undefined"
        ? null
        : new MutationObserver((mutations) => {
            if (
              mutations.some(
                (mutation) => mutation.type === "childList" && mutation.target === scrollEl,
              )
            ) {
              observeContent();
            }
            update();
          });

    mutationObserver?.observe(scrollEl, {
      childList: true,
      subtree: true,
      characterData: true,
    });

    return () => {
      scrollEl.removeEventListener("scroll", update);
      window.removeEventListener("resize", update);
      resizeObserver?.disconnect();
      mutationObserver?.disconnect();
    };
  }, [scrollEl]);

  const hasOverflow = overflow.left || overflow.right;
  const fromColor = surface === "background" ? "from-background" : "from-card";

  return (
    <div className={cn("min-w-0", wrapperClassName)}>
      {hasOverflow ? (
        <p
          data-scroll-hint=""
          aria-hidden="true"
          className={cn(
            "mb-1.5 flex items-center justify-end gap-1 text-xs text-muted-foreground md:hidden",
            hintClassName,
          )}
        >
          <MoveHorizontal className="size-3.5 shrink-0" aria-hidden="true" />
          <span>{t("common.scrollHorizontallyHint")}</span>
        </p>
      ) : null}
      <div className={cn("relative min-w-0", frameClassName)}>
        <div
          ref={setRefs}
          role={role}
          // Keyboard focus enables native horizontal scrolling with arrow keys.
          tabIndex={tabIndex}
          data-overflow-left={overflow.left ? "true" : undefined}
          data-overflow-right={overflow.right ? "true" : undefined}
          className={cn(
            "peer overflow-x-auto focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring",
            className,
          )}
          {...props}
        >
          {children}
        </div>
        {overflow.left ? (
          <div
            aria-hidden="true"
            data-scroll-edge="left"
            className={cn(
              "pointer-events-none absolute inset-y-0 left-0 w-7 bg-gradient-to-r to-transparent peer-focus-visible:inset-y-0.5 peer-focus-visible:left-0.5",
              fromColor,
            )}
          />
        ) : null}
        {overflow.right ? (
          <div
            aria-hidden="true"
            data-scroll-edge="right"
            className={cn(
              "pointer-events-none absolute inset-y-0 right-0 w-7 bg-gradient-to-l to-transparent peer-focus-visible:inset-y-0.5 peer-focus-visible:right-0.5",
              fromColor,
            )}
          />
        ) : null}
      </div>
    </div>
  );
});
