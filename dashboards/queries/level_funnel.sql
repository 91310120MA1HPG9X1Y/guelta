-- Where players stop. stopped_here counts players who started this level and no higher
-- one so far, so it includes people who are still playing. Higher levels count whatever
-- the country and version, and up to 30 days before the range.
SELECT
  level,
  countIf(started) AS players_started,
  countIf(cleared) AS players_cleared,
  players_cleared / nullIf(players_started, 0) AS clear_rate,
  countIf(level = last_level) AS stopped_here
FROM (
  SELECT
    uid,
    level,
    max(selected AND name = 'level_start') AS started,
    max(selected AND name = 'level_clear') AS cleared,
    max(level) OVER (PARTITION BY uid) AS last_level
  FROM (
    SELECT
      uid,
      name,
      toInt64OrNull(toString(props.level)) AS level, -- some builds may send text
      event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
        [[AND country = {{country}}]]
        [[AND app_version = {{version}}]] AS selected
    FROM guelta.events
    WHERE name IN ('level_start', 'level_clear')
      AND app = {{app}}
      AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}} + 30)
  )
  WHERE level IS NOT NULL
  GROUP BY uid, level
)
WHERE started OR cleared
GROUP BY level
ORDER BY level
