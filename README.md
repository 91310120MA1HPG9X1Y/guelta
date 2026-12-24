# Guelta

Offline-first telemetry for web games played on low-end phones and unreliable networks.

A *guelta* is a pool in the Sahara that holds water between rare rains. The SDK works the same way: events collect on the device and drain when the network allows.

> **Status: M0 to M3 are done.** Protocol v1 is frozen; the server, the browser SDK and the dashboards work and are tested, but not yet used in production. Next is [M4](docs/design.md#milestones), a pilot in one game.

## What it is for

- Level funnels, retention, rewarded-ad choices and play time, at event granularity.
- Players who go offline mid-session, close the tab abruptly or have full storage.
- Small teams: one Go binary, one ClickHouse, Metabase for dashboards. No Kafka, no Redis.

```
game + SDK  ->  reverse proxy  ->  gueltad (Go)  ->  ClickHouse  ->  Metabase
 local queue                        disk spool
```

## Documents

| Document | Contents |
|---|---|
| [docs/design.md](docs/design.md) | Architecture, guarantees, failure handling, milestones |
| [docs/protocol.md](docs/protocol.md) | Wire protocol v1 |
| [docs/events.md](docs/events.md) | Event catalogue and naming rules |
| [docs/dashboards.md](docs/dashboards.md) | Metabase setup and what each number means |
| [docs/deploy.md](docs/deploy.md) | Running everything on one server |
| [docs/privacy.md](docs/privacy.md) | What is and is not collected |
| [schema/001_init.sql](schema/001_init.sql) | ClickHouse schema |

## Using the SDK

```sh
cd sdk && npm ci && npm run build     # dist/guelta.js and dist/guelta.mjs
```

```html
<script src="guelta.js"></script>
<script>
  const g = guelta.init({ endpoint: "https://t.example.com/g", key: "YOUR_WRITE_KEY", version: "1.4.0", consent: "granted" });
  g.track("level_start", { level: 3, attempt: 1 });
</script>
```

Without `consent: "granted"`, events wait in memory until `g.setConsent("granted")`. An empty `endpoint` disables the SDK. See [docs/events.md](docs/events.md) for event names.

### Getting a key

Each game needs a write key, issued on the server that will receive its events. On a server set up with [docs/deploy.md](docs/deploy.md), in `deploy/`:

```sh
docker compose exec gueltad /gueltad -key my-game     # prints pk1.my-game.<signature>
```

The key works at once, with no configuration or restart.

- **App ID** (`my-game`): 1 to 64 letters, digits, `.`, `_` or `-`, starting with a letter or digit. It names the game in the dashboards. The same ID always gives the same key on one server, so check that no other game uses it.
- **The key is public** and ships in the game. `GUELTA_KEY_SECRET`, which signs it, must never leave the server or change.
- **No access to the server?** Ask its operator for a key. Do not make one up or sign one with another secret: the server answers 403 and the SDK deletes the events.

## Running the server

To run everything on one server with Docker, follow [docs/deploy.md](docs/deploy.md). To run `gueltad` alone:

Needs Go 1.26+ to build and ClickHouse 25.3+ to run.

```sh
clickhouse-client --multiquery < schema/001_init.sql
cp gueltad.example.json gueltad.json      # edit: apps, keys, ClickHouse, trusted proxies
go build -o bin/gueltad ./cmd/gueltad
GUELTA_CLICKHOUSE_PASSWORD=... bin/gueltad -config gueltad.json
```

To add apps without editing `apps` or restarting, start it with `GUELTA_KEY_SECRET` set (`openssl rand -hex 24`; never change it). With the same variable set, `bin/gueltad -key my-game` prints a key that works at once. Remove the example's `demo` app before going live: its key is public.

Put a TLS reverse proxy in front of `listen`, list it in `trusted_proxies` and have it set `X-Forwarded-For`; otherwise all players share one rate limit. Keep `admin_listen` private.

## Tests

```sh
go test -race ./...
go test -tags e2e ./test -run 'Crash|Outage|Replay|Refused' -v   # needs Docker
go test -tags e2e ./test -run Load -v                            # run alone

cd sdk && npx playwright-core install chromium                   # once
npm run build && npm test                                        # SDK in real Chromium
npm run test:stack                                               # browser to ClickHouse; needs Docker

cd .. && node --test dashboards/dashboards.test.mjs              # needs Docker and about 4 GB of memory
node --test deploy/deploy.test.mjs                               # needs Docker Compose and about 5 GB of memory
```

## License

MIT
