-- Every event name received. Misspelt or unexpected names show up here.
SELECT
  name,
  count() AS events,
  uniqExact(uid) AS players,
  max(event_time) AS latest
FROM guelta.events
WHERE app = {{app}}
  AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
  [[AND country = {{country}}]]
  [[AND app_version = {{version}}]]
GROUP BY name
ORDER BY events DESC
LIMIT 200
