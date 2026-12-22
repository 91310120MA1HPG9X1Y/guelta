-- Share of new players who come back exactly n days after their first day. Only players
-- whose nth day is already over are counted. Filters apply to a player's first session.
WITH players AS (
  SELECT
    uid,
    min(toDate(seen)) AS first_day, -- over all history, so old players are never new
    groupUniqArray(toDate(seen)) AS days
  FROM (
    SELECT
      uid, country, app_version,
      -- The SDK keeps events for 30 days, so an older time comes from a wrong clock.
      if(event_time < received_at - toIntervalDay(31), received_at, event_time) AS seen
    FROM guelta.events
    WHERE name = 'session_start'
      AND app = {{app}}
      AND NOT ephemeral
  )
  GROUP BY uid
  HAVING first_day >= toDate(now('UTC')) - {{days}}
    [[AND argMin(country, seen) = {{country}}]]
    [[AND argMin(app_version, seen) = {{version}}]]
)
SELECT
  n AS days_since_first,
  count() AS players,
  countIf(has(days, first_day + n)) AS returned,
  returned / players AS retention
FROM players
ARRAY JOIN range(1, 31) AS n
WHERE first_day + n < toDate(now('UTC'))
GROUP BY n
ORDER BY n
