// Starts the real Compose file on spare ports and sends events through it.
// Needs Docker with Compose, and about 5 GB of memory. Uses its own project and volumes,
// but the same subnet, so it cannot run next to a live deployment.
//   node --test deploy/deploy.test.mjs
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import https from "node:https";
import net from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { promisify } from "node:util";
import { setup } from "../dashboards/setup.mjs";

const run = promisify(execFile);
const here = new URL(".", import.meta.url).pathname;
const dir = mkdtempSync(join(tmpdir(), "guelta-deploy-"));
const ports = {};
const env = {
  ...process.env, GUELTA_HOST: "localhost", GUELTAD_CONFIG: join(dir, "gueltad.json"),
  CLICKHOUSE_ADMIN_PASSWORD: "admin1", GUELTAD_DB_PASSWORD: "writer1", METABASE_DB_PASSWORD: "reader1",
  GUELTA_KEY_SECRET: "test-secret-0123456789-0123456789",
  METABASE_JAVA_OPTS: "-Xmx1200m -XX:TieredStopAtLevel=1 -XX:+UseSerialGC", // starts faster, runs slower
};
const compose = async (...args) =>
  (await run("docker", ["compose", "-p", "guelta-test", "--env-file", "/dev/null", "-f", join(here, "compose.yaml"), ...args], { env })).stdout.trim();
const sql = (user, password, query) => compose("exec", "-T", "clickhouse", "clickhouse-client", "--user", user, "--password", password, "-q", query);
const freePort = () =>
  new Promise((ok) => {
    const s = net.createServer().listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => ok(port));
    });
  });
async function until(what, f, ms) {
  let last;
  for (const end = Date.now() + ms; Date.now() < end; await new Promise((r) => setTimeout(r, 300))) {
    try { if (await f()) return; } catch (e) { last = e; }
  }
  assert.fail(`timed out waiting for ${what}: ${last}`);
}

let q = 0;
const sid = "1".repeat(32);
/** Sends one event as the browser would; returns the status. */
const send = (from, headers = {}, body, key = "pk_test") =>
  new Promise((ok, fail) => {
    const now = Date.now();
    body ??= JSON.stringify({ v: 1, key, uid: "2".repeat(32), sid, t0: now, sent: now, av: "1", sv: "1", ev: [{ q: ++q, n: "hello", t: now, a: 0 }] });
    https.request({ host: "127.0.0.1", servername: "localhost", port: ports.HTTPS_PORT, path: "/g/v1/b", method: "POST", localAddress: from, rejectUnauthorized: false, agent: false, headers: { Host: `localhost:${ports.HTTPS_PORT}`, "Content-Type": "text/plain", ...headers } },
      (r) => { r.resume(); ok(r.statusCode); }).on("error", fail).end(body);
  });

before(async () => {
  for (const name of ["GUELTA_PORT", "ADMIN_PORT", "METABASE_PORT", "HTTP_PORT", "HTTPS_PORT"]) env[name] = ports[name] = await freePort();
  // The shipped example, with one request allowed per address so that addresses show.
  const config = JSON.parse(readFileSync(join(here, "gueltad.example.json")));
  writeFileSync(env.GUELTAD_CONFIG, JSON.stringify({ ...config, limits: { ip_per_second: 0.001, ip_burst: 1 }, apps: [{ id: "test", key: "pk_test" }] }), { mode: 0o644 });
  // Interrupt the first start of the database; the next one has to finish the setup.
  await compose("up", "-d", "clickhouse");
  await compose("exec", "-T", "clickhouse", "sh", "-c", "until test -d /var/lib/clickhouse/data; do sleep 0.05; done");
  await compose("restart", "--timeout", "0", "clickhouse");
  await compose("up", "-d", "--build");
}, { timeout: 300e3 });

after(async () => {
  await compose("down", "-v", "--timeout", "5").catch(console.error);
  rmSync(dir, { recursive: true, force: true });
}, { timeout: 60e3 });

async function phase(name, f) {
  const start = Date.now();
  await f();
  console.log(`${name}: ${Math.round((Date.now() - start) / 1000)} s`);
}

async function events() {
  // Refused connections and 502 mean that Caddy or gueltad is still starting.
  await until("the collector", async () => (await send("127.0.0.1")) == 204, 60e3);
  assert.equal(await send("127.0.0.1"), 429);
  assert.equal(await send("127.0.0.1", { "X-Forwarded-For": "203.0.113.9" }), 429, "a forged address was believed");
  assert.equal(await send("127.0.0.2"), 204, "two players share one limit");
  assert.equal(await send("127.0.0.3", {}, "{}"), 400, "the check in docs/deploy.md");
  // A game that is in no list, while gueltad keeps running.
  const key = await compose("exec", "-T", "gueltad", "/gueltad", "-key", "later-game");
  assert.equal(await send("127.0.0.5", {}, undefined, key), 204, "an issued key was refused");
  assert.equal(await send("127.0.0.6", {}, undefined, key.replace("later", "other")), 403, "a forged key was accepted");
  await until("the new game's row", async () => (await sql("metabase", "reader1", "SELECT count() FROM guelta.events WHERE app = 'later-game'")) == "1", 90e3);
  await until("rows", async () => (await sql("metabase", "reader1", "SELECT count() FROM guelta.events WHERE app = 'test'")) == "2", 90e3);
}

async function rights() {
  await until("database users", () => sql("metabase", "reader1", "SELECT 1"), 90e3);
  await Promise.all([
    assert.rejects(sql("metabase", "reader1", "INSERT INTO guelta.rejects (app) VALUES ('x')"), /ACCESS_DENIED/),
    assert.rejects(sql("gueltad", "writer1", "SELECT count() FROM guelta.events_raw"), /ACCESS_DENIED/),
  ]);
}

const metabase = async (path) => (await fetch(`http://127.0.0.1:${ports.METABASE_PORT}/api/${path}`)).json();

async function dashboards() {
  const url = `http://127.0.0.1:${ports.METABASE_PORT}`;
  await until("Metabase", async () => (await metabase("health")).status == "ok", 180e3);
  const { "setup-token": token } = await metabase("session/properties");
  const login = { user: "admin@example.com", password: "guelta-Test-1" };
  const r = await fetch(`${url}/api/setup`, {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ token, user: { email: login.user, password: login.password, first_name: "A", last_name: "B" }, prefs: { site_name: "Test", allow_tracking: false } }),
  });
  assert.ok(r.ok, await r.text());
  const made = await setup({ url, ...login, app: "test", clickhouse: { host: "clickhouse", port: 8123, ssl: false, user: "metabase", password: "reader1" } });
  assert.equal(Object.keys(made.dashboards).length, 5);
}

/** Failed requests must not leave the player's address or user agent in the proxy's log. */
async function unlogged() {
  await compose("stop", "gueltad");
  assert.equal(await send("127.0.0.4", { "User-Agent": "PHONE-UA" }), 502);
  await new Promise((r) => setTimeout(r, 1000));
  assert.doesNotMatch(await compose("logs", "caddy"), /PHONE-UA|127\.0\.0\.4/);
  await compose("start", "gueltad");
}

/** Data must live in the volumes, not in the containers. */
async function replaced() {
  await compose("up", "-d", "--force-recreate", "--no-deps", "clickhouse", "metabase");
  await Promise.all([
    until("ClickHouse", async () => (await sql("metabase", "reader1", "SELECT count() FROM guelta.events")) == "3", 60e3),
    until("Metabase", async () => (await metabase("session/properties"))["has-user-setup"] === true, 180e3),
  ]);
}

test("the deployed stack", { timeout: 400e3 }, async () => {
  // Independent, so run together; replacing the containers needs all three finished.
  await Promise.all([phase("events over TLS, limited by real address", events), phase("database rights", rights), phase("dashboards", dashboards)]);
  await phase("nothing about players in the proxy log", unlogged);
  await phase("containers replaced, data kept", replaced);
});
