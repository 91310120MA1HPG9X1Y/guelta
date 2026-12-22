-- Do players accept ads, and at which level?
SELECT
  toInt64OrNull(toString(props.level)) AS level,
  countIf(name = 'ad_prompt_shown') AS offered,
  countIf(name = 'ad_clicked') AS accepted,
  countIf(name = 'ad_completed') AS completed,
  accepted / nullIf(offered, 0) AS accept_rate,
  completed / nullIf(accepted, 0) AS completion_rate
FROM guelta.events
WHERE name IN ('ad_prompt_shown', 'ad_clicked', 'ad_completed')
  AND app = {{app}}
  AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
  [[AND country = {{country}}]]
  [[AND app_version = {{version}}]]
GROUP BY level
ORDER BY level
