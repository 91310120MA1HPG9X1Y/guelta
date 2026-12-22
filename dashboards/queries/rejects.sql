-- Events refused by validation. Kept for 14 days. Client retries are counted again.
SELECT
  reason,
  count() AS events,
  max(received_at) AS latest,
  any(raw) AS example
FROM guelta.rejects
WHERE app = {{app}}
  AND received_at >= toStartOfDay(now('UTC')) - toIntervalDay({{days}})
GROUP BY reason
ORDER BY events DESC
