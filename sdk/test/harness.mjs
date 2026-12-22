// A page server and a scriptable collector on different origins, plus Chromium.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import http from "node:http";
import { chromium } from "playwright-core";

const sdk = readFileSync(new URL("../dist/guelta.js", import.meta.url));

const listen = (handler) =>
  new Promise((ok) => {
    const s = http.createServer(handler);
    s.listen(0, "127.0.0.1", () => ok(s));
  });
const port = (s) => s.address().port;

export async function start(t, { init = {}, clock = true, context: contextOptions, browser, before } = {}) {
  const c = {
    batches: [], // every parsed batch, including refused ones
    events: new Map(), // "sid:q" -> event, accepted only
    dropped: 0,
    preflights: 0,
    reply: () => 204, // may return a status, or a promise of one
  };
  const collector = await listen((req, res) => {
    if (req.method != "POST") {
      c.preflights++;
      return res.writeHead(405).end();
    }
    let body = "";
    req.setEncoding("utf8").on("data", (d) => (body += d)).on("end", async () => {
      const b = JSON.parse(body);
      b.bytes = Buffer.byteLength(body);
      c.batches.push(b);
      const status = await c.reply(b, c.batches.length);
      if (status == 204 || status == "lost") {
        c.dropped += b.dropped || 0;
        for (const e of b.ev) {
          const id = `${b.sid}:${e.q}`;
          if (c.events.has(id)) assert.deepEqual(e, c.events.get(id), "a resent event changed");
          c.events.set(id, e);
        }
      }
      if (status == "lost") return req.destroy();
      res.writeHead(status, { "Access-Control-Allow-Origin": "*" }).end();
    });
  });
  const site = await listen((req, res) => {
    if (req.url == "/sdk.js") return res.writeHead(200, { "Content-Type": "text/javascript" }).end(sdk);
    res.writeHead(200, { "Content-Type": "text/html" }).end(
      req.url == "/blank" ? "blank" : `<script src="/sdk.js"></script><script>
        window.errors = []; onerror = (m) => errors.push(m); onunhandledrejection = (e) => errors.push("" + e.reason);
        var g = guelta.init(${JSON.stringify({ endpoint: `http://127.0.0.1:${port(collector)}/g`, key: "pk", version: "1.0", consent: "granted", ...init })});
      </script>`);
  });
  c.url = `http://127.0.0.1:${port(site)}/`;
  const context = browser && (await browser.newContext(contextOptions));
  if (context) {
    if (clock) await context.clock.install();
    if (before) await context.addInitScript(before);
    c.context = context;
    c.open = async (path = "") => {
      const page = await context.newPage();
      await page.goto(c.url + path);
      return page;
    };
  }
  t.after(async () => {
    if (context) await context.close().catch(() => {});
    for (const s of [collector, site]) {
      s.closeAllConnections();
      s.close();
    }
  });
  c.names = () => [...c.events.values()].map((e) => e.n);
  c.count = (n) => c.names().filter((x) => x == n).length;
  /** Fails if any session has a gap in its sequence numbers. */
  c.assertNoGaps = () => {
    const by = {};
    for (const id of c.events.keys()) {
      const [sid, q] = id.split(":");
      (by[sid] ||= []).push(+q);
    }
    for (const qs of Object.values(by)) assert.deepEqual(qs.sort((a, b) => a - b), qs.map((_, i) => i + 1));
    return Object.keys(by).length;
  };
  return c;
}

export const launch = () => chromium.launch();
export { chromium };

export async function until(what, f, ms = 8000) {
  for (const end = Date.now() + ms; Date.now() < end; ) {
    if (await f()) return;
    await new Promise((r) => setTimeout(r, 20));
  }
  assert.fail(`timed out waiting for ${what}`);
}

export const track = (page, name, n = 1, props = {}) =>
  page.evaluate(([name, n, props]) => { for (let i = 0; i < n; i++) g.track(name, { i, ...props }); }, [name, n, props]);

/** Changes visibility the way the browser reports it. */
export const setHidden = (page, hidden) =>
  page.evaluate((h) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, value: h ? "hidden" : "visible" });
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);

export const stored = (page) => page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("guelta:")));
export const storedSize = (page) =>
  page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("guelta:")).reduce((n, k) => n + k.length + localStorage[k].length, 0));
export const SECOND = 1000, MINUTE = 60 * SECOND, DAY = 1440 * MINUTE;
