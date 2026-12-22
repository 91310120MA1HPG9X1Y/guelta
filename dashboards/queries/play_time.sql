-- Visible play time. A session's length is the highest active_ms among its events.
SELECT
  day,
  round(quantileExact(0.5)(ms) / 60000, 1) AS median_session_minutes,
  round(sum(ms) / uniqExact(uid) / 60000, 1) AS minutes_per_player
FROM (
  SELECT sid, any(uid) AS uid, toDate(min(event_time)) AS day, max(active_ms) AS ms
  FROM guelta.events
  WHERE app = {{app}}
    AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
    [[AND country = {{country}}]]
    [[AND app_version = {{version}}]]
  GROUP BY sid
)
GROUP BY day
ORDER BY day
