# Guelta

Offline-first telemetry for web games played on low-end phones and unreliable networks.

A *guelta* is a pool in the Sahara that holds water between rare rains. The SDK works the same way: events collect on the device and drain when the network allows.

> **Status: M1.** Protocol v1 is frozen and the server works. The browser SDK (M2) does not exist yet.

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
| [docs/privacy.md](docs/privacy.md) | What is and is not collected |
| [schema/001_init.sql](schema/001_init.sql) | ClickHouse schema |

## Running the server

Needs Go 1.26+ to build and ClickHouse 25.3+ to run.

```sh
clickhouse-client --multiquery < schema/001_init.sql
cp gueltad.example.json gueltad.json      # edit: apps, keys, ClickHouse, trusted proxies
go build -o bin/gueltad ./cmd/gueltad
GUELTA_CLICKHOUSE_PASSWORD=... bin/gueltad -config gueltad.json
```

Put a TLS reverse proxy in front of `listen`, list it in `trusted_proxies` and have it set `X-Forwarded-For`; otherwise all players share one rate limit. Keep `admin_listen` private.

## Tests

```sh
go test -race ./...
go test -tags e2e ./test -run 'Crash|Outage|Replay|Refused' -v   # needs Docker
go test -tags e2e ./test -run Load -v                            # run alone
```

## License

MIT
