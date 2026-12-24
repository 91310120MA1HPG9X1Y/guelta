// Runs the collector, ClickHouse and Metabase on this machine for development, without TLS.
//   node deploy/local.mjs up      start or update, and install the dashboards
//   node deploy/local.mjs down    stop; data stays in the volumes
// Apps come from deploy/gueltad.local.json. Not for production: the passwords are fixed.
import { execFileSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { setup } from "../dashboards/setup.mjs";

const here = new URL(".", import.meta.url).pathname;
const login = { user: "admin@example.com", password: "guelta-Local-1" };
const env = {
  ...process.env, GUELTA_HOST: "localhost", GUELTAD_CONFIG: "./gueltad.local.json",
  CLICKHOUSE_ADMIN_PASSWORD: "local", GUELTAD_DB_PASSWORD: "local", METABASE_DB_PASSWORD: "local",
  GUELTA_KEY_SECRET: "local-only-secret-for-signing-keys",
};
const compose = (...args) =>
  execFileSync("docker", ["compose", "-p", "guelta-local", "--env-file", "/dev/null", "-f", `${here}compose.yaml`, ...args], { env, stdio: "inherit" });

if (process.argv[2] == "down") {
  compose("down");
} else if (process.argv[2] == "up") {
  if (!existsSync(`${here}gueltad.local.json`)) throw new Error("copy gueltad.example.json to gueltad.local.json");
  const { apps } = JSON.parse(readFileSync(`${here}gueltad.local.json`));
  compose("up", "-d", "--build", "gueltad", "clickhouse", "metabase"); // no Caddy, so no public port
  compose("restart", "gueltad"); // it reads its configuration only at startup
  console.log("Collector: http://127.0.0.1:8080/g\nWaiting for Metabase, about a minute the first time...");

  const url = "http://127.0.0.1:3000";
  const properties = () => fetch(`${url}/api/session/properties`).then((r) => (r.ok ? r.json() : null), () => null);
  let p;
  for (const end = Date.now() + 240e3; !(p = await properties()); await new Promise((r) => setTimeout(r, 500)))
    if (Date.now() > end) throw new Error("Metabase did not start");
  if (!p["has-user-setup"]) {
    const r = await fetch(`${url}/api/setup`, {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ token: p["setup-token"], user: { email: login.user, password: login.password, first_name: "Local", last_name: "Admin" }, prefs: { site_name: "Guelta local", allow_tracking: false } }),
    });
    if (!r.ok) throw new Error(await r.text());
  }
  const { dashboards } = await setup({ url, ...login, app: apps?.[0]?.id ?? "demo", clickhouse: { host: "clickhouse", port: 8123, ssl: false, user: "metabase", password: "local" } });
  console.log(`Metabase login: ${login.user} ${login.password}`);
  for (const [name, d] of Object.entries(dashboards)) console.log(`${name}: ${url}/dashboard/${d.id}`);
} else {
  console.error("usage: node deploy/local.mjs up | down");
  process.exit(1);
}
