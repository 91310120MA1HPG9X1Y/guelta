// Browser -> nginx -> gueltad -> ClickHouse. Needs Docker (Linux, host networking) and Go.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import net from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { launch, start, track, until } from "./harness.mjs";

const root = new URL("../../", import.meta.url).pathname;
const run = (cmd, args, options) => execFileSync(cmd, args, { encoding: "utf8", stdio: ["pipe", "pipe", "pipe"], ...options }).trim();
const freePort = () =>
  new Promise((ok) => {
    const s = net.createServer().listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => ok(port));
    });
  });

test("events reach ClickHouse through a reverse proxy", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "guelta-"));
  const [ch, app, admin, web] = await Promise.all([freePort(), freePort(), freePort(), freePort()]);
  const [db, proxy] = [`guelta-stack-db-${ch}`, `guelta-stack-web-${ch}`];
  let gueltad, browser;
  t.after(async () => {
    await browser?.close();
    gueltad?.kill();
    for (const name of [db, proxy]) try { run("docker", ["rm", "-f", "-v", name]); } catch {}
    rmSync(dir, { recursive: true, force: true });
  });
  run("docker", ["run", "-d", "--name", db, "--memory", "2g", "-e", "CLICKHOUSE_PASSWORD=test", "-p", `127.0.0.1:${ch}:8123`, "clickhouse/clickhouse-server:25.8"]);
  writeFileSync(join(dir, "nginx.conf"), `
    events {}
    http { access_log off; server {
      listen 127.0.0.1:${web};
      location /g/ {
        proxy_pass http://127.0.0.1:${app};
        proxy_set_header X-Forwarded-For 203.0.113.7;
        proxy_set_header X-Country NG;
      }
    } }`);
  run("docker", ["run", "-d", "--name", proxy, "--network", "host", "-v", `${dir}/nginx.conf:/etc/nginx/nginx.conf:ro`, "nginx:alpine"]);
  writeFileSync(join(dir, "c.json"), JSON.stringify({
    listen: `127.0.0.1:${app}`, admin_listen: `127.0.0.1:${admin}`, prefix: "/g", country_header: "X-Country",
    clickhouse: { url: `http://127.0.0.1:${ch}/`, user: "default", password: "test" },
    spool: { dir: join(dir, "spool") }, trusted_proxies: ["127.0.0.1/32"], apps: [{ id: "demo", key: "pk" }],
  }));
  run("go", ["build", "-o", join(dir, "gueltad"), "./cmd/gueltad"], { cwd: root });
  const query = async (q) => {
    const r = await fetch(`http://127.0.0.1:${ch}/?user=default&password=test`, { method: "POST", body: q });
    if (!r.ok) throw new Error(await r.text());
    return (await r.text()).trim();
  };
  await until("ClickHouse", () => query("SELECT 1").catch(() => false), 40000);
  run("docker", ["exec", "-i", db, "clickhouse-client", "--password", "test", "--multiquery"], { input: readFileSync(join(root, "schema/001_init.sql")) });
  gueltad = spawn(join(dir, "gueltad"), ["-config", join(dir, "c.json")], { stdio: "inherit" });
  await until("gueltad", () => fetch(`http://127.0.0.1:${admin}/healthz`).then((r) => r.ok, () => false));

  browser = await launch();
  const c = await start(t, { browser, clock: false, init: { endpoint: `http://127.0.0.1:${web}/g/` } });
  const page = await c.open();
  await track(page, "level_start", 1200, { level: 3, text: "é😀" });
  await page.evaluate(() => g.flush());
  await until("empty queue", () => page.evaluate(() => Object.keys(localStorage).length == 2), 15000);
  await track(page, "level_fail", 1, { level: 3 });
  await page.goto("about:blank"); // exit upload
  await until("rows", async () => (await query("SELECT count() FROM guelta.events WHERE name = 'level_fail'")) == "1", 20000);
  assert.equal(await query("SELECT countIf(name = 'level_start'), max(seq) = count(), uniqExact(uid), any(country), any(app), countIf(props.text.:String = 'é😀'), (SELECT count() FROM guelta.rejects) FROM guelta.events"),
    "1200\t1\t1\tNG\tdemo\t1200\t0");
});
