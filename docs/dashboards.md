# Dashboards

Five Metabase dashboards, defined by the SQL in [`dashboards/queries`](../dashboards/queries) and laid out in [`dashboards.json`](../dashboards/dashboards.json). They use the names and properties in [events.md](events.md).

| Dashboard | Answers |
|---|---|
| Overview | How many people play each day, how long, and where? |
| Levels | Where do players stop? Which levels are too hard? |
| Ads | Do players accept rewarded ads, finish them, and at which level? |
| Retention | Do new players come back after 1, 3, 7, 14 and 30 days? |
| Data health | How many events are missing, late or rejected? Look here before trusting the rest. |

## Setup

Needs Node 20+ and Metabase with its built-in ClickHouse driver.

1. Create a ClickHouse user that can only read. The time limit protects ingestion from a runaway query.

   ```sql
   CREATE USER metabase IDENTIFIED BY '...' SETTINGS max_execution_time = 60;
   GRANT SELECT ON guelta.* TO metabase;
   ```

2. Run the setup script. `CLICKHOUSE_HOST` is the address as seen by Metabase.

   ```sh
   METABASE_URL=https://metabase.example.com METABASE_API_KEY=... \
   CLICKHOUSE_HOST=127.0.0.1 CLICKHOUSE_USER=metabase CLICKHOUSE_PASSWORD=... \
   GUELTA_APP=demo node dashboards/setup.mjs
   ```

   `METABASE_USER` and `METABASE_PASSWORD` work instead of an API key. `CLICKHOUSE_PORT` (8123) and `CLICKHOUSE_SSL` (`false`) are optional. `GUELTA_APP` is the app shown by default.

Run it again after changing a query. It **overwrites** the cards and dashboards of the same names in the "Guelta" collection, so save your own variants under other names.

## Definitions

- **Days** are UTC, and use the corrected `event_time`.
- **Days filter:** that many full days before today, plus today. The default is 14, and 45 for retention, so that some cohorts have a day-30 value.
- **New player:** first `session_start` ever seen for the ID. Players who clear site data count as new again. Players whose ID cannot be stored are left out of new players and retention, but count as active.
- **Retention on day n:** the share of new players with a session exactly n days after their first day. A cohort is counted only once that day is over. A session dated more than 31 days before it arrived comes from a wrong clock, so its arrival day is used.
- **Stopped here:** the player started this level and no higher one so far. Recent players may simply still be playing. Higher levels count whatever the country and version filters, and up to 30 days before the range; older progress is not seen.
- **Fail rate:** `level_fail` / `level_start`, so it is per attempt, not per player.
- **Missing events:** gaps in `seq`: events lost on the way, dropped by the client (`dropped_by_client`) or rejected by the server. Check "Rejected events" before blaming the network. Gaps after the last stored event cannot be detected. A session counts under the country of its first event.

## Speed

Dashboards read the deduplicated `guelta.events` view. Measured on 4 cores and 3 GB with 60 million events over 30 days, 1% of them resent and 3% of sessions late:

| Query | Time |
|---|---|
| Daily players, 30 days | 1.2 s |
| Session length, 30 days | 3.7 s |

Time grows with the number of events in range. If dashboards become slow, shorten the range or enable caching in Metabase. Two kinds of card behave differently:

- **Players by level** reads 30 days more than the range. On a smaller set, 15 million events over 60 days, it took 3.1 s for 7 days, 2.3 s for 14 and 4.7 s for 30. It has not been measured at 60 million events.
- **Retention** reads every `session_start` ever stored, whatever the range, because a new player is one never seen before. It took about 1.5 s with 9 million of them. Time grows with total history, so shortening the range does not help; if it becomes slow, keep each player's first day in a table of its own.

## Tests

```sh
node --test dashboards/dashboards.test.mjs   # needs Docker and about 4 GB of memory
```

This loads a data set whose answers are known by construction, including duplicates, wrong clocks, levels sent as text and a second game, and compares every card as Metabase returns it. `KEEP=1` leaves Metabase running for a look.
