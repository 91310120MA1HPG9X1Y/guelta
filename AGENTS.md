# Guelta: notes for coding agents

Offline-first telemetry for web games: a browser SDK (`sdk/`), a Go server (`cmd/gueltad`, `internal/`), a ClickHouse schema (`schema/`) and Metabase dashboards (`dashboards/`).

## Adding telemetry to a game

1. Get a write key: [README, "Getting a key"](README.md#getting-a-key). In short, on the production server, in `deploy/`: `docker compose exec gueltad /gueltad -key <app-id>`. Without access to that server, ask its operator. Never invent a key or generate a new `GUELTA_KEY_SECRET`.
2. Add the SDK: [README, "Using the SDK"](README.md#using-the-sdk).
3. Name events as in [docs/events.md](docs/events.md).

A wrong key gets 403, and the SDK then deletes the events.

## Changing this repository

- Read [docs/design.md](docs/design.md) and [docs/protocol.md](docs/protocol.md) first. Protocol v1 and the format of issued keys are frozen, because released games depend on them.
- Return 400 or 403 only when retrying cannot help: clients delete their events on both.
- Tests are listed in the [README](README.md#tests).
- Write code and docs in English. Never commit secrets, real write keys or private host names.
