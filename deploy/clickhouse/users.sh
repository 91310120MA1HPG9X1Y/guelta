#!/bin/bash
# gueltad may only insert and Metabase may only read. Passwords must not contain quotes.
# Runs at every start, so that an interrupted first start is completed. Keep it repeatable.
set -e
clickhouse-client --password "$CLICKHOUSE_PASSWORD" --multiquery <<SQL
CREATE USER IF NOT EXISTS gueltad;
ALTER USER gueltad IDENTIFIED BY '$GUELTAD_DB_PASSWORD';
GRANT INSERT ON guelta.* TO gueltad;
CREATE USER IF NOT EXISTS metabase;
ALTER USER metabase IDENTIFIED BY '$METABASE_DB_PASSWORD' SETTINGS max_execution_time = 60;
GRANT SELECT ON guelta.* TO metabase;
SQL
