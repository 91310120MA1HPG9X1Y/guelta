-- Time from an event to its arrival at the server. Long delays are offline play.
SELECT
  ['under 1 min', '1-10 min', '10-60 min', '1-24 h', '1-7 days', 'over 7 days'][bucket] AS delay,
  count() AS events
FROM (
  SELECT 1 + countEqual(arrayMap(s -> dateDiff('second', event_time, received_at) >= s, [60, 600, 3600, 86400, 604800]), true) AS bucket
  FROM guelta.events
  WHERE app = {{app}}
    AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
    [[AND country = {{country}}]]
    [[AND app_version = {{version}}]]
)
GROUP BY bucket
ORDER BY bucket
