import { describe, expect, it } from "vitest";
import {
  bindingsMatchReferences,
  completeCredentialBindings,
  inspectComposedCredentialReferences,
  withCredentialBindings,
} from "./config-import-bindings";

function composedExport(version = "3.0") {
  return {
    version,
    data: {
      tasks: [
        { name: "files-only", executor_type: "rsync" },
        {
          name: "nightly-db",
          executor_type: "composed",
          backup_sources: {
            version: 1,
            sources: [
              { id: "app", kind: "files", path: "/srv/app", output: "app" },
              { id: "main", kind: "postgres", credential_id: 9, database: "main", output: "db/main" },
              { id: "audit", kind: "postgres", credential_id: 4, database: "audit", output: "db/audit" },
            ],
          },
        },
        {
          executor_type: " Composed ",
          backup_sources: {
            version: 1,
            sources: [{ id: "main", kind: "postgres", credential_id: 9, database: "reports", output: "db" }],
          },
        },
      ],
    },
  };
}

describe("inspectComposedCredentialReferences", () => {
  it("lists each foreign PostgreSQL credential ID once, sorted, with every source using it", () => {
    expect(inspectComposedCredentialReferences(composedExport())).toEqual({
      status: "ok",
      references: [
        { foreignId: 4, uses: [{ taskIndex: 1, taskName: "nightly-db", sourceId: "audit", database: "audit" }] },
        {
          foreignId: 9,
          uses: [
            { taskIndex: 1, taskName: "nightly-db", sourceId: "main", database: "main" },
            { taskIndex: 2, taskName: null, sourceId: "main", database: "reports" },
          ],
        },
      ],
    });
  });

  it("only reads composed references from version 3.0 exports", () => {
    expect(inspectComposedCredentialReferences(composedExport("2.0"))).toEqual({ status: "ok", references: [] });
    expect(inspectComposedCredentialReferences({ ssh_keys: [] })).toEqual({ status: "ok", references: [] });
  });

  it("reads a bare (unwrapped) v3 payload the way the server does", () => {
    const { version, data } = composedExport();
    const result = inspectComposedCredentialReferences({ version, ...data });
    expect(result.status === "ok" && result.references.map(({ foreignId }) => foreignId)).toEqual([4, 9]);
  });

  it("refuses a file that already carries a bindings map", () => {
    expect(inspectComposedCredentialReferences({ ...composedExport(), backup_source_credential_bindings: { 9: 9 } }))
      .toEqual({ status: "embedded_bindings" });
  });
});

describe("completeCredentialBindings", () => {
  const inspection = inspectComposedCredentialReferences(composedExport());
  const references = inspection.status === "ok" ? inspection.references : [];

  it("never infers a binding from a matching local ID", () => {
    expect(completeCredentialBindings(references, {}, new Set([4, 9]))).toBeNull();
  });

  it("requires a compatible explicit choice for every foreign ID", () => {
    const compatible = new Set([12, 15]);
    expect(completeCredentialBindings(references, { 4: "12" }, compatible)).toBeNull();
    expect(completeCredentialBindings(references, { 4: "12", 9: "3" }, compatible)).toBeNull();
    expect(completeCredentialBindings(references, { 4: "12", 9: "015" }, compatible)).toBeNull();
    expect(completeCredentialBindings(references, { 4: "12", 9: "12" }, compatible)).toEqual({ 4: 12, 9: 12 });
  });
});

describe("request body", () => {
  it("adds the session's choices beside the unmodified export", () => {
    const document = composedExport();
    const snapshot = structuredClone(document);
    const body = withCredentialBindings(document, { 4: 12, 9: 15 });
    expect(body).toEqual({ ...snapshot, backup_source_credential_bindings: { 4: 12, 9: 15 } });
    expect(document).toEqual(snapshot);
    expect(withCredentialBindings(document, null)).toBe(document);
  });

  it("matches bindings to exactly the referenced IDs", () => {
    const inspection = inspectComposedCredentialReferences(composedExport());
    const references = inspection.status === "ok" ? inspection.references : [];
    expect(bindingsMatchReferences({ 4: 1, 9: 2 }, references)).toBe(true);
    expect(bindingsMatchReferences({ 4: 1 }, references)).toBe(false);
    expect(bindingsMatchReferences({ 4: 1, 9: 2, 7: 3 }, references)).toBe(false);
    expect(bindingsMatchReferences(null, [])).toBe(true);
    expect(bindingsMatchReferences({ 4: 1 }, [])).toBe(false);
  });
});
