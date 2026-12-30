import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { Button } from "../button";

describe("Button", () => {
  it("renders children", () => {
    render(<Button>Save</Button>);
    expect(screen.getByRole("button", { name: "Save" })).toBeDefined();
  });

  it("is disabled when disabled prop is set", () => {
    render(<Button disabled>Disabled</Button>);
    expect(screen.getByRole("button")).toHaveProperty("disabled", true);
  });

  it("is disabled when loading prop is set", () => {
    render(<Button loading>Loading</Button>);
    expect(screen.getByRole("button")).toHaveProperty("disabled", true);
  });

  it("renders destructive variant without error", () => {
    render(<Button variant="destructive">Delete</Button>);
    expect(screen.getByRole("button", { name: "Delete" })).toBeDefined();
  });

  it("renders asChild with a single slotted child", () => {
    render(
      <Button asChild shape="pill">
        <a href="/tasks">Configure backup task</a>
      </Button>
    );

    expect(screen.getByRole("link", { name: "Configure backup task" })).toHaveAttribute("href", "/tasks");
  });

  it("uses solid primary background with neutral shadow instead of gradient or colored glow", () => {
    render(<Button>Confirm</Button>);
    const button = screen.getByRole("button", { name: "Confirm" });
    expect(button.className).toContain("bg-primary");
    expect(button.className).not.toContain("bg-gradient-to-b");
    expect(button.className).not.toContain("hover:shadow-[0_6px_20px");
  });
});
