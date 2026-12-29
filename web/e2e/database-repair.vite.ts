import { defineConfig, mergeConfig } from "vite";
import appConfig from "../vite.config";

// Keep the 90 MB fixture on the app origin and out of Playwright's JSON
// control channel. Only the mock browser matrix loads this Vite config.
const parts = [
  { start: 0, end: 67_108_863, byte: 1 },
  { start: 67_108_864, end: 90_674_950, byte: 2 },
];

export default defineConfig((env) => mergeConfig(appConfig(env), defineConfig({
  plugins: [{
    name: "database-repair-range-fixture",
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        // Chromium can send the interrupted Start's read from the unloading document
        // after page interception has detached. Only this plan belongs to that scenario.
        const planId = "ab".repeat(16);
        if (req.method === "GET" && req.url === `/api/v1/recovery-plans/${planId}/guided-job` &&
          req.headers.authorization === "Bearer e2e-admin-token") {
          res.writeHead(200, { "Content-Type": "application/json", "Cache-Control": "no-store" });
          res.end(JSON.stringify({ code: 0, message: "ok", data: { schema_version: 1, plan_id: planId, job_id: "c".repeat(32) } }));
          return;
        }
        // Browser-managed attachment downloads can bypass page request interception.
        if (req.method === "GET" && req.url === `/api/v1/asset-content/${"6".repeat(32)}`) {
          res.writeHead(200, { "Content-Type": "application/octet-stream", "Content-Disposition": "attachment", "Cache-Control": "no-store" });
          res.end(Buffer.alloc(8192));
          return;
        }
        if (req.url !== "/api/v1/asset-content/dbc0ffee000000000000000000000006") return next();
        const part = parts.find(({ start, end }) => req.headers.range === `bytes=${start}-${end}`);
        if (req.method !== "GET" || !part) {
          res.writeHead(416).end();
          return;
        }
        const { start, end, byte } = part;
        res.writeHead(206, {
          "Content-Type": "application/octet-stream",
          "Content-Range": `bytes ${start}-${end}/90674951`,
          "Content-Length": end - start + 1,
          "Cache-Control": "no-store",
          ETag: `"${"e".repeat(64)}"`,
        });
        res.end(Buffer.alloc(end - start + 1, byte));
      });
    },
  }],
})));
