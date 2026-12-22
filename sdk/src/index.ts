// Guelta browser SDK. See docs/design.md for the reasoning and docs/protocol.md for
// the wire format. Rule one: never harm the game, so nothing here may throw.

declare const SDK_VERSION: string;

export type Consent = "granted" | "pending" | "denied";
export type Props = Record<string, string | number | boolean | null | undefined>;

export interface Options {
  /** Base URL including any prefix, e.g. `https://t.example.com/g`. Empty disables the SDK. */
  endpoint: string;
  /** Public write key. */
  key: string;
  /** Version of the game. */
  version: string;
  /** Defaults to `pending`: events wait in memory until consent is granted. */
  consent?: Consent;
}

export interface Guelta {
  track(name: string, props?: Props): void;
  flush(): void;
  setConsent(consent: Consent): void;
}

/** Storage. Keys are `guelta:<write key>:<sid>:<first seq>`, or `...:h` for the header. */
interface Store {
  get(k: string): string | null;
  set(k: string, v: string): void; // may throw when full
  del(k: string): void;
  keys(): string[];
}

/** What a later page needs to finish sending a session. */
interface Header {
  u: string; // uid
  t: number; // t0
  v: string; // app version
  b: string; // SDK version
  c: object; // ctx
  e: boolean; // uid could not be persisted
  s: number; // last written, wall clock
  a: number; // active ms so far
  l: number; // active ms stamped on the last event
  q: number; // next seq
}

interface Session {
  prefix: string; // guelta:<write key>:<sid>:
  chunks: number[]; // first seq of each chunk, ascending
  seen: number;
}

const SECOND = 1000;
const MINUTE = 60 * SECOND;
const ROOT = "guelta:";
const MAX_STORED = 500 * 1024; // characters, shared by every game on the origin
const MAX_AGE = 30 * 24 * 60 * MINUTE;
const MAX_BATCH = 47 * 1024; // events only; with the envelope the body stays under 48 KB
const MAX_BATCH_EVENTS = 500;
const MAX_EVENT = 16 * 1024;
const MAX_WAITING = 1000; // events held in memory while consent is pending
const CHUNK = 8 * 1024;
const CRITICAL = /^(level_(clear|fail|quit)|ad_(not_)?completed)$/;

const wall = () => Date.now();
const mono = () => (typeof performance == "object" ? performance.now() : wall());

function randomId(): string {
  const b = new Uint8Array(16);
  try {
    crypto.getRandomValues(b);
  } catch (_) {
    for (let i = 0; i < 16; i++) b[i] = Math.random() * 256;
  }
  return Array.from(b, (x) => (x + 256).toString(16).slice(1)).join("");
}

/** Upper bound of the UTF-8 length. */
function byteLength(s: string): number {
  let n = s.length;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c > 127) n += c > 2047 ? 2 : 1;
  }
  return n;
}

function memoryStore(): Store {
  const m = new Map<string, string>();
  return {
    get: (k) => m.get(k) || null,
    set: (k, v) => void m.set(k, v),
    del: (k) => void m.delete(k),
    keys: () => Array.from(m.keys()),
  };
}

function browserStore(): Store {
  try {
    const l = window.localStorage; // throws when storage is blocked
    l.getItem(ROOT);
    return {
      get: (k) => l.getItem(k),
      set: (k, v) => l.setItem(k, v),
      del: (k) => l.removeItem(k),
      keys: () => Object.keys(l).filter((k) => k.indexOf(ROOT) == 0),
    };
  } catch (_) {
    return memoryStore();
  }
}

function context(): object {
  const n = navigator as any;
  return {
    lang: n.language,
    tz: -new Date().getTimezoneOffset(),
    sw: screen.width,
    sh: screen.height,
    dpr: Math.round(devicePixelRatio * 100) / 100,
    mem: n.deviceMemory,
    net: n.connection && n.connection.effectiveType,
  };
}

function encode(q: number, n: string, t: number, a: number, props?: Props): string {
  const p: Props = {};
  for (const k in props) {
    const v = props[k];
    if (typeof v == "string") p[k] = v.slice(0, 256);
    else if (typeof v == "boolean" || (typeof v == "number" && isFinite(v))) p[k] = v;
  }
  return JSON.stringify({ q, n, t, a: Math.round(a), p });
}

/** Orders the numeric chunk keys of one session without parsing them. */
const byLength = (a: string, b: string) => a.length - b.length || (a < b ? -1 : 1);

const countEvents = (chunk: string | null) => (chunk ? JSON.parse(`[${chunk}]`).length : 0);

function create(o: Options): Guelta {
  const url = o.endpoint.replace(/\/+$/, "") + "/v1/b";
  const base = ROOT + o.key + ":";
  const uidKey = base + "uid";
  const version = "" + (o.version || ""); // the server refuses anything but text

  let consent: Consent = "pending";
  let following = false; // stopped because another tab withdrew consent
  let store = memoryStore();
  let written = 0; // characters written since the last exact count
  let uid = "";
  let ephemeral = false;
  let ctx: object = {};

  // Current session.
  let own = ""; // key prefix
  let t0 = 0;
  let seq = 0;
  let active = 0;
  let lastActive = 0; // as stamped on the last event
  let waiting: [number, string][] = []; // events not yet stored
  let tail = ""; // last chunk, still growing
  let tailSeq = 0;
  let uploaded = false; // the early upload was attempted

  // Clocks and upload state.
  let visible = document.visibilityState != "hidden";
  let mark = mono();
  let hiddenAt = wall(); // the page may load hidden
  let savedAt = mono();
  let triedAt = mono();
  let retryAt = 0;
  let failures = 0;
  let requests = 0;
  const inFlight = new Set<string>(); // chunks sent on exit; leaving is reported twice

  // --- Session -------------------------------------------------------------

  function clock(): void {
    const now = mono();
    // Ticks come every 10 s, so a longer gap means the device slept.
    if (visible) active += Math.min(Math.max(now - mark, 0), MINUTE);
    mark = now;
  }

  function reset(): void {
    own = base + randomId() + ":";
    t0 = wall();
    seq = 2; // 1 is session_start, which is added by begin()
    active = lastActive = 0;
    waiting = [];
    tail = "";
    uploaded = false;
    mark = mono();
  }

  function begin(first: boolean): void {
    waiting.unshift([1, encode(1, "session_start", t0, 0, { first })]);
    save();
  }

  function push(name: string, props?: Props): void {
    clock();
    const e = encode(seq, name, wall(), active, props);
    if (e.length > MAX_EVENT) return discard(base, 1);
    waiting.push([seq++, e]);
    lastActive = active;
    if (consent == "pending" && waiting.length > MAX_WAITING) waiting.shift();
  }

  // --- Storage -------------------------------------------------------------

  function sessions(prefix: string): Session[] {
    const found: Record<string, Session> = {};
    for (const k of store.keys().sort(byLength)) {
      const m = /^(.*:[0-9a-f]{32}:)(h|\d+)$/.exec(k);
      if (!m || k.indexOf(prefix)) continue;
      const s = found[m[1]] || (found[m[1]] = { prefix: m[1], chunks: [], seen: 0 });
      if (m[2] == "h") s.seen = (header(m[1]) || { s: 0 }).s;
      else s.chunks.push(+m[2]);
    }
    return Object.keys(found)
      .map((k) => found[k])
      .sort((a, b) => a.seen - b.seen);
  }

  function header(prefix: string): Header | null {
    try {
      return JSON.parse(store.get(prefix + "h") as string);
    } catch (_) {
      return null;
    }
  }

  function discard(keyBase: string, n: number): void {
    if (n && consent == "granted") write(keyBase + "dropped", "" + (+(store.get(keyBase + "dropped") || 0) + n));
  }

  /** Removes chunks, oldest first, until `need` characters are freed. */
  function trim(s: Session, need: number, keep = 0): number {
    let freed = 0;
    let lost = 0;
    while (s.chunks.length > keep && freed < need) {
      const k = s.prefix + s.chunks.shift();
      const chunk = store.get(k) || "";
      try {
        lost += countEvents(chunk);
      } catch (_) {}
      store.del(k);
      freed += k.length + chunk.length;
    }
    if (!s.chunks.length) store.del(s.prefix + "h");
    discard(s.prefix.slice(0, -33), lost);
    return freed;
  }

  /** Frees space, from the oldest session of any game on this origin first. */
  function free(need: number, includeOwn?: boolean): number {
    const all = sessions(ROOT);
    let freed = 0;
    for (const s of all) if (s.prefix != own && freed < need) freed += trim(s, need - freed);
    if (includeOwn) for (const s of all) if (s.prefix == own) freed += trim(s, need - freed, 1);
    return freed;
  }

  function write(k: string, v: string): void {
    for (;;) {
      try {
        store.set(k, v);
        written += v.length;
        return;
      } catch (_) {
        // Full. Give up our oldest data first, then fall back to memory.
        if (free(4 * CHUNK)) continue;
        const h = header(own);
        if (h) {
          // The stored part of this session will be sent by a later page. It must not add
          // a ping there, because this page goes on using the sequence numbers.
          h.a = 0;
          try {
            store.set(own + "h", JSON.stringify(h));
          } catch (_) {}
        }
        store = memoryStore();
      }
    }
  }

  function enforceCap(): void {
    if (written <= MAX_STORED) return;
    written = store.keys().reduce((n, k) => n + k.length + (store.get(k) || "").length, 0);
    // Leave some room, so that this does not run on every save.
    if (written > MAX_STORED) written -= free(written - MAX_STORED * 0.9, true);
  }

  function save(): void {
    if (consent != "granted") return;
    clock();
    savedAt = mono();
    const h: Header = {
      u: uid, t: t0, v: version, b: SDK_VERSION, c: ctx, e: ephemeral,
      s: wall(), a: active, l: lastActive, q: seq,
    };
    write(own + "h", JSON.stringify(h));
    const events = waiting;
    waiting = [];
    events.forEach(([q, e], i) => {
      if (tail) tail += "," + e;
      else {
        tail = e;
        tailSeq = q;
      }
      const full = tail.length > CHUNK;
      if (full || i == events.length - 1) write(own + tailSeq, tail);
      if (full) tail = "";
    });
    enforceCap();
  }

  // --- Upload --------------------------------------------------------------

  /** Sessions of this game that can be sent: ours, then those no live page is using. */
  function sendable(): Session[] {
    const all = sessions(base);
    return all
      .filter((s) => s.prefix == own)
      .concat(all.filter((s) => s.prefix != own && Math.abs(wall() - s.seen) > 2 * MINUTE));
  }

  function flush(leaving?: boolean): void {
    if (consent != "granted") return;
    const blocked = navigator.onLine === false || (!leaving && (requests > 0 || mono() < retryAt));
    clock();
    // On exit even when offline: if another page adopts this session while it is hidden, no
    // play time is left to report, so that page never uses our next sequence number.
    if ((leaving || !blocked) && active - lastActive >= SECOND) push("session_ping");
    if (!blocked) {
      uploaded = active >= 19 * SECOND; // draining leftovers at startup does not count
      triedAt = mono();
    }
    save();
    if (!blocked) send(leaving);
  }

  function send(leaving?: boolean): void {
    for (const s of sendable()) {
      const mine = s.prefix == own;
      if (leaving && !mine) return;
      const h = header(s.prefix);
      if (!h || (h.s > 1.6e12 && wall() - h.s > MAX_AGE)) {
        trim(s, Infinity);
        continue;
      }
      if (!mine && h.a - h.l >= SECOND) {
        // Play time after the last event was only checkpointed; report it now.
        write(s.prefix + h.q, encode(h.q, "session_ping", h.s, h.a));
        s.chunks.push(h.q++);
        h.l = h.a;
        write(s.prefix + "h", JSON.stringify(h));
      }
      if (post(s, h, leaving)) return;
      if (!mine && !s.chunks.length) store.del(s.prefix + "h");
    }
  }

  let batchLimit = MAX_BATCH;

  /** Sends the oldest chunks of one session. Returns false if there is nothing to send. */
  function post(s: Session, h: Header, leaving?: boolean): boolean {
    const from = store;
    const keys: string[] = [];
    const chunks: string[] = [];
    let size = 0;
    let count = 0;
    for (const q of s.chunks) {
      const k = s.prefix + q;
      const chunk = inFlight.has(k) ? null : from.get(k);
      if (!chunk) continue;
      size += byteLength(chunk) + 1;
      count += chunk.split("},{").length; // never too low
      if (keys.length && (size > batchLimit || count > MAX_BATCH_EVENTS)) break;
      keys.push(k);
      chunks.push(chunk);
      if (s.prefix == own && q == tailSeq) tail = ""; // never grow a chunk that was sent
    }
    if (!keys.length) return false;

    const dropped = +(from.get(base + "dropped") || 0);
    const meta = JSON.stringify({
      v: 1, key: "" + o.key, uid: h.u, sid: s.prefix.slice(-33, -1), t0: h.t, sent: wall(),
      av: h.v, sv: h.b, eph: h.e || undefined, dropped: dropped || undefined, ctx: h.c,
    });
    const body = `${meta.slice(0, -1)},"ev":[${chunks.join(",")}]}`;

    if (leaving && !("keepalive" in Request.prototype)) {
      // Old browsers cancel fetch on exit. A beacon cannot confirm, so keep the events.
      navigator.sendBeacon(url, body);
      return true;
    }

    const remove = (lost: boolean) => {
      let n = 0;
      keys.forEach((k, i) => {
        if (from.get(k) != chunks[i]) return; // already handled, or erased
        from.del(k);
        n += lost ? countEvents(chunks[i]) : 0;
      });
      discard(base, n);
    };
    let settled = false;
    const done = (status: number) => {
      const late = settled; // answered after the timeout
      if (!late) {
        settled = true;
        clearTimeout(timer);
        requests--;
        keys.forEach((k) => inFlight.delete(k));
      }
      if (consent != "granted") return;
      const confirmed = status == 204; // not any 2xx: a captive portal may answer 200
      if (confirmed) {
        remove(false);
        const left = +(from.get(base + "dropped") || 0) - dropped;
        if (dropped) left > 0 ? write(base + "dropped", "" + left) : from.del(base + "dropped");
      }
      if (late) return;
      if (status == 400 || status == 403) remove(true);
      else if (status == 413) split(keys, chunks, remove);
      else if (!confirmed) {
        if (status == 408) batchLimit /= 2; // too slow for this size; one chunk always goes
        retryAt = mono() + Math.min(30 * SECOND * Math.pow(2, failures++), 15 * MINUTE) * (0.75 + Math.random() / 2);
        return;
      }
      failures = retryAt = 0;
      if (!requests) send();
    };
    const finish = (status: number) => guard(() => done(status));

    // Browsers allow 64 KB of keepalive bodies at a time and are slow to release them, so
    // keepalive is saved for the exit. The exit batch repeats whatever an ordinary request
    // was carrying, since the browser may cancel that one.
    requests++;
    if (leaving) keys.forEach((k) => inFlight.add(k));
    const timer = setTimeout(() => finish(408), MINUTE);
    fetch(url, { method: "POST", body, keepalive: leaving, credentials: "omit" }).then(
      (r) => finish(r.status),
      () => finish(0),
    );
    return true;
  }

  function split(keys: string[], chunks: string[], remove: (lost: boolean) => void): void {
    if (keys.length > 1) {
      batchLimit /= 2;
      return;
    }
    const events: { q: number }[] = JSON.parse(`[${chunks[0]}]`);
    if (events.length < 2) return remove(true);
    const text = (part: object[]) => JSON.stringify(part).slice(1, -1);
    const half = events.length >> 1;
    const prefix = keys[0].slice(0, keys[0].lastIndexOf(":") + 1);
    write(prefix + events[half].q, text(events.slice(half)));
    write(keys[0], text(events.slice(0, half)));
  }

  // --- Lifecycle -----------------------------------------------------------

  /** Stops collecting and erases the stored keys that start with `prefix`. */
  function stop(next: Consent, prefix: string): void {
    consent = next;
    const erase = (s: Store) => s.keys().forEach((k) => k.indexOf(prefix) || s.del(k));
    erase(store);
    erase(browserStore());
    store = memoryStore();
    reset();
  }

  function setConsent(next: Consent): void {
    following = false;
    if (next == consent) return;
    if (next == "granted") {
      if (consent == "denied") reset();
      consent = next;
      store = browserStore();
      written = MAX_STORED + 1; // unknown: count on the first save
      ctx = context();
      uid = store.get(uidKey) || "";
      const first = !uid;
      if (first) {
        uid = randomId();
        write(uidKey, uid);
        ephemeral = browserStore().get(uidKey) != uid;
      }
      begin(first);
    } else {
      // Withdrawing consent, to either state, erases everything stored for this game.
      stop(next, base);
    }
  }

  function onVisibility(): void {
    const hidden = document.visibilityState == "hidden";
    if (hidden == !visible) return;
    clock();
    visible = !hidden;
    if (hidden) {
      hiddenAt = wall();
      flush(true);
    } else if (consent == "granted" && Math.abs(wall() - hiddenAt) > 30 * MINUTE) {
      save();
      reset();
      begin(false);
    }
  }

  function tick(): void {
    clock();
    // Limits are 1 s short of a multiple of 10 s, so that a tick is never just too early.
    const now = mono();
    if (now - savedAt >= 29 * SECOND && (visible || waiting.length)) save();
    if (!visible || navigator.onLine === false) return;
    if ((!uploaded && active >= 19 * SECOND) || now - triedAt >= 299 * SECOND || (failures && now >= retryAt)) flush();
  }

  const guard = (f: () => void) => {
    try {
      f();
    } catch (_) {}
  };

  document.addEventListener("visibilitychange", () => guard(onVisibility));
  window.addEventListener("pagehide", () => guard(() => flush(true)));
  window.addEventListener("online", () =>
    guard(() => {
      retryAt = 0;
      flush();
    }),
  );
  window.addEventListener("storage", (e) =>
    guard(() => {
      // Another tab withdrew consent, or granted it again. Erase only our own data: that
      // tab erased the rest, and may already have stored a new ID.
      if (e.key != uidKey) return;
      if (e.newValue) following && setConsent("granted");
      else if (consent == "granted") {
        stop("denied", own);
        following = true;
      }
    }),
  );
  setInterval(() => guard(tick), 10 * SECOND);
  setTimeout(() => guard(() => sendable().length > 1 && flush()), (5 + Math.random() * 5) * SECOND);

  reset();
  guard(() => setConsent(o.consent || "pending"));

  return {
    track: (name, props) =>
      guard(() => {
        if (consent == "denied") return;
        push(name, props);
        if (CRITICAL.test(name)) save();
      }),
    flush: () => guard(() => flush()),
    setConsent: (c) => guard(() => setConsent(c)),
  };
}

export function init(options: Options): Guelta {
  try {
    if (options.endpoint && typeof fetch == "function") return create(options);
  } catch (_) {}
  const nothing = () => {};
  return { track: nothing, flush: nothing, setConsent: nothing };
}
