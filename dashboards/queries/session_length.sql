-- How many sessions last how long.
SELECT
  ['under 1 min', '1-3 min', '3-5 min', '5-10 min', '10-20 min', '20 min or more'][bucket] AS length,
  count() AS sessions
FROM (
  SELECT 1 + countEqual(arrayMap(m -> max(active_ms) >= m * 60000, [1, 3, 5, 10, 20]), true) AS bucket
  FROM guelta.events
  WHERE app = {{app}}
    AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
    [[AND country = {{country}}]]
    [[AND app_version = {{version}}]]
  GROUP BY sid
)
GROUP BY bucket
ORDER BY bucket
