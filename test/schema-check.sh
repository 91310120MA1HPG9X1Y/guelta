#!/usr/bin/env bash
# Checks replay, retry dedup and bad-clock behaviour of the schema in a throwaway
# ClickHouse container. Prints results next to the expected counts; it does not assert.
N=guelta-spike-$$; trap 'docker rm -f $N >/dev/null 2>&1' EXIT
docker run -d --name $N --memory 2g --cpus 2 clickhouse/clickhouse-server:25.8 >/dev/null || exit 1
q(){ docker exec -i $N clickhouse-client "$@"; }
for i in $(seq 40); do q -q 'select 1' >/dev/null 2>&1 && break; sleep 1; done
q -q 'select version()'
q --multiquery < "$(dirname "$0")/../schema/001_init.sql" && echo schema ok
row(){ echo "{\"app\":\"g\",\"name\":\"$1\",\"uid\":\"u\",\"sid\":\"s\",\"seq\":$2,\"session_day\":\"$3\",\"event_time\":\"2026-12-22 10:00:0$4\",\"client_time\":\"2026-12-22 10:00:00\",\"received_at\":\"$5 10:00:09\",\"active_ms\":5,\"app_version\":\"1\",\"sdk_version\":\"1\",\"country\":\"NG\",\"ephemeral\":false,\"ctx\":{},\"props\":$6}"; }
ins(){ q --insert_deduplication_token="$1" --input_format_parallel_parsing=0 -q 'INSERT INTO guelta.events_raw FORMAT JSONEachRow'; }
c(){ q -q "select '$1', (select count() from guelta.events_raw), (select count() from guelta.events)"; }
S1=$(row level_start 1 2026-12-22 1 2026-12-31 '{"level":3}'; row level_fail 2 2026-12-22 2 2027-01-01 '{"level":"3","reason":"time"}')
echo "$S1" | ins seg1; c 'first insert, spans 2 partitions (want 2 2)'
echo "$S1" | ins seg1; c 'same segment replay (want 2 2)'
row level_start 1 2026-12-22 7 2027-01-02 '{"level":3}' | ins seg2; c 'client retry in another month, shifted event_time (want raw 3 view 2)'
row level_start 9 1970-01-01 1 2027-01-02 '{"level":1}' | ins seg3; row x 10 2091-05-05 1 2027-01-02 '{}' | ins seg4; c 'bad clocks'
q -q "select partition, count() from system.parts where table='events_raw' and active group by 1"
q -q "select name, props.level, dynamicType(props.level), props.level.:Int64 from guelta.events order by seq"
(row ok 20 2026-12-22 1 2027-01-02 '{}'; echo '{"app":"g","seq":"bad"}') | ins seg5 2>&1 | tail -1 | cut -c1-120; c 'one bad row in a segment'
