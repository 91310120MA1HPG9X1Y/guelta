# Wire protocol v1

> Frozen 2026-12-22. Changes follow the rules under [Compatibility](#compatibility).

## Request

```
POST {endpoint}/v1/b
Content-Type: text/plain;charset=UTF-8
```

`{endpoint}` is the configured base URL including any prefix, for example `https://t.example.com/g`. The body is JSON. It is sent as `text/plain` so that browsers skip the CORS preflight; the server ignores the content type. Requests carry no cookies or custom headers.

```json
{
  "v": 1,
  "key": "pk_4f9c",
  "uid": "9b2e6c0f7a1d4e53b8c6a0f1d2e3b4c5",
  "sid": "1c7d5a90e2f34b68a9d0c1b2e3f4a5b6",
  "t0": 1798020000000,
  "sent": 1798020065000,
  "av": "1.4.0",
  "sv": "0.1.0",
  "ctx": { "lang": "en", "tz": 60, "sw": 360, "sh": 800, "dpr": 2, "mem": 2, "net": "3g" },
  "ev": [
    { "q": 1, "n": "session_start", "t": 1798020000000, "a": 0, "p": { "first": true } },
    { "q": 2, "n": "level_start", "t": 1798020012000, "a": 11800, "p": { "level": 3, "attempt": 1 } }
  ]
}
```

A batch holds events from **one session only**.

| Field | Required | Meaning |
|---|---|---|
| `v` | yes | Protocol version, `1` |
| `key` | yes | Public write key; identifies the app |
| `uid` | yes | Random player ID, 32 hex characters |
| `sid` | yes | Random session ID, 32 hex characters |
| `t0` | yes | Session start, client clock, epoch ms. Never changes within a session |
| `sent` | yes | Client clock when this attempt was made, epoch ms. Refreshed on each retry |
| `av`, `sv` | yes | App version, SDK version |
| `eph` | no | `true` if `uid` could not be persisted |
| `dropped` | no | Events discarded locally since the last confirmed batch |
| `ctx` | no | Flat device context |
| `ev[].q` | yes | Sequence number in the session, from 1 |
| `ev[].n` | yes | Event name |
| `ev[].t` | yes | Event time, client clock, epoch ms |
| `ev[].a` | yes | Visible play time so far in the session, ms |
| `ev[].p` | no | Flat properties |

An event is identified by (`sid`, `q`). Resending it must repeat the same content.

## Limits

| Item | Limit | If exceeded |
|---|---|---|
| Body | 64 KiB | 413 |
| Events per batch | 500 | 413 |
| Event name | `^[a-z][a-z0-9_]{0,63}$` | event rejected |
| Properties per event | 32 | event rejected |
| Property name | `^[a-z][a-z0-9_]{0,39}$` | event rejected |
| Property value | finite number, boolean, or string up to 256 characters | event rejected |

Unknown event names and properties are accepted. Unknown envelope fields are ignored. A rejected event is stored in `rejects` with a reason and does not affect the rest of the batch.

## Response

Responses have no body and include `Access-Control-Allow-Origin: *`.

| Status | Meaning | Client action |
|---|---|---|
| 204 | Written to disk | Delete the events |
| 400, 403 | Malformed envelope, unknown key | Delete the batch; retrying cannot help |
| 413 | Too large | Split and retry; delete if a single event |
| 408, 429, 5xx, network error | Temporary | Keep and retry with backoff |

204 also covers batches containing rejected events: the server has dealt with them.

## Time correction

`skew = received_at - sent`. If the absolute skew exceeds 60 s, `event_time = t + skew`; otherwise `event_time = t`. The result is never later than `received_at`. The reported time is kept as `client_time`.

If the clock is changed between an event and its upload, the correction for that event is wrong. `a` is unaffected.

## Compatibility

Within v1, fields may be added but never removed or redefined. Servers keep accepting v1 for as long as released games use it. Request compression is not part of v1.
