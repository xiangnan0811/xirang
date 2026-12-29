import { closeSync, openSync, writeSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import type { FullConfig, FullResult, Reporter, Suite, TestCase, TestResult } from "@playwright/test/reporter";

// Safe run evidence for scripts/run-e2e-evidence.mjs. The runner binds one
// native --list inventory and one execution of the same candidate, config and
// selection; this reporter records only what both need: stable test identity,
// project, retry index, status, expected status, safe first-failure diagnostics
// and run completion. It never records error text, raw annotations, stdout/stderr, attachments, DOM, requests
// or traces. Writes nothing unless the runner names a fresh evidence file.
export const evidenceFileVariable = "XIRANG_E2E_EVIDENCE_FILE";

const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

export type EvidenceIdentity = { id: string; project: string; file: string; title: string[] };
// Reporter-specific allowlisted facts; only fixed vocabulary, numbers and
// already redacted source locations may be placed here.
export type EvidenceDetail = Readonly<Record<string, string | number | readonly string[]>>;
type EvidenceRecord =
  | { type: "begin"; schemaVersion: 1; config: string; list: boolean; playwright: string; projects: { name: string; retries: number }[]; tests: EvidenceIdentity[] }
  | { type: "testBegin"; id: string; retry: number }
  | { type: "testEnd"; id: string; retry: number; status: TestResult["status"]; expectedStatus: TestCase["expectedStatus"]; detail?: EvidenceDetail }
  | { type: "runnerError" }
  | { type: "end"; status: FullResult["status"] };

function webRelative(file: string): string {
  return path.relative(web, file).split(path.sep).join("/");
}

export class RunEvidence {
  private readonly file = process.env[evidenceFileVariable] ?? "";
  private descriptor: number | undefined;

  constructor() {
    if (this.file !== "" && !path.isAbsolute(this.file)) throw new Error(`${evidenceFileVariable} must be an absolute path`);
  }

  // Runner errors can precede onBegin, so the exclusive file opens on first use.
  // writeSync may accept fewer bytes than given; loop so every record is whole.
  private write(record: EvidenceRecord): void {
    if (this.file === "") return;
    this.descriptor ??= openSync(this.file, "wx", 0o600);
    const bytes = Buffer.from(`${JSON.stringify(record)}\n`, "utf8");
    for (let offset = 0; offset < bytes.length;) offset += writeSync(this.descriptor, bytes, offset);
  }

  onBegin(config: FullConfig, suite: Suite): void {
    this.write({
      type: "begin",
      schemaVersion: 1,
      config: webRelative(config.configFile ?? ""),
      list: process.argv.includes("--list"),
      playwright: config.version,
      projects: config.projects.map(project => ({ name: project.name, retries: project.retries })),
      // titlePath() is ["", project, file, ...describes, title].
      tests: suite.allTests().map(test => ({ id: test.id, project: test.parent.project()?.name ?? "", file: webRelative(test.location.file), title: test.titlePath().slice(3) })),
    });
  }

  onTestBegin(test: TestCase, result: TestResult): void {
    this.write({ type: "testBegin", id: test.id, retry: result.retry });
  }

  onTestEnd(test: TestCase, result: TestResult, detail?: EvidenceDetail): void {
    this.write({ type: "testEnd", id: test.id, retry: result.retry, status: result.status, expectedStatus: test.expectedStatus, ...(detail ? { detail } : {}) });
  }

  onError(): void {
    this.write({ type: "runnerError" });
  }

  onEnd(result: FullResult): void {
    this.write({ type: "end", status: result.status });
    if (this.descriptor !== undefined) closeSync(this.descriptor);
    this.descriptor = undefined;
  }
}

const stages = {
  "recovery-prepare": true, "recovery-retire": true, "recovery-reselect": true, "recovery-confirm": true,
  "recovery-reopen": true, "recovery-reload": true, "recovery-resume": true,
  "repair-open": true, "repair-old-copy": true, "repair-submit": true, "repair-resume": true, "repair-report": true,
  "download-prepare": true, "download-dismiss": true, "download-cancel-proof": true, "download-archive": true,
  "download-retry": true, "download-retry-proof": true, "download-retry-response": true, "download-retry-save": true,
  "download-repeat": true, "download-repeat-proof": true, "download-repeat-response": true, "download-repeat-save": true,
  "download-repeat-archive": true,
};

export function markEvidenceStage(info: { annotations: { type: string; description?: string }[] }, description: keyof typeof stages): void {
  info.annotations.push({ type: "evidence-stage", description });
}

// Only emit a line in the already identified test file. Playwright step titles,
// error stacks and arbitrary paths may contain credentials or response data.
function firstFailure(test: TestCase, result: TestResult): EvidenceDetail | undefined {
  if (result.retry !== 0 || (result.status !== "failed" && result.status !== "timedOut")) return;
  const detail: Record<string, string | number> = {};
  const stage = result.annotations?.findLast(annotation => annotation.type === "evidence-stage")?.description;
  if (stage && Object.hasOwn(stages, stage)) detail.stage = stage;
  if (Number.isSafeInteger(result.duration) && result.duration >= 0) detail.durationMs = result.duration;
  let location = result.error?.location;
  // Parallel waits registered earlier can fail during teardown. Compare the
  // primary error in memory only, never copying stack content into evidence.
  const primaryStack = result.error?.stack;
  let steps = result.steps;
  while (steps?.length) {
    const failed = steps.find(step => primaryStack && step.error?.stack === primaryStack)
      ?? steps.find(step => step.error || step.duration < 0);
    if (!failed) break;
    detail.category = ["expect", "pw:api", "hook", "test.step", "fixture"].includes(failed.category) ? failed.category : "other";
    if (location?.file !== test.location.file && failed.location?.file === test.location.file) location = failed.location;
    steps = failed.steps;
  }
  if (location?.file === test.location.file && Number.isSafeInteger(location.line) && location.line > 0) detail.line = location.line;
  return Object.keys(detail).length ? detail : undefined;
}

// Evidence-mode configs use this as their only reporter. It claims stdout so
// Playwright adds no default line/dot reporter (those print raw errors), and
// prints only the same safe identity, retry, status and completion facts.
export default class RunEvidenceReporter implements Reporter {
  private readonly evidence = new RunEvidence();
  printsToStdio(): boolean { return true; }
  onBegin(config: FullConfig, suite: Suite): void { this.evidence.onBegin(config, suite); }
  onTestBegin(test: TestCase, result: TestResult): void { this.evidence.onTestBegin(test, result); }
  onTestEnd(test: TestCase, result: TestResult): void {
    console.log(`${result.status} (expected ${test.expectedStatus}, retry ${result.retry}): ${test.titlePath().slice(1).join(" › ")}`);
    this.evidence.onTestEnd(test, result, firstFailure(test, result));
  }
  onError(): void {
    console.error("Playwright runner error; details omitted by the evidence reporter");
    this.evidence.onError();
  }
  onEnd(result: FullResult): void {
    console.log(`Playwright run: ${result.status}`);
    this.evidence.onEnd(result);
  }
}
