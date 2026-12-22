import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, describe, test } from "node:test";
import { chromium, DAY, launch, MINUTE, SECOND, setHidden, start, stored, storedSize, track, until } from "./harness.mjs";

let browser;
before(async () => { browser = await launch(); });
after(() => browser.close());
const open = (t, options) => start(t, { browser, ...options });

describe("sdk", { concurrency: 4 }, () => {
  test("first upload after 20 s of play, without a CORS preflight", async (t) => {
    const c = await open(t);
    const page = await c.open();
    await track(page, "level_start");
    await page.clock.runFor(15 * SECOND);
    assert.equal(c.batches.length, 0);
    await page.clock.runFor(10 * SECOND);
    await until("a batch", () => c.batches.length == 1);
    const [b] = c.batches;
    assert.match(b.uid, /^[0-9a-f]{32}$/);
    assert.deepEqual([b.v, b.key, b.av, b.eph, b.dropped], [1, "pk", "1.0", undefined, undefined]);
    assert.deepEqual(b.ev.map((e) => [e.q, e.n]), [[1, "session_start"], [2, "level_start"], [3, "session_ping"]]);
    assert.deepEqual(b.ev[0].p, { first: true });
    assert.ok(b.ev[2].a >= 19 * SECOND && b.ev[2].a <= 26 * SECOND, `active ${b.ev[2].a}`);
    await until("empty queue", async () => (await stored(page)).length == 2); // uid and header
    assert.equal(c.preflights, 0);
  });

  test("offline play survives a reload and arrives once", async (t) => {
    const c = await open(t);
    const page = await c.open();
    await c.context.setOffline(true);
    for (let i = 0; i < 20; i++) {
      await track(page, "level_start", 5);
      await page.clock.runFor(30 * SECOND);
    }
    assert.equal(c.batches.length, 0);
    await c.context.setOffline(false);
    c.reply = () => 503; // still unreachable while the page goes away
    await page.reload();
    c.reply = () => 204;
    await page.clock.runFor(15 * SECOND); // too early: the old session may belong to a live tab
    await until("all events", async () => { await page.clock.runFor(20 * SECOND); return c.count("level_start") == 100; });
    assert.equal(c.assertNoGaps(), 2);
    assert.equal(new Set(c.batches.map((b) => b.uid)).size, 1);
  });

  test("events are kept until a 204, retried with backoff, and never altered", async (t) => {
    const c = await open(t);
    const page = await c.open();
    const answers = [503, 200, 429, "lost", 204];
    c.reply = () => answers.shift() ?? 204;
    await track(page, "level_start", 3);
    await page.clock.runFor(21 * SECOND);
    await until("first attempt", () => c.batches.length == 1);
    await page.waitForTimeout(100);
    await page.clock.runFor(20 * SECOND);
    assert.equal(c.batches.length, 1, "retried before the backoff ended");
    await until("success", async () => { await page.clock.runFor(30 * SECOND); return answers.length == 0; }, 20000);
    await until("empty queue", async () => (await stored(page)).length == 2);
    assert.equal(c.count("level_start"), 3);
    c.assertNoGaps();
  });

  test("closing the page at once still delivers", async (t) => {
    const c = await open(t, { clock: false });
    const page = await c.open();
    await track(page, "level_start", 3);
    await page.goto("about:blank");
    await until("the last batch", () => c.count("level_start") == 3);
  });

  test("hiding sends new events even while a request hangs", async (t) => {
    const c = await open(t);
    const page = await c.open();
    c.reply = (b, n) => (n == 1 ? new Promise(() => {}) : 204);
    await track(page, "level_start");
    await page.evaluate(() => g.flush());
    await until("hanging request", () => c.batches.length == 1);
    await track(page, "level_fail");
    await setHidden(page, true);
    await until("exit batch", () => c.count("level_fail") == 1);
    assert.equal(c.count("level_start"), 1, "the exit batch must repeat what the hanging request carried");
    await page.evaluate(() => dispatchEvent(new Event("pagehide")));
    await page.waitForTimeout(200);
    assert.equal(c.batches.length, 2, "leaving was reported twice and sent twice");
  });

  test("a request that never completes is retried after a minute", async (t) => {
    const c = await open(t);
    const page = await c.open();
    c.reply = (b, n) => (n == 1 ? new Promise(() => {}) : 204);
    await track(page, "level_start");
    await page.evaluate(() => g.flush());
    await until("hanging request", () => c.batches.length == 1);
    await page.clock.runFor(2 * MINUTE);
    await until("retry", () => c.count("level_start") == 1);
    c.assertNoGaps();
  });

  test("a backlog drains over a slow network", async (t) => {
    const c = await open(t, { clock: false });
    const page = await c.open();
    const cdp = await c.context.newCDPSession(page);
    await cdp.send("Network.enable");
    await cdp.send("Network.emulateNetworkConditions", { offline: false, latency: 800, downloadThroughput: 30e3, uploadThroughput: 30e3 });
    await track(page, "level_start", 1500);
    await page.evaluate(() => g.flush());
    await until("all events", () => c.count("level_start") == 1500, 15000);
    assert.ok(c.batches.length >= 3 && c.batches.every((b) => b.bytes < 48 * 1024 && b.ev.length <= 500), JSON.stringify(c.batches.map((b) => [b.bytes, b.ev.length])));
    c.assertNoGaps();
  });

  test("blocked storage: runs from memory and marks the player ephemeral", async (t) => {
    const c = await open(t, { before: () => Object.defineProperty(window, "localStorage", { get() { throw new DOMException("denied", "SecurityError"); } }) });
    const page = await c.open();
    await track(page, "level_fail", 3);
    await page.clock.runFor(30 * SECOND);
    await until("events", () => c.count("level_fail") == 3);
    assert.equal(c.batches[0].eph, true);
    assert.deepEqual(await page.evaluate(() => errors), []);
  });

  test("storage filled by someone else is left alone, and events still arrive", async (t) => {
    const c = await open(t);
    const blank = await c.open("blank");
    const size = await blank.evaluate(() => {
      let block = "x".repeat(1 << 20), s = "";
      while (block) { try { localStorage.setItem("save", s + block); s += block; } catch { block = block.slice(block.length >> 1 || 1); } }
      return s.length;
    });
    const page = await c.open();
    await track(page, "level_fail", 3);
    await page.clock.runFor(30 * SECOND);
    await until("events", () => c.count("level_fail") == 3);
    assert.equal(await page.evaluate(() => localStorage.save.length), size);
    assert.deepEqual(await page.evaluate(() => errors), []);
  });

  test("the origin keeps at most 500 KB, drops the oldest first and reports it", async (t) => {
    const c = await open(t);
    const page = await c.open();
    await c.context.setOffline(true);
    const pad = "x".repeat(200);
    let total = 0;
    for (let s = 0; s < 3; s++) {
      for (let i = 0; i < 8; i++) {
        await track(page, "level_start", 100, { s, pad });
        total += 100;
        await page.evaluate(() => g.track("level_fail")); // saves
        assert.ok((await storedSize(page)) <= 500 * 1024);
      }
      await setHidden(page, true);
      await page.clock.fastForward(31 * MINUTE);
      await setHidden(page, false);
    }
    assert.ok((await storedSize(page)) > 420e3, "dropped more than necessary");
    await c.context.setOffline(false);
    await page.clock.runFor(MINUTE);
    await until("empty queue", async () => { await page.clock.runFor(10 * SECOND); return (await stored(page)).length <= 2; }, 20000);
    const got = [...c.events.values()].filter((e) => e.n == "level_start");
    assert.equal(got.filter((e) => e.p.s == 2).length, 800, "the newest session was damaged");
    assert.ok(got.length < total);
    const seqs = 3 * (1 + 8 * 101); // per session: start, events, saves; pings may add a few
    assert.ok(Math.abs(c.events.size + c.dropped - seqs) <= 6, `${c.events.size} + ${c.dropped} vs ${seqs}`);
  });

  test("data older than 30 days is dropped; 29 days is kept", async (t) => {
    for (const [days, kept] of [[29, 1], [31, 0]]) {
      const c = await open(t);
      const page = await c.open();
      c.reply = () => 503;
      await track(page, "level_fail");
      await page.goto(c.url + "blank");
      await page.clock.fastForward(days * DAY);
      c.reply = () => 204;
      await page.goto(c.url);
      await page.clock.runFor(MINUTE);
      await until("the new session", () => c.count("session_start") >= 1);
      await page.waitForTimeout(200);
      await page.clock.runFor(6 * MINUTE);
      await page.waitForTimeout(200);
      assert.equal(c.count("level_fail"), kept, `${days} days`);
    }
  });

  test("consent: pending stores and sends nothing, granted releases it, denied erases it", async (t) => {
    const c = await open(t, { init: { consent: undefined } });
    const page = await c.open();
    await track(page, "level_fail", 2);
    await page.clock.runFor(MINUTE);
    await setHidden(page, true);
    await setHidden(page, false);
    assert.deepEqual([await page.evaluate(() => localStorage.length), c.batches.length], [0, 0]);
    await page.evaluate(() => g.setConsent("granted"));
    await page.clock.runFor(30 * SECOND);
    await until("events", () => c.count("level_fail") == 2);
    c.assertNoGaps();
    await track(page, "level_fail");
    await page.evaluate(() => g.setConsent("denied"));
    const sent = c.batches.length;
    await track(page, "level_fail");
    await page.evaluate(() => g.flush());
    await page.clock.runFor(6 * MINUTE);
    assert.deepEqual([await page.evaluate(() => localStorage.length), c.batches.length], [0, sent]);
  });

  test("consent withdrawn during a request does not block later uploads", async (t) => {
    const c = await open(t);
    const page = await c.open();
    let release;
    c.reply = (b, n) => (n == 1 ? new Promise((r) => (release = () => r(204))) : 204);
    await page.evaluate(() => g.flush());
    await until("request", () => release);
    await page.evaluate(() => g.setConsent("denied"));
    release();
    await page.waitForTimeout(200);
    await page.evaluate(() => g.setConsent("granted"));
    await track(page, "level_fail");
    await page.evaluate(() => g.flush());
    await until("event", () => c.count("level_fail") == 1);
    assert.notEqual(c.batches[0].uid, c.batches.at(-1).uid);
  });

  test("a new session starts after 30 min hidden, not after 29", async (t) => {
    const c = await open(t);
    const page = await c.open();
    for (const minutes of [29, 31]) {
      await setHidden(page, true);
      await page.clock.fastForward(minutes * MINUTE);
      await setHidden(page, false);
    }
    await page.clock.runFor(30 * SECOND);
    await until("two sessions", () => c.count("session_start") == 2);
    assert.deepEqual([...c.events.values()].filter((e) => e.n == "session_start").map((e) => e.p.first), [true, false]);
    assert.ok([...c.events.values()].every((e) => e.a < 2 * MINUTE), "hidden time was counted as play");
  });

  test("play time checkpointed before a crash is reported by the next page", async (t) => {
    const c = await open(t);
    c.reply = () => 503;
    const page = await c.open();
    await track(page, "level_fail");
    await page.clock.runFor(4 * MINUTE);
    const cdp = await c.context.newCDPSession(page);
    cdp.send("Page.crash").catch(() => {});
    await new Promise((r) => page.once("crash", r));
    c.reply = () => 204;
    await page.close();
    const next = await c.context.newPage();
    await next.clock.fastForward(5 * MINUTE);
    await next.goto(c.url);
    await next.clock.runFor(MINUTE);
    await until("old session", () => c.count("level_fail") == 1);
    await until("its play time", () => [...c.events.values()].some((e) => e.n == "session_ping" && e.a >= 3 * MINUTE));
    c.assertNoGaps();
  });

  test("two tabs keep separate queues", async (t) => {
    const c = await open(t);
    const [a, b] = [await c.open(), await c.open()];
    for (let i = 0; i < 10; i++) {
      await Promise.all([track(a, "level_fail", 3), track(b, "level_clear", 3)]);
      await a.clock.runFor(45 * SECOND); // the clock is shared by the context
    }
    await until("all events", async () => { await a.clock.runFor(MINUTE); return c.count("level_fail") + c.count("level_clear") == 60; });
    c.assertNoGaps();
  });

  test("413 splits, 400 and 403 delete", async (t) => {
    const c = await open(t);
    const page = await c.open();
    c.reply = (b) => (b.ev.length > 7 ? 413 : 204);
    await track(page, "level_start", 300);
    await page.evaluate(() => g.flush());
    await until("all events in small batches", () => c.count("level_start") == 300);
    c.assertNoGaps();
    for (const status of [400, 403]) {
      c.reply = () => status;
      const n = c.batches.length;
      await track(page, "level_fail");
      await page.evaluate(() => g.flush());
      await until("refusal", () => c.batches.length > n);
      await until("deletion", async () => (await stored(page)).length == 3); // uid, header, dropped
    }
    c.reply = () => 204;
    await track(page, "level_quit");
    await page.evaluate(() => g.flush());
    await until("report", () => c.count("level_quit") == 1);
    assert.equal(c.dropped, 2);
    assert.equal(c.count("level_fail"), 0);
  });

  test("bad input never throws and never produces an invalid batch", async (t) => {
    const c = await open(t);
    const page = await c.open();
    await page.evaluate(() => {
      const loop = {}; loop.loop = loop;
      for (const p of [null, 5, "x", loop, { a: NaN, b: Infinity, c: loop, d: undefined, e: "é😀".repeat(500), f: () => 1, ok: true }]) g.track("level_fail", p);
      g.track(); g.track(null); g.track({}); g.track("x".repeat(1e5)); g.setConsent("granted");
      for (const o of [undefined, {}, { endpoint: "" }, { endpoint: 5, key: 1 }]) { const x = guelta.init(o); x.track("a"); x.flush(); x.setConsent("denied"); }
      Storage.prototype.setItem = () => { throw new Error("full"); };
      g.track("level_clear"); g.flush();
    });
    await until("events", () => c.count("level_clear") == 1);
    const props = [...c.events.values()].filter((e) => e.n == "level_fail").map((e) => e.p);
    assert.deepEqual(props.at(-1).ok, true);
    assert.equal(props.at(-1).e.length, 256);
    assert.deepEqual(Object.keys(props.at(-1)), ["e", "ok"]);
    assert.deepEqual(await page.evaluate(() => errors), []);
  });

  test("a page that loads hidden keeps its events and has one session", async (t) => {
    const c = await open(t, { before: () => Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" }) });
    const page = await c.open();
    await track(page, "level_start");
    await page.clock.runFor(SECOND);
    await setHidden(page, false);
    await page.clock.runFor(30 * SECOND);
    await until("the event", () => c.count("level_start") == 1);
    assert.equal(c.assertNoGaps(), 1);
    assert.equal(c.count("session_start"), 1);
  });

  test("events tracked while hidden are stored, and survive the end of the session", async (t) => {
    const c = await open(t);
    const page = await c.open();
    await setHidden(page, true);
    await track(page, "level_start");
    await page.clock.runFor(MINUTE);
    assert.ok(await page.evaluate(() => Object.values(localStorage).some((v) => v.includes("level_start"))), "not stored while hidden");
    await page.clock.fastForward(31 * MINUTE);
    await track(page, "level_start"); // not saved before the session ends
    await setHidden(page, false);
    await until("both events", async () => { await page.clock.runFor(MINUTE); return c.count("level_start") == 2; });
    assert.equal(c.assertNoGaps(), 2);
  });

  test("a hidden offline page and the page that adopts its session never reuse a number", async (t) => {
    const c = await open(t);
    const a = await c.open();
    const cdp = await c.context.newCDPSession(a);
    const offline = (offline) => cdp.send("Network.emulateNetworkConditions", { offline, latency: 0, downloadThroughput: -1, uploadThroughput: -1 });
    await cdp.send("Network.enable");
    await offline(true); // this page only
    await track(a, "level_start");
    await a.clock.runFor(15 * SECOND);
    await setHidden(a, true);
    const b = await c.context.newPage();
    await b.clock.fastForward(5 * MINUTE);
    await b.goto(c.url);
    await b.clock.runFor(MINUTE);
    await until("adoption", () => c.count("level_start") == 1);
    await setHidden(a, false);
    await track(a, "level_clear");
    await offline(false);
    await a.evaluate(() => g.flush());
    await until("the later event", async () => { await a.clock.runFor(MINUTE); return c.count("level_clear") == 1; });
    assert.equal(c.assertNoGaps(), 2);
  });

  test("storage that fills up during a session never leads to a reused number", async (t) => {
    const c = await open(t);
    const page = await c.open();
    await track(page, "level_start");
    await page.clock.runFor(25 * SECOND);
    await until("first batch", async () => c.count("level_start") == 1 && (await stored(page)).length == 2);
    await page.clock.runFor(75 * SECOND); // leaves play time in the stored header
    await page.evaluate(() => {
      let block = "x".repeat(1 << 20), s = "";
      while (block) { try { localStorage.setItem("save", s + block); s += block; } catch { block = block.slice(block.length >> 1 || 1); } }
    });
    await track(page, "level_clear", 5);
    await page.evaluate(() => g.flush());
    await until("events from memory", () => c.count("level_clear") == 5);
    await page.evaluate(() => localStorage.removeItem("save"));
    await page.goto(c.url + "blank");
    await page.clock.fastForward(5 * MINUTE);
    await page.goto(c.url);
    await page.clock.runFor(MINUTE);
    await until("the next session", () => c.count("session_start") == 2);
    await page.waitForTimeout(300);
    assert.equal(c.assertNoGaps(), 2);
  });

  test("batches shrink on a link too slow for them", async (t) => {
    for (const slow of [() => 408, () => new Promise(() => {})]) {
      const c = await open(t);
      const page = await c.open();
      c.reply = (b) => (b.bytes > 15000 ? slow() : 204);
      await track(page, "level_start", 600, { pad: "x".repeat(60) });
      await page.evaluate(() => g.flush());
      await until("all events", async () => { await page.clock.runFor(30 * SECOND); return c.count("level_start") == 600; }, 15000);
      c.assertNoGaps();
    }
  });

  test("draining leftovers at startup does not replace the upload at 20 s", async (t) => {
    const c = await open(t);
    c.reply = () => 503;
    const page = await c.open();
    await track(page, "level_fail");
    await page.goto(c.url + "blank");
    await page.clock.fastForward(5 * MINUTE);
    c.reply = () => 204;
    await page.goto(c.url);
    await page.clock.runFor(12 * SECOND);
    await until("leftovers", () => c.count("level_fail") == 1);
    await track(page, "level_start");
    await page.clock.runFor(20 * SECOND);
    await until("early upload", () => c.count("level_start") == 1);
  });

  test("consent withdrawn in one tab stops the others", async (t) => {
    const c = await open(t);
    const [a, b] = [await c.open(), await c.open()];
    await b.evaluate(() => g.flush());
    await until("first batch", () => c.batches.length == 1);
    const old = c.batches[0].uid;
    await a.evaluate(() => g.setConsent("denied"));
    await b.waitForTimeout(200);
    await track(b, "level_fail");
    await b.clock.runFor(6 * MINUTE);
    await b.waitForTimeout(200);
    assert.deepEqual([await b.evaluate(() => localStorage.length), c.batches.length], [0, 1]);
    // Withdrawn and granted again at once: the other tab goes on under the new ID.
    await a.evaluate(() => g.setConsent("granted"));
    await b.waitForTimeout(200);
    await a.evaluate(() => { g.setConsent("denied"); g.setConsent("granted"); });
    await b.waitForTimeout(200);
    const n = c.batches.length;
    await track(b, "level_clear");
    await b.evaluate(() => g.flush());
    await until("event", () => c.count("level_clear") == 1);
    const uid = await a.evaluate(() => localStorage["guelta:pk:uid"]);
    assert.notEqual(uid, old);
    assert.ok(c.batches.slice(n).every((x) => x.uid == uid));
  });

  test("version and key are always sent as text", async (t) => {
    for (const [init, av, key] of [[{ version: 1.4, key: 5 }, "1.4", "5"], [{ version: undefined }, "", "pk"]]) {
      const c = await open(t, { init });
      const page = await c.open();
      await page.evaluate(() => g.flush());
      await until("a batch", () => c.batches.length == 1);
      assert.deepEqual([c.batches[0].av, c.batches[0].key], [av, key]);
    }
  });

  // The whole browser dies, as when Android kills the app. Chromium itself writes
  // localStorage to disk with a delay, which the SDK cannot shorten.
  test("events survive a killed browser", async (t) => {
    const c = await start(t, { clock: false });
    const profile = mkdtempSync(join(tmpdir(), "guelta-"));
    t.after(() => rmSync(profile, { recursive: true, force: true }));
    c.reply = () => 503;
    let server = await chromium.launchPersistentContext(profile);
    let page = await server.newPage();
    await page.goto(c.url);
    await track(page, "level_fail", 5);
    await page.waitForTimeout(8000);
    const cdp = await server.browser().newBrowserCDPSession();
    const { processInfo } = await cdp.send("SystemInfo.getProcessInfo");
    process.kill(processInfo.find((p) => p.type == "browser").id, "SIGKILL");
    await until("exit", () => page.isClosed());
    c.reply = () => 204;
    server = await chromium.launchPersistentContext(profile);
    t.after(() => server.close());
    await server.clock.install({ time: Date.now() + 5 * MINUTE });
    page = await server.newPage();
    await page.goto(c.url);
    await page.clock.runFor(MINUTE);
    await until("the old events", () => c.count("level_fail") == 5);
    c.assertNoGaps();
  });
});
