-- seq counts every event of a session, so gaps are events lost on the way, dropped by the
-- client or rejected by the server. Events after the last one stored cannot be seen.
-- Country is that of a session's first event.
SELECT
  day,
  sum(last_seq) AS sent,
  sum(received_events) AS received,
  sent - received AS missing,
  missing / nullIf(sent, 0) AS missing_rate,
  sum(dropped_events) AS dropped_by_client
FROM (
  SELECT
    toDate(min(event_time)) AS day,
    max(seq) AS last_seq,
    count() AS received_events,
    sum(dropped) AS dropped_events
  FROM guelta.events
  WHERE app = {{app}}
    -- Two extra days, so that sessions crossing the start of the range are complete.
    AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}} + 2)
    [[AND app_version = {{version}}]]
  GROUP BY sid
  HAVING day >= toDate(now('UTC')) - {{days}}
    [[AND argMin(country, seq) = {{country}}]] -- it can change within a session
)
GROUP BY day
ORDER BY day
