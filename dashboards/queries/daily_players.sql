-- Players and sessions per UTC day. A player whose ID could not be stored looks new on
-- every visit, so such players are left out of new_players.
SELECT
  toDate(event_time) AS day,
  uniqExact(uid) AS players,
  uniqExactIf(uid, props.first.:Bool AND NOT ephemeral) AS new_players,
  count() AS sessions
FROM guelta.events
WHERE name = 'session_start'
  AND app = {{app}}
  AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
  [[AND country = {{country}}]]
  [[AND app_version = {{version}}]]
GROUP BY day
ORDER BY day
