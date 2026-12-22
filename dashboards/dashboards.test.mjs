// Loads a data set whose answers are fixed by construction, then reads every dashboard
// through Metabase and compares. Needs Docker and about 4 GB of memory.
//   node --test dashboards/dashboards.test.mjs
// Set KEEP=1 to leave Metabase running for a look.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import http from "node:http";
import net from "node:net";
import { after, before, describe, test } from "node:test";
import { setup, under } from "./setup.mjs";

const METABASE = process.env.METABASE_IMAGE ?? "metabase/metabase:v0.66.2.3";
const LOGIN = { user: "admin@example.com", password: "guelta-Test-1" };
const docker = (args, input) => execFileSync("docker", args, { encoding: "utf8", input, stdio: ["pipe", "pipe", "pipe"], maxBuffer: 1 << 26 }).trim();
const freePort = () =>
  new Promise((ok) => {
    const s = net.createServer().listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => ok(port));
    });
  });
async function until(what, f, ms) {
  for (const end = Date.now() + ms; Date.now() < end; await new Promise((r) => setTimeout(r, 500))) {
    if (await Promise.resolve().then(f).catch(() => false)) return;
  }
  assert.fail(`timed out waiting for ${what}`);
}

// --- Data set ----------------------------------------------------------------

const DAY = 86400e3;
const today = Math.floor(Date.now() / DAY) * DAY;
const date = (daysAgo) => new Date(today - daysAgo * DAY).toISOString().slice(0, 10);
const stamp = (ms) => new Date(ms).toISOString().replace("T", " ").slice(0, 23);
const id = (s) => createHash("md5").update(s).digest("hex");

/** One session at 10:00 UTC. events: [name, props]; its last event carries the play time. */
function session(rows, { app = "demo", player, daysAgo, minutes, events = [], first = false, country = "NG", version = "1.0", ephemeral = false, badClock, epoch, lose, dropped = 0 }) {
  const start = today - daysAgo * DAY + 10 * 3600e3;
  const all = [["session_start", { first }], ...events, ["session_ping", {}]];
  all.forEach(([name, props], i) => {
    if (i + 1 == lose) return;
    const at = start + i * 1000;
    rows.push({
      app, name, uid: id(`${app}/${player}`), sid: id(`${app}/${player}/${daysAgo}`), seq: i + 1,
      session_day: badClock ? "1970-01-01" : date(daysAgo),
      event_time: stamp(epoch && !i ? 5000 : at), client_time: stamp(epoch && !i ? 5000 : at), received_at: stamp(at + 30e3),
      active_ms: i == all.length - 1 ? minutes * 60e3 : i, app_version: version, sdk_version: "0.1.0",
      country: typeof country == "function" ? country(i) : country, ephemeral, dropped: i ? 0 : dropped, ctx: {}, props,
    });
  });
}

function dataset() {
  const rows = [];
  const range = (n) => Array.from({ length: n }, (_, i) => i);
  // 100 players start 10 days ago: 40 return after 1 day, 25 after 3, 10 after 7.
  // Level 1: 100 start, 80 clear, 20 fail twice. Level 2: 70 start, 35 clear, 35 fail and
  // are offered an ad: 20 accept, 12 complete. Level 3: 30 start, 6 clear, 24 fail.
  for (const i of range(100)) {
    const e = [];
    const level = (n) => (i < 10 ? `${n}` : n); // some builds send text
    const play = (n, clears, attempts = 1) => {
      for (let a = 1; a <= attempts; a++) e.push(["level_start", { level: level(n), attempt: a }], [clears ? "level_clear" : "level_fail", { level: level(n), attempt: a, seconds: 30 * n }]);
    };
    play(1, i < 80, i < 80 ? 1 : 2);
    if (i < 70) play(2, i < 35);
    if (i >= 35 && i < 70) {
      e.push(["ad_prompt_shown", { level: 2 }]);
      if (i < 55) e.push(["ad_clicked", { level: 2 }], [i < 47 ? "ad_completed" : "ad_not_completed", { level: 2 }]);
      else e.push(["ad_prompt_declined", { level: 2 }]);
    }
    if (i < 30) play(3, i < 6);
    // Ten sessions lose one event on the way; its number stays missing.
    session(rows, { player: `a${i}`, daysAgo: 10, minutes: 6, first: true, events: i >= 90 ? [["custom", {}], ...e] : e, badClock: i < 3, lose: i >= 90 ? 2 : 0, dropped: i == 50 ? 7 : 0 });
    for (const [n, back] of [[1, 40], [3, 25], [7, 10]]) if (i < back) session(rows, { player: `a${i}`, daysAgo: 10 - n, minutes: 2 });
  }
  // 50 players from Kenya start 2 days ago; 20 return the next day.
  for (const i of range(50)) {
    session(rows, { player: `b${i}`, daysAgo: 2, minutes: 2, first: true, country: "KE", version: "1.1" });
    if (i < 20) session(rows, { player: `b${i}`, daysAgo: 1, minutes: 2, country: "KE", version: "1.1" });
  }
  // 20 players from before the range return within it: active, but not new.
  for (const i of range(20)) for (const daysAgo of [35, 5]) session(rows, { player: `old${i}`, daysAgo, minutes: 2, first: daysAgo == 35 });
  // 30 players without storage: active, but useless for retention.
  for (const i of range(30)) session(rows, { player: `e${i}`, daysAgo: 10, minutes: 6, first: true, ephemeral: true });
  // Another game must never leak in.
  for (const i of range(200)) session(rows, { app: "other", player: `o${i}`, daysAgo: 10, minutes: 60, first: true, events: [["level_start", { level: 1 }], ["ad_clicked", { level: 1 }]] });
  // Small games for single cases. "clock": the phone's clock was at 1970 for the first event.
  session(rows, { app: "clock", player: "p", daysAgo: 10, minutes: 2, first: true, epoch: true });
  session(rows, { app: "clock", player: "p", daysAgo: 9, minutes: 2 });
  // "moved": the country changes during a session, and no ad is ever completed.
  session(rows, { app: "moved", player: "p", daysAgo: 3, minutes: 2, country: (i) => (i < 3 ? "NG" : "KE"), events: [["ad_prompt_shown", { level: 1 }], ["ad_prompt_shown", { level: 1 }], ["ad_clicked", { level: 1 }], ["custom", {}]] });
  // "levels": one player updates the game after level 5; another replays level 3 after reaching 8.
  const starts = (from, to) => range(to - from + 1).map((i) => ["level_start", { level: from + i }]);
  session(rows, { app: "levels", player: "update", daysAgo: 3, minutes: 2, events: starts(1, 5) });
  session(rows, { app: "levels", player: "update", daysAgo: 2, minutes: 2, events: starts(6, 7), version: "1.1" });
  session(rows, { app: "levels", player: "replay", daysAgo: 21, minutes: 2, events: starts(1, 8) });
  session(rows, { app: "levels", player: "replay", daysAgo: 2, minutes: 2, events: starts(3, 3) });
  // Every third row was also delivered by an earlier attempt, some in another month.
  const retries = rows.filter((_, i) => i % 3 == 0).map((r, i) => ({ ...r, received_at: i % 2 ? r.received_at : stamp(Date.parse(r.received_at.replace(" ", "T") + "Z") - 35 * DAY), event_time: r.event_time.replace(/\d$/, "7") }));
  return { rows, retries };
}

// --- Tests -------------------------------------------------------------------

test("Metabase under a path", async (t) => {
  const seen = [];
  const s = http.createServer((q, r) => { seen.push(q.url); r.writeHead(404).end(); });
  await new Promise((ok) => s.listen(0, "127.0.0.1", ok));
  t.after(() => s.close());
  for (const path of ["", "/", "/metabase", "/metabase/"]) await assert.rejects(setup({ url: `http://127.0.0.1:${s.address().port}${path}`, ...LOGIN }), /HTTP 404/);
  assert.deepEqual(seen, ["/api/session", "/api/session", "/metabase/api/session", "/metabase/api/session"]);
  assert.equal(`${under("https://example.com/metabase", "dashboard/1")}`, "https://example.com/metabase/dashboard/1");
});

describe("dashboards", () => {
  const names = [];
  let metabase, dashboards, port;

  /** Runs one dashboard card as the browser would; returns its rows as objects. */
  async function ask(title, filters = {}) {
    for (const d of Object.values(dashboards)) {
      const dc = d.dashcards.find((x) => x.card.name == title);
      if (!dc) continue;
      const parameters = d.parameters
        .map((p) => ({ id: p.id, type: p.type, value: p.slug in filters ? [filters[p.slug]] : p.default, target: ["variable", ["template-tag", p.slug]] }))
        .filter((p) => p.value && dc.parameter_mappings.some((m) => m.parameter_id == p.id));
      const r = await metabase("POST", `dashboard/${d.id}/dashcard/${dc.id}/card/${dc.card_id}/query`, { parameters });
      assert.equal(r.status, "completed", `${title}: ${r.error}`);
      return r.data.rows.map((row) => Object.fromEntries(row.map((v, i) => [r.data.cols[i].name, v])));
    }
    assert.fail(`no card named ${title}`);
  }
  const pick = (rows, ...columns) => rows.map((r) => columns.map((c) => (typeof r[c] == "number" ? Math.round(r[c] * 1e4) / 1e4 : /^\d{4}-\d\d-\d\dT/.test(r[c]) ? r[c].slice(0, 10) : r[c])));

  before(async () => {
    const network = `guelta-dash-${process.pid}`;
    const [db, mb] = [`${network}-db`, `${network}-mb`];
    port = await freePort();
    docker(["network", "create", network]);
    names.push(network, db, mb);
    docker(["run", "-d", "--name", db, "--network", network, "--memory", "2g", "-e", "CLICKHOUSE_PASSWORD=test", "-e", "CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1", "clickhouse/clickhouse-server:25.8"]);
    docker(["run", "-d", "--name", mb, "--network", network, "--memory", "2g", "-e", "JAVA_OPTS=-Xmx1200m", "-e", "MB_ANON_TRACKING_ENABLED=false", "-e", "MB_CHECK_FOR_UPDATES=false", "-p", `127.0.0.1:${port}:3000`, METABASE]);
    const sql = (q, input = "") => docker(["exec", "-i", db, "clickhouse-client", "--password", "test", "--multiquery", ...(q ? ["-q", q] : [])], input);
    await until("ClickHouse", () => sql("SELECT 1") == "1", 60e3);
    sql("", readFileSync(new URL("../schema/001_init.sql", import.meta.url)));
    sql("CREATE USER metabase IDENTIFIED BY 'reader' SETTINGS max_execution_time = 60; GRANT SELECT ON guelta.* TO metabase");
    const { rows, retries } = dataset();
    for (const part of [retries, rows]) sql("INSERT INTO guelta.events_raw FORMAT JSONEachRow", part.map((r) => JSON.stringify(r)).join("\n"));
    sql("INSERT INTO guelta.rejects SELECT now() - 60, 'demo', 'bad_name', '{}' FROM numbers(3)");

    const url = `http://127.0.0.1:${port}`;
    const get = (path) => fetch(`${url}/api/${path}`).then((r) => r.json());
    await until("Metabase", async () => (await get("health")).status == "ok", 180e3);
    const { "setup-token": token } = await get("session/properties");
    const r = await fetch(`${url}/api/setup`, {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ token, user: { email: LOGIN.user, password: LOGIN.password, first_name: "A", last_name: "B" }, prefs: { site_name: "Test", allow_tracking: false } }),
    });
    assert.ok(r.ok, await r.text());
    const options = { url, ...LOGIN, app: "demo", clickhouse: { host: db, port: 8123, ssl: false, user: "metabase", password: "reader" } };
    const once = await setup(options);
    ({ call: metabase, dashboards } = await setup(options)); // running it twice must not duplicate anything
    assert.deepEqual(Object.values(dashboards).map((d) => d.id), Object.values(once.dashboards).map((d) => d.id));
  }, { timeout: 300e3 });

  after(() => {
    if (process.env.KEEP) return console.log(`http://127.0.0.1:${port} ${LOGIN.user} ${LOGIN.password}; remove with: docker rm -fv ${names.slice(1).join(" ")}; docker network rm ${names[0]}`);
    for (const n of names.slice(1)) try { docker(["rm", "-f", "-v", n]); } catch {}
    try { docker(["network", "rm", names[0]]); } catch {}
  });

  test("players, sessions and play time", async () => {
    assert.deepEqual(pick(await ask("Players per day"), "day", "players", "new_players", "sessions"), [
      [date(10), 130, 100, 130], [date(9), 40, 0, 40], [date(7), 25, 0, 25], [date(5), 20, 0, 20], [date(3), 10, 0, 10], [date(2), 50, 50, 50], [date(1), 20, 0, 20],
    ]);
    const time = pick(await ask("Play time per day (minutes)"), "day", "median_session_minutes", "minutes_per_player");
    assert.deepEqual(time[0], [date(10), 6, 6]);
    assert.deepEqual(time.at(-1), [date(1), 2, 2]);
    assert.deepEqual(pick(await ask("Session length"), "length", "sessions"), [["1-3 min", 165], ["5-10 min", 130]]);
    assert.deepEqual(pick(await ask("Countries"), "country", "players", "sessions"), [["NG", 150, 225], ["KE", 50, 70]]);
  });

  test("filters", async () => {
    assert.deepEqual(pick(await ask("Players per day", { country: "KE" }), "day", "players"), [[date(2), 50], [date(1), 20]]);
    assert.deepEqual(pick(await ask("Players per day", { version: "1.0", days: 6 }), "day", "players"), [[date(5), 20], [date(3), 10]]);
    assert.deepEqual(pick(await ask("Players per day", { app: "other" }), "day", "players"), [[date(10), 200]]);
    assert.equal((await ask("Players per day", { country: "KE' OR '1'='1" })).length, 0);
  });

  test("level funnel and difficulty", async () => {
    assert.deepEqual(pick(await ask("Players by level"), "level", "players_started", "players_cleared", "clear_rate", "stopped_here"), [
      [1, 100, 80, 0.8, 30], [2, 70, 35, 0.5, 40], [3, 30, 6, 0.2, 30],
    ]);
    assert.deepEqual(pick(await ask("Level difficulty"), "level", "attempts", "fails", "quits", "fail_rate", "attempts_per_player", "median_seconds_to_clear"), [
      [1, 120, 40, 0, 0.3333, 1.2, 30], [2, 70, 35, 0, 0.5, 1, 60], [3, 30, 24, 0, 0.8, 1, 90],
    ]);
    // Progress outside the filters still counts as going further.
    const funnel = async (filters) => pick(await ask("Players by level", { app: "levels", ...filters }), "level", "players_started", "stopped_here");
    assert.deepEqual(await funnel({ version: "1.0" }), [[1, 1, 0], [2, 1, 0], [3, 2, 0], [4, 1, 0], [5, 1, 0]]);
    assert.deepEqual(await funnel({ version: "1.1" }), [[6, 1, 0], [7, 1, 1]]);
    assert.deepEqual((await funnel({ days: 30 })).filter((r) => r[2]), [[7, 2, 1], [8, 1, 1]]);
  });

  test("ads", async () => {
    assert.deepEqual(pick(await ask("Rewarded ads"), "stage", "ads"), [["1. offered", 35], ["2. accepted", 20], ["3. completed", 12]]);
    assert.deepEqual(pick(await ask("Rewarded ads", { app: "moved" }), "stage", "ads"), [["1. offered", 2], ["2. accepted", 1], ["3. completed", 0]]);
    assert.deepEqual(pick(await ask("Ads by level"), "level", "offered", "accepted", "completed", "accept_rate", "completion_rate"), [[2, 35, 20, 12, 0.5714, 0.6]]);
  });

  test("retention", async () => {
    const curve = Object.fromEntries(pick(await ask("Retention by days since first visit"), "days_since_first", "players", "returned", "retention").map(([n, ...rest]) => [n, rest]));
    assert.deepEqual([curve[1], curve[2], curve[3], curve[7], curve[9], curve[30]], [[170, 60, 0.3529], [120, 0, 0], [120, 25, 0.2083], [120, 10, 0.0833], [120, 0, 0], [20, 20, 1]]);
    assert.equal(curve[10][0], 20, "a day that is not over was counted");
    assert.deepEqual(pick(await ask("Retention by first day"), "first_day", "new_players", "d1", "d3", "d7", "d14", "d30"), [
      [date(2), 50, 0.4, null, null, null, null], [date(10), 100, 0.4, 0.25, 0.1, null, null], [date(35), 20, 0, 0, 0, 0, 1],
    ]);
    // The players from 35 days ago form a cohort only when the range includes them.
    assert.deepEqual(pick(await ask("Retention by first day", { days: 30, country: "NG" }), "first_day", "new_players"), [[date(10), 100]]);
    assert.deepEqual(pick(await ask("Retention by first day", { app: "clock" }), "first_day", "new_players", "d1"), [[date(10), 1, 1]]);
    assert.deepEqual(pick(await ask("Retention by days since first visit", { app: "clock" }), "days_since_first", "retention")[0], [1, 1]);
  });

  test("data health", async () => {
    const loss = pick(await ask("Missing events"), "day", "missing", "dropped_by_client");
    assert.deepEqual(loss[0], [date(10), 10, 7]);
    assert.ok(loss.slice(1).every(([, missing, dropped]) => missing == 0 && dropped == 0), JSON.stringify(loss));
    // A session belongs to the country of its first event, and is counted whole.
    assert.deepEqual(pick(await ask("Missing events", { app: "moved", country: "NG" }), "day", "sent", "missing"), [[date(3), 6, 0]]);
    assert.deepEqual(await ask("Missing events", { app: "moved", country: "KE" }), []);
    const delays = await ask("Upload delay");
    assert.deepEqual(delays.map((d) => d.delay), ["under 1 min"]);
    const events = Object.fromEntries(pick(await ask("Events received"), "name", "events"));
    assert.deepEqual([events.session_start, events.level_start, events.ad_completed, events.custom], [295, 220, 12, undefined]);
    assert.deepEqual(pick(await ask("Rejected events"), "reason", "events"), [["bad_name", 3]]);
  });
});
