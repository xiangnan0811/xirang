import { describe, expect, it } from "vitest";
import { pageTabClass, pageTabListClass } from "./page-tab";

describe("pageTabClass", () => {
  it("applies underline active styling without solid primary button fill", () => {
    const classes = pageTabClass(true);
    expect(classes).toContain("border-b-2");
    expect(classes).toContain("border-primary");
    expect(classes).toContain("text-foreground");
    expect(classes).not.toContain("bg-primary");
  });

  it("applies muted inactive underline styling", () => {
    const classes = pageTabClass(false);
    expect(classes).toContain("border-b-2");
    expect(classes).toContain("border-transparent");
    expect(classes).toContain("text-muted-foreground");
    expect(classes).not.toContain("border-primary");
  });

  it("merges optional extra classes cleanly", () => {
    const classes = pageTabClass(true, "px-6");
    expect(classes).toContain("px-6");
    expect(classes).not.toContain("px-3.5");
  });

  it("exports a horizontal scrollable underline tablist class", () => {
    expect(pageTabListClass).toContain("border-b");
    expect(pageTabListClass).toContain("overflow-x-auto");
  });
});
