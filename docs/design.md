# Design

## Goals

1. **Never harm the game.** No thrown errors, no blocking, no visible jank, no dependency on the network.
2. **Survive bad networks.** Events are kept on the device until the server confirms them.
3. **Low overhead.** SDK under 3.5 KB gzipped; storage writes at most every 30 s plus key moments.
4. **Accept freely, analyse later.** New events and properties need no server or schema change.
5. **Operable by one person.** One binary with no runtime dependency except ClickHouse.

Not goals: real-time analytics, session replay, autocapture, feature flags, a custom dashboard UI, ad attribution.

## Delivery guarantee

Delivery is **at least once from device storage to ClickHouse, and deduplicated when queried**. An event is lost only if:

- the page dies before the event is first written to storage (up to 30 s of non-critical events);
- the whole browser or app is killed before it writes `localStorage` to disk. Chromium does this about once a minute (measured on desktop: lost at 52 s, kept at 58 s), and a page cannot hasten it. A crashed tab is not affected, and an app is normally hidden before it is killed, which triggers an upload;
- the player never returns and the last upload failed;
- the browser clears storage, or the local cap or age limit is reached;
- the server's disk is lost before its spool is loaded.

Loss is measurable: `seq` increases by one per event within a session, so gaps show what is missing.

## Client SDK

TypeScript, no dependencies, ES2015 output, shipped as an ES module and a plain script.

```ts
const g = guelta.init({ endpoint, key, version, consent: "granted" });
g.track("level_fail", { level: 3, attempt: 2 });
g.flush();
g.setConsent("denied");   // stops collection and erases local data
```

An empty `endpoint` disables the SDK completely.

### Queue

- `track()` only appends to memory.
- Memory is persisted to `localStorage` every 30 s if changed, on critical events (level end, ad result), when the page is hidden, and **always before sending**. Events tracked while hidden are saved the same way and sent later.
- Each page session has its own storage keys, so two tabs never overwrite each other.
- A session is stored as chunks of about 8 KB. Only the last one is ever rewritten, so a save stays cheap however large the backlog is.
- At startup, queues from earlier sessions are adopted if untouched for 2 minutes. Sending one twice is harmless. The adopting page may add one `session_ping` for unreported play time, so a page reports its own play time whenever it is hidden, even offline; otherwise both could use the same `seq`.
- Caps: 500 KB and 30 days. The oldest events are dropped first and the drop is reported in `dropped`. The 500 KB are shared by all games on the origin, because browsers allow an origin only about 5 MB and game saves need it.
- If storage is full, the SDK frees its own old data, then continues in memory. The part already stored is sent by a later page. It never touches other keys.
- If storage is unavailable the SDK runs from memory and marks the player `ephemeral`.

### Upload

| Trigger | Reason |
|---|---|
| 20 s of visible time | Captures players who leave early and never return |
| Every 5 minutes | Normal cadence |
| Page hidden | Last reliable moment on mobile |
| Startup (about 5 s, with jitter) and `online` | Drains leftovers; does not replace the upload at 20 s |

- Events are deleted **only after a 204**. A captive portal may answer 200.
- `keepalive` is used only when the page is being hidden. Browsers allow 64 KB of such requests at a time and release it late, so using it for a backlog makes them refuse the next batch.
- The exit upload repeats events that an ordinary request was still carrying, because the browser may cancel that request.
- Browsers without `keepalive` use `sendBeacon` on exit. It cannot confirm delivery, so the events stay queued.
- Browsers without `fetch` are not supported; the SDK does nothing there.
- One request in flight at a time, except on exit. A request is given up after 60 s. Retries back off from 30 s to 15 min with jitter.
- Batches stay under 48 KB and 500 events. After a timeout or a 408 the limit is halved until the page closes, down to one chunk, so a very slow link still makes progress.

### Play time

Visible time is accumulated from a monotonic clock and stamped on every event as `active_ms`. The 30 s checkpoint updates the stored total without queuing an event. It becomes a single `session_ping` when a batch is built, so an idle player costs almost nothing.

### Consent

The default is `pending`: nothing is read, stored or sent until the game calls `setConsent("granted")` or passes it to `init`. Up to 1000 events wait in memory. Withdrawing consent erases the queue and the player ID, and stops other open tabs of the same game. Those resume under the new ID if consent is granted again.

### Cost

Measured in desktop Chromium slowed to 1/6 CPU speed: `track()` 0.06 ms, saving a critical event about 2 ms, saving 30 KB of events with a full queue 1 ms (worst 13 ms), starting an upload with a full queue 25 ms. Real low-end phones have not been measured.

## Server: `gueltad`

Go, standard library where practical. ClickHouse is reached over its HTTP interface.

```
request -> validate and normalise -> append to spool -> fsync -> 204
                                          |
                          sealed segment -> one INSERT -> delete segment
```

- **Spool.** Length- and checksum-prefixed records in append-only segments, sealed at 8 MB or 5 s. Concurrent requests share one fsync. An unreadable end is expected only in a segment left by a crash, where it was never acknowledged; it is logged. In any other place the reader skips to the next valid record, and the segment counts as damaged.
- **Loader.** One INSERT per segment, using the segment ID as `insert_deduplication_token`. A crash between INSERT and delete replays safely.
- **Bad rows.** One badly typed row fails a whole INSERT, so rows are strictly typed before they reach the spool. If ClickHouse still refuses a segment for its data, the loader halves it until the bad rows are isolated, stores those in `rejects` and loads the rest.
- **Failed segments.** A segment is moved to `failed/` if it has more than 50 bad rows, is damaged on disk (its readable part is loaded first), or keeps failing for an unknown reason, including a read error, while others load. It never blocks later segments. To retry one, stop `gueltad`, move the file back to the spool directory and start again.
- **Backpressure.** If ClickHouse is down the spool grows to its limit, then the server returns 503 and clients keep their data.
- **Single writer.** A lock file prevents two processes from sharing a spool directory.
- **Configuration.** Listen address, path prefix, ClickHouse URL, spool path and limit, trusted proxies, the secret for issued keys, and an optional list of apps with fixed keys.
- **Operations.** `/healthz` and `/metrics` on a separate private listener. Health covers accepting data (disk and spool space), not ClickHouse. After a failed write each health check tries the disk again, so it recovers without traffic. Alert on `guelta_spool_oldest_seconds` (loading has stalled) and `guelta_spool_failed_segments`.
- **Durability of ClickHouse.** By default ClickHouse does not fsync inserts, so a power cut could lose rows whose segment was already deleted. The schema turns fsync on.

### Write keys

An issued key is `pk1.<app ID>.<signature>`. The signature is HMAC-SHA256 of `guelta-key-v1:<app ID>` under `GUELTA_KEY_SECRET`, cut to 128 bits, in base64url. The server recomputes it, so a new app needs no configuration and no restart; `gueltad -key <app ID>` prints a key. To clients a key is an opaque string. The secret is permanent: after a change, released games get 403 and delete their events. If no secret is set at all, issued keys get 503, so clients keep their events. A single issued key cannot be revoked.

### Abuse

The write key ships in client code and is not a secret. The signature only stops invented app IDs. Protection is by body size, event count and rate limits. Per-IP limits must be generous because mobile carriers place many players behind one address. Per-app limits are the real ceiling. Defaults: 50 requests/s per IP (burst 500; IPv6 is grouped by /64) and 200 requests/s per app (burst 1000).

`ctx` is copied to every row, so it is capped at 16 entries and 1 KB. Invalid entries are ignored rather than failing the batch, because a 400 makes the client delete its data.

## Storage

See `schema/001_init.sql`. Main choices:

- **Deduplication key contains only values that are identical on every retry.** `event_time` is corrected per upload and so differs between retries; it is deliberately not in the key.
- **Partitions use the server clock.** Client clocks may say 1970 or 2091.
- **Query the `events` view, not `events_raw`.** The view removes retry duplicates.
- **Properties are a JSON column.** A property sent as both `3` and `"3"` is stored as two types, and `props.level.:Int64` returns NULL for the string. Dashboards should use `toInt64OrNull(toString(props.level))`.

The `dropped` count is stored on the first row of a batch only, so `sum(dropped)` over the view is correct.

Verified on ClickHouse 25.8.33: segment replay across two partitions, retries landing in different months, and invalid client clocks. Query speed is reported in [dashboards.md](dashboards.md#speed): 1.2 s for daily players and 3.7 s for session length, for 30 days over 60 million events; the level and retention cards are slower to scale.

## Expected load

Assuming 50,000 daily players, 3 sessions each and 40 events per session: 6 million events a day, about 70 per second on average, in roughly 5 requests per second. Peaks may be ten times higher. A single small server suffices.

Measured with `TestLoad` on one 4-core, 8 GB machine that also ran ClickHouse and the load generator, with 40 events per request:

| Load | Events/s | p50 | p99 |
|---|---|---|---|
| Steady 500 requests/s | 20,000 | 20 ms | 159 ms |
| 64 clients, as fast as possible | 50,000 | 46 ms | 105 ms |

No event was lost or duplicated, the backlog cleared 5 s after the load stopped, and `gueltad` peaked at 95 MB of memory. These runs last seconds; long-term merge load and query speed are not covered.

## Changing the endpoint

The endpoint is one build-time value: a base URL plus prefix. Released games keep the value they were built with, so an old endpoint must stay reachable after a move. Use a dedicated subdomain from the start, so that moves can be made in DNS or at the proxy.

## Milestones

| Stage | Deliverable | Done when | Status |
|---|---|---| --- |
| M0 | Design, protocol, events, schema | Protocol v1 is approved and frozen | Done |
| M1 | `gueltad` | Killing the process or stopping ClickHouse loses no acknowledged event and shows no duplicates; load test passes | Done |
| M2 | SDK | Offline, slow network, blocked storage and killed page tests pass in a real browser | Done |
| M3 | Metabase dashboards | Funnel and retention match a synthetic data set with known answers | Done |
| M4 | Pilot in one game | Loss is quantified against an independent count | **Next** |
| M5 | Public release | CI, examples and deployment guide complete | Planned |
