-- Share of new players who come back on a given day, by first day. A cell is empty until that day is over for the cohort.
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
  first_day,
  count() AS new_players,
  if(first_day + 1 < toDate(now('UTC')), countIf(has(days, first_day + 1)) / new_players, NULL) AS d1,
  if(first_day + 3 < toDate(now('UTC')), countIf(has(days, first_day + 3)) / new_players, NULL) AS d3,
  if(first_day + 7 < toDate(now('UTC')), countIf(has(days, first_day + 7)) / new_players, NULL) AS d7,
  if(first_day + 14 < toDate(now('UTC')), countIf(has(days, first_day + 14)) / new_players, NULL) AS d14,
  if(first_day + 30 < toDate(now('UTC')), countIf(has(days, first_day + 30)) / new_players, NULL) AS d30
FROM players
GROUP BY first_day
ORDER BY first_day DESC
