# Guelta

Offline-first telemetry for web games played on low-end phones and unreliable networks.

A *guelta* is a pool in the Sahara that holds water between rare rains. The SDK works the same way: events collect on the device and drain when the network allows.

> **Status: M0 complete.** Protocol v1 is frozen. The server (M1) is in progress; there is no runnable code yet.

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

## License

MIT
