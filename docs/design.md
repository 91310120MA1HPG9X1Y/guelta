# Design

## Goals

1. **Never harm the game.** No thrown errors, no blocking, no visible jank, no dependency on the network.
2. **Survive bad networks.** Events are kept on the device until the server confirms them.
3. **Low overhead.** SDK under 3 KB gzipped; storage writes at most every 30 s plus key moments.
4. **Accept freely, analyse later.** New events and properties need no server or schema change.
5. **Operable by one person.** One binary with no runtime dependency except ClickHouse.

Not goals: real-time analytics, session replay, autocapture, feature flags, a custom dashboard UI, ad attribution.

## Delivery guarantee

Delivery is **at least once from device storage to ClickHouse, and deduplicated when queried**. An event is lost only if:

- the page dies before the event is first written to storage (up to 30 s of non-critical events);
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
- Memory is persisted to `localStorage` every 30 s if changed, on critical events (level end, ad result), when the page is hidden, and **always before sending**.
- Each page session has its own storage key, so two tabs never overwrite each other.
- At startup, queues from earlier sessions are adopted if untouched for 2 minutes. Sending one twice is harmless.
- Caps: 200 KB and 14 days. The oldest session is dropped first and the drop is reported in `dropped`.
- If storage is unavailable the SDK runs from memory and marks the player `ephemeral`.

### Upload

| Trigger | Reason |
|---|---|
| 20 s of visible time | Captures players who leave early and never return |
| Every 5 minutes | Normal cadence |
| Page hidden | Last reliable moment on mobile |
| Startup (about 5 s, with jitter) and `online` | Drains leftovers |

- Uses `fetch` with `keepalive`. Events are deleted **only after a 2xx response**.
- `sendBeacon` is the fallback when `fetch` is missing or refuses. It cannot confirm delivery, so the events stay queued.
- One request in flight at a time. Retries back off from 30 s to 15 min with jitter.
- Batches stay under 48 KB, below the browser's 64 KiB keepalive limit, which other scripts on the page share.

### Play time

Visible time is accumulated from a monotonic clock and stamped on every event as `active_ms`. The 30 s checkpoint updates the stored total without queuing an event. It becomes a single `session_ping` when a batch is built, so an idle player costs almost nothing.

## Server: `gueltad`

Go, standard library where practical. ClickHouse is reached over its HTTP interface.

```
request -> validate and normalise -> append to spool -> fsync -> 204
                                          |
                          sealed segment -> one INSERT -> delete segment
```

- **Spool.** Length- and checksum-prefixed records in append-only segments, sealed at 8 MB or 5 s. Concurrent requests share one fsync. After a crash, reading stops at the first incomplete record, which was never acknowledged.
- **Loader.** One INSERT per segment, using the segment ID as `insert_deduplication_token`. A crash between INSERT and delete replays safely.
- **Bad rows.** One badly typed row fails a whole INSERT, so rows are strictly typed before they reach the spool. If ClickHouse still refuses a segment for its data, the loader halves it until the bad rows are isolated, stores those in `rejects` and loads the rest.
- **Failed segments.** A segment is moved to `failed/` if it has more than 50 bad rows, is damaged on disk, or keeps failing for an unknown reason while others load. It never blocks later segments. To retry one, stop `gueltad`, move the file back to the spool directory and start again.
- **Backpressure.** If ClickHouse is down the spool grows to its limit, then the server returns 503 and clients keep their data.
- **Single writer.** A lock file prevents two processes from sharing a spool directory.
- **Configuration.** Listen address, path prefix, ClickHouse URL, spool path and limit, trusted proxies, and the app list (ID and public key).
- **Operations.** `/healthz` and `/metrics` on a separate private listener. Health covers accepting data (disk and spool space), not ClickHouse. Alert on `guelta_spool_oldest_seconds` (loading has stalled) and `guelta_spool_failed_segments`.
- **Durability of ClickHouse.** By default ClickHouse does not fsync inserts, so a power cut could lose rows whose segment was already deleted. The schema turns fsync on.

### Abuse

The write key ships in client code and is not a secret. Protection is by body size, event count and rate limits. Per-IP limits must be generous because mobile carriers place many players behind one address. Per-app limits are the real ceiling. Defaults: 50 requests/s per IP (burst 500; IPv6 is grouped by /64) and 200 requests/s per app (burst 1000).

`ctx` is copied to every row, so it is capped at 16 entries and 1 KB. Invalid entries are ignored rather than failing the batch, because a 400 makes the client delete its data.

## Storage

See `schema/001_init.sql`. Main choices:

- **Deduplication key contains only values that are identical on every retry.** `event_time` is corrected per upload and so differs between retries; it is deliberately not in the key.
- **Partitions use the server clock.** Client clocks may say 1970 or 2091.
- **Query the `events` view, not `events_raw`.** The view removes retry duplicates.
- **Properties are a JSON column.** A property sent as both `3` and `"3"` is stored as two types, and `props.level.:Int64` returns NULL for the string. Dashboards should use `toInt64OrNull(toString(props.level))`.

The `dropped` count is stored on the first row of a batch only, so `sum(dropped)` over the view is correct.

Verified on ClickHouse 25.8.33: segment replay across two partitions, retries landing in different months, and invalid client clocks. Query speed of the view at production volume is not yet measured (M3).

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

| Stage | Deliverable | Done when |
|---|---|---|
| M0 | Design, protocol, events, schema | Protocol v1 is approved and frozen |
| M1 | `gueltad` | Killing the process or stopping ClickHouse loses no acknowledged event and shows no duplicates; load test passes |
| M2 | SDK | Offline, slow network, blocked storage and killed page tests pass in a real browser |
| M3 | Metabase dashboards | Funnel and retention match a synthetic data set with known answers |
| M4 | Pilot in one game | Loss is quantified against an independent count |
| M5 | Public release | CI, examples and deployment guide complete |
