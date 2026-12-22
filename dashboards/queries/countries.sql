-- Players and sessions by country. Empty if the reverse proxy does not supply it.
SELECT
  country,
  uniqExact(uid) AS players,
  uniqExact(sid) AS sessions
FROM guelta.events
WHERE name = 'session_start'
  AND app = {{app}}
  AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
  [[AND country = {{country}}]]
  [[AND app_version = {{version}}]]
GROUP BY country
ORDER BY players DESC
LIMIT 20
