-- Rewarded ads, counted per offer. A stage without events shows 0.
SELECT stage, ads
FROM (
  SELECT
    ['1. offered', '2. accepted', '3. completed'] AS stages,
    [countIf(name = 'ad_prompt_shown'), countIf(name = 'ad_clicked'), countIf(name = 'ad_completed')] AS counts
  FROM guelta.events
  WHERE name IN ('ad_prompt_shown', 'ad_clicked', 'ad_completed')
    AND app = {{app}}
    AND event_time >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
    [[AND country = {{country}}]]
    [[AND app_version = {{version}}]]
)
ARRAY JOIN stages AS stage, counts AS ads
ORDER BY stage
