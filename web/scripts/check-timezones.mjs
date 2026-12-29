import { execFileSync } from "node:child_process";
import process from "node:process";

// Start a fresh runtime for every zone. Changing TZ inside a worker leaves
// cached Intl formatters and jsdom clocks on the original calendar.
for (const zone of ["UTC", "Asia/Singapore", "America/New_York"]) {
  const suites = [[`${zone} controlled clock`, 2]];
  if (zone === "America/New_York") {
    suites.push(["America/New_York daylight saving", 5], ["resolveTimeRange in America/New_York", 8]);
  }
  const output = execFileSync(process.execPath, [
    "node_modules/vitest/vitest.mjs", "run", "--maxWorkers=2", "--reporter=json",
    "-t", suites.map(([name]) => name).join("|"),
    "src/pages/settings-page.silences.test.tsx", "src/lib/time-range.test.ts",
  ], { encoding: "utf8", env: { ...process.env, NODE_ENV: "test", TZ: zone }, stdio: ["ignore", "pipe", "inherit"] });
  const cases = JSON.parse(output).testResults.flatMap(file => file.assertionResults);
  for (const [name, minimum] of suites) {
    const selected = cases.filter(item => item.ancestorTitles.includes(name));
    const passed = selected.filter(item => item.status === "passed").length;
    if (passed < minimum || passed !== selected.length) {
      throw new Error(`${name}: ${passed}/${selected.length} passed, expected at least ${minimum} and no skips`);
    }
    console.log(`${name}: ${passed}/${selected.length} passed`);
  }
}
