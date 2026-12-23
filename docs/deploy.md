# Deployment

One server runs everything through the Compose file in [`deploy/`](../deploy).

```
internet -> Caddy (TLS, 80/443) -> gueltad -> ClickHouse <- Metabase (127.0.0.1:3000)
```

Only Caddy is public. Reach Metabase and the metrics through an SSH tunnel.

## Try it on your own machine

```sh
cp deploy/gueltad.example.json deploy/gueltad.local.json   # app IDs and public keys
node deploy/local.mjs up                                   # prints the addresses and the login
node deploy/local.mjs down                                 # stops it; data is kept
```

This runs the same containers without Caddy, on 127.0.0.1 only, with fixed passwords. Use `http://127.0.0.1:8080/g` as the endpoint. A phone connected over USB reaches it at the same address after `adb reverse tcp:8080 tcp:8080`.

## Before you start

- **Server:** 8 GB of memory and an SSD. ClickHouse is limited to 3 GB and Metabase to 2 GB. Linux, with Docker, Compose and Buildx.
- **Host name:** use a dedicated subdomain. Released games keep it permanently, so it must be one you will always control. Point its A record (and AAAA, if the server has IPv6) at the server before starting, because the certificate depends on it.
- **Firewall:** open 22, 80 and 443 only.

## Install

```sh
cd deploy
cp .env.example .env                          # host name and three generated passwords
cp gueltad.example.json gueltad.local.json    # app IDs and public keys
chmod -R a+rX . ../schema                     # the containers' users must read these
chmod 600 .env
docker compose up -d --build
curl -i https://t.example.com/g/v1/b -d '{}'  # 400 from gueltad means the whole path works
```

Passwords must not contain quotes. The database users and missing tables are set up at every start of ClickHouse, so after changing a password in `.env`, run `docker compose up -d`. Existing tables are never altered.

Then install the dashboards from your own machine:

```sh
ssh -L 3000:127.0.0.1:3000 server             # open http://127.0.0.1:3000 and create the admin user
METABASE_URL=http://127.0.0.1:3000 METABASE_USER=... METABASE_PASSWORD=... \
CLICKHOUSE_HOST=clickhouse CLICKHOUSE_USER=metabase CLICKHOUSE_PASSWORD=... \
GUELTA_APP=demo node dashboards/setup.mjs
```

Create the Metabase admin right after the first start.

## Operate

| Task | Command, in `deploy/` |
|---|---|
| Add an app | edit `gueltad.local.json`, then `docker compose restart gueltad` |
| Update gueltad | `git pull && docker compose up -d --build gueltad` |
| Health | `curl 127.0.0.1:9090/healthz` |
| Loading stalled? | `curl -s 127.0.0.1:9090/metrics \| grep guelta_spool` |
| Logs | `docker compose logs -f gueltad` |

While gueltad restarts, clients keep their events and retry. `docker compose down` is safe; **`down -v` deletes all data**.

## Limits of this setup

- **No backup.** Losing the disk loses the data. Use the provider's snapshots, or ClickHouse `BACKUP`.
- **No country.** Caddy cannot supply it, so country cards stay empty. A proxy that knows the country can send it in a header named by `country_header`.
- **Old phones.** Android before 7.1.1 does not trust the root of Let's Encrypt certificates. Those players' events never arrive and nothing on the server shows it. If they matter, use a certificate from an older authority.

## Test

```sh
node --test deploy/deploy.test.mjs   # needs about 5 GB of memory; not beside a live deployment
```
