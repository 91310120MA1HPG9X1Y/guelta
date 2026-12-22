-- Attempts, not players: one player may fail the same level many times.
SELECT
  toInt64OrNull(toString(props.level)) AS level,
  countIf(name = 'level_start') AS attempts,
  countIf(name = 'level_fail') AS fails,
  countIf(name = 'level_quit') AS quits,
  fails / nullIf(attempts, 0) AS fail_rate,
  attempts / nullIf(uniqExactIf(uid, name = 'level_start'), 0) AS attempts_per_player,
  quantileExactIf(0.5)(toFloat64OrNull(toString(props.seconds)), name = 'level_clear') AS median_seconds_to_clear
FROM guelta.events
WHERE name IN ('level_start', 'level_clear', 'level_fail', 'level_quit')
  AND level IS NOT NULL
  AND app = {{app}}
  AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
  [[AND country = {{country}}]]
  [[AND app_version = {{version}}]]
GROUP BY level
ORDER BY level
