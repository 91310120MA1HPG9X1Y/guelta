-- Guelta v1 storage. Requires ClickHouse 25.3+ (JSON type).
CREATE DATABASE IF NOT EXISTS guelta;

-- One row per received event. May briefly hold duplicates from client retries;
-- query the guelta.events view instead.
-- Inserts are fsynced because gueltad deletes its own copy once an insert succeeds.
CREATE TABLE IF NOT EXISTS guelta.events_raw
(
    app            LowCardinality(String),
    name           LowCardinality(String),
    uid            String,
    sid            String,
    seq            UInt32,
    session_day    Date32,                 -- from the client's raw session start; identical on every retry
    event_time     DateTime64(3, 'UTC'),   -- skew-corrected; use this in queries
    client_time    DateTime64(3, 'UTC'),   -- as reported
    received_at    DateTime64(3, 'UTC'),
    active_ms      UInt32,                 -- visible play time in the session so far
    app_version    LowCardinality(String),
    sdk_version    LowCardinality(String),
    country        LowCardinality(String),
    ephemeral      Bool,                   -- uid could not be persisted; exclude from retention
    dropped        UInt32,                 -- events the client discarded; set on the first row of a batch only
    ctx            JSON(max_dynamic_paths = 32),
    props          JSON(max_dynamic_paths = 256),
    INDEX event_time_minmax event_time TYPE minmax GRANULARITY 1
)
ENGINE = ReplacingMergeTree
PARTITION BY toYYYYMM(received_at)         -- server clock, so bad client clocks cannot create partitions
ORDER BY (app, session_day, name, uid, sid, seq)
SETTINGS non_replicated_deduplication_window = 10000,
         fsync_after_insert = 1, fsync_part_directory = 1;

CREATE VIEW IF NOT EXISTS guelta.events AS SELECT * FROM guelta.events_raw FINAL;

-- Events that failed validation, kept for diagnosis.
CREATE TABLE IF NOT EXISTS guelta.rejects
(
    received_at DateTime64(3, 'UTC'),
    app         LowCardinality(String),
    reason      LowCardinality(String),
    raw         String
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(received_at)
ORDER BY (app, received_at)
TTL toDateTime(received_at) + INTERVAL 14 DAY
SETTINGS non_replicated_deduplication_window = 10000,
         fsync_after_insert = 1, fsync_part_directory = 1;
