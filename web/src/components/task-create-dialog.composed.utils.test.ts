import { describe, expect, it } from "vitest";
import {
  draftsToConfig,
  hasComposedErrors,
  newSourceDraft,
  sourcesToDrafts,
  validateComposedSources,
  type ComposedSourceDraft,
} from "./task-create-dialog.composed.utils";
import type { AppCredential } from "@/types/domain";

function draft(patch: Partial<ComposedSourceDraft> & Pick<ComposedSourceDraft, "id" | "kind">): ComposedSourceDraft {
  return { path: "", output: "", excludes: "", credentialId: "", database: "", ...patch };
}

const credential = (id: number, type: string): AppCredential => ({
  id,
  name: `cred-${id}`,
  type,
  description: "",
  config: {},
  hasPassword: true,
  referenceCount: 0,
  createdAt: "",
  updatedAt: "",
});

describe("composed source validation", () => {
  it("accepts a typical files + sqlite replacement + postgres set and builds the closed config", () => {
    const rows = [
      draft({ id: "files-1", kind: "files", path: "/srv/app", output: "files/app", excludes: "*.tmp\n\n cache/ \n" }),
      draft({ id: "sqlite-1", kind: "sqlite", path: "/srv/app/data/app.db", output: "files/app/data/app.db" }),
      draft({ id: "postgres-1", kind: "postgres", credentialId: "4", database: " app ", output: "postgres/app.sql" }),
    ];
    const validation = validateComposedSources(rows, [credential(4, "docker-postgres")]);
    expect(hasComposedErrors(validation)).toBe(false);
    expect(draftsToConfig(rows)).toEqual({
      version: 1,
      sources: [
        { id: "files-1", kind: "files", path: "/srv/app", output: "files/app", excludes: ["*.tmp", " cache/ "] },
        { id: "sqlite-1", kind: "sqlite", path: "/srv/app/data/app.db", output: "files/app/data/app.db" },
        { id: "postgres-1", kind: "postgres", credentialId: 4, database: "app", output: "postgres/app.sql" },
      ],
    });
  });

  it("requires at least one source", () => {
    expect(validateComposedSources([], null).listError).toBe("composedSources.errors.sourcesRequired");
  });

  it.each([
    ["relative path", { path: "srv/app" }, "path", "composedSources.errors.pathInvalid"],
    ["trailing slash", { path: "/srv/app/" }, "path", "composedSources.errors.pathInvalid"],
    ["dot-dot path", { path: "/srv/../etc" }, "path", "composedSources.errors.pathInvalid"],
    ["absolute output", { output: "/files" }, "output", "composedSources.errors.outputInvalid"],
    ["dot output part", { output: "files/./app" }, "output", "composedSources.errors.outputInvalid"],
    ["reserved output", { output: ".xirang-sources.json" }, "output", "composedSources.errors.outputReserved"],
    ["empty output", { output: "  " }, "output", "composedSources.errors.outputRequired"],
  ])("rejects files %s", (_label, patch, field, key) => {
    const row = draft({ id: "files-1", kind: "files", path: "/srv/app", output: "files/app", ...patch });
    const validation = validateComposedSources([row], null);
    expect(validation.sourceErrors["files-1"]?.[field as "path" | "output"]).toBe(key);
  });

  it("allows / for files but not for sqlite", () => {
    const files = draft({ id: "files-1", kind: "files", path: "/", output: "root" });
    const sqlite = draft({ id: "sqlite-1", kind: "sqlite", path: "/", output: "db" });
    const validation = validateComposedSources([files, sqlite], null);
    expect(validation.sourceErrors["files-1"]).toBeUndefined();
    expect(validation.sourceErrors["sqlite-1"]?.path).toBe("composedSources.errors.sqlitePathRoot");
  });

  it("rejects overlapping outputs except a sqlite replacement at its own relative location", () => {
    const files = draft({ id: "files-1", kind: "files", path: "/srv/app", output: "files/app" });
    const misplaced = draft({ id: "sqlite-1", kind: "sqlite", path: "/srv/app/app.db", output: "files/app/other.db" });
    const nested = draft({ id: "files-2", kind: "files", path: "/srv/other", output: "files/app/other" });
    const validation = validateComposedSources([files, misplaced, nested], null);
    expect(validation.sourceErrors["sqlite-1"]?.output).toBe("composedSources.errors.outputOverlap");
    expect(validation.sourceErrors["files-2"]?.output).toBe("composedSources.errors.outputOverlap");
  });

  it("enforces exclude count and byte length", () => {
    const tooMany = draft({
      id: "files-1", kind: "files", path: "/a", output: "a",
      excludes: Array.from({ length: 257 }, (_, i) => `p${i}`).join("\n"),
    });
    const tooLong = draft({ id: "files-2", kind: "files", path: "/b", output: "b", excludes: "é".repeat(2049) });
    const validation = validateComposedSources([tooMany, tooLong], null);
    expect(validation.sourceErrors["files-1"]?.excludes).toBe("composedSources.errors.tooManyExcludes");
    expect(validation.sourceErrors["files-2"]?.excludes).toBe("composedSources.errors.excludeTooLong");
  });

  it("requires a postgres-type credential and database", () => {
    const missing = draft({ id: "postgres-1", kind: "postgres", output: "pg" });
    const wrongType = draft({ id: "postgres-2", kind: "postgres", credentialId: "5", database: "app", output: "pg2" });
    const validation = validateComposedSources([missing, wrongType], [credential(5, "mysql")]);
    expect(validation.sourceErrors["postgres-1"]).toEqual({
      credentialId: "composedSources.errors.credentialRequired",
      database: "composedSources.errors.databaseRequired",
    });
    expect(validation.sourceErrors["postgres-2"]?.credentialId).toBe("composedSources.errors.credentialUnsupported");
  });

  it("caps the source count at 128", () => {
    const rows = Array.from({ length: 129 }, (_, i) => draft({ id: `files-${i + 1}`, kind: "files", path: `/d${i}`, output: `o${i}` }));
    expect(validateComposedSources(rows, null).listError).toBe("composedSources.errors.tooManySources");
  });
});

describe("composed source drafts", () => {
  it("allocates unused contract-valid IDs and distinct outputs per kind", () => {
    const first = newSourceDraft("files", []);
    const second = newSourceDraft("files", [first]);
    expect(first.id).toBe("files-1");
    expect(second.id).toBe("files-2");
    expect(second.output).not.toBe(first.output);
    expect(newSourceDraft("postgres", [first]).id).toBe("postgres-1");
  });

  it("round-trips saved sources without leaking kind-foreign fields", () => {
    const config = {
      version: 1 as const,
      sources: [
        { id: "postgres-1", kind: "postgres" as const, credentialId: 9, database: "db", output: "pg" },
        { id: "files-1", kind: "files" as const, path: "/a", output: "a", excludes: ["x", "y"] },
      ],
    };
    const drafts = sourcesToDrafts(config);
    expect(drafts[0]).toMatchObject({ path: "", excludes: "", credentialId: "9" });
    expect(drafts[1]).toMatchObject({ excludes: "x\ny", credentialId: "", database: "" });
    expect(draftsToConfig(drafts)).toEqual(config);
    expect(sourcesToDrafts(null)).toEqual([]);
  });
});
